package lotteryapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pplmx/aurora/internal/domain/lottery"
	"github.com/pplmx/aurora/internal/infra/sqlite"
)

// The real repository must implement the optional capability; otherwise every
// CLI and desktop import silently keeps one transaction per record.
var _ batchWriter = (*sqlite.LotteryRepository)(nil)

var errImportWriteRefused = errors.New("import write refused")

// legacyImportRepo is a Repository without SaveBatch. It records which writes
// reached Save and can refuse a save or a read by record id, so per-record
// write/read accounting is observable and the batch path can be compared with
// the exact sequential semantics.
type legacyImportRepo struct {
	emptyLotteryRepo
	records   []*lottery.LotteryRecord
	saveCalls int
	failSaves map[string]struct{}
	failReads map[string]error
}

var _ lottery.Repository = (*legacyImportRepo)(nil)

func newLegacyImportRepo() *legacyImportRepo {
	return &legacyImportRepo{
		failSaves: map[string]struct{}{},
		failReads: map[string]error{},
	}
}

func (r *legacyImportRepo) Save(record *lottery.LotteryRecord) error {
	r.saveCalls++
	if _, fail := r.failSaves[record.ID]; fail {
		return errImportWriteRefused
	}
	r.records = append(r.records, record)
	return nil
}

func (r *legacyImportRepo) GetByID(id string) (*lottery.LotteryRecord, error) {
	if err := r.failReads[id]; err != nil {
		return nil, err
	}
	for _, record := range r.records {
		if record.ID == id {
			return record, nil
		}
	}
	return nil, lottery.ErrNotFound
}

// batchImportRepo adds the optional SaveBatch capability on top of the same
// storage as legacyImportRepo. A failing batch writes nothing: it returns
// before appending, which is the all-or-nothing contract ImportRecords relies
// on when it replays the document sequentially.
type batchImportRepo struct {
	*legacyImportRepo
	batchCalls int
	batchSizes []int
	failBatch  map[string]struct{}
}

var _ batchWriter = (*batchImportRepo)(nil)

func newBatchImportRepo() *batchImportRepo {
	return &batchImportRepo{
		legacyImportRepo: newLegacyImportRepo(),
		failBatch:        map[string]struct{}{},
	}
}

func (r *batchImportRepo) SaveBatch(records []*lottery.LotteryRecord) error {
	r.batchCalls++
	r.batchSizes = append(r.batchSizes, len(records))
	for _, record := range records {
		if _, fail := r.failBatch[record.ID]; fail {
			return errImportWriteRefused
		}
	}
	r.records = append(r.records, records...)
	return nil
}

// batchGenuineRecord produces a draw with a real VRF proof under a distinct
// seed, so it passes the same Validate and VerifyRecord checks a production
// export does.
func batchGenuineRecord(t *testing.T, seed string, blockHeight int64) lottery.LotteryRecord {
	t.Helper()
	participants := []string{"Alice", "Bob", "Carol"}
	winners, addresses, output, proof, publicKey, err := lottery.NewService().DrawWinners(participants, seed, 2)
	require.NoError(t, err)
	record := lottery.CreateLotteryRecord(seed, participants, winners, addresses, output, proof, publicKey, blockHeight)
	return *record
}

func importDocumentJSON(t *testing.T, records ...lottery.LotteryRecord) []byte {
	t.Helper()
	document, err := json.Marshal(records)
	require.NoError(t, err)
	return document
}

func storedIDs(records []*lottery.LotteryRecord) []string {
	ids := make([]string, len(records))
	for i, record := range records {
		ids[i] = record.ID
	}
	return ids
}

// TestImportRecordsUsesBatchOnce pins the capability handshake: a repository
// that implements SaveBatch gets exactly one call carrying every accepted
// record, and Save is not used at all.
func TestImportRecordsUsesBatchOnce(t *testing.T) {
	first := batchGenuineRecord(t, "batch-once-1", 1)
	invalid := batchGenuineRecord(t, "batch-once-invalid", 2)
	invalid.Seed = ""
	second := batchGenuineRecord(t, "batch-once-2", 3)
	repo := newBatchImportRepo()

	result, err := ImportRecords(repo, importDocumentJSON(t, first, invalid, second))
	require.NoError(t, err)
	assert.Equal(t, ImportResult{
		Total:    3,
		Imported: 2,
		Rejected: []int{1},
		Rejections: []ImportRejection{
			{Index: 1, Reason: ImportRejectInvalid},
		},
	}, result)
	assert.Equal(t, 1, repo.batchCalls, "the accepted records must go through one batch")
	assert.Equal(t, []int{2}, repo.batchSizes)
	assert.Zero(t, repo.saveCalls, "a successful batch must not also use the per-record path")
	assert.Equal(t, []string{first.ID, second.ID}, storedIDs(repo.records))
}

// TestImportRecordsBatchMatchesSequentialOnMixedDocument is the semantics pin:
// invalid, proof-tampered, already-stored, in-document duplicate, read-failing
// and valid records produce the same ImportResult and the same stored rows
// through the batch path as through the per-record path.
func TestImportRecordsBatchMatchesSequentialOnMixedDocument(t *testing.T) {
	valid := batchGenuineRecord(t, "batch-mixed-valid", 1)

	invalid := batchGenuineRecord(t, "batch-mixed-invalid", 2)
	invalid.Seed = ""

	badProof := batchGenuineRecord(t, "batch-mixed-bad-proof", 3)
	badProof.VRFProof = ""

	existing := batchGenuineRecord(t, "batch-mixed-existing", 4)
	// The stored copy carries a different seed and Verified bit: a re-import
	// that replaced it would show up in the comparison below.
	stored := existing
	stored.Seed = "stored-seed-must-survive"
	stored.Verified = false

	duplicate := batchGenuineRecord(t, "batch-mixed-duplicate", 5)
	duplicateWithBadProof := duplicate
	duplicateWithBadProof.VRFProof = ""

	readFails := batchGenuineRecord(t, "batch-mixed-read", 6)

	tail := batchGenuineRecord(t, "batch-mixed-tail", 7)

	records := []lottery.LotteryRecord{
		valid, invalid, badProof, existing, duplicate, duplicate, readFails,
		duplicateWithBadProof, tail,
	}
	document := importDocumentJSON(t, records...)
	readErr := errors.New("read refused")

	newSeq := func() *legacyImportRepo {
		repo := newLegacyImportRepo()
		copied := stored
		repo.records = []*lottery.LotteryRecord{&copied}
		repo.failReads[readFails.ID] = readErr
		return repo
	}
	seqRepo := newSeq()
	batchRepo := newBatchImportRepo()
	batchStored := stored
	batchRepo.records = []*lottery.LotteryRecord{&batchStored}
	batchRepo.failReads[readFails.ID] = readErr

	seqResult, err := ImportRecords(seqRepo, document)
	require.NoError(t, err)
	batchResult, err := ImportRecords(batchRepo, document)
	require.NoError(t, err)

	// Pin the expected accounting explicitly, so a behavior regression common to
	// both paths cannot hide behind the batch/sequential comparison.
	assert.Equal(t, ImportResult{
		Total:    9,
		Imported: 3,
		Rejected: []int{1, 2, 3, 5, 6, 7},
		Rejections: []ImportRejection{
			{Index: 1, Reason: ImportRejectInvalid},
			{Index: 2, Reason: ImportRejectProof},
			{Index: 3, Reason: ImportRejectExists},
			{Index: 5, Reason: ImportRejectExists},
			{Index: 6, Reason: ImportRejectRead},
			{Index: 7, Reason: ImportRejectProof},
		},
	}, seqResult)
	assert.Equal(t, seqResult, batchResult, "the batch path must report what the sequential path reports")
	assert.Equal(t, 1, batchRepo.batchCalls)
	assert.Equal(t, []int{3}, batchRepo.batchSizes, "only accepted records are batched")
	assert.Zero(t, batchRepo.saveCalls)
	assert.Equal(t, storedIDs(seqRepo.records), storedIDs(batchRepo.records))
	assert.Equal(t, seqRepo.records, batchRepo.records)

	for name, recordCopy := range map[string]*lottery.LotteryRecord{
		"sequential": seqRepo.records[0],
		"batch":      batchRepo.records[0],
	} {
		assert.Equal(t, "stored-seed-must-survive", recordCopy.Seed, "%s path overwrote a stored draw", name)
		assert.False(t, recordCopy.Verified, "%s path rewrote the stored Verified bit", name)
	}
}

// TestImportRecordsBatchFailureFallsBackToSequential proves the fallback: when
// SaveBatch fails, the document is replayed through the per-record path so a
// single refused write is reported at its own index and the others still
// import, exactly as before batching existed.
func TestImportRecordsBatchFailureFallsBackToSequential(t *testing.T) {
	first := batchGenuineRecord(t, "batch-fallback-first", 1)
	refused := batchGenuineRecord(t, "batch-fallback-refused", 2)
	second := batchGenuineRecord(t, "batch-fallback-second", 3)
	invalid := batchGenuineRecord(t, "batch-fallback-invalid", 4)
	invalid.Seed = ""
	duplicate := first

	document := importDocumentJSON(t, first, refused, second, invalid, duplicate)

	seqRepo := newLegacyImportRepo()
	seqRepo.failSaves[refused.ID] = struct{}{}

	batchRepo := newBatchImportRepo()
	batchRepo.failBatch[refused.ID] = struct{}{}
	batchRepo.failSaves[refused.ID] = struct{}{}

	seqResult, err := ImportRecords(seqRepo, document)
	require.NoError(t, err)
	batchResult, err := ImportRecords(batchRepo, document)
	require.NoError(t, err)

	expected := ImportResult{
		Total:    5,
		Imported: 2,
		Rejected: []int{1, 3, 4},
		Rejections: []ImportRejection{
			{Index: 1, Reason: ImportRejectWrite},
			{Index: 3, Reason: ImportRejectInvalid},
			{Index: 4, Reason: ImportRejectExists},
		},
	}
	assert.Equal(t, expected, seqResult)
	assert.Equal(t, expected, batchResult, "a failed batch must fall back to the legacy accounting")
	assert.Equal(t, 1, batchRepo.batchCalls, "SaveBatch is tried exactly once before falling back")
	assert.Equal(t, []int{3}, batchRepo.batchSizes)
	assert.Equal(t, 3, batchRepo.saveCalls, "the fallback replays every accepted record through Save")
	assert.Equal(t, []string{first.ID, second.ID}, storedIDs(batchRepo.records))
}

// TestImportRecordsBatchFailureReplaysOnlyUncommittedSuffix covers a failure in
// the second chunk: the first chunk is already committed, so only the document
// suffix from the failed chunk onward may be replayed. The result must still
// equal the fully sequential import, including a duplicate of the failed write,
// which must be retried instead of reported as existing from the pre-pass answer.
func TestImportRecordsBatchFailureReplaysOnlyUncommittedSuffix(t *testing.T) {
	committedRecords := make([]lottery.LotteryRecord, 0, importBatchChunkSize)
	for i := 0; i < importBatchChunkSize; i++ {
		committedRecords = append(committedRecords, batchGenuineRecord(t, fmt.Sprintf("batch-suffix-%03d", i), int64(i+1)))
	}
	duplicateOfCommitted := committedRecords[0]
	failing := batchGenuineRecord(t, "batch-suffix-failing", 1000)
	duplicateOfFailing := failing
	invalid := batchGenuineRecord(t, "batch-suffix-invalid", 1001)
	invalid.Seed = ""
	// One invalid record before the committed chunk makes sure the kept prefix
	// accounting keeps its document index and stays ahead of the replayed
	// suffix rejections.
	prefixInvalid := batchGenuineRecord(t, "batch-suffix-prefix-invalid", 1002)
	prefixInvalid.Seed = ""
	tail := batchGenuineRecord(t, "batch-suffix-tail", 1003)

	documentRecords := append([]lottery.LotteryRecord{prefixInvalid}, committedRecords...)
	documentRecords = append(documentRecords, failing, invalid, duplicateOfCommitted, duplicateOfFailing, tail)
	document := importDocumentJSON(t, documentRecords...)

	seqRepo := newLegacyImportRepo()
	seqRepo.failSaves[failing.ID] = struct{}{}
	batchRepo := newBatchImportRepo()
	batchRepo.failBatch[failing.ID] = struct{}{}
	batchRepo.failSaves[failing.ID] = struct{}{}

	seqResult, err := ImportRecords(seqRepo, document)
	require.NoError(t, err)
	batchResult, err := ImportRecords(batchRepo, document)
	require.NoError(t, err)

	expected := ImportResult{
		Total:    518,
		Imported: 513,
		Rejected: []int{0, 513, 514, 515, 516},
		Rejections: []ImportRejection{
			{Index: 0, Reason: ImportRejectInvalid},
			{Index: 513, Reason: ImportRejectWrite},
			{Index: 514, Reason: ImportRejectInvalid},
			{Index: 515, Reason: ImportRejectExists},
			{Index: 516, Reason: ImportRejectWrite},
		},
	}
	assert.Equal(t, expected, seqResult)
	assert.Equal(t, expected, batchResult, "only the uncommitted suffix may be replayed")
	assert.Equal(t, 2, batchRepo.batchCalls)
	assert.Equal(t, []int{importBatchChunkSize, 2}, batchRepo.batchSizes)
	assert.Equal(t, 3, batchRepo.saveCalls, "the fallback replays only the uncommitted suffix")
	assert.Len(t, batchRepo.records, 513)

	written := make(map[string]int, len(batchRepo.records))
	for _, record := range batchRepo.records {
		written[record.ID]++
	}
	for _, record := range committedRecords {
		assert.Equal(t, 1, written[record.ID], "a committed record must not be written twice")
	}
	assert.Equal(t, 1, written[tail.ID])
}

// batchSizedKeylessRecord builds a record VerifyRecord accepts without a VRF
// key: the deterministic winner and address checks are what pre-v1.31 exports
// carry. The participant roster is large on purpose, so the FTS-text chunk
// budget, not the 512-record cap, decides where the batch is split.
func batchSizedKeylessRecord(t *testing.T, salt byte) lottery.LotteryRecord {
	t.Helper()
	names := make([]string, lottery.MaxParticipants)
	for i := range names {
		names[i] = fmt.Sprintf("participant-%05d", i)
	}
	output := make([]byte, 32)
	output[0] = salt
	winners := lottery.SelectWinners(output, names, 1)
	addresses := []string{lottery.NameToAddress(winners[0])}
	record := lottery.CreateLotteryRecord("batch-bytes-seed", names, winners, addresses, output, []byte{0}, "", int64(salt))
	record.Timestamp = int64(salt)
	return *record
}

// TestImportRecordsChunksByIndexedTextSize proves the second chunk bound: a
// document of large participant rosters must be split well before the
// 512-record cap, so no SaveBatch tokenizes more than the byte budget of FTS
// text under one write lock.
func TestImportRecordsChunksByIndexedTextSize(t *testing.T) {
	const records = 12
	documentRecords := make([]lottery.LotteryRecord, 0, records)
	for i := 0; i < records; i++ {
		documentRecords = append(documentRecords, batchSizedKeylessRecord(t, byte(i+1)))
	}

	repo := newBatchImportRepo()
	result, err := ImportRecords(repo, importDocumentJSON(t, documentRecords...))
	require.NoError(t, err)
	assert.Equal(t, ImportResult{Total: records, Imported: records}, result)
	require.Greater(t, len(repo.batchSizes), 1, "the text bound must split the document before the record cap")
	assert.Equal(t, []int{5, 5, 2}, repo.batchSizes)
	total := 0
	for _, size := range repo.batchSizes {
		require.LessOrEqual(t, size, importBatchChunkSize)
		total += size
	}
	assert.Equal(t, records, total)
}

// TestImportRecordsKeepsLegacyPathForRepoWithoutBatchWriter pins that the
// capability stays optional: a Repository that does not implement SaveBatch
// continues to be imported one Save at a time.
func TestImportRecordsKeepsLegacyPathForRepoWithoutBatchWriter(t *testing.T) {
	repo := newLegacyImportRepo()
	var asRepository lottery.Repository = repo
	_, capable := asRepository.(batchWriter)
	require.False(t, capable, "the fixture without SaveBatch must not be treated as batch-capable")

	first := batchGenuineRecord(t, "batch-legacy-1", 1)
	second := batchGenuineRecord(t, "batch-legacy-2", 2)
	invalid := batchGenuineRecord(t, "batch-legacy-invalid", 3)
	invalid.Seed = ""

	result, err := ImportRecords(asRepository, importDocumentJSON(t, first, invalid, second))
	require.NoError(t, err)
	assert.Equal(t, ImportResult{
		Total:    3,
		Imported: 2,
		Rejected: []int{1},
		Rejections: []ImportRejection{
			{Index: 1, Reason: ImportRejectInvalid},
		},
	}, result)
	assert.Equal(t, 2, repo.saveCalls, "a non-capable repository saves each accepted record")
}

// TestImportRecordsSkipsBatchWhenNothingIsAccepted documents the one call the
// batch path does not make: a document whose records are all refused has no
// batch to write, so no empty transaction is opened.
func TestImportRecordsSkipsBatchWhenNothingIsAccepted(t *testing.T) {
	invalid := batchGenuineRecord(t, "batch-empty-invalid", 1)
	invalid.Seed = ""
	badProof := batchGenuineRecord(t, "batch-empty-proof", 2)
	badProof.VRFProof = ""

	document := importDocumentJSON(t, invalid, badProof)
	batchRepo := newBatchImportRepo()
	seqRepo := newLegacyImportRepo()

	seqResult, err := ImportRecords(seqRepo, document)
	require.NoError(t, err)
	batchResult, err := ImportRecords(batchRepo, document)
	require.NoError(t, err)

	assert.Equal(t, seqResult, batchResult)
	assert.Zero(t, batchRepo.batchCalls, "nothing accepted means no batch to write")
	assert.Zero(t, batchRepo.saveCalls)
	assert.Empty(t, batchRepo.records)
}

// TestImportRecordsBatchPathOverSQLite exercises the capability against the
// real repository: a document imports in one batch, and re-importing it is
// refused record by record without rewriting the stored audit fields.
func TestImportRecordsBatchPathOverSQLite(t *testing.T) {
	repo, err := sqlite.NewLotteryRepository(filepath.Join(t.TempDir(), "aurora.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, repo.Close()) })

	records := []lottery.LotteryRecord{
		batchGenuineRecord(t, "sqlite-batch-1", 1),
		batchGenuineRecord(t, "sqlite-batch-2", 2),
		batchGenuineRecord(t, "sqlite-batch-3", 3),
	}
	document := importDocumentJSON(t, records...)

	result, err := ImportRecords(repo, document)
	require.NoError(t, err)
	require.Equal(t, ImportResult{Total: 3, Imported: 3}, result)
	for _, record := range records {
		stored, err := repo.GetByID(record.ID)
		require.NoError(t, err)
		assert.Equal(t, record.Seed, stored.Seed)
		assert.True(t, stored.Verified, "the batch path must derive Verified from the proof")
		assert.NotEmpty(t, stored.VRFPublicKey)
	}

	// Tamper the stored audit fields, as the B062 re-import property does. A
	// re-import must leave both untouched instead of replacing the row.
	for _, record := range records[:2] {
		stored, err := repo.GetByID(record.ID)
		require.NoError(t, err)
		stored.Verified = false
		stored.VRFPublicKey = ""
		require.NoError(t, repo.Save(stored))
	}

	reimport, err := ImportRecords(repo, document)
	require.NoError(t, err)
	require.Equal(t, 3, reimport.Total)
	require.Zero(t, reimport.Imported)
	require.Len(t, reimport.Rejections, 3)
	for i, rejection := range reimport.Rejections {
		assert.Equal(t, ImportRejection{Index: i, Reason: ImportRejectExists}, rejection)
	}
	for i, record := range records {
		stored, err := repo.GetByID(record.ID)
		require.NoError(t, err)
		if i < 2 {
			assert.False(t, stored.Verified, "re-import rewrote the stored Verified bit")
			assert.Empty(t, stored.VRFPublicKey, "re-import restored the tampered audit key")
			continue
		}
		assert.True(t, stored.Verified)
		assert.NotEmpty(t, stored.VRFPublicKey)
	}
}
