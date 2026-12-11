---- MODULE Search ----
EXTENDS Naturals, FiniteSets, Sequences, TLC

\* Abstract model of the trigram-index search pipeline (I21): the indexed
\* candidates must contain every row the LIKE predicate matches, every
\* selective candidate must be re-checked against LIKE, and the short-term and
\* dense-candidate fallbacks must return the complete LIKE answer in the same
\* order as the full scan.
\*
\* Mapping to the Go implementation (internal/infra/sqlite/search.go):
\* - Candidates(t) is ftsCandidates: the rowids fts5 MATCH returns for a
\*   selective term. Two divergences from LIKE are possible in principle and
\*   one is modelled here: the trigram tokenizer skips NUL bytes, so a row
\*   whose stored text is "ab\0cd" is a candidate for "abc" while LIKE stops at
\*   the NUL and does not match it. That is the false positive the re-check
\*   removes (TestLotterySearchDropsIndexFalsePositives).
\* - LikeMatches(t) is the LIKE predicate lotteryMatchFilter defines, the
\*   oracle the indexed search must equal (TestLotterySearchMatchesLikeOracle).
\* - RecheckCandidates is the rowid IN (...) AND (<LIKE filter>) re-check in
\*   searchTable.where; it is not optional.
\* - ShortFallback is the ftsQueryTerm fallback: a term shorter than three
\*   runes (or empty/invalid UTF-8/NUL-bearing) cannot use the trigram index
\*   and is searched by the LIKE scan.
\* - DenseFallback is the ftsCandidates bound: more than maxFTSPageMatches
\*   candidates makes the caller fall back to the LIKE scan instead of using
\*   the bounded probe page.
\* - An empty candidate set from the index means "no match" and is answered
\*   without a scan; that is sound because Candidates(t) is a superset of
\*   LikeMatches(t).
\* - Answers are the paged query result; the model returns the whole match set
\*   in the LIKE query order. LIMIT/OFFSET paging is not modelled.
\*
\* Abstraction assumptions:
\* - The base table is static during a search: concurrent writes are outside
\*   I21 (and I22 covers index maintenance), and one query is one atomic read.
\* - Trigram substring semantics are assumed: every LIKE match is a candidate
\*   (the ASSUME below fixes that for the finite fixture), and candidates may
\*   contain the documented false positive (the NUL divergence; wildcard
\*   escaping and non-ASCII folding are property-tested, not modelled).
\* - Rows are integers whose natural order stands for the LIKE query's
\*   ORDER BY timestamp DESC, block_height DESC, id: the model checks that the
\*   indexed path preserves that order, not how the order itself is computed.
\* - MaxProbe = 2 < the dense fixture's three candidates, so the dense path is
\*   reachable; real code uses 32.
CONSTANTS RecheckCandidates, ShortFallback, DenseFallback

Rows == 1..3
MaxProbe == 2

\* Representative search terms and the finite fixture behind them:
\*   needle   row 1 matches; the index finds it directly.
\*   abc      row 2 stores "ab\0cd": the trigram index returns row 2, LIKE
\*            (which stops at the NUL) matches nothing.
\*   ab       too short for a trigram index; only the LIKE scan can answer.
\*   shared   matches rows 1-3; three candidates exceed MaxProbe.
\*   zzz      no row matches; the index answers empty without a scan.
PlainTerm == "needle"
NulTerm == "abc"
ShortTerm == "ab"
DenseTerm == "shared"
AbsentTerm == "zzz"

Terms == {PlainTerm, NulTerm, ShortTerm, DenseTerm, AbsentTerm}

\* Sentinel candidate set: the trigram index cannot answer the term at all.
\* It is a set (not a string) so TLA+ equality stays well-typed.
NoIndex == {0}

LikeMatches(t) ==
    CASE t = PlainTerm -> {1}
      [] t = NulTerm -> {}
      [] t = ShortTerm -> {1, 2}
      [] t = DenseTerm -> {1, 2, 3}
      [] t = AbsentTerm -> {}
      [] OTHER -> {}

\* NoIndex means "the trigram index cannot answer this term at all"; {} means
\* "the index answered: no candidate rowids".
Candidates(t) ==
    CASE t = PlainTerm -> {1}
      [] t = NulTerm -> {2}
      [] t = ShortTerm -> NoIndex
      [] t = DenseTerm -> {1, 2, 3}
      [] t = AbsentTerm -> {}
      [] OTHER -> NoIndex

ASSUME Fixture ==
    /\ RecheckCandidates \in BOOLEAN
    /\ ShortFallback \in BOOLEAN
    /\ DenseFallback \in BOOLEAN
    /\ MaxProbe \in Nat
    /\ MaxProbe >= 1
    /\ Cardinality(LikeMatches(DenseTerm)) > MaxProbe
    /\ LikeMatches(NulTerm) = {}
    /\ Candidates(NulTerm) /= NoIndex
    \* The trigram candidate set is a superset of the LIKE matches whenever the
    \* index can answer; false positives are allowed, missing matches are not.
    /\ \A t \in Terms:
           IF Candidates(t) = NoIndex THEN TRUE
           ELSE LikeMatches(t) \subseteq Candidates(t)

VARIABLES
    answered,  \* term -> whether a search for it has completed
    answers,   \* term -> answer sequence in LIKE order
    modes      \* term -> branch of the last search

vars == <<answered, answers, modes>>

BoundedSeqs == UNION {[1..n -> Rows]: n \in 0..Cardinality(Rows)}

ElemSet(s) == {s[n]: n \in 1..Len(s)}

\* The query order: rows are integers and the result is ascending. This is an
\* abstract total order standing in for the SQL ORDER BY.
RECURSIVE SortAsc(_)
SortAsc(S) ==
    IF S = {} THEN <<>>
    ELSE LET m == CHOOSE x \in S: \A y \in S: x <= y
         IN <<m>> \o SortAsc(S \ {m})

LikeOrder(t) == SortAsc(LikeMatches(t))

\* The first MaxProbe candidates in index order: what a bounded probe page
\* would return if the dense fallback were skipped.
ProbePage(t) ==
    {r \in Candidates(t):
        Cardinality({x \in Candidates(t): x < r}) < MaxProbe}

TypeOK ==
    /\ answered \in [Terms -> BOOLEAN]
    /\ answers \in [Terms -> BoundedSeqs]
    /\ modes \in [Terms -> {"pending", "short", "empty", "dense", "selective"}]

Init ==
    /\ answered = [t \in Terms |-> FALSE]
    /\ answers = [t \in Terms |-> <<>>]
    /\ modes = [t \in Terms |-> "pending"]

\* One paged search for one term. kind picks the branch from the candidate set;
\* each branch is the code path the implementation takes for that shape.
Search(t) ==
    LET cand == Candidates(t)
        kind == IF cand = NoIndex THEN "short"
                ELSE IF cand = {} THEN "empty"
                ELSE IF Cardinality(cand) > MaxProbe THEN "dense"
                ELSE "selective"
        answer ==
            IF kind = "short" THEN
                IF ShortFallback THEN LikeOrder(t) ELSE <<>>
            ELSE IF kind = "dense" THEN
                IF DenseFallback THEN LikeOrder(t) ELSE SortAsc(ProbePage(t))
            ELSE IF kind = "empty" THEN
                <<>>
            ELSE
                IF RecheckCandidates
                THEN SortAsc({r \in cand: r \in LikeMatches(t)})
                ELSE SortAsc(cand)
    IN
    /\ t \in Terms
    /\ answered' = [answered EXCEPT ![t] = TRUE]
    /\ answers' = [answers EXCEPT ![t] = answer]
    /\ modes' = [modes EXCEPT ![t] = kind]

Next == \E t \in Terms: Search(t)

Spec == Init /\ [][Next]_vars

\* I21, statically: every LIKE match is in the candidate set whenever the
\* index can answer (or the index cannot answer and the scan must run).
CandidatesSuperset ==
    \A t \in Terms:
        IF Candidates(t) = NoIndex THEN TRUE
        ELSE LikeMatches(t) \subseteq Candidates(t)

\* A selective branch answers only rows that passed the LIKE re-check.
EveryCandidateRechecked ==
    \A t \in Terms:
        modes[t] = "selective" =>
            ElemSet(answers[t]) \subseteq {r \in Candidates(t): r \in LikeMatches(t)}

\* Results: the index-backed answer is exactly the full LIKE answer ...
AnswersEqualLike ==
    \A t \in Terms: answered[t] => answers[t] = LikeOrder(t)

\* ... which splits into "no false positive" and "no missing match" ...
AnswerSound ==
    \A t \in Terms: answered[t] => ElemSet(answers[t]) \subseteq LikeMatches(t)

AnswerComplete ==
    \A t \in Terms: answered[t] => LikeMatches(t) \subseteq ElemSet(answers[t])

\* ... in the LIKE query order.
AnswerOrdered ==
    \A t \in Terms:
        answered[t] =>
            \A n \in 1..Len(answers[t]):
                n < Len(answers[t]) => answers[t][n] < answers[t][n+1]

\* A term's answer and branch are recorded together (no stale answer/mode).
ModeAnswersConsistent ==
    \A t \in Terms: answered[t] <=> modes[t] /= "pending"

Inv == TypeOK /\ CandidatesSuperset /\ EveryCandidateRechecked
       /\ AnswersEqualLike /\ AnswerSound /\ AnswerComplete /\ AnswerOrdered
       /\ ModeAnswersConsistent

====
