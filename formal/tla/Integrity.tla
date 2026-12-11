---- MODULE Integrity ----
EXTENDS Naturals, Sequences, TLC

\* Abstract model of the boot-time ledger reload in
\* internal/infra/blockchain/load.go (loadBlocksFromDB / rebuildChainFromDB)
\* followed by Chain.VerifyIntegrity in chain_verify.go.
\*
\* A persisted row stores its height, the previous digest, the payload and the
\* digest the writer stored. VerifyIntegrity recomputes each row's digest from
\* the row's fields, rechecks the prev links and the contiguous heights, and
\* fails closed: bindChainToDB installs no persist/sync hook and returns
\* ErrLedgerCorruption when the report is invalid, so a tampered row is never
\* published to the in-memory chain.
\*
\* I14: a loaded chain has passed verification. LoadedVerified below is the
\* state invariant "loaded => every in-memory row verifies"; LoadAccept is the
\* only transition that publishes the persisted rows, and it is guarded by
\* Verified(disk), while LoadReject records the rejection of an invalid ledger.
\*
\* Abstraction boundary:
\* - The digest is the injective encoding <<height, prev, data>>: it abstracts
\*   SHA-256 over the PoW preimage and assumes collision freedom. The model
\*   does not model nonce/difficulty/target or the cost of re-mining.
\* - Tamper rewrites a row's payload and leaves the stored digest untouched,
\*   matching TestBlockchainRejectsTamperedLedger (UPDATE ... SET data) and
\*   TestNewWithDB_RejectsInvalidPersistedGenesis. It also refuses writes that
\*   would accidentally repair the digest, so a corrupt ledger stays corrupt;
\*   an attacker who rewrites a row *and* re-mines a matching digest/tail is
\*   not modelled (VerifyIntegrity has no external trusted anchor, so such a
\*   rewrite could pass the internal check).
\* - SQLite scan errors, unreadable files, I/O failures, the genesis seed
\*   and the append-time syncFromDB path are not modelled; the real load.go
\*   covers them with separate error paths and tests.
\*
\* Inductive argument: Init's genesis row verifies. Append copies the
\* verified in-memory chain to disk and appends one row whose digest and prev
\* link are computed from the verified tail, so both stay verified. LoadAccept
\* publishes disk only when Verified(disk); LoadReject and Tamper never change
\* mem. Hence loaded always implies a fully verified memory chain, and a
\* rejection always leaves an invalid ledger behind (Tamper cannot repair it).
CONSTANTS Data, MaxBlocks

VARIABLES disk, mem, loaded, lastLoad

vars == <<disk, mem, loaded, lastLoad>>

GenesisRow ==
    [height |-> 0, prev |-> 0, data |-> "Genesis",
     digest |-> <<0, 0, "Genesis">>]

Digest(row) == <<row.height, row.prev, row.data>>

MkRow(height, prev, data) ==
    [height |-> height, prev |-> prev, data |-> data,
     digest |-> <<height, prev, data>>]

\* Full verification: heights contiguous from genesis, each stored digest is
\* the recomputation over its row, and every prev link names the previous
\* stored digest.
Verified(rows) ==
    /\ \A i \in 1..Len(rows): rows[i].height = i - 1
    /\ \A i \in 1..Len(rows): rows[i].digest = Digest(rows[i])
    /\ \A i \in 1..Len(rows):
           rows[i].prev = IF i = 1 THEN 0 ELSE rows[i-1].digest

TypeOK ==
    /\ Len(disk) \in 1..(MaxBlocks + 1)
    /\ Len(mem) \in 1..(MaxBlocks + 1)
    /\ \A i \in 1..Len(disk):
           /\ disk[i].height \in 0..MaxBlocks
           /\ disk[i].data \in Data \cup {"Genesis"}
    /\ \A i \in 1..Len(mem):
           /\ mem[i].height \in 0..MaxBlocks
           /\ mem[i].data \in Data \cup {"Genesis"}
    /\ loaded \in BOOLEAN
    /\ lastLoad \in {"none", "accepted", "rejected"}

Init ==
    /\ disk = <<GenesisRow>>
    /\ mem = <<GenesisRow>>
    /\ loaded = FALSE
    /\ lastLoad = "none"

\* Normal operation: the append path writes the in-memory row and the
\* persisted row in one transaction, so disk and mem stay identical.
AppendBlock(data) ==
    /\ data \in Data
    /\ loaded
    /\ disk = mem
    /\ Len(disk) < MaxBlocks + 1
    /\ LET height == Len(disk)
           prev == disk[height].digest
           row == MkRow(height, prev, data)
       IN /\ disk' = Append(disk, row)
          /\ mem' = Append(mem, row)
          /\ UNCHANGED <<loaded, lastLoad>>

\* A write behind the chain's back changes one persisted payload. The stored
\* digest is deliberately left stale, and the guard refuses writes that would
\* make it match again, so corruption is never repaired by another tamper.
Tamper(index, data) ==
    /\ index \in 1..Len(disk)
    /\ data \in Data
    /\ data /= disk[index].data
    /\ disk[index].digest /= <<disk[index].height, disk[index].prev, data>>
    /\ disk' = [disk EXCEPT ![index] =
           [height |-> disk[index].height,
            prev |-> disk[index].prev,
            data |-> data,
            digest |-> disk[index].digest]]
    /\ UNCHANGED <<mem, loaded, lastLoad>>

LoadAccept ==
    /\ Verified(disk)
    /\ mem' = disk
    /\ UNCHANGED disk
    /\ loaded' = TRUE
    /\ lastLoad' = "accepted"

LoadReject ==
    /\ ~Verified(disk)
    /\ UNCHANGED <<disk, mem, loaded>>
    /\ lastLoad' = "rejected"

Next ==
    \/ \E data \in Data: AppendBlock(data)
    \/ \E index \in 1..Len(disk), data \in Data: Tamper(index, data)
    \/ LoadAccept
    \/ LoadReject

Spec == Init /\ [][Next]_vars

\* The I14 state claim: a loaded chain has passed verification, so every row
\* it exposes recomputes to its stored digest and links to its predecessor.
LoadedVerified ==
    loaded => Verified(mem)

\* The converse bookkeeping for the detection path: a rejection is only
\* recorded for a ledger that actually failed verification. Tamper cannot
\* repair corruption, so this remains true after later writes.
RejectedIsCorrupt ==
    lastLoad = "rejected" => ~Verified(disk)

Inv == TypeOK /\ LoadedVerified /\ RejectedIsCorrupt

====
