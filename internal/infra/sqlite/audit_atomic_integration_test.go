package sqlite

// A2 (R15) integration coverage over the real SQLite token write path: with the
// production wiring (TransactionAuditBus) every one of the seven audited token
// operations records exactly one events row on its own transaction, aborts the
// whole operation when that record fails, and never falls back to the
// post-commit publish. The fallback assembly is exercised in the same file to
// show the window A2 closes and to keep the old sentinel/outbox contract alive.

import (
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/pplmx/aurora/internal/domain/events"
	"github.com/pplmx/aurora/internal/domain/token"
	"github.com/pplmx/aurora/internal/infra/blockchain"
	infraevents "github.com/pplmx/aurora/internal/infra/events"
	"github.com/pplmx/aurora/internal/utils"
	"github.com/stretchr/testify/require"
)

// auditAtomicFixture owns one real SQLite file wired exactly like production:
// the token repository, the event store and the replay store all open the same
// path, so RecordInTx's transaction and the events table are in one database.
type auditAtomicFixture struct {
	dbPath string
	repo   *TokenRepository
	events *infraevents.SQLiteEventStore
	reader *TokenEventReader
	replay *infraevents.SQLiteReplayProtection
	chain  *blockchain.Chain
}

func newAuditAtomicFixture(t *testing.T) *auditAtomicFixture {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "aurora.db")

	repo, err := NewTokenRepository(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = repo.Close() })

	eventStore, err := infraevents.NewSQLiteEventStore(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = eventStore.Close() })

	replay, err := infraevents.NewSQLiteReplayProtection(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = replay.Close() })

	chain, err := blockchain.NewWithDB(repo.GetDB())
	require.NoError(t, err)

	return &auditAtomicFixture{
		dbPath: dbPath,
		repo:   repo,
		events: eventStore,
		reader: NewTokenEventReader(eventStore),
		replay: replay,
		chain:  chain,
	}
}

func (f *auditAtomicFixture) service(t *testing.T, bus token.EventBus) *token.TokenService {
	t.Helper()
	return token.NewService(f.repo, NewTxManager(f.repo.GetDB()), bus, f.reader, f.replay, f.chain)
}

// defaultBus builds the production audit stack: a SyncEventBus with the
// outbox-backed audit handler subscribed (fallback/legacy delivery), wrapped in
// the TransactionAuditBus the token service records through.
func (f *auditAtomicFixture) defaultBus() *countingAuditBus {
	syncBus := infraevents.NewSyncEventBus()
	syncBus.SubscribeAll(infraevents.NewAuditHandlerWithOutbox(f.events, f.events).Handle)
	return &countingAuditBus{inner: infraevents.NewTransactionAuditBus(syncBus, f.events)}
}

func (f *auditAtomicFixture) secondConnection(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", utils.SQLiteDSN(f.dbPath, "_busy_timeout=5000"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func (f *auditAtomicFixture) countEventRows(t *testing.T, eventType string) int {
	t.Helper()
	return countRowsWhere(t, f.repo.GetDB(), "events", "event_type = ?", eventType)
}

func (f *auditAtomicFixture) countEventByID(t *testing.T, db *sql.DB, id string) int {
	t.Helper()
	return countRowsWhere(t, db, "events", "id = ?", id)
}

func (f *auditAtomicFixture) countPending(t *testing.T) int {
	t.Helper()
	return countRowsWhere(t, f.repo.GetDB(), "pending_events", "")
}

func countRowsWhere(t *testing.T, db *sql.DB, table, where string, args ...any) int {
	t.Helper()
	query := "SELECT COUNT(*) FROM " + table
	if where != "" {
		query += " WHERE " + where
	}
	var count int
	require.NoError(t, db.QueryRow(query, args...).Scan(&count))
	return count
}

// countingAuditBus wraps the production composite and counts Publish calls.
// observe, when set, runs after the audit row was inserted on the operation
// transaction and before it commits — the structural crash-window probe.
type countingAuditBus struct {
	inner     *infraevents.TransactionAuditBus
	publishes atomic.Int64
	observe   func(tx *sql.Tx, event events.Event)
}

var _ token.EventBus = (*countingAuditBus)(nil)
var _ token.EventRecorder = (*countingAuditBus)(nil)

func (b *countingAuditBus) Publish(event events.Event) error {
	b.publishes.Add(1)
	return b.inner.Publish(event)
}

func (b *countingAuditBus) RecordInTx(tx *sql.Tx, event events.Event) error {
	if err := b.inner.RecordInTx(tx, event); err != nil {
		return err
	}
	if b.observe != nil {
		b.observe(tx, event)
	}
	return nil
}

func (b *countingAuditBus) publishCount() int { return int(b.publishes.Load()) }

// failingRecordBus injects an audit-write failure at the capture point while
// still recording Publish calls, so the rollback assertion also proves the
// service did not fall back to a post-commit publish.
type failingRecordBus struct {
	inner *countingAuditBus
	err   error
	calls atomic.Int64
}

func (b *failingRecordBus) Publish(event events.Event) error { return b.inner.Publish(event) }

func (b *failingRecordBus) RecordInTx(_ *sql.Tx, _ events.Event) error {
	b.calls.Add(1)
	return b.err
}

func (b *failingRecordBus) recordCalls() int { return int(b.calls.Load()) }

type auditKeys struct {
	owner, recipient, spender token.PublicKey
	ownerPrivate, spenderKey  token.PrivateKey
}

func newAuditKeys(t *testing.T) auditKeys {
	t.Helper()
	ownerPublic, ownerPrivate, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	recipientPublic, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	spenderPublic, spenderPrivate, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	return auditKeys{
		owner:        token.PublicKey(ownerPublic),
		recipient:    token.PublicKey(recipientPublic),
		spender:      token.PublicKey(spenderPublic),
		ownerPrivate: token.PrivateKey(ownerPrivate),
		spenderKey:   token.PrivateKey(spenderPrivate),
	}
}

// seedToken creates TEST with 1000 units owned by keys.owner; CreateToken also
// credits the owner's opening balance, which the transfer/burn cases rely on.
func seedToken(t *testing.T, svc *token.TokenService, keys auditKeys) {
	t.Helper()
	_, err := svc.CreateToken(&token.CreateTokenRequest{
		Name:        "Atomic Audit Token",
		Symbol:      "TEST",
		TotalSupply: token.NewAmount(1000),
		Owner:       keys.owner,
	})
	require.NoError(t, err)
}

// TestTokenAuditAtomic_SevenWritesRecordExactlyOneEvent is AC1: on the default
// wiring every audited operation commits together with exactly one events row,
// the row carries the event id the operation returned, nothing is left pending,
// and the operation does not also publish post-commit.
func TestTokenAuditAtomic_SevenWritesRecordExactlyOneEvent(t *testing.T) {
	f := newAuditAtomicFixture(t)
	bus := f.defaultBus()
	svc := f.service(t, bus)
	keys := newAuditKeys(t)
	seedToken(t, svc, keys)

	// transferfrom needs an allowance; seed it through the service (also a
	// captured operation) after the approval cases below.
	steps := []struct {
		name      string
		eventType string
		run       func() (string, error)
	}{
		{
			name:      "mint",
			eventType: "token.mint",
			run: func() (string, error) {
				event, err := svc.Mint(&token.MintRequest{
					TokenID: "TEST", To: keys.recipient, Amount: token.NewAmount(100), PrivateKey: keys.ownerPrivate,
				})
				if err != nil {
					return "", err
				}
				return event.ID(), nil
			},
		},
		{
			name:      "transfer",
			eventType: "token.transfer",
			run: func() (string, error) {
				event, err := svc.Transfer(&token.TransferRequest{
					TokenID: "TEST", From: keys.owner, To: keys.recipient, Amount: token.NewAmount(50), PrivateKey: keys.ownerPrivate,
				})
				if err != nil {
					return "", err
				}
				return event.ID(), nil
			},
		},
		{
			name:      "approve",
			eventType: "token.approve",
			run: func() (string, error) {
				event, err := svc.Approve(&token.ApproveRequest{
					TokenID: "TEST", Owner: keys.owner, Spender: keys.spender, Amount: token.NewAmount(200), PrivateKey: keys.ownerPrivate,
				})
				if err != nil {
					return "", err
				}
				return event.ID(), nil
			},
		},
		{
			name:      "increase allowance",
			eventType: "token.approve",
			run: func() (string, error) {
				event, err := svc.IncreaseAllowance(&token.AllowanceRequest{
					TokenID: "TEST", Owner: keys.owner, Spender: keys.spender, Amount: token.NewAmount(30), PrivateKey: keys.ownerPrivate,
				})
				if err != nil {
					return "", err
				}
				return event.ID(), nil
			},
		},
		{
			name:      "decrease allowance",
			eventType: "token.approve",
			run: func() (string, error) {
				event, err := svc.DecreaseAllowance(&token.AllowanceRequest{
					TokenID: "TEST", Owner: keys.owner, Spender: keys.spender, Amount: token.NewAmount(10), PrivateKey: keys.ownerPrivate,
				})
				if err != nil {
					return "", err
				}
				return event.ID(), nil
			},
		},
		{
			name:      "transferfrom",
			eventType: "token.transfer",
			run: func() (string, error) {
				event, err := svc.TransferFrom(&token.TransferFromRequest{
					TokenID: "TEST", Owner: keys.owner, To: keys.recipient, Amount: token.NewAmount(40),
					Spender: keys.spender, SpenderKey: keys.spenderKey,
				})
				if err != nil {
					return "", err
				}
				return event.ID(), nil
			},
		},
		{
			name:      "burn",
			eventType: "token.burn",
			run: func() (string, error) {
				event, err := svc.Burn(&token.BurnRequest{
					TokenID: "TEST", From: keys.owner, Amount: token.NewAmount(20), PrivateKey: keys.ownerPrivate,
				})
				if err != nil {
					return "", err
				}
				return event.ID(), nil
			},
		},
	}

	reader := f.secondConnection(t)
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			before := f.countEventRows(t, step.eventType)
			id, err := step.run()
			require.NoError(t, err)
			require.NotEmpty(t, id)

			require.Equal(t, before+1, f.countEventRows(t, step.eventType))
			require.Equal(t, 1, f.countEventByID(t, reader, id),
				"exactly one events row must carry the id the operation returned")
			require.Zero(t, f.countPending(t), "a captured audit event must not leave a pending row")
			require.Zero(t, bus.publishCount(),
				"a captured operation must not also publish post-commit")
		})
	}

	// AC1's "visible before/without post-commit publish": the rows above were
	// written in the operation transaction and committed with it; history reads
	// through the event reader without any drainer or publish step.
	history, err := svc.GetTransferHistory("TEST", keys.owner, 10, 0)
	require.NoError(t, err)
	require.Len(t, history, 2, "both committed transfers must be visible immediately")
}

// opSetup describes one audited operation for the rollback matrix: seed leaves
// a state in which the operation would succeed, run performs it, and snapshot
// renders every observable it can move.
type opSetup struct {
	name      string
	eventType string
	seed      func(t *testing.T, f *auditAtomicFixture, svc *token.TokenService, keys auditKeys)
	run       func(t *testing.T, svc *token.TokenService, keys auditKeys) error
}

func auditedOps() []opSetup {
	return []opSetup{
		{
			name:      "mint",
			eventType: "token.mint",
			seed: func(t *testing.T, _ *auditAtomicFixture, svc *token.TokenService, keys auditKeys) {
				seedToken(t, svc, keys)
			},
			run: func(_ *testing.T, svc *token.TokenService, keys auditKeys) error {
				_, err := svc.Mint(&token.MintRequest{TokenID: "TEST", To: keys.recipient, Amount: token.NewAmount(100), PrivateKey: keys.ownerPrivate})
				return err
			},
		},
		{
			name:      "transfer",
			eventType: "token.transfer",
			seed: func(t *testing.T, _ *auditAtomicFixture, svc *token.TokenService, keys auditKeys) {
				seedToken(t, svc, keys)
			},
			run: func(_ *testing.T, svc *token.TokenService, keys auditKeys) error {
				_, err := svc.Transfer(&token.TransferRequest{TokenID: "TEST", From: keys.owner, To: keys.recipient, Amount: token.NewAmount(50), PrivateKey: keys.ownerPrivate})
				return err
			},
		},
		{
			name:      "transferfrom",
			eventType: "token.transfer",
			seed: func(t *testing.T, f *auditAtomicFixture, svc *token.TokenService, keys auditKeys) {
				seedToken(t, svc, keys)
				require.NoError(t, f.repo.SaveApproval(token.NewApproval("TEST", keys.owner, keys.spender, token.NewAmount(500))))
			},
			run: func(_ *testing.T, svc *token.TokenService, keys auditKeys) error {
				_, err := svc.TransferFrom(&token.TransferFromRequest{
					TokenID: "TEST", Owner: keys.owner, To: keys.recipient, Amount: token.NewAmount(40),
					Spender: keys.spender, SpenderKey: keys.spenderKey,
				})
				return err
			},
		},
		{
			name:      "approve",
			eventType: "token.approve",
			seed: func(t *testing.T, _ *auditAtomicFixture, svc *token.TokenService, keys auditKeys) {
				seedToken(t, svc, keys)
			},
			run: func(_ *testing.T, svc *token.TokenService, keys auditKeys) error {
				_, err := svc.Approve(&token.ApproveRequest{TokenID: "TEST", Owner: keys.owner, Spender: keys.spender, Amount: token.NewAmount(200), PrivateKey: keys.ownerPrivate})
				return err
			},
		},
		{
			name:      "increase allowance",
			eventType: "token.approve",
			seed: func(t *testing.T, f *auditAtomicFixture, svc *token.TokenService, keys auditKeys) {
				seedToken(t, svc, keys)
				require.NoError(t, f.repo.SaveApproval(token.NewApproval("TEST", keys.owner, keys.spender, token.NewAmount(100))))
			},
			run: func(_ *testing.T, svc *token.TokenService, keys auditKeys) error {
				_, err := svc.IncreaseAllowance(&token.AllowanceRequest{TokenID: "TEST", Owner: keys.owner, Spender: keys.spender, Amount: token.NewAmount(30), PrivateKey: keys.ownerPrivate})
				return err
			},
		},
		{
			name:      "decrease allowance",
			eventType: "token.approve",
			seed: func(t *testing.T, f *auditAtomicFixture, svc *token.TokenService, keys auditKeys) {
				seedToken(t, svc, keys)
				require.NoError(t, f.repo.SaveApproval(token.NewApproval("TEST", keys.owner, keys.spender, token.NewAmount(100))))
			},
			run: func(_ *testing.T, svc *token.TokenService, keys auditKeys) error {
				_, err := svc.DecreaseAllowance(&token.AllowanceRequest{TokenID: "TEST", Owner: keys.owner, Spender: keys.spender, Amount: token.NewAmount(30), PrivateKey: keys.ownerPrivate})
				return err
			},
		},
		{
			name:      "burn",
			eventType: "token.burn",
			seed: func(t *testing.T, _ *auditAtomicFixture, svc *token.TokenService, keys auditKeys) {
				seedToken(t, svc, keys)
			},
			run: func(_ *testing.T, svc *token.TokenService, keys auditKeys) error {
				_, err := svc.Burn(&token.BurnRequest{TokenID: "TEST", From: keys.owner, Amount: token.NewAmount(20), PrivateKey: keys.ownerPrivate})
				return err
			},
		},
	}
}

func snapshotAuditState(t *testing.T, f *auditAtomicFixture, svc *token.TokenService, keys auditKeys) string {
	t.Helper()
	info, err := svc.GetTokenInfo("TEST")
	require.NoError(t, err)
	ownerBalance, err := svc.GetBalance("TEST", keys.owner)
	require.NoError(t, err)
	recipientBalance, err := svc.GetBalance("TEST", keys.recipient)
	require.NoError(t, err)
	allowance, err := svc.GetAllowance("TEST", keys.owner, keys.spender)
	require.NoError(t, err)
	return fmt.Sprintf("supply=%s owner=%s recipient=%s allowance=%s blocks=%d chain=%d",
		info.TotalSupply().String(), ownerBalance.String(), recipientBalance.String(),
		allowance.String(), countOnChainBlocks(t, f.repo.GetDB()), len(f.chain.Blocks))
}

// TestTokenAuditAtomic_CaptureFailureRollsBackWholeOperation is AC2: when the
// audit write fails on the operation transaction, the operation aborts. There
// is no committed-but-unaudited state, the business rows (block, supply,
// balances, allowance) are untouched, and the caller gets the ordinary database
// error instead of ErrAuditPublishFailed — so retrying is safe.
func TestTokenAuditAtomic_CaptureFailureRollsBackWholeOperation(t *testing.T) {
	injected := errors.New("injected audit write failure")

	for _, op := range auditedOps() {
		t.Run(op.name, func(t *testing.T) {
			f := newAuditAtomicFixture(t)
			base := f.defaultBus()
			keys := newAuditKeys(t)
			// Seed through the healthy recording service: CreateToken is an
			// audited operation too, so seeding it through the failing bus
			// would abort before the operation under test runs.
			seedSvc := f.service(t, base)
			op.seed(t, f, seedSvc, keys)

			bus := &failingRecordBus{inner: base, err: injected}
			svc := f.service(t, bus)

			before := snapshotAuditState(t, f, svc, keys)
			beforeEvents := f.countEventRows(t, op.eventType)

			err := op.run(t, svc, keys)
			require.Error(t, err)
			require.ErrorIs(t, err, injected, "the capture error must abort the operation")
			require.NotErrorIs(t, err, token.ErrAuditPublishFailed,
				"the default wiring must not report the committed-but-unaudited sentinel")
			require.Equal(t, 1, bus.recordCalls())
			require.Zero(t, base.publishCount(), "a failed capture must not fall back to publish")

			require.Equal(t, before, snapshotAuditState(t, f, svc, keys),
				"a failed audit write must roll the business rows back with it")
			require.Equal(t, beforeEvents, f.countEventRows(t, op.eventType))
			require.Zero(t, f.countPending(t), "nothing may be parked in the outbox on a rollback")
		})
	}
}

// publishObserver records the audit state at the exact moment a legacy
// post-commit Publish is entered.
type publishObserver struct {
	inner     *infraevents.SyncEventBus
	onPublish func(event events.Event)
}

func (b *publishObserver) Publish(event events.Event) error {
	b.onPublish(event)
	return b.inner.Publish(event)
}

// TestTokenAuditAtomic_EventIsInsertedOnOperationTransactionBeforeCommit is the
// structural replacement for the design's "block Publish" crash test.
//
// A2 removes the post-commit publish from the default path, so blocking Publish
// would assert nothing there. Instead this test observes the operation from
// inside the audit recorder, after the row was inserted and before the
// transaction commits:
//
//   - the events row is visible on the operation's own tx,
//   - the block row is visible on the same tx,
//   - a second connection sees neither (the write is uncommitted),
//   - Publish is never called,
//   - after the operation returns both rows are visible to other readers.
//
// The final two observables are what a crash right after commit cannot violate:
// commit and audit capture are the same atomic step.
func TestTokenAuditAtomic_EventIsInsertedOnOperationTransactionBeforeCommit(t *testing.T) {
	f := newAuditAtomicFixture(t)
	bus := f.defaultBus()
	svc := f.service(t, bus)
	keys := newAuditKeys(t)
	seedToken(t, svc, keys)

	reader := f.secondConnection(t)
	var observed struct {
		eventsOnTx      int
		eventsOutside   int
		blocksOnTx      int
		blocksOutside   int
		observedInTx    bool
		observedOutside bool
	}
	bus.observe = func(tx *sql.Tx, event events.Event) {
		observed.observedInTx = true
		require.NoError(t, tx.QueryRow(`SELECT COUNT(*) FROM events WHERE id = ?`, event.ID()).Scan(&observed.eventsOnTx))
		require.NoError(t, tx.QueryRow(`SELECT COUNT(*) FROM blocks WHERE height > 0`).Scan(&observed.blocksOnTx))

		observed.observedOutside = true
		observed.eventsOutside = f.countEventByID(t, reader, event.ID())
		observed.blocksOutside = countOnChainBlocks(t, f.repo.GetDB())
	}

	event, err := svc.Transfer(&token.TransferRequest{
		TokenID: "TEST", From: keys.owner, To: keys.recipient, Amount: token.NewAmount(50), PrivateKey: keys.ownerPrivate,
	})
	require.NoError(t, err)
	require.True(t, observed.observedInTx)
	require.True(t, observed.observedOutside)

	require.Equal(t, 1, observed.eventsOnTx, "the audit row must be inserted on the operation transaction")
	require.Equal(t, 1, observed.blocksOnTx, "the block row must be on the same transaction")
	require.Zero(t, observed.eventsOutside, "a second connection must not see the uncommitted audit row")
	require.Zero(t, observed.blocksOutside, "a second connection must not see the uncommitted block")
	require.Zero(t, bus.publishCount(), "captured operations must not publish post-commit")

	require.Equal(t, 1, f.countEventByID(t, reader, event.ID()),
		"commit must make the audit row visible atomically with the business rows")
	require.Equal(t, 1, countOnChainBlocks(t, f.repo.GetDB()))
}

// TestTokenAuditAtomic_OldWiringKeepsPostCommitWindow is the A2 discriminator.
//
// It wires the pre-A2 fallback shape on purpose (plain SyncEventBus + audit
// handler, no recorder) and inspects the database at the instant Publish is
// entered. The operation's business transaction has already committed (the
// block exists), yet no events row exists yet: that gap is R15's W1 window and
// is exactly what the design's blocked-Publish test would freeze on the old
// implementation. Under the default A2 wiring this test's observer is never
// invoked at all, which is why the structural test above replaces it.
func TestTokenAuditAtomic_OldWiringKeepsPostCommitWindow(t *testing.T) {
	f := newAuditAtomicFixture(t)
	reader := f.secondConnection(t)

	syncBus := infraevents.NewSyncEventBus()
	syncBus.SubscribeAll(infraevents.NewAuditHandlerWithOutbox(f.events, f.events).Handle)

	var (
		eventsAtPublish int
		blocksAtPublish int
		sawPublish      bool
	)
	observer := &publishObserver{
		inner: syncBus,
		onPublish: func(event events.Event) {
			sawPublish = true
			eventsAtPublish = f.countEventByID(t, reader, event.ID())
			blocksAtPublish = countOnChainBlocks(t, f.repo.GetDB())
		},
	}
	svc := f.service(t, observer)
	keys := newAuditKeys(t)
	seedToken(t, svc, keys)

	event, err := svc.Transfer(&token.TransferRequest{
		TokenID: "TEST", From: keys.owner, To: keys.recipient, Amount: token.NewAmount(50), PrivateKey: keys.ownerPrivate,
	})
	require.NoError(t, err)
	require.True(t, sawPublish)
	require.Equal(t, 1, blocksAtPublish, "the old wiring commits the block before publishing")
	require.Zero(t, eventsAtPublish,
		"the old wiring has no audit row between commit and publish (R15 W1)")
	require.Equal(t, 1, f.countEventByID(t, reader, event.ID()),
		"the handler writes the row during Publish, after the commit")
	require.Zero(t, f.countPending(t))
}

// TestTokenAuditAtomic_ConcurrentMintsOneEventEach runs the real write path
// concurrently: SQLite serializes the writers, and every committed mint must
// own exactly one distinct events row with nothing left in the outbox. Run with
// -race to also cover the recorder/bus plumbing.
func TestTokenAuditAtomic_ConcurrentMintsOneEventEach(t *testing.T) {
	f := newAuditAtomicFixture(t)
	bus := f.defaultBus()
	svc := f.service(t, bus)
	keys := newAuditKeys(t)
	seedToken(t, svc, keys)

	const (
		workers       = 8
		amount  int64 = 10
	)
	var (
		wg    sync.WaitGroup
		start = make(chan struct{})
		ids   = make([]string, workers)
		errs  = make([]error, workers)
	)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			event, err := svc.Mint(&token.MintRequest{
				TokenID: "TEST", To: keys.recipient, Amount: token.NewAmount(amount), PrivateKey: keys.ownerPrivate,
			})
			if err == nil {
				ids[i] = event.ID()
			}
			errs[i] = err
		}(i)
	}
	close(start)
	wg.Wait()

	reader := f.secondConnection(t)
	seen := make(map[string]bool, workers)
	for i := range errs {
		require.NoError(t, errs[i], "concurrent mint %d", i)
		require.NotEmpty(t, ids[i])
		require.False(t, seen[ids[i]], "every mint must have its own event id")
		seen[ids[i]] = true
		require.Equal(t, 1, f.countEventByID(t, reader, ids[i]))
	}
	require.Equal(t, workers, f.countEventRows(t, "token.mint"))
	require.Zero(t, f.countPending(t))
	require.Zero(t, bus.publishCount())

	info, err := svc.GetTokenInfo("TEST")
	require.NoError(t, err)
	require.Equal(t, int64(1000)+workers*amount, info.TotalSupply().Int64())
	balance, err := svc.GetBalance("TEST", keys.recipient)
	require.NoError(t, err)
	require.Equal(t, workers*amount, balance.Int64())
}

// TestTokenAuditAtomic_DefaultWiringDoesNotParkPending proves the success path
// leaves the legacy outbox empty: pending_events only exists for fallback or
// old-binary rows, so `aurora doctor` and the outbox gauges stay quiet during
// normal writes.
func TestTokenAuditAtomic_DefaultWiringDoesNotParkPending(t *testing.T) {
	f := newAuditAtomicFixture(t)
	bus := f.defaultBus()
	svc := f.service(t, bus)
	keys := newAuditKeys(t)
	seedToken(t, svc, keys)

	_, err := svc.Mint(&token.MintRequest{TokenID: "TEST", To: keys.recipient, Amount: token.NewAmount(10), PrivateKey: keys.ownerPrivate})
	require.NoError(t, err)
	require.Zero(t, f.countPending(t))
	require.Equal(t, 1, f.countEventRows(t, "token.mint"))
	require.Zero(t, bus.publishCount())
}

// failingAuditStore fails the direct events INSERT, the condition the legacy
// post-commit delivery path reports.
type failingAuditStore struct{ err error }

func (s failingAuditStore) Save(events.Event) error { return s.err }

// TestTokenAuditAtomic_FallbackSentinelAndOutboxPreserved keeps the pre-A2
// contract alive for buses that are not recorders (the fallback assembly):
// the operation commits and its post-commit publish failure is still reported
// as ErrAuditPublishFailed when nothing could be captured, while a handler
// with a working outbox parks the event and returns success instead.
func TestTokenAuditAtomic_FallbackSentinelAndOutboxPreserved(t *testing.T) {
	t.Run("no outbox surfaces the committed sentinel", func(t *testing.T) {
		f := newAuditAtomicFixture(t)
		publishErr := errors.New("event store unavailable")
		syncBus := infraevents.NewSyncEventBus()
		syncBus.SubscribeAll(infraevents.NewAuditHandler(failingAuditStore{err: publishErr}).Handle)
		keys := newAuditKeys(t)
		// CreateToken is audited too: seed it through the default recording
		// wiring, then drive the fallback bus for the transfer under test.
		seedToken(t, f.service(t, f.defaultBus()), keys)
		svc := f.service(t, syncBus)

		_, err := svc.Transfer(&token.TransferRequest{
			TokenID: "TEST", From: keys.owner, To: keys.recipient, Amount: token.NewAmount(50), PrivateKey: keys.ownerPrivate,
		})
		require.ErrorIs(t, err, token.ErrAuditPublishFailed,
			"the fallback wiring keeps the committed-but-unaudited sentinel")

		// The transfer committed before the publish failed: this is exactly the
		// contract that the default A2 wiring no longer produces.
		require.Equal(t, 1, countOnChainBlocks(t, f.repo.GetDB()))
		balance, err := svc.GetBalance("TEST", keys.owner)
		require.NoError(t, err)
		require.Equal(t, int64(950), balance.Int64())
		require.Zero(t, f.countEventRows(t, "token.transfer"))
		require.Zero(t, f.countPending(t))
	})

	t.Run("outbox parks the event and reports success", func(t *testing.T) {
		f := newAuditAtomicFixture(t)
		publishErr := errors.New("event store unavailable")
		syncBus := infraevents.NewSyncEventBus()
		syncBus.SubscribeAll(infraevents.NewAuditHandlerWithOutbox(failingAuditStore{err: publishErr}, f.events).Handle)
		keys := newAuditKeys(t)
		// Seed with the recording wiring, as above: the fallback assembly under
		// test is the transfer's, not a create whose audit publish would be
		// parked in the same outbox this test counts.
		seedToken(t, f.service(t, f.defaultBus()), keys)
		svc := f.service(t, syncBus)

		_, err := svc.Transfer(&token.TransferRequest{
			TokenID: "TEST", From: keys.owner, To: keys.recipient, Amount: token.NewAmount(50), PrivateKey: keys.ownerPrivate,
		})
		require.NoError(t, err, "a parked event is durable, so the operation reports success")

		require.Equal(t, 1, countOnChainBlocks(t, f.repo.GetDB()))
		require.Zero(t, f.countEventRows(t, "token.transfer"))
		require.Equal(t, 1, f.countPending(t), "the failed delivery must be parked in the legacy outbox")

		// The outbox row still drains through the real drainer.
		drained, err := infraevents.NewOutboxDrainer(f.events, nil).DrainOnce()
		require.NoError(t, err)
		require.Equal(t, 1, drained)
		require.Equal(t, 1, f.countEventRows(t, "token.transfer"))
		require.Zero(t, f.countPending(t))
	})
}

// commitBoundaryTxManager runs onCommit immediately after a transaction
// commits and before its caller resumes — the precise instant the old post-commit
// publish window opened.
type commitBoundaryTxManager struct {
	inner    token.TransactionManager
	onCommit func()
}

func (m *commitBoundaryTxManager) WithTransaction(fn func(tx *sql.Tx) error) error {
	err := m.inner.WithTransaction(fn)
	if err == nil && m.onCommit != nil {
		m.onCommit()
	}
	return err
}

// TestTokenAuditAtomic_EventIsDurableWhenOperationCommits is AC3's
// deterministic crash-window regression: at the instant the operation
// transaction commits (the service has not returned yet) a second connection
// must already see the audit row. A crash between commit and return therefore
// cannot lose it.
//
// This is the direct A2 replacement for the design's blocked-Publish test. The
// same assertion against the pre-A2 tree fails with 0 rows, because the old
// implementation writes the event only in the post-commit Publish; that failure
// is recorded in docs/quality/phase12-audit-atomic.md §6.
func TestTokenAuditAtomic_EventIsDurableWhenOperationCommits(t *testing.T) {
	f := newAuditAtomicFixture(t)
	bus := f.defaultBus()
	txManager := &commitBoundaryTxManager{inner: NewTxManager(f.repo.GetDB())}
	svc := token.NewService(f.repo, txManager, bus, f.reader, f.replay, f.chain)

	keys := newAuditKeys(t)
	seedToken(t, svc, keys)

	reader := f.secondConnection(t)
	var (
		observed      bool
		countAtCommit int
	)
	txManager.onCommit = func() {
		observed = true
		require.NoError(t, reader.QueryRow(`SELECT COUNT(*) FROM events WHERE event_type = 'token.transfer'`).Scan(&countAtCommit))
	}

	event, err := svc.Transfer(&token.TransferRequest{
		TokenID: "TEST", From: keys.owner, To: keys.recipient, Amount: token.NewAmount(50), PrivateKey: keys.ownerPrivate,
	})
	require.NoError(t, err)
	require.True(t, observed, "the test must observe the operation's commit boundary")
	require.Equal(t, 1, countAtCommit,
		"the audit row must be durable at the commit boundary, before the service returns")
	require.Equal(t, 1, f.countEventByID(t, reader, event.ID()))
	require.Zero(t, bus.publishCount(), "the default wiring must not publish after committing")
}
