package token

import (
	"errors"
	"strings"
	"testing"

	"github.com/pplmx/aurora/internal/domain/events"
	"github.com/pplmx/aurora/internal/infra/blockchain"
)

// newCreateAuditService wires the in-package mock repository (with rollback)
// to a bus that only implements the base EventBus port, so CreateToken takes
// the non-recording fallback path. The default SQLite/container wiring is
// covered by internal/app/container; these tests pin the fallback contract the
// domain kept after R17.
func newCreateAuditService(repo *mockRepository, bus EventBus) *TokenService {
	return NewService(repo, newMockTxManagerWithRepo(repo), bus, NewMockEventStore(), newMockReplayProtection(), blockchain.New())
}

func createAuditRequest(symbol string) *CreateTokenRequest {
	return &CreateTokenRequest{
		Name:        "Create Audit Token",
		Symbol:      symbol,
		TotalSupply: NewAmount(1000),
		Owner:       pubKey(1),
	}
}

// TestCreateToken_FallbackPublishesOneCreateEvent covers the non-transactional
// branch: with a bus that cannot record inside the transaction, the create
// still publishes exactly one token.create event after the transaction
// commits, and the event describes the persisted token.
func TestCreateToken_FallbackPublishesOneCreateEvent(t *testing.T) {
	repo := NewMockRepository()
	bus := &publishedEventBus{}
	service := newCreateAuditService(repo, bus)

	req := createAuditRequest("CREATE")
	tok, err := service.CreateToken(req)
	if err != nil {
		t.Fatalf("CreateToken failed: %v", err)
	}

	if len(bus.published) != 1 {
		t.Fatalf("CreateToken published %d events, want exactly 1", len(bus.published))
	}
	event, ok := bus.published[0].(*TokenCreatedEvent)
	if !ok {
		t.Fatalf("published event = %T, want *TokenCreatedEvent", bus.published[0])
	}
	if event.TokenID() != tok.ID() {
		t.Errorf("event.TokenID() = %s, want the created token's id %s", event.TokenID(), tok.ID())
	}
	if event.AggregateID() != string(tok.ID()) {
		t.Errorf("event.AggregateID() = %s, want %s", event.AggregateID(), tok.ID())
	}
	if event.EventType() != "token.create" {
		t.Errorf("event.EventType() = %s, want token.create", event.EventType())
	}
	if event.Name() != req.Name || event.Symbol() != req.Symbol {
		t.Errorf("event name/symbol = %q/%q, want %q/%q", event.Name(), event.Symbol(), req.Name, req.Symbol)
	}
	if got := event.TotalSupply().String(); got != req.TotalSupply.String() {
		t.Errorf("event total supply = %s, want %s", got, req.TotalSupply.String())
	}
	if event.Decimals() != defaultDecimals {
		t.Errorf("event decimals = %d, want %d", event.Decimals(), defaultDecimals)
	}

	// The event describes a committed token: the row and owner balance exist.
	stored, err := repo.GetToken(tok.ID())
	if err != nil || stored == nil {
		t.Fatalf("created token not persisted: token=%v err=%v", stored, err)
	}
	balance, err := repo.GetAccountBalance(tok.ID(), req.Owner)
	if err != nil {
		t.Fatalf("GetAccountBalance failed: %v", err)
	}
	if balance.String() != req.TotalSupply.String() {
		t.Errorf("owner balance = %s, want %s", balance.String(), req.TotalSupply.String())
	}
}

// TestCreateToken_FallbackPublishFailureReturnsSentinel pins the pre-R17
// fallback contract: the token transaction already committed when the publish
// fails, so the caller gets ErrAuditPublishFailed and must not retry, while
// the token and its opening balance stay exactly as committed.
func TestCreateToken_FallbackPublishFailureReturnsSentinel(t *testing.T) {
	repo := NewMockRepository()
	publishErr := errors.New("event store unavailable")
	bus := &publishedEventBus{err: publishErr}
	service := newCreateAuditService(repo, bus)

	req := createAuditRequest("PUBFAIL")
	tok, err := service.CreateToken(req)
	if tok != nil {
		t.Errorf("CreateToken returned a token on the fallback sentinel path: %+v", tok)
	}
	if !errors.Is(err, ErrAuditPublishFailed) {
		t.Fatalf("CreateToken error = %v, want ErrAuditPublishFailed", err)
	}
	// errdetail.Wrap keeps the detail printable but out of the error chain, so
	// the operator sees the cause while callers only branch on the sentinel.
	if !strings.Contains(err.Error(), publishErr.Error()) {
		t.Errorf("sentinel detail = %q, want it to mention %q", err.Error(), publishErr.Error())
	}
	if len(bus.published) != 0 {
		t.Errorf("a failed publish must not record an event, got %d", len(bus.published))
	}

	stored, getErr := repo.GetToken(TokenID("PUBFAIL"))
	if getErr != nil || stored == nil {
		t.Fatalf("the create committed before the publish: token=%v err=%v", stored, getErr)
	}
	balance, getErr := repo.GetAccountBalance(TokenID("PUBFAIL"), req.Owner)
	if getErr != nil {
		t.Fatalf("GetAccountBalance failed: %v", getErr)
	}
	if balance.String() != "1000" {
		t.Errorf("committed owner balance = %s, want 1000", balance.String())
	}
}

// TestCreateToken_DuplicatePublishesNoSecondEvent keeps the ErrTokenExists
// pre-check from producing a phantom audit event or overwriting the first
// token's metadata and opening balance.
func TestCreateToken_DuplicatePublishesNoSecondEvent(t *testing.T) {
	repo := NewMockRepository()
	bus := &publishedEventBus{}
	service := newCreateAuditService(repo, bus)

	first := &CreateTokenRequest{
		Name: "First Token", Symbol: "DUPAUDIT", TotalSupply: NewAmount(1000), Owner: pubKey(1),
	}
	if _, err := service.CreateToken(first); err != nil {
		t.Fatalf("first CreateToken failed: %v", err)
	}
	if len(bus.published) != 1 {
		t.Fatalf("first create published %d events, want 1", len(bus.published))
	}

	_, err := service.CreateToken(&CreateTokenRequest{
		Name: "Second Token", Symbol: "DUPAUDIT", TotalSupply: NewAmount(5000), Owner: pubKey(2),
	})
	if !errors.Is(err, ErrTokenExists) {
		t.Fatalf("duplicate CreateToken error = %v, want ErrTokenExists", err)
	}
	if len(bus.published) != 1 {
		t.Errorf("duplicate create published a phantom event: %d total", len(bus.published))
	}

	stored, err := repo.GetToken("DUPAUDIT")
	if err != nil || stored == nil {
		t.Fatalf("first token missing: token=%v err=%v", stored, err)
	}
	if stored.Name() != "First Token" || stored.TotalSupply().String() != "1000" {
		t.Errorf("duplicate create overwrote the first token: name=%q supply=%s",
			stored.Name(), stored.TotalSupply().String())
	}
	balance, err := repo.GetAccountBalance("DUPAUDIT", pubKey(1))
	if err != nil {
		t.Fatalf("GetAccountBalance failed: %v", err)
	}
	if balance.String() != "1000" {
		t.Errorf("first owner balance = %s, want 1000", balance.String())
	}
}

// TestCreateToken_FailedWritePublishesNoEvent proves the event is not published
// when a business write in the transaction fails: the rollback leaves no token
// and no audit event, so history can never show a creation that did not happen.
func TestCreateToken_FailedWritePublishesNoEvent(t *testing.T) {
	repo := NewMockRepository()
	repo.setAccountBalanceError = true // fail the second write, after SaveToken
	bus := &publishedEventBus{}
	service := newCreateAuditService(repo, bus)

	_, err := service.CreateToken(createAuditRequest("WRITEFAIL"))
	if err == nil {
		t.Fatal("CreateToken must fail when the owner balance write fails")
	}
	if errors.Is(err, ErrAuditPublishFailed) {
		t.Errorf("a rolled-back create must not report the committed sentinel: %v", err)
	}
	if len(bus.published) != 0 {
		t.Errorf("a rolled-back create published %d phantom event(s)", len(bus.published))
	}
	stored, err := repo.GetToken("WRITEFAIL")
	if err != nil {
		t.Fatalf("GetToken failed: %v", err)
	}
	if stored != nil {
		t.Errorf("rolled-back create left a token row: %+v", stored)
	}
	balance, err := repo.GetAccountBalance("WRITEFAIL", pubKey(1))
	if err != nil {
		t.Fatalf("GetAccountBalance failed: %v", err)
	}
	if balance.Sign() != 0 {
		t.Errorf("rolled-back create left owner balance %s", balance.String())
	}
}

// TestCreateToken_ValidationFailurePublishesNoEvent guards the earliest exit:
// an invalid request never opens a transaction and never emits an event.
func TestCreateToken_ValidationFailurePublishesNoEvent(t *testing.T) {
	repo := NewMockRepository()
	bus := &publishedEventBus{}
	service := newCreateAuditService(repo, bus)

	_, err := service.CreateToken(&CreateTokenRequest{
		Name: "", Symbol: "INVALID", TotalSupply: NewAmount(1000), Owner: pubKey(1),
	})
	if !errors.Is(err, ErrTokenNameRequired) {
		t.Fatalf("CreateToken error = %v, want ErrTokenNameRequired", err)
	}
	if len(bus.published) != 0 {
		t.Errorf("a rejected create published %d event(s), want 0", len(bus.published))
	}
}

// Compile-time check: the create event satisfies the shared event port.
var _ events.Event = (*TokenCreatedEvent)(nil)
