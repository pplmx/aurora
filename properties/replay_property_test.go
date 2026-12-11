package properties

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/infra/events"
)

// TestNonceClaimsAreUniqueAndMonotonic covers the replay-protection contract:
// concurrent claims for one (token, owner) never return the same nonce, the
// sequence starts at 1 and has no gaps, and a later claim continues from the
// highest one. Different owners are independent.
func TestNonceClaimsAreUniqueAndMonotonic(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		dir, err := os.MkdirTemp("", "aurora-prop-nonce-*")
		if err != nil {
			t.Fatalf("temp dir: %v", err)
		}
		defer func() { _ = os.RemoveAll(dir) }()
		replay, err := events.NewSQLiteReplayProtection(filepath.Join(dir, "nonces.db"))
		if err != nil {
			t.Fatalf("open replay protection: %v", err)
		}
		defer func() { _ = replay.Close() }()

		owner := rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "owner")
		tokenID := rapid.StringN(1, 16, -1).Draw(t, "token")
		workers := rapid.IntRange(1, 8).Draw(t, "workers")
		perWorker := rapid.IntRange(1, 5).Draw(t, "perWorker")

		var wg sync.WaitGroup
		nonces := make(chan uint64, workers*perWorker)
		errs := make(chan error, workers*perWorker)
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < perWorker; i++ {
					nonce, err := replay.ClaimNextNonce(tokenID, owner)
					if err != nil {
						errs <- err
						return
					}
					nonces <- nonce
				}
			}()
		}
		wg.Wait()
		close(nonces)
		close(errs)
		for err := range errs {
			t.Fatalf("claim nonce: %v", err)
		}

		total := workers * perWorker
		seen := make(map[uint64]bool, total)
		var max uint64
		for nonce := range nonces {
			if nonce < 1 || nonce > uint64(total) {
				t.Fatalf("nonce %d outside 1..%d", nonce, total)
			}
			if seen[nonce] {
				t.Fatalf("nonce %d was returned twice", nonce)
			}
			seen[nonce] = true
			if nonce > max {
				max = nonce
			}
		}
		if len(seen) != total {
			t.Fatalf("got %d distinct nonces, want %d", len(seen), total)
		}
		for want := uint64(1); want <= uint64(total); want++ {
			if !seen[want] {
				t.Fatalf("nonce %d is missing from the sequence", want)
			}
		}
		last, err := replay.GetLastNonce(tokenID, owner)
		if err != nil {
			t.Fatalf("last nonce: %v", err)
		}
		if last != max {
			t.Fatalf("GetLastNonce = %d, want %d", last, max)
		}
		next, err := replay.ClaimNextNonce(tokenID, owner)
		if err != nil {
			t.Fatalf("claim after: %v", err)
		}
		if next != max+1 {
			t.Fatalf("next nonce = %d, want %d", next, max+1)
		}

		// A different identity has its own sequence and starts at 1.
		otherOwner := rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "otherOwner")
		first, err := replay.ClaimNextNonce(tokenID, otherOwner)
		if err != nil {
			t.Fatalf("claim other owner: %v", err)
		}
		if first != 1 {
			t.Fatalf("first nonce for another owner = %d, want 1", first)
		}
	})
}
