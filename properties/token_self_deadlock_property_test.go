package properties

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/app/container"
	"github.com/pplmx/aurora/internal/domain/token"
)

// concurrentMutationTimeout bounds one generated concurrency case. The SQLite
// busy timeout is 5s, so a genuine self-deadlock surfaces as a failed
// mutation well before this backstop; the backstop only turns a hard hang into
// a test failure instead of a stuck suite.
const concurrentMutationTimeout = 20 * time.Second

type mutationPlan struct {
	grant        int64
	spend        int64
	mint         int64
	burn         int64
	useAllowance bool
	doMint       bool
	doBurn       bool
}

func (p mutationPlan) credit() int64 {
	credit := p.grant
	if p.useAllowance {
		credit += p.spend
	}
	if p.doMint {
		credit += p.mint
	}
	return credit
}

// TestConcurrentTokenMutationsNeverSelfDeadlock is the generated form of the
// B003 defect: with the API-server wiring the token repository, the audit store
// and the replay-protection store all open aurora.db, so a transaction that
// writes its nonce a second time from inside the BEGIN IMMEDIATE token
// transaction waits on a second connection while that connection waits on the
// transaction's own write lock. The bug was a self-deadlock that surfaced as a
// spurious SQLITE_BUSY/lock error, not as an incorrect balance.
//
// The property generates the pool size (2..16 concurrent workers), each
// worker's transfer amount, whether that worker also spends an allowance,
// mints and/or burns, and the matching amounts and token supply. Amounts are
// chosen so every generated operation is semantically valid: workers only
// touch their own balance and the owner is pre-funded for every grant and
// spend. Every operation must therefore succeed within the timeout, and the
// final balances, supply and allowances must match the closed-form model. A
// pre-fix implementation fails on the first transfer/transferFrom wait,
// whatever the generated mix is - the reason this is a property and not a
// re-run of the fixed 16-worker example.
func TestConcurrentTokenMutationsNeverSelfDeadlock(t *testing.T) {
	h := newHarness(t)
	var symbols atomic.Uint64

	rapid.Check(t, func(t *rapid.T) {
		workers := rapid.IntRange(2, 16).Draw(t, "workers")
		owner := actorFromSeed(rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "ownerSeed"))
		actors := make([]tokenActor, workers)
		plans := make([]mutationPlan, workers)
		for i := range workers {
			actors[i] = actorFromSeed(rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t,
				fmt.Sprintf("workerSeed%d", i)))
			plan := mutationPlan{
				grant: rapid.Int64Range(1, 50).Draw(t, fmt.Sprintf("grant%d", i)),
				spend: rapid.Int64Range(1, 50).Draw(t, fmt.Sprintf("spend%d", i)),
				mint:  rapid.Int64Range(0, 50).Draw(t, fmt.Sprintf("mint%d", i)),
				// Each extra mutation kind appears for roughly a third of the
				// workers, so a case mixes plain transfers with allowance,
				// mint and burn traffic without paying for every kind in every
				// worker. All workers still take the core transfer path that
				// the deadlock hits.
				useAllowance: rapid.IntRange(0, 2).Draw(t, fmt.Sprintf("allowance%d", i)) == 0,
				doMint:       rapid.IntRange(0, 2).Draw(t, fmt.Sprintf("doMint%d", i)) == 0,
				doBurn:       rapid.IntRange(0, 2).Draw(t, fmt.Sprintf("doBurn%d", i)) == 0,
			}
			// The burn happens after this worker's own grant/spend/mint have
			// committed, so its ceiling is the balance it will hold then.
			if plan.doBurn {
				plan.burn = rapid.Int64Range(0, plan.credit()).Draw(t, fmt.Sprintf("burn%d", i))
			}
			plans[i] = plan
		}
		spare := rapid.Int64Range(0, 1000).Draw(t, "spareSupply")

		supplied := spare
		for _, plan := range plans {
			supplied += plan.grant
			if plan.useAllowance {
				supplied += plan.spend
			}
		}

		symbol := fmt.Sprintf("DL%06d", symbols.Add(1))
		tokenID := token.TokenID(symbol)
		if _, err := h.TokenService.CreateToken(&token.CreateTokenRequest{
			Name: "Deadlock property", Symbol: symbol,
			TotalSupply: token.NewAmount(supplied), Owner: owner.public,
		}); err != nil {
			t.Fatalf("create token: %v", err)
		}

		start := make(chan struct{})
		results := make(chan error, workers)
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				results <- runMutationPlan(h, tokenID, owner, actors[i], plans[i])
			}(i)
		}
		close(start)

		// Wait for every worker, so a failing case never leaves a goroutine
		// writing into a container the test is about to close. The first error
		// is reported only after the pool drained.
		var firstErr error
		deadline := time.After(concurrentMutationTimeout)
		for range workers {
			select {
			case err := <-results:
				if err != nil && firstErr == nil {
					firstErr = err
				}
			case <-deadline:
				t.Fatalf("%d concurrent workers did not finish within %s; "+
					"the BEGIN IMMEDIATE token transaction is waiting on a second "+
					"connection that is waiting on the same write lock",
					workers, concurrentMutationTimeout)
			}
		}
		wg.Wait()
		if firstErr != nil {
			t.Fatalf("generated concurrent mutation failed: %v; a transfer or "+
				"transferFrom that re-writes its replay nonce inside the BEGIN "+
				"IMMEDIATE transaction self-deadlocks over the shared SQLite file", firstErr)
		}

		// Closed-form state: every granted/spent unit moved from the owner to a
		// worker, each mint added supply, each burn destroyed a worker's own
		// units.
		var totalMint, totalBurn int64
		for _, plan := range plans {
			if plan.doMint {
				totalMint += plan.mint
			}
			if plan.doBurn {
				totalBurn += plan.burn
			}
		}
		wantSupply := supplied + totalMint - totalBurn
		info, err := h.TokenService.GetTokenInfo(tokenID)
		if err != nil {
			t.Fatalf("token info: %v", err)
		}
		if got := info.TotalSupply().Int64(); got != wantSupply {
			t.Fatalf("total supply = %d, want %d", got, wantSupply)
		}

		ownerBalance, err := h.TokenService.GetBalance(tokenID, owner.public)
		if err != nil {
			t.Fatalf("owner balance: %v", err)
		}
		if got := ownerBalance.Int64(); got != spare {
			t.Fatalf("owner balance = %d, want the reserved spare %d", got, spare)
		}

		var sumBalances int64
		for i := range workers {
			balance, err := h.TokenService.GetBalance(tokenID, actors[i].public)
			if err != nil {
				t.Fatalf("worker %d balance: %v", i, err)
			}
			want := plans[i].credit()
			if plans[i].doBurn {
				want -= plans[i].burn
			}
			if got := balance.Int64(); got != want {
				t.Fatalf("worker %d balance = %d, want %d", i, got, want)
			}
			sumBalances += balance.Int64()
			allowance, err := h.TokenService.GetAllowance(tokenID, owner.public, actors[i].public)
			if err != nil {
				t.Fatalf("worker %d allowance: %v", i, err)
			}
			if got := allowance.Int64(); got != 0 {
				t.Fatalf("worker %d leftover allowance = %d, want 0", i, got)
			}
		}
		if info.TotalSupply().Int64() != sumBalances+ownerBalance.Int64() {
			t.Fatalf("supply = %d but balances sum to %d",
				info.TotalSupply().Int64(), sumBalances+ownerBalance.Int64())
		}
	})
}

// runMutationPlan executes one worker's fixed sequence. The sequence is
// ordered so each operation can only fail for a real service defect: the owner
// approves before the spender spends, and the worker's mint/burn amounts fit
// the balance the earlier steps in this same goroutine already committed.
func runMutationPlan(h *container.Container, tokenID token.TokenID, owner, worker tokenActor, plan mutationPlan) error {
	if plan.useAllowance {
		if _, err := h.TokenService.Approve(&token.ApproveRequest{
			TokenID: tokenID, Owner: owner.public, Spender: worker.public,
			Amount: token.NewAmount(plan.spend), PrivateKey: owner.private,
		}); err != nil {
			return fmt.Errorf("approve: %w", err)
		}
		if _, err := h.TokenService.TransferFrom(&token.TransferFromRequest{
			TokenID: tokenID, Owner: owner.public, To: worker.public,
			Amount: token.NewAmount(plan.spend), Spender: worker.public, SpenderKey: worker.private,
		}); err != nil {
			return fmt.Errorf("transferFrom: %w", err)
		}
	}
	if _, err := h.TokenService.Transfer(&token.TransferRequest{
		TokenID: tokenID, From: owner.public, To: worker.public,
		Amount: token.NewAmount(plan.grant), PrivateKey: owner.private,
	}); err != nil {
		return fmt.Errorf("transfer: %w", err)
	}
	if plan.doMint && plan.mint > 0 {
		if _, err := h.TokenService.Mint(&token.MintRequest{
			TokenID: tokenID, To: worker.public,
			Amount: token.NewAmount(plan.mint), PrivateKey: owner.private,
		}); err != nil {
			return fmt.Errorf("mint: %w", err)
		}
	}
	if plan.doBurn && plan.burn > 0 {
		if _, err := h.TokenService.Burn(&token.BurnRequest{
			TokenID: tokenID, From: worker.public,
			Amount: token.NewAmount(plan.burn), PrivateKey: worker.private,
		}); err != nil {
			return fmt.Errorf("burn: %w", err)
		}
	}
	return nil
}
