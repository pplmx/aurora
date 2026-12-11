package container

// R17 composition-root coverage: CreateToken must record a token.create audit
// event on the same SQLite transaction as the token row and the owner's
// opening balance. These tests drive the real container wiring (the same
// repositories, transaction manager and audit bus the API server, desktop and
// CLI use), not a hand-built service, so they prove the production assembly
// captures the create event atomically, skips the post-commit publish, rolls
// everything back when the audit write fails, and never records a phantom
// event for a duplicate or a failed create.

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pplmx/aurora/internal/domain/events"
	"github.com/pplmx/aurora/internal/domain/token"
	infraevents "github.com/pplmx/aurora/internal/infra/events"
)

type createAuditRow struct {
	Module  string
	AggID   string
	Payload map[string]any
}

// loadCreateAuditRows reads the token.create rows for one token, so a test can
// assert both the events row and its printable payload from a second reader.
func loadCreateAuditRows(t *testing.T, c *Container, symbol string) []createAuditRow {
	t.Helper()
	rows, err := c.DB.Query(`
		SELECT module, agg_id, payload
		FROM events
		WHERE event_type = 'token.create' AND agg_id = ?
		ORDER BY timestamp ASC, id ASC`, symbol)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()

	var result []createAuditRow
	for rows.Next() {
		var (
			row     createAuditRow
			payload []byte
		)
		require.NoError(t, rows.Scan(&row.Module, &row.AggID, &payload))
		require.NoError(t, json.Unmarshal(payload, &row.Payload))
		result = append(result, row)
	}
	require.NoError(t, rows.Err())
	return result
}

func createContainerToken(t *testing.T, c *Container, symbol, name string, supply int64, owner token.PublicKey) *token.Token {
	t.Helper()
	tok, err := c.TokenService.CreateToken(&token.CreateTokenRequest{
		Name:        name,
		Symbol:      symbol,
		TotalSupply: token.NewAmount(supply),
		Owner:       owner,
	})
	require.NoError(t, err, "CreateToken(%s) should succeed", symbol)
	return tok
}

// TestContainerCreateTokenRecordsAuditInOperationTransaction covers the default
// wiring success path: one token.create row carrying the token's defining
// fields, no outbox row, no chain block, and a transfer history that still
// contains transfers only.
func TestContainerCreateTokenRecordsAuditInOperationTransaction(t *testing.T) {
	c := openAuditTestContainer(t)
	owner, ownerPrivate, recipient := auditTestKeys(t)

	tok := createContainerToken(t, c, "CRT", "Container Create Token", 1000, owner)
	require.Equal(t, token.TokenID("CRT"), tok.ID())

	rows := loadCreateAuditRows(t, c, "CRT")
	require.Len(t, rows, 1, "a committed create must have exactly one audit row")
	row := rows[0]
	require.Equal(t, "token", row.Module)
	require.Equal(t, "CRT", row.AggID)
	require.Equal(t, "Container Create Token", row.Payload["name"])
	require.Equal(t, "CRT", row.Payload["symbol"])
	require.Equal(t, "1000", row.Payload["total_supply"])
	require.Equal(t, base64.StdEncoding.EncodeToString(owner), row.Payload["owner"])
	require.Equal(t, float64(8), row.Payload["decimals"])
	_, hasBlockHeight := row.Payload["block_height"]
	require.False(t, hasBlockHeight, "creating a token appends no chain block, so the event has no height")

	require.Zero(t, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM pending_events`),
		"transactional capture must not park a row in the legacy outbox")
	require.Equal(t, 1, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM tokens WHERE id = ?`, "CRT"))
	require.Equal(t, 1, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM accounts WHERE token_id = ?`, "CRT"))
	require.Zero(t, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM blocks WHERE height > 0`),
		"CreateToken writes no chain block")

	balance, err := c.TokenService.GetBalance("CRT", owner)
	require.NoError(t, err)
	require.Equal(t, int64(1000), balance.Int64())

	history, err := c.TokenService.GetTransferHistory("CRT", owner, 10, 0)
	require.NoError(t, err)
	require.Empty(t, history, "a create event must not appear in the transfer-only history")

	_, err = c.TokenService.Transfer(&token.TransferRequest{
		TokenID: "CRT", From: owner, To: recipient, Amount: token.NewAmount(10), PrivateKey: ownerPrivate,
	})
	require.NoError(t, err)

	history, err = c.TokenService.GetTransferHistory("CRT", owner, 10, 0)
	require.NoError(t, err)
	require.Len(t, history, 1, "transfer history must still show exactly the transfer")
	require.Equal(t, int64(10), history[0].Amount().Int64())
	require.Equal(t, 1, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM events WHERE event_type = 'token.transfer'`))
	require.Len(t, loadCreateAuditRows(t, c, "CRT"), 1, "the transfer must not add a token.create row")
}

// countingCreateAuditBus wraps the production TransactionAuditBus and counts
// Publish calls, so "a captured create does not also publish post-commit" is a
// directly observed fact rather than an inference.
type countingCreateAuditBus struct {
	inner     *infraevents.TransactionAuditBus
	publishes atomic.Int64
}

var _ token.EventBus = (*countingCreateAuditBus)(nil)
var _ token.EventRecorder = (*countingCreateAuditBus)(nil)

func (b *countingCreateAuditBus) Publish(event events.Event) error {
	b.publishes.Add(1)
	return b.inner.Publish(event)
}

func (b *countingCreateAuditBus) RecordInTx(tx *sql.Tx, event events.Event) error {
	return b.inner.RecordInTx(tx, event)
}

func TestContainerCreateTokenCapturesWithoutPublish(t *testing.T) {
	c := openAuditTestContainer(t)
	owner, _, _ := auditTestKeys(t)

	syncBus := infraevents.NewSyncEventBus()
	syncBus.SubscribeAll(infraevents.NewAuditHandlerWithOutbox(c.EventStore, c.EventStore).Handle)
	bus := &countingCreateAuditBus{inner: infraevents.NewTransactionAuditBus(syncBus, c.EventStore)}
	// Same assembly as container.Open builds for c.TokenService, with the
	// counting wrapper in front of the audit bus. CreateToken does not touch
	// the event reader or replay protection, so nil is honest here.
	svc := token.NewService(c.TokenRepo, c.TxManager, bus, nil, nil, c.Chain)

	_, err := svc.CreateToken(&token.CreateTokenRequest{
		Name: "Capture No Publish", Symbol: "CNP", TotalSupply: token.NewAmount(1000), Owner: owner,
	})
	require.NoError(t, err)

	require.Zero(t, bus.publishes.Load(),
		"a captured create must not also publish post-commit")
	require.Len(t, loadCreateAuditRows(t, c, "CNP"), 1,
		"the event must already be committed with the create")
	require.Zero(t, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM pending_events`))
}

// TestContainerCreateTokenAuditFailureRollsBackTokenAndBalance injects an audit
// write failure on the create transaction. The token row, the owner balance and
// the event must all roll back together, and the caller must get the ordinary
// database error instead of the committed-but-unaudited sentinel.
func TestContainerCreateTokenAuditFailureRollsBackTokenAndBalance(t *testing.T) {
	c := openAuditTestContainer(t)
	owner, _, _ := auditTestKeys(t)

	_, err := c.DB.Exec(`
		CREATE TRIGGER refuse_token_create_audit
		BEFORE INSERT ON events
		WHEN NEW.event_type = 'token.create'
		BEGIN
			SELECT RAISE(ABORT, 'injected create audit failure');
		END`)
	require.NoError(t, err)

	_, err = c.TokenService.CreateToken(&token.CreateTokenRequest{
		Name: "Create Audit Failure", Symbol: "CRF", TotalSupply: token.NewAmount(1000), Owner: owner,
	})
	require.Error(t, err)
	require.NotErrorIs(t, err, token.ErrAuditPublishFailed,
		"a rolled-back create must not report the committed-but-unaudited sentinel")
	require.ErrorContains(t, err, "injected create audit failure",
		"the audit-write failure must be the error that aborted the create")

	require.Zero(t, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM tokens WHERE id = ?`, "CRF"),
		"the token row must roll back with the audit write")
	require.Zero(t, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM accounts WHERE token_id = ?`, "CRF"),
		"the opening balance must roll back with the audit write")
	require.Zero(t, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM events WHERE agg_id = ?`, "CRF"))
	require.Zero(t, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM pending_events`),
		"a rolled-back create must not leave an outbox row")
}

// TestContainerCreateTokenDuplicateWritesNoSecondEvent keeps the duplicate
// create a genuine error with no audit row and no overwrite of the first token.
func TestContainerCreateTokenDuplicateWritesNoSecondEvent(t *testing.T) {
	c := openAuditTestContainer(t)
	owner, _, _ := auditTestKeys(t)

	createContainerToken(t, c, "DUPC", "First Create", 1000, owner)

	_, err := c.TokenService.CreateToken(&token.CreateTokenRequest{
		Name: "Second Create", Symbol: "DUPC", TotalSupply: token.NewAmount(5000), Owner: owner,
	})
	require.ErrorIs(t, err, token.ErrTokenExists)

	rows := loadCreateAuditRows(t, c, "DUPC")
	require.Len(t, rows, 1, "a rejected duplicate must not write a second event")
	require.Equal(t, "First Create", rows[0].Payload["name"])
	require.Equal(t, "1000", rows[0].Payload["total_supply"])

	info, err := c.TokenService.GetTokenInfo("DUPC")
	require.NoError(t, err)
	require.Equal(t, "First Create", info.Name())
	require.Equal(t, int64(1000), info.TotalSupply().Int64())
	balance, err := c.TokenService.GetBalance("DUPC", owner)
	require.NoError(t, err)
	require.Equal(t, int64(1000), balance.Int64())
}

// TestContainerCreateTokenConcurrentSameSymbolOneWinnerOneEvent exercises the
// read-then-write pre-check race over the real pooled SQLite handles: the
// database arbitrates the duplicate, so exactly one create commits and exactly
// one audit event exists.
func TestContainerCreateTokenConcurrentSameSymbolOneWinnerOneEvent(t *testing.T) {
	c := openAuditTestContainer(t)
	owner, _, _ := auditTestKeys(t)

	const workers = 8
	var (
		wg    sync.WaitGroup
		start = make(chan struct{})
		errs  = make([]error, workers)
	)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = c.TokenService.CreateToken(&token.CreateTokenRequest{
				Name:        fmt.Sprintf("Race Create %d", i),
				Symbol:      "RACEC",
				TotalSupply: token.NewAmount(1000),
				Owner:       owner,
			})
		}(i)
	}
	close(start)
	wg.Wait()

	successes, conflicts := 0, 0
	for i, err := range errs {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, token.ErrTokenExists):
			conflicts++
		default:
			t.Errorf("concurrent create %d failed unexpectedly: %v", i, err)
		}
	}
	require.Equal(t, 1, successes, "exactly one racing create must win")
	require.Equal(t, workers-1, conflicts, "every other racing create must observe ErrTokenExists")

	require.Equal(t, 1, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM tokens WHERE id = ?`, "RACEC"))
	require.Equal(t, 1, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM accounts WHERE token_id = ?`, "RACEC"))
	require.Len(t, loadCreateAuditRows(t, c, "RACEC"), 1,
		"the single committed create must own the only audit event")
	require.Zero(t, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM pending_events`))
}

// failingCreateAuditStore is the legacy direct-delivery store used by the
// fallback assembly: Save always fails, so a post-commit Publish surfaces the
// committed-but-unaudited condition.
type failingCreateAuditStore struct{ err error }

func (s failingCreateAuditStore) Save(events.Event) error { return s.err }

// TestContainerCreateTokenFallbackPublishing keeps the pre-R17 fallback
// contract alive for buses that cannot record inside a transaction.
func TestContainerCreateTokenFallbackPublishing(t *testing.T) {
	t.Run("publish writes the audit row after the create commits", func(t *testing.T) {
		c := openAuditTestContainer(t)
		owner, _, _ := auditTestKeys(t)

		syncBus := infraevents.NewSyncEventBus()
		syncBus.SubscribeAll(infraevents.NewAuditHandlerWithOutbox(c.EventStore, c.EventStore).Handle)
		svc := token.NewService(c.TokenRepo, c.TxManager, syncBus, nil, nil, c.Chain)

		_, err := svc.CreateToken(&token.CreateTokenRequest{
			Name: "Fallback Create", Symbol: "FBK", TotalSupply: token.NewAmount(1000), Owner: owner,
		})
		require.NoError(t, err)
		require.Len(t, loadCreateAuditRows(t, c, "FBK"), 1,
			"the fallback publish must deliver the event through the audit handler")
		require.Zero(t, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM pending_events`))
	})

	t.Run("publish failure reports the committed sentinel", func(t *testing.T) {
		c := openAuditTestContainer(t)
		owner, _, _ := auditTestKeys(t)
		publishErr := errors.New("event store unavailable")

		syncBus := infraevents.NewSyncEventBus()
		syncBus.SubscribeAll(infraevents.NewAuditHandler(failingCreateAuditStore{err: publishErr}).Handle)
		svc := token.NewService(c.TokenRepo, c.TxManager, syncBus, nil, nil, c.Chain)

		_, err := svc.CreateToken(&token.CreateTokenRequest{
			Name: "Fallback Failure", Symbol: "FBF", TotalSupply: token.NewAmount(1000), Owner: owner,
		})
		require.ErrorIs(t, err, token.ErrAuditPublishFailed)
		require.ErrorContains(t, err, publishErr.Error())

		// The create committed before the publish: the sentinel says "do not
		// retry", and the token/balance are exactly the committed state.
		info, err := c.TokenService.GetTokenInfo("FBF")
		require.NoError(t, err)
		require.Equal(t, "Fallback Failure", info.Name())
		balance, err := c.TokenService.GetBalance("FBF", owner)
		require.NoError(t, err)
		require.Equal(t, int64(1000), balance.Int64())
		require.Empty(t, loadCreateAuditRows(t, c, "FBF"),
			"a failed fallback publish leaves the audit row absent")
		require.Zero(t, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM pending_events`))
	})
}
