package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/pplmx/aurora/internal/domain/lottery"
	"github.com/pplmx/aurora/internal/utils"
	_ "modernc.org/sqlite"
)

func arrayToJSON(arr []string) string {
	data, err := json.Marshal(arr)
	if err != nil {
		return "[]"
	}
	return string(data)
}

func jsonToArray(data string) []string {
	var arr []string
	if err := json.Unmarshal([]byte(data), &arr); err != nil {
		return nil
	}
	return arr
}

type lotteryExec interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

type LotteryRepository struct {
	db     *sql.DB
	dbPath string
	exec   lotteryExec
	// ftsAvailable remembers that ensureSearchIndex succeeded for this handle.
	// The zero value (including WithTx copies) falls back to LIKE, so a
	// transaction-scoped repository never assumes an index it did not create.
	ftsAvailable bool
	// ftsBulkWritable is set on a WithTx copy whose pool installed the search
	// index. It reports that the trigger-lifted writer can restore the schema
	// inside the caller's transaction, so SaveBatch may run one chunk that way.
	// It is deliberately separate from ftsAvailable: the search path's index
	// probe reads the pool connection and cannot see the transaction's
	// uncommitted rows, so reads through the copy keep taking the LIKE path.
	ftsBulkWritable bool
}

// lotteryNewestFirst is the one ordering every newest-first lottery read uses.
//
// Timestamps have one-second resolution, so two draws created in the same
// second tie. SQLite then returns them in index/rowid (insertion) order, which
// put the older draw first and made a page window able to repeat or skip a row
// between two requests. block_height carries the chain append order and breaks
// the tie newest-first; the id makes the order total when imported records
// share both a timestamp and a height.
const lotteryNewestFirst = `ORDER BY l.timestamp DESC, l.block_height DESC, l.id`

func NewLotteryRepository(dbPath string) (*LotteryRepository, error) {
	if err := utils.EnsureSQLiteDirectory(dbPath); err != nil {
		return nil, fmt.Errorf("failed to create data directory: %w", err)
	}

	database, err := sql.Open("sqlite", DSN(dbPath))
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	repo := &LotteryRepository{
		db:     database,
		dbPath: dbPath,
	}

	if err := repo.createTables(); err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("failed to create tables: %w", err)
	}
	if err := utils.RestrictSQLiteFiles(dbPath); err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("failed to secure database files: %w", err)
	}

	return repo, nil
}

// DBPath reports the SQLite file this repository writes. Export needs it to
// refuse a destination that aliases the live database: replacing that file
// with a JSON export destroys the store, even though the open handle keeps
// serving reads until the process exits.
func (r *LotteryRepository) DBPath() string { return r.dbPath }

// GetDB exposes the underlying pool for callers that need to share a
// blockchain transaction with the repository.
func (r *LotteryRepository) GetDB() *sql.DB {
	return r.db
}

func (r *LotteryRepository) q() lotteryExec {
	if r.exec != nil {
		return r.exec
	}
	return r.db
}

// WithTx returns a repository whose operations participate in tx.
//
// The copy inherits the pool's search-index knowledge as write capability only:
// SaveBatch may lift the index maintenance triggers inside tx and restore them
// before returning, while ListMatching still takes the LIKE path because its
// index probe reads the pool and would not see the transaction's uncommitted
// rows.
func (r *LotteryRepository) WithTx(tx *sql.Tx) lottery.Repository {
	return &LotteryRepository{
		db:              r.db,
		dbPath:          r.dbPath,
		exec:            tx,
		ftsBulkWritable: r.ftsAvailable,
	}
}

// WithTransaction runs fn in one write transaction on the repository's DB.
// The lottery use case passes this repository to the blockchain transaction
// writer so the record row and its audit block share one commit/rollback.
func (r *LotteryRepository) WithTransaction(fn func(tx *sql.Tx) error) error {
	return NewTxManager(r.db).WithTransaction(fn)
}

func (r *LotteryRepository) createTables() error {
	if _, err := r.db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		return fmt.Errorf("failed to set WAL mode: %w", err)
	}

	if _, err := r.db.Exec("PRAGMA foreign_keys=ON"); err != nil {
		return fmt.Errorf("failed to enable foreign keys: %w", err)
	}

	queries := []string{
		`CREATE TABLE IF NOT EXISTS lottery_records (
			id TEXT PRIMARY KEY,
			block_height INTEGER NOT NULL,
			seed TEXT NOT NULL,
			participants TEXT NOT NULL,
			winners TEXT NOT NULL,
			winner_addresses TEXT NOT NULL,
			vrf_proof TEXT NOT NULL,
			vrf_output TEXT NOT NULL,
			timestamp INTEGER NOT NULL,
			verified INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS lottery_vrf_keys (
			record_id TEXT PRIMARY KEY,
			public_key TEXT NOT NULL,
			FOREIGN KEY (record_id) REFERENCES lottery_records(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_lottery_block_height ON lottery_records(block_height)`,
		// The composite recency index is the ordering GetAll uses and its
		// leading timestamp column serves every timestamp-only lookup, so the
		// single-column index is dropped rather than maintained twice
		// (migration 000007 does the same).
		`DROP INDEX IF EXISTS idx_lottery_timestamp`,
		`CREATE INDEX IF NOT EXISTS idx_lottery_recency ON lottery_records(timestamp DESC, block_height DESC, id)`,
	}

	for _, query := range queries {
		if _, err := r.db.Exec(query); err != nil {
			return err
		}
	}
	if err := r.ensureSearchIndex(); err != nil {
		return err
	}
	r.ftsAvailable = true

	return nil
}

// lotteryMatchFilter is the definition of a lottery match: the stored column
// folded by SQL LOWER contains the folded and escaped term. ListMatching uses it
// as the scan fallback and as the re-check applied to index candidates.
const lotteryMatchFilter = `lower(l.id) LIKE ? ESCAPE '\' OR lower(l.seed) LIKE ? ESCAPE '\'
		OR lower(l.participants) LIKE ? ESCAPE '\' OR lower(l.winners) LIKE ? ESCAPE '\'`

// lotterySearch covers the columns lottery history search reads. The column
// order matches the placeholders in lotteryMatchFilter.
var lotterySearch = searchTable{
	index:   ftsTable{base: "lottery_records", columns: []string{"id", "seed", "participants", "winners"}},
	filter:  lotteryMatchFilter,
	rowid:   "l.rowid",
	columns: 4,
}

func (r *LotteryRepository) Save(record *lottery.LotteryRecord) error {
	if r.exec != nil {
		return saveLotteryRecord(r.exec, record)
	}

	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	if err := saveLotteryRecord(tx, record); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// SaveBatch stores records in one transaction. It is the optional batch path
// lotteryapp.ImportRecords probes for; Save and the SQL it issues are unchanged.
//
// A repository scoped to a caller transaction with WithTx writes through that
// executor and leaves commit/rollback to the enclosing WithTransaction. When
// the pool installed the search index and the chunk is large enough, that chunk
// runs the same trigger-lifted writer inside a savepoint of the caller's
// transaction; a failure rolls the savepoint back (rows and trigger DDL
// together) before this returns, so the caller's transaction is unchanged by
// the failed call and later trigger-maintained writes still work if it commits.
// Otherwise the chunk takes the per-record path. A pool-backed repository opens
// one transaction for the whole batch and rolls it back on the first write
// error, so a caller can safely replay the document on the per-record path when
// this returns an error.
//
// A pool-backed repository that built its search index writes chunks of at
// least ftsBulkMinRecords records with the FTS maintenance triggers lifted for
// the duration of the transaction: the index rows of replaced records are
// cleared, the chunk is written with prepared statements, the index is filled
// once for the chunk, and the triggers are recreated before the commit. The
// committed rows match the per-record path byte for byte. Small chunks,
// caller-transaction handles that did not inherit the pool's index, and
// repositories without the index keep using the per-record path, whose
// all-or-nothing contract every caller already relies on.
func (r *LotteryRepository) SaveBatch(records []*lottery.LotteryRecord) error {
	if !r.usesBulkFTSBatch(records) {
		return r.saveLotteryBatchPerRecord(records)
	}
	if tx, ok := r.exec.(*sql.Tx); ok {
		return r.saveLotteryBatchBulkInTx(tx, records)
	}
	return r.saveLotteryBatchBulk(records)
}

// usesBulkFTSBatch reports whether SaveBatch should lift the triggers for this
// chunk instead of writing it row by row. Both handle kinds can take it: a
// pool-backed repository opens its own transaction, and a WithTx-scoped
// repository whose pool built the index runs the chunk inside a savepoint of
// the caller's transaction. The index must exist and the chunk must be large
// enough for the fixed trigger DDL cost to pay off.
func (r *LotteryRepository) usesBulkFTSBatch(records []*lottery.LotteryRecord) bool {
	if len(records) < ftsBulkMinRecords {
		return false
	}
	if r.exec == nil {
		return r.ftsAvailable
	}
	_, isTx := r.exec.(*sql.Tx)
	return isTx && r.ftsBulkWritable
}

// saveLotteryBatchPerRecord is the original batch path: every record goes
// through saveLotteryRecord and the triggers maintain the index row by row. It
// is used for chunks below ftsBulkMinRecords, repositories without the search
// index, and caller-transaction handles that did not inherit the pool's index.
func (r *LotteryRepository) saveLotteryBatchPerRecord(records []*lottery.LotteryRecord) error {
	if r.exec != nil {
		for _, record := range records {
			if err := saveLotteryRecord(r.exec, record); err != nil {
				return err
			}
		}
		return nil
	}

	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	for _, record := range records {
		if err := saveLotteryRecord(tx, record); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// saveLotteryBatchBulk writes one chunk with the FTS triggers lifted. The
// commit publishes the rows and the restored trigger DDL together; a failure
// rolls both back, so the caller sees the same all-or-nothing contract as the
// per-record path.
func (r *LotteryRepository) saveLotteryBatchBulk(records []*lottery.LotteryRecord) error {
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	if err := bulkSaveLotteryRecords(tx, records); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// lotteryBulkSavepoint scopes one trigger-lifted chunk inside a caller's
// transaction. A savepoint is how the chunk's rows and its trigger DDL are
// undone together without rolling back the caller's earlier work: SQLite rolls
// schema changes back to a savepoint exactly like row changes.
const lotteryBulkSavepoint = "aurora_lottery_bulk_fts"

// saveLotteryBatchBulkInTx writes one chunk through the caller's transaction.
// It commits and rolls back nothing; the caller's WithTransaction still owns
// the transaction. The savepoint makes the call itself all-or-nothing: on
// success the chunk's rows and the restored triggers join the caller's
// transaction, and on failure the transaction returns to the state it had
// before the call. That is why a caller that ignores the returned error and
// commits anyway cannot publish a schema without the maintenance triggers —
// which would silently break the search index for every later write.
func (r *LotteryRepository) saveLotteryBatchBulkInTx(tx *sql.Tx, records []*lottery.LotteryRecord) error {
	if _, err := tx.Exec("SAVEPOINT " + lotteryBulkSavepoint); err != nil {
		return fmt.Errorf("open lottery bulk savepoint: %w", err)
	}
	if err := bulkSaveLotteryRecords(tx, records); err != nil {
		return abandonLotteryBulkSavepoint(tx, err)
	}
	if _, err := tx.Exec("RELEASE " + lotteryBulkSavepoint); err != nil {
		return abandonLotteryBulkSavepoint(tx, fmt.Errorf("release lottery bulk savepoint: %w", err))
	}
	return nil
}

// abandonLotteryBulkSavepoint rolls the caller's transaction back to the state
// before the bulk chunk and releases the savepoint. Both statements run in the
// caller's transaction, so the restore is part of whatever the caller commits
// or rolls back next.
func abandonLotteryBulkSavepoint(tx *sql.Tx, cause error) error {
	if _, err := tx.Exec("ROLLBACK TO " + lotteryBulkSavepoint); err != nil {
		return errors.Join(cause, fmt.Errorf("roll back lottery bulk savepoint: %w", err))
	}
	if _, err := tx.Exec("RELEASE " + lotteryBulkSavepoint); err != nil {
		return errors.Join(cause, fmt.Errorf("release lottery bulk savepoint: %w", err))
	}
	return cause
}

const (
	// ftsBulkMinRecords is the chunk size at which lifting the FTS maintenance
	// triggers for one transaction costs less than letting them fire per row.
	// The phase-10 prototype measured 16 as the conservative break-even point
	// (8 records were already faster, 4 were flat, 1-2 were slower because of
	// the fixed DDL cost). The import path chunks at 512 records, so only its
	// last chunk can fall below this, and the per-record path keeps that case
	// semantics identical.
	ftsBulkMinRecords = 16

	// ftsBulkIDsPerStatement bounds the ids or rowids in one IN (...) so a
	// SaveBatch larger than the import chunk stays well below SQLite's
	// host-parameter limit. The replaced-row cleanup and the chunk-local index
	// write use it.
	ftsBulkIDsPerStatement = 400
)

// The statements saveLotteryRecord issues. The bulk writer prepares the same
// text, so both paths write byte-identical rows.
const (
	insertLotteryRecordSQL = `INSERT OR REPLACE INTO lottery_records
		(id, block_height, seed, participants, winners, winner_addresses, vrf_proof, vrf_output, timestamp, verified)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	deleteLotteryVRFKeySQL = `DELETE FROM lottery_vrf_keys WHERE record_id = ?`

	deleteLotteryFTSRowByIDSQL = `DELETE FROM lottery_records_fts
		WHERE rowid IN (SELECT rowid FROM lottery_records WHERE id = ?)`

	upsertLotteryVRFKeySQL = `INSERT INTO lottery_vrf_keys (record_id, public_key)
		VALUES (?, ?)
		ON CONFLICT(record_id) DO UPDATE SET public_key = excluded.public_key`
)

// bulkSaveLotteryRecords writes one chunk in the caller's transaction while the
// FTS maintenance triggers are dropped. Order matters:
//
//  1. Drop the three triggers, so the writes below do no per-row FTS work.
//  2. Delete the index rows of every record the batch can replace. With the
//     triggers gone, INSERT OR REPLACE's implicit DELETE no longer removes the
//     old index row, so a replaced record would otherwise leak one FTS row per
//     rewrite.
//  3. Insert the records and their VRF keys with prepared statements, in slice
//     order, exactly as saveLotteryRecord does.
//  4. Delete the index rows that now share a rowid with a row written in step
//  3. A rowid freed by an earlier DELETE is reused by the next insert, and an
//     older database can carry a stale index row at that rowid (REPLACE's
//     implicit delete does not fire the delete trigger when recursive triggers
//     are off; current per-record writes clear the id's row first, but legacy
//     leftovers remain). The trigger path overwrites such a row; the chunk-local
//     index write below would hit it as a duplicate, so the bulk path clears it
//     first.
//  5. Fill in the index for the rows just written: resolve this chunk's ids to
//     their current base rowids and insert the SQL LOWER projection for exactly
//     those rowids. Only the chunk's rows can be missing here: the repository
//     indexed every pre-existing row when it opened (and the triggers kept it
//     current), while the two deletes above removed the index rows the chunk
//     replaced. The previous statement backfilled with
//     `rowid NOT IN (SELECT rowid FROM lottery_records_fts)`, which read the
//     whole index once per chunk; the 72k stress spent a growing share of each
//     chunk's lock there. The chunk-local statements are bounded by the chunk,
//     so their cost does not grow with the rows imported before it.
//  6. Recreate the triggers so the schema after the commit is the one the
//     migration and ensureSearchIndex install.
//
// Every statement runs on tx, so a failure at any step rolls back the data and
// the DDL together and leaves the caller's previous state intact.
func bulkSaveLotteryRecords(tx *sql.Tx, records []*lottery.LotteryRecord) error {
	createTriggers := lotteryFTSTriggerStatements()

	for _, statement := range lotteryFTSTriggerDropStatements() {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("drop lottery search trigger: %w", err)
		}
	}
	if err := deleteLotteryFTSRowsForRecords(tx, records); err != nil {
		return fmt.Errorf("clear replaced lottery index rows: %w", err)
	}
	if err := insertLotteryRecordBatch(tx, records); err != nil {
		return err
	}
	if err := deleteLotteryFTSRowsForRecords(tx, records); err != nil {
		return fmt.Errorf("clear reused lottery index rowids: %w", err)
	}
	if err := indexLotteryBatch(tx, records); err != nil {
		return fmt.Errorf("index lottery batch: %w", err)
	}
	for _, statement := range createTriggers {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("recreate lottery search trigger: %w", err)
		}
	}
	return nil
}

// deleteLotteryFTSRowsForRecords removes the index rows currently attached to
// the base rows with these ids. The bulk writer calls it twice: before the
// inserts to remove the rows of records it is about to replace, and after them
// to remove a stale row that sits at a reused rowid. A duplicate id inside the
// chunk has at most one base row after the inserts, so the second call covers
// it as well.
func deleteLotteryFTSRowsForRecords(tx *sql.Tx, records []*lottery.LotteryRecord) error {
	index := lotterySearch.index
	for start := 0; start < len(records); start += ftsBulkIDsPerStatement {
		end := min(start+ftsBulkIDsPerStatement, len(records))
		chunk := records[start:end]
		args := make([]any, len(chunk))
		for i, record := range chunk {
			args[i] = record.ID
		}
		query := fmt.Sprintf(`DELETE FROM %s WHERE rowid IN (
			SELECT rowid FROM %s WHERE id IN (%s))`,
			index.name(), index.base, bulkPlaceholders(len(chunk)))
		if _, err := tx.Exec(query, args...); err != nil {
			return err
		}
	}
	return nil
}

// bulkPlaceholders builds the "?,?,..." list for one bounded IN (...) clause.
func bulkPlaceholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// indexLotteryBatch fills the index rows of the chunk that was just written.
// It resolves the chunk's ids to their current base rowids and inserts the
// trigger's SQL LOWER projection for exactly those rowids, in statements bounded
// by ftsBulkIDsPerStatement. deleteLotteryFTSRowsForRecords has already removed
// any index row attached to a chunk rowid (replaced ids and reused rowids), so
// the plain INSERT can neither duplicate nor collide: rowids are unique while
// ids are not (a repeated id resolves to the one base row it ended up in).
//
// The chunk-local statements replace the former
// `rowid NOT IN (SELECT rowid FROM lottery_records_fts)` backfill, which had to
// walk the whole index once per chunk: an import of N rows paid
// O(chunks x already indexed rows) for the backfill alone. Resolving rowids
// first, rather than selecting the text by `id IN (...)` directly, keeps the
// index write keyed by the rowid the triggers themselves use.
func indexLotteryBatch(tx *sql.Tx, records []*lottery.LotteryRecord) error {
	index := lotterySearch.index
	selectValues := make([]string, len(index.columns))
	for i, column := range index.columns {
		selectValues[i] = "lower(" + column + ")"
	}
	selectList := strings.Join(selectValues, ", ")

	for start := 0; start < len(records); start += ftsBulkIDsPerStatement {
		end := min(start+ftsBulkIDsPerStatement, len(records))
		rowids, err := lotteryChunkRowIDs(tx, index.base, records[start:end])
		if err != nil {
			return err
		}
		if err := insertLotteryFTSRowsByRowID(tx, index, selectList, rowids); err != nil {
			return err
		}
	}
	return nil
}

// lotteryChunkRowIDs resolves one bounded sub-chunk of ids to the base rowids
// they occupy after the inserts. Every id exists (insertLotteryRecordBatch just
// wrote it) and the primary key makes each id resolve to a single row, so a
// chunk with duplicate ids still yields one rowid per distinct id.
func lotteryChunkRowIDs(tx *sql.Tx, base string, records []*lottery.LotteryRecord) ([]int64, error) {
	args := make([]any, len(records))
	for i, record := range records {
		args[i] = record.ID
	}
	rows, err := tx.Query(fmt.Sprintf(`SELECT rowid FROM %s WHERE id IN (%s)`,
		base, bulkPlaceholders(len(records))), args...)
	if err != nil {
		return nil, fmt.Errorf("resolve lottery chunk rowids: %w", err)
	}
	defer func() { _ = rows.Close() }()

	rowids := make([]int64, 0, len(records))
	for rows.Next() {
		var rowid int64
		if err := rows.Scan(&rowid); err != nil {
			return nil, fmt.Errorf("scan lottery chunk rowid: %w", err)
		}
		rowids = append(rowids, rowid)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("resolve lottery chunk rowids: %w", err)
	}
	return rowids, nil
}

// insertLotteryFTSRowsByRowID inserts the SQL LOWER projection of the base rows
// at these rowids. The rowid list is bounded by ftsBulkIDsPerStatement, and an
// empty list (only possible for an empty chunk) writes nothing.
func insertLotteryFTSRowsByRowID(tx *sql.Tx, index ftsTable, selectList string, rowids []int64) error {
	for start := 0; start < len(rowids); start += ftsBulkIDsPerStatement {
		end := min(start+ftsBulkIDsPerStatement, len(rowids))
		batch := rowids[start:end]
		args := make([]any, len(batch))
		for i, rowid := range batch {
			args[i] = rowid
		}
		query := fmt.Sprintf(`INSERT INTO %s (rowid, %s)
			SELECT rowid, %s FROM %s WHERE rowid IN (%s)`,
			index.name(), strings.Join(index.columns, ", "), selectList, index.base,
			bulkPlaceholders(len(batch)))
		if _, err := tx.Exec(query, args...); err != nil {
			return fmt.Errorf("insert lottery index rows: %w", err)
		}
	}
	return nil
}

// insertLotteryRecordBatch writes the chunk's records and VRF keys with one
// prepared statement per statement kind. The per-record loop keeps saveLottery-
// Record's order, including the keyless DELETE branch, so a later record with
// the same id overrides an earlier one exactly as it would on the per-row path.
func insertLotteryRecordBatch(tx *sql.Tx, records []*lottery.LotteryRecord) error {
	insertRecord, err := tx.Prepare(insertLotteryRecordSQL)
	if err != nil {
		return fmt.Errorf("prepare lottery record insert: %w", err)
	}
	defer func() { _ = insertRecord.Close() }()

	upsertKey, err := tx.Prepare(upsertLotteryVRFKeySQL)
	if err != nil {
		return fmt.Errorf("prepare lottery vrf key upsert: %w", err)
	}
	defer func() { _ = upsertKey.Close() }()

	deleteKey, err := tx.Prepare(deleteLotteryVRFKeySQL)
	if err != nil {
		return fmt.Errorf("prepare lottery vrf key delete: %w", err)
	}
	defer func() { _ = deleteKey.Close() }()

	for _, record := range records {
		if _, err := insertRecord.Exec(lotteryRecordInsertArgs(record)...); err != nil {
			return err
		}
		if record.VRFPublicKey == "" {
			if _, err := deleteKey.Exec(record.ID); err != nil {
				return err
			}
			continue
		}
		if _, err := upsertKey.Exec(record.ID, record.VRFPublicKey); err != nil {
			return err
		}
	}
	return nil
}

// lotteryFTSTriggerDropStatements names the three triggers the bulk path lifts.
func lotteryFTSTriggerDropStatements() []string {
	name := lotterySearch.index.name()
	return []string{
		"DROP TRIGGER IF EXISTS " + name + "_ai",
		"DROP TRIGGER IF EXISTS " + name + "_ad",
		"DROP TRIGGER IF EXISTS " + name + "_au",
	}
}

// lotteryFTSTriggerStatements builds the three CREATE TRIGGER statements with
// the same text ensureFTSTable (search.go) installs. That helper takes a
// *sql.DB and cannot run inside the bulk transaction, so the text is reproduced
// here; the bulk tests compare the committed sqlite_master rows and the search
// results against a bootstrapped database, so a drift between the two copies
// fails loudly.
func lotteryFTSTriggerStatements() []string {
	index := lotterySearch.index
	columns := strings.Join(index.columns, ", ")
	newValues := make([]string, len(index.columns))
	for i, column := range index.columns {
		newValues[i] = "lower(new." + column + ")"
	}
	return []string{
		fmt.Sprintf(`CREATE TRIGGER IF NOT EXISTS %s_ai AFTER INSERT ON %s BEGIN
			INSERT INTO %s (rowid, %s)
			VALUES (new.rowid, %s);
		END`, index.name(), index.base, index.name(), columns, strings.Join(newValues, ", ")),
		fmt.Sprintf(`CREATE TRIGGER IF NOT EXISTS %s_ad AFTER DELETE ON %s BEGIN
			DELETE FROM %s WHERE rowid = old.rowid;
		END`, index.name(), index.base, index.name()),
		fmt.Sprintf(`CREATE TRIGGER IF NOT EXISTS %s_au AFTER UPDATE ON %s BEGIN
			DELETE FROM %s WHERE rowid = old.rowid;
			INSERT INTO %s (rowid, %s)
			VALUES (new.rowid, %s);
		END`, index.name(), index.base, index.name(), index.name(), columns, strings.Join(newValues, ", ")),
	}
}

// lotteryRecordInsertArgs encodes one record in insertLotteryRecordSQL's column
// order. Save and the bulk writer share it, so both paths persist identical
// bytes (including the JSON array encoding and the Verified bit).
func lotteryRecordInsertArgs(record *lottery.LotteryRecord) []any {
	verified := 0
	if record.Verified {
		verified = 1
	}
	return []any{
		record.ID,
		record.BlockHeight,
		record.Seed,
		arrayToJSON(record.Participants),
		arrayToJSON(record.Winners),
		arrayToJSON(record.WinnerAddresses),
		record.VRFProof,
		record.VRFOutput,
		record.Timestamp,
		verified,
	}
}

func saveLotteryRecord(exec lotteryExec, record *lottery.LotteryRecord) error {
	// INSERT OR REPLACE reuses or replaces the row, but SQLite only fires the
	// AFTER DELETE trigger when recursive triggers are enabled (they are not),
	// so a replaced record would keep its old FTS row at the old rowid. The
	// search re-check hides such a row, but the index would grow one orphan per
	// replacement and a later rowid reuse could point at the wrong text. Clear
	// the id's old index row first; the INSERT trigger fills the new one.
	if _, err := exec.Exec(deleteLotteryFTSRowByIDSQL, record.ID); err != nil {
		return err
	}
	_, err := exec.Exec(insertLotteryRecordSQL, lotteryRecordInsertArgs(record)...)
	if err != nil {
		return err
	}

	if record.VRFPublicKey == "" {
		_, err = exec.Exec(deleteLotteryVRFKeySQL, record.ID)
		return err
	}
	_, err = exec.Exec(upsertLotteryVRFKeySQL, record.ID, record.VRFPublicKey)
	return err
}

func (r *LotteryRepository) GetByID(id string) (*lottery.LotteryRecord, error) {
	var seed, participantsJSON, winnersJSON, winnerAddressesJSON, vrfProof, vrfOutput, vrfPublicKey string
	var blockHeight, timestamp int64
	var verified int

	err := r.q().QueryRow(`
		SELECT l.id, l.block_height, l.seed, l.participants, l.winners, l.winner_addresses,
		       l.vrf_proof, l.vrf_output, COALESCE(k.public_key, ''), l.timestamp, l.verified
		FROM lottery_records l
		LEFT JOIN lottery_vrf_keys k ON k.record_id = l.id
		WHERE l.id = ?
	`, id).Scan(&id, &blockHeight, &seed, &participantsJSON, &winnersJSON, &winnerAddressesJSON, &vrfProof, &vrfOutput, &vrfPublicKey, &timestamp, &verified)

	if err == sql.ErrNoRows {
		return nil, lottery.ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	participants := jsonToArray(participantsJSON)
	winners := jsonToArray(winnersJSON)
	winnerAddresses := jsonToArray(winnerAddressesJSON)

	return &lottery.LotteryRecord{
		ID:              id,
		BlockHeight:     blockHeight,
		Seed:            seed,
		Participants:    participants,
		Winners:         winners,
		WinnerAddresses: winnerAddresses,
		VRFProof:        vrfProof,
		VRFOutput:       vrfOutput,
		VRFPublicKey:    vrfPublicKey,
		Timestamp:       timestamp,
		Verified:        verified == 1,
	}, nil
}

func (r *LotteryRepository) GetAll() ([]*lottery.LotteryRecord, error) {
	return r.List(0, 0)
}

func (r *LotteryRepository) Count() (int, error) {
	var count int
	err := r.q().QueryRow(`SELECT COUNT(*) FROM lottery_records`).Scan(&count)
	return count, err
}

func (r *LotteryRepository) List(limit, offset int) ([]*lottery.LotteryRecord, error) {
	return r.list("", nil, limit, offset)
}

// ListMatching searches the stored draws by id, seed, participants and winners.
// The two arrays live as JSON text, so a LIKE over the column matches a name
// the way a reader typing it expects.
func (r *LotteryRepository) ListMatching(term string, limit, offset int) ([]*lottery.LotteryRecord, error) {
	// The escaping lives in likeContains: a seed with a percent sign must match
	// literally, like the audit trail's search.
	like, ok := likeContains(term)
	if !ok {
		return r.List(limit, offset)
	}
	where, args, matched, err := lotterySearch.where(r.db, r.ftsAvailable, term, like)
	if err != nil {
		return nil, err
	}
	if !matched {
		return nil, nil
	}
	return r.list(where, args, limit, offset)
}

// list is the one paged read: List and ListMatching differ only in the WHERE
// clause, and both keep the newest-first order and the VRF key join.
func (r *LotteryRepository) list(where string, args []any, limit, offset int) ([]*lottery.LotteryRecord, error) {
	if limit <= 0 {
		limit = -1
	}
	if offset < 0 {
		offset = 0
	}
	queryArgs := append(append([]any{}, args...), limit, offset)
	rows, err := r.q().Query(`
		SELECT l.id, l.block_height, l.seed, l.participants, l.winners, l.winner_addresses,
		       l.vrf_proof, l.vrf_output, COALESCE(k.public_key, ''), l.timestamp, l.verified
		FROM lottery_records l
		LEFT JOIN lottery_vrf_keys k ON k.record_id = l.id
		`+where+`
		`+lotteryNewestFirst+`
		LIMIT ? OFFSET ?
	`, queryArgs...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return scanLotteryRecords(rows)
}

// scanLotteryRecords decodes one page of joined lottery rows. Every paged read
// uses it, so the column order and the JSON array decoding live in one place.
func scanLotteryRecords(rows *sql.Rows) ([]*lottery.LotteryRecord, error) {
	var records []*lottery.LotteryRecord
	for rows.Next() {
		var id, seed, participantsJSON, winnersJSON, winnerAddressesJSON, vrfProof, vrfOutput, vrfPublicKey string
		var blockHeight, timestamp int64
		var verified int

		if err := rows.Scan(&id, &blockHeight, &seed, &participantsJSON, &winnersJSON, &winnerAddressesJSON, &vrfProof, &vrfOutput, &vrfPublicKey, &timestamp, &verified); err != nil {
			return nil, err
		}

		records = append(records, &lottery.LotteryRecord{
			ID:              id,
			BlockHeight:     blockHeight,
			Seed:            seed,
			Participants:    jsonToArray(participantsJSON),
			Winners:         jsonToArray(winnersJSON),
			WinnerAddresses: jsonToArray(winnerAddressesJSON),
			VRFProof:        vrfProof,
			VRFOutput:       vrfOutput,
			VRFPublicKey:    vrfPublicKey,
			Timestamp:       timestamp,
			Verified:        verified == 1,
		})
	}

	return records, rows.Err()
}

func (r *LotteryRepository) GetByBlockHeight(height int64) ([]*lottery.LotteryRecord, error) {
	rows, err := r.q().Query(`
		SELECT l.id, l.block_height, l.seed, l.participants, l.winners, l.winner_addresses,
		       l.vrf_proof, l.vrf_output, COALESCE(k.public_key, ''), l.timestamp, l.verified
		FROM lottery_records l
		LEFT JOIN lottery_vrf_keys k ON k.record_id = l.id
		WHERE l.block_height = ?
		`+lotteryNewestFirst+`
	`, height)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return scanLotteryRecords(rows)
}

func (r *LotteryRepository) Close() error {
	if r.db != nil {
		return r.db.Close()
	}
	return nil
}

// ensureSearchIndex creates the FTS5 trigram index that backs ListMatching and
// backfills rows written before the index existed. The indexed text is SQL
// LOWER of each column, matching the folding in the LIKE query this replaces;
// the term is folded by the same Go strings.ToLower that likeContains uses, so
// the two paths see identical strings for valid UTF-8 input.
func (r *LotteryRepository) ensureSearchIndex() error {
	return ensureFTSTable(r.db, lotterySearch.index)
}
