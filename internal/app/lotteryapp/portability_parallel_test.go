package lotteryapp

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pplmx/aurora/internal/domain/lottery"
)

// importParallelPoolSize is how many plain valid records the mixed document
// starts with. The total has to stay above importPrecheckMinRecords, which is
// what puts the production call on the parallel pre-pass.
const importParallelPoolSize = 72

// importParallelKeylessRecord builds a record Validate and VerifyRecord accept
// without a VRF public key: the deterministic winner/address evidence pre-v1.31
// exports carry. It is cheap, so a test can make a document of hundreds without
// paying a key generation per record.
func importParallelKeylessRecord(t *testing.T, seed string, participants []string, winnerCount int, blockHeight int64) lottery.LotteryRecord {
	t.Helper()
	output := sha256.Sum256([]byte(seed))
	winners := lottery.SelectWinners(output[:], participants, winnerCount)
	addresses := make([]string, len(winners))
	for i, winner := range winners {
		addresses[i] = lottery.NameToAddress(winner)
	}
	record := lottery.CreateLotteryRecord(seed, participants, winners, addresses, output[:], []byte{0}, "", blockHeight)
	record.Timestamp = blockHeight
	return *record
}

// importParallelDocument is one mixed document and the indices of every case it
// contains, so a test can pin the pre-pass outcome at each position instead of
// re-deriving it. The cases cover every pre-pass outcome (valid + proof
// verified, valid + deterministic-only, invalid, proof failure) and every
// existence outcome (accepted, duplicate, already stored, unreadable).
type importParallelDocument struct {
	records   []lottery.LotteryRecord
	existing  lottery.LotteryRecord // preloaded row sharing records[existingIndex].ID
	readErrID string

	validKeylessIndex      int
	validUnicodeIndex      int
	invalidSeedIndex       int
	invalidNameIndex       int
	proofFailIndex         int
	duplicateIndex         int
	duplicateBadProofIndex int
	existingIndex          int
	readFailIndex          int
	genuineIndex           int
	genuineBadProofIndex   int
	tailIndex              int
}

// expectedRejections is the full batch accounting the document must produce, in
// document order.
func (d importParallelDocument) expectedRejections() []ImportRejection {
	return []ImportRejection{
		{Index: d.invalidSeedIndex, Reason: ImportRejectInvalid},
		{Index: d.invalidNameIndex, Reason: ImportRejectInvalid},
		{Index: d.proofFailIndex, Reason: ImportRejectProof},
		{Index: d.duplicateIndex, Reason: ImportRejectExists},
		{Index: d.duplicateBadProofIndex, Reason: ImportRejectProof},
		{Index: d.existingIndex, Reason: ImportRejectExists},
		{Index: d.readFailIndex, Reason: ImportRejectRead},
		{Index: d.genuineBadProofIndex, Reason: ImportRejectProof},
	}
}

func appendImportParallelRecord(records *[]lottery.LotteryRecord, record lottery.LotteryRecord) int {
	*records = append(*records, record)
	return len(*records) - 1
}

// importParallelMixedDocument builds the document shared by the pre-pass and
// end-to-end tests. Derived names, not wall-clock time or randomness, keep it
// reproducible.
func importParallelMixedDocument(t *testing.T) importParallelDocument {
	t.Helper()
	participants := func(tag string) []string {
		return []string{"Alice-" + tag, "Bob-" + tag, "Carol-" + tag}
	}

	pool := make([]lottery.LotteryRecord, importParallelPoolSize)
	for i := range pool {
		tag := fmt.Sprintf("%03d", i)
		pool[i] = importParallelKeylessRecord(t, "parallel-pool-"+tag, participants(tag), 2, int64(i+1))
	}

	doc := importParallelDocument{records: append([]lottery.LotteryRecord{}, pool...)}
	doc.validKeylessIndex = 0

	// Unicode seed and participant names exercise the same validation and
	// verification paths through a non-ASCII document.
	doc.validUnicodeIndex = appendImportParallelRecord(&doc.records,
		importParallelKeylessRecord(t, "并行导入种子", []string{"张三", "李四", "王五"}, 2, 1000))

	invalidSeed := importParallelKeylessRecord(t, "parallel-invalid-seed", participants("invalid-seed"), 2, 1001)
	invalidSeed.Seed = ""
	doc.invalidSeedIndex = appendImportParallelRecord(&doc.records, invalidSeed)

	// A NUL byte is not in the accepted name character set; the record must be
	// refused as invalid without VerifyRecord ever running on it.
	invalidName := importParallelKeylessRecord(t, "parallel-invalid-name", []string{"ok-name", "bad\x00name", "third-name"}, 1, 1002)
	doc.invalidNameIndex = appendImportParallelRecord(&doc.records, invalidName)

	proofFail := pool[1]
	proofFail.VRFProof = "not-hex"
	doc.proofFailIndex = appendImportParallelRecord(&doc.records, proofFail)

	// index 4 of the pool is already accepted by the time the duplicate is
	// reached, so the duplicate must be refused as existing.
	doc.duplicateIndex = appendImportParallelRecord(&doc.records, pool[4])
	duplicateBadProof := pool[4]
	duplicateBadProof.VRFProof = "zz"
	// The proof check runs before the duplicate check, so this one is a proof
	// rejection even though its id was accepted earlier.
	doc.duplicateBadProofIndex = appendImportParallelRecord(&doc.records, duplicateBadProof)

	// The stored copy carries different audit fields: a re-import that replaced
	// it would be visible in the stored-state comparison. The record itself is
	// not in the pool, so only this document position collides with it.
	existingRecord := importParallelKeylessRecord(t, "parallel-existing", participants("existing"), 2, 1005)
	doc.existing = existingRecord
	doc.existing.Seed = "stored-seed-must-survive"
	doc.existing.Verified = false
	doc.existingIndex = appendImportParallelRecord(&doc.records, existingRecord)

	readFails := importParallelKeylessRecord(t, "parallel-read-fails", participants("read-fails"), 2, 1006)
	doc.readErrID = readFails.ID
	doc.readFailIndex = appendImportParallelRecord(&doc.records, readFails)

	genuine := batchGenuineRecord(t, "parallel-genuine", 1003)
	doc.genuineIndex = appendImportParallelRecord(&doc.records, genuine)
	genuineBadProof := genuine
	genuineBadProof.VRFProof = ""
	doc.genuineBadProofIndex = appendImportParallelRecord(&doc.records, genuineBadProof)

	doc.tailIndex = appendImportParallelRecord(&doc.records,
		importParallelKeylessRecord(t, "parallel-tail", participants("tail"), 1, 1004))
	return doc
}

// TestImportPrechecksMatchesSequentialOnMixedRecords is the pre-pass semantics
// pin: the bounded worker pool produces exactly the per-record outcome the
// sequential pre-pass produces, for every case in the mixed document, and the
// outcome at each known index is the expected one.
func TestImportPrechecksMatchesSequentialOnMixedRecords(t *testing.T) {
	doc := importParallelMixedDocument(t)
	require.GreaterOrEqual(t, len(doc.records), importPrecheckMinRecords,
		"the document must be large enough to take the parallel pre-pass")

	sequential := importPrechecks(doc.records, 1)
	workers := importPrecheckWorkers(len(doc.records))
	require.GreaterOrEqual(t, workers, 1)
	if runtime.GOMAXPROCS(0) > 1 {
		require.Greater(t, workers, 1,
			"a mixed document above the cutoff must use the parallel pre-pass on a multicore machine")
	}
	parallel := importPrechecks(doc.records, workers)
	assert.Equal(t, sequential, parallel, "parallel pre-pass must match the sequential pre-pass")

	// Pin the outcome class per case, so a common-mode bug in both pre-passes
	// cannot hide behind their equality.
	assert.Equal(t, importPrecheck{valid: true, integrityOK: true}, sequential[doc.validKeylessIndex])
	assert.Equal(t, importPrecheck{valid: true, integrityOK: true}, sequential[doc.validUnicodeIndex])
	assert.Equal(t, importPrecheck{}, sequential[doc.invalidSeedIndex], "invalid seed must not run verification")
	assert.Equal(t, importPrecheck{}, sequential[doc.invalidNameIndex], "NUL name must be invalid")
	assert.Equal(t, importPrecheck{valid: true}, sequential[doc.proofFailIndex], "non-hex proof is a proof rejection")
	assert.Equal(t, importPrecheck{valid: true, integrityOK: true}, sequential[doc.duplicateIndex])
	assert.Equal(t, importPrecheck{valid: true, integrityOK: true}, sequential[doc.existingIndex])
	assert.Equal(t, importPrecheck{valid: true, integrityOK: true}, sequential[doc.readFailIndex])
	assert.Equal(t, importPrecheck{valid: true, integrityOK: true}, sequential[doc.tailIndex])
	assert.Equal(t, importPrecheck{valid: true, integrityOK: true, proofVerified: true}, sequential[doc.genuineIndex],
		"a genuine VRF proof must be re-derived, not trusted from JSON")
	assert.Equal(t, importPrecheck{valid: true}, sequential[doc.genuineBadProofIndex])

	for i := 0; i < 3; i++ {
		assert.Equal(t, sequential, importPrechecks(doc.records, workers),
			"the worker pool must be deterministic (run %d)", i)
	}

	// Asking for more goroutines than records must clamp instead of stalling or
	// writing past the result slice.
	assert.Equal(t, importPrechecks(doc.records[:3], 1), importPrechecks(doc.records[:3], 32))
}

// TestImportRecordsParallelPrepassMatchesSequentialSemantics is the end-to-end
// pin: the per-record reference path, the batch path with a forced one-worker
// pre-pass, and the production batch path (parallel pre-pass for this document
// size) must produce the same ImportResult and the same stored rows.
func TestImportRecordsParallelPrepassMatchesSequentialSemantics(t *testing.T) {
	doc := importParallelMixedDocument(t)
	document := importDocumentJSON(t, doc.records...)

	expected := ImportResult{Total: len(doc.records), Imported: len(doc.records) - 8, Rejections: doc.expectedRejections()}
	for _, rejection := range expected.Rejections {
		expected.Rejected = append(expected.Rejected, rejection.Index)
	}
	require.Equal(t, 83, expected.Total, "test document layout changed")
	require.Equal(t, 75, expected.Imported, "test document layout changed")
	assert.Equal(t, []int{73, 74, 75, 76, 77, 78, 79, 81}, expected.Rejected)

	readErr := errors.New("read refused")
	seedLegacy := func() *legacyImportRepo {
		repo := newLegacyImportRepo()
		stored := doc.existing
		repo.records = []*lottery.LotteryRecord{&stored}
		repo.failReads[doc.readErrID] = readErr
		return repo
	}
	seedBatch := func() *batchImportRepo {
		repo := newBatchImportRepo()
		stored := doc.existing
		repo.records = []*lottery.LotteryRecord{&stored}
		repo.failReads[doc.readErrID] = readErr
		return repo
	}

	// Reference 1: a repository without SaveBatch takes the unchanged
	// per-record loop.
	seqRepo := seedLegacy()
	seqResult, err := ImportRecords(seqRepo, document)
	require.NoError(t, err)

	// Reference 2: the batch path with the pre-pass forced onto one goroutine.
	decoded, err := decodeImportDocument(document)
	require.NoError(t, err)
	forcedRepo := seedBatch()
	forcedResult, replayFrom, batched := importRecordsBatchWithWorkers(forcedRepo, forcedRepo, decoded, 1)
	require.True(t, batched, "the fake batch writer must accept the whole document")
	require.Zero(t, replayFrom)
	assert.Zero(t, forcedRepo.saveCalls)

	// Subject: the production entry point, which selects the worker count.
	batchRepo := seedBatch()
	batchResult, err := ImportRecords(batchRepo, document)
	require.NoError(t, err)
	workers := importPrecheckWorkers(len(doc.records))
	require.GreaterOrEqual(t, workers, 1)
	if runtime.GOMAXPROCS(0) > 1 {
		require.Greater(t, workers, 1, "this document size must take the parallel pre-pass")
	}

	assert.Equal(t, expected, seqResult, "the per-record path is the sequential reference")
	assert.Equal(t, expected, forcedResult, "a one-worker batch pre-pass must match the sequential path")
	assert.Equal(t, expected, batchResult, "the production worker count must not change the result")

	assert.Equal(t, seqRepo.records, forcedRepo.records)
	assert.Equal(t, seqRepo.records, batchRepo.records)
	assert.Equal(t, storedIDs(seqRepo.records), storedIDs(batchRepo.records))
	assert.Zero(t, batchRepo.saveCalls, "a successful batch must not also use the per-record path")
	assert.Equal(t, []int{75}, batchRepo.batchSizes, "chunking must not depend on the pre-pass worker count")
	assert.Equal(t, forcedRepo.batchSizes, batchRepo.batchSizes)

	for name, repo := range map[string]*batchImportRepo{
		"parallel":          batchRepo,
		"forced-sequential": forcedRepo,
	} {
		storedRow := repo.records[0]
		assert.Equal(t, "stored-seed-must-survive", storedRow.Seed, "%s path overwrote the stored draw", name)
		assert.False(t, storedRow.Verified, "%s path rewrote the stored Verified bit", name)
	}
}

// TestImportPrecheckWorkersSelection pins the bound: tiny documents stay
// sequential, large ones use at most importPrecheckWorkerCap workers, and a
// single-core process never starts a pool.
func TestImportPrecheckWorkersSelection(t *testing.T) {
	for _, n := range []int{-1, 0, 1, importPrecheckMinRecords - 1} {
		assert.Equal(t, 1, importPrecheckWorkers(n), "a %d-record document must stay on the sequential pre-pass", n)
	}

	for _, n := range []int{importPrecheckMinRecords, importPrecheckMinRecords + 1, 1000, 10_000} {
		workers := importPrecheckWorkers(n)
		require.GreaterOrEqual(t, workers, 1)
		require.LessOrEqual(t, workers, importPrecheckWorkerCap)
		require.LessOrEqual(t, workers, n)
		require.LessOrEqual(t, workers, runtime.GOMAXPROCS(0))
	}

	if runtime.GOMAXPROCS(0) > 1 {
		assert.Greater(t, importPrecheckWorkers(importPrecheckMinRecords), 1,
			"a document at the cutoff must use the parallel pre-pass on a multicore machine")
	}
	assert.Equal(t, min(runtime.GOMAXPROCS(0), importPrecheckWorkerCap), importPrecheckWorkers(10_000))

	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	assert.Equal(t, 1, importPrecheckWorkers(10_000),
		"one GOMAXPROCS must keep the pre-pass sequential")
}

// BenchmarkImportPrecheckScale measures the pre-pass alone, with genuinely
// signed records (the expensive VerifyRecord shape a real export carries), so
// the end-to-end improvement can be attributed to this block. The sequential
// arm is the pre-change cost; the parallel arm is the production worker count.
//
//	CGO_ENABLED=0 go test ./internal/app/lotteryapp -run '^$' \
//	  -bench 'BenchmarkImportPrecheckScale' -benchtime=1x -count=1
func BenchmarkImportPrecheckScale(b *testing.B) {
	const records = 1_000
	participants := []string{"Alice", "Bob", "Carol", "Dave"}
	service := lottery.NewService()
	corpus := make([]lottery.LotteryRecord, records)
	for i := range corpus {
		seed := fmt.Sprintf("precheck-scale-%04d", i)
		winners, addresses, output, proof, publicKey, err := service.DrawWinners(participants, seed, 2)
		if err != nil {
			b.Fatalf("build record %d: %v", i, err)
		}
		corpus[i] = *lottery.CreateLotteryRecord(seed, participants, winners, addresses, output, proof, publicKey, int64(i+1))
	}
	workers := importPrecheckWorkers(records)
	if workers < 2 {
		b.Skip("the machine is single-core; there is no parallel pre-pass to measure")
	}

	b.Run("sequential", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			prechecks := importPrechecks(corpus, 1)
			if len(prechecks) != records || !prechecks[0].proofVerified {
				b.Fatalf("sequential pre-pass returned %d prechecks", len(prechecks))
			}
		}
	})
	b.Run(fmt.Sprintf("parallel-%d", workers), func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			prechecks := importPrechecks(corpus, workers)
			if len(prechecks) != records || !prechecks[0].proofVerified {
				b.Fatalf("parallel pre-pass returned %d prechecks", len(prechecks))
			}
		}
	})
}
