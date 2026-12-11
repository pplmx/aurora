package blockchain

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"pgregory.net/rapid"
)

// B056 ("运行期账本损坏未 fail closed"): a persisted ledger that no longer forms
// the chain loaded at startup used to be skipped or accepted, so a process
// could append on top of corruption and only fail on a later boot. The
// property generates a valid chain, corrupts one row in one of several ways,
// and asserts both integrity surfaces fail closed:
//
//   - boot reload (NewWithDB) returns ErrLedgerCorruption and no chain;
//   - a runtime append observes corruption at the sync seam and returns
//     ErrLedgerCorruption without touching the last known-good in-memory
//     chain.
//
// The corruption and target height are generated, so a check that only
// special-cases one row shape or one fixed height fails.

const propertyLedgerDSN = "?_foreign_keys=ON&_txlock=immediate&_busy_timeout=5000"

func propertyOpenLedger(t *rapid.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path+propertyLedgerDSN)
	if err != nil {
		t.Fatalf("open ledger %s: %v", path, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// propertyBuildLedger creates a bound chain with genesis plus recordCount
// appended blocks, leaving the chain wired to db for a runtime append.
func propertyBuildLedger(t *rapid.T, db *sql.DB, recordCount int) *Chain {
	t.Helper()
	chain, err := NewWithDB(db)
	if err != nil {
		t.Fatalf("create ledger: %v", err)
	}
	for i := 0; i < recordCount; i++ {
		if _, err := chain.AddBlock(fmt.Sprintf("record-%d", i)); err != nil {
			t.Fatalf("append record %d: %v", i, err)
		}
	}
	return chain
}

// TestReloadRejectsGeneratedLedgerCorruption covers the boot-time surface. The
// generated input is the corruption kind, its target height and the record
// count; every kind is one a real crash, bad migration or tampering leaves
// behind.
func TestReloadRejectsGeneratedLedgerCorruption(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tmp, err := os.MkdirTemp("", "aurora-ledger-corruption-*")
		if err != nil {
			t.Fatalf("mkdtemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmp) })

		// Deleting a row only leaves a detectably corrupt ledger when another
		// row survives: an empty blocks table is treated as a fresh ledger and
		// re-seeded with genesis, which is not corruption. Every other kind is
		// detectable at any height.
		kind := rapid.SampledFrom([]string{"data", "hash", "unscannable", "previous_hash", "delete"}).
			Draw(t, "corruptionKind")
		recordCount := rapid.IntRange(1, 4).Draw(t, "recordCount")
		if kind == "delete" {
			recordCount = rapid.IntRange(2, 4).Draw(t, "recordCountForDelete")
		}
		// Deleting the newest block leaves a shorter but internally valid
		// ledger, which is not corruption.
		lastHeight := recordCount
		if kind == "delete" {
			lastHeight = recordCount - 1
		}
		at := rapid.IntRange(0, lastHeight).Draw(t, "targetHeight")

		db := propertyOpenLedger(t, filepath.Join(tmp, "ledger.db"))
		propertyBuildLedger(t, db, recordCount)

		var statement string
		switch kind {
		case "data":
			statement = "UPDATE blocks SET data = data || '-tampered' WHERE height = ?"
		case "hash":
			statement = "UPDATE blocks SET hash = 'tampered-hash' WHERE height = ?"
		case "unscannable":
			statement = "UPDATE blocks SET nonce = X'626164' WHERE height = ?"
		case "previous_hash":
			statement = "UPDATE blocks SET previous_hash = 'tampered-prev' WHERE height = ?"
		case "delete":
			statement = "DELETE FROM blocks WHERE height = ?"
		}
		if _, err := db.Exec(statement, at); err != nil {
			t.Fatalf("inject %s corruption at height %d: %v", kind, at, err)
		}

		reloaded, err := NewWithDB(db)
		if err == nil {
			t.Fatalf("%s corruption at height %d of a %d-record ledger reloaded without error; corruption must fail closed",
				kind, at, recordCount)
		}
		if !errors.Is(err, ErrLedgerCorruption) {
			t.Fatalf("%s corruption error = %v, want ErrLedgerCorruption", kind, err)
		}
		if reloaded != nil {
			t.Fatalf("NewWithDB returned a chain alongside corruption error %v; a partial chain must not be published", err)
		}
	})
}

// TestAppendRejectsGeneratedRuntimeLedgerCorruption covers the append-time
// surface: corruption introduced after the chain was loaded. The sync seam is
// the row at the in-memory tail (or a peer row at the next height); the
// generated kind changes only how that seam is broken.
func TestAppendRejectsGeneratedRuntimeLedgerCorruption(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tmp, err := os.MkdirTemp("", "aurora-ledger-runtime-*")
		if err != nil {
			t.Fatalf("mkdtemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmp) })

		recordCount := rapid.IntRange(1, 4).Draw(t, "recordCount")
		kind := rapid.SampledFrom([]string{"seam_hash", "scrambled_peer", "foreign_peer"}).
			Draw(t, "corruptionKind")

		db := propertyOpenLedger(t, filepath.Join(tmp, "ledger.db"))
		chain := propertyBuildLedger(t, db, recordCount)
		lastGood := chain.BlockData()
		lengthBefore := chain.Len()

		switch kind {
		case "seam_hash":
			// The committed row at the in-memory tail no longer hashes to the
			// block the process loaded.
			if _, err := db.Exec("UPDATE blocks SET hash = 'tampered-hash' WHERE height = ?", recordCount); err != nil {
				t.Fatalf("tamper seam hash: %v", err)
			}
		case "scrambled_peer":
			// A row at the next height that SQLite cannot decode.
			if _, err := db.Exec(`
				INSERT INTO blocks (height, hash, previous_hash, data, nonce, timestamp, created_at)
				VALUES (?, 'peer-hash', 'peer-prev', 'peer-data', X'626164', 1, 1)
			`, recordCount+1); err != nil {
				t.Fatalf("insert unscannable peer row: %v", err)
			}
		case "foreign_peer":
			// A decodable peer row that does not chain to the loaded ledger.
			if _, err := db.Exec(`
				INSERT INTO blocks (height, hash, previous_hash, data, nonce, timestamp, created_at)
				VALUES (?, 'peer-hash', 'foreign-prev', 'peer-data', 0, 1, 1)
			`, recordCount+1); err != nil {
				t.Fatalf("insert foreign peer row: %v", err)
			}
		}

		height, err := chain.AddBlock("after-corruption")
		if err == nil {
			t.Fatalf("%s corruption after loading %d records still accepted an append at height %d; it must fail closed",
				kind, recordCount, height)
		}
		if !errors.Is(err, ErrLedgerCorruption) {
			t.Fatalf("%s corruption append error = %v, want ErrLedgerCorruption", kind, err)
		}
		if height != 0 {
			t.Fatalf("failed append returned height %d, want 0", height)
		}
		if chain.Len() != lengthBefore {
			t.Fatalf("in-memory chain length after refused append = %d, want the last known-good %d",
				chain.Len(), lengthBefore)
		}
		if report := chain.VerifyIntegrity(); !report.Valid {
			t.Fatalf("refused append damaged the in-memory chain: %s at index %d",
				report.FirstBrokenReason, report.FirstBrokenIndex)
		}
		got := chain.BlockData()
		if len(got) != len(lastGood) {
			t.Fatalf("in-memory payload count after refused append = %d, want %d", len(got), len(lastGood))
		}
		for i := range got {
			if got[i] != lastGood[i] {
				t.Fatalf("in-memory payload %d after refused append = %q, want %q", i, got[i], lastGood[i])
			}
		}
	})
}
