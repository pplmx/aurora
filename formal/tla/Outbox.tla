---- MODULE Outbox ----
EXTENDS Naturals, Sequences, TLC

\* Abstract model of the post-commit audit path:
\*
\*   internal/infra/events/handlers.go     AuditHandler.Handle
\*   internal/infra/events/outbox.go       OutboxDrainer.DrainOnce
\*   internal/infra/events/event_store.go  Save / SaveIdempotent /
\*                                         EnqueuePending / DropPending /
\*                                         BackoffPending / pending_events
\*   internal/domain/token/service_*.go    Publish after withBlockTransaction
\*
\* One element of Events is one operation's audit event id (a UUID, so
\* distinct operations have distinct ids). Each operation commits or aborts;
\* the event is published only after the operation committed (ISS-074).
\*
\* The audit store is an append-only log that is keyed by event id: the
\* events table's PRIMARY KEY and SaveIdempotent's INSERT OR IGNORE mean a
\* re-delivery of an id that already landed is a no-op, not a second row.
\* The outbox is the durable pending_events table: the handler parks an
\* event there when the direct Save fails, and the drainer retries
\* SaveIdempotent until it succeeds; only then is the pending row dropped.
\*
\* I18 is NOT "every committed operation is audited exactly once". The
\* model encodes the conditional guarantee actually implemented:
\*
\*   - NoPhantom: a visible event implies its operation committed.
\*   - NoDuplicate: at most one visible row per event id.
\*   - CapturedWhenEnqueued: a successful outbox enqueue keeps the event in
\*     the outbox until it is visible (no silent loss after capture).
\*   - SavedVisible: a successful direct save is visible.
\*   - Loss after BOTH Save and EnqueuePending fail is explicitly modelled
\*     (PublishLost): the handler returns the Save error, the caller wraps it
\*     into ErrAuditPublishFailed, the operation stays committed, and no row
\*     is captured anywhere. Exactly-once therefore holds only when at least
\*     one of the two capture paths succeeded.
\*   - Live is conditional: every committed event that was captured is
\*     eventually visible, provided the drainer keeps running and delivery
\*     eventually succeeds (transient failure only). A permanently failing
\*     destination leaves the event durably pending forever; safety is
\*     unaffected.
\*
\* Abstraction boundary: no wall-clock/backoff pacing, no crashes, no
\* SQLite locking or multi-process interleaving, no handler panics. Those
\* are stated in docs/quality/phase7-formal.md.

CONSTANTS Events

VARIABLES opState, outcome, outbox, audit

vars == <<opState, outcome, outbox, audit>>

TypeOK ==
    /\ opState \in [Events -> {"pending", "committed", "aborted"}]
    /\ outcome \in [Events -> {"none", "saved", "parked", "lost"}]
    /\ outbox \subseteq Events
    /\ audit \in Seq(Events)

Init ==
    /\ opState = [e \in Events |-> "pending"]
    /\ outcome = [e \in Events |-> "none"]
    /\ outbox = {}
    /\ audit = <<>>

\* The event id is present in the events table (GetByType and the history
\* readers see it).
Visible(e) == \E i \in DOMAIN audit: audit[i] = e

\* Commit(e): the token transaction committed; the event is about to be
\* published in the same call, after the commit.
Commit(e) ==
    /\ e \in Events
    /\ opState[e] = "pending"
    /\ opState' = [opState EXCEPT ![e] = "committed"]
    /\ UNCHANGED <<outcome, outbox, audit>>

\* Abort(e): the transaction rolled back, so Publish is never reached and
\* no audit row may exist (ISS-074 regression).
Abort(e) ==
    /\ e \in Events
    /\ opState[e] = "pending"
    /\ opState' = [opState EXCEPT ![e] = "aborted"]
    /\ UNCHANGED <<outcome, outbox, audit>>

\* AuditHandler.Handle: store.Save succeeds -> INSERT INTO events.
PublishSaved(e) ==
    /\ e \in Events
    /\ opState[e] = "committed"
    /\ outcome[e] = "none"
    /\ ~Visible(e)
    /\ audit' = Append(audit, e)
    /\ outcome' = [outcome EXCEPT ![e] = "saved"]
    /\ UNCHANGED <<opState, outbox>>

\* AuditHandler.Handle: store.Save fails, outbox.EnqueuePending succeeds ->
\* the handler returns nil and the event is durably queued.
PublishParked(e) ==
    /\ e \in Events
    /\ opState[e] = "committed"
    /\ outcome[e] = "none"
    /\ outbox' = outbox \cup {e}
    /\ outcome' = [outcome EXCEPT ![e] = "parked"]
    /\ UNCHANGED <<opState, audit>>

\* AuditHandler.Handle: store.Save AND outbox.EnqueuePending both fail ->
\* the handler returns the Save error (ErrAuditPublishFailed upstream). The
\* operation stays committed and the event is lost; this branch is why the
\* guarantee is conditional.
PublishLost(e) ==
    /\ e \in Events
    /\ opState[e] = "committed"
    /\ outcome[e] = "none"
    /\ outcome' = [outcome EXCEPT ![e] = "lost"]
    /\ UNCHANGED <<opState, outbox, audit>>

\* OutboxDrainer.DrainOnce, delivery succeeds: SaveIdempotent (INSERT OR
\* IGNORE keyed on event id) lands the event, then DropPending either
\* removes the pending row or fails and leaves it. A failed drop only means
\* the next pass re-delivers the same id, which the keyed save ignores.
DrainSuccess(e) ==
    /\ e \in Events
    /\ e \in outbox
    /\ audit' = IF Visible(e) THEN audit ELSE Append(audit, e)
    /\ \/ outbox' = outbox \ {e}
       \/ outbox' = outbox
    /\ UNCHANGED <<opState, outcome>>

\* OutboxDrainer.DrainOnce, delivery still fails: BackoffPending updates
\* attempts/next_attempt_at and the row stays. Retry pacing is abstracted
\* away, so this action changes none of the modelled state.
DrainFailure(e) ==
    /\ e \in Events
    /\ e \in outbox
    /\ UNCHANGED vars

Next ==
    \/ \E e \in Events: Commit(e)
    \/ \E e \in Events: Abort(e)
    \/ \E e \in Events: PublishSaved(e)
    \/ \E e \in Events: PublishParked(e)
    \/ \E e \in Events: PublishLost(e)
    \/ \E e \in Events: DrainSuccess(e)
    \/ \E e \in Events: DrainFailure(e)

\* Every due pending event is attempted once per drainer pass, so a
\* specific event that stays in the outbox is repeatedly attempted. Weak
\* fairness on that per-event retry is the abstraction of "the drainer
\* keeps running and the eventually-transient failure clears".
Fairness == \A e \in Events: WF_vars(DrainSuccess(e))

Spec == Init /\ [][Next]_vars /\ Fairness

NoPhantom ==
    \A e \in Events: Visible(e) => opState[e] = "committed"

NoDuplicate ==
    \A i, j \in DOMAIN audit: audit[i] = audit[j] => i = j

CapturedWhenEnqueued ==
    \A e \in Events: outcome[e] = "parked" => Visible(e) \/ e \in outbox

SavedVisible ==
    \A e \in Events: outcome[e] = "saved" => Visible(e)

LostAfterCommit ==
    \A e \in Events: outcome[e] = "lost" => opState[e] = "committed"

Inv ==
    /\ TypeOK
    /\ NoPhantom
    /\ NoDuplicate
    /\ CapturedWhenEnqueued
    /\ SavedVisible
    /\ LostAfterCommit

CommittedCaptured(e) ==
    /\ opState[e] = "committed"
    /\ outcome[e] \in {"saved", "parked"}

Live == \A e \in Events: CommittedCaptured(e) ~> Visible(e)

====
