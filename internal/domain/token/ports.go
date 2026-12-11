package token

import (
	"database/sql"

	"github.com/pplmx/aurora/internal/domain/events"
)

// EventBus publishes a domain event to its subscribers. The token service
// declares the port here so it does not depend on an infrastructure package:
// an in-memory bus, a durable outbox or a test double all satisfy it.
type EventBus interface {
	Publish(events.Event) error
}

// EventRecorder is the optional capability of an EventBus that can persist an
// event inside the caller's database transaction. When the bus implements it,
// the token service records the audit event in the same transaction as the
// business write, so a committed mutation always has its audit row (R15) and a
// failed audit write aborts the operation. A bus that does not implement it
// keeps the legacy post-commit Publish path (with ErrAuditPublishFailed /
// outbox semantics).
//
// The implementation must be prepared for the transaction to belong to the
// same SQLite file as its event store; the composition root guarantees that.
type EventRecorder interface {
	RecordInTx(tx *sql.Tx, event events.Event) error
}

// ReplayProtection allocates monotonically increasing nonces per (token, owner)
// so two concurrent signed operations can never reuse one.
//
// ClaimNextNonce is the primitive that closes the TOCTOU race in Transfer and
// TransferFrom: a GetLastNonce/increment/SaveNonce sequence let two concurrent
// callers sign with the same nonce. Implementations MUST be concurrency-safe.
type ReplayProtection interface {
	GetLastNonce(tokenID string, owner []byte) (uint64, error)
	SaveNonce(tokenID string, owner []byte, nonce uint64) error
	ClaimNextNonce(tokenID string, owner []byte) (uint64, error)
}
