---- MODULE Import ----
EXTENDS Naturals, Sequences, FiniteSets, TLC

\* Abstract model of I24: importing a portable lottery document through the
\* chunked batch path produces exactly what the sequential per-record path
\* produces -- the same ImportResult (imported count, every rejected document
\* position with its reason) and the same stored set -- even when a batch
\* transaction fails. A failure in the first chunk replays the whole document;
\* a failure in a later chunk replays only the uncommitted document suffix
\* from the failed chunk's first accepted record.
\*
\* Mapping to the Go implementation (internal/app/lotteryapp/portability.go):
\* - The sequential machine is the per-record loop of ImportRecords: Validate
\*   (invalid), VerifyRecord (proof), GetByID (exists / read), Save (write),
\*   and increments Imported on success.
\* - The batch machine is importRecordsBatchWithWorkers: a read-only pre-pass
\*   decides invalid/proof/exists/read and the in-document duplicate (the seen
\*   map, reported as exists); accepted records are written in document order
\*   in chunks bounded by record count and indexed-text bytes, which SaveBatch
\*   commits atomically (all records or none).
\* - BatchFailFirst / BatchFailLater are the two fallbacks. First failure =>
\*   ImportResult{Total} is returned and the caller replays from position 0;
\*   later failure => importBatchCommittedPrefix keeps Imported = committed
\*   accepted records and the rejections with position < replayFrom, then the
\*   caller replays records[replayFrom:]. Replay is the same sequential loop,
\*   so a duplicate of a record whose write failed is retried (the failed
\*   write stored nothing) instead of being reported as existing from the
\*   pre-pass answer.
\* - SaveBatch is all-or-nothing: a chunk containing a record whose Save
\*   fails cannot commit. A transaction can also fail for reasons unrelated to
\*   a record (lock, I/O), which is why BatchFail* is enabled at every chunk.
\* - Save is INSERT OR REPLACE in the real repository; the import path skips
\*   ids that already exist, which is why ExistingRowsPreserved can be
\*   asserted. SkipLookupCheck = TRUE deletes exactly that GetByID gate.
\* - ReplayMode = "whole" replays the document from position 0 after a later
\*   chunk failed (instead of only the uncommitted suffix); "none" skips the
\*   suffix replay entirely. Both are the weakened variants the report runs.
\*
\* Abstraction assumptions:
\* - The document is a fixed finite fixture: 14 records, 6 accepted by the
\*   shipped pre-pass, chunk size 2 => three chunks. Per-record outcomes are
\*   intrinsic to the record (invalid shape, bad proof, unreadable row,
\*   write error for id "w") rather than computed from real JSON/VRF/SQL.
\* - Two scenarios are explored by one run: "clean" (all writes succeed, so
\*   the batch success path is reachable) and "failing" (id "w" fails every
\*   write, so the last chunk is forced to fail and the suffix replay runs).
\* - Chunk boundaries are importBatchChunkEnd on the accepted list. The real
\*   byte budget is abstracted away; the accepted-list order is what decides
\*   replay positions.
\* - The batch pre-pass runs from a constant operator; its rejection
\*   bookkeeping is the ImportResult state, not a step-by-step worker pool.
\*   Parallel pre-pass workers cannot reorder accepted records (the test
\*   portability_parallel_test.go pins the same) so the worker count is not
\*   modelled.
\* - Read/write failures are constants per document position/id; real SQL
\*   locking, busy timeouts, crashes inside a commit, JSON/regex validation,
\*   FTS tokenization and timing are outside the model.
CONSTANTS ChunkSize, Scenarios, SkipLookupCheck, ReplayMode

DocLen == 14
Ids == {"a", "b", "c", "d", "e", "w", "x", "r", "badshape", "badproof"}
InitialIds == {"x"}
Reasons == {"invalid", "proof", "exists", "read", "write"}
DocPositions == 0..DocLen-1

\* The fixed document, in document order. Position 0 is rejected, so the
\* first accepted record is at position 1: a first-chunk failure must replay
\* from position 0 or it would silently drop a rejection that precedes the
\* first accepted record. The class is the intrinsic result of the per-record
\* checks on that record:
\*   "invalid" fails Validate; "proof" fails VerifyRecord; "read" passes both
\*   but its GetByID errors; "valid" would be stored when no write fails.
\* Duplicate ids (pos 4/1 "a", 9/7 "c", 12/11 "w") are the in-document
\* duplicate cases; pos 5 repeats the id already in the initial store.
Doc ==
    [p \in DocPositions |->
        CASE p = 0 -> [class |-> "invalid", id |-> "badshape"]
          [] p = 1 -> [class |-> "valid", id |-> "a"]
          [] p = 2 -> [class |-> "invalid", id |-> "badshape"]
          [] p = 3 -> [class |-> "valid", id |-> "b"]
          [] p = 4 -> [class |-> "valid", id |-> "a"]
          [] p = 5 -> [class |-> "valid", id |-> "x"]
          [] p = 6 -> [class |-> "proof", id |-> "badproof"]
          [] p = 7 -> [class |-> "valid", id |-> "c"]
          [] p = 8 -> [class |-> "valid", id |-> "d"]
          [] p = 9 -> [class |-> "valid", id |-> "c"]
          [] p = 10 -> [class |-> "read", id |-> "r"]
          [] p = 11 -> [class |-> "valid", id |-> "w"]
          [] p = 12 -> [class |-> "valid", id |-> "w"]
          [] OTHER -> [class |-> "valid", id |-> "e"]
    ]

ASSUME Bounds ==
    /\ ChunkSize \in Nat /\ ChunkSize >= 1 /\ ChunkSize <= DocLen
    /\ Scenarios /= {} /\ Scenarios \subseteq {"clean", "failing"}
    /\ SkipLookupCheck \in BOOLEAN
    /\ ReplayMode \in {"suffix", "whole", "none"}
    /\ \A p \in DocPositions:
           Doc[p].class \in {"valid", "invalid", "proof", "read"}
    /\ \A p \in DocPositions: Doc[p].id \in Ids
    /\ InitialIds /= {} /\ InitialIds \subseteq Ids

\* Persistent write failure: every Save of this id fails. In the failing
\* scenario the id "w" repeats in the document, so the retry after the failed
\* chunk is observable.
WriteFails(sc) ==
    IF sc = "failing" THEN {"w"} ELSE {}

\* The rows a previous import left behind: their id is stored and must not be
\* overwritten by this import.
InitialStore ==
    [id \in Ids |-> IF id \in InitialIds THEN "initial" ELSE "absent"]

\* The batch pre-pass, in document order. Decisions are the same five causes
\* ImportResult can report; "exists" covers both the seen-map duplicate and a
\* row that is already stored (the reason string is ImportRejectExists for
\* both). SkipLookupCheck removes the GetByID gate, so an already-stored id or
\* an unreadable row would be accepted into a chunk.
RECURSIVE PreScan(_, _)
PreScan(i, seen) ==
    IF i = DocLen
    THEN [accepted |-> <<>>, rejected |-> <<>>]
    ELSE LET r == Doc[i]
             d == IF r.class = "invalid" THEN "invalid"
                  ELSE IF r.class = "proof" THEN "proof"
                  ELSE IF r.id \in seen THEN "exists"
                  ELSE IF SkipLookupCheck THEN "accepted"
                  ELSE IF r.class = "read" THEN "read"
                  ELSE IF r.id \in InitialIds THEN "exists"
                  ELSE "accepted"
             rest == PreScan(i + 1, IF d = "accepted" THEN seen \cup {r.id} ELSE seen)
         IN [accepted |-> IF d = "accepted"
                          THEN <<i>> \o rest.accepted
                          ELSE rest.accepted,
             rejected |-> IF d = "accepted"
                          THEN rest.rejected
                          ELSE <<[pos |-> i, reason |-> d]>> \o rest.rejected]

Pre == PreScan(0, {})
AcceptedLen == Len(Pre.accepted)

SaveAll(store, ps) ==
    [id \in Ids |->
        IF \E p \in ps: Doc[p].id = id THEN "imported" ELSE store[id]]

AddCounts(counts, ps) ==
    [id \in Ids |->
        counts[id] + Cardinality({p \in ps : Doc[p].id = id})]

\* Keep the rejections the committed prefix already decided.
RECURSIVE KeepBefore(_, _)
KeepBefore(seq, pos) ==
    IF seq = <<>>
    THEN <<>>
    ELSE IF Head(seq).pos < pos
         THEN <<Head(seq)>> \o KeepBefore(Tail(seq), pos)
         ELSE KeepBefore(Tail(seq), pos)

VARIABLES
    scenario,        \* fixed fixture switch: clean or failing
    mode,            \* batch / replay / done for the batch machine
    acceptedNext,    \* accepted records committed by successfully ended chunks
    replayPos,       \* next document position the replay loop processes
    replayFrom,      \* first document position of the replayed range
    batchStore,      \* id -> absent / initial (pre-existing row) / imported
    batchCounts,     \* id -> number of Save calls the batch path made
    batchImported,   \* Imported counter of the batch path
    batchRejected,   \* Rejected/Rejections so far, in document order
    seqPos,          \* next document position of the sequential path
    seqStore,        \* id -> absent / initial / imported (sequential)
    seqImported,     \* Imported counter of the sequential path
    seqRejected      \* sequential rejection list, in document order

vars == <<scenario, mode, acceptedNext, replayPos, replayFrom,
          batchStore, batchCounts, batchImported, batchRejected,
          seqPos, seqStore, seqImported, seqRejected>>

TypeOK ==
    /\ scenario \in Scenarios
    /\ mode \in {"batch", "replay", "done"}
    /\ acceptedNext \in 0..AcceptedLen
    /\ replayPos \in 0..DocLen
    /\ replayFrom \in 0..DocLen
    /\ batchStore \in [Ids -> {"absent", "initial", "imported"}]
    /\ seqStore \in [Ids -> {"absent", "initial", "imported"}]
    /\ batchCounts \in [Ids -> 0..DocLen]
    /\ batchImported \in 0..DocLen
    /\ seqImported \in 0..DocLen
    /\ batchRejected \in Seq([pos: 0..DocLen-1, reason: Reasons])
    /\ seqRejected \in Seq([pos: 0..DocLen-1, reason: Reasons])

\* The chunk starting at the accepted-list offset acceptedNext (a state
\* function because it depends on how many chunks already committed).
NextChunkEnd ==
    IF acceptedNext + ChunkSize > AcceptedLen
    THEN AcceptedLen
    ELSE acceptedNext + ChunkSize
ChunkPositions ==
    {Pre.accepted[k] : k \in acceptedNext + 1..NextChunkEnd}
ChunkCount == NextChunkEnd - acceptedNext

Init ==
    /\ scenario \in Scenarios
    /\ mode = "batch"
    /\ acceptedNext = 0
    /\ replayPos = 0
    /\ replayFrom = 0
    /\ batchStore = InitialStore
    /\ batchCounts = [id \in Ids |-> 0]
    /\ batchImported = 0
    /\ batchRejected = Pre.rejected
    /\ seqPos = 0
    /\ seqStore = InitialStore
    /\ seqImported = 0
    /\ seqRejected = <<>>

\* One SaveBatch transaction: it can only succeed when no record of the chunk
\* has a failing Save. The chunk's ids become stored and their Save attempts
\* are counted.
BatchCommit ==
    /\ mode = "batch"
    /\ acceptedNext < AcceptedLen
    /\ \A p \in ChunkPositions: Doc[p].id \notin WriteFails(scenario)
    /\ batchStore' = SaveAll(batchStore, ChunkPositions)
    /\ batchCounts' = AddCounts(batchCounts, ChunkPositions)
    /\ batchImported' = batchImported + ChunkCount
    /\ acceptedNext' = NextChunkEnd
    /\ UNCHANGED <<scenario, mode, replayPos, replayFrom, batchRejected,
                   seqPos, seqStore, seqImported, seqRejected>>

\* The first chunk failed: nothing was committed, so the result restarts from
\* ImportResult{Total} and the whole document is replayed.
BatchFailFirst ==
    /\ mode = "batch"
    /\ acceptedNext = 0
    /\ AcceptedLen > 0
    /\ mode' = "replay"
    /\ replayFrom' = 0
    /\ replayPos' = 0
    /\ batchImported' = 0
    /\ batchRejected' = <<>>
    /\ UNCHANGED <<scenario, batchStore, batchCounts, acceptedNext,
                   seqPos, seqStore, seqImported, seqRejected>>

\* A later chunk failed: keep the committed accounting and replay the
\* uncommitted suffix starting at the failed chunk's first accepted record.
BatchFailLater ==
    LET failedStart == Pre.accepted[acceptedNext + 1] IN
    /\ mode = "batch"
    /\ acceptedNext > 0
    /\ acceptedNext < AcceptedLen
    /\ replayFrom' = IF ReplayMode = "whole" THEN 0 ELSE failedStart
    /\ replayPos' = IF ReplayMode = "whole" THEN 0 ELSE failedStart
    /\ batchRejected' = KeepBefore(batchRejected, failedStart)
    /\ mode' = IF ReplayMode = "none" THEN "done" ELSE "replay"
    /\ UNCHANGED <<scenario, batchStore, batchCounts, batchImported,
                   acceptedNext, seqPos, seqStore, seqImported, seqRejected>>

\* One record of the fallback replay through the per-record loop.
ReplayStep ==
    LET r == Doc[replayPos]
        d == IF r.class = "invalid" THEN "invalid"
             ELSE IF r.class = "proof" THEN "proof"
             ELSE IF batchStore[r.id] /= "absent" THEN "exists"
             ELSE IF r.class = "read" THEN "read"
             ELSE IF r.id \in WriteFails(scenario) THEN "write"
             ELSE "accepted"
    IN
    /\ mode = "replay"
    /\ replayPos < DocLen
    /\ IF d = "accepted"
       THEN /\ batchStore' = [batchStore EXCEPT ![r.id] = "imported"]
            /\ batchCounts' = [batchCounts EXCEPT ![r.id] = @ + 1]
            /\ batchImported' = batchImported + 1
            /\ batchRejected' = batchRejected
       ELSE /\ batchStore' = batchStore
            /\ batchCounts' = batchCounts
            /\ batchImported' = batchImported
            /\ batchRejected' = Append(batchRejected, [pos |-> replayPos, reason |-> d])
    /\ replayPos' = replayPos + 1
    /\ UNCHANGED <<scenario, mode, acceptedNext, replayFrom,
                   seqPos, seqStore, seqImported, seqRejected>>

BatchFinish ==
    /\ mode = "batch"
    /\ acceptedNext = AcceptedLen
    /\ mode' = "done"
    /\ UNCHANGED <<scenario, acceptedNext, replayPos, replayFrom,
                   batchStore, batchCounts, batchImported, batchRejected,
                   seqPos, seqStore, seqImported, seqRejected>>

ReplayFinish ==
    /\ mode = "replay"
    /\ replayPos = DocLen
    /\ mode' = "done"
    /\ UNCHANGED <<scenario, acceptedNext, replayPos, replayFrom,
                   batchStore, batchCounts, batchImported, batchRejected,
                   seqPos, seqStore, seqImported, seqRejected>>

\* One record of the sequential per-record path (the reference).
SeqStep ==
    LET r == Doc[seqPos]
        d == IF r.class = "invalid" THEN "invalid"
             ELSE IF r.class = "proof" THEN "proof"
             ELSE IF seqStore[r.id] /= "absent" THEN "exists"
             ELSE IF r.class = "read" THEN "read"
             ELSE IF r.id \in WriteFails(scenario) THEN "write"
             ELSE "accepted"
    IN
    /\ seqPos < DocLen
    /\ IF d = "accepted"
       THEN /\ seqStore' = [seqStore EXCEPT ![r.id] = "imported"]
            /\ seqImported' = seqImported + 1
            /\ seqRejected' = seqRejected
       ELSE /\ seqStore' = seqStore
            /\ seqImported' = seqImported
            /\ seqRejected' = Append(seqRejected, [pos |-> seqPos, reason |-> d])
    /\ seqPos' = seqPos + 1
    /\ UNCHANGED <<scenario, mode, acceptedNext, replayPos, replayFrom,
                   batchStore, batchCounts, batchImported, batchRejected>>

Next ==
    \/ BatchCommit
    \/ BatchFailFirst
    \/ BatchFailLater
    \/ ReplayStep
    \/ BatchFinish
    \/ ReplayFinish
    \/ SeqStep

Spec == Init /\ [][Next]_vars

\* I24, result half: once both paths are done, the batch ImportResult equals
\* the sequential ImportResult -- imported count and the full rejection list
\* (positions and reasons, in document order).
ResultMatchesSequential ==
    (mode = "done" /\ seqPos = DocLen) =>
        /\ batchImported = seqImported
        /\ batchRejected = seqRejected

\* I24, storage half: the final stored state is the same, including the rows
\* that existed before the import.
StoredMatchesSequential ==
    (mode = "done" /\ seqPos = DocLen) => batchStore = seqStore

\* No record is written twice by the batch path (committed prefix + suffix
\* replay write disjoint sets).
NoDoubleWrite ==
    \A id \in Ids: batchCounts[id] <= 1

\* A row that existed before the import keeps its content: the import path
\* never calls Save for an existing id (INSERT OR REPLACE would overwrite it).
ExistingRowsPreserved ==
    \A id \in InitialIds: batchStore[id] = "initial"

Inv ==
    /\ TypeOK
    /\ ResultMatchesSequential
    /\ StoredMatchesSequential
    /\ NoDoubleWrite
    /\ ExistingRowsPreserved

====
