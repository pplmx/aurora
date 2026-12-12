package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pplmx/aurora/internal/domain/lottery"
)

func openBulkTestRepository(t *testing.T) *LotteryRepository {
	t.Helper()
	repo, err := NewLotteryRepository(filepath.Join(t.TempDir(), "bulk.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = repo.Close() })
	return repo
}

// bulkLotteryRecord builds a record whose searchable columns cover the shapes
// the index has to fold exactly like LIKE: mixed ASCII case (SQLite's lower()
// only folds ASCII), an underscore and a percent sign (LIKE wildcards), a
// backslash (the LIKE escape), non-ASCII text and JSON-escaped arrays. Every
// fourth record has no VRF public key so the keyless delete branch runs too.
func bulkLotteryRecord(prefix string, i int) *lottery.LotteryRecord {
	number := fmt.Sprintf("%03d", i)
	seed := fmt.Sprintf("Bulk-%s-%s-Seed", prefix, number)
	switch i % 5 {
	case 3:
		seed += "-100%"
	case 4:
		seed += `-a\b`
	}
	record := &lottery.LotteryRecord{
		ID:              fmt.Sprintf("Bulk-%s-ID-%s", prefix, number),
		BlockHeight:     int64(i + 1),
		Seed:            seed,
		Participants:    []string{"Alice_" + number, "bob"},
		Winners:         []string{"winner-中-" + number, "café"},
		WinnerAddresses: []string{lottery.NameToAddress("alice" + number)},
		VRFProof:        "0xproof-" + number,
		VRFOutput:       "0xoutput-" + number,
		VRFPublicKey:    "public-key-" + number,
		Timestamp:       1_700_000_000 + int64(i),
		Verified:        i%2 == 0,
	}
	if i%4 == 3 {
		record.VRFPublicKey = ""
	}
	return record
}

// bulkLotteryRecords builds n records with one prefix.
func bulkLotteryRecords(prefix string, n int) []*lottery.LotteryRecord {
	records := make([]*lottery.LotteryRecord, n)
	for i := range records {
		records[i] = bulkLotteryRecord(prefix, i)
	}
	return records
}

// lotteryRowCounts reads the base and index row counts through exec, so the
// same helper can look inside a transaction and at the committed state.
func lotteryRowCounts(t testing.TB, exec lotteryExec) (base, indexed int) {
	t.Helper()
	require.NoError(t, exec.QueryRow(
		`SELECT (SELECT COUNT(*) FROM lottery_records), (SELECT COUNT(*) FROM lottery_records_fts)`,
	).Scan(&base, &indexed))
	return base, indexed
}

// lotterySearchTriggerSchema snapshots the committed lottery FTS trigger DDL,
// keyed by name. A fresh repository builds it in ensureSearchIndex, so the
// snapshot is the bootstrap schema the bulk path has to restore.
func lotterySearchTriggerSchema(t testing.TB, exec lotteryExec) map[string]string {
	t.Helper()
	rows, err := exec.Query(`SELECT name, sql FROM sqlite_master
		WHERE type = 'trigger' AND name LIKE 'lottery_records_fts_%' ORDER BY name`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	schema := map[string]string{}
	for rows.Next() {
		var name, text string
		require.NoError(t, rows.Scan(&name, &text))
		schema[name] = text
	}
	require.NoError(t, rows.Err())
	return schema
}

// lotteryLikeOracleIDs runs the LIKE query ListMatching replaced and returns
// the ids in the repository's documented order. The search index must return
// exactly this list; the existing rapid oracle covers Save, this one lets the
// deterministic batch tests assert the same contract.
func lotteryLikeOracleIDs(t testing.TB, repo *LotteryRepository, term string, limit, offset int) []string {
	t.Helper()
	if limit <= 0 {
		limit = -1
	}
	if offset < 0 {
		offset = 0
	}
	like, ok := likeContains(term)
	var rows *sql.Rows
	var err error
	if !ok {
		rows, err = repo.GetDB().Query(`
			SELECT id FROM lottery_records
			ORDER BY timestamp DESC, block_height DESC, id
			LIMIT ? OFFSET ?`, limit, offset)
	} else {
		rows, err = repo.GetDB().Query(`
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

// assertLotterySearchMatchesOracle compares ListMatching with the LIKE oracle
// over several windows, including a page and a non-zero offset.
func assertLotterySearchMatchesOracle(t testing.TB, repo *LotteryRepository, terms []string) {
	t.Helper()
	for _, term := range terms {
		for _, window := range [][2]int{{0, 0}, {10, 0}, {5, 5}} {
			limit, offset := window[0], window[1]
			want := lotteryLikeOracleIDs(t, repo, term, limit, offset)
			records, err := repo.ListMatching(term, limit, offset)
			require.NoError(t, err, "ListMatching(%q, %d, %d)", term, limit, offset)
			var got []string
			for _, record := range records {
				got = append(got, record.ID)
			}
			assert.Equal(t, want, got, "term %q window limit=%d offset=%d", term, limit, offset)
		}
	}
}

// bulkSearchTerms exercises the indexed and plain-LIKE halves of the search
// decision: ASCII-folded words, wildcard/escape bytes, non-ASCII text, a short
// term and a NUL term (both fall back to LIKE), a column search must not touch,
// and the blank term.
func bulkSearchTerms() []string {
	return []string{
		"bulk", "BULK", "Bulk",
		"100%", "%", "_", `a\b`, `\`,
		"alice_", "中", "café",
		"ab", "seed-\x00",
		"0xproof-", "no-such-draw",
		"", "   ",
	}
}

// TestLotteryBulkSaveBatchMatchesPerRecordPath writes the same records through
// the per-record and bulk paths and requires every stored column and every
// search result to be identical. The bulk path has its own insert, key and
// index statements; this is the behavioural pin that they encode exactly what
// saveLotteryRecord encodes.
func TestLotteryBulkSaveBatchMatchesPerRecordPath(t *testing.T) {
	const count = 40
	records := bulkLotteryRecords("match", count)

	perRecord := openBulkTestRepository(t)
	for start := 0; start < count; start += ftsBulkMinRecords - 1 {
		end := min(start+ftsBulkMinRecords-1, count)
		require.NoError(t, perRecord.SaveBatch(records[start:end]), "per-record chunk %d", start)
	}

	bulk := openBulkTestRepository(t)
	require.NoError(t, bulk.SaveBatch(records))

	for i, record := range records {
		want, err := perRecord.GetByID(record.ID)
		require.NoError(t, err, "per-record read of record %d", i)
		got, err := bulk.GetByID(record.ID)
		require.NoError(t, err, "bulk read of record %d", i)
		assert.Equal(t, want, got, "record %d (%s) must be stored identically", i, record.ID)
	}

	base, indexed := lotteryRowCounts(t, bulk.GetDB())
	assert.Equal(t, count, base)
	assert.Equal(t, count, indexed, "one index row per base row")

	assertLotterySearchMatchesOracle(t, perRecord, bulkSearchTerms())
	assertLotterySearchMatchesOracle(t, bulk, bulkSearchTerms())
}

// TestLotteryBulkSaveBatchReplacementDoesNotLeakIndexRows pins the step the
// prototype found necessary: with the triggers lifted, INSERT OR REPLACE no
// longer deletes the replaced row's index row, so the bulk path has to clear it.
// Without that step the FTS table grows by one row per rewrite and the index
// and base table disagree even though search still returns the right rows.
func TestLotteryBulkSaveBatchReplacementDoesNotLeakIndexRows(t *testing.T) {
	repo := openBulkTestRepository(t)
	const count = 24

	original := bulkLotteryRecords("replace", count)
	for i := range original {
		original[i].Seed = fmt.Sprintf("old-only-%03d", i)
	}
	for start := 0; start < count; start += ftsBulkMinRecords - 1 {
		end := min(start+ftsBulkMinRecords-1, count)
		require.NoError(t, repo.SaveBatch(original[start:end]))
	}

	replacements := bulkLotteryRecords("replace", count)
	for i := range replacements {
		replacements[i].Seed = fmt.Sprintf("new-only-%03d", i)
		if i%3 == 2 {
			replacements[i].VRFPublicKey = ""
		}
	}
	require.NoError(t, repo.SaveBatch(replacements))

	base, indexed := lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, count, base)
	assert.Equal(t, count, indexed, "replacing an id must not add a second index row")

	for i, record := range replacements {
		stored, err := repo.GetByID(record.ID)
		require.NoError(t, err)
		assert.Equal(t, record.Seed, stored.Seed, "record %d takes the replacement", i)
		assert.Equal(t, record.VRFPublicKey, stored.VRFPublicKey, "record %d key branch", i)
	}

	assertLotterySearchMatchesOracle(t, repo, []string{"old-only", "new-only", "replace"})
	oldMatches, err := repo.ListMatching("old-only", 0, 0)
	require.NoError(t, err)
	assert.Empty(t, oldMatches, "a replaced seed must leave the index")

	// A second rewrite of the same ids through the bulk path must keep the 1:1
	// invariant too; the leak this test pins grew with every replacement.
	require.NoError(t, repo.SaveBatch(replacements))
	base, indexed = lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, count, base)
	assert.Equal(t, count, indexed)
}

// TestLotteryBulkSaveBatchReindexesReusedRowIDs covers the rowid-reuse edge the
// trigger path handles for free. The per-record INSERT OR REPLACE leaves a
// stale index row for the replaced rowid (REPLACE's implicit delete does not
// fire the delete trigger), and deleting the live row frees that rowid for the
// next insert. The trigger path overwrites the stale index row; the bulk
// backfill's NOT IN would skip it and leave the new draw searchable only by the
// old text, so the bulk path clears the written rowids before the backfill.
func TestLotteryBulkSaveBatchReindexesReusedRowIDs(t *testing.T) {
	repo := openBulkTestRepository(t)

	replaced := sampleLotteryRecord("reused-rowid-old", 1)
	replaced.Seed = "stale-index-text"
	require.NoError(t, repo.Save(replaced))
	require.NoError(t, repo.Save(replaced), "a second per-record save leaks the old rowid's index row")
	_, err := repo.GetDB().Exec(`DELETE FROM lottery_records WHERE id = ?`, replaced.ID)
	require.NoError(t, err)

	// The base table is empty, so the chunk's first insert gets rowid 1, where
	// the leaked index row sits.
	records := bulkLotteryRecords("reuse", ftsBulkMinRecords)
	require.NoError(t, repo.SaveBatch(records))

	var stale int
	require.NoError(t, repo.GetDB().QueryRow(
		`SELECT COUNT(*) FROM lottery_records_fts WHERE rowid = 1 AND seed = 'stale-index-text'`,
	).Scan(&stale))
	assert.Zero(t, stale, "the bulk backfill must replace the stale index row at a reused rowid")

	base, indexed := lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, len(records), base)
	assert.Equal(t, base, indexed)
	assertLotterySearchMatchesOracle(t, repo, []string{
		"Bulk-reuse-000", "stale-index-text", "Bulk-reuse",
	})
}

// TestLotteryBulkSaveBatchRestoresTriggersForLaterWrites proves the committed
// schema is the bootstrap one (same names and same SQL text) and that INSERT,
// UPDATE and DELETE after a bulk chunk are maintained by the restored triggers
// like any other write.
func TestLotteryBulkSaveBatchRestoresTriggersForLaterWrites(t *testing.T) {
	repo := openBulkTestRepository(t)
	bootstrap := lotterySearchTriggerSchema(t, repo.GetDB())
	require.Len(t, bootstrap, 3, "the bootstrap path installs the three triggers")

	require.NoError(t, repo.SaveBatch(bulkLotteryRecords("trigger", 32)))
	assert.Equal(t, bootstrap, lotterySearchTriggerSchema(t, repo.GetDB()),
		"the bulk path must restore exactly the DDL ensureSearchIndex installs")

	searchedIDs := func(term string) []string {
		t.Helper()
		records, err := repo.ListMatching(term, 0, 0)
		require.NoError(t, err)
		ids := make([]string, len(records))
		for i, record := range records {
			ids[i] = record.ID
		}
		return ids
	}

	late := bulkLotteryRecord("late", 9)
	late.ID = "late-write-id"
	late.Seed = "Latent-Needle-中"
	require.NoError(t, repo.Save(late))
	assert.Equal(t, []string{late.ID}, searchedIDs("latent-needle"))

	_, err := repo.GetDB().Exec(`UPDATE lottery_records SET seed = 'renamed-after-bulk' WHERE id = ?`, late.ID)
	require.NoError(t, err)
	assert.Empty(t, searchedIDs("latent-needle"), "the update trigger must remove the old index text")
	assert.Equal(t, []string{late.ID}, searchedIDs("renamed-after-bulk"))

	_, err = repo.GetDB().Exec(`DELETE FROM lottery_records WHERE id = ?`, late.ID)
	require.NoError(t, err)
	assert.Empty(t, searchedIDs("renamed-after-bulk"), "the delete trigger must remove the index row")

	base, indexed := lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, 32, base)
	assert.Equal(t, base, indexed)
	assert.Equal(t, bootstrap, lotterySearchTriggerSchema(t, repo.GetDB()))
}

// TestLotteryBulkSaveBatchRollsBackRecordsAndTriggers fails a bulk chunk in the
// middle of its inserts and requires the transaction to commit nothing: the
// rows written before the failure, the dropped triggers and the index stay at
// the previous state. Dropping the injected trigger then commits the complete
// chunk, which is the "old state or complete chunk" contract the import
// fallback depends on.
func TestLotteryBulkSaveBatchRollsBackRecordsAndTriggers(t *testing.T) {
	repo := openBulkTestRepository(t)
	kept := bulkLotteryRecords("kept", 3)
	require.NoError(t, repo.SaveBatch(kept))
	bootstrap := lotterySearchTriggerSchema(t, repo.GetDB())

	_, err := repo.GetDB().Exec(`CREATE TRIGGER refuse_bulk_boom
		BEFORE INSERT ON lottery_records
		WHEN NEW.id = 'Bulk-fail-ID-007'
		BEGIN SELECT RAISE(ABORT, 'bulk write refused'); END`)
	require.NoError(t, err)

	records := bulkLotteryRecords("fail", 32)
	err = repo.SaveBatch(records)
	require.Error(t, err)
	require.Contains(t, err.Error(), "bulk write refused")

	base, indexed := lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, 3, base, "a failed chunk must not commit its prefix")
	assert.Equal(t, 3, indexed, "a failed chunk must leave the index untouched")
	assert.Equal(t, bootstrap, lotterySearchTriggerSchema(t, repo.GetDB()),
		"a failed chunk must restore the triggers it dropped")

	for _, record := range kept {
		stored, readErr := repo.GetByID(record.ID)
		require.NoError(t, readErr, "the previous state must survive")
		assert.Equal(t, record.Seed, stored.Seed)
	}
	assertLotterySearchMatchesOracle(t, repo, []string{"Bulk-kept", "Bulk-fail"})

	_, err = repo.GetDB().Exec(`DROP TRIGGER refuse_bulk_boom`)
	require.NoError(t, err)
	require.NoError(t, repo.SaveBatch(records), "retrying the chunk must commit all of it")

	base, indexed = lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, 3+len(records), base)
	assert.Equal(t, base, indexed)
	assert.Equal(t, bootstrap, lotterySearchTriggerSchema(t, repo.GetDB()))
	assertLotterySearchMatchesOracle(t, repo, []string{"Bulk-kept", "Bulk-fail"})
}

// TestLotteryBulkSaveBatchCommitsRowsAndDDLTogether drives the bulk writer in a
// caller-owned transaction: inside it the rows, index and recreated triggers
// are all visible, and a rollback undoes all three. That is the same atomicity
// a failed SaveBatch relies on; this test can assert the complete-chunk state
// directly because it controls the commit.
func TestLotteryBulkSaveBatchCommitsRowsAndDDLTogether(t *testing.T) {
	repo := openBulkTestRepository(t)
	bootstrap := lotterySearchTriggerSchema(t, repo.GetDB())
	records := bulkLotteryRecords("txn", 20)

	tx, err := repo.GetDB().Begin()
	require.NoError(t, err)
	require.NoError(t, bulkSaveLotteryRecords(tx, records))

	base, indexed := lotteryRowCounts(t, tx)
	assert.Equal(t, len(records), base, "the complete chunk is visible inside the transaction")
	assert.Equal(t, base, indexed)
	assert.Equal(t, bootstrap, lotterySearchTriggerSchema(t, tx))

	require.NoError(t, tx.Rollback())
	base, indexed = lotteryRowCounts(t, repo.GetDB())
	assert.Zero(t, base, "rollback removes the chunk")
	assert.Zero(t, indexed)
	assert.Equal(t, bootstrap, lotterySearchTriggerSchema(t, repo.GetDB()),
		"rollback restores the triggers the transaction dropped")

	require.NoError(t, repo.SaveBatch(records))
	base, indexed = lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, len(records), base)
	assert.Equal(t, base, indexed)
}

// TestLotterySaveBatchRouting pins the path-selection rule: a repository with
// the index and at least ftsBulkMinRecords records takes the bulk path, whether
// it opens its own transaction or inherits a caller's; small chunks and
// repositories without the index keep the per-record path whose commit/rollback
// behaviour the import fallback was tested against.
func TestLotterySaveBatchRouting(t *testing.T) {
	repo := openBulkTestRepository(t)
	large := bulkLotteryRecords("route", ftsBulkMinRecords)
	small := bulkLotteryRecords("route-small", ftsBulkMinRecords-1)

	assert.True(t, repo.usesBulkFTSBatch(large), "16 records on a pool-backed indexed repository")
	assert.False(t, repo.usesBulkFTSBatch(small), "15 records stay on the per-record path")
	assert.False(t, repo.usesBulkFTSBatch(nil), "an empty chunk opens no bulk transaction")
	assert.False(t, (&LotteryRepository{db: repo.GetDB()}).usesBulkFTSBatch(large),
		"a repository without the index keeps the per-record path")

	// A caller-transaction handle inherits the pool's index as write
	// capability: it may lift the triggers inside a savepoint of tx. The
	// rollback immediately after the checks keeps the write lock from blocking
	// the pool-backed calls below.
	tx, err := repo.GetDB().Begin()
	require.NoError(t, err)
	scoped := repo.WithTx(tx).(*LotteryRepository)
	assert.True(t, scoped.usesBulkFTSBatch(large),
		"a caller-transaction handle whose pool built the index may run the bulk writer")
	assert.False(t, scoped.usesBulkFTSBatch(small), "15 records stay on the per-record path in tx")
	assert.False(t, (&LotteryRepository{db: repo.GetDB(), exec: tx}).usesBulkFTSBatch(large),
		"a caller-transaction handle without the pool's index keeps the per-record path")
	require.NoError(t, tx.Rollback())

	// Both branches still satisfy the same contract.
	require.NoError(t, repo.SaveBatch(small))
	require.NoError(t, repo.SaveBatch(large))
	base, indexed := lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, ftsBulkMinRecords-1+ftsBulkMinRecords, base)
	assert.Equal(t, base, indexed)
	assert.Len(t, lotterySearchTriggerSchema(t, repo.GetDB()), 3)
	assertLotterySearchMatchesOracle(t, repo, []string{"Bulk-route"})
}

// TestLotterySaveBatchWithTxLargeChunk covers the caller-transaction bulk path:
// the writes join the caller's transaction and commit or roll back with it,
// never opening their own.
func TestLotterySaveBatchWithTxLargeChunk(t *testing.T) {
	repo := openBulkTestRepository(t)
	records := bulkLotteryRecords("caller", 20)

	require.NoError(t, repo.WithTransaction(func(tx *sql.Tx) error {
		scoped := repo.WithTx(tx).(*LotteryRepository)
		require.True(t, scoped.usesBulkFTSBatch(records),
			"the caller-transaction handle must take the bulk path and restore the triggers")
		return scoped.SaveBatch(records)
	}))
	base, indexed := lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, len(records), base)
	assert.Equal(t, base, indexed)
	assert.Len(t, lotterySearchTriggerSchema(t, repo.GetDB()), 3)
	assertLotterySearchMatchesOracle(t, repo, []string{"Bulk-caller"})

	rolledBack := bulkLotteryRecords("caller-rollback", 20)
	errRollback := errors.New("caller rolled back")
	err := repo.WithTransaction(func(tx *sql.Tx) error {
		if err := repo.WithTx(tx).(*LotteryRepository).SaveBatch(rolledBack); err != nil {
			return err
		}
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
	base, indexed = lotteryRowCounts(t, repo.GetDB())
	assert.Equal(t, len(records), base, "the caller's rollback must undo the chunk")
	assert.Equal(t, base, indexed)
}

// TestLotteryBulkSaveBatchConcurrentReadersAndWriters runs bulk chunks while a
// second writer competes for the write lock and a reader samples the two row
// counts. Every sample must see base == index: WAL readers see a committed
// snapshot, and the bulk transaction publishes rows, index and triggers
// together. The competing writer waits for the lock and then writes normally.
func TestLotteryBulkSaveBatchConcurrentReadersAndWriters(t *testing.T) {
	repo := openBulkTestRepository(t)
	const (
		chunks   = 4
		perChunk = 64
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

	writerErrs := make(chan error, 2)
	var writers sync.WaitGroup
	writers.Add(2)
	go func() {
		defer writers.Done()
		for chunk := 0; chunk < chunks; chunk++ {
			if err := repo.SaveBatch(bulkLotteryRecords(fmt.Sprintf("writer-a-%d", chunk), perChunk)); err != nil {
				writerErrs <- fmt.Errorf("writer a chunk %d: %w", chunk, err)
				return
			}
		}
	}()
	go func() {
		defer writers.Done()
		if err := repo.SaveBatch(bulkLotteryRecords("writer-b", ftsBulkMinRecords)); err != nil {
			writerErrs <- fmt.Errorf("writer b: %w", err)
		}
	}()
	writers.Wait()
	close(stopReader)
	reader.Wait()

	select {
	case err := <-readerErrs:
		require.NoError(t, err)
	default:
	}
	close(writerErrs)
	for err := range writerErrs {
		require.NoError(t, err)
	}

	total := chunks*perChunk + ftsBulkMinRecords
	base, indexed := lotteryRowCounts(t, repo.GetDB())
	require.Equal(t, total, base)
	require.Equal(t, base, indexed)
	assert.Len(t, lotterySearchTriggerSchema(t, repo.GetDB()), 3)
	assertLotterySearchMatchesOracle(t, repo, []string{"Bulk-writer-a", "Bulk-writer-b"})
}
