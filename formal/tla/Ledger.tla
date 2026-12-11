---- MODULE Ledger ----
EXTENDS Naturals, Sequences, TLC

\* Abstract model of infra/blockchain.appendBlock: each accepted append
\* reserves the next height, links to the previous hash, mines the block and
\* persists it in the same transaction. The action is atomic because the
\* implementation holds the chain write lock across reserve->mine->persist.
CONSTANTS Data, MaxBlocks

VARIABLES blocks, db

vars == <<blocks, db>>

Init ==
    /\ blocks = <<>>
    /\ db = <<>>

AddBlock(data) ==
    /\ data \in Data
    /\ Len(blocks) < MaxBlocks
    /\ LET h == Len(blocks) + 1
           prev == IF Len(blocks) = 0 THEN 0 ELSE blocks[Len(blocks)].hash
           blk == [height |-> h, prev |-> prev, data |-> data, hash |-> <<h, data>>]
       IN /\ blocks' = Append(blocks, blk)
          /\ db' = Append(db, blk)

Next == \E data \in Data: AddBlock(data)

Spec == Init /\ [][Next]_vars

ChainIntegrity ==
    /\ blocks = db
    /\ \A i \in 1..Len(blocks): blocks[i].height = i
    /\ \A i \in 2..Len(blocks): blocks[i].prev = blocks[i-1].hash

Inv == ChainIntegrity

====
