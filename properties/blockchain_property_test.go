package properties

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/infra/blockchain"
	"github.com/pplmx/aurora/internal/infra/sqlite"
)

func openChainDB(t interface {
	Helper()
	Fatalf(string, ...any)
}, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", sqlite.DSN(path))
	if err != nil {
		t.Fatalf("open chain db: %v", err)
	}
	return db
}

// tempChainDB creates one database file for a generated case.
func tempChainDB(t interface {
	Helper()
	Fatalf(string, ...any)
}) (*sql.DB, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "aurora-prop-chain-*")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	path := filepath.Join(dir, "chain.db")
	return openChainDB(t, path), path
}

// TestBlockchainAppendSequencesAreContiguousAndDurable covers the ledger's
// append contract: every accepted payload gets the next height, the chain
// verifies, each block satisfies the proof-of-work target, and a fresh reload
// from the same database sees exactly the same blocks.
func TestBlockchainAppendSequencesAreContiguousAndDurable(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 20).Draw(t, "blocks")
		payloads := make([]string, n)
		for i := range payloads {
			payloads[i] = rapid.StringN(1, 64, -1).Draw(t, fmt.Sprintf("payload%d", i))
		}

		db, path := tempChainDB(t)
		defer func() { _ = db.Close(); _ = os.RemoveAll(filepath.Dir(path)) }()
		chain, err := blockchain.NewWithDB(db)
		if err != nil {
			t.Fatalf("bind chain: %v", err)
		}
		for i, payload := range payloads {
			height, err := chain.AddBlock(payload)
			if err != nil {
				t.Fatalf("append block %d: %v", i, err)
			}
			if height != int64(i+1) {
				t.Fatalf("block %d got height %d", i, height)
			}
		}
		if got := chain.Len(); got != n+1 {
			t.Fatalf("chain len = %d, want %d (genesis + payloads)", got, n+1)
		}
		report := chain.VerifyIntegrity()
		if !report.Valid {
			t.Fatalf("chain does not verify: index %d: %s", report.FirstBrokenIndex, report.FirstBrokenReason)
		}
		for i, block := range chain.Blocks[1:] {
			if !blockchain.NewProofOfWork(block).Validate() {
				t.Fatalf("block %d does not satisfy the proof-of-work target", i+1)
			}
			if string(block.PrevHash) != string(chain.Blocks[i].Hash) {
				t.Fatalf("block %d does not link to its predecessor", i+1)
			}
			if string(block.Data) != payloads[i] {
				t.Fatalf("block %d payload = %q, want %q", i+1, block.Data, payloads[i])
			}
		}

		reloaded, err := blockchain.NewWithDB(db)
		if err != nil {
			t.Fatalf("reload chain: %v", err)
		}
		if got, want := len(reloaded.BlockData()), len(chain.BlockData()); got != want {
			t.Fatalf("reloaded %d blocks, want %d", got, want)
		}
		for i, payload := range reloaded.BlockData() {
			if payload != payloads[i] {
				t.Fatalf("reloaded block %d payload = %q, want %q", i+1, payload, payloads[i])
			}
		}
	})
}

// TestBlockchainConcurrentAppendsKeepEveryBlock covers the concurrency contract
// the height reservation exists for: concurrent writers each get a distinct
// height, no payload is lost, and the persisted chain verifies.
func TestBlockchainConcurrentAppendsKeepEveryBlock(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		writers := rapid.IntRange(2, 8).Draw(t, "writers")
		perWriter := rapid.IntRange(1, 5).Draw(t, "perWriter")
		db, path := tempChainDB(t)
		defer func() { _ = db.Close(); _ = os.RemoveAll(filepath.Dir(path)) }()
		chain, err := blockchain.NewWithDB(db)
		if err != nil {
			t.Fatalf("bind chain: %v", err)
		}

		var wg sync.WaitGroup
		heights := make(chan int64, writers*perWriter)
		errs := make(chan error, writers*perWriter)
		for w := 0; w < writers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for i := 0; i < perWriter; i++ {
					height, err := chain.AddBlock(fmt.Sprintf("writer-%d-%d", w, i))
					if err != nil {
						errs <- err
						continue
					}
					heights <- height
				}
			}(w)
		}
		wg.Wait()
		close(heights)
		close(errs)
		for err := range errs {
			t.Fatalf("concurrent append: %v", err)
		}

		want := writers * perWriter
		seen := make(map[int64]bool, want)
		for height := range heights {
			if height < 1 || height > int64(want) {
				t.Fatalf("height %d out of range 1..%d", height, want)
			}
			if seen[height] {
				t.Fatalf("height %d was assigned twice", height)
			}
			seen[height] = true
		}
		if len(seen) != want {
			t.Fatalf("assigned %d heights, want %d", len(seen), want)
		}
		if got := chain.Len(); got != want+1 {
			t.Fatalf("chain len = %d, want %d", got, want+1)
		}
		if report := chain.VerifyIntegrity(); !report.Valid {
			t.Fatalf("chain does not verify after concurrent appends: %d: %s",
				report.FirstBrokenIndex, report.FirstBrokenReason)
		}
		reloaded, err := blockchain.NewWithDB(db)
		if err != nil {
			t.Fatalf("reload chain: %v", err)
		}
		if got := len(reloaded.BlockData()); got != want {
			t.Fatalf("reloaded %d blocks, want %d", got, want)
		}
	})
}

// TestBlockchainRejectsTamperedLedger is the negative side: a row changed
// behind the chain's back must make the next open fail as corruption instead of
// silently serving a forged ledger.
func TestBlockchainRejectsTamperedLedger(t *testing.T) {
	db, path := tempChainDB(t)
	defer func() { _ = db.Close(); _ = os.RemoveAll(filepath.Dir(path)) }()
	chain, err := blockchain.NewWithDB(db)
	if err != nil {
		t.Fatalf("bind chain: %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := chain.AddBlock(fmt.Sprintf("payload-%d", i)); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	if _, err := db.Exec(`UPDATE blocks SET data = 'forged' WHERE height = 2`); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	if _, err := blockchain.NewWithDB(db); err == nil {
		t.Fatal("a tampered ledger reloaded without an error")
	}
}
