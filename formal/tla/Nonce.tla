---- MODULE Nonce ----
EXTENDS Naturals, FiniteSets, TLC

\* Abstract model of infra/events/replay.go ClaimNextNonce: the SQLite UPSERT
\* is atomic, so each Claim action models one successful concurrent claim.
CONSTANTS Owners, MaxClaims

VARIABLES nextNonce, issued

vars == <<nextNonce, issued>>

TypeOK ==
    /\ nextNonce \in [Owners -> 1..MaxClaims + 1]
    /\ issued \in [Owners -> SUBSET (1..MaxClaims)]

Init ==
    /\ nextNonce = [o \in Owners |-> 1]
    /\ issued = [o \in Owners |-> {}]

Claim(o) ==
    /\ o \in Owners
    /\ nextNonce[o] <= MaxClaims
    /\ issued' = [issued EXCEPT ![o] = @ \cup {nextNonce[o]}]
    /\ nextNonce' = [nextNonce EXCEPT ![o] = @ + 1]

Next == \E o \in Owners: Claim(o)

Spec == Init /\ [][Next]_vars

Contiguous ==
    \A o \in Owners: issued[o] = 1..(nextNonce[o] - 1)

Unique ==
    \A o \in Owners: Cardinality(issued[o]) = nextNonce[o] - 1

Inv == TypeOK /\ Contiguous /\ Unique

====
