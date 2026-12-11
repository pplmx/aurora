package bench

// Lottery import cost and FTS5 trigram write amplification.
//
// `aurora lottery import` runs lotteryapp.ImportRecords, which for each record
// validates it, verifies its VRF proof, checks the id for a collision, and calls
// the repository's Save. The SQLite repository opens and commits one transaction
// per Save, and every insert pays the three FTS5 maintenance triggers created by
// migration 000010. These benchmarks split that path into measurable pieces:
//
//	ImportEndToEnd        the whole app-layer import (what the CLI and desktop pay)
//	ImportDocumentDecode  just json.Unmarshal of the portable document
//	ImportVerify          Validate and VerifyRecord alone, no store
//	ImportCollisionCheck  the GetByID read ImportRecords does per record
//	ImportRepositorySave  repo.Save per record: one transaction and commit each
//	ImportRawInsert       the same two statements per record, FTS triggers on/off
//	ImportRawInsertBulkTx the same statements in one transaction, FTS on/off
//
// The raw-INSERT arms are diagnostic: they inline the two statements
// saveLotteryRecord issues (the record INSERT OR REPLACE and the vrf-key
// upsert) against fresh databases whose only difference is whether the trigram
// table and its triggers exist. FTS on/off at one commit per record isolates the
// trigger cost on the production write shape; one transaction for the whole
// batch removes per-record commit/fsync from the comparison so the remaining
// difference is the index's CPU and WAL cost. Neither arm changes production
// code, and the bulk arm is a projection, not a proposed API.
//
// Record generation uses the production DrawWinners path, so every record
// carries a genuinely valid VRF proof, derived winners and winner addresses; the
// test below re-checks the whole document through ImportRecords. Key pairs are
// generated with crypto/rand (as in production), so record ids differ between
// runs while the shape and count do not. Generation happens once in setup,
// outside every timed region. Each timed iteration imports into a fresh database;
// opening and closing that database and seeding the dataset are excluded with
// b.StopTimer/b.StartTimer.
//
// Reproduce with (benchtime=1x keeps one import per arm; the numbers live in
// docs/quality/phase7-import.md together with the machine's load):
//
//	CGO_ENABLED=0 go test ./bench -run '^$' -bench 'Import' -benchtime=1x -count=1
//
// Add -benchtime=Nx for a direction check, or -count=3 for repeated runs.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pplmx/aurora/internal/app/lotteryapp"
	"github.com/pplmx/aurora/internal/domain/lottery"
	"github.com/pplmx/aurora/internal/infra/sqlite"
)

const (
	// importBenchMaxRecords is the largest document generated in setup. The
	// 1k case is a prefix of the same dataset, so both sizes share one record
	// shape and one generation pass.
	importBenchMaxRecords   = 10_000
	importBenchParticipants = 10
	importBenchWinners      = lottery.DefaultWinnerCount
)

// importBenchSizes are the batch sizes every arm reports.
var importBenchSizes = []int{1_000, importBenchMaxRecords}

// importBenchBaseTime gives imported records distinct, ascending draw times.
// CreateLotteryRecord stamps all of them with "now", which would make every
// record tie on the timestamp the recency index pages by.
var importBenchBaseTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix()

// importBenchRow is one record pre-serialized in the repository's own column
// encoding. The raw-INSERT arms exist to measure the SQLite/FTS write path, not
// json.Marshal, so they take the arrays exactly as saveLotteryRecord would
// encode them.
type importBenchRow struct {
	id           string
	blockHeight  int64
	seed         string
	participants string
	winners      string
	addresses    string
	proof        string
	output       string
	publicKey    string
	timestamp    int64
	verified     int
}

// importBenchCorpus is generated once per test binary.
type importBenchCorpus struct {
	records   []lottery.LotteryRecord
	rows      []importBenchRow
	documents map[int][]byte
}

var (
	importBenchOnce sync.Once
	importBenchData *importBenchCorpus
	importBenchErr  error
)

// importBenchDataset returns the shared dataset, building it on first use.
// Callers must reset or stop the benchmark timer after this returns; generation
// is setup, not the cost under test.
func importBenchDataset(b *testing.B) *importBenchCorpus {
	b.Helper()
	importBenchOnce.Do(func() {
		importBenchData, importBenchErr = buildImportBenchDataset(importBenchMaxRecords)
	})
	if importBenchErr != nil {
		b.Fatalf("build import benchmark dataset: %v", importBenchErr)
	}
	return importBenchData
}

// buildImportBenchDataset creates n valid lottery records through the same
// DrawWinners + CreateLotteryRecord path production uses, plus the portable JSON
// document and raw-insert rows for every size in importBenchSizes.
func buildImportBenchDataset(n int) (*importBenchCorpus, error) {
	participants := benchParticipants(importBenchParticipants)
	service := lottery.NewService()
	data := &importBenchCorpus{
		records:   make([]lottery.LotteryRecord, n),
		rows:      make([]importBenchRow, n),
		documents: make(map[int][]byte, len(importBenchSizes)),
	}

	for i := 0; i < n; i++ {
		seed := fmt.Sprintf("import-bench-seed-%06d", i)
		winners, addresses, output, proof, publicKey, err := service.DrawWinners(
			participants, seed, importBenchWinners,
		)
		if err != nil {
			return nil, fmt.Errorf("draw record %d: %w", i, err)
		}
		record := lottery.CreateLotteryRecord(
			seed, participants, winners, addresses, output, proof, publicKey, int64(i+1),
		)
		record.Timestamp = importBenchBaseTime + int64(i)
		// A real export of verified draws carries verified=true; ImportRecords
		// still re-derives it from the proof rather than trusting the bit, and
		// the Save-only arm should write the same value the import path writes.
		record.Verified = true
		data.records[i] = *record

		participantsJSON, err := json.Marshal(record.Participants)
		if err != nil {
			return nil, fmt.Errorf("marshal participants of record %d: %w", i, err)
		}
		winnersJSON, err := json.Marshal(record.Winners)
		if err != nil {
			return nil, fmt.Errorf("marshal winners of record %d: %w", i, err)
		}
		addressesJSON, err := json.Marshal(record.WinnerAddresses)
		if err != nil {
			return nil, fmt.Errorf("marshal winner addresses of record %d: %w", i, err)
		}
		data.rows[i] = importBenchRow{
			id:           record.ID,
			blockHeight:  record.BlockHeight,
			seed:         record.Seed,
			participants: string(participantsJSON),
			winners:      string(winnersJSON),
			addresses:    string(addressesJSON),
			proof:        record.VRFProof,
			output:       record.VRFOutput,
			publicKey:    record.VRFPublicKey,
			timestamp:    record.Timestamp,
			verified:     1,
		}
	}

	for _, size := range importBenchSizes {
		if size > n {
			continue
		}
		document, err := json.Marshal(data.records[:size])
		if err != nil {
			return nil, fmt.Errorf("marshal %d-record document: %w", size, err)
		}
		data.documents[size] = document
	}
	return data, nil
}

// document returns the portable JSON array for n records.
func (d *importBenchCorpus) document(b *testing.B, n int) []byte {
	b.Helper()
	document, ok := d.documents[n]
	if !ok {
		b.Fatalf("benchmark dataset has no %d-record document", n)
	}
	return document
}

// newImportBenchRepo opens a fresh repository on a new database file. The
// caller closes it outside the timed region; a fresh file per iteration keeps
// one run's rows, collision checks and FTS index out of the next run.
func newImportBenchRepo(b *testing.B, path string) *sqlite.LotteryRepository {
	b.Helper()
	repo, err := sqlite.NewLotteryRepository(path)
	if err != nil {
		b.Fatalf("open lottery repository: %v", err)
	}
	return repo
}

// closeImportBenchRepo closes a repository, failing the benchmark instead of
// ignoring a dirty shutdown.
func closeImportBenchRepo(b *testing.B, repo *sqlite.LotteryRepository) {
	b.Helper()
	if err := repo.Close(); err != nil {
		b.Fatalf("close lottery repository: %v", err)
	}
}

// importBenchDBBytes is the on-disk size of one benchmark database after a
// clean close (the WAL and shared-memory sidecars are included if present). It
// is the bytes-written view of write amplification to pair with the timings.
func importBenchDBBytes(b *testing.B, path string) int64 {
	b.Helper()
	var total int64
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(name)
		switch {
		case err == nil:
			total += info.Size()
		case errors.Is(err, os.ErrNotExist):
		default:
			b.Fatalf("stat %s: %v", name, err)
		}
	}
	return total
}

// insertImportBenchRow writes one record with the two statements
// saveLotteryRecord issues, through whichever executor the arm needs (a
// transaction for the production-shaped arm, prepared statements for the bulk
// diagnostic).
func insertImportBenchRow(recordExec, keyExec importBenchExecer, row *importBenchRow) error {
	if _, err := recordExec.Exec(importBenchInsertRecord,
		row.id, row.blockHeight, row.seed, row.participants, row.winners,
		row.addresses, row.proof, row.output, row.timestamp, row.verified,
	); err != nil {
		return fmt.Errorf("insert record %s: %w", row.id, err)
	}
	if _, err := keyExec.Exec(importBenchInsertVRFKey, row.id, row.publicKey); err != nil {
		return fmt.Errorf("upsert vrf key %s: %w", row.id, err)
	}
	return nil
}

// insertImportBenchBatch prepares both statements once inside tx and writes
// every row, closing the statements before it returns. The bulk arm pays one
// transaction for the whole slice; the statements are closed here so their
// lifetime stays inside the helper (and sqlclosecheck can see it).
func insertImportBenchBatch(tx *sql.Tx, rows []importBenchRow) error {
	recordStmt, err := tx.Prepare(importBenchInsertRecord)
	if err != nil {
		return fmt.Errorf("prepare record insert: %w", err)
	}
	defer func() { _ = recordStmt.Close() }()
	keyStmt, err := tx.Prepare(importBenchInsertVRFKey)
	if err != nil {
		return fmt.Errorf("prepare vrf-key upsert: %w", err)
	}
	defer func() { _ = keyStmt.Close() }()

	recordExec := importBenchPrepared{stmt: recordStmt}
	keyExec := importBenchPrepared{stmt: keyStmt}
	for i := range rows {
		if err := insertImportBenchRow(recordExec, keyExec, &rows[i]); err != nil {
			return err
		}
	}
	return nil
}

// importBenchExecer is satisfied by *sql.Tx and by importBenchPrepared.
type importBenchExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// importBenchPrepared adapts a prepared statement to importBenchExecer so the
// bulk arm can reuse one statement for every row. The helper always passes the
// statement's own SQL, so the query argument is redundant here.
type importBenchPrepared struct {
	stmt *sql.Stmt
}

func (p importBenchPrepared) Exec(_ string, args ...any) (sql.Result, error) {
	return p.stmt.Exec(args...)
}

// The statements below are copied from saveLotteryRecord so the raw-INSERT arms
// write exactly the rows the repository writes (including the FTS triggers and
// the vrf-key upsert).
const importBenchInsertRecord = `INSERT OR REPLACE INTO lottery_records
	(id, block_height, seed, participants, winners, winner_addresses, vrf_proof, vrf_output, timestamp, verified)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

const importBenchInsertVRFKey = `INSERT INTO lottery_vrf_keys (record_id, public_key)
	VALUES (?, ?)
	ON CONFLICT(record_id) DO UPDATE SET public_key = excluded.public_key`

// dropImportBenchFTS removes the FTS5 table and its three triggers from a fresh
// repository's database. That is the only schema difference between the two
// write-amplification arms.
func dropImportBenchFTS(b *testing.B, db *sql.DB) {
	b.Helper()
	for _, statement := range []string{
		`DROP TRIGGER IF EXISTS lottery_records_fts_ai`,
		`DROP TRIGGER IF EXISTS lottery_records_fts_ad`,
		`DROP TRIGGER IF EXISTS lottery_records_fts_au`,
		`DROP TABLE IF EXISTS lottery_records_fts`,
	} {
		if _, err := db.Exec(statement); err != nil {
			b.Fatalf("drop FTS index: %v", err)
		}
	}
}

// reportImportBenchRates adds the normalized metrics that make arm-to-arm
// comparison possible: the built-in ns/op is the cost of n records, and these
// are the same duration per record and per second.
func reportImportBenchRates(b *testing.B, recordsPerOp int) {
	b.Helper()
	elapsed := b.Elapsed()
	if elapsed <= 0 || recordsPerOp <= 0 || b.N <= 0 {
		return
	}
	b.ReportMetric(float64(recordsPerOp)*float64(b.N)/elapsed.Seconds(), "records/s")
	b.ReportMetric(float64(elapsed.Nanoseconds())/float64(recordsPerOp*b.N), "ns/record")
}

// reportImportBenchFootprint reports the mean database size left by one
// iteration (one fresh database containing recordsPerOp rows), in KiB.
func reportImportBenchFootprint(b *testing.B, bytesPerDB int64) {
	b.Helper()
	if bytesPerDB <= 0 {
		return
	}
	b.ReportMetric(float64(bytesPerDB)/1024, "db-KiB/op")
}

// BenchmarkLotteryImportEndToEnd measures the whole app-layer import: JSON
// decode, per-record Validate + VerifyRecord, the GetByID collision check, and
// repo.Save (which opens and commits its own transaction per record). This is
// what `aurora lottery import` and the desktop Import action pay, minus process
// start, config resolution and reading the file (see the report's limits).
func BenchmarkLotteryImportEndToEnd(b *testing.B) {
	for _, n := range importBenchSizes {
		b.Run(fmt.Sprintf("%d", n), func(b *testing.B) {
			data := importBenchDataset(b)
			document := data.document(b, n)
			dir := b.TempDir()
			b.ResetTimer()

			var footprint int64
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				path := filepath.Join(dir, fmt.Sprintf("import-%d.db", i))
				repo := newImportBenchRepo(b, path)
				b.StartTimer()

				result, err := lotteryapp.ImportRecords(repo, document)

				b.StopTimer()
				if err != nil {
					b.Fatalf("import %d records: %v", n, err)
				}
				if result.Imported != n || len(result.Rejected) != 0 {
					b.Fatalf("import %d records: imported=%d rejected=%v", n, result.Imported, result.Rejected)
				}
				closeImportBenchRepo(b, repo)
				footprint = importBenchDBBytes(b, path)
				b.StartTimer()
			}
			reportImportBenchRates(b, n)
			reportImportBenchFootprint(b, footprint)
		})
	}
}

// BenchmarkLotteryImportDocumentDecode measures only the json.Unmarshal step
// ImportRecords performs on the portable array, so the end-to-end number can be
// split into decode + per-record work.
func BenchmarkLotteryImportDocumentDecode(b *testing.B) {
	data := importBenchDataset(b)
	for _, n := range importBenchSizes {
		b.Run(fmt.Sprintf("%d", n), func(b *testing.B) {
			document := data.document(b, n)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				var records []lottery.LotteryRecord
				if err := json.Unmarshal(document, &records); err != nil {
					b.Fatalf("decode %d-record document: %v", n, err)
				}
				if len(records) != n {
					b.Fatalf("decoded %d records, want %d", len(records), n)
				}
			}
			reportImportBenchRates(b, n)
		})
	}
}

// BenchmarkLotteryImportVerify measures the read-only half of the import loop:
// the domain shape check and the VRF/integrity verification, with no database
// access at all.
func BenchmarkLotteryImportVerify(b *testing.B) {
	data := importBenchDataset(b)
	for _, n := range importBenchSizes {
		b.Run(fmt.Sprintf("VerifyRecord/%d", n), func(b *testing.B) {
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				for j := 0; j < n; j++ {
					report := lotteryapp.VerifyRecord(&data.records[j])
					if !report.IntegrityOK || !report.ProofVerified {
						b.Fatalf("record %d failed verification: %+v", j, report.Checks)
					}
				}
			}
			reportImportBenchRates(b, n)
		})
		b.Run(fmt.Sprintf("Validate/%d", n), func(b *testing.B) {
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				for j := 0; j < n; j++ {
					if err := data.records[j].Validate(); err != nil {
						b.Fatalf("record %d failed validation: %v", j, err)
					}
				}
			}
			reportImportBenchRates(b, n)
		})
	}
}

// BenchmarkLotteryImportCollisionCheck measures the GetByID read ImportRecords
// does per record before saving it. The database starts empty (every record is
// new), which is the import-into-a-fresh-install case; the read still opens a
// statement and a connection, so it is not free.
func BenchmarkLotteryImportCollisionCheck(b *testing.B) {
	data := importBenchDataset(b)
	for _, n := range importBenchSizes {
		b.Run(fmt.Sprintf("%d", n), func(b *testing.B) {
			dir := b.TempDir()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				repo := newImportBenchRepo(b, filepath.Join(dir, fmt.Sprintf("collision-%d.db", i)))
				b.StartTimer()

				for j := 0; j < n; j++ {
					if _, err := repo.GetByID(data.records[j].ID); !errors.Is(err, lottery.ErrNotFound) {
						b.Fatalf("collision check %d on an empty database: %v", j, err)
					}
				}

				b.StopTimer()
				closeImportBenchRepo(b, repo)
				b.StartTimer()
			}
			reportImportBenchRates(b, n)
		})
	}
}

// BenchmarkLotteryImportRepositorySave measures the write half alone: one
// repo.Save per record against a fresh database, each opening and committing its
// own transaction. Comparing it with ImportEndToEnd isolates the decode, verify
// and collision-check costs that the import adds on top.
func BenchmarkLotteryImportRepositorySave(b *testing.B) {
	data := importBenchDataset(b)
	for _, n := range importBenchSizes {
		b.Run(fmt.Sprintf("%d", n), func(b *testing.B) {
			dir := b.TempDir()
			b.ResetTimer()
			var footprint int64
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				path := filepath.Join(dir, fmt.Sprintf("save-%d.db", i))
				repo := newImportBenchRepo(b, path)
				b.StartTimer()

				for j := 0; j < n; j++ {
					if err := repo.Save(&data.records[j]); err != nil {
						b.Fatalf("save record %d: %v", j, err)
					}
				}

				b.StopTimer()
				count, err := repo.Count()
				if err != nil || count != n {
					b.Fatalf("stored %d records, want %d (err=%v)", count, n, err)
				}
				closeImportBenchRepo(b, repo)
				footprint = importBenchDBBytes(b, path)
				b.StartTimer()
			}
			reportImportBenchRates(b, n)
			reportImportBenchFootprint(b, footprint)
		})
	}
}

// BenchmarkLotteryImportRawInsert writes the repository's two statements
// directly, one transaction per record, against fresh databases with and
// without the FTS5 trigram table and its triggers. Both arms pay the same
// per-record commit/fsync, so the difference is the trigger's write
// amplification on the production write shape.
func BenchmarkLotteryImportRawInsert(b *testing.B) {
	for _, arm := range []struct {
		name string
		drop bool
	}{
		{name: "WithFTS", drop: false},
		{name: "NoFTS", drop: true},
	} {
		for _, n := range importBenchSizes {
			b.Run(fmt.Sprintf("%s/%d", arm.name, n), func(b *testing.B) {
				data := importBenchDataset(b)
				dir := b.TempDir()
				b.ResetTimer()
				var footprint int64
				for i := 0; i < b.N; i++ {
					b.StopTimer()
					path := filepath.Join(dir, fmt.Sprintf("raw-%d.db", i))
					repo := newImportBenchRepo(b, path)
					db := repo.GetDB()
					if arm.drop {
						dropImportBenchFTS(b, db)
					}
					b.StartTimer()

					for j := 0; j < n; j++ {
						tx, err := db.Begin()
						if err != nil {
							b.Fatalf("begin insert %d: %v", j, err)
						}
						if err := insertImportBenchRow(tx, tx, &data.rows[j]); err != nil {
							_ = tx.Rollback()
							b.Fatalf("insert row %d: %v", j, err)
						}
						if err := tx.Commit(); err != nil {
							b.Fatalf("commit insert %d: %v", j, err)
						}
					}

					b.StopTimer()
					count, err := repo.Count()
					if err != nil || count != n {
						b.Fatalf("stored %d rows, want %d (err=%v)", count, n, err)
					}
					closeImportBenchRepo(b, repo)
					footprint = importBenchDBBytes(b, path)
					b.StartTimer()
				}
				reportImportBenchRates(b, n)
				reportImportBenchFootprint(b, footprint)
			})
		}
	}
}

// BenchmarkLotteryImportRawInsertBulkTx writes the same rows and pays the FTS
// trigger per row, but commits once for the whole batch. It is the diagnostic
// that separates commit/fsync from the in-transaction work: with the commit
// count held constant at one, the WithFTS/NoFTS difference is the trigram
// index's CPU and WAL cost alone, and the NoFTS bulk number is the floor a
// batching write path could reach.
func BenchmarkLotteryImportRawInsertBulkTx(b *testing.B) {
	for _, arm := range []struct {
		name string
		drop bool
	}{
		{name: "WithFTS", drop: false},
		{name: "NoFTS", drop: true},
	} {
		for _, n := range importBenchSizes {
			b.Run(fmt.Sprintf("%s/%d", arm.name, n), func(b *testing.B) {
				data := importBenchDataset(b)
				dir := b.TempDir()
				b.ResetTimer()
				var footprint int64
				for i := 0; i < b.N; i++ {
					b.StopTimer()
					path := filepath.Join(dir, fmt.Sprintf("raw-bulk-%d.db", i))
					repo := newImportBenchRepo(b, path)
					db := repo.GetDB()
					if arm.drop {
						dropImportBenchFTS(b, db)
					}
					b.StartTimer()

					// One transaction for the whole batch, with both statements
					// prepared once: this arm measures the write path without the
					// per-record commit that dominates the production path.
					tx, err := db.Begin()
					if err != nil {
						b.Fatalf("begin bulk insert: %v", err)
					}
					if err := insertImportBenchBatch(tx, data.rows[:n]); err != nil {
						_ = tx.Rollback()
						b.Fatalf("insert bulk batch: %v", err)
					}
					if err := tx.Commit(); err != nil {
						b.Fatalf("commit bulk insert: %v", err)
					}

					b.StopTimer()
					count, err := repo.Count()
					if err != nil || count != n {
						b.Fatalf("stored %d rows, want %d (err=%v)", count, n, err)
					}
					closeImportBenchRepo(b, repo)
					footprint = importBenchDBBytes(b, path)
					b.StartTimer()
				}
				reportImportBenchRates(b, n)
				reportImportBenchFootprint(b, footprint)
			})
		}
	}
}

// TestImportBenchDatasetIsValid keeps the benchmarks honest: the measured
// document must be exactly what the importer accepts from a real export. Every
// generated record is re-checked with the same Validate + VerifyRecord calls
// ImportRecords makes, a real import stores all of them, and a second import
// rejects every record as an existing collision instead of overwriting it.
func TestImportBenchDatasetIsValid(t *testing.T) {
	data, err := buildImportBenchDataset(1_000)
	if err != nil {
		t.Fatalf("build import benchmark dataset: %v", err)
	}
	document, ok := data.documents[1_000]
	if !ok {
		t.Fatal("benchmark dataset has no 1000-record document")
	}
	if len(data.records) != 1_000 {
		t.Fatalf("dataset has %d records, want 1000", len(data.records))
	}
	t.Logf("1000-record portable document: %d bytes (%d bytes/record)", len(document), len(document)/len(data.records))

	seen := make(map[string]struct{}, len(data.records))
	for i := range data.records {
		record := &data.records[i]
		if _, duplicate := seen[record.ID]; duplicate {
			t.Fatalf("record %d repeats id %s", i, record.ID)
		}
		seen[record.ID] = struct{}{}
		if err := record.Validate(); err != nil {
			t.Fatalf("record %d does not validate: %v", i, err)
		}
		report := lotteryapp.VerifyRecord(record)
		if !report.IntegrityOK {
			t.Fatalf("record %d fails integrity: %+v", i, report.Checks)
		}
		if !report.ProofVerified {
			t.Fatalf("record %d has no verified VRF proof: %+v", i, report.Checks)
		}
	}

	repo, err := sqlite.NewLotteryRepository(filepath.Join(t.TempDir(), "import.db"))
	if err != nil {
		t.Fatalf("open lottery repository: %v", err)
	}
	defer func() { _ = repo.Close() }()

	result, err := lotteryapp.ImportRecords(repo, document)
	if err != nil {
		t.Fatalf("import document: %v", err)
	}
	if result.Total != 1_000 || result.Imported != 1_000 || len(result.Rejected) != 0 {
		t.Fatalf("import result = %+v, want total=imported=1000 and no rejections", result)
	}
	count, err := repo.Count()
	if err != nil || count != 1_000 {
		t.Fatalf("stored %d records, want 1000 (err=%v)", count, err)
	}
	stored, err := repo.GetByID(data.records[0].ID)
	if err != nil {
		t.Fatalf("read imported record: %v", err)
	}
	if !stored.Verified || stored.VRFPublicKey == "" {
		t.Fatalf("imported record not stored as verified with a public key: %+v", stored)
	}

	again, err := lotteryapp.ImportRecords(repo, document)
	if err != nil {
		t.Fatalf("re-import document: %v", err)
	}
	if again.Imported != 0 || len(again.Rejected) != 1_000 {
		t.Fatalf("re-import = %+v, want 0 imported and 1000 rejected", again)
	}
	for _, rejection := range again.Rejections {
		if rejection.Reason != lotteryapp.ImportRejectExists {
			t.Fatalf("rejection %d has reason %q, want %q", rejection.Index, rejection.Reason, lotteryapp.ImportRejectExists)
		}
	}
}
