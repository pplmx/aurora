package properties

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/app/container"
	"github.com/pplmx/aurora/internal/domain/token"
)

type tokenActor struct {
	public  token.PublicKey
	private token.PrivateKey
}

// actorFromSeed derives one deterministic Ed25519 identity from generated seed
// bytes, so a failing property case can be replayed from its printed seed.
func actorFromSeed(seed []byte) tokenActor {
	private := ed25519.NewKeyFromSeed(seed)
	public := private.Public().(ed25519.PublicKey)
	return tokenActor{public: token.PublicKey(public), private: token.PrivateKey(private)}
}

func actorKey(pub token.PublicKey) string { return string(pub) }

func allowanceKey(owner, spender token.PublicKey) string {
	return string(owner) + "|" + string(spender)
}

// tokenModel is the property test's expected state: it changes only when the
// service reports success, so any drift on a failed call is a lost atomicity or
// a partial write.
type tokenModel struct {
	balances  map[string]int64
	allowance map[string]int64
	supply    int64
}

func (m *tokenModel) clone() *tokenModel {
	out := &tokenModel{
		balances:  make(map[string]int64, len(m.balances)),
		allowance: make(map[string]int64, len(m.allowance)),
		supply:    m.supply,
	}
	for k, v := range m.balances {
		out.balances[k] = v
	}
	for k, v := range m.allowance {
		out.allowance[k] = v
	}
	return out
}

func (m *tokenModel) sumBalances() int64 {
	var sum int64
	for _, v := range m.balances {
		sum += v
	}
	return sum
}

// assertTokenState reads the whole observable state back through the service
// and compares it with the model.
func assertTokenState(t *rapid.T, h *container.Container, tokenID token.TokenID, actors []tokenActor, m *tokenModel, when string) {
	t.Helper()
	for _, a := range actors {
		balance, err := h.TokenService.GetBalance(tokenID, a.public)
		if err != nil {
			t.Fatalf("%s: balance of %p: %v", when, a.public[:2], err)
		}
		want := m.balances[actorKey(a.public)]
		if got := balance.Int64(); got != want {
			t.Fatalf("%s: balance %x = %d, want %d", when, a.public[:2], got, want)
		}
	}
	for _, owner := range actors {
		for _, spender := range actors {
			allowance, err := h.TokenService.GetAllowance(tokenID, owner.public, spender.public)
			if err != nil {
				t.Fatalf("%s: allowance: %v", when, err)
			}
			want := m.allowance[allowanceKey(owner.public, spender.public)]
			if got := allowance.Int64(); got != want {
				t.Fatalf("%s: allowance %x -> %x = %d, want %d",
					when, owner.public[:2], spender.public[:2], got, want)
			}
		}
	}
	info, err := h.TokenService.GetTokenInfo(tokenID)
	if err != nil {
		t.Fatalf("%s: token info: %v", when, err)
	}
	if got := info.TotalSupply().Int64(); got != m.supply {
		t.Fatalf("%s: total supply = %d, want %d", when, got, m.supply)
	}
	if got := m.sumBalances(); got != m.supply {
		t.Fatalf("%s: sum of modelled balances = %d, want supply %d", when, got, m.supply)
	}
}

// TestTokenOperationsPreserveSupplyAndBalances is the conservation property the
// ledger contract needs: creating, minting, burning, transferring and spending
// an allowance can never create or destroy units, and a rejected operation
// leaves every balance, allowance and the total supply untouched.
func TestTokenOperationsPreserveSupplyAndBalances(t *testing.T) {
	h := newHarness(t)
	var symbols atomic.Uint64

	rapid.Check(t, func(t *rapid.T) {
		seeds := [3][]byte{
			rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "seed0"),
			rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "seed1"),
			rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "seed2"),
		}
		actors := []tokenActor{
			actorFromSeed(seeds[0]),
			actorFromSeed(seeds[1]),
			actorFromSeed(seeds[2]),
		}
		initial := rapid.Int64Range(1, 1_000_000).Draw(t, "initialSupply")
		symbol := fmt.Sprintf("P%06d", symbols.Add(1))
		tokenID := token.TokenID(symbol)

		if _, err := h.TokenService.CreateToken(&token.CreateTokenRequest{
			Name:        "Property token",
			Symbol:      symbol,
			TotalSupply: token.NewAmount(initial),
			Owner:       actors[0].public,
		}); err != nil {
			t.Fatalf("create token: %v", err)
		}

		model := &tokenModel{
			balances:  make(map[string]int64, len(actors)),
			allowance: make(map[string]int64, len(actors)*len(actors)),
			supply:    initial,
		}
		for _, a := range actors {
			model.balances[actorKey(a.public)] = 0
		}
		model.balances[actorKey(actors[0].public)] = initial

		steps := rapid.IntRange(4, 20).Draw(t, "steps")
		for i := 0; i < steps; i++ {
			before := model.clone()
			// A rejected call must leave the state at stateOnError. The
			// approve-then-spend case moves the expectation after a successful
			// approve, because that half legitimately changed the allowance.
			stateOnError := before
			op := rapid.IntRange(0, 3).Draw(t, fmt.Sprintf("op%d", i))

			var err error
			switch op {
			case 0: // mint by the owner
				to := actors[rapid.IntRange(0, len(actors)-1).Draw(t, fmt.Sprintf("mintTo%d", i))]
				amount := rapid.Int64Range(1, 1000).Draw(t, fmt.Sprintf("mintAmount%d", i))
				_, err = h.TokenService.Mint(&token.MintRequest{
					TokenID: tokenID, To: to.public,
					Amount: token.NewAmount(amount), PrivateKey: actors[0].private,
				})
				if err == nil {
					model.supply += amount
					model.balances[actorKey(to.public)] += amount
				}
			case 1: // transfer between actors
				fromIdx := rapid.IntRange(0, len(actors)-1).Draw(t, fmt.Sprintf("from%d", i))
				toIdx := rapid.IntRange(0, len(actors)-1).Draw(t, fmt.Sprintf("to%d", i))
				from, to := actors[fromIdx], actors[toIdx]
				maxAmount := model.balances[actorKey(from.public)] + 10
				if maxAmount < 1 {
					maxAmount = 1
				}
				amount := rapid.Int64Range(1, maxAmount).Draw(t, fmt.Sprintf("amount%d", i))
				_, err = h.TokenService.Transfer(&token.TransferRequest{
					TokenID: tokenID, From: from.public, To: to.public,
					Amount: token.NewAmount(amount), PrivateKey: from.private,
				})
				if err == nil {
					model.balances[actorKey(from.public)] -= amount
					model.balances[actorKey(to.public)] += amount
				}
			case 2: // burn
				fromIdx := rapid.IntRange(0, len(actors)-1).Draw(t, fmt.Sprintf("burnFrom%d", i))
				from := actors[fromIdx]
				maxAmount := model.balances[actorKey(from.public)] + 10
				if maxAmount < 1 {
					maxAmount = 1
				}
				amount := rapid.Int64Range(1, maxAmount).Draw(t, fmt.Sprintf("burnAmount%d", i))
				_, err = h.TokenService.Burn(&token.BurnRequest{
					TokenID: tokenID, From: from.public,
					Amount: token.NewAmount(amount), PrivateKey: from.private,
				})
				if err == nil {
					model.balances[actorKey(from.public)] -= amount
					model.supply -= amount
				}
			case 3: // approve then spend the allowance
				owner := actors[rapid.IntRange(0, len(actors)-1).Draw(t, fmt.Sprintf("approveOwner%d", i))]
				spender := actors[rapid.IntRange(0, len(actors)-1).Draw(t, fmt.Sprintf("approveSpender%d", i))]
				approved := rapid.Int64Range(1, 500).Draw(t, fmt.Sprintf("approveAmount%d", i))
				if _, approveErr := h.TokenService.Approve(&token.ApproveRequest{
					TokenID: tokenID, Owner: owner.public, Spender: spender.public,
					Amount: token.NewAmount(approved), PrivateKey: owner.private,
				}); approveErr != nil {
					err = approveErr
					break
				}
				model.allowance[allowanceKey(owner.public, spender.public)] = approved
				stateOnError = model.clone()
				maxSpend := approved + 10
				spent := rapid.Int64Range(1, maxSpend).Draw(t, fmt.Sprintf("spendAmount%d", i))
				to := actors[rapid.IntRange(0, len(actors)-1).Draw(t, fmt.Sprintf("spendTo%d", i))]
				_, err = h.TokenService.TransferFrom(&token.TransferFromRequest{
					TokenID: tokenID, Owner: owner.public, To: to.public,
					Amount: token.NewAmount(spent), Spender: spender.public, SpenderKey: spender.private,
				})
				if err == nil {
					model.allowance[allowanceKey(owner.public, spender.public)] -= spent
					model.balances[actorKey(owner.public)] -= spent
					model.balances[actorKey(to.public)] += spent
				}
			}

			if err != nil {
				// A rejected operation must not have moved any money.
				assertTokenState(t, h, tokenID, actors, stateOnError, fmt.Sprintf("step %d rejected", i))
				continue
			}
			assertTokenState(t, h, tokenID, actors, model, fmt.Sprintf("step %d", i))
		}
	})
}

// TestTokenAllowanceAdjustmentsSaturate covers the signed-delta allowance
// operations: increase saturates at MaxInt64, decrease saturates at zero, and a
// rejected adjustment leaves the stored allowance unchanged. The stored value
// is a permission ceiling, so under-approval is a correctness bug while
// saturation is documented behaviour (ISS-… allowance clamp).
func TestTokenAllowanceAdjustmentsSaturate(t *testing.T) {
	h := newHarness(t)
	var symbols atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		owner := actorFromSeed(rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "ownerSeed"))
		spender := actorFromSeed(rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "spenderSeed"))
		initial := rapid.Int64Range(1, 1_000_000).Draw(t, "initial")
		symbol := fmt.Sprintf("A%06d", symbols.Add(1))
		tokenID := token.TokenID(symbol)
		if _, err := h.TokenService.CreateToken(&token.CreateTokenRequest{
			Name: "Allowance", Symbol: symbol, TotalSupply: token.NewAmount(initial), Owner: owner.public,
		}); err != nil {
			t.Fatalf("create token: %v", err)
		}
		want := int64(0)
		steps := rapid.IntRange(1, 12).Draw(t, "steps")
		for i := 0; i < steps; i++ {
			amount := rapid.Int64Range(1, 1_000_000_000).Draw(t, fmt.Sprintf("amount%d", i))
			increase := rapid.Bool().Draw(t, fmt.Sprintf("increase%d", i))
			req := &token.AllowanceRequest{
				TokenID: tokenID, Owner: owner.public, Spender: spender.public,
				Amount: token.NewAmount(amount), PrivateKey: owner.private,
			}
			var err error
			if increase {
				_, err = h.TokenService.IncreaseAllowance(req)
				if err == nil {
					want += amount
					if want < 0 { // int64 overflow: the service must saturate there
						want = int64(^uint64(0) >> 1)
					}
				}
			} else {
				_, err = h.TokenService.DecreaseAllowance(req)
				if err == nil {
					want -= amount
					if want < 0 {
						want = 0
					}
				}
			}
			if err != nil {
				t.Fatalf("step %d adjustment: %v", i, err)
			}
			got, err := h.TokenService.GetAllowance(tokenID, owner.public, spender.public)
			if err != nil {
				t.Fatalf("read allowance: %v", err)
			}
			if got.Int64() != want {
				t.Fatalf("step %d allowance = %d, want %d", i, got.Int64(), want)
			}
		}
	})
}

// TestTokenCreateIsWriteOnce covers ISS-067: a second create for the same
// symbol must be refused instead of silently replacing the token row and the
// original owner's balance.
func TestTokenCreateIsWriteOnce(t *testing.T) {
	h := newHarness(t)
	var symbols atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		owner := actorFromSeed(rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "ownerSeed"))
		other := actorFromSeed(rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "otherSeed"))
		supply := rapid.Int64Range(1, 1_000_000).Draw(t, "supply")
		symbol := fmt.Sprintf("W%06d", symbols.Add(1))
		req := &token.CreateTokenRequest{Name: "Once", Symbol: symbol, TotalSupply: token.NewAmount(supply), Owner: owner.public}
		if _, err := h.TokenService.CreateToken(req); err != nil {
			t.Fatalf("first create: %v", err)
		}
		req.Owner = other.public
		if _, err := h.TokenService.CreateToken(req); !errors.Is(err, token.ErrTokenExists) {
			t.Fatalf("second create error = %v, want ErrTokenExists", err)
		}
		info, err := h.TokenService.GetTokenInfo(token.TokenID(symbol))
		if err != nil {
			t.Fatalf("info: %v", err)
		}
		if string(info.Owner()) != string(owner.public) {
			t.Fatal("the rejected create replaced the token owner")
		}
		balance, err := h.TokenService.GetBalance(token.TokenID(symbol), owner.public)
		if err != nil {
			t.Fatalf("owner balance: %v", err)
		}
		if balance.Int64() != supply {
			t.Fatalf("owner balance = %d, want %d", balance.Int64(), supply)
		}
	})
}

// TestConcurrentSpendsCannotOverdraw covers the TOCTOU class the atomic debit
// primitives exist for: two transfers of 60 from a balance of 100 race, exactly
// one succeeds, and the ledger still balances (owner 40, one recipient 60).
func TestConcurrentSpendsCannotOverdraw(t *testing.T) {
	h := newHarness(t)
	owner := actorFromSeed([]byte("0123456789abcdef0123456789abcdef"))
	alice := actorFromSeed([]byte("abcdef0123456789abcdef0123456789"))
	bob := actorFromSeed([]byte("fedcba9876543210fedcba9876543210"))
	tokenID := token.TokenID("RACE")
	if _, err := h.TokenService.CreateToken(&token.CreateTokenRequest{
		Name: "Race", Symbol: "RACE", TotalSupply: token.NewAmount(100), Owner: owner.public,
	}); err != nil {
		t.Fatalf("create token: %v", err)
	}

	type result struct {
		to  string
		err error
	}
	results := make(chan result, 8)
	for i := 0; i < 4; i++ {
		go func() {
			_, err := h.TokenService.Transfer(&token.TransferRequest{
				TokenID: tokenID, From: owner.public, To: alice.public,
				Amount: token.NewAmount(60), PrivateKey: owner.private,
			})
			results <- result{to: "alice", err: err}
		}()
		go func() {
			_, err := h.TokenService.Transfer(&token.TransferRequest{
				TokenID: tokenID, From: owner.public, To: bob.public,
				Amount: token.NewAmount(60), PrivateKey: owner.private,
			})
			results <- result{to: "bob", err: err}
		}()
	}
	successes := map[string]int{}
	for i := 0; i < 8; i++ {
		res := <-results
		if res.err == nil {
			successes[res.to]++
		}
	}
	if len(successes) != 1 || successes["alice"]+successes["bob"] != 1 {
		t.Fatalf("concurrent spends produced %v successes, want exactly one", successes)
	}
	ownerBalance, err := h.TokenService.GetBalance(tokenID, owner.public)
	if err != nil {
		t.Fatalf("owner balance: %v", err)
	}
	if ownerBalance.Int64() != 40 {
		t.Fatalf("owner balance = %d, want 40", ownerBalance.Int64())
	}
	aliceBalance, _ := h.TokenService.GetBalance(tokenID, alice.public)
	bobBalance, _ := h.TokenService.GetBalance(tokenID, bob.public)
	if aliceBalance.Int64()+bobBalance.Int64() != 60 {
		t.Fatalf("recipients hold %d+%d, want 60 total", aliceBalance.Int64(), bobBalance.Int64())
	}
	info, err := h.TokenService.GetTokenInfo(tokenID)
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	if info.TotalSupply().Int64() != 100 {
		t.Fatalf("supply = %d, want 100", info.TotalSupply().Int64())
	}
}

// TestConcurrentTokenCreatesHaveOneWinner covers ISS-067/TASK-075: two creates
// for the same symbol must not both succeed and silently replace the first
// owner's token and balance.
func TestConcurrentTokenCreatesHaveOneWinner(t *testing.T) {
	h := newHarness(t)
	owners := []tokenActor{
		actorFromSeed([]byte("00000000000000000000000000000001")),
		actorFromSeed([]byte("00000000000000000000000000000002")),
		actorFromSeed([]byte("00000000000000000000000000000003")),
		actorFromSeed([]byte("00000000000000000000000000000004")),
	}
	symbol := "ONCE-RACE"
	type attempt struct {
		owner  tokenActor
		supply int64
		err    error
	}
	results := make(chan attempt, len(owners))
	for i, owner := range owners {
		supply := int64(100 + i)
		go func(owner tokenActor, supply int64) {
			_, err := h.TokenService.CreateToken(&token.CreateTokenRequest{
				Name: "Once", Symbol: symbol, TotalSupply: token.NewAmount(supply), Owner: owner.public,
			})
			results <- attempt{owner: owner, supply: supply, err: err}
		}(owner, supply)
	}
	var winner *attempt
	for range owners {
		res := <-results
		if res.err == nil {
			if winner != nil {
				t.Fatal("more than one concurrent create succeeded")
			}
			copied := res
			winner = &copied
		} else if !errors.Is(res.err, token.ErrTokenExists) {
			t.Fatalf("unexpected create error: %v", res.err)
		}
	}
	if winner == nil {
		t.Fatal("no concurrent create succeeded")
	}
	info, err := h.TokenService.GetTokenInfo(token.TokenID(symbol))
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	if string(info.Owner()) != string(winner.owner.public) {
		t.Fatal("stored token owner is not the winning create")
	}
	if info.TotalSupply().Int64() != winner.supply {
		t.Fatalf("stored supply = %d, want winning %d", info.TotalSupply().Int64(), winner.supply)
	}
	for _, owner := range owners {
		balance, err := h.TokenService.GetBalance(token.TokenID(symbol), owner.public)
		if err != nil {
			t.Fatalf("balance: %v", err)
		}
		want := int64(0)
		if string(owner.public) == string(winner.owner.public) {
			want = winner.supply
		}
		if balance.Int64() != want {
			t.Fatalf("owner %x balance = %d, want %d", owner.public[:2], balance.Int64(), want)
		}
	}
}

// TestConcurrentTokenTransfersDoNotSelfDeadlock is the B003/B004/B011 class
// regression: many successful transfers over one token must all commit within
// the busy timeout. An implementation that wrote the replay nonce a second
// time inside the token transaction could self-deadlock on the second
// connection and fail as a spurious busy/lock error.
func TestConcurrentTokenTransfersDoNotSelfDeadlock(t *testing.T) {
	h := newHarness(t)
	owner := actorFromSeed([]byte("0123456789abcdef0123456789abcdef"))
	recipient := actorFromSeed([]byte("abcdef0123456789abcdef0123456789"))
	tokenID := token.TokenID("CONCURRENT")
	if _, err := h.TokenService.CreateToken(&token.CreateTokenRequest{
		Name: "Concurrent", Symbol: "CONCURRENT", TotalSupply: token.NewAmount(1000), Owner: owner.public,
	}); err != nil {
		t.Fatalf("create token: %v", err)
	}

	const transfers = 16
	done := make(chan error, transfers)
	for i := 0; i < transfers; i++ {
		go func() {
			_, err := h.TokenService.Transfer(&token.TransferRequest{
				TokenID: tokenID, From: owner.public, To: recipient.public,
				Amount: token.NewAmount(1), PrivateKey: owner.private,
			})
			done <- err
		}()
	}
	deadline := time.After(10 * time.Second)
	for i := 0; i < transfers; i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("concurrent transfer %d: %v", i, err)
			}
		case <-deadline:
			t.Fatal("concurrent transfers did not finish within 10s: possible lock self-deadlock")
		}
	}
	ownerBalance, err := h.TokenService.GetBalance(tokenID, owner.public)
	if err != nil {
		t.Fatalf("owner balance: %v", err)
	}
	recipientBalance, err := h.TokenService.GetBalance(tokenID, recipient.public)
	if err != nil {
		t.Fatalf("recipient balance: %v", err)
	}
	if ownerBalance.Int64() != 1000-transfers || recipientBalance.Int64() != transfers {
		t.Fatalf("balances = owner %d / recipient %d, want %d / %d",
			ownerBalance.Int64(), recipientBalance.Int64(), 1000-transfers, transfers)
	}
}
