package bench

// A2 (R15) write-path benchmark: the same real token.Service over real SQLite,
// with the two audit wirings that differ only in where the events INSERT lands:
//
//   - baseline_post_commit: the pre-A2 shape. The business transaction commits,
//     then the audit handler runs an autocommit INSERT through the event store
//     (a second commit/fsync).
//   - atomic_in_tx: the A2 shape. TransactionAuditBus records the events INSERT
//     inside the token operation's transaction, so there is one commit.
//
// Both variants share the token repository, replay protection (ClaimNextNonce
// is its own autocommit connection in both), blockchain mining and event store;
// the commit count is the only structural difference. Run it with:
//
//	CGO_ENABLED=0 go test ./bench -run '^$' -bench 'TokenWriteAudit' -benchtime=2s -count=3
//
// Record `uptime` before and after the runs: fsync latency on a shared machine
// moves both numbers together, which is why the comparison is the per-run ratio
// of the two sub-benchmarks rather than an absolute µs figure.

import (
	"crypto/ed25519"
	"crypto/rand"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/pplmx/aurora/internal/domain/token"
	"github.com/pplmx/aurora/internal/infra/blockchain"
	infraevents "github.com/pplmx/aurora/internal/infra/events"
	"github.com/pplmx/aurora/internal/infra/sqlite"
)

const (
	benchTokenSupply   int64 = 1_000_000_000
	benchTransferUnits int64 = 1
)

type tokenWriteFixture struct {
	service *token.TokenService
	repo    *sqlite.TokenRepository
	events  *infraevents.SQLiteEventStore
	owner   token.PublicKey
	pub     token.PrivateKey
	recip   token.PublicKey
}

func newTokenWriteFixture(b *testing.B, atomic bool) *tokenWriteFixture {
	b.Helper()
	dbPath := filepath.Join(b.TempDir(), "token-write.db")

	repo, err := sqlite.NewTokenRepository(dbPath)
	if err != nil {
		b.Fatalf("open token repository: %v", err)
	}
	b.Cleanup(func() { _ = repo.Close() })

	eventStore, err := infraevents.NewSQLiteEventStore(dbPath)
	if err != nil {
		b.Fatalf("open event store: %v", err)
	}
	b.Cleanup(func() { _ = eventStore.Close() })

	replay, err := infraevents.NewSQLiteReplayProtection(dbPath)
	if err != nil {
		b.Fatalf("open replay protection: %v", err)
	}
	b.Cleanup(func() { _ = replay.Close() })

	chain, err := blockchain.NewWithDB(repo.GetDB())
	if err != nil {
		b.Fatalf("open chain: %v", err)
	}

	syncBus := infraevents.NewSyncEventBus()
	syncBus.SubscribeAll(infraevents.NewAuditHandlerWithOutbox(eventStore, eventStore).Handle)
	var bus token.EventBus = syncBus
	if atomic {
		bus = infraevents.NewTransactionAuditBus(syncBus, eventStore)
	}

	service := token.NewService(
		repo, sqlite.NewTxManager(repo.GetDB()), bus,
		sqlite.NewTokenEventReader(eventStore), replay, chain,
	)

	ownerPublic, ownerPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		b.Fatalf("generate owner key: %v", err)
	}
	recipientPublic, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		b.Fatalf("generate recipient key: %v", err)
	}

	fixture := &tokenWriteFixture{
		service: service,
		repo:    repo,
		events:  eventStore,
		owner:   token.PublicKey(ownerPublic),
		pub:     token.PrivateKey(ownerPrivate),
		recip:   token.PublicKey(recipientPublic),
	}
	if _, err := service.CreateToken(&token.CreateTokenRequest{
		Name: "Benchmark Token", Symbol: "BENCH", TotalSupply: token.NewAmount(benchTokenSupply), Owner: fixture.owner,
	}); err != nil {
		b.Fatalf("create token: %v", err)
	}
	return fixture
}

// transferOnce performs one full signed transfer. The amount is fixed so the
// business work is identical across variants.
func (f *tokenWriteFixture) transferOnce(b *testing.B) {
	b.Helper()
	if _, err := f.service.Transfer(&token.TransferRequest{
		TokenID: "BENCH", From: f.owner, To: f.recip, Amount: token.NewAmount(benchTransferUnits), PrivateKey: f.pub,
	}); err != nil {
		b.Fatalf("transfer: %v", err)
	}
}

// reportMedianLatency publishes the per-operation median next to the framework's
// mean, so a skewed run is visible instead of hidden by ns/op.
func reportMedianLatency(b *testing.B, durations []time.Duration) {
	b.Helper()
	if len(durations) == 0 {
		return
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	b.ReportMetric(float64(durations[len(durations)/2].Nanoseconds())/1000.0, "p50-us/op")
}

func runTokenWriteBench(b *testing.B, atomic bool) {
	b.Helper()
	fixture := newTokenWriteFixture(b, atomic)
	durations := make([]time.Duration, b.N)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		start := time.Now()
		fixture.transferOnce(b)
		durations[i] = time.Since(start)
	}
	b.StopTimer()

	reportMedianLatency(b, durations)

	// Correctness guard: both wirings must have committed one audit row per
	// transfer with nothing parked in the legacy outbox.
	var events, pending int
	if err := fixture.repo.GetDB().QueryRow(`SELECT COUNT(*) FROM events WHERE event_type = 'token.transfer'`).Scan(&events); err != nil {
		b.Fatalf("count events: %v", err)
	}
	if err := fixture.repo.GetDB().QueryRow(`SELECT COUNT(*) FROM pending_events`).Scan(&pending); err != nil {
		b.Fatalf("count pending: %v", err)
	}
	if events != b.N {
		b.Fatalf("events rows = %d, want one per transfer (%d)", events, b.N)
	}
	if pending != 0 {
		b.Fatalf("pending rows = %d, want 0", pending)
	}
	balance, err := fixture.service.GetBalance("BENCH", fixture.recip)
	if err != nil {
		b.Fatalf("read recipient balance: %v", err)
	}
	if balance.Int64() != int64(b.N)*benchTransferUnits {
		b.Fatalf("recipient balance = %d, want %d", balance.Int64(), int64(b.N)*benchTransferUnits)
	}
}

// BenchmarkTokenWriteAudit compares the pre-A2 post-commit audit write with the
// A2 in-transaction capture on the real token write path.
func BenchmarkTokenWriteAudit(b *testing.B) {
	b.Run("baseline_post_commit", func(b *testing.B) {
		runTokenWriteBench(b, false)
	})
	b.Run("atomic_in_tx", func(b *testing.B) {
		runTokenWriteBench(b, true)
	})
}
