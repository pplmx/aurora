package token

import (
	"database/sql"

	"github.com/pplmx/aurora/internal/domain/events"
	"github.com/pplmx/aurora/internal/ledger"
)

// defaultHistoryLimit is the default maximum number of transfer events to return
// when querying transaction history.
const defaultHistoryLimit = 50

type Service interface {
	CreateToken(req *CreateTokenRequest) (*Token, error)
	GetTokenInfo(tokenID TokenID) (*Token, error)
	// ListTokens returns stored tokens newest first. limit <= 0 returns the
	// remainder from offset, which keeps CLI callers able to request the whole
	// collection while API/desktop callers ask for bounded pages.
	ListTokens(limit, offset int) ([]*Token, error)
	// ListMatchingTokens returns one page of tokens whose id, name or symbol
	// contains term. Storage does the filtering, so the search spans the whole
	// collection rather than the rows already loaded.
	ListMatchingTokens(term string, limit, offset int) ([]*Token, error)

	Mint(req *MintRequest) (*MintEvent, error)

	Transfer(req *TransferRequest) (*TransferEvent, error)
	TransferFrom(req *TransferFromRequest) (*TransferEvent, error)

	Approve(req *ApproveRequest) (*ApproveEvent, error)
	IncreaseAllowance(req *AllowanceRequest) (*ApproveEvent, error)
	DecreaseAllowance(req *AllowanceRequest) (*ApproveEvent, error)

	Burn(req *BurnRequest) (*BurnEvent, error)

	GetBalance(tokenID TokenID, owner PublicKey) (*Amount, error)
	GetAllowance(tokenID TokenID, owner, spender PublicKey) (*Amount, error)
	// GetTransferHistory returns one page of transfer events. An empty owner
	// selects the token-wide stream; a non-empty owner must be a 32-byte key.
	GetTransferHistory(tokenID TokenID, owner PublicKey, limit, offset int) ([]*TransferEvent, error)
}

// TransactionManager is the shared transaction port. The alias keeps existing
// token callers and mocks source-compatible after the port moved to ledger.
type TransactionManager = ledger.TransactionManager

type Repository interface {
	SaveToken(token *Token) error
	GetToken(id TokenID) (*Token, error)
	// ListTokens returns stored tokens newest first, using LIMIT/OFFSET in
	// storage so a large collection is never materialised just to show one
	// page. limit <= 0 returns the remainder from offset.
	ListTokens(limit, offset int) ([]*Token, error)
	// ListMatchingTokens searches the stored tokens by id, name and symbol, so a
	// term finds a token whose row is not on the loaded page. An empty term is
	// the plain list.
	ListMatchingTokens(term string, limit, offset int) ([]*Token, error)

	SaveApproval(approval *Approval) error
	GetApproval(tokenID TokenID, owner, spender PublicKey) (*Approval, error)

	// TryDeductApproval atomically subtracts amount from the
	// allowance (tokenID, owner, spender) and returns the new
	// allowance amount. Returns ErrInsufficientAllowance if the
	// current allowance is less than amount. This is the atomic
	// primitive that closes the TOCTOU window in TransferFrom.
	TryDeductApproval(tokenID TokenID, owner, spender PublicKey, amount *Amount) (*Amount, error)

	// TryAdjustApproval atomically applies a signed delta to the
	// allowance (tokenID, owner, spender), creating the allowance
	// row if it does not yet exist. Both ends clamp rather than fail:
	// a negative delta that would push the allowance below zero stops
	// at zero (DecreaseAllowance semantics), and a positive one that
	// would pass MaxInt64 stops there. An allowance is a permission
	// ceiling, so saturating it changes nothing an owner could observe
	// beyond "unlimited" — unlike total_supply, which is part of the
	// ledger invariant and therefore refuses an overflowing mint.
	// Returns the new allowance amount.
	//
	// This is the atomic primitive that closes the TOCTOU window
	// in IncreaseAllowance / DecreaseAllowance (the read-modify-
	// write path silently lost concurrent increments under the
	// pre-fix implementation).
	TryAdjustApproval(tokenID TokenID, owner, spender PublicKey, delta *Amount) (*Amount, error)

	GetAccountBalance(tokenID TokenID, owner PublicKey) (*Amount, error)
	SetAccountBalance(tokenID TokenID, owner PublicKey, amount *Amount) error

	// TrySubtractBalance atomically subtracts amount from (tokenID, owner).
	// Returns the new balance, or ErrInsufficientBalance if the
	// account's current balance is less than amount. This is the
	// atomic primitive that closes the TOCTOU window in Transfer.
	TrySubtractBalance(tokenID TokenID, owner PublicKey, amount *Amount) (*Amount, error)

	// TryAddBalance atomically adds amount to (tokenID, owner),
	// creating the account row if it doesn't exist. Returns the new
	// balance. This is the atomic primitive used by Mint and the
	// credit side of Transfer.
	TryAddBalance(tokenID TokenID, owner PublicKey, amount *Amount) (*Amount, error)

	// TryAddToSupply atomically adds amount to the token's
	// total_supply. Returns the new total supply.
	//
	// This is the atomic primitive that closes the TOCTOU window
	// in Mint: the pre-fix flow did GetToken → token.AddToSupply
	// (in-memory increment) → SaveToken (full-row write). Two
	// concurrent mints both read the same total_supply, both
	// added their amount in memory, and the last SaveToken
	// clobbered the other mint's increment — silently producing
	// less total_supply than the sum of all mints.
	TryAddToSupply(tokenID TokenID, amount *Amount) (*Amount, error)

	// TrySubtractFromSupply atomically subtracts amount from the
	// token's total_supply (Burn), failing if the current supply
	// is less than amount. Returns the new total supply.
	TrySubtractFromSupply(tokenID TokenID, amount *Amount) (*Amount, error)
}

type TransactableRepository interface {
	Repository
	// WithTx returns a Repository whose read/write operations execute
	// within the given transaction. tx is nil for the non-transactional
	// path (e.g. in-memory repos / mock tx managers).
	WithTx(tx *sql.Tx) Repository
}

type EventReader interface {
	GetTransferEventsByOwner(tokenID TokenID, owner PublicKey, limit, offset int) ([]*TransferEvent, error)
	GetTransferEventsByToken(tokenID TokenID, limit, offset int) ([]*TransferEvent, error)
}

type TokenService struct {
	repo        TransactableRepository
	txManager   TransactionManager
	eventBus    EventBus
	eventReader EventReader
	replay      ReplayProtection
	chain       ledger.BlockWriter
}

func NewService(repo TransactableRepository, txManager TransactionManager, eventBus EventBus, eventReader EventReader, replay ReplayProtection, chain ledger.BlockWriter) *TokenService {
	return &TokenService{
		repo:        repo,
		txManager:   txManager,
		eventBus:    eventBus,
		eventReader: eventReader,
		replay:      replay,
		chain:       chain,
	}
}

type noOpTxManager struct{}

func (noOpTxManager) WithTransaction(fn func(tx *sql.Tx) error) error {
	return fn(nil)
}

func NewServiceWithoutTx(repo TransactableRepository, eventBus EventBus, eventReader EventReader, replay ReplayProtection, chain ledger.BlockWriter) *TokenService {
	return NewService(repo, noOpTxManager{}, eventBus, eventReader, replay, chain)
}

// RecordsAuditInTx reports whether this service persists its audit events on
// the operation's own SQLite transaction: the bus must provide the optional
// EventRecorder capability and the transaction manager must be a real one
// (NewServiceWithoutTx installs a no-op manager that always hands a nil
// transaction, so the fallback would run instead).
//
// Both production roots -- container.Open for the API server and the desktop
// runtime, newTokenService for the CLI -- wire that pair, so the post-commit
// Publish fallback is unreachable in shipped binaries. Their wiring tests
// assert this method so a future assembly cannot silently select the fallback
// and reopen the R15 commit->publish crash window. The fallback itself is
// deliberately kept for tests and assemblies without a SQL transaction
// manager.
func (s *TokenService) RecordsAuditInTx() bool {
	if s.txManager == nil {
		return false
	}
	switch s.txManager.(type) {
	case noOpTxManager, *noOpTxManager:
		return false
	}
	_, recorder := s.eventBus.(EventRecorder)
	return recorder
}

// txRepo returns the repository scoped to the given transaction when one is
// active, otherwise the service's default repository. Every state mutation
// performed inside a WithTransaction callback MUST go through txRepo so the
// writes share the same SQLite transaction and roll back together.
func (s *TokenService) txRepo(tx *sql.Tx) Repository {
	if tx == nil {
		return s.repo
	}
	return s.repo.WithTx(tx)
}

// withBlockTransaction appends the audit block and applies fn in one
// transaction, via the chain's own branching (see ledger.AppendWithRecord).
// fn receives both the transaction and the repository scoped to it, so it can
// capture the audit event on the same transaction (R15). For an in-memory/fake
// chain without transaction support the fallback preserves the legacy
// best-effort order and fn sees the repository directly.
func (s *TokenService) withBlockTransaction(data string, fn func(tx *sql.Tx, repo Repository, height int64) error) (int64, error) {
	return ledger.AppendWithRecord(s.chain, s.txManager, data,
		func(tx *sql.Tx, height int64) error { return fn(tx, s.txRepo(tx), height) })
}

// withWriteTransaction runs an operation that has no chain block (the allowance
// mutators) in one database transaction, so the business write and the audit
// capture commit or roll back together. A nil transaction manager (a
// hand-built service; NewServiceWithoutTx installs a no-op manager instead)
// keeps the legacy non-transactional behavior rather than panicking.
func (s *TokenService) withWriteTransaction(fn func(tx *sql.Tx, repo Repository) error) error {
	if s.txManager == nil {
		return fn(nil, s.repo)
	}
	return s.txManager.WithTransaction(func(tx *sql.Tx) error { return fn(tx, s.txRepo(tx)) })
}

// recordEvent writes the event into the operation transaction when the bus
// supports EventRecorder (the default SQLite wiring). captured=false means the
// caller still owns the post-commit Publish: the bus is a non-transactional
// assembly (in-memory/fake/test double) or the transaction manager is a no-op
// and handed fn a nil transaction. RecordsAuditInTx exposes the same
// distinction to the composition roots' wiring tests.
func (s *TokenService) recordEvent(tx *sql.Tx, event events.Event) (captured bool, err error) {
	recorder, ok := s.eventBus.(EventRecorder)
	if !ok || tx == nil {
		return false, nil
	}
	if err := recorder.RecordInTx(tx, event); err != nil {
		return false, err
	}
	return true, nil
}

type CreateTokenRequest struct {
	Name        string
	Symbol      string
	TotalSupply *Amount
	Owner       PublicKey
	// Decimals is optional. nil means the caller omitted it and the token gets
	// defaultDecimals; a non-nil value is explicit and may be 0 (TASK-099,
	// ISS-091, ISS-126).
	Decimals *int8
}

type MintRequest struct {
	TokenID    TokenID
	To         PublicKey
	Amount     *Amount
	PrivateKey PrivateKey
}

type TransferRequest struct {
	TokenID    TokenID
	From       PublicKey
	To         PublicKey
	Amount     *Amount
	PrivateKey PrivateKey
}

type TransferFromRequest struct {
	TokenID    TokenID
	Owner      PublicKey
	To         PublicKey
	Amount     *Amount
	Spender    PublicKey
	SpenderKey PrivateKey
}

type ApproveRequest struct {
	TokenID    TokenID
	Owner      PublicKey
	Spender    PublicKey
	Amount     *Amount
	PrivateKey PrivateKey
}

type AllowanceRequest struct {
	TokenID    TokenID
	Owner      PublicKey
	Spender    PublicKey
	Amount     *Amount
	PrivateKey PrivateKey
}

type BurnRequest struct {
	TokenID    TokenID
	From       PublicKey
	Amount     *Amount
	PrivateKey PrivateKey
}
