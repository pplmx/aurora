package sqlite

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pplmx/aurora/internal/domain/lottery"
)

// TestLotteryBulkSaveBatchChunkLocalIndexClearsStaleReusedRowID builds the
// legacy stale-index state the second delete pass exists for (a deleted base
// rowid whose index row survived, which older per-record writes could leave
// behind) and lets the chunk reuse that rowid. The chunk-local INSERT would hit
// the stale FTS row as a duplicate rowid; clearing the written rowids first must
// leave exactly the new text indexed.
func TestLotteryBulkSaveBatchChunkLocalIndexClearsStaleReusedRowID(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "reused-rowid.db")
	repo, err := NewLotteryRepository(dbPath)
	require.NoError(t, err)

	stale := bulkLotteryRecord("stale", 0)
	stale.Seed = "stale-reused-rowid-text"
	require.NoError(t, repo.Save(stale))

	// Drop only the delete trigger and remove the base row: the index row at
	// rowid 1 survives, which is the state an older per-record replacement could
	// leave and which ensureSearchIndex does not remove (it only fills misses).
	_, err = repo.GetDB().Exec(`DROP TRIGGER lottery_records_fts_ad`)
	require.NoError(t, err)
	_, err = repo.GetDB().Exec(`DELETE FROM lottery_records WHERE id = ?`, stale.ID)
	require.NoError(t, err)
	require.NoError(t, repo.Close())

	// Reopening restores the trigger and runs the bootstrap backfill, but it
	// only inserts missing index rows; the stale row at the freed rowid stays.
	repo, err = NewLotteryRepository(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = repo.Close() })
	var staleRows int
	require.NoError(t, repo.GetDB().QueryRow(
		`SELECT COUNT(*) FROM lottery_records_fts WHERE rowid = 1 AND seed = 'stale-reused-rowid-text'`,
	).Scan(&staleRows))
	require.Equal(t, 1, staleRows, "the test must start from a stale index row")

	records := bulkLotteryRecords("reuse", ftsBulkMinRecords)
	require.NoError(t, repo.SaveBatch(records))

	base, indexed := lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, len(records), base)
	assert.Equal(t, base, indexed, "the reused rowid must hold one index row, not two")
	assert.Len(t, lotterySearchTriggerSchema(t, repo.GetDB()), 3)
	assertLotteryIndexMatchesBase(t, repo.GetDB())
	assertLotterySearchMatchesOracle(t, repo, []string{"Bulk-reuse", "stale-reused-rowid-text"})
}

// assertLotteryIndexMatchesBase checks the 1:1 invariant the bulk path is
// responsible for in both directions: every base row has exactly one index row,
// that row is the trigger's SQL LOWER projection of the base row, and no index row
// outlives its base row. It fails if the chunk-local backfill skips a written
// row, indexes a row outside the chunk it touched, or keeps stale text.
func assertLotteryIndexMatchesBase(t testing.TB, exec lotteryExec) {
	t.Helper()
	base, indexed := lotteryRowCounts(t, exec)
	assert.Equal(t, base, indexed, "one index row per base row")

	var missing, mismatched, orphans int
	require.NoError(t, exec.QueryRow(`
		SELECT COUNT(*) FROM lottery_records l
		WHERE NOT EXISTS (SELECT 1 FROM lottery_records_fts f WHERE f.rowid = l.rowid)`,
	).Scan(&missing))
	assert.Zero(t, missing, "every base row must have an index row")

	require.NoError(t, exec.QueryRow(`
		SELECT COUNT(*) FROM lottery_records l
		JOIN lottery_records_fts f ON f.rowid = l.rowid
		WHERE f.id <> lower(l.id)
		   OR f.seed <> lower(l.seed)
		   OR f.participants <> lower(l.participants)
		   OR f.winners <> lower(l.winners)`,
	).Scan(&mismatched))
	assert.Zero(t, mismatched, "the index text must equal the trigger's SQL LOWER projection")

	require.NoError(t, exec.QueryRow(`
		SELECT COUNT(*) FROM lottery_records_fts f
		WHERE NOT EXISTS (SELECT 1 FROM lottery_records l WHERE l.rowid = f.rowid)`,
	).Scan(&orphans))
	assert.Zero(t, orphans, "the index must not keep a row for a base rowid that is gone")
}

// TestLotteryBulkSaveBatchIndexesOnlyTheChunk pins the chunk-local backfill
// against a non-empty history: after a bulk chunk, the chunk's rows and the
// previously indexed rows still form one correct index row each. The old
// backfill found the chunk's rows by excluding every already-indexed rowid;
// this test exercises both sides of that boundary.
func TestLotteryBulkSaveBatchIndexesOnlyTheChunk(t *testing.T) {
	repo := openBulkTestRepository(t)

	history := bulkLotteryRecords("history", 8)
	for _, record := range history {
		require.NoError(t, repo.Save(record))
	}
	triggersBefore := lotterySearchTriggerSchema(t, repo.GetDB())
	assertLotteryIndexMatchesBase(t, repo.GetDB())

	chunk := bulkLotteryRecords("chunk", 32)
	require.NoError(t, repo.SaveBatch(chunk))

	base, indexed := lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, len(history)+len(chunk), base)
	assert.Equal(t, base, indexed, "the bulk path must index exactly its own rows, once")
	assert.Equal(t, triggersBefore, lotterySearchTriggerSchema(t, repo.GetDB()),
		"the chunk-local backfill must still restore the bootstrap triggers")
	assertLotteryIndexMatchesBase(t, repo.GetDB())

	assertLotterySearchMatchesOracle(t, repo, []string{
		"Bulk-history", "Bulk-chunk", "Bulk-chunk-ID-031", "Bulk-history-ID-000",
	})
}

// TestLotteryBulkSaveBatchChunkLocalIndexDeduplicatesIDs covers a chunk whose
// slice repeats ids. INSERT OR REPLACE collapses those writes to the last
// record, so the id-to-rowid resolution must index that surviving row once, with
// the last record's text and without a duplicate index row for the overwritten
// ones.
func TestLotteryBulkSaveBatchChunkLocalIndexDeduplicatesIDs(t *testing.T) {
	repo := openBulkTestRepository(t)
	const unique = ftsBulkMinRecords

	records := make([]*lottery.LotteryRecord, 0, unique+4)
	for i := 0; i < unique; i++ {
		records = append(records, bulkLotteryRecord("dupe", i))
	}
	for i := 0; i < 4; i++ {
		updated := bulkLotteryRecord("dupe", i)
		updated.Seed = fmt.Sprintf("dupe-last-seed-%02d", i)
		records = append(records, updated)
	}

	require.NoError(t, repo.SaveBatch(records))

	base, indexed := lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, unique, base, "duplicate ids collapse to one base row")
	assert.Equal(t, base, indexed, "a repeated id must not add a second index row")
	assertLotteryIndexMatchesBase(t, repo.GetDB())

	stored, err := repo.GetByID(records[0].ID)
	require.NoError(t, err)
	assert.Equal(t, "dupe-last-seed-00", stored.Seed, "the last record in the chunk wins")

	assertLotterySearchMatchesOracle(t, repo, []string{
		"dupe-last-seed-00", "dupe-last-seed-03", "Bulk-dupe",
	})
	overwritten, err := repo.ListMatching("Bulk-dupe-000-Seed", 0, 0)
	require.NoError(t, err)
	assert.Empty(t, overwritten, "the overwritten seed must not stay searchable")
}

// TestLotteryBulkSaveBatchChunkLocalIndexBatchesLargeChunks drives a chunk larger
// than one statement's parameter bound, so both the id resolution and the index
// insert split into several statements. The 1:1 invariant and the search oracle
// must hold across those boundaries.
func TestLotteryBulkSaveBatchChunkLocalIndexBatchesLargeChunks(t *testing.T) {
	repo := openBulkTestRepository(t)
	count := 2*ftsBulkIDsPerStatement + 7
	records := bulkLotteryRecords("large", count)

	require.NoError(t, repo.SaveBatch(records))

	base, indexed := lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, count, base)
	assert.Equal(t, base, indexed, "every statement batch must add its rows exactly once")
	assertLotteryIndexMatchesBase(t, repo.GetDB())
	assert.Len(t, lotterySearchTriggerSchema(t, repo.GetDB()), 3,
		"a multi-statement chunk must restore the triggers too")

	assertLotterySearchMatchesOracle(t, repo, []string{
		"Bulk-large", "Bulk-large-ID-000", fmt.Sprintf("Bulk-large-ID-%03d", count-1),
	})
}

// TestLotteryBulkSaveBatchChunkLocalIndexKeepsLaterTriggerWrites proves the
// chunk-local index rows are the same rows the triggers maintain afterwards: an
// UPDATE of a chunk row leaves no stale text and no duplicate index row behind,
// and a DELETE removes the row's index entry.
func TestLotteryBulkSaveBatchChunkLocalIndexKeepsLaterTriggerWrites(t *testing.T) {
	repo := openBulkTestRepository(t)
	records := bulkLotteryRecords("after", 32)
	require.NoError(t, repo.SaveBatch(records))
	assertLotteryIndexMatchesBase(t, repo.GetDB())

	target := records[len(records)/2]
	_, err := repo.GetDB().Exec(
		`UPDATE lottery_records SET seed = 'post-bulk-trigger-needle' WHERE id = ?`, target.ID)
	require.NoError(t, err)
	assertLotteryIndexMatchesBase(t, repo.GetDB())

	before, err := repo.ListMatching("Bulk-after-016-Seed", 0, 0)
	require.NoError(t, err)
	assert.Empty(t, before, "the update trigger must drop the old index text")
	found, err := repo.ListMatching("post-bulk-trigger-needle", 0, 0)
	require.NoError(t, err)
	require.Len(t, found, 1)
	assert.Equal(t, target.ID, found[0].ID)

	_, err = repo.GetDB().Exec(`DELETE FROM lottery_records WHERE id = ?`, target.ID)
	require.NoError(t, err)
	assertLotteryIndexMatchesBase(t, repo.GetDB())
}
