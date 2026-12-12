package token

// The EventRecorder capability is what keeps a token write's audit row in the
// operation's own transaction. Buses without it (the test doubles here, the
// e2e in-memory assembly) keep the legacy post-commit Publish fallback, and a
// no-op transaction manager cannot record either way. RecordsAuditInTx is the
// read-only predicate the composition roots' wiring guards use; these cases pin
// its meaning so a refactor cannot make the guard pass on a fallback assembly.

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pplmx/aurora/internal/domain/events"
	"github.com/pplmx/aurora/internal/infra/blockchain"
)

// recordingMockBus is an EventBus with the optional EventRecorder capability,
// the shape the production TransactionAuditBus has.
type recordingMockBus struct {
	*mockEventBus
	recorded []events.Event
}

func (b *recordingMockBus) RecordInTx(_ *sql.Tx, event events.Event) error {
	b.recorded = append(b.recorded, event)
	return nil
}

func TestRecordsAuditInTx(t *testing.T) {
	newRecordingBus := func() *recordingMockBus {
		return &recordingMockBus{mockEventBus: newMockEventBus(NewMockEventStore())}
	}

	t.Run("plain bus keeps the post-commit fallback", func(t *testing.T) {
		service := newTestService(NewMockRepository(), NewMockEventStore())
		require.False(t, service.RecordsAuditInTx(),
			"a bus without EventRecorder must report the fallback, not in-tx capture")
	})

	t.Run("recorder bus with a real transaction manager records in tx", func(t *testing.T) {
		service := NewService(NewMockRepository(), newMockTxManager(), newRecordingBus(),
			nil, newMockReplayProtection(), blockchain.New())
		require.True(t, service.RecordsAuditInTx())
	})

	t.Run("NewServiceWithoutTx cannot record", func(t *testing.T) {
		service := NewServiceWithoutTx(NewMockRepository(), newRecordingBus(),
			nil, newMockReplayProtection(), blockchain.New())
		require.False(t, service.RecordsAuditInTx(),
			"the no-op transaction manager always hands a nil transaction")
	})

	t.Run("nil transaction manager cannot record", func(t *testing.T) {
		service := NewService(NewMockRepository(), nil, newRecordingBus(),
			nil, newMockReplayProtection(), blockchain.New())
		require.False(t, service.RecordsAuditInTx())
	})
}
