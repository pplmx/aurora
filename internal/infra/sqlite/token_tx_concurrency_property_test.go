package sqlite

import (
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/token"
)

// B004 ("并发转账在 SQLite 上直接报 SQLITE_BUSY"): the pooled DSN used to open
// write transactions without BEGIN IMMEDIATE or a busy timeout, so a
// read-then-write transfer failed immediately when it lost the write lock.
// The property generates the worker count, each worker's transfer amount and
// the owner's surplus, runs all transfers as concurrent read-then-write
// transactions over the real repository and DSN, and asserts both halves of
// the invariant:
//
//   - not one transaction fails (in particular none reports SQLITE_BUSY /
//     "database is locked");
//   - the final balances equal the generated arithmetic exactly, so a property
//     that passed by silently dropping a transfer still fails.
//
// Amounts differ per worker, so swapping two workers' amounts also breaks the
// final-balance assertion.

func propertyTokenKey(first byte) token.PublicKey {
	key := make([]byte, 32)
	key[0] = first
	return token.PublicKey(key)
}

func TestConcurrentTokenTransfersNeverSurfaceSQLiteBusy(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tmp, err := os.MkdirTemp("", "aurora-token-busy-*")
		if err != nil {
			t.Fatalf("mkdtemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmp) })

		workers := rapid.IntRange(2, 16).Draw(t, "workers")
		amounts := make([]int64, workers)
		var transferred int64
		for i := range amounts {
			amounts[i] = rapid.Int64Range(1, 5).Draw(t, "amount")
			transferred += amounts[i]
		}
		surplus := rapid.Int64Range(0, 1_000_000).Draw(t, "ownerSurplus")
		initial := transferred + surplus
		tokenID := token.TokenID("CONCURRENT-" + rapid.StringMatching(`[A-Z]{1,6}`).Draw(t, "tokenID"))

		repo, err := NewTokenRepository(filepath.Join(tmp, "token.db"))
		if err != nil {
			t.Fatalf("create token repository: %v", err)
		}
		t.Cleanup(func() { _ = repo.Close() })

		owner := propertyTokenKey(0x01)
		recipient := propertyTokenKey(0x02)
		if err := repo.SaveToken(token.NewToken(tokenID, "Concurrent", string(tokenID), token.NewAmount(initial), owner)); err != nil {
			t.Fatalf("save token: %v", err)
		}
		if err := repo.SetAccountBalance(tokenID, owner, token.NewAmount(initial)); err != nil {
			t.Fatalf("set initial balance: %v", err)
		}

		manager := NewTxManager(repo.GetDB())
		errs := make(chan error, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(amount int64) {
				defer wg.Done()
				errs <- manager.WithTransaction(func(tx *sql.Tx) error {
					scoped := repo.WithTx(tx)
					if _, err := scoped.GetToken(tokenID); err != nil {
						return err
					}
					if _, err := scoped.GetAccountBalance(tokenID, owner); err != nil {
						return err
					}
					if _, err := scoped.TrySubtractBalance(tokenID, owner, token.NewAmount(amount)); err != nil {
						return err
					}
					_, err := scoped.TryAddBalance(tokenID, recipient, token.NewAmount(amount))
					return err
				})
			}(amounts[i])
		}
		wg.Wait()
		close(errs)

		for workerErr := range errs {
			if workerErr != nil {
				t.Fatalf("concurrent transfer failed with workers=%d amounts=%v: %v; "+
					"losing the SQLite write lock must wait, not surface SQLITE_BUSY/database is locked",
					workers, amounts, workerErr)
			}
		}

		ownerBalance, err := repo.GetAccountBalance(tokenID, owner)
		if err != nil {
			t.Fatalf("read owner balance: %v", err)
		}
		recipientBalance, err := repo.GetAccountBalance(tokenID, recipient)
		if err != nil {
			t.Fatalf("read recipient balance: %v", err)
		}
		if ownerBalance.Int64() != surplus {
			t.Fatalf("owner balance = %d, want %d (initial %d minus %d transferred)",
				ownerBalance.Int64(), surplus, initial, transferred)
		}
		if recipientBalance.Int64() != transferred {
			t.Fatalf("recipient balance = %d, want %d (the sum of per-worker amounts %v)",
				recipientBalance.Int64(), transferred, amounts)
		}
	})
}
