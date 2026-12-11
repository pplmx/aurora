package token

import (
	"errors"
	"fmt"
	"math"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/events"
	"github.com/pplmx/aurora/internal/infra/blockchain"
)

// publishedEventBus records the audit events the service actually published
// and can simulate an event-store outage. B001 and B063 need to distinguish
// three outcomes of one mutation: rolled back (no publish), committed and
// published (exactly one publish), and committed but the publish failed (one
// state change, zero publishes, a distinct sentinel error).
type publishedEventBus struct {
	published []events.Event
	err       error
}

func (b *publishedEventBus) Publish(event events.Event) error {
	if b.err != nil {
		return b.err
	}
	b.published = append(b.published, event)
	return nil
}

// newAuditPropertyService wires the real TokenService over the in-package mock
// repository and transaction manager. The manager rolls the mock's balances,
// tokens and approvals back when the transaction callback fails, so the
// property observes the same publish-after-commit boundary production uses.
func newAuditPropertyService(repo *mockRepository, bus *publishedEventBus) *TokenService {
	return NewService(repo, newMockTxManagerWithRepo(repo), bus, NewMockEventStore(), newMockReplayProtection(), blockchain.New())
}

// auditKeys are generated per property case. owner and spender sign, recipient
// only receives; the private keys are kept beside the public keys so a failure
// is reproducible from the printed seed.
type auditKeys struct {
	owner, recipient, spender    PublicKey
	ownerPrivate, spenderPrivate PrivateKey
}

func newAuditKeys(t *rapid.T) auditKeys {
	owner, ownerPrivate := generatedTokenKeyPair(t, "owner")
	spender, spenderPrivate := generatedTokenKeyPair(t, "spender")
	return auditKeys{
		owner:          owner,
		recipient:      generatedAddressKey(t, "recipient"),
		spender:        spender,
		ownerPrivate:   ownerPrivate,
		spenderPrivate: spenderPrivate,
	}
}

// seedAuditToken installs the token row and the owner's opening balance
// directly, the way the existing token regression tests set up a known state.
func seedAuditToken(repo *mockRepository, supply int64, keys auditKeys) {
	tok := NewToken("TEST", "Audit property token", "TEST", NewAmount(supply), keys.owner)
	repo.tokens[tok.ID()] = tok
	repo.balances[string(tok.ID())+string(keys.owner)] = NewAmount(supply)
}

func seedAuditAllowance(repo *mockRepository, keys auditKeys, allowance int64) {
	repo.approvals[string("TEST")+string(keys.owner)+string(keys.spender)] =
		NewApproval("TEST", keys.owner, keys.spender, NewAmount(allowance))
}

// auditSnapshot renders every observable the generated mutations can move, so
// a rollback (B001) or a repeated application (B063) changes the string.
func auditSnapshot(repo *mockRepository, keys auditKeys) string {
	supply := int64(0)
	if tok := repo.tokens["TEST"]; tok != nil {
		supply = tok.TotalSupply().Int64()
	}
	balances := make([]int64, 0, 3)
	for _, key := range []PublicKey{keys.owner, keys.recipient, keys.spender} {
		balance, _ := repo.GetAccountBalance("TEST", key)
		balances = append(balances, balance.Int64())
	}
	allowance := int64(0)
	if approval := repo.approvals[string("TEST")+string(keys.owner)+string(keys.spender)]; approval != nil {
		allowance = approval.Amount().Int64()
	}
	return fmt.Sprintf("supply=%d balances=%v allowance=%d", supply, balances, allowance)
}

// TestFailedTokenMutationsPublishNothing covers B001/TASK-082/ISS-074: the
// audit event was published inside the token transaction, so a later failing
// step rolled the balances back but left a phantom event in the (separate)
// event store — history showed money movement that never happened.
//
// The property is the general form of the example regression: for every
// mutator that owns a transaction, a *successful* run publishes exactly one
// event and changes state, while a run that fails inside the transaction
// publishes zero events and leaves every observable unchanged. The failing
// setup is natural rather than a test hook where possible: a mint that would
// overflow the supply and a debit/allowance that exceeds what exists.
func TestFailedTokenMutationsPublishNothing(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		supply := rapid.Int64Range(100, 1_000_000).Draw(t, "supply")
		amount := rapid.Int64Range(1, supply).Draw(t, "amount")
		approval := rapid.Int64Range(amount, amount+1_000_000).Draw(t, "approval")
		keys := newAuditKeys(t)

		type scenario struct {
			name string
			// success seeds a state in which the mutation commits.
			success func(*mockRepository)
			// failure seeds a state in which the mutation fails inside its
			// transaction, after the pre-fix publish point.
			failure func(*mockRepository)
			run     func(*TokenService) error
		}
		scenarios := []scenario{
			{
				name: "mint",
				success: func(repo *mockRepository) {
					seedAuditToken(repo, supply, keys)
				},
				failure: func(repo *mockRepository) {
					// Supply + amount overflows int64, so TryAddToSupply is
					// the step that aborts after the old publish point.
					seedAuditToken(repo, math.MaxInt64-amount+1, keys)
				},
				run: func(service *TokenService) error {
					_, err := service.Mint(&MintRequest{
						TokenID: "TEST", To: keys.recipient, Amount: NewAmount(amount), PrivateKey: keys.ownerPrivate,
					})
					return err
				},
			},
			{
				name: "transfer",
				success: func(repo *mockRepository) {
					seedAuditToken(repo, supply, keys)
				},
				failure: func(repo *mockRepository) {
					// The owner holds nothing: the atomic debit rejects.
					seedAuditToken(repo, supply, keys)
					repo.balances[string("TEST")+string(keys.owner)] = NewAmount(0)
				},
				run: func(service *TokenService) error {
					_, err := service.Transfer(&TransferRequest{
						TokenID: "TEST", From: keys.owner, To: keys.recipient,
						Amount: NewAmount(amount), PrivateKey: keys.ownerPrivate,
					})
					return err
				},
			},
			{
				name: "transferfrom",
				success: func(repo *mockRepository) {
					seedAuditToken(repo, supply, keys)
					seedAuditAllowance(repo, keys, approval)
				},
				failure: func(repo *mockRepository) {
					// No allowance: the atomic deduction rejects.
					seedAuditToken(repo, supply, keys)
					seedAuditAllowance(repo, keys, 0)
				},
				run: func(service *TokenService) error {
					_, err := service.TransferFrom(&TransferFromRequest{
						TokenID: "TEST", Owner: keys.owner, To: keys.recipient,
						Amount: NewAmount(amount), Spender: keys.spender, SpenderKey: keys.spenderPrivate,
					})
					return err
				},
			},
			{
				name: "burn",
				success: func(repo *mockRepository) {
					seedAuditToken(repo, supply, keys)
				},
				failure: func(repo *mockRepository) {
					seedAuditToken(repo, supply, keys)
					repo.balances[string("TEST")+string(keys.owner)] = NewAmount(0)
				},
				run: func(service *TokenService) error {
					_, err := service.Burn(&BurnRequest{
						TokenID: "TEST", From: keys.owner, Amount: NewAmount(amount), PrivateKey: keys.ownerPrivate,
					})
					return err
				},
			},
		}

		for _, sc := range scenarios {
			// Happy path: one committed mutation, exactly one published event.
			repo := NewMockRepository()
			bus := &publishedEventBus{}
			sc.success(repo)
			service := newAuditPropertyService(repo, bus)
			before := auditSnapshot(repo, keys)
			if err := sc.run(service); err != nil {
				t.Fatalf("%s: success run failed: %v", sc.name, err)
			}
			if got := len(bus.published); got != 1 {
				t.Fatalf("%s: committed run published %d events, want exactly 1", sc.name, got)
			}
			if after := auditSnapshot(repo, keys); after == before {
				t.Fatalf("%s: committed run left the state unchanged (%s)", sc.name, after)
			}

			// Rollback path: zero publishes, and no observable moved.
			repo = NewMockRepository()
			bus = &publishedEventBus{}
			sc.failure(repo)
			service = newAuditPropertyService(repo, bus)
			before = auditSnapshot(repo, keys)
			if err := sc.run(service); err == nil {
				t.Fatalf("%s: failure setup unexpectedly committed", sc.name)
			}
			if got := len(bus.published); got != 0 {
				t.Fatalf("%s: rolled-back run published %d phantom event(s), want 0", sc.name, got)
			}
			if after := auditSnapshot(repo, keys); after != before {
				t.Fatalf("%s: rolled-back run changed state: before %s, after %s", sc.name, before, after)
			}
		}
	})
}

// TestAuditPublishFailureKeepsExactlyOneCommittedMutation covers B063/
// TASK-117/ISS-109: a mutation that committed but whose post-commit publish
// failed used to be reported as an ordinary failure. A caller retrying that
// "failure" repeats already-applied money movement. The fix is the
// ErrAuditPublishFailed sentinel: the state must look exactly like the
// successful run (applied once, not rolled back and not applied twice), the
// audit event must not be recorded, and errors.Is must identify the
// committed-but-unaudited outcome so the caller does not retry.
func TestAuditPublishFailureKeepsExactlyOneCommittedMutation(t *testing.T) {
	busErr := errors.New("event store unavailable")

	rapid.Check(t, func(t *rapid.T) {
		supply := rapid.Int64Range(100, 1_000_000).Draw(t, "supply")
		amount := rapid.Int64Range(1, supply).Draw(t, "amount")
		baseAllowance := rapid.Int64Range(amount, amount+1_000_000).Draw(t, "baseAllowance")
		keys := newAuditKeys(t)

		// Each mutator succeeds from this baseline; the two runs differ only
		// in whether the event bus accepts the post-commit publish.
		mutators := []struct {
			name string
			seed func(*mockRepository)
			run  func(*TokenService) error
		}{
			{
				name: "mint",
				seed: func(repo *mockRepository) { seedAuditToken(repo, supply, keys) },
				run: func(service *TokenService) error {
					_, err := service.Mint(&MintRequest{
						TokenID: "TEST", To: keys.recipient, Amount: NewAmount(amount), PrivateKey: keys.ownerPrivate,
					})
					return err
				},
			},
			{
				name: "transfer",
				seed: func(repo *mockRepository) { seedAuditToken(repo, supply, keys) },
				run: func(service *TokenService) error {
					_, err := service.Transfer(&TransferRequest{
						TokenID: "TEST", From: keys.owner, To: keys.recipient,
						Amount: NewAmount(amount), PrivateKey: keys.ownerPrivate,
					})
					return err
				},
			},
			{
				name: "transferfrom",
				seed: func(repo *mockRepository) {
					seedAuditToken(repo, supply, keys)
					seedAuditAllowance(repo, keys, baseAllowance)
				},
				run: func(service *TokenService) error {
					_, err := service.TransferFrom(&TransferFromRequest{
						TokenID: "TEST", Owner: keys.owner, To: keys.recipient,
						Amount: NewAmount(amount), Spender: keys.spender, SpenderKey: keys.spenderPrivate,
					})
					return err
				},
			},
			{
				name: "burn",
				seed: func(repo *mockRepository) { seedAuditToken(repo, supply, keys) },
				run: func(service *TokenService) error {
					_, err := service.Burn(&BurnRequest{
						TokenID: "TEST", From: keys.owner, Amount: NewAmount(amount), PrivateKey: keys.ownerPrivate,
					})
					return err
				},
			},
			{
				name: "approve",
				seed: func(repo *mockRepository) { seedAuditToken(repo, supply, keys) },
				run: func(service *TokenService) error {
					_, err := service.Approve(&ApproveRequest{
						TokenID: "TEST", Owner: keys.owner, Spender: keys.spender,
						Amount: NewAmount(amount), PrivateKey: keys.ownerPrivate,
					})
					return err
				},
			},
			{
				name: "increase allowance",
				seed: func(repo *mockRepository) {
					seedAuditToken(repo, supply, keys)
					seedAuditAllowance(repo, keys, baseAllowance)
				},
				run: func(service *TokenService) error {
					_, err := service.IncreaseAllowance(&AllowanceRequest{
						TokenID: "TEST", Owner: keys.owner, Spender: keys.spender,
						Amount: NewAmount(amount), PrivateKey: keys.ownerPrivate,
					})
					return err
				},
			},
			{
				name: "decrease allowance",
				seed: func(repo *mockRepository) {
					seedAuditToken(repo, supply, keys)
					seedAuditAllowance(repo, keys, baseAllowance)
				},
				run: func(service *TokenService) error {
					_, err := service.DecreaseAllowance(&AllowanceRequest{
						TokenID: "TEST", Owner: keys.owner, Spender: keys.spender,
						Amount: NewAmount(amount), PrivateKey: keys.ownerPrivate,
					})
					return err
				},
			},
		}

		for _, mutator := range mutators {
			// Control: a healthy event store, so this is the one application
			// the failing run must be indistinguishable from.
			controlRepo := NewMockRepository()
			controlBus := &publishedEventBus{}
			mutator.seed(controlRepo)
			control := newAuditPropertyService(controlRepo, controlBus)
			if err := mutator.run(control); err != nil {
				t.Fatalf("%s: control run failed: %v", mutator.name, err)
			}
			if got := len(controlBus.published); got != 1 {
				t.Fatalf("%s: control run published %d events, want exactly 1", mutator.name, got)
			}

			// Post-commit publish outage: same state, distinct sentinel.
			failingRepo := NewMockRepository()
			failingBus := &publishedEventBus{err: busErr}
			mutator.seed(failingRepo)
			failing := newAuditPropertyService(failingRepo, failingBus)
			err := mutator.run(failing)
			if !errors.Is(err, ErrAuditPublishFailed) {
				t.Fatalf("%s: error after a post-commit publish outage = %v, want ErrAuditPublishFailed", mutator.name, err)
			}
			if got := len(failingBus.published); got != 0 {
				t.Fatalf("%s: failed publish recorded %d event(s), want 0", mutator.name, got)
			}
			if want, got := auditSnapshot(controlRepo, keys), auditSnapshot(failingRepo, keys); got != want {
				t.Fatalf("%s: committed state after a publish outage = %s, want the single-application state %s", mutator.name, got, want)
			}
		}
	})
}
