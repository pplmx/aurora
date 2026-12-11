package ledger

import (
	"database/sql"
	"errors"
	"testing"

	"pgregory.net/rapid"
)

// B052 ("append 依赖缺失时未 fail closed"): the ledger helpers used to reach the
// chain with a nil transaction manager or a nil record callback, and the
// height-stamped variant dereferenced a nil writer. The property generates the
// dependency state (present / missing / failing), the chain capability (plain
// block writer, transactional block writer, height-stamped record writer) and
// the payload, then asserts fail-closed ordering:
//
//   - a missing dependency is rejected before the chain or transaction manager
//     is touched at all;
//   - an append or writer failure never runs the business callback;
//   - a successful append returns exactly the chain's assigned height and
//     forwards the generated payload unchanged.
//
// The generated failures matter: a property that only drew present
// dependencies would have passed against the pre-fix code.

var (
	errPropertyAppendBlock = errors.New("injected block append failure")
	errPropertyTx          = errors.New("injected transaction failure")
	errPropertyRecordWrite = errors.New("injected record writer failure")
)

// propertyPlainWriter implements BlockWriter only, forcing the add-then-record
// fallback branch.
type propertyPlainWriter struct {
	calls  int
	data   string
	height int64
	err    error
}

func (w *propertyPlainWriter) AddBlock(data string) (int64, error) {
	w.calls++
	w.data = data
	if w.err != nil {
		return 0, w.err
	}
	return w.height, nil
}

// propertyTxWriter implements both BlockWriter and BlockTransactionWriter; the
// helper must take the single-transaction branch and never call AddBlock.
type propertyTxWriter struct {
	calls  int
	data   string
	height int64
	err    error
}

func (w *propertyTxWriter) AddBlock(string) (int64, error) {
	panic("AddBlock must not be called for a transaction-capable chain")
}

func (w *propertyTxWriter) WithBlockTransaction(
	data string,
	_ TransactionManager,
	fn func(*sql.Tx, int64) error,
) error {
	w.calls++
	w.data = data
	if w.err != nil {
		return w.err
	}
	return fn(nil, w.height)
}

// propertyHeightWriter implements the height-stamping record port used by the
// lottery and oracle use cases.
type propertyHeightWriter struct {
	calls  int
	data   string
	height int64
	err    error
}

func (w *propertyHeightWriter) WithRecordTransaction(
	data string,
	_ TransactionManager,
	fn func(*sql.Tx, int64) error,
) error {
	w.calls++
	w.data = data
	if w.err != nil {
		return w.err
	}
	return fn(nil, w.height)
}

type propertyTxManager struct {
	calls int
	ran   bool
	err   error
}

func (m *propertyTxManager) WithTransaction(fn func(*sql.Tx) error) error {
	m.calls++
	if m.err != nil {
		return m.err
	}
	m.ran = true
	return fn(nil)
}

func TestLedgerAppendFailsClosedOnGeneratedDependencyState(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		kind := rapid.SampledFrom([]string{"nil", "plain", "tx"}).Draw(t, "chainKind")
		missingTxManager := rapid.Bool().Draw(t, "missingTxManager")
		missingRecord := rapid.Bool().Draw(t, "missingRecord")
		appendFails := rapid.Bool().Draw(t, "appendFails")
		transactionFails := rapid.Bool().Draw(t, "transactionFails")
		writerFails := rapid.Bool().Draw(t, "writerFails")
		height := rapid.Int64Range(1, 1<<40).Draw(t, "height")
		data := rapid.StringMatching(`[a-z0-9|:_-]{0,32}`).Draw(t, "data")

		plain := &propertyPlainWriter{height: height}
		if kind == "plain" && appendFails {
			plain.err = errPropertyAppendBlock
		}
		transactional := &propertyTxWriter{height: height}
		if kind == "tx" && writerFails {
			transactional.err = errPropertyRecordWrite
		}

		var chain BlockWriter
		switch kind {
		case "plain":
			chain = plain
		case "tx":
			chain = transactional
		}

		txManagerImpl := &propertyTxManager{}
		if kind == "plain" && transactionFails {
			txManagerImpl.err = errPropertyTx
		}
		var txManager TransactionManager = txManagerImpl
		if missingTxManager {
			txManager = nil
		}

		recordRuns := 0
		var recordHeight int64
		var record func(*sql.Tx, int64) error
		if !missingRecord {
			record = func(_ *sql.Tx, h int64) error {
				recordRuns++
				recordHeight = h
				return nil
			}
		}

		gotHeight, err := AppendWithRecord(chain, txManager, data, record)

		missingDependency := kind == "nil" || missingTxManager || missingRecord
		if missingDependency {
			if err == nil {
				t.Fatalf("append with chain=%q txManagerPresent=%v recordPresent=%v reported success",
					kind, !missingTxManager, !missingRecord)
			}
			if plain.calls != 0 || transactional.calls != 0 {
				t.Fatalf("a missing dependency reached the chain (plain=%d tx=%d); it must fail closed before appending",
					plain.calls, transactional.calls)
			}
			if txManagerImpl.calls != 0 {
				t.Fatalf("a missing dependency opened %d transaction(s); it must fail closed before any write",
					txManagerImpl.calls)
			}
			if recordRuns != 0 {
				t.Fatalf("a missing dependency ran the business callback %d time(s)", recordRuns)
			}
			if gotHeight != 0 {
				t.Fatalf("a failed append returned height %d, want 0", gotHeight)
			}
			switch {
			case kind == "nil":
				if !contains(err.Error(), "not initialized") {
					t.Fatalf("nil chain error = %v, want it to name the uninitialized chain", err)
				}
			case missingTxManager:
				if !contains(err.Error(), "transaction manager not configured") {
					t.Fatalf("missing transaction manager error = %v, want the documented dependency error", err)
				}
			default:
				if !contains(err.Error(), "transaction callback not configured") {
					t.Fatalf("missing callback error = %v, want the documented dependency error", err)
				}
			}
			return
		}

		switch kind {
		case "plain":
			if plain.calls != 1 {
				t.Fatalf("plain chain AddBlock calls = %d, want 1", plain.calls)
			}
			if plain.data != data {
				t.Fatalf("plain chain received data %q, want %q", plain.data, data)
			}
			switch {
			case appendFails:
				if !errors.Is(err, errPropertyAppendBlock) {
					t.Fatalf("append failure error = %v, want the injected add error", err)
				}
				if txManagerImpl.calls != 0 || recordRuns != 0 {
					t.Fatalf("a failed block append continued (tx calls=%d record runs=%d)",
						txManagerImpl.calls, recordRuns)
				}
				if gotHeight != 0 {
					t.Fatalf("append failure returned height %d, want 0", gotHeight)
				}
			case transactionFails:
				if !errors.Is(err, errPropertyTx) {
					t.Fatalf("transaction failure error = %v, want the injected transaction error", err)
				}
				if txManagerImpl.calls != 1 || recordRuns != 0 {
					t.Fatalf("failed transaction state: calls=%d record runs=%d, want 1/0",
						txManagerImpl.calls, recordRuns)
				}
				if gotHeight != 0 {
					t.Fatalf("transaction failure returned height %d, want 0", gotHeight)
				}
			default:
				if err != nil {
					t.Fatalf("plain append failed: %v", err)
				}
				if txManagerImpl.calls != 1 || !txManagerImpl.ran || recordRuns != 1 {
					t.Fatalf("successful transaction state: calls=%d ran=%v record runs=%d, want 1/true/1",
						txManagerImpl.calls, txManagerImpl.ran, recordRuns)
				}
				if recordHeight != height || gotHeight != height {
					t.Fatalf("heights callback=%d returned=%d, want %d", recordHeight, gotHeight, height)
				}
			}
		case "tx":
			if transactional.calls != 1 {
				t.Fatalf("transactional chain calls = %d, want 1", transactional.calls)
			}
			if transactional.data != data {
				t.Fatalf("transactional chain received data %q, want %q", transactional.data, data)
			}
			if writerFails {
				if !errors.Is(err, errPropertyRecordWrite) {
					t.Fatalf("writer failure error = %v, want the injected writer error", err)
				}
				if recordRuns != 0 {
					t.Fatalf("a failing transaction writer ran the business callback %d time(s)", recordRuns)
				}
				if gotHeight != 0 {
					t.Fatalf("writer failure returned height %d, want 0", gotHeight)
				}
				return
			}
			if err != nil {
				t.Fatalf("transactional append failed: %v", err)
			}
			if recordRuns != 1 || recordHeight != height || gotHeight != height {
				t.Fatalf("transactional heights callback=%d returned=%d runs=%d, want %d/%d/1",
					recordHeight, gotHeight, recordRuns, height, height)
			}
			if txManagerImpl.calls != 0 {
				t.Fatalf("the chain opened %d extra transaction(s); it must own the single transaction",
					txManagerImpl.calls)
			}
		}
	})
}

func TestLedgerHeightAppendFailsClosedOnGeneratedDependencyState(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		missingWriter := rapid.Bool().Draw(t, "missingWriter")
		missingTxManager := rapid.Bool().Draw(t, "missingTxManager")
		missingRecord := rapid.Bool().Draw(t, "missingRecord")
		writerFails := rapid.Bool().Draw(t, "writerFails")
		height := rapid.Int64Range(1, 1<<40).Draw(t, "height")
		data := rapid.StringMatching(`[a-z0-9|:_-]{0,32}`).Draw(t, "data")

		writer := &propertyHeightWriter{height: height}
		if writerFails {
			writer.err = errPropertyRecordWrite
		}
		var port LotteryRecordTransactionWriter = writer
		if missingWriter {
			port = nil
		}

		txManager := &propertyTxManager{}
		var txPort TransactionManager = txManager
		if missingTxManager {
			txPort = nil
		}

		recordRuns := 0
		var recordHeight int64
		var record func(*sql.Tx, int64) error
		if !missingRecord {
			record = func(_ *sql.Tx, h int64) error {
				recordRuns++
				recordHeight = h
				return nil
			}
		}

		gotHeight, err := AppendRecordWithHeight(port, txPort, data, record)

		if missingWriter || missingTxManager || missingRecord {
			if err == nil {
				t.Fatalf("height append with writerPresent=%v txManagerPresent=%v recordPresent=%v reported success",
					!missingWriter, !missingTxManager, !missingRecord)
			}
			if writer.calls != 0 {
				t.Fatalf("a missing dependency reached the record writer (calls=%d)", writer.calls)
			}
			if txManager.calls != 0 || recordRuns != 0 {
				t.Fatalf("a missing dependency opened transactions or ran the callback: tx=%d record=%d",
					txManager.calls, recordRuns)
			}
			if gotHeight != 0 {
				t.Fatalf("a failed height append returned height %d, want 0", gotHeight)
			}
			switch {
			case missingWriter:
				if !contains(err.Error(), "not initialized") {
					t.Fatalf("nil writer error = %v, want it to name the uninitialized chain", err)
				}
			case missingTxManager:
				if !contains(err.Error(), "transaction manager not configured") {
					t.Fatalf("missing transaction manager error = %v, want the documented dependency error", err)
				}
			default:
				if !contains(err.Error(), "transaction callback not configured") {
					t.Fatalf("missing callback error = %v, want the documented dependency error", err)
				}
			}
			return
		}

		if writerFails {
			if !errors.Is(err, errPropertyRecordWrite) {
				t.Fatalf("writer failure error = %v, want the injected writer error", err)
			}
			if writer.calls != 1 {
				t.Fatalf("writer calls = %d, want 1", writer.calls)
			}
			if recordRuns != 0 || gotHeight != 0 {
				t.Fatalf("failing writer state: record runs=%d height=%d, want 0/0", recordRuns, gotHeight)
			}
			return
		}

		if err != nil {
			t.Fatalf("height append failed: %v", err)
		}
		if writer.calls != 1 || writer.data != data {
			t.Fatalf("record writer state calls=%d data=%q, want 1/%q", writer.calls, writer.data, data)
		}
		if recordRuns != 1 || recordHeight != height || gotHeight != height {
			t.Fatalf("height propagation callback=%d returned=%d runs=%d, want %d/%d/1",
				recordHeight, gotHeight, recordRuns, height, height)
		}
		if txManager.calls != 0 {
			t.Fatalf("the record writer opened %d extra transaction(s)", txManager.calls)
		}
	})
}

// contains is a tiny local helper so the property does not depend on
// testify's assertion formatting.
func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
