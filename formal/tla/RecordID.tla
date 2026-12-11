---- MODULE RecordID ----
EXTENDS Naturals, TLC

\* Abstract model of I19: a lottery record's identifier is a pure function of
\* its seed and VRF output, and verification recomputes that function instead
\* of trusting the identifier that arrives with the record. An export (or a
\* record mutated in transit) can therefore carry any id; the verifier accepts
\* it only when the recomputation agrees with it.
\*
\* Mapping to the Go implementation:
\* - F is lottery.LotteryRecordID (internal/domain/lottery/entity.go): the
\*   first 16 hex characters of SHA-256(seed || VRF output). Create stores
\*   F(seed, output) through CreateLotteryRecord.
\* - Verify is app/lotteryapp.VerifyRecord's
\*   `record.ID != lottery.LotteryRecordID(record.Seed, vrfOutputBytes)`
\*   check. It is the same check ImportRecords runs for every document record,
\*   so a serialized id is never trusted anywhere in the import path.
\* - Import models the untrusted document record (the serialized id is
\*   attacker-controlled); StoreAccepted models the write that happens only
\*   after verification accepted the record.
\* - CopyStored + TamperId model re-reading a stored record, mutating its
\*   serialized id, and verifying the copy: the stored row is not mutated by
\*   this model (that is an on-disk trust boundary), the tampered copy is the
\*   untrusted input the verifier must reject.
\* - TrustInput is the defect switch: TRUE makes Verify believe the supplied
\*   id, the pre-fix behaviour the I19 property test pins.
\*
\* Abstraction assumptions:
\* - F is an abstract total function on a finite universe, injective there.
\*   The real SHA-256 prefix, its collision resistance and its truncation to
\*   16 hex characters are not modelled; collision resistance is a property of
\*   the hash, not of the verification logic the model is about.
\* - The stored record is assumed to hold whatever was written; this model is
\*   about the value written, not about SQLite row integrity.
\* - Ids/seed/outputs are token values. Real lengths, hex validation and the
\*   VRF proof binding are I20/property territory and are not modelled here.
CONSTANTS TrustInput

Seeds == {"s1", "s2"}
Outputs == {"o1", "o2"}
DerivedIds == {"id11", "id12", "id21", "id22"}
ForgedIds == {"bad1", "bad2"}
Ids == DerivedIds \cup ForgedIds

\* The abstract derivation: the id is a pure function of seed and output.
F(s, o) ==
    CASE s = "s1" /\ o = "o1" -> "id11"
      [] s = "s1" /\ o = "o2" -> "id12"
      [] s = "s2" /\ o = "o1" -> "id21"
      [] OTHER -> "id22"

Record(s, o, id) == [seed |-> s, out |-> o, id |-> id]

\* Every record shape the two inputs can produce, derived or forged.
Records ==
    {[seed |-> s, out |-> o, id |-> i] : s \in Seeds, o \in Outputs, i \in Ids}

ASSUME Bounds ==
    /\ TrustInput \in BOOLEAN
    /\ DerivedIds \cap ForgedIds = {}
    /\ \A s \in Seeds, o \in Outputs: F(s, o) \in DerivedIds
    /\ \A s1, s2 \in Seeds, o1, o2 \in Outputs:
           F(s1, o1) = F(s2, o2) => (s1 = s2 /\ o1 = o2)

VARIABLES
    stored,   \* records that passed verification and were written
    cand,     \* the record under verification (imported or copied, untrusted)
    hasCand,  \* whether cand holds a live candidate
    verdict,  \* the verifier's outcome for cand: none/accept/reject
    mutated   \* cand's id was changed after it was loaded

vars == <<stored, cand, hasCand, verdict, mutated>>

TypeOK ==
    /\ stored \subseteq Records
    /\ cand \in Records
    /\ hasCand \in BOOLEAN
    /\ verdict \in {"none", "accept", "reject"}
    /\ mutated \in BOOLEAN
    /\ hasCand = FALSE => (verdict = "none" /\ mutated = FALSE)

Init ==
    /\ stored = {}
    /\ cand = [seed |-> "s1", out |-> "o1", id |-> "id11"]
    /\ hasCand = FALSE
    /\ verdict = "none"
    /\ mutated = FALSE

\* CreateLotteryRecord: the id is derived from the draw's own seed/output.
Create(s, o) ==
    LET r == Record(s, o, F(s, o)) IN
    /\ s \in Seeds /\ o \in Outputs
    /\ r \notin stored
    /\ stored' = stored \cup {r}
    /\ UNCHANGED <<cand, hasCand, verdict, mutated>>

\* An untrusted document record, with the serialized id as supplied.
Import(s, o, id) ==
    /\ s \in Seeds /\ o \in Outputs /\ id \in Ids
    /\ hasCand = FALSE
    /\ cand' = Record(s, o, id)
    /\ hasCand' = TRUE
    /\ verdict' = "none"
    /\ mutated' = FALSE
    /\ UNCHANGED stored

\* A stored record copied for re-verification (`aurora lottery verify`).
CopyStored(r) ==
    /\ r \in stored
    /\ hasCand = FALSE
    /\ cand' = r
    /\ hasCand' = TRUE
    /\ verdict' = "none"
    /\ mutated' = FALSE
    /\ UNCHANGED stored

\* Mutate the candidate's serialized id. The replacement never equals the id
\* the seed/output pair derives, so this is exactly "a mutated id".
TamperId(bad) ==
    /\ hasCand = TRUE
    /\ verdict = "none"
    /\ bad \in Ids
    /\ bad /= cand.id
    /\ bad /= F(cand.seed, cand.out)
    /\ cand' = [cand EXCEPT !.id = bad]
    /\ mutated' = TRUE
    /\ UNCHANGED <<stored, hasCand, verdict>>

\* VerifyRecord: recompute F(seed, output) and compare it with the supplied id.
\* TrustInput = TRUE is the defective verifier that believes the supplied id.
Verify ==
    /\ hasCand = TRUE
    /\ verdict = "none"
    /\ verdict' =
           IF TrustInput
           THEN "accept"
           ELSE IF cand.id = F(cand.seed, cand.out)
                THEN "accept"
                ELSE "reject"
    /\ UNCHANGED <<stored, cand, hasCand, mutated>>

\* The write half of an import: only an accepted record reaches storage.
StoreAccepted ==
    /\ hasCand = TRUE
    /\ verdict = "accept"
    /\ cand \notin stored
    /\ stored' = stored \cup {cand}
    /\ UNCHANGED <<cand, hasCand, verdict, mutated>>

\* Release the candidate: either it was rejected, or it was accepted and is
\* already in storage (an import that was stored, or a verified stored copy).
Dismiss ==
    /\ hasCand = TRUE
    /\ verdict /= "none"
    /\ (verdict = "reject" \/ cand \in stored)
    /\ hasCand' = FALSE
    /\ verdict' = "none"
    /\ mutated' = FALSE
    /\ UNCHANGED <<stored, cand>>

Next ==
    \/ \E s \in Seeds, o \in Outputs: Create(s, o)
    \/ \E s \in Seeds, o \in Outputs, id \in Ids: Import(s, o, id)
    \/ \E r \in stored: CopyStored(r)
    \/ \E bad \in Ids: TamperId(bad)
    \/ Verify
    \/ StoreAccepted
    \/ Dismiss

Spec == Init /\ [][Next]_vars

\* I19, stored half: every stored record's id is the derived one.
StoredIdDerived ==
    \A r \in stored: r.id = F(r.seed, r.out)

\* I19, verifier half: accept exactly when the recomputation matches, reject
\* exactly when it does not. This is an iff, not just one direction.
VerifyAcceptsIffMatch ==
    /\ (hasCand /\ verdict = "accept") => cand.id = F(cand.seed, cand.out)
    /\ (hasCand /\ verdict = "reject") => cand.id /= F(cand.seed, cand.out)

\* A candidate whose id was mutated is never accepted and never stored.
TamperedRejected ==
    mutated => (verdict /= "accept" /\ cand \notin stored)

\* Stored records with equal ids are the same record (F injective on the
\* bounded universe; a write cannot duplicate an id under two draws).
StoredIdUnique ==
    \A a, b \in stored: a.id = b.id => a = b

Inv ==
    /\ TypeOK
    /\ StoredIdDerived
    /\ VerifyAcceptsIffMatch
    /\ TamperedRejected
    /\ StoredIdUnique

====
