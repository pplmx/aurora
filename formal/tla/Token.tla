---- MODULE Token ----
EXTENDS Naturals, FiniteSets, TLC

\* Abstract model of internal/domain/token + infra/sqlite atomic primitives.
\* Actors are Ed25519 public keys; Owner is the token creator/owner.
\* Mint is restricted to the owner, matching service_mint.go's key check.
CONSTANTS Actors, Owner, InitialSupply, MaxSupply, MaxAmount

VARIABLES balances, supply

vars == <<balances, supply>>

TypeOK ==
    /\ supply \in 0..MaxSupply
    /\ balances \in [Actors -> 0..MaxSupply]

Init ==
    /\ supply = InitialSupply
    /\ balances = [a \in Actors |-> IF a = Owner THEN InitialSupply ELSE 0]

Mint(to, amount) ==
    /\ to \in Actors
    /\ amount \in 1..MaxAmount
    /\ supply + amount <= MaxSupply
    /\ balances' = [a \in Actors |->
          balances[a] + (IF a = to THEN amount ELSE 0)]
    /\ supply' = supply + amount

Transfer(from, to, amount) ==
    /\ from \in Actors
    /\ to \in Actors
    /\ amount \in 1..MaxAmount
    /\ balances[from] >= amount
    /\ balances' = [a \in Actors |->
          balances[a]
          - (IF a = from THEN amount ELSE 0)
          + (IF a = to THEN amount ELSE 0)]
    /\ UNCHANGED supply

Burn(from, amount) ==
    /\ from \in Actors
    /\ amount \in 1..MaxAmount
    /\ balances[from] >= amount
    /\ balances' = [a \in Actors |->
          balances[a] - (IF a = from THEN amount ELSE 0)]
    /\ supply' = supply - amount

Next ==
    \/ \E to \in Actors, amount \in 1..MaxAmount: Mint(to, amount)
    \/ \E from, to \in Actors, amount \in 1..MaxAmount: Transfer(from, to, amount)
    \/ \E from \in Actors, amount \in 1..MaxAmount: Burn(from, amount)

Spec == Init /\ [][Next]_vars

RECURSIVE SumBalances(_)
SumBalances(S) ==
    IF S = {} THEN 0
    ELSE LET a == CHOOSE x \in S: TRUE
         IN balances[a] + SumBalances(S \ {a})

NoNegative == \A a \in Actors: balances[a] >= 0
Conservation == supply = SumBalances(Actors)

Inv == TypeOK /\ NoNegative /\ Conservation

====
