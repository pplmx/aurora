---- MODULE Outbox ----
EXTENDS Naturals, Sequences, TLC

\* Abstract model of the token audit capture protocol. The implementation has
\* two capture modes, selected by the assembly, so the model has an explicit
\* mode switch (CONSTANT Modes) instead of assuming one path:
\*
\*   captured (default SQLite wiring; A2, closes R15)
\*     internal/infra/events/transaction_bus.go   TransactionAuditBus.RecordInTx
\*     internal/infra/events/event_store.go       SQLiteEventStore.RecordInTx
\*     internal/domain/token/service.go           TokenService.recordEvent
\*     internal/domain/token/service_*.go         7 audit-bearing write ops
\*
\*   fallback (non-transactional assemblies; legacy pending rows)
\*     internal/infra/events/handlers.go          AuditHandler.Handle
\*     internal/infra/events/outbox.go            OutboxDrainer.DrainOnce
\*     internal/infra/events/event_store.go       Save / SaveIdempotent /
\*                                                EnqueuePending / DropPending /
\*                                                BackoffPending / pending_events
\*
\* One element of Events is one operation's audit event id (a UUID, so
\* distinct operations have distinct ids). Each operation commits or aborts.
\*
\* Captured mode. CommitCaptured(e) is one atomic step: the business write and the
\* events row are committed by the same SQLite transaction
\* (SQLiteEventStore.RecordInTx on the caller's *sql.Tx). A failed insert
\* rolls the whole operation back (Abort), so a committed operation always
\* has its audit row in that same state. There is no post-commit publish, no
\* pending_events row and no drainer dependence. CommittedAudited is the R15
\* guarantee: committed => visible, atomically.
\*
\* Fallback mode. CommitFallback(e) commits the operation first; the service calls Publish only
\* after the commit (ISS-074). Save success -> visible now; Save failure ->
\* EnqueuePending parks the event durably for the drainer; only when BOTH save
\* and enqueue fail is the event lost (the caller gets ErrAuditPublishFailed
\* and must not retry the operation). The drainer retries with the keyed
\* SaveIdempotent (INSERT OR IGNORE) until the event becomes visible;
\* DrainFailure only backs the row off, it does not remove it. The old R15
\* crash window between Commit and Publish remains on this path: the model
\* allows a committed fallback event that is never published, and safety
\* invariants still hold; Live is conditional on a running drainer and
\* eventually-successful delivery.
\*
\* Invariants are mode-conditional so each one names the path it guards:
\*   NoPhantom, NoDuplicate            both modes
\*   CommittedAudited                  captured mode only
\*   CapturedWhenEnqueued, SavedVisible,
\*   LostAfterCommit                   fallback mode only
\*   Live                              fallback mode only
\*
\* The audit store is an append-only log keyed by event id: events.id is the
\* primary key and SaveIdempotent is INSERT OR IGNORE, so re-delivering an id
\* that already landed is a no-op, not a second row.
\*
\* Abstraction boundary: no wall-clock/backoff pacing, no crashes inside a
\* SQLite commit, no process restart, no SQLite locking or multi-process
\* interleaving, no handler panics. A single mode describes one assembly;
\* mixed assemblies (some operations captured, some falling back) are not
\* modelled. These limits are stated in docs/quality/phase12-formal-audit.md.

CONSTANTS Events, Modes

VARIABLES mode, opState, outcome, outbox, audit

vars == <<mode, opState, outcome, outbox, audit>>

CapturedMode == "captured"
FallbackMode == "fallback"

InCaptured == mode = CapturedMode
InFallback == mode = FallbackMode

ASSUME Modes \subseteq {CapturedMode, FallbackMode}

TypeOK ==
    /\ mode \in Modes
    /\ opState \in [Events -> {"pending", "committed", "aborted"}]
    /\ outcome \in
           [Events -> {"none", "captured", "saved", "parked", "lost"}]
    /\ outbox \subseteq Events
    /\ audit \in Seq(Events)

Init ==
    /\ mode \in Modes
    /\ opState = [e \in Events |-> "pending"]
    /\ outcome = [e \in Events |-> "none"]
    /\ outbox = {}
    /\ audit = <<>>

\* The event id is present in the events table (GetByType and the history
\* readers see it).
Visible(e) == \E i \in DOMAIN audit: audit[i] = e

\* Captured mode: the operation transaction commits the business write and
\* RecordInTx's plain INSERT together. The audit row is visible in the same
\* step the operation becomes committed; a RecordInTx error aborts the whole
\* operation instead (Abort).
CommitCaptured(e) ==
    /\ InCaptured
    /\ e \in Events
    /\ opState[e] = "pending"
    /\ ~Visible(e)
    /\ opState' = [opState EXCEPT ![e] = "committed"]
    /\ outcome' = [outcome EXCEPT ![e] = "captured"]
    /\ audit' = Append(audit, e)
    /\ UNCHANGED <<mode, outbox>>

\* Fallback mode: the business transaction commits alone. The post-commit
\* Publish happens in a later step (ISS-074: never before the commit).
CommitFallback(e) ==
    /\ InFallback
    /\ e \in Events
    /\ opState[e] = "pending"
    /\ opState' = [opState EXCEPT ![e] = "committed"]
    /\ UNCHANGED <<mode, outcome, outbox, audit>>

\* Rollback, in both modes. Captured mode uses the same action for an
\* ordinary abort and for a RecordInTx failure: either way no business state
\* and no audit row commit.
Abort(e) ==
    /\ e \in Events
    /\ opState[e] = "pending"
    /\ opState' = [opState EXCEPT ![e] = "aborted"]
    /\ UNCHANGED <<mode, outcome, outbox, audit>>

\* Fallback only: AuditHandler.Handle, store.Save succeeds -> INSERT INTO
\* events (autocommit).
PublishSaved(e) ==
    /\ InFallback
    /\ e \in Events
    /\ opState[e] = "committed"
    /\ outcome[e] = "none"
    /\ ~Visible(e)
    /\ audit' = Append(audit, e)
    /\ outcome' = [outcome EXCEPT ![e] = "saved"]
    /\ UNCHANGED <<mode, opState, outbox>>

\* Fallback only: AuditHandler.Handle, store.Save fails but
\* outbox.EnqueuePending succeeds -> durably queued, handler returns nil.
PublishParked(e) ==
    /\ InFallback
    /\ e \in Events
    /\ opState[e] = "committed"
    /\ outcome[e] = "none"
    /\ outbox' = outbox \cup {e}
    /\ outcome' = [outcome EXCEPT ![e] = "parked"]
    /\ UNCHANGED <<mode, opState, audit>>

\* Fallback only: store.Save AND outbox.EnqueuePending both fail -> the
\* handler returns the Save error (ErrAuditPublishFailed upstream). The
\* operation stays committed and the event is lost; this branch is why the
\* fallback guarantee is conditional.
PublishLost(e) ==
    /\ InFallback
    /\ e \in Events
    /\ opState[e] = "committed"
    /\ outcome[e] = "none"
    /\ outcome' = [outcome EXCEPT ![e] = "lost"]
    /\ UNCHANGED <<mode, opState, outbox, audit>>

\* Fallback only: OutboxDrainer.DrainOnce, delivery succeeds. SaveIdempotent
\* (INSERT OR IGNORE keyed on event id) lands the event, then DropPending
\* either removes the pending row or fails and leaves it. A failed drop only
\* means the next pass re-delivers the same id, which the keyed save ignores.
DrainSuccess(e) ==
    /\ InFallback
    /\ e \in Events
    /\ e \in outbox
    /\ audit' = IF Visible(e) THEN audit ELSE Append(audit, e)
    /\ \/ outbox' = outbox \ {e}
       \/ outbox' = outbox
    /\ UNCHANGED <<mode, opState, outcome>>

\* Fallback only: delivery still fails, BackoffPending updates
\* attempts/next_attempt_at and the row stays. Retry pacing is abstracted
\* away, so this action changes none of the modelled state.
DrainFailure(e) ==
    /\ InFallback
    /\ e \in Events
    /\ e \in outbox
    /\ UNCHANGED <<mode, opState, outcome, outbox, audit>>

\* mode is fixed for a run: it models the assembly, not a per-operation
\* choice.
Next ==
    \/ \E e \in Events: CommitCaptured(e)
    \/ \E e \in Events: CommitFallback(e)
    \/ \E e \in Events: Abort(e)
    \/ \E e \in Events: PublishSaved(e)
    \/ \E e \in Events: PublishParked(e)
    \/ \E e \in Events: PublishLost(e)
    \/ \E e \in Events: DrainSuccess(e)
    \/ \E e \in Events: DrainFailure(e)

\* Every due pending event is attempted once per drainer pass, so a specific
\* event that stays in the outbox is repeatedly attempted. Weak fairness on
\* that per-event retry is the abstraction of "the drainer keeps running and
\* the eventually-transient failure clears". In captured mode DrainSuccess is
\* never enabled, so the fairness conjunct is vacuously satisfied there.
Fairness == \A e \in Events: WF_vars(DrainSuccess(e))

Spec == Init /\ [][Next]_vars /\ Fairness

NoPhantom ==
    \A e \in Events: Visible(e) => opState[e] = "committed"

NoDuplicate ==
    \A i, j \in DOMAIN audit: audit[i] = audit[j] => i = j

\* Captured mode only (R15): commit and audit insert are one atomic step, so
\* a committed event is captured and visible immediately. No drainer is
\* involved and no state where committed precedes visible exists.
CommittedAudited ==
    InCaptured =>
        \A e \in Events:
            opState[e] = "committed" =>
                (outcome[e] = "captured" /\ Visible(e))

\* Fallback mode only: a parked event stays in the outbox until it is
\* visible (no silent loss after capture).
CapturedWhenEnqueued ==
    InFallback =>
        \A e \in Events: outcome[e] = "parked" => Visible(e) \/ e \in outbox

SavedVisible ==
    InFallback =>
        \A e \in Events: outcome[e] = "saved" => Visible(e)

LostAfterCommit ==
    InFallback =>
        \A e \in Events: outcome[e] = "lost" => opState[e] = "committed"

Inv ==
    /\ TypeOK
    /\ NoPhantom
    /\ NoDuplicate
    /\ CommittedAudited
    /\ CapturedWhenEnqueued
    /\ SavedVisible
    /\ LostAfterCommit

\* Fallback liveness only. In captured mode visibility is guaranteed by
\* CommittedAudited, not by a temporal property.
FallbackCaptured(e) ==
    /\ InFallback
    /\ opState[e] = "committed"
    /\ outcome[e] \in {"saved", "parked"}

Live == \A e \in Events: FallbackCaptured(e) ~> Visible(e)

====
