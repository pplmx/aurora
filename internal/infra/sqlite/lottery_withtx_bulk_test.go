package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests cover the trigger-lifted SaveBatch running inside a caller's
// transaction. The bulk writer itself is exercised by lottery_bulk_test.go; the
// question here is what the caller's transaction gains and loses: the chunk
// must join the caller's commit/rollback, the trigger DDL must never leak past
// the call, and a failure must leave the caller's transaction clean enough that
// committing it anyway cannot publish a trigger-less schema.

// lotteryLikeIDsOn runs the LIKE oracle through any executor, so a test can
// compare reads inside the caller's transaction (which intentionally use the
// LIKE path) with the same definition of a match the post-commit FTS path has.
func lotteryLikeIDsOn(t testing.TB, exec lotteryExec, term string, limit, offset int) []string {
	t.Helper()
	if limit <= 0 {
		limit = -1
	}
	if offset < 0 {
		offset = 0
	}
	like, ok := likeContains(term)
	var (
		rows *sql.Rows
		err  error
	)
	if !ok {
		rows, err = exec.Query(`
			SELECT id FROM lottery_records
			ORDER BY timestamp DESC, block_height DESC, id
			LIMIT ? OFFSET ?`, limit, offset)
	} else {
		rows, err = exec.Query(`
			SELECT id FROM lottery_records
			WHERE lower(id) LIKE ? ESCAPE '\' OR lower(seed) LIKE ? ESCAPE '\'
			   OR lower(participants) LIKE ? ESCAPE '\' OR lower(winners) LIKE ? ESCAPE '\'
			ORDER BY timestamp DESC, block_height DESC, id
			LIMIT ? OFFSET ?`, like, like, like, like, limit, offset)
	}
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		require.NoError(t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(t, rows.Err())
	return ids
}

// assertLotteryScopedSearchMatchesOracle compares the scoped repository's
// ListMatching (LIKE path inside the transaction) with the LIKE oracle run on
// the same executor.
func assertLotteryScopedSearchMatchesOracle(t testing.TB, scoped *LotteryRepository, exec lotteryExec, terms []string) {
	t.Helper()
	for _, term := range terms {
		for _, window := range [][2]int{{0, 0}, {5, 5}} {
			limit, offset := window[0], window[1]
			want := lotteryLikeIDsOn(t, exec, term, limit, offset)
			records, err := scoped.ListMatching(term, limit, offset)
			require.NoError(t, err, "scoped ListMatching(%q, %d, %d)", term, limit, offset)
			var got []string
			for _, record := range records {
				got = append(got, record.ID)
			}
			assert.Equal(t, want, got, "term %q window limit=%d offset=%d", term, limit, offset)
		}
	}
}

// TestLotteryCallerTxScopeKeepsReadsOnLike pins the split the write capability
// relies on: the copy inherits the trigger-lifting right but not the index
// read path, because the search probe reads the pooled connection and would
// miss the transaction's uncommitted rows.
func TestLotteryCallerTxScopeKeepsReadsOnLike(t *testing.T) {
	repo := openBulkTestRepository(t)
	tx, err := repo.GetDB().Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })

	scoped := repo.WithTx(tx).(*LotteryRepository)
	assert.True(t, scoped.ftsBulkWritable, "the copy inherits the pool's index as write capability")
	assert.False(t, scoped.ftsAvailable, "reads inside the caller's transaction must stay on LIKE")
}

// TestLotteryBulkSaveBatchInCallerTxCommitsWithOtherWrites drives one bulk
// chunk inside a caller transaction that already wrote to another table and
// writes a lottery record after the chunk. All of it has to commit together:
// the bulk rows, the restored triggers, and the caller's own writes.
func TestLotteryBulkSaveBatchInCallerTxCommitsWithOtherWrites(t *testing.T) {
	repo := openBulkTestRepository(t)
	bootstrap := lotterySearchTriggerSchema(t, repo.GetDB())
	records := bulkLotteryRecords("ctx", 32)

	_, err := repo.GetDB().Exec(`CREATE TABLE tx_side_effects (id INTEGER PRIMARY KEY, note TEXT)`)
	require.NoError(t, err)

	tx, err := repo.GetDB().Begin()
	require.NoError(t, err)
	scoped := repo.WithTx(tx).(*LotteryRepository)
	require.True(t, scoped.usesBulkFTSBatch(records), "32 records take the bulk path in the caller's transaction")

	_, err = tx.Exec(`INSERT INTO tx_side_effects (note) VALUES ('before-chunk')`)
	require.NoError(t, err)

	require.NoError(t, scoped.SaveBatch(records))

	// Inside the transaction: the rows, their index rows and the trigger DDL
	// the chunk dropped are all visible and complete.
	assert.Equal(t, bootstrap, lotterySearchTriggerSchema(t, tx),
		"SaveBatch must restore the triggers before it returns, inside the caller's transaction")
	base, indexed := lotteryRowCounts(t, tx)
	assert.Equal(t, len(records), base)
	assert.Equal(t, base, indexed)

	// A per-record write after the chunk is maintained by the restored
	// triggers, so the caller can keep using the repository in the same
	// transaction.
	late := bulkLotteryRecord("ctx-late", 5000)
	late.ID = "ctx-late-id"
	late.Seed = "caller-tx-needle"
	require.NoError(t, scoped.Save(late))
	base, indexed = lotteryRowCounts(t, tx)
	assert.Equal(t, len(records)+1, base)
	assert.Equal(t, base, indexed, "the restored insert trigger must index the later write")

	// Reads through the scoped repository see the uncommitted chunk via the
	// LIKE path and match the oracle defined on the same transaction.
	assertLotteryScopedSearchMatchesOracle(t, scoped, tx, []string{"Bulk-ctx", "caller-tx-needle"})
	needleRows, err := scoped.ListMatching("caller-tx-needle", 0, 0)
	require.NoError(t, err)
	require.Len(t, needleRows, 1)
	assert.Equal(t, late.ID, needleRows[0].ID)

	_, err = tx.Exec(`INSERT INTO tx_side_effects (note) VALUES ('after-chunk')`)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// After the commit the pool-backed reads use the index and see the same
	// rows; the chunk joined the caller's other writes.
	var sideEffects int
	require.NoError(t, repo.GetDB().QueryRow(`SELECT COUNT(*) FROM tx_side_effects`).Scan(&sideEffects))
	assert.Equal(t, 2, sideEffects)
	base, indexed = lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, len(records)+1, base)
	assert.Equal(t, base, indexed)
	assert.Equal(t, bootstrap, lotterySearchTriggerSchema(t, repo.GetDB()))
	assertLotterySearchMatchesOracle(t, repo, []string{"Bulk-ctx", "caller-tx-needle"})
}

// TestLotteryBulkSaveBatchInCallerTxRollbackUndoesChunkAndDDL proves the
// caller's rollback undoes the chunk rows, its index rows and the trigger DDL.
func TestLotteryBulkSaveBatchInCallerTxRollbackUndoesChunkAndDDL(t *testing.T) {
	repo := openBulkTestRepository(t)
	kept := sampleLotteryRecord("ctx-kept", 1)
	require.NoError(t, repo.Save(kept))
	bootstrap := lotterySearchTriggerSchema(t, repo.GetDB())
	records := bulkLotteryRecords("ctx-rollback", 32)

	tx, err := repo.GetDB().Begin()
	require.NoError(t, err)
	scoped := repo.WithTx(tx).(*LotteryRepository)
	require.NoError(t, scoped.SaveBatch(records))
	base, indexed := lotteryRowCounts(t, tx)
	assert.Equal(t, 1+len(records), base)
	assert.Equal(t, base, indexed)
	require.NoError(t, tx.Rollback())

	base, indexed = lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, 1, base, "the caller's rollback must undo the whole chunk")
	assert.Equal(t, 1, indexed)
	assert.Equal(t, bootstrap, lotterySearchTriggerSchema(t, repo.GetDB()),
		"the rollback must restore the triggers the chunk dropped")
	assertLotterySearchMatchesOracle(t, repo, []string{"ctx-kept", "Bulk-ctx-rollback"})
}

// TestLotteryBulkSaveBatchInCallerTxFailureLeavesTxClean is the safety test the
// savepoint exists for. A chunk fails in the middle of its inserts; the caller
// ignores the error and commits the transaction anyway. Nothing of the chunk
// may reach storage and the committed schema must still carry all three
// maintenance triggers, or every later write would silently stop indexing.
func TestLotteryBulkSaveBatchInCallerTxFailureLeavesTxClean(t *testing.T) {
	repo := openBulkTestRepository(t)
	kept := sampleLotteryRecord("ctx-failure-kept", 1)
	require.NoError(t, repo.Save(kept))
	bootstrap := lotterySearchTriggerSchema(t, repo.GetDB())

	_, err := repo.GetDB().Exec(`CREATE TRIGGER refuse_caller_tx_bulk
		BEFORE INSERT ON lottery_records
		WHEN NEW.id = 'Bulk-fail-ID-007'
		BEGIN SELECT RAISE(ABORT, 'caller tx bulk write refused'); END`)
	require.NoError(t, err)

	tx, err := repo.GetDB().Begin()
	require.NoError(t, err)
	scoped := repo.WithTx(tx).(*LotteryRepository)
	saveErr := scoped.SaveBatch(bulkLotteryRecords("fail", 32))
	require.Error(t, saveErr)
	assert.Contains(t, saveErr.Error(), "caller tx bulk write refused")

	// The failed call left the transaction exactly as it was: no rows, no
	// index rows, the full trigger set. The caller can keep using it.
	base, indexed := lotteryRowCounts(t, tx)
	assert.Equal(t, 1, base, "the failed chunk's prefix must not survive in the caller's transaction")
	assert.Equal(t, 1, indexed)
	assert.Equal(t, bootstrap, lotterySearchTriggerSchema(t, tx),
		"a failed chunk must restore the trigger DDL inside the caller's transaction")

	// A caller write after the failed chunk proves the transaction is still
	// usable, then the caller deliberately swallows the SaveBatch error and
	// commits anyway.
	_, err = tx.Exec(`UPDATE lottery_vrf_keys SET public_key = 'rotated' WHERE record_id = 'ctx-failure-kept'`)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(), "a failed bulk chunk must not poison the caller's transaction")

	base, indexed = lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, 1, base)
	assert.Equal(t, 1, indexed)
	assert.Equal(t, bootstrap, lotterySearchTriggerSchema(t, repo.GetDB()),
		"the committed schema must keep the maintenance triggers even after a swallowed failure")
	assertLotterySearchMatchesOracle(t, repo, []string{"ctx-failure-kept", "Bulk-fail"})

	// Later writes are still maintained by the committed triggers.
	after := sampleLotteryRecord("ctx-failure-after", 2)
	after.Seed = "post-failure-needle"
	require.NoError(t, repo.Save(after))
	assertLotterySearchMatchesOracle(t, repo, []string{"post-failure-needle"})

	// And the same chunk commits once the cause is removed.
	_, err = repo.GetDB().Exec(`DROP TRIGGER refuse_caller_tx_bulk`)
	require.NoError(t, err)
	require.NoError(t, repo.WithTransaction(func(tx *sql.Tx) error {
		return repo.WithTx(tx).(*LotteryRepository).SaveBatch(bulkLotteryRecords("fail", 32))
	}))
	base, indexed = lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, 2+32, base)
	assert.Equal(t, base, indexed)
}

// TestLotteryBulkSaveBatchInCallerTxReplacesRows covers INSERT OR REPLACE and
// the reused-rowid edge inside the caller's transaction: the committed index
// must have exactly one row per base row and the replaced text must leave it.
func TestLotteryBulkSaveBatchInCallerTxReplacesRows(t *testing.T) {
	repo := openBulkTestRepository(t)
	const count = 24

	original := bulkLotteryRecords("ctx-replace", count)
	for i := range original {
		original[i].Seed = fmt.Sprintf("caller-tx-old-%03d", i)
	}
	require.NoError(t, repo.WithTransaction(func(tx *sql.Tx) error {
		return repo.WithTx(tx).(*LotteryRepository).SaveBatch(original)
	}))

	replacements := bulkLotteryRecords("ctx-replace", count)
	for i := range replacements {
		replacements[i].Seed = fmt.Sprintf("caller-tx-new-%03d", i)
		if i%3 == 2 {
			replacements[i].VRFPublicKey = ""
		}
	}
	require.NoError(t, repo.WithTransaction(func(tx *sql.Tx) error {
		return repo.WithTx(tx).(*LotteryRepository).SaveBatch(replacements)
	}))

	base, indexed := lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, count, base)
	assert.Equal(t, count, indexed, "replacing ids in a caller's transaction must keep the index 1:1")
	assertLotterySearchMatchesOracle(t, repo, []string{"caller-tx-old", "caller-tx-new"})
	oldMatches, err := repo.ListMatching("caller-tx-old", 0, 0)
	require.NoError(t, err)
	assert.Empty(t, oldMatches, "the replaced text must leave the index")

	// A stale index row at a rowid the chunk reuses must be cleared by the
	// caller-transaction writer as well: the per-record saves leak it, the
	// delete frees the rowid for the next insert.
	stale := sampleLotteryRecord("ctx-reused-rowid", 9)
	stale.Seed = "stale-caller-tx-text"
	require.NoError(t, repo.Save(stale))
	require.NoError(t, repo.Save(stale))
	_, err = repo.GetDB().Exec(`DELETE FROM lottery_records WHERE id = ?`, stale.ID)
	require.NoError(t, err)

	require.NoError(t, repo.WithTransaction(func(tx *sql.Tx) error {
		return repo.WithTx(tx).(*LotteryRepository).SaveBatch(bulkLotteryRecords("ctx-reuse", ftsBulkMinRecords))
	}))
	var staleRows int
	require.NoError(t, repo.GetDB().QueryRow(
		`SELECT COUNT(*) FROM lottery_records_fts WHERE seed = 'stale-caller-tx-text'`,
	).Scan(&staleRows))
	assert.Zero(t, staleRows, "the caller-transaction bulk path must clear a stale index row at a reused rowid")
	base, indexed = lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, count+ftsBulkMinRecords, base)
	assert.Equal(t, base, indexed)
}

// TestLotteryBulkSaveBatchInCallerTxConcurrent runs several caller transactions
// that each bulk-write a chunk while readers sample the pool. Every reader
// sample must see base == index (uncommitted chunks are invisible), and every
// chunk must commit intact: the dropped triggers of one transaction never
// affect another.
func TestLotteryBulkSaveBatchInCallerTxConcurrent(t *testing.T) {
	repo := openBulkTestRepository(t)
	bootstrap := lotterySearchTriggerSchema(t, repo.GetDB())
	const (
		writers   = 5
		perWriter = ftsBulkMinRecords
	)

	stopReader := make(chan struct{})
	readerErrs := make(chan error, 1)
	var reader sync.WaitGroup
	reader.Add(1)
	go func() {
		defer reader.Done()
		for {
			select {
			case <-stopReader:
				return
			default:
			}
			var base, indexed int
			err := repo.GetDB().QueryRow(
				`SELECT (SELECT COUNT(*) FROM lottery_records), (SELECT COUNT(*) FROM lottery_records_fts)`,
			).Scan(&base, &indexed)
			if err != nil {
				readerErrs <- fmt.Errorf("reader sample: %w", err)
				return
			}
			if base != indexed {
				readerErrs <- fmt.Errorf("reader saw base=%d indexed=%d", base, indexed)
				return
			}
		}
	}()

	errs := make(chan error, writers)
	var wg sync.WaitGroup
	wg.Add(writers)
	for writer := 0; writer < writers; writer++ {
		go func(writer int) {
			defer wg.Done()
			err := repo.WithTransaction(func(tx *sql.Tx) error {
				return repo.WithTx(tx).(*LotteryRepository).SaveBatch(
					bulkLotteryRecords(fmt.Sprintf("ctx-concurrent-%d", writer), perWriter))
			})
			if err != nil {
				errs <- fmt.Errorf("writer %d: %w", writer, err)
			}
		}(writer)
	}
	wg.Wait()
	close(stopReader)
	reader.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	select {
	case err := <-readerErrs:
		require.NoError(t, err)
	default:
	}

	base, indexed := lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, writers*perWriter, base)
	assert.Equal(t, base, indexed)
	assert.Equal(t, bootstrap, lotterySearchTriggerSchema(t, repo.GetDB()),
		"concurrent caller transactions must leave exactly the bootstrap trigger DDL")
	assertLotterySearchMatchesOracle(t, repo, []string{"ctx-concurrent-0", "ctx-concurrent-4"})

	// A per-record write after the concurrent chunks is still indexed by the
	// committed triggers.
	late := sampleLotteryRecord("ctx-concurrent-late", 1)
	late.Seed = "concurrent-late-needle"
	require.NoError(t, repo.Save(late))
	assertLotterySearchMatchesOracle(t, repo, []string{"concurrent-late-needle"})

	// The bulk path in a caller's transaction must not weaken the all-or-
	// nothing contract: a rollback leaves no trace, including the DDL.
	errRollback := errors.New("caller rolled back")
	err := repo.WithTransaction(func(tx *sql.Tx) error {
		if err := repo.WithTx(tx).(*LotteryRepository).SaveBatch(bulkLotteryRecords("ctx-concurrent-rb", perWriter)); err != nil {
			return err
		}
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
	base, indexed = lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, writers*perWriter+1, base, "the rolled-back chunk must not commit")
	assert.Equal(t, base, indexed)
}
