package bench

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/pplmx/aurora/internal/infra/blockchain"
	"github.com/pplmx/aurora/internal/infra/sqlite"
)

// The CLI benchmarks execute the real binary. Process startup, config
// resolution, SQLite bootstrap and output formatting are part of what an
// `aurora` invocation costs, so they cannot be skipped by calling the use case
// directly.
var (
	cliBuildOnce sync.Once
	cliBuildDir  string
	cliBuildPath string
	cliBuildErr  error
)

// TestMain removes the lazily built benchmark binary, if any.
func TestMain(m *testing.M) {
	code := m.Run()
	if cliBuildDir != "" {
		_ = os.RemoveAll(cliBuildDir)
	}
	os.Exit(code)
}

func cliBinary(b *testing.B) string {
	b.Helper()
	cliBuildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "aurora-bench-bin-*")
		if err != nil {
			cliBuildErr = err
			return
		}
		cliBuildDir = dir
		cliBuildPath = filepath.Join(dir, "aurora")
		cmd := exec.Command("go", "build", "-o", cliBuildPath, "./cmd/aurora")
		cmd.Dir = ".."
		if out, err := cmd.CombinedOutput(); err != nil {
			cliBuildErr = fmt.Errorf("build CLI: %w: %s", err, out)
		}
	})
	if cliBuildErr != nil {
		b.Fatal(cliBuildErr)
	}
	return cliBuildPath
}

// cliConfig writes the minimal config a benchmark invocation needs: the
// database it should use and a quiet log destination so benchmark output is not
// dominated by log lines.
func cliConfig(b *testing.B, dbPath string) string {
	b.Helper()
	// Build (or reuse) the binary before any timer starts: the build is
	// harness setup, not the cost of one aurora invocation.
	_ = cliBinary(b)
	dir := b.TempDir()
	cfgPath := filepath.Join(dir, "aurora.toml")
	body := fmt.Sprintf("[db]\npath = %q\n\n[log]\nlevel = \"error\"\npath = %q\n\n[i18n]\nlocale = \"en\"\n",
		dbPath, filepath.Join(dir, "logs"))
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		b.Fatalf("write CLI config: %v", err)
	}
	return cfgPath
}

func runCLI(b *testing.B, args ...string) {
	b.Helper()
	cmd := exec.Command(cliBinary(b), args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		b.Fatalf("aurora %v: %v\n%s", args, err, out)
	}
}

// seedBlockchainRows fills a fresh database file with a valid, linked chain of
// n mined blocks, the way running n appends would have left it.
func seedBlockchainRows(b *testing.B, dbPath string, n int) {
	b.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o750); err != nil {
		b.Fatalf("create chain directory: %v", err)
	}
	db, err := sql.Open("sqlite", sqlite.DSN(dbPath))
	if err != nil {
		b.Fatalf("open chain db: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := blockchain.NewWithDB(db); err != nil {
		b.Fatalf("create chain schema: %v", err)
	}
	mem := blockchain.New()
	for i := 0; i < n; i++ {
		if _, err := mem.AddBlock(fmt.Sprintf("persisted payload %d", i)); err != nil {
			b.Fatalf("build in-memory chain: %v", err)
		}
	}
	tx, err := db.Begin()
	if err != nil {
		b.Fatalf("begin block seed: %v", err)
	}
	stmt, err := tx.Prepare(`INSERT INTO blocks (height, hash, previous_hash, data, nonce, timestamp, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		b.Fatalf("prepare block seed: %v", err)
	}
	defer func() { _ = stmt.Close() }()
	for _, blk := range mem.Blocks[1:] {
		if _, err := stmt.Exec(blk.Height, string(blk.Hash), string(blk.PrevHash), string(blk.Data), blk.Nonce, blk.Timestamp, blk.Timestamp); err != nil {
			b.Fatalf("seed block %d: %v", blk.Height, err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit block seed: %v", err)
	}
}

// BenchmarkCLIVersion measures the floor: process start, config read, and the
// version line, with no database work. Any command's cost sits on top of it.
func BenchmarkCLIVersion(b *testing.B) {
	cfg := cliConfig(b, filepath.Join(b.TempDir(), "unused.db"))
	b.ResetTimer()
	for range b.N {
		runCLI(b, "--config", cfg, "version")
	}
}

// BenchmarkCLILotteryCreate measures one draw against an accumulating database:
// start-up, chain load, VRF proof, transaction, block persist and output.
func BenchmarkCLILotteryCreate(b *testing.B) {
	cfg := cliConfig(b, filepath.Join(b.TempDir(), "data", "aurora.db"))
	b.ResetTimer()
	for range b.N {
		runCLI(b, "--config", cfg, "lottery", "create",
			"-p", "Alice,Bob,Charlie,David,Eve", "-s", "benchmark-seed", "-c", "3")
	}
}

func BenchmarkCLILotteryHistory(b *testing.B) {
	dbPath := filepath.Join(b.TempDir(), "data", "aurora.db")
	repo, err := sqlite.NewLotteryRepository(dbPath)
	if err != nil {
		b.Fatalf("seed lottery repository: %v", err)
	}
	seedLottery(b, repo.GetDB(), 10_000)
	_ = repo.Close()
	cfg := cliConfig(b, dbPath)
	b.ResetTimer()
	for range b.N {
		runCLI(b, "--config", cfg, "lottery", "history", "--limit", "20", "--json")
	}
}

func BenchmarkCLIBlockchainVerify(b *testing.B) {
	dbPath := filepath.Join(b.TempDir(), "data", "aurora.db")
	seedBlockchainRows(b, dbPath, 10_000)
	cfg := cliConfig(b, dbPath)
	b.ResetTimer()
	for range b.N {
		runCLI(b, "--config", cfg, "blockchain", "verify", "--json")
	}
}
