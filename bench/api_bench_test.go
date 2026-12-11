package bench

import (
	"database/sql"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"

	"github.com/pplmx/aurora/internal/api"
	"github.com/pplmx/aurora/internal/infra/blockchain"
	"github.com/pplmx/aurora/internal/infra/sqlite"
)

const benchAPIKey = "bench-api-key"

// apiBench is one isolated REST server over a private SQLite database. The
// seed handle is a second connection to the same file; it is only used for
// setup and is closed with the server.
type apiBench struct {
	handler http.Handler
	db      *sql.DB
	srv     *api.Server
}

func newAPIBench(b *testing.B) *apiBench {
	b.Helper()
	dir := b.TempDir()
	dbPath := filepath.Join(dir, "aurora.db")

	// NewServer reads db.path and api.key through Viper, the same way cmd/api
	// does after config.Load; the benchmark sets the two values directly so the
	// measurement starts from a known, isolated configuration.
	viper.Reset()
	viper.Set("db.path", dbPath)
	viper.Set("api.key", benchAPIKey)
	blockchain.ResetForTest()
	b.Cleanup(func() {
		blockchain.ResetForTest()
		viper.Reset()
	})

	srv, err := api.NewServer()
	if err != nil {
		b.Fatalf("start api server: %v", err)
	}
	b.Cleanup(func() { _ = srv.Close() })

	db, err := sql.Open("sqlite", sqlite.DSN(dbPath))
	if err != nil {
		b.Fatalf("open seed handle: %v", err)
	}
	b.Cleanup(func() { _ = db.Close() })

	return &apiBench{handler: srv.Router(), db: db, srv: srv}
}

func (a *apiBench) do(b *testing.B, method, path, body string) {
	b.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-API-Key", benchAPIKey)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	a.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		b.Fatalf("%s %s: status %d: %s", method, path, rec.Code, rec.Body.String())
	}
}

// seedTokenAccountsDB writes n funded accounts plus the token row the balance
// read does not need but the listing and history paths do.
func seedTokenAccountsDB(b *testing.B, db *sql.DB, n int) []string {
	b.Helper()
	owners := make([]string, n)
	tx, err := db.Begin()
	if err != nil {
		b.Fatalf("begin account seed: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`INSERT INTO accounts (id, token_id, owner, balance, updated_at) VALUES (?, ?, ?, '1000', ?)`)
	if err != nil {
		b.Fatalf("prepare account seed: %v", err)
	}
	defer func() { _ = stmt.Close() }()
	now := time.Now().Unix()
	for i := 0; i < n; i++ {
		owner := make([]byte, 32)
		owner[0] = byte(i)
		owner[1] = byte(i >> 8)
		owner[2] = byte(i >> 16)
		encoded := base64.StdEncoding.EncodeToString(owner)
		owners[i] = encoded
		if _, err := stmt.Exec(fmt.Sprintf("GLD-%s", encoded), "GLD", encoded, now); err != nil {
			b.Fatalf("seed account %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit account seed: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO tokens (id, name, symbol, total_supply, decimals, owner, is_mintable, is_burnable, created_at)
		VALUES ('GLD', 'Gold', 'GLD', '1000', 8, ?, 1, 1, ?)`, owners[0], now); err != nil {
		b.Fatalf("seed token row: %v", err)
	}
	return owners
}

func BenchmarkAPILotteryHistory(b *testing.B) {
	bench := newAPIBench(b)
	seedLottery(b, bench.db, 10_000)
	b.ResetTimer()
	for range b.N {
		bench.do(b, http.MethodGet, "/api/v1/lottery/history?limit=20", "")
	}
}

func BenchmarkAPILotteryCreate(b *testing.B) {
	bench := newAPIBench(b)
	body := `{"participants":"Alice,Bob,Charlie,David,Eve","seed":"benchmark-seed","winner_count":3}`
	b.ResetTimer()
	for range b.N {
		bench.do(b, http.MethodPost, "/api/v1/lottery/create", body)
	}
}

func BenchmarkAPIVotingResults(b *testing.B) {
	bench := newAPIBench(b)
	tx, err := bench.db.Begin()
	if err != nil {
		b.Fatalf("begin voting seed: %v", err)
	}
	seedVotingRows(b, bench.srv.Services().VotingRepository(), tx, 50, 100)
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit voting seed: %v", err)
	}
	b.ResetTimer()
	for range b.N {
		bench.do(b, http.MethodGet, "/api/v1/voting/results/session-bench", "")
	}
}

func BenchmarkAPITokenBalance(b *testing.B) {
	bench := newAPIBench(b)
	owners := seedTokenAccountsDB(b, bench.db, 10_000)
	path := "/api/v1/token/balance?token_id=GLD&owner=" + owners[0]
	b.ResetTimer()
	for range b.N {
		bench.do(b, http.MethodGet, path, "")
	}
}

func BenchmarkAPINFTList(b *testing.B) {
	bench := newAPIBench(b)
	seedNFTs(b, bench.db, 10_000)
	b.ResetTimer()
	for range b.N {
		bench.do(b, http.MethodGet, "/api/v1/nft/list?limit=20", "")
	}
}
