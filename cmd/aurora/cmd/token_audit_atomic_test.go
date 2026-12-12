package cmd

// A2 (R15) CLI coverage: the default command wiring records each token audit
// event on the operation's own SQLite transaction, so the history is readable
// immediately after the command (no drain needed), an audit-write failure is an
// ordinary retryable error instead of the "committed, do not retry" warning,
// and the cleanup drain still delivers legacy pending rows written by older
// binaries.

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/pplmx/aurora/internal/domain/events"
	"github.com/pplmx/aurora/internal/domain/token"
	infraevents "github.com/pplmx/aurora/internal/infra/events"
	"github.com/pplmx/aurora/internal/infra/sqlite"
	"github.com/pplmx/aurora/internal/infra/store"
	"github.com/stretchr/testify/require"
)

func openCLIRawDB(t *testing.T) *sql.DB {
	t.Helper()
	dbPath := store.Path()
	require.Equal(t, store.DefaultPath, dbPath,
		"the CLI test must run inside withTempDir so this is the isolated database")
	db, err := sql.Open("sqlite", sqlite.DSN(dbPath))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func countCLIRows(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var count int
	require.NoError(t, db.QueryRow(query, args...).Scan(&count))
	return count
}

// TestCLITokenServiceUsesTransactionalAuditRecorder pins the CLI root the same
// way the container's test pins the API/desktop root: newTokenService must hand
// token.NewService the TransactionAuditBus. A plain sync bus would still write
// the events row through the subscribed audit handler, but only after the
// business transaction committed -- the R15 window this wiring closes.
func TestCLITokenServiceUsesTransactionalAuditRecorder(t *testing.T) {
	withTempDir(t, func(t *testing.T) {
		service, cleanup, err := newTokenService()
		require.NoError(t, err)
		t.Cleanup(cleanup)

		require.True(t, service.RecordsAuditInTx(),
			"newTokenService must wire the TransactionAuditBus, not the plain sync bus")
	})
}

// TestCLITokenWritesCaptureAuditInOperationTransaction drives the real CLI
// commands and verifies the events rows are committed with the writes: both a
// block operation (transfer) and an allowance operation (approve) leave exactly
// one row carrying the event id the command printed, with nothing pending.
func TestCLITokenWritesCaptureAuditInOperationTransaction(t *testing.T) {
	withTempDir(t, func(t *testing.T) {
		tokenID, pub, priv := tokenFixture(t, "AtomicCoin", "ATM", "1000")

		out, err := runCmd(t, "token", "transfer",
			"--token", tokenID, "--from", pub, "--to", pub,
			"--amount", "10", "--private-key", priv, "--json")
		require.NoError(t, err)
		var transferred struct {
			ID     string `json:"id"`
			Amount string `json:"amount"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &transferred), "got %q", out)
		require.NotEmpty(t, transferred.ID)

		out, err = runCmd(t, "token", "approve",
			"--token", tokenID, "--owner", pub, "--spender", pub,
			"--amount", "100", "--private-key", priv, "--json")
		require.NoError(t, err)
		var approved struct {
			ID string `json:"id"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &approved), "got %q", out)
		require.NotEmpty(t, approved.ID)

		db := openCLIRawDB(t)
		require.Equal(t, 1, countCLIRows(t, db, `SELECT COUNT(*) FROM events WHERE id = ?`, transferred.ID))
		require.Equal(t, 1, countCLIRows(t, db, `SELECT COUNT(*) FROM events WHERE id = ?`, approved.ID))
		require.Zero(t, countCLIRows(t, db, `SELECT COUNT(*) FROM pending_events`))

		// The captured row is visible to the next command's history read
		// without any post-commit publish or background drain.
		history, err := runCmd(t, "token", "history",
			"--token", tokenID, "--owner", pub, "--limit", "10")
		require.NoError(t, err)
		require.Contains(t, history, "Transfer History: 1")
		require.Contains(t, history, "Amount: 10")
	})
}

// TestCLIAuditWriteFailureIsOrdinaryError forces the events INSERT to fail and
// checks the default wiring's contract: the transfer is rolled back and the
// command reports an ordinary error. The committed-but-unaudited sentinel and
// its do-not-retry warning must not appear.
func TestCLIAuditWriteFailureIsOrdinaryError(t *testing.T) {
	withTempDir(t, func(t *testing.T) {
		tokenID, pub, priv := tokenFixture(t, "AtomicFailCoin", "ATF", "1000")

		db := openCLIRawDB(t)
		_, err := db.Exec(`
			CREATE TRIGGER refuse_token_transfer_audit
			BEFORE INSERT ON events
			WHEN NEW.event_type = 'token.transfer'
			BEGIN
				SELECT RAISE(ABORT, 'injected audit write failure');
			END`)
		require.NoError(t, err)

		_, err = runCmd(t, "token", "transfer",
			"--token", tokenID, "--from", pub, "--to", pub,
			"--amount", "10", "--private-key", priv)
		require.Error(t, err)
		require.NotErrorIs(t, err, token.ErrAuditPublishFailed,
			"the default wiring must not claim the rolled-back transfer committed")
		require.ErrorContains(t, err, "injected audit write failure")
		rendered := formatCLIError(err)
		require.NotContains(t, rendered, "⚠",
			"the committed-but-unaudited warning must stay fallback-only")
		require.Contains(t, rendered, "❌")

		// The business rows rolled back: the owner keeps the full supply and
		// the failed transfer left no block.
		out, err := runCmd(t, "token", "balance", "--token", tokenID, "--owner", pub)
		require.NoError(t, err)
		require.Contains(t, out, "1000")
		require.Zero(t, countCLIRows(t, db, `SELECT COUNT(*) FROM blocks WHERE height > 0`))
	})
}

// TestCLICleanupDrainsLegacyPendingRows keeps the fallback contract alive: an
// old-binary pending row parked in pending_events is delivered by the CLI's
// synchronous cleanup drain even though new writes no longer use that path.
func TestCLICleanupDrainsLegacyPendingRows(t *testing.T) {
	withTempDir(t, func(t *testing.T) {
		tokenID, _, _ := tokenFixture(t, "LegacyOutboxCoin", "LGC", "500")

		dbPath := store.Path()
		eventStore, err := infraevents.NewSQLiteEventStore(dbPath)
		require.NoError(t, err)
		legacy := events.NewBaseEvent("token.mint", tokenID, []byte(`{"amount":"legacy"}`))
		require.NoError(t, eventStore.EnqueuePending(legacy))
		require.NoError(t, eventStore.Close())

		db := openCLIRawDB(t)
		require.Equal(t, 1, countCLIRows(t, db, `SELECT COUNT(*) FROM pending_events`))

		// Any command that opens the token service runs the cleanup drain.
		_, err = runCmd(t, "token", "info", "--token", tokenID)
		require.NoError(t, err)

		require.Zero(t, countCLIRows(t, db, `SELECT COUNT(*) FROM pending_events`),
			"the CLI cleanup drain must deliver an old pending row")
		require.Equal(t, 1, countCLIRows(t, db, `SELECT COUNT(*) FROM events WHERE id = ?`, legacy.ID()))
	})
}
