package sqlite

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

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
func (r *LotteryRepository) WithTx(tx *sql.Tx) lottery.Repository {
	return &LotteryRepository{db: r.db, dbPath: r.dbPath, exec: tx}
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

func saveLotteryRecord(exec lotteryExec, record *lottery.LotteryRecord) error {
	participantsJSON := arrayToJSON(record.Participants)
	winnersJSON := arrayToJSON(record.Winners)
	winnerAddressesJSON := arrayToJSON(record.WinnerAddresses)

	verified := 0
	if record.Verified {
		verified = 1
	}

	_, err := exec.Exec(`
		INSERT OR REPLACE INTO lottery_records
		(id, block_height, seed, participants, winners, winner_addresses, vrf_proof, vrf_output, timestamp, verified)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		record.ID,
		record.BlockHeight,
		record.Seed,
		participantsJSON,
		winnersJSON,
		winnerAddressesJSON,
		record.VRFProof,
		record.VRFOutput,
		record.Timestamp,
		verified,
	)
	if err != nil {
		return err
	}

	if record.VRFPublicKey == "" {
		_, err = exec.Exec(`DELETE FROM lottery_vrf_keys WHERE record_id = ?`, record.ID)
		return err
	}
	_, err = exec.Exec(`
		INSERT INTO lottery_vrf_keys (record_id, public_key)
		VALUES (?, ?)
		ON CONFLICT(record_id) DO UPDATE SET public_key = excluded.public_key
	`, record.ID, record.VRFPublicKey)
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
	if r.ftsAvailable {
		if match, searchable := ftsQueryTerm(term); searchable {
			// A term shared by most rows (e.g. "seed") matches the whole
			// index; FTS then has to sort the same page as LIKE and costs more.
			// Probe a bounded prefix of the match list and fall back when the
			// term is too broad, so the index never makes a dense search slower
			// than the scan it replaced.
			rowids, broad, err := r.ftsCandidateRowids(match, maxFTSPageMatches)
			if err != nil {
				return nil, err
			}
			if !broad {
				if len(rowids) == 0 {
					return r.list(`WHERE 1 = 0`, nil, limit, offset)
				}
				placeholders := strings.TrimSuffix(strings.Repeat("?,", len(rowids)), ",")
				args := make([]any, len(rowids))
				for i, rowid := range rowids {
					args[i] = rowid
				}
				return r.list(`WHERE l.rowid IN (`+placeholders+`)`, args, limit, offset)
			}
		}
	}
	where := `WHERE lower(l.id) LIKE ? ESCAPE '\' OR lower(l.seed) LIKE ? ESCAPE '\'
		OR lower(l.participants) LIKE ? ESCAPE '\' OR lower(l.winners) LIKE ? ESCAPE '\'`
	return r.list(where, []any{like, like, like, like}, limit, offset)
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
// backfills rows written before the index existed. It is idempotent so both
// the self-bootstrap path (API/desktop never run migrations) and migration
// 000010 can call it on an existing database without rebuilding anything.
//
// The indexed text is SQL LOWER of each column, matching the folding in the
// LIKE query this replaces. The trigram tokenizer is case-sensitive on that
// folded text; the term is folded by the same Go strings.ToLower that
// likeContains uses, so the two paths see identical strings for valid UTF-8
// input.
func (r *LotteryRepository) ensureSearchIndex() error {
	statements := []string{
		`CREATE VIRTUAL TABLE IF NOT EXISTS lottery_records_fts USING fts5(
			id, seed, participants, winners,
			tokenize = 'trigram case_sensitive 1 remove_diacritics 0'
		)`,
		`CREATE TRIGGER IF NOT EXISTS lottery_records_fts_ai AFTER INSERT ON lottery_records BEGIN
			INSERT INTO lottery_records_fts (rowid, id, seed, participants, winners)
			VALUES (new.rowid, lower(new.id), lower(new.seed), lower(new.participants), lower(new.winners));
		END`,
		`CREATE TRIGGER IF NOT EXISTS lottery_records_fts_ad AFTER DELETE ON lottery_records BEGIN
			DELETE FROM lottery_records_fts WHERE rowid = old.rowid;
		END`,
		`CREATE TRIGGER IF NOT EXISTS lottery_records_fts_au AFTER UPDATE ON lottery_records BEGIN
			DELETE FROM lottery_records_fts WHERE rowid = old.rowid;
			INSERT INTO lottery_records_fts (rowid, id, seed, participants, winners)
			VALUES (new.rowid, lower(new.id), lower(new.seed), lower(new.participants), lower(new.winners));
		END`,
		`INSERT INTO lottery_records_fts (rowid, id, seed, participants, winners)
		 SELECT rowid, lower(id), lower(seed), lower(participants), lower(winners)
		 FROM lottery_records
		 WHERE rowid NOT IN (SELECT rowid FROM lottery_records_fts)`,
	}
	for _, statement := range statements {
		if _, err := r.db.Exec(statement); err != nil {
			return fmt.Errorf("create lottery search index: %w", err)
		}
	}
	return nil
}

// maxFTSPageMatches bounds how many matches the index may return before the
// search falls back to the LIKE scan. Below it, reading and sorting the match
// list is cheaper than scanning the table; above it, the sort dominates and the
// original scan is the better path.
const maxFTSPageMatches = 32

// ftsCandidateRowids reads at most max+1 matching rowids. It returns the full
// list when the term is selective enough (broad=false), so the page query does
// not have to scan the FTS index a second time; it returns broad=true as soon
// as the term exceeds max, and the caller falls back to LIKE.
func (r *LotteryRepository) ftsCandidateRowids(match string, max int) ([]int64, bool, error) {
	rows, err := r.db.Query(
		`SELECT rowid FROM lottery_records_fts
		 WHERE lottery_records_fts MATCH ? LIMIT ?`,
		match, max+1,
	)
	if err != nil {
		return nil, false, fmt.Errorf("probe lottery search index: %w", err)
	}
	defer func() { _ = rows.Close() }()
	rowids := make([]int64, 0, max+1)
	for rows.Next() {
		var rowid int64
		if err := rows.Scan(&rowid); err != nil {
			return nil, false, fmt.Errorf("scan lottery search index: %w", err)
		}
		rowids = append(rowids, rowid)
		if len(rowids) > max {
			return nil, true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("probe lottery search index: %w", err)
	}
	return rowids, false, nil
}

// ftsQueryTerm reports whether term can use the trigram index and returns the
// FTS5 phrase to match. Terms shorter than three runes, invalid UTF-8, NULs and
// the empty term fall back to LIKE: trigram cannot index a shorter substring,
// and the fallback keeps those edge cases byte-for-byte identical.
func ftsQueryTerm(term string) (string, bool) {
	term = strings.TrimSpace(term)
	if term == "" || !utf8.ValidString(term) || strings.ContainsRune(term, 0) {
		return "", false
	}
	if utf8.RuneCountInString(term) < 3 {
		return "", false
	}
	term = strings.ToLower(term)
	return `"` + strings.ReplaceAll(term, `"`, `""`) + `"`, true
}
