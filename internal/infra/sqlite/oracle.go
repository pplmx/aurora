package sqlite

import (
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/pplmx/aurora/internal/domain/oracle"
	"github.com/pplmx/aurora/internal/utils"
	_ "modernc.org/sqlite"
)

type oracleExec interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

type OracleRepository struct {
	db   *sql.DB
	exec oracleExec
	// ftsAvailable reports that the trigram search index exists for this
	// handle. The zero value (including WithTx copies) keeps the LIKE
	// fallback, so a transaction-scoped repository never assumes an index it
	// did not create.
	ftsAvailable bool
}

func NewOracleRepository(path string) (*OracleRepository, error) {
	if err := utils.EnsureSQLiteDirectory(path); err != nil {
		return nil, fmt.Errorf("failed to create directory: %w", err)
	}

	db, err := sql.Open("sqlite", DSN(path))
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	repo := &OracleRepository{db: db}
	if err := repo.initTables(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("failed to init tables: %w", err)
	}
	if err := utils.RestrictSQLiteFiles(path); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("failed to secure database files: %w", err)
	}
	return repo, nil
}

// Close releases the underlying SQLite connection. Matching the sibling
// repositories (LotteryRepository/NFTRepository/TokenRepository), callers own
// the handle and should Close it when done so temp/test file locks are
// released on all platforms (Windows in particular).
func (r *OracleRepository) Close() error {
	return r.db.Close()
}

func (r *OracleRepository) q() oracleExec {
	if r.exec != nil {
		return r.exec
	}
	return r.db
}

// WithTx returns a repository whose operations participate in tx.
func (r *OracleRepository) WithTx(tx *sql.Tx) oracle.Repository {
	return &OracleRepository{db: r.db, exec: tx}
}

// WithTransaction runs fn in one write transaction on the repository's DB.
// FetchDataUseCase passes this repository to the blockchain transaction writer
// so an observation and its audit block commit or roll back together.
func (r *OracleRepository) WithTransaction(fn func(tx *sql.Tx) error) error {
	return NewTxManager(r.db).WithTransaction(fn)
}

// GetDB exposes the underlying pool for callers that need to share a
// transaction manager with the repository.
func (r *OracleRepository) GetDB() *sql.DB {
	return r.db
}

func (r *OracleRepository) initTables() error {
	if _, err := r.db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		return fmt.Errorf("failed to set WAL mode: %w", err)
	}

	queries := []string{
		`CREATE TABLE IF NOT EXISTS data_sources (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			url TEXT NOT NULL,
			type TEXT,
			method TEXT DEFAULT 'GET',
			headers TEXT,
			path TEXT,
			interval INTEGER DEFAULT 60,
			enabled INTEGER DEFAULT 1,
			created_at INTEGER
		)`,
		`CREATE TABLE IF NOT EXISTS oracle_data (
			id TEXT PRIMARY KEY,
			source_id TEXT NOT NULL,
			value TEXT,
			raw_response TEXT,
			timestamp INTEGER,
			block_height INTEGER
		)`,
		`CREATE INDEX IF NOT EXISTS idx_oracle_data_source ON oracle_data(source_id)`,
		`CREATE INDEX IF NOT EXISTS idx_oracle_data_timestamp ON oracle_data(timestamp)`,
		// Per-source history reads filter on source_id and order by timestamp
		// DESC. With only the single-column index SQLite had to build a temp
		// B-tree for that sort and only then apply LIMIT (measured with
		// EXPLAIN QUERY PLAN). The composite index serves both the filter and
		// the order, so the LIMIT becomes a real early stop (v1.100).
		`CREATE INDEX IF NOT EXISTS idx_oracle_data_source_ts ON oracle_data(source_id, timestamp DESC)`,
		// ListSources pages newest first. The compound index adds a
		// deterministic id tie-breaker; without an ordered index SQLite scans
		// and sorts the table in a temp B-tree (measured).
		`CREATE INDEX IF NOT EXISTS idx_oracle_sources_created ON data_sources(created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_oracle_sources_page ON data_sources(created_at DESC, id)`,
	}

	for _, query := range queries {
		if _, err := r.db.Exec(query); err != nil {
			return fmt.Errorf("failed to exec query: %w", err)
		}
	}
	// The search index is created after the table it covers, and failure is
	// returned rather than swallowed: a repository that silently searched
	// without its index would still be correct but would scan on every read.
	if err := ensureFTSTable(r.db, oracleSearch.index); err != nil {
		return err
	}
	r.ftsAvailable = true
	return nil
}

// oracleMatchFilter is the definition of a data-source match: the stored column
// folded by SQL LOWER contains the folded and escaped term. ListMatchingSources
// uses it as the scan fallback and as the re-check applied to index candidates.
const oracleMatchFilter = `lower(id) LIKE ? ESCAPE '\' OR lower(name) LIKE ? ESCAPE '\'
		OR lower(type) LIKE ? ESCAPE '\' OR lower(url) LIKE ? ESCAPE '\'`

// oracleSearch covers the columns data-source search reads. The column order
// matches the placeholders in oracleMatchFilter.
var oracleSearch = searchTable{
	index:   ftsTable{base: "data_sources", columns: []string{"id", "name", "type", "url"}},
	filter:  oracleMatchFilter,
	rowid:   "rowid",
	columns: 4,
}

func (r *OracleRepository) SaveData(data *oracle.OracleData) error {
	if data.ID == "" {
		data.ID = uuid.New().String()
	}
	if data.Timestamp == 0 {
		data.Timestamp = time.Now().Unix()
	}
	_, err := r.q().Exec(
		`INSERT OR REPLACE INTO oracle_data (id, source_id, value, raw_response, timestamp, block_height)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		data.ID, data.SourceID, data.Value, data.RawResponse, data.Timestamp, data.BlockHeight,
	)
	return err
}

// GetDataBySource returns one newest-first page of a source's readings. A
// non-positive limit is unbounded, the same contract the other repositories
// implement (negate to -1 so SQLite reads it as "no limit"); it used to
// silently answer 100 rows, so a caller asking for everything got a truncated
// list with no indication that more existed.
func (r *OracleRepository) GetDataBySource(sourceID string, limit int) ([]*oracle.OracleData, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := r.q().Query(
		// Same-second readings keep insertion order, so a list stays stable page
		// to page and "latest" is the row the list shows first.
		`SELECT id, source_id, value, raw_response, timestamp, block_height FROM oracle_data WHERE source_id = ? ORDER BY timestamp DESC, rowid ASC LIMIT ?`,
		sourceID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var data []*oracle.OracleData
	for rows.Next() {
		d := &oracle.OracleData{}
		if err := rows.Scan(&d.ID, &d.SourceID, &d.Value, &d.RawResponse, &d.Timestamp, &d.BlockHeight); err != nil {
			return nil, err
		}
		data = append(data, d)
	}
	return data, rows.Err()
}

func (r *OracleRepository) GetLatestData(sourceID string) (*oracle.OracleData, error) {
	row := r.q().QueryRow(
		`SELECT id, source_id, value, raw_response, timestamp, block_height FROM oracle_data WHERE source_id = ? ORDER BY timestamp DESC, rowid ASC LIMIT 1`,
		sourceID,
	)
	d := &oracle.OracleData{}
	err := row.Scan(&d.ID, &d.SourceID, &d.Value, &d.RawResponse, &d.Timestamp, &d.BlockHeight)
	if err == sql.ErrNoRows {
		// "No data yet for this source" is an empty result, not an error — the
		// interface contract (and the domain InmemRepo) return (nil, nil) here.
		// Returning the generic sqlite ErrNotFound made /oracle/latest 500 on a
		// known-but-empty source because the sentinel is unclassified (ISS-130).
		return nil, nil
	}
	return d, err
}

func (r *OracleRepository) SaveSource(source *oracle.DataSource) error {
	if source.ID == "" {
		source.ID = uuid.New().String()
	}
	if source.CreatedAt == 0 {
		source.CreatedAt = time.Now().Unix()
	}
	if source.Method == "" {
		source.Method = "GET"
	}
	enabled := 0
	if source.Enabled {
		enabled = 1
	}
	_, err := r.q().Exec(
		`INSERT OR REPLACE INTO data_sources (id, name, url, type, method, headers, path, interval, enabled, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		source.ID, source.Name, source.URL, source.Type, source.Method, source.Headers, source.Path, source.Interval, enabled, source.CreatedAt,
	)
	return err
}

func (r *OracleRepository) GetSource(id string) (*oracle.DataSource, error) {
	row := r.q().QueryRow(
		`SELECT id, name, url, type, method, headers, path, interval, enabled, created_at FROM data_sources WHERE id = ?`,
		id,
	)
	ds := &oracle.DataSource{}
	var enabled int
	err := row.Scan(&ds.ID, &ds.Name, &ds.URL, &ds.Type, &ds.Method, &ds.Headers, &ds.Path, &ds.Interval, &enabled, &ds.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	ds.Enabled = enabled == 1
	return ds, err
}

func (r *OracleRepository) ListSources(limit, offset int) ([]*oracle.DataSource, error) {
	return r.listSources("", nil, limit, offset)
}

// ListMatchingSources searches the registered feeds by id, name, type and URL, so
// a search finds a source whose row is not on the loaded page. The escaping and
// case-folding mirror the token, NFT, lottery and audit searches.
func (r *OracleRepository) ListMatchingSources(term string, limit, offset int) ([]*oracle.DataSource, error) {
	like, ok := likeContains(term)
	if !ok {
		return r.ListSources(limit, offset)
	}
	where, args, matched, err := oracleSearch.where(r.db, r.ftsAvailable, term, like)
	if err != nil {
		return nil, err
	}
	if !matched {
		return nil, nil
	}
	return r.listSources(where, args, limit, offset)
}

// listSources is the one paged read: ListSources and ListMatchingSources differ
// only in the WHERE clause, and both keep the newest-first order.
func (r *OracleRepository) listSources(where string, args []any, limit, offset int) ([]*oracle.DataSource, error) {
	if limit <= 0 {
		limit = -1
	}
	if offset < 0 {
		offset = 0
	}
	queryArgs := append(append([]any{}, args...), limit, offset)
	rows, err := r.q().Query(
		`SELECT id, name, url, type, method, headers, path, interval, enabled, created_at
		 FROM data_sources `+where+` ORDER BY created_at DESC, id LIMIT ? OFFSET ?`,
		queryArgs...,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var sources []*oracle.DataSource
	for rows.Next() {
		ds := &oracle.DataSource{}
		var enabled int
		if err := rows.Scan(&ds.ID, &ds.Name, &ds.URL, &ds.Type, &ds.Method, &ds.Headers, &ds.Path, &ds.Interval, &enabled, &ds.CreatedAt); err != nil {
			return nil, err
		}
		ds.Enabled = enabled == 1
		sources = append(sources, ds)
	}
	return sources, rows.Err()
}

func (r *OracleRepository) CountSources() (int, error) {
	var count int
	err := r.q().QueryRow(`SELECT COUNT(*) FROM data_sources`).Scan(&count)
	return count, err
}

func (r *OracleRepository) UpdateSource(ds *oracle.DataSource) error {
	enabled := 0
	if ds.Enabled {
		enabled = 1
	}
	_, err := r.q().Exec(
		`UPDATE data_sources SET name = ?, url = ?, type = ?, method = ?, headers = ?, path = ?, interval = ?, enabled = ? WHERE id = ?`,
		ds.Name, ds.URL, ds.Type, ds.Method, ds.Headers, ds.Path, ds.Interval, enabled, ds.ID,
	)
	return err
}

// SetSourceEnabled atomically updates only the `enabled` column
// of the data source identified by id. Unlike
// GetSource→mutate→UpdateSource, this primitive does not touch
// the other columns and so cannot clobber a concurrent writer
// that is updating url, headers, interval, etc.
//
// Returns oracle.ErrSourceNotFound (from the SQLite layer's
// ErrNotFound alias) when no row matches; the caller is
// expected to map that to a 404 in the API layer.
func (r *OracleRepository) SetSourceEnabled(id string, enabled bool) error {
	val := 0
	if enabled {
		val = 1
	}
	res, err := r.q().Exec(`UPDATE data_sources SET enabled = ? WHERE id = ?`, val, id)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *OracleRepository) DeleteSource(id string) error {
	res, err := r.q().Exec(`DELETE FROM data_sources WHERE id = ?`, id)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		// Unknown id: report it (callers map to oracle.ErrSourceNotFound -> 404)
		// instead of silently claiming a delete that never happened (TASK-233,
		// ISS-231). Mirrors SetSourceEnabled's RowsAffected check.
		return ErrNotFound
	}
	return nil
}
