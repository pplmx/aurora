package events

import (
	"database/sql"
	"fmt"
	"time"

	"github.com/pplmx/aurora/internal/domain/events"
	"github.com/pplmx/aurora/internal/utils"
	_ "modernc.org/sqlite"
)

type EventRepository interface {
	Save(event events.Event) error
	GetByType(eventType string, limit int) ([]events.Event, error)
	GetByModule(module string, limit int) ([]events.Event, error)
	GetByAggregate(aggID string, limit, offset int) ([]events.Event, error)
	// GetByAggregateAndType pages over one aggregate's events of a single type.
	// Token-wide transfer history uses it so LIMIT/OFFSET count transfers only,
	// rather than paging every mint, approval and burn event before filtering.
	GetByAggregateAndType(aggID, eventType string, limit, offset int) ([]events.Event, error)
	// GetByAggregateAndTypePayload pages over the aggregate's events of one
	// type AND whose payload field at payloadPath equals value, applying
	// LIMIT/OFFSET over those matching rows only. This is the owner-scoped
	// pagination primitive token transfer history needs (TASK-093, ISS-086).
	GetByAggregateAndTypePayload(aggID, eventType, payloadPath, value string, limit, offset int) ([]events.Event, error)
	// GetByAggregateAndTypePayloadEither is the two-sided variant of
	// GetByAggregateAndTypePayload: it matches rows where EITHER payloadPath1 =
	// value1 OR payloadPath2 = value2 (same aggregate + type), so a transfer
	// where the account is the RECIPIENT ($.to) is returned alongside the ones
	// it sent ($.from). Without it, token history only ever showed an
	// account's outgoing transfers (ISS-162). Limit/offset still count only
	// the matched rows.
	GetByAggregateAndTypePayloadEither(aggID, eventType, path1, value1, path2, value2 string, limit, offset int) ([]events.Event, error)
}

type SQLiteEventStore struct {
	db *sql.DB
}

func NewSQLiteEventStore(dbPath string) (*SQLiteEventStore, error) {
	// Writes are autocommit single INSERTs (no explicit transactions), so
	// _txlock is not needed here; _busy_timeout makes a concurrent publish wait
	// for the WAL write lock over the API pool instead of failing with
	// SQLITE_BUSY (v1.70, ISS-076 — same value as the v1.67 replay DSN).
	database, err := sql.Open("sqlite", utils.SQLiteDSN(dbPath, "_foreign_keys=ON&_busy_timeout=5000"))
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	es := &SQLiteEventStore{db: database}

	if err := es.createTables(); err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("failed to create tables: %w", err)
	}
	if err := utils.RestrictSQLiteFiles(dbPath); err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("failed to secure database files: %w", err)
	}

	return es, nil
}

func (e *SQLiteEventStore) createTables() error {
	if _, err := e.db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		return fmt.Errorf("failed to set WAL mode: %w", err)
	}

	if _, err := e.db.Exec("PRAGMA foreign_keys=ON"); err != nil {
		return fmt.Errorf("failed to enable foreign keys: %w", err)
	}

	queries := []string{
		`CREATE TABLE IF NOT EXISTS events (
			id          TEXT PRIMARY KEY,
			event_type  TEXT NOT NULL,
			module      TEXT NOT NULL,
			agg_id      TEXT NOT NULL,
			payload     BLOB NOT NULL,
			timestamp   INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_events_type ON events(event_type)`,
		`CREATE INDEX IF NOT EXISTS idx_events_module ON events(module)`,
		`CREATE INDEX IF NOT EXISTS idx_events_agg ON events(agg_id)`,
		`CREATE INDEX IF NOT EXISTS idx_events_timestamp ON events(timestamp DESC)`,
		// Every history read filters on the aggregate and orders by timestamp:
		// token transfer history, NFT operations and the per-key listings.
		// Measured with EXPLAIN QUERY PLAN before this index:
		//   WHERE agg_id = ? ORDER BY timestamp DESC, id DESC LIMIT n
		//     -> SEARCH events USING INDEX idx_events_agg (agg_id=?)
		//        USE TEMP B-TREE FOR ORDER BY
		// so the matching rows were all materialised and sorted before the
		// LIMIT could apply. The composite carries the sort, making the LIMIT
		// a real early stop.
		//
		// These live here rather than in a migration: the events table is owned
		// by this store (no migration creates it), so a migration adding an
		// index on it would fail against a database that has never opened the
		// store. NewSQLiteEventStore runs on every open, so an existing
		// database picks the indexes up on its next start.
		`CREATE INDEX IF NOT EXISTS idx_events_agg_ts ON events(agg_id, timestamp, id)`,
		`CREATE INDEX IF NOT EXISTS idx_events_agg_type_ts ON events(agg_id, event_type, timestamp, id)`,
		// pending_events is the durable outbox for audit events whose direct
		// delivery INSERT failed (TASK-119, ISS-111). The PK is the event's own
		// id (a random UUID), so EnqueuePending is idempotent and a drainer retry
		// that lands in events can never duplicate rows (the same PK constraint
		// makes SaveIdempotent's INSERT OR IGNORE the UNIQUE-safe retry).
		`CREATE TABLE IF NOT EXISTS pending_events (
			id              TEXT PRIMARY KEY,
			event_type      TEXT NOT NULL,
			module          TEXT NOT NULL,
			agg_id          TEXT NOT NULL,
			payload         BLOB NOT NULL,
			timestamp       INTEGER NOT NULL,
			attempts        INTEGER NOT NULL DEFAULT 0,
			next_attempt_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_pending_next ON pending_events(next_attempt_at)`,
	}

	for _, query := range queries {
		if _, err := e.db.Exec(query); err != nil {
			return err
		}
	}
	return nil
}

func (e *SQLiteEventStore) Save(event events.Event) error {
	_, err := e.db.Exec(`
		INSERT INTO events (id, event_type, module, agg_id, payload, timestamp)
		VALUES (?, ?, ?, ?, ?, ?)
	`, event.ID(), event.EventType(), event.Module(), event.AggregateID(), event.Payload(), event.Timestamp().Unix())
	return err
}

// RecordInTx writes an event on the caller's transaction, using the same plain
// INSERT as Save. It is how a token operation makes its audit row commit
// atomically with the business writes it describes (R15): the caller owns
// BEGIN/COMMIT, so an error here aborts the whole operation instead of leaving
// a committed mutation without an audit record. The plain INSERT (rather than
// INSERT OR IGNORE) is deliberate: SaveIdempotent is the only retry path, and a
// duplicate event id inside one operation is a programming error that must fail
// its transaction rather than pass silently.
//
// INVARIANT: tx MUST belong to a connection opened on the same SQLite file as
// the store. Production wiring satisfies it by opening the token repository and
// the event store on store.Path(); a test that wires two separate files would
// commit into one database and read from the other.
func (e *SQLiteEventStore) RecordInTx(tx *sql.Tx, event events.Event) error {
	if tx == nil {
		return fmt.Errorf("events: RecordInTx requires an active transaction")
	}
	_, err := tx.Exec(`
		INSERT INTO events (id, event_type, module, agg_id, payload, timestamp)
		VALUES (?, ?, ?, ?, ?, ?)
	`, event.ID(), event.EventType(), event.Module(), event.AggregateID(), event.Payload(), event.Timestamp().Unix())
	return err
}

// SaveIdempotent is the UNIQUE-safe retry path for the outbox drainer
// (TASK-119, ISS-111): INSERT OR IGNORE keyed on the event id, so a retried
// publish that already landed in events — from a previous attempt whose
// response was lost, or from the time between outbox enqueue and drain — never
// errors on the PK conflict. The direct delivery path keeps plain Save (a
// duplicate direct publish is a programming error worth surfacing); only the
// retry loop needs idempotency.
func (e *SQLiteEventStore) SaveIdempotent(event events.Event) error {
	_, err := e.db.Exec(`
		INSERT OR IGNORE INTO events (id, event_type, module, agg_id, payload, timestamp)
		VALUES (?, ?, ?, ?, ?, ?)
	`, event.ID(), event.EventType(), event.Module(), event.AggregateID(), event.Payload(), event.Timestamp().Unix())
	return err
}

// PendingEvent is one row of the durable outbox (pending_events): an audit
// event whose direct delivery failed, waiting for the drainer to retry.
type PendingEvent struct {
	Event     events.Event
	Attempts  int
	NextTryAt time.Time
}

// EnqueuePending durably records a failed delivery into the outbox. It is
// idempotent on the event id (UUID): re-enqueueing an event already waiting
// (e.g. a retried publish while the drainer lagged) is a no-op, never a
// duplicate. Called by AuditHandler when the direct Save fails (TASK-119).
func (e *SQLiteEventStore) EnqueuePending(event events.Event) error {
	_, err := e.db.Exec(`
		INSERT OR IGNORE INTO pending_events (
			id, event_type, module, agg_id, payload, timestamp,
			attempts, next_attempt_at
		) VALUES (?, ?, ?, ?, ?, ?, 0, ?)
	`, event.ID(), event.EventType(), event.Module(), event.AggregateID(), event.Payload(),
		event.Timestamp().Unix(), event.Timestamp().Unix())
	return err
}

// ListDuePending returns the outbox rows whose next_attempt_at has elapsed,
// oldest next-try first, capped at limit. The drainer calls this, retries each
// via SaveIdempotent, and drops the rows that landed. limit <= 0 defaults to a
// modest batch (50) so a large backlog drains in waves without one giant read.
func (e *SQLiteEventStore) ListDuePending(now time.Time, limit int) ([]PendingEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := e.db.Query(`
		SELECT id, event_type, module, agg_id, payload, timestamp, attempts, next_attempt_at
		FROM pending_events
		WHERE next_attempt_at <= ?
		ORDER BY next_attempt_at ASC, id ASC
		LIMIT ?
	`, now.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var result []PendingEvent
	for rows.Next() {
		var id, eventType, module, aggID string
		var payload []byte
		var timestamp, attempts, nextTryAt int64
		if err := rows.Scan(&id, &eventType, &module, &aggID, &payload, &timestamp, &attempts, &nextTryAt); err != nil {
			return nil, err
		}
		result = append(result, PendingEvent{
			Event:     events.NewStoredEvent(id, time.Unix(timestamp, 0), eventType, aggID, payload),
			Attempts:  int(attempts),
			NextTryAt: time.Unix(nextTryAt, 0),
		})
	}
	return result, rows.Err()
}

// DropPending removes a pending_events row, either because the retry landed in
// events (SaveIdempotent succeeded) or because the outbox entry was explicitly
// cleared. It tolerates an already-absent id (IsNotExist is not an error).
func (e *SQLiteEventStore) DropPending(id string) error {
	_, err := e.db.Exec(`DELETE FROM pending_events WHERE id = ?`, id)
	return err
}

// BackoffPending records the next_attempt_at for a failed retry: attempts is
// the incremented count, nextTry is when the drainer may try again. This is the
// only growth a stuck source causes — a permanently-failing destination's
// pending row backs off geometrically (bounded by the drainer's cap) instead of
// hammering the events table every drain tick.
func (e *SQLiteEventStore) BackoffPending(id string, attempts int, nextTry time.Time) error {
	_, err := e.db.Exec(`
		UPDATE pending_events SET attempts = ?, next_attempt_at = ?
		WHERE id = ?
	`, attempts, nextTry.Unix(), id)
	return err
}

func (e *SQLiteEventStore) GetByType(eventType string, limit int) ([]events.Event, error) {
	if limit <= 0 {
		limit = 100
	}

	rows, err := e.db.Query(`
		SELECT id, event_type, module, agg_id, payload, timestamp
		FROM events
		WHERE event_type = ?
		ORDER BY timestamp DESC, id DESC
		LIMIT ?
	`, eventType, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return scanEvents(rows)
}

func (e *SQLiteEventStore) GetByModule(module string, limit int) ([]events.Event, error) {
	if limit <= 0 {
		limit = 100
	}

	rows, err := e.db.Query(`
		SELECT id, event_type, module, agg_id, payload, timestamp
		FROM events
		WHERE module = ?
		ORDER BY timestamp DESC, id DESC
		LIMIT ?
	`, module, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return scanEvents(rows)
}

func (e *SQLiteEventStore) GetByAggregate(aggID string, limit, offset int) ([]events.Event, error) {
	// 0/negative means "all": SQLite treats a negative LIMIT as unlimited, and
	// the only production callers (the token mint/burn history readers, which
	// filter in memory) request the aggregate whole. Treating 0 as "default
	// 50" truncated a token's history to its OLDEST 50 mints/burns silently —
	// the NFT list repo already uses -1 for unlimited (TASK-101 precedent).
	if limit <= 0 {
		limit = -1
	}

	rows, err := e.db.Query(`
		SELECT id, event_type, module, agg_id, payload, timestamp
		FROM events
		WHERE agg_id = ?
		ORDER BY timestamp ASC, id ASC
		LIMIT ? OFFSET ?
	`, aggID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return scanEvents(rows)
}

// GetByAggregateAndType applies LIMIT/OFFSET after restricting an aggregate to
// one event type, so interleaved mint/approval/burn records cannot consume a
// transfer page.
func (e *SQLiteEventStore) GetByAggregateAndType(aggID, eventType string, limit, offset int) ([]events.Event, error) {
	if limit <= 0 {
		limit = 50
	}

	rows, err := e.db.Query(`
		SELECT id, event_type, module, agg_id, payload, timestamp
		FROM events
		WHERE agg_id = ? AND event_type = ?
		ORDER BY timestamp ASC, id ASC
		LIMIT ? OFFSET ?
	`, aggID, eventType, limit, offset)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return scanEvents(rows)
}

// GetByAggregateAndTypePayload extends GetByAggregate with a JSON-path
// predicate over the event payload, so LIMIT/OFFSET are applied over the rows
// matching BOTH the type and the payload field. Token transfer history needs
// this for the owner dimension: paging over all token.transfer events and then
// filtering the requested owner in memory under-fills every page on a
// multi-owner token and steps offset through the whole token stream instead of
// the owner's (TASK-093, ISS-086). payloadPath is a SQLite JSON path such as
// "$.from"; payload is stored as BLOB, so it is cast to TEXT for json_extract.
func (e *SQLiteEventStore) GetByAggregateAndTypePayload(aggID, eventType, payloadPath, value string, limit, offset int) ([]events.Event, error) {
	if limit <= 0 {
		limit = 50
	}

	// CASE makes evaluation order explicit: one malformed audit payload must
	// not make json_extract abort a page that also contains readable events.
	rows, err := e.db.Query(`
		SELECT id, event_type, module, agg_id, payload, timestamp
		FROM events
		WHERE agg_id = ? AND event_type = ?
		  AND CASE
		        WHEN json_valid(CAST(payload AS TEXT)) THEN
		          json_extract(CAST(payload AS TEXT), ?) = ?
		        ELSE 0
		      END
		ORDER BY timestamp ASC, id ASC
		LIMIT ? OFFSET ?
	`, aggID, eventType, payloadPath, value, limit, offset)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return scanEvents(rows)
}

// GetByAggregateAndTypePayloadEither matches an aggregate's events of one type
// where the payload field at path1 equals value1 OR the payload field at path2
// equals value2 — the ($.from = ? OR $.to = ?) predicate token transfer history
// needs so an account sees transfers it RECEIVED, not just the ones it sent
// (ISS-162). LIMIT/OFFSET still count only the matching rows, so paging stays
// stable when an account both sends and receives.
func (e *SQLiteEventStore) GetByAggregateAndTypePayloadEither(aggID, eventType, path1, value1, path2, value2 string, limit, offset int) ([]events.Event, error) {
	if limit <= 0 {
		limit = 50
	}

	rows, err := e.db.Query(`
		SELECT id, event_type, module, agg_id, payload, timestamp
		FROM events
		WHERE agg_id = ? AND event_type = ?
		  AND CASE
		        WHEN json_valid(CAST(payload AS TEXT)) THEN
		          json_extract(CAST(payload AS TEXT), ?) = ?
		          OR json_extract(CAST(payload AS TEXT), ?) = ?
		        ELSE 0
		      END
		ORDER BY timestamp ASC, id ASC
		LIMIT ? OFFSET ?
	`, aggID, eventType, path1, value1, path2, value2, limit, offset)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return scanEvents(rows)
}

func scanEvents(rows *sql.Rows) ([]events.Event, error) {
	var result []events.Event
	for rows.Next() {
		var id, eventType, module, aggID string
		var payload []byte
		var timestamp int64

		if err := rows.Scan(&id, &eventType, &module, &aggID, &payload, &timestamp); err != nil {
			return nil, err
		}

		event := events.NewStoredEvent(id, time.Unix(timestamp, 0), eventType, aggID, payload)
		result = append(result, event)
	}
	return result, rows.Err()
}

func (e *SQLiteEventStore) Close() error {
	if e.db != nil {
		return e.db.Close()
	}
	return nil
}
