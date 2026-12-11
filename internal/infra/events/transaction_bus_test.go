package events

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/pplmx/aurora/internal/domain/events"
	"github.com/pplmx/aurora/internal/utils"
	"github.com/stretchr/testify/require"
)

// Compile-time contract: TransactionAuditBus is both the token domain's bus
// (post-commit Publish fallback) and its optional recorder capability. The
// structural assertion mirrors how the token service discovers the recorder
// without importing this package.
var _ interface {
	Publish(events.Event) error
	RecordInTx(*sql.Tx, events.Event) error
} = (*TransactionAuditBus)(nil)

// newTransactionBusTestStore opens a real on-disk event store so tests can
// exercise a second connection against the same file.
func newTransactionBusTestStore(t *testing.T) (*SQLiteEventStore, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "events.db")
	store, err := NewSQLiteEventStore(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store, dbPath
}

// openSecondConnection opens an independent connection to dbPath. Using a
// distinct *sql.DB is what proves "uncommitted on the caller's transaction" is
// not the same as "visible to readers".
func openSecondConnection(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", utils.SQLiteDSN(dbPath, "_busy_timeout=5000"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func countEventRowsByID(t *testing.T, db *sql.DB, id string) int {
	t.Helper()
	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM events WHERE id = ?`, id).Scan(&count))
	return count
}

// TestRecordInTx_CommitsWithCallerTransaction locks the A2 storage primitive:
// the row is on the caller's transaction (visible through that tx) until it
// commits, and a separate connection only sees it after COMMIT.
func TestRecordInTx_CommitsWithCallerTransaction(t *testing.T) {
	store, dbPath := newTransactionBusTestStore(t)
	reader := openSecondConnection(t, dbPath)
	event := mintEvent(t, "agg-tx")

	tx, err := store.db.Begin()
	require.NoError(t, err)
	require.NoError(t, store.RecordInTx(tx, event))

	var onTx int
	require.NoError(t, tx.QueryRow(`SELECT COUNT(*) FROM events WHERE id = ?`, event.ID()).Scan(&onTx))
	require.Equal(t, 1, onTx, "the row must be inserted on the caller's transaction")
	require.Zero(t, countEventRowsByID(t, reader, event.ID()),
		"a second connection must not see the uncommitted audit row")

	require.NoError(t, tx.Commit())
	require.Equal(t, 1, countEventRowsByID(t, reader, event.ID()),
		"the row must become visible atomically with the caller's commit")
}

// TestRecordInTx_RollsBackWithCallerTransaction proves the mirror image: an
// aborted operation leaves no audit row behind, so a committed mutation can
// never be missing or shadowed by an audit row for an operation that failed.
func TestRecordInTx_RollsBackWithCallerTransaction(t *testing.T) {
	store, dbPath := newTransactionBusTestStore(t)
	reader := openSecondConnection(t, dbPath)
	event := mintEvent(t, "agg-rollback")

	tx, err := store.db.Begin()
	require.NoError(t, err)
	require.NoError(t, store.RecordInTx(tx, event))
	require.NoError(t, tx.Rollback())

	require.Zero(t, countEventRowsByID(t, store.db, event.ID()))
	require.Zero(t, countEventRowsByID(t, reader, event.ID()))
}

// TestRecordInTx_DuplicateIDFailsTheTransaction pins the deliberate plain
// INSERT: a second write of the same event id is a programming error and must
// fail the caller's transaction rather than being silently ignored.
func TestRecordInTx_DuplicateIDFailsTheTransaction(t *testing.T) {
	store, _ := newTransactionBusTestStore(t)
	event := mintEvent(t, "agg-dup")

	tx, err := store.db.Begin()
	require.NoError(t, err)
	require.NoError(t, store.RecordInTx(tx, event))
	require.NoError(t, tx.Commit())

	dup, err := store.db.Begin()
	require.NoError(t, err)
	require.Error(t, store.RecordInTx(dup, event), "duplicate event id must fail the transaction")
	require.NoError(t, dup.Rollback())
	require.Equal(t, 1, countEventRowsByID(t, store.db, event.ID()))
}

func TestRecordInTx_RejectsNilTransaction(t *testing.T) {
	store, _ := newTransactionBusTestStore(t)
	require.Error(t, store.RecordInTx(nil, mintEvent(t, "agg-nil")))
}

// TestTransactionAuditBus_DelegatesBothCapabilities proves the composite does
// not invent a second delivery path: Publish reaches the subscribed audit
// handler exactly once, and RecordInTx writes through the store on its own.
func TestTransactionAuditBus_DelegatesBothCapabilities(t *testing.T) {
	store, dbPath := newTransactionBusTestStore(t)
	reader := openSecondConnection(t, dbPath)
	syncBus := NewSyncEventBus()
	var published []events.Event
	syncBus.SubscribeAll(func(e events.Event) error {
		published = append(published, e)
		return nil
	})
	bus := NewTransactionAuditBus(syncBus, store)

	// Publish keeps the fallback path working.
	publishedEvent := mintEvent(t, "agg-publish")
	require.NoError(t, bus.Publish(publishedEvent))
	require.Len(t, published, 1)
	require.Equal(t, publishedEvent.ID(), published[0].ID())

	// RecordInTx writes the event on the caller's transaction, not through the
	// bus, so the subscriber does not observe it a second time.
	recorded := mintEvent(t, "agg-record")
	tx, err := store.db.Begin()
	require.NoError(t, err)
	require.NoError(t, bus.RecordInTx(tx, recorded))
	require.NoError(t, tx.Commit())

	require.Len(t, published, 1, "RecordInTx must not re-publish to the bus")
	require.Equal(t, 1, countEventRowsByID(t, reader, recorded.ID()))
}
