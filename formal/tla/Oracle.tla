---- MODULE Oracle ----
EXTENDS Naturals, FiniteSets, Sequences, TLC

\* Abstract model of oracle reading storage and read ordering, covering I15
\* (latest = newest timestamp; same-second ties earliest insertion first) in
\* internal/infra/sqlite/oracle.go SaveData / GetLatestData / GetDataBySource.
\*
\* Mapping:
\* - AppendReading(r, t) is SaveData: the reading r is inserted once with
\*   timestamp t. The position in log is the implicit SQLite rowid, i.e. the
\*   insertion sequence; each reading appears exactly once.
\* - QueryLatest is GetLatestData:
\*   ORDER BY timestamp DESC, rowid ASC LIMIT 1.
\* - ListHistory is GetDataBySource:
\*   ORDER BY timestamp DESC, rowid ASC (the model returns the whole list).
\*
\* Abstraction assumptions:
\* - One source only: every reading belongs to the same source_id. Source
\*   filtering, LIMIT/OFFSET paging and SQL planning are not modelled.
\* - Reading ids are distinct, so INSERT OR REPLACE is an insert here. Saving
\*   a second row with an existing id would replace the row and give it a new
\*   rowid in SQLite; that case is outside this model.
\* - rowid is taken as stable insertion order. A VACUUM is allowed to renumber
\*   implicit rowids, so tie order across a VACUUM/restore is not covered.
\* - Reads are atomic snapshots of the current history; concurrent readers and
\*   writers do not interleave inside one query.
CONSTANTS Readings, Timestamps

VARIABLES
    log,          \* inserted readings in insertion (rowid) order
    ts,           \* reading -> stored timestamp
    latest,       \* reading returned by the last QueryLatest
    hasLatest,    \* whether the last QueryLatest returned a reading
    latestSnap,   \* history seen by the last QueryLatest
    history,      \* reading list returned by the last ListHistory
    historySnap   \* history seen by the last ListHistory

vars == <<log, ts, latest, hasLatest, latestSnap, history, historySnap>>

\* Bounded sequence universe: each reading is inserted at most once, so
\* Cardinality(Readings) is the largest possible stored history.
BoundedSeqs == UNION {[1..n -> Readings]: n \in 0..Cardinality(Readings)}

ElemSet(s) == {s[n]: n \in 1..Len(s)}

\* Position of a reading in the insertion sequence of a stored history.
Pos(s, r) == CHOOSE n \in 1..Len(s): s[n] = r

\* Storage order of two stored readings: greater timestamp first; on a tie the
\* smaller insertion position (earlier rowid) first. This is the total order
\* ORDER BY timestamp DESC, rowid ASC realises.
ComesFirst(s, r, y) ==
    \/ ts[r] > ts[y]
    \/ /\ ts[r] = ts[y]
       /\ Pos(s, r) < Pos(s, y)

\* The row GetLatestData returns: the unique minimum in the order above.
MaxReading(s) ==
    CHOOSE r \in ElemSet(s):
        \A y \in ElemSet(s): y = r \/ ComesFirst(s, r, y)

SortedReadings(s) ==
    CHOOSE h \in BoundedSeqs:
        /\ Len(h) = Len(s)
        /\ ElemSet(h) = ElemSet(s)
        /\ \A n \in 1..Len(h): n < Len(h) => ComesFirst(s, h[n], h[n+1])

TypeOK ==
    /\ log \in BoundedSeqs
    /\ ts \in [Readings -> Timestamps]
    /\ latest \in Readings
    /\ hasLatest \in BOOLEAN
    /\ latestSnap \in BoundedSeqs
    /\ history \in BoundedSeqs
    /\ historySnap \in BoundedSeqs

Init ==
    /\ log = <<>>
    /\ ts = [r \in Readings |-> CHOOSE t \in Timestamps: TRUE]
    /\ latest = CHOOSE r \in Readings: TRUE
    /\ hasLatest = FALSE
    /\ latestSnap = <<>>
    /\ history = <<>>
    /\ historySnap = <<>>

\* SQLite assigns the next insertion sequence (rowid) to this reading.
AppendReading(r, t) ==
    /\ r \in Readings \ ElemSet(log)
    /\ t \in Timestamps
    /\ log' = Append(log, r)
    /\ ts' = [ts EXCEPT ![r] = t]
    /\ UNCHANGED <<latest, hasLatest, latestSnap, history, historySnap>>

\* Read the first row in storage order; an empty source answers "no data".
QueryLatest ==
    /\ latestSnap' = log
    /\ hasLatest' = (Len(log) > 0)
    /\ latest' = IF Len(log) > 0 THEN MaxReading(log) ELSE latest
    /\ UNCHANGED <<log, ts, history, historySnap>>

\* Read every row in storage order.
ListHistory ==
    /\ historySnap' = log
    /\ history' = SortedReadings(log)
    /\ UNCHANGED <<log, ts, latest, hasLatest, latestSnap>>

Next ==
    \/ \E r \in Readings, t \in Timestamps: AppendReading(r, t)
    \/ QueryLatest
    \/ ListHistory

Spec == Init /\ [][Next]_vars

NoDuplicateReadings ==
    \A i \in 1..Len(log):
        \A j \in 1..Len(log): log[i] = log[j] => i = j

\* QueryLatest answers exactly when the observed history was non-empty.
LatestAnswered == hasLatest <=> (Len(latestSnap) > 0)

\* I15 core: the answer is the maximum by (timestamp, earlier insertion),
\* which is the first row of ORDER BY timestamp DESC, rowid ASC.
LatestIsMax == hasLatest => latest = MaxReading(latestSnap)

\* ListHistory loses no row of the observed history.
HistoryNoLoss ==
    /\ Len(history) = Len(historySnap)
    /\ ElemSet(history) = ElemSet(historySnap)

\* And it returns those rows in the same strict total order, so equal
\* timestamps are ordered by insertion position and cannot be reordered.
HistoryOrdered ==
    \A n \in 1..Len(history):
        n < Len(history) => ComesFirst(historySnap, history[n], history[n+1])

Inv == TypeOK /\ NoDuplicateReadings /\ LatestAnswered /\ LatestIsMax
       /\ HistoryNoLoss /\ HistoryOrdered

====
