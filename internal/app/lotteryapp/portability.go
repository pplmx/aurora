package lotteryapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/pplmx/aurora/internal/domain/lottery"
	"github.com/pplmx/aurora/internal/utils"
)

// MaxImportFileSize bounds an import document. An export of the whole ledger is
// megabytes; a much larger file is a mistake (or not an export at all), and
// reading it whole would grow the process by the file's size before the parser
// rejects it. The CLI and the desktop both read through ReadImportFile so the
// bound cannot drift between them.
const MaxImportFileSize int64 = 64 << 20

// ErrImportFileTooLarge marks a document above MaxImportFileSize. It is a
// sentinel so a presentation layer can name the limit instead of echoing the
// raw size.
var ErrImportFileTooLarge = errors.New("import file too large")

// ReadImportFile reads a lottery export, refusing anything above
// MaxImportFileSize. The read is bounded rather than stat-then-read: a file
// that grows while it is read must not slip past the limit.
func ReadImportFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, MaxImportFileSize+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > MaxImportFileSize {
		return nil, fmt.Errorf("%w: max %d bytes", ErrImportFileTooLarge, MaxImportFileSize)
	}
	return data, nil
}

// ErrInvalidImportDocument marks a file that is not a valid portable lottery
// export. Keeping it separate from per-record rejections lets callers explain
// that nothing was read before any record could be considered.
var ErrInvalidImportDocument = errors.New("invalid lottery import document")

// ImportDocumentError keeps the parser wording from json.Unmarshal intact
// while still exposing ErrInvalidImportDocument to errors.Is. The explicit
// detail also lets presentation layers localize the stable context without
// parsing a formatted error string.
type ImportDocumentError struct {
	detail string
}

func (e *ImportDocumentError) Error() string {
	return e.LocalizationDetail()
}

func (e *ImportDocumentError) Unwrap() error {
	return ErrInvalidImportDocument
}

// LocalizationDetail returns the stable, non-localized detail for a
// presentation layer to translate alongside the sentinel.
func (e *ImportDocumentError) LocalizationDetail() string {
	return "parse document: " + e.detail
}

// ExportRecords serializes every stored draw as the portable JSON document
// `aurora lottery export` writes and `aurora lottery import` reads, and
// returns how many draws the document carries (for the caller's message).
//
// The document is the repository's records verbatim (indented), not the
// blockchain blocks: history/stats/verify all read lottery_records, and an
// imported draw only ever reaches that table.
func ExportRecords(repo lottery.Repository) (document []byte, count int, err error) {
	records, err := repo.GetAll()
	if err != nil {
		return nil, 0, fmt.Errorf("read records: %w", err)
	}
	// A repository with no draws returns a nil slice, which json.MarshalIndent
	// would encode as `null`. The portable format is always a JSON array, so
	// an empty export must be `[]` - a null document is not something the
	// importer can tell apart from an empty list.
	if records == nil {
		records = []*lottery.LotteryRecord{}
	}
	output, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return nil, 0, fmt.Errorf("marshal records: %w", err)
	}
	return output, len(records), nil
}

// WriteRecordsToFile writes the portable document of repo to path. It is the
// one export entry point for the CLI and the desktop menu, so both apply the
// same safety checks: the destination may not be the live database (or one of
// its sidecars), and the write is atomic.
func WriteRecordsToFile(repo lottery.Repository, path string) (count int, err error) {
	// The destination is operator input: an empty path or a missing directory
	// otherwise surfaces as a temporary-file rename failure that names neither.
	if strings.TrimSpace(path) == "" {
		return 0, errors.New("export path is empty")
	}
	if dir := filepath.Dir(path); dir != "." {
		if info, statErr := os.Stat(dir); statErr != nil || !info.IsDir() {
			return 0, fmt.Errorf("export directory %s does not exist", dir)
		}
	}
	if provider, ok := repo.(interface{ DBPath() string }); ok {
		if err := refuseLiveDatabaseDestination(provider.DBPath(), path); err != nil {
			return 0, err
		}
	}
	document, count, err := ExportRecords(repo)
	if err != nil {
		return 0, err
	}
	// The document carries participant names and their draws, so it gets the
	// same owner-only mode as the database, the logs and the backups; sharing it
	// is an explicit copy, not the default state of the file.
	if err := utils.WriteFileAtomic(path, document, 0o600); err != nil {
		return 0, err
	}
	// An existing destination keeps its own bits: WriteFileAtomic's contract is
	// that the caller does not silently change a mode the operator set. A fresh
	// export gets 0600, and an old 0644 file stays as it was until its owner
	// decides otherwise.
	return count, nil
}

// refuseLiveDatabaseDestination rejects a destination that would replace the
// database being exported. os.SameFile catches a symlink or hard-link alias;
// the cleaned path comparison also covers a sidecar that does not exist yet
// but whose exact name would land on a live SQLite sidecar.
func refuseLiveDatabaseDestination(dbPath, dest string) error {
	if dbPath == "" {
		return nil
	}
	path, ephemeral, err := utils.SQLiteFilePath(dbPath)
	if err != nil {
		return fmt.Errorf("resolve live database path: %w", err)
	}
	if ephemeral {
		return nil
	}
	livePaths := append([]string{path}, utils.SQLiteSidecarPaths(path)...)
	// SQLite names sidecars beside the symlink target, not the symlink path.
	// Include the resolved database and its sidecars so exporting to the real
	// WAL, SHM, or rollback journal cannot bypass the guard.
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		livePaths = append(livePaths, resolved)
		livePaths = append(livePaths, utils.SQLiteSidecarPaths(resolved)...)
	}
	for _, live := range livePaths {
		if sameExistingFile(live, dest) || sameCleanPath(live, dest) {
			return fmt.Errorf("refusing to export over the live database file %q", live)
		}
	}
	return nil
}

func sameExistingFile(a, b string) bool {
	aInfo, err := os.Stat(a)
	if err != nil {
		return false
	}
	bInfo, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(aInfo, bInfo)
}

func sameCleanPath(a, b string) bool {
	aAbs, aErr := filepath.Abs(a)
	bAbs, bErr := filepath.Abs(b)
	if aErr != nil || bErr != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return filepath.Clean(aAbs) == filepath.Clean(bAbs)
}

// ImportResult reports what ImportRecords did with a document.
type ImportResult struct {
	// Total is the number of records the document carried.
	Total int `json:"total"`
	// Imported is the number stored.
	Imported int `json:"imported"`
	// Rejected lists, by 0-based index, every record that was NOT stored:
	// it failed validation, collided with an existing draw, or could not
	// be written.
	Rejected []int `json:"rejected"`
	// Rejections says why each of those was refused, keyed by the same index.
	// Five different causes reach Rejected — a record that will not validate, a
	// proof that does not verify, an id already stored, a failed read, a failed
	// write — and an index alone leaves the reader unable to tell a tampered
	// file from one they imported twice.
	Rejections []ImportRejection `json:"rejections,omitempty"`
}

// ImportRejection is one refused record and the reason it was refused.
type ImportRejection struct {
	Index  int    `json:"index"`
	Reason string `json:"reason"`
}

// Reasons a record is refused, as stable identifiers the CLI and the window
// translate. They are separate values because a reader acts on them
// differently: fix the file, re-check the draw, or re-run against a store that
// answers.
const (
	ImportRejectInvalid = "invalid"
	ImportRejectProof   = "proof"
	ImportRejectExists  = "exists"
	ImportRejectRead    = "read"
	ImportRejectWrite   = "write"
)

// reject records one refused record and its cause.
func (r *ImportResult) reject(index int, reason string) {
	r.Rejected = append(r.Rejected, index)
	r.Rejections = append(r.Rejections, ImportRejection{Index: index, Reason: reason})
}

// importDetail turns a decode failure into the sentence a reader needs. A
// top-level shape mismatch would otherwise leak the Go type name ("cannot
// unmarshal object into Go value of type []lottery.LotteryRecord") into the CLI
// and the window. Errors that name a field keep json's wording, because the
// field is what the reader has to fix.
func importDetail(err error) string {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) && typeErr.Field == "" {
		return fmt.Sprintf("expected a JSON array of lottery records, got %s", typeErr.Value)
	}
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return "not a valid JSON document: " + syntaxErr.Error()
	}
	return err.Error()
}

// batchWriter is the optional capability ImportRecords probes for to store a
// document's accepted records in batches. It is unexported and deliberately not
// part of lottery.Repository: every existing repository and fake keeps the
// per-record path, and only a concrete store that opts in by implementing
// SaveBatch takes the batch path.
//
// Contract: one SaveBatch call persists every record it is given or none. A
// non-nil error means no record of that call reached storage, so ImportRecords
// may replay those records through the per-record path without double-writing.
type batchWriter interface {
	SaveBatch(records []*lottery.LotteryRecord) error
}

const (
	// importBatchChunkSize bounds one SaveBatch transaction by record count. One
	// chunk holds the SQLite write lock for the duration of its transaction, and
	// a 512-record chunk of benchmark-shape draws measured 76 ms (phase 8 report),
	// far below the repository's 5 s busy timeout.
	importBatchChunkSize = 512
	// importBatchChunkIndexBytes bounds one SaveBatch transaction by the text
	// FTS5 has to tokenize. The record-count bound alone would let a few
	// maximum-size draws (10,000 participants) put megabytes of high-entropy text
	// under one write lock; 1 MiB of such text measures about 0.5 s, so this cap
	// keeps the lock hold near that figure instead of growing with record size.
	importBatchChunkIndexBytes = 1 << 20
)

// acceptedImport is one record that passed the per-record checks and waits for
// storage, together with its position in the document. The position is kept so
// every rejection is reported with the index the caller's document had.
type acceptedImport struct {
	index  int
	record lottery.LotteryRecord
}

// importPrecheck is the read-only half of the batch path's per-record decision:
// whether the record validates, whether its proof verifies, and the Verified
// bit VerifyRecord derives. The existence checks are deliberately absent: they
// read the repository and must run in document order, because a duplicate's
// first copy is only "existing" once it has been accepted.
type importPrecheck struct {
	valid         bool
	integrityOK   bool
	proofVerified bool
}

// importPrecheckRecord runs the two pure checks on one record. Validate and
// VerifyRecord read the record and their own inputs only (VerifyRecord builds a
// fresh VerifyReport; the domain's SelectWinners/NameToAddress/VRFVerify are
// pure too), so the pre-pass may run it from several goroutines. This is the
// only place the batch path calls either check, so the sequential and parallel
// pre-passes cannot drift apart.
func importPrecheckRecord(record *lottery.LotteryRecord) importPrecheck {
	if err := record.Validate(); err != nil {
		// VerifyRecord is not run for a record that failed Validate, exactly as
		// the per-record loop skips it; the rejection reason stays "invalid".
		return importPrecheck{}
	}
	report := VerifyRecord(record)
	return importPrecheck{
		valid:         true,
		integrityOK:   report.IntegrityOK,
		proofVerified: report.ProofVerified,
	}
}

const (
	// importPrecheckMinRecords is the document size below which the pre-pass
	// stays on the calling goroutine. Starting a pool costs little, but a small
	// import is already short; keeping tiny documents sequential also keeps the
	// common CLI case (a handful of draws) allocation- and schedule-free.
	importPrecheckMinRecords = 64
	// importPrecheckWorkerCap bounds the pool independently of the machine's
	// core count: verification is CPU-bound and a 128-core host has no use for
	// 128 goroutines racing to fill the same result slice over a 10k document.
	importPrecheckWorkerCap = 16
)

// importPrecheckWorkers returns how many goroutines the Validate+VerifyRecord
// pre-pass of an n-record document should use. One worker means the sequential
// pre-pass: tiny documents, a single-core machine, and any caller asking for
// fewer cores than there are records.
func importPrecheckWorkers(n int) int {
	if n < importPrecheckMinRecords {
		return 1
	}
	workers := runtime.GOMAXPROCS(0)
	if workers > importPrecheckWorkerCap {
		workers = importPrecheckWorkerCap
	}
	if workers > n {
		workers = n
	}
	if workers < 1 {
		workers = 1
	}
	return workers
}

// importPrechecks computes the Validate+VerifyRecord outcome for every record.
// With one worker it runs the exact sequential pre-pass; with more it hands
// each record to one goroutine, which works on its own copy of that record and
// stores its result in its own slot. The result is a total function of the
// document: no worker reads another worker's record, slot or output, and the
// order of completion is unobservable because the caller consumes the slice by
// index.
func importPrechecks(records []lottery.LotteryRecord, workers int) []importPrecheck {
	prechecks := make([]importPrecheck, len(records))
	if workers <= 1 {
		for i := range records {
			record := records[i]
			prechecks[i] = importPrecheckRecord(&record)
		}
		return prechecks
	}
	if workers > len(records) {
		workers = len(records)
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= len(records) {
					return
				}
				// A private value copy per record: VerifyRecord receives a
				// *LotteryRecord, so sharing one loop variable (and its address)
				// between workers would be a data race.
				record := records[i]
				prechecks[i] = importPrecheckRecord(&record)
			}
		}()
	}
	wg.Wait()
	return prechecks
}

// ImportRecords stores the draws of a portable document. It is the single
// implementation behind `aurora lottery import` and the desktop shell's native
// Import action.
//
// The document is untrusted input, so every record is validated and its stored
// winners, output, proof and public key are checked with VerifyRecord before
// it can be stored. The serialized Verified bit is not trusted: it is derived
// from the verifier, and records without proof-verifiable evidence remain
// unverified. A record whose ID already exists is skipped instead of replaced:
// IDs are deterministic (sha256 of seed + VRF output) and the repository's Save
// is an INSERT OR REPLACE, so a re-import would otherwise silently overwrite
// the stored draw's Verified flag and audit trail (TASK-069, ISS-061).
//
// A malformed document is a hard error (nothing is written). Per-record
// rejections are reported in ImportResult.Rejected, not as an error: callers
// decide how loudly to report a partial import (the CLI exits non-zero, the
// desktop shows a warning).
//
// When the repository implements batchWriter, the accepted records are written
// in transactions bounded by record count and indexed-text size after the
// per-record validation, proof and existence checks. The validation and proof
// checks are pure and run on a bounded worker pool; the existence checks and
// the writes stay sequential and in document order. If the first transaction
// fails, the whole document is replayed through the per-record path; if a later
// one fails, only the uncommitted document suffix is replayed, so write-failure
// accounting stays identical without rewriting what earlier batches committed.
// A repository without the capability only ever takes the per-record path,
// which is entirely sequential.
//
// The per-record loop below is the accounting fallback for a non-capable
// repository and for every failed batch (the batch pre-pass repeats the same
// checks without writing). internal/repocheck pins the guards inside this
// function so a refactor cannot move them away from the import entry point
// unnoticed.
func ImportRecords(repo lottery.Repository, document []byte) (ImportResult, error) {
	records, err := decodeImportDocument(document)
	if err != nil {
		return ImportResult{}, err
	}

	result := ImportResult{Total: len(records)}
	start := 0
	if writer, ok := repo.(batchWriter); ok {
		batchResult, replayFrom, batched := importRecordsBatch(repo, writer, records)
		if batched {
			return batchResult, nil
		}
		result = batchResult
		start = replayFrom
	}
	for offset, record := range records[start:] {
		i := start + offset
		if err := record.Validate(); err != nil {
			result.reject(i, ImportRejectInvalid)
			continue
		}
		report := VerifyRecord(&record)
		if !report.IntegrityOK {
			result.reject(i, ImportRejectProof)
			continue
		}
		record.Verified = report.ProofVerified
		if existing, err := repo.GetByID(record.ID); err == nil && existing != nil {
			result.reject(i, ImportRejectExists)
			continue
		} else if err != nil && !errors.Is(err, lottery.ErrNotFound) {
			result.reject(i, ImportRejectRead)
			continue
		}
		if err := repo.Save(&record); err != nil {
			result.reject(i, ImportRejectWrite)
			continue
		}
		result.Imported++
	}
	return result, nil
}

// decodeImportDocument parses the portable array and rejects the two shapes
// json.Unmarshal accepts that are not an export: malformed JSON and a literal
// null (which unmarshals into a nil slice).
func decodeImportDocument(document []byte) ([]lottery.LotteryRecord, error) {
	var records []lottery.LotteryRecord
	if err := json.Unmarshal(document, &records); err != nil {
		return nil, &ImportDocumentError{detail: importDetail(err)}
	}
	// json.Unmarshal accepts a literal null into a slice and leaves it nil.
	// Treating that as an empty document reported a successful import of 0
	// records for a file that is not the portable array format at all.
	if records == nil {
		return nil, &ImportDocumentError{
			detail: "expected a JSON array of lottery records, got null",
		}
	}
	return records, nil
}

// importRecordsBatch runs the same per-record checks without writing, then
// stores the accepted records in chunks. A record that repeats an accepted id is
// refused as existing: on the per-record path the first copy would already have
// been saved when the duplicate reached its existence check.
//
// The caller replays through its per-record loop when the returned bool is
// false. replayFrom is the document index to resume from: 0 when the first chunk
// failed (nothing was stored, so the whole document is replayed), otherwise the
// first record of the failed chunk (earlier chunks are committed and must not be
// rewritten). The returned result is the accounting for the committed prefix in
// that case. Replaying the suffix is what makes a duplicate after a failed write
// match sequential semantics: the failed write stored nothing, so its later copy
// must be retried, not reported as existing from the pre-pass answer.
func importRecordsBatch(repo lottery.Repository, writer batchWriter, records []lottery.LotteryRecord) (ImportResult, int, bool) {
	return importRecordsBatchWithWorkers(repo, writer, records, importPrecheckWorkers(len(records)))
}

// importRecordsBatchWithWorkers is importRecordsBatch with the pre-pass worker
// count made explicit, so a test can force the sequential pre-pass (one worker)
// and compare it against the production choice. Everything after the pre-pass
// is the same sequential code: the pre-check results are consumed in document
// order, so rejection indices, seen-ID duplicate handling, GetByID order,
// accepted order and chunk boundaries do not depend on the worker count.
func importRecordsBatchWithWorkers(repo lottery.Repository, writer batchWriter, records []lottery.LotteryRecord, precheckWorkers int) (ImportResult, int, bool) {
	result := ImportResult{Total: len(records)}
	accepted := make([]acceptedImport, 0, len(records))
	seen := make(map[string]struct{}, len(records))
	prechecks := importPrechecks(records, precheckWorkers)
	for i := range records {
		precheck := prechecks[i]
		if !precheck.valid {
			result.reject(i, ImportRejectInvalid)
			continue
		}
		if !precheck.integrityOK {
			result.reject(i, ImportRejectProof)
			continue
		}
		record := records[i]
		record.Verified = precheck.proofVerified
		if _, duplicate := seen[record.ID]; duplicate {
			result.reject(i, ImportRejectExists)
			continue
		}
		if existing, err := repo.GetByID(record.ID); err == nil && existing != nil {
			result.reject(i, ImportRejectExists)
			continue
		} else if err != nil && !errors.Is(err, lottery.ErrNotFound) {
			result.reject(i, ImportRejectRead)
			continue
		}
		seen[record.ID] = struct{}{}
		accepted = append(accepted, acceptedImport{index: i, record: record})
	}
	// Nothing accepted: there is no batch to write and no failure to fall back
	// from. Skipping the empty call keeps a document of rejected records from
	// opening a transaction that would only be committed empty.
	if len(accepted) == 0 {
		return result, 0, true
	}

	committed := 0
	for start := 0; start < len(accepted); {
		end := importBatchChunkEnd(accepted, start)
		batch := make([]*lottery.LotteryRecord, end-start)
		for i := start; i < end; i++ {
			batch[i-start] = &accepted[i].record
		}
		if err := writer.SaveBatch(batch); err != nil {
			if committed == 0 {
				// Nothing has been stored: the caller replays the whole document,
				// which also recomputes the rejections before the first accepted
				// record.
				return ImportResult{Total: len(records)}, 0, false
			}
			return importBatchCommittedPrefix(result, accepted[start].index, committed), accepted[start].index, false
		}
		committed = end
		start = end
	}
	result.Imported = len(accepted)
	return result, 0, true
}

// importBatchCommittedPrefix keeps only the accounting for the document prefix
// that earlier chunks committed. The caller replays the rest; what it replays
// includes the rejected records in the uncommitted suffix, because a failed
// write changes whether a later copy of that id is "existing" or must be
// attempted again.
//
// The merge is exact because accepted records are stored in document order:
// every accepted record before startIndex is in a successful chunk, and every
// rejection before startIndex was decided against a database state the
// sequential path would have seen at that point.
func importBatchCommittedPrefix(prefix ImportResult, startIndex, committed int) ImportResult {
	result := ImportResult{Total: prefix.Total, Imported: committed}
	for i, rejection := range prefix.Rejections {
		if rejection.Index >= startIndex {
			break
		}
		result.Rejected = append(result.Rejected, prefix.Rejected[i])
		result.Rejections = append(result.Rejections, rejection)
	}
	return result
}

// importBatchChunkEnd returns the exclusive end of the chunk starting at start:
// at most importBatchChunkSize accepted records and at most
// importBatchChunkIndexBytes estimated FTS text. A record larger than the byte
// budget on its own still forms a one-record chunk, because a record cannot be
// split across transactions.
func importBatchChunkEnd(accepted []acceptedImport, start int) int {
	end := start + 1
	indexBytes := importBatchIndexBytes(&accepted[start].record)
	for end < len(accepted) && end-start < importBatchChunkSize {
		size := importBatchIndexBytes(&accepted[end].record)
		if indexBytes+size > importBatchChunkIndexBytes {
			break
		}
		indexBytes += size
		end++
	}
	return end
}

// importBatchIndexBytes estimates the text the FTS5 trigram triggers tokenize
// for record: the id, seed, participants and winners columns, plus room for the
// JSON array punctuation. It errs high, which is the safe direction for a
// write-lock bound.
func importBatchIndexBytes(record *lottery.LotteryRecord) int {
	n := len(record.ID) + len(record.Seed)
	for _, participant := range record.Participants {
		n += len(participant) + 3
	}
	for _, winner := range record.Winners {
		n += len(winner) + 3
	}
	return n
}
