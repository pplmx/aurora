---- MODULE Index ----
EXTENDS Naturals, FiniteSets, TLC

\* Abstract model of the FTS5 search index that must stay in step with its base
\* table (I22): after every accepted write, each live base row has exactly one
\* index entry, at that row's current rowid, holding the SQL LOWER projection of
\* the row's current text; there is no orphan or stale entry.
\*
\* Mapping to the Go implementation:
\* - The three maintenance triggers installed by ensureFTSTable (search.go) and
\*   the lottery migration 000010: _ai AFTER INSERT inserts the LOWER row, _ad
\*   AFTER DELETE removes old.rowid, _au AFTER UPDATE removes old.rowid and
\*   inserts the LOWER new values. Every action below runs under those triggers.
\* - Insert is the fresh-row path of saveLotteryRecord (INSERT OR REPLACE with
\*   no prior row). Update is an UPDATE statement on the base table. Delete is
\*   an actual DELETE (including the one inside the record-cleanup paths).
\* - Replace is INSERT OR REPLACE on an existing id (saveLotteryRecord, and the
\*   per-record fallback of ImportRecords). SQLite's REPLACE conflict resolution
\*   performs an implicit DELETE of the old row and a normal INSERT of the new
\*   one; with recursive_triggers=0 that implicit DELETE does NOT fire _ad, so
\*   the old index row survives unless the write path removes it first.
\*   DeleteTriggerOnReplace is that trigger-semantics switch; ExplicitDeleteFix
\*   is the deleteLotteryFTSRowByIDSQL statement saveLotteryRecord runs before
\*   the INSERT (defect D1, fixed in 8401278e).
\* - BulkRebuild is bulkSaveLotteryRecords (lottery.go): triggers lifted, the
\*   chunk's old index rows cleared by id, the chunk written, index rows for
\*   the chunk's current base rowids cleared again (reused-rowid cleanup), then
\*   filled from the base rows. The model keeps the chunk's base content and
\*   rowids fixed and rebuilds exactly the index rows the chunk owns; the real
\*   path rediscovers those rowids after its INSERT OR REPLACE, which is the
\*   same projection. Code outside the transaction is not modelled.
\*
\* Abstraction assumptions:
\* - Rowids are a bounded integer universe. SQLite assigns max(rowid)+1 to a
\*   new base row (0 when the table is empty), so the model allocates exactly
\*   that value; a write whose rowid would fall outside Rowids is disabled.
\*   This is why explicit rowid allocation and VACUUM renumbering are outside
\*   the model, and why a REPLACE of the current max row keeps its rowid while
\*   a REPLACE of any other row moves to a fresh one (the D1 shape).
\* - An _ai INSERT at a rowid that already holds an index row (a leftover
\*   orphan) fails and rolls the whole write back; the model disables such an
\*   Insert/Replace branch instead of adding a no-op failure action.
\* - Base text is one of two representative values and LOWER is the abstract
\*   total function Lower. Real Unicode/SQL LOWER behaviour and tokenizer
\*   details are outside this model; property tests pin them.
\* - Writes are atomic transactions (BEGIN IMMEDIATE / the bulk transaction);
\*   no crash between trigger and commit, no concurrent writers, no SQLite
\*   locking. Index rows are keyed only by rowid; index content columns beyond
\*   one LOWER projection are outside the model.
CONSTANTS Rows, Rowids, DeleteTriggerOnReplace, ExplicitDeleteFix

\* Representative base-column text values and their SQL LOWER projections.
RawTexts == {"Alpha", "Beta"}
FoldedTexts == {"alpha", "beta"}

\* Sentinels. Rowid 0 is outside Rowids; empty text/id marks "absent".
NoRowid == 0
NoText == ""
NoId == ""

Lower(t) == IF t = "Alpha" THEN "alpha" ELSE "beta"

ASSUME Bounds ==
    /\ Rows /= {}
    /\ Rowids /= {}
    /\ Rowids \subseteq Nat
    /\ NoRowid \notin Rowids
    /\ Cardinality(Rowids) >= Cardinality(Rows) + 1
    /\ DeleteTriggerOnReplace \in BOOLEAN
    /\ ExplicitDeleteFix \in BOOLEAN
    /\ \A t \in RawTexts: Lower(t) \in FoldedTexts

VARIABLES
    baseRowid,  \* base row id -> current rowid (NoRowid = row absent)
    baseText,   \* base row id -> current raw text (NoText = row absent)
    idxId,      \* index rowid -> base row id it belongs to (NoId = no entry)
    idxText     \* index rowid -> stored searchable text (NoText = no entry)

vars == <<baseRowid, baseText, idxId, idxText>>

Live(id) == baseRowid[id] /= NoRowid

\* Rowids currently occupied by a live base row.
LiveRowids == {baseRowid[id] : id \in Rows} \ {NoRowid}

\* SQLite's next implicit rowid for the table after id has been replaced or
\* removed: max(live rowid)+1, or 1 for an empty table.
NextRowidExcept(id) ==
    LET S == {r \in Rowids : \E x \in Rows: x /= id /\ Live(x) /\ baseRowid[x] = r}
    IN (IF S = {} THEN 0 ELSE CHOOSE m \in S: \A r \in S: r <= m) + 1

\* Number of index entries that claim this base row id.
EntryCount(id) == Cardinality({r \in Rowids : idxId[r] = id})

TypeOK ==
    /\ baseRowid \in [Rows -> (Rowids \cup {NoRowid})]
    /\ baseText \in [Rows -> (RawTexts \cup {NoText})]
    /\ idxId \in [Rowids -> (Rows \cup {NoId})]
    /\ idxText \in [Rowids -> (FoldedTexts \cup {NoText})]
    /\ \A id \in Rows: Live(id) <=> baseText[id] /= NoText
    /\ \A r \in Rowids: (idxId[r] = NoId) <=> (idxText[r] = NoText)

Init ==
    /\ baseRowid = [id \in Rows |-> NoRowid]
    /\ baseText = [id \in Rows |-> NoText]
    /\ idxId = [r \in Rowids |-> NoId]
    /\ idxText = [r \in Rowids |-> NoText]

\* Fresh row: _ai fires, so the index gets exactly one row at the new rowid.
Insert(id, t) ==
    LET r == NextRowidExcept(id) IN
    /\ id \in Rows
    /\ t \in RawTexts
    /\ ~Live(id)
    /\ r \in Rowids
    /\ idxId[r] = NoId
    /\ baseRowid' = [baseRowid EXCEPT ![id] = r]
    /\ baseText' = [baseText EXCEPT ![id] = t]
    /\ idxId' = [idxId EXCEPT ![r] = id]
    /\ idxText' = [idxText EXCEPT ![r] = Lower(t)]

\* UPDATE on an existing row: _au deletes old.rowid and inserts the LOWER new
\* row, so an entry at that rowid is overwritten even if it was stale.
Update(id, t) ==
    /\ id \in Rows
    /\ t \in RawTexts
    /\ Live(id)
    /\ baseText' = [baseText EXCEPT ![id] = t]
    /\ idxId' = [idxId EXCEPT ![baseRowid[id]] = id]
    /\ idxText' = [idxText EXCEPT ![baseRowid[id]] = Lower(t)]
    /\ UNCHANGED baseRowid

\* Actual DELETE: _ad removes the index row at old.rowid.
Delete(id) ==
    /\ id \in Rows
    /\ Live(id)
    /\ baseRowid' = [baseRowid EXCEPT ![id] = NoRowid]
    /\ baseText' = [baseText EXCEPT ![id] = NoText]
    /\ idxId' = [idxId EXCEPT ![baseRowid[id]] = NoId]
    /\ idxText' = [idxText EXCEPT ![baseRowid[id]] = NoText]

\* INSERT OR REPLACE on an existing id. The old base row disappears and the new
\* one gets max(live rowid except this id)+1. The old index row is removed only
\* when REPLACE fires _ad (DeleteTriggerOnReplace) or the write path clears the
\* id's index row first (ExplicitDeleteFix). If an entry still sits at the new
\* rowid the _ai insert conflicts and the write rolls back, so that branch is
\* guarded out.
Replace(id, t) ==
    LET old == baseRowid[id]
        r == NextRowidExcept(id)
        cleared == DeleteTriggerOnReplace \/ ExplicitDeleteFix
        idxIdCleared == IF cleared THEN [idxId EXCEPT ![old] = NoId] ELSE idxId
        idxTextCleared == IF cleared THEN [idxText EXCEPT ![old] = NoText] ELSE idxText
    IN
    /\ id \in Rows
    /\ t \in RawTexts
    /\ Live(id)
    /\ r \in Rowids
    /\ idxIdCleared[r] = NoId
    /\ baseRowid' = [baseRowid EXCEPT ![id] = r]
    /\ baseText' = [baseText EXCEPT ![id] = t]
    /\ idxId' = [idxIdCleared EXCEPT ![r] = id]
    /\ idxText' = [idxTextCleared EXCEPT ![r] = Lower(t)]

\* Chunk-local index rebuild (bulkSaveLotteryRecords): every chunk row keeps
\* its base rowid and text, its index row is recomputed from the base row, and
\* index rows attached to the chunk's ids or sitting at the chunk's rowids are
\* dropped first. Index rows unrelated to the chunk are untouched.
BulkRebuild(chunk) ==
    /\ chunk \subseteq Rows
    /\ chunk /= {}
    /\ \A id \in chunk: Live(id)
    /\ idxId' = [r \in Rowids |->
           IF \E id \in chunk: baseRowid[id] = r
           THEN CHOOSE id \in chunk: baseRowid[id] = r
           ELSE IF idxId[r] \in chunk THEN NoId ELSE idxId[r]]
    /\ idxText' = [r \in Rowids |->
           IF \E id \in chunk: baseRowid[id] = r
           THEN Lower(baseText[CHOOSE id \in chunk: baseRowid[id] = r])
           ELSE IF idxId[r] \in chunk THEN NoText ELSE idxText[r]]
    /\ UNCHANGED <<baseRowid, baseText>>

Next ==
    \/ \E id \in Rows, t \in RawTexts: Insert(id, t)
    \/ \E id \in Rows, t \in RawTexts: Update(id, t)
    \/ \E id \in Rows: Delete(id)
    \/ \E id \in Rows, t \in RawTexts: Replace(id, t)
    \/ \E chunk \in (SUBSET Rows \ {{}}): BulkRebuild(chunk)

Spec == Init /\ [][Next]_vars

\* Base rowids are unique among live rows (a base-table constraint).
BaseRowidUnique ==
    \A a, b \in Rows: Live(a) /\ Live(b) /\ baseRowid[a] = baseRowid[b] => a = b

\* Every live row has exactly one index entry, and that entry is at the row's
\* current rowid.
IndexExact ==
    \A id \in Rows:
        Live(id) =>
            /\ idxId[baseRowid[id]] = id
            /\ EntryCount(id) = 1

\* No index entry without the live base row it claims: no stale entry at a
\* freed rowid, and no entry for a deleted row.
IndexNoOrphan ==
    \A r \in Rowids:
        idxId[r] /= NoId =>
            \E id \in Rows: Live(id) /\ baseRowid[id] = r /\ idxId[r] = id

\* An absent base row has no index entry at all.
NoEntryForAbsentRow ==
    \A id \in Rows: ~Live(id) => EntryCount(id) = 0

\* This is the explicit "searchable text = LOWER(base text)" statement: each
\* live row's own index entry stores the SQL LOWER projection of its base text.
SearchTextIsFolded ==
    \A id \in Rows: Live(id) => idxText[baseRowid[id]] = Lower(baseText[id])

\* Every index entry that claims a live base row stores that row's current
\* LOWER text. A stale entry left at a freed rowid keeps claiming the replaced
\* id, so changing the text across the replacement also violates this conjunct,
\* not only the orphan/duplicate conjuncts.
IndexTextCurrent ==
    \A r \in Rowids:
        idxId[r] /= NoId /\ (\E id \in Rows: idxId[r] = id /\ Live(id)) =>
            idxText[r] = Lower(baseText[idxId[r]])

Inv == TypeOK /\ BaseRowidUnique /\ IndexExact /\ IndexNoOrphan
       /\ NoEntryForAbsentRow /\ SearchTextIsFolded /\ IndexTextCurrent

====
