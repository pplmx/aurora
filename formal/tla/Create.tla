---- MODULE Create ----
EXTENDS Naturals, FiniteSets, TLC

\* Abstract model of token creation, covering I4 (a token id is created at
\* most once and a duplicate create is a no-op) in internal/domain/token
\* service_queries.go CreateToken plus infra/sqlite/token.go SaveToken.
\*
\* Mapping:
\* - Begin(a) is the service-level GetToken pre-check passing for attempt a.
\*   The pre-check is a TOCTOU read, so several attempts for the same id can
\*   pass it concurrently; Begin only records that they are in flight.
\* - Commit(a) is the whole write transaction: SaveToken
\*   (INSERT ... ON CONFLICT(id) DO NOTHING) followed by SetAccountBalance.
\*   If the id is still absent the attempt wins and writes the token row and
\*   the owner balance atomically. If another attempt committed first, the
\*   insert affects zero rows, the service returns ErrTokenExists and the
\*   transaction rolls back, leaving the persisted state untouched.
\*
\* Abstraction assumptions:
\* - Rows are keyed by token id (= symbol). Validation, symbol normalization,
\*   decimals and name rules happen before Begin and are not modelled.
\* - Each Commit is one serialised SQLite write transaction (BEGIN IMMEDIATE).
\*   Arbitrary transaction failure, busy timeouts, crashes and disk errors are
\*   outside the model; an accepted Commit writes both rows or neither.
\* - Supply and balances are tracked per token; transfers/mints/burns live in
\*   Token.tla and are not repeated here.
CONSTANTS Actors, TokenIDs, MaxSupply, MaxAmount

\* Each attempt is a distinct <<token id, owner, amount>> triple. A bounded
\* attempt universe makes concurrent Begin/Commit interleavings finite.
Attempts == TokenIDs \X Actors \X (1..MaxAmount)

\* Upper bound on the number of commits observed for one id in the model.
MaxAttempts == Cardinality(Attempts)

VARIABLES
    todo,        \* attempts that have not begun (pre-check not yet passed)
    pending,     \* attempts whose pre-check passed and whose tx is in flight
    ownerOf,     \* token id -> winner set: {} means "not created yet"
    supplyOf,    \* token id -> total supply (0 when not created)
    balances,    \* token id -> owner balances
    wins,        \* token id -> number of successful creates
    duplicates,  \* token id -> number of rejected duplicate creates
    seenOwner,   \* token id -> owner state at the last rejected duplicate
    seenSupply,  \* token id -> supply state at the last rejected duplicate
    seenBal

vars == <<todo, pending, ownerOf, supplyOf, balances, wins, duplicates,
          seenOwner, seenSupply, seenBal>>

TypeOK ==
    /\ todo \subseteq Attempts
    /\ pending \subseteq Attempts
    /\ todo \cap pending = {}
    /\ ownerOf \in [TokenIDs -> SUBSET Actors]
    /\ supplyOf \in [TokenIDs -> 0..MaxSupply]
    /\ balances \in [TokenIDs -> [Actors -> 0..MaxSupply]]
    /\ wins \in [TokenIDs -> 0..MaxAttempts]
    /\ duplicates \in [TokenIDs -> 0..MaxAttempts]
    /\ seenOwner \in [TokenIDs -> SUBSET Actors]
    /\ seenSupply \in [TokenIDs -> 0..MaxSupply]
    /\ seenBal \in [TokenIDs -> [Actors -> 0..MaxSupply]]

Init ==
    /\ todo = Attempts
    /\ pending = {}
    /\ ownerOf = [i \in TokenIDs |-> {}]
    /\ supplyOf = [i \in TokenIDs |-> 0]
    /\ balances = [i \in TokenIDs |-> [a \in Actors |-> 0]]
    /\ wins = [i \in TokenIDs |-> 0]
    /\ duplicates = [i \in TokenIDs |-> 0]
    /\ seenOwner = [i \in TokenIDs |-> {}]
    /\ seenSupply = [i \in TokenIDs |-> 0]
    /\ seenBal = [i \in TokenIDs |-> [a \in Actors |-> 0]]

\* The service-level existence check returns "not found" for this attempt.
Begin(a) ==
    /\ a \in todo
    /\ todo' = todo \ {a}
    /\ pending' = pending \cup {a}
    /\ UNCHANGED <<ownerOf, supplyOf, balances, wins, duplicates,
                   seenOwner, seenSupply, seenBal>>

\* One atomic create transaction. The DB primary key arbitrates the race:
\* the first Commit for an id wins; every later Commit for the same id sees
\* ON CONFLICT DO NOTHING, rolls back and must not touch the stored state.
Commit(a) ==
    /\ a \in pending
    /\ pending' = pending \ {a}
    /\ UNCHANGED todo
    /\ IF ownerOf[a[1]] = {}
       THEN
           \* INSERT succeeded and the owner balance write is in the same tx.
           /\ ownerOf' = [ownerOf EXCEPT ![a[1]] = {a[2]}]
           /\ supplyOf' = [supplyOf EXCEPT ![a[1]] = a[3]]
           /\ balances' = [balances EXCEPT
                 ![a[1]] = [b \in Actors |-> IF b = a[2] THEN a[3] ELSE 0]]
           /\ wins' = [wins EXCEPT ![a[1]] = wins[a[1]] + 1]
           /\ UNCHANGED <<duplicates, seenOwner, seenSupply, seenBal>>
       ELSE
           \* RowsAffected == 0 -> ErrTokenExists -> transaction rollback.
           /\ UNCHANGED <<ownerOf, supplyOf, balances, wins>>
           /\ duplicates' = [duplicates EXCEPT
                 ![a[1]] = duplicates[a[1]] + 1]
           /\ seenOwner' = [seenOwner EXCEPT ![a[1]] = ownerOf[a[1]]]
           /\ seenSupply' = [seenSupply EXCEPT ![a[1]] = supplyOf[a[1]]]
           /\ seenBal' = [seenBal EXCEPT ![a[1]] = balances[a[1]]]

Next ==
    \/ \E a \in Attempts: Begin(a)
    \/ \E a \in Attempts: Commit(a)

Spec == Init /\ [][Next]_vars

RECURSIVE SumBalances(_, _)
SumBalances(i, S) ==
    IF S = {} THEN 0
    ELSE LET a == CHOOSE x \in S: TRUE
         IN balances[i][a] + SumBalances(i, S \ {a})

\* I4 core: at most one Commit per token id ever succeeds.
CreatedAtMostOnce == \A i \in TokenIDs: wins[i] <= 1

\* A token row exists exactly when its single successful create happened.
CreatedIffWon == \A i \in TokenIDs: (ownerOf[i] = {}) <=> (wins[i] = 0)

\* An accepted create writes the token row and the owner balance atomically:
\* supply equals the sum of the token's balances and only the winner holds it.
CreationBalanced ==
    \A i \in TokenIDs:
        /\ supplyOf[i] = SumBalances(i, Actors)
        /\ \A a \in Actors:
              balances[i][a] = (IF a \in ownerOf[i] THEN supplyOf[i] ELSE 0)

\* A rejected duplicate commits no write: the token state still equals the
\* snapshot taken by that Commit. Because no later transition may modify an
\* already-created id, the snapshot keeps matching.
NoClobberAfterReject ==
    \A i \in TokenIDs:
        duplicates[i] > 0 =>
            /\ seenOwner[i] = ownerOf[i]
            /\ seenSupply[i] = supplyOf[i]
            /\ seenBal[i] = balances[i]

Inv == TypeOK /\ CreatedAtMostOnce /\ CreatedIffWon /\ CreationBalanced
       /\ NoClobberAfterReject

====
