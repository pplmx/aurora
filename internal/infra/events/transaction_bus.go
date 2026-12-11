package events

import (
	"database/sql"
	"errors"

	"github.com/pplmx/aurora/internal/domain/events"
)

// TransactionAuditBus is the production token audit wiring. It is both the
// token domain's EventBus (post-commit publish, kept for the non-transactional
// fallback) and its optional EventRecorder capability (write the audit row
// inside the operation's own transaction).
//
// Recording in the operation transaction closes the R15 crash window: the
// events row commits atomically with the block/balances/allowance it
// describes, so a process death after commit cannot leave a committed mutation
// without its audit row. The token service discovers the recorder with a
// structural type assertion, so this package does not import domain/token.
//
// INVARIANT: the transaction passed to RecordInTx MUST come from a connection
// to the same SQLite file the store opened. The composition roots (container
// and the CLI token command) satisfy it by opening the token repository and
// the event store on the same path; a test that wires two separate files would
// write to one database and read from the other.
type TransactionAuditBus struct {
	bus   *SyncEventBus
	store *SQLiteEventStore
}

// NewTransactionAuditBus composes the in-process bus with the SQLite event
// store. bus stays subscribed to the audit handler: it is the fallback
// delivery path for a bus without the recorder capability and the retry path
// for pending rows written by older binaries.
func NewTransactionAuditBus(bus *SyncEventBus, store *SQLiteEventStore) *TransactionAuditBus {
	return &TransactionAuditBus{bus: bus, store: store}
}

// Publish delegates to the wrapped bus. The token service calls it only when
// it could not record the event inside the operation transaction.
func (b *TransactionAuditBus) Publish(event events.Event) error {
	if b == nil || b.bus == nil {
		return errors.New("events: transaction audit bus has no event bus")
	}
	return b.bus.Publish(event)
}

// RecordInTx writes the audit row on the caller's transaction.
func (b *TransactionAuditBus) RecordInTx(tx *sql.Tx, event events.Event) error {
	if b == nil || b.store == nil {
		return errors.New("events: transaction audit bus has no event store")
	}
	return b.store.RecordInTx(tx, event)
}
