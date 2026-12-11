---- MODULE NFT ----
EXTENDS Naturals, FiniteSets, TLC

\* Abstract model of domain/nft service: one owner per asset, transfers and
\* burns only by the current owner, and every accepted operation appends an
\* audit row (ops). A burn removes the asset from circulation but keeps its
\* history, the ISS-085 invariant.
CONSTANTS NFTs, Actors, Creator, MaxOps

VARIABLES owner, alive, ops

vars == <<owner, alive, ops>>

Init ==
    /\ owner = [n \in NFTs |-> Creator]
    /\ alive = [n \in NFTs |-> TRUE]
    /\ ops = [n \in NFTs |-> 1]

Transfer(n, from, to) ==
    /\ n \in NFTs
    /\ from \in Actors
    /\ to \in Actors
    /\ alive[n]
    /\ owner[n] = from
    /\ ops[n] < MaxOps
    /\ owner' = [owner EXCEPT ![n] = to]
    /\ ops' = [ops EXCEPT ![n] = @ + 1]
    /\ UNCHANGED alive

Burn(n, from) ==
    /\ n \in NFTs
    /\ from \in Actors
    /\ alive[n]
    /\ owner[n] = from
    /\ ops[n] < MaxOps
    /\ alive' = [alive EXCEPT ![n] = FALSE]
    /\ ops' = [ops EXCEPT ![n] = @ + 1]
    /\ UNCHANGED owner

Next ==
    \/ \E n \in NFTs, from, to \in Actors: Transfer(n, from, to)
    \/ \E n \in NFTs, from \in Actors: Burn(n, from)

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ owner \in [NFTs -> Actors]
    /\ alive \in [NFTs -> BOOLEAN]
    /\ ops \in [NFTs -> 1..MaxOps]

SingleOwner ==
    \A n \in NFTs: owner[n] \in Actors

BurnedKeepsHistory ==
    \A n \in NFTs: alive[n] = FALSE => ops[n] >= 2

Inv == TypeOK /\ SingleOwner /\ BurnedKeepsHistory

====
