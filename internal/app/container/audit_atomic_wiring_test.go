package container

// Composition-root coverage for A2 (R15): the default SQLite wiring must record
// the token audit event on the operation's own transaction, so a committed
// mutation always has its events row and an audit-write failure rolls the
// operation back with an ordinary database error (not the committed-but-
// unaudited sentinel). The tests drive the real container -- the same wiring the
// API server, desktop runtime and CLI use -- rather than a hand-built service.

import (
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"

	"github.com/pplmx/aurora/internal/domain/token"
	"github.com/pplmx/aurora/internal/infra/blockchain"
)

// openAuditTestContainer opens the real composition root on an isolated
// database file. The event store and the token repository share that file,
// which is the invariant RecordInTx depends on.
func openAuditTestContainer(t *testing.T) *Container {
	t.Helper()
	blockchain.ResetForTest()
	t.Cleanup(blockchain.ResetForTest)
	viper.Reset()
	t.Cleanup(viper.Reset)

	dir := t.TempDir()
	t.Chdir(dir)
	viper.Set("db.path", filepath.Join(dir, "aurora.db"))

	c, err := Open()
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func auditTestKeys(t *testing.T) (token.PublicKey, token.PrivateKey, token.PublicKey) {
	t.Helper()
	ownerPublic, ownerPrivate, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	recipientPublic, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	return token.PublicKey(ownerPublic), token.PrivateKey(ownerPrivate), token.PublicKey(recipientPublic)
}

// TestDefaultWiringUsesTransactionalAuditRecorder pins the capability the two
// behavioural tests below infer from their outcome. A plain SyncEventBus still
// leaves exactly one events row (its audit handler writes it after the commit),
// so a success-path assertion alone would not notice the wiring regressing to
// the fallback; this asserts the property that keeps the commit->publish crash
// window closed instead.
func TestDefaultWiringUsesTransactionalAuditRecorder(t *testing.T) {
	c := openAuditTestContainer(t)

	svc, ok := c.TokenService.(*token.TokenService)
	require.True(t, ok, "the container must expose the concrete token service")
	require.True(t, svc.RecordsAuditInTx(),
		"container.Open must wire the TransactionAuditBus; a plain SyncEventBus selects the post-commit fallback")
}

func countContainerRows(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var count int
	require.NoError(t, db.QueryRow(query, args...).Scan(&count))
	return count
}

// TestDefaultWiringRecordsAuditInOperationTransaction proves the production
// wiring uses the transactional recorder: the mint's events row is already in
// the same SQLite file when the call returns, with nothing parked in the
// outbox and no post-commit delivery step involved.
func TestDefaultWiringRecordsAuditInOperationTransaction(t *testing.T) {
	c := openAuditTestContainer(t)
	owner, ownerPrivate, recipient := auditTestKeys(t)

	_, err := c.TokenService.CreateToken(&token.CreateTokenRequest{
		Name: "Container Audit Token", Symbol: "CONT", TotalSupply: token.NewAmount(1000), Owner: owner,
	})
	require.NoError(t, err)

	event, err := c.TokenService.Mint(&token.MintRequest{
		TokenID: "CONT", To: recipient, Amount: token.NewAmount(100), PrivateKey: ownerPrivate,
	})
	require.NoError(t, err)

	require.Equal(t, 1, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM events WHERE id = ?`, event.ID()),
		"the mint's audit row must be committed with the mint")
	require.Zero(t, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM pending_events`),
		"transactional capture must not park a row in the legacy outbox")
	require.Equal(t, 1, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM blocks WHERE height > 0`))

	balance, err := c.TokenService.GetBalance("CONT", recipient)
	require.NoError(t, err)
	require.Equal(t, int64(100), balance.Int64())
}

// TestDefaultWiringRollsBackWhenAuditWriteFails is the contract change in the
// default wiring: an audit write failure aborts the whole operation. A trigger
// on the events table makes the real INSERT fail; the transfer must return an
// ordinary database error (not ErrAuditPublishFailed, whose "already committed,
// do not retry" message would be a lie here), and neither balance, supply nor
// the chain may move.
func TestDefaultWiringRollsBackWhenAuditWriteFails(t *testing.T) {
	c := openAuditTestContainer(t)
	owner, ownerPrivate, recipient := auditTestKeys(t)

	_, err := c.TokenService.CreateToken(&token.CreateTokenRequest{
		Name: "Container Audit Token", Symbol: "CONT", TotalSupply: token.NewAmount(1000), Owner: owner,
	})
	require.NoError(t, err)
	// Fund the owner's audit path with a successful mint first, so the failed
	// transfer would clearly move an existing block/balance if it committed.
	_, err = c.TokenService.Mint(&token.MintRequest{
		TokenID: "CONT", To: recipient, Amount: token.NewAmount(100), PrivateKey: ownerPrivate,
	})
	require.NoError(t, err)

	blocksBefore := countContainerRows(t, c.DB, `SELECT COUNT(*) FROM blocks WHERE height > 0`)
	chainLenBefore := c.Chain.Len()
	ownerBefore, err := c.TokenService.GetBalance("CONT", owner)
	require.NoError(t, err)
	recipientBefore, err := c.TokenService.GetBalance("CONT", recipient)
	require.NoError(t, err)
	supplyBefore, err := c.TokenService.GetTokenInfo("CONT")
	require.NoError(t, err)

	_, err = c.DB.Exec(`
		CREATE TRIGGER refuse_token_transfer_audit
		BEFORE INSERT ON events
		WHEN NEW.event_type = 'token.transfer'
		BEGIN
			SELECT RAISE(ABORT, 'injected audit write failure');
		END`)
	require.NoError(t, err)

	_, err = c.TokenService.Transfer(&token.TransferRequest{
		TokenID: "CONT", From: owner, To: recipient, Amount: token.NewAmount(25), PrivateKey: ownerPrivate,
	})
	require.Error(t, err)
	require.NotErrorIs(t, err, token.ErrAuditPublishFailed,
		"a rolled-back transfer must not report the committed-but-unaudited sentinel")
	require.ErrorContains(t, err, "injected audit write failure",
		"the audit-write failure must be the error that aborted the operation")

	require.Equal(t, blocksBefore, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM blocks WHERE height > 0`),
		"the block write must roll back with the audit write")
	require.Equal(t, chainLenBefore, c.Chain.Len(),
		"the failed transfer must not remain in the in-memory chain")
	ownerAfter, err := c.TokenService.GetBalance("CONT", owner)
	require.NoError(t, err)
	recipientAfter, err := c.TokenService.GetBalance("CONT", recipient)
	require.NoError(t, err)
	require.Equal(t, ownerBefore.Int64(), ownerAfter.Int64())
	require.Equal(t, recipientBefore.Int64(), recipientAfter.Int64())
	supplyAfter, err := c.TokenService.GetTokenInfo("CONT")
	require.NoError(t, err)
	require.Equal(t, supplyBefore.TotalSupply().Int64(), supplyAfter.TotalSupply().Int64())
	require.Zero(t, countContainerRows(t, c.DB, `SELECT COUNT(*) FROM pending_events`),
		"a rolled-back operation must not leave an outbox row")
}
