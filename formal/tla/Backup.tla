---- MODULE Backup ----
EXTENDS Naturals, Sequences, FiniteSets

\* Abstract model of the create/verify/restore protocol in
\* internal/infra/backup (restore.go, verify.go, service.go, files.go).
\*
\* The installation owns a fixed set of SQLite databases (DBNames). A backup
\* archive is a directory holding one <name>.db per database plus a
\* metadata.json that lists the database names and, per database, the SHA-256
\* of the file it describes. Restore is a multi-database transaction:
\*
\*   1. verifiedArchiveMetadata: check the metadata self-checksum, the archive
\*      names (plain filenames, no duplicates, exactly the configured set) and
\*      every archive database (hash equals the recorded checksum, the file
\*      opens as a SQLite database with at least one table). A failure returns
\*      before any live file is touched.
\*   2. planRestore: resolve destinations and reject an archive file that is
\*      the live file itself (not modelled; see the scope notes).
\*   3. prepareRestore: for every database, snapshot the current live file
\*      into <archive>.pre_restore (VACUUM INTO, so committed WAL frames are
\*      included) and copy the archive file to <dest>.tmp. The copy's hash is
\*      compared with the checksum observed during verification, so a source
\*      swapped between the two steps cannot bless different bytes.
\*   4. promoteRestore: rename every <dest>.tmp over its live path, remove
\*      stale SQLite sidecars and fsync the containing directory, one database
\*      at a time.
\*   5. on any promotion failure: rollbackRestore restores every already
\*      promoted database from its pre-restore snapshot (or removes a live
\*      file that did not exist before) in reverse order, then removes the
\*      remaining temp files. On success the temp files are removed as well.
\*
\* Content and checksum abstraction: "d1"/"d2" are content tokens standing for
\* the bytes of a database file, and a content token doubles as its SHA-256
\* digest (Hash is the identity, assumed collision-free). The metadata
\* self-checksum is the injective encoding <<names, dup, sums>>. "junk" is a
\* byte string that hashes consistently but is not a readable SQLite database;
\* "host-bytes" is a readable database outside the archive directory, used to
\* express the path-traversal pre-fix bug class.
\*
\* I16: a successful restore installs exactly the verified archive bytes, and
\* a failed restore leaves every live database at its pre-restore content with
\* no staged replacement file left behind. Verification failures and archive
\* mutations after verification cannot be promoted. The invariants below are
\* the state claims; the inductive argument is in docs/quality/phase10-formal.md.
\*
\* Abstraction boundary (see the report for the full list):
\* - Filesystem durability (fsync of file and directory), power loss and
\*   crash mid-rename are not modelled; each action is assumed to leave the
\*   file system in the state the implementation intends.
\* - A rollback step that itself fails is not modelled; the implementation
\*   returns a joined error and keeps the pre-restore archive (residual risk).
\* - SQLite internals (VACUUM INTO, WAL/SHM sidecars, rollback journals,
\*   permissions, symlinks) are abstracted: a pre-restore snapshot equals the
\*   live content and a sidecar removal failure is one promotion failure.
\* - Concurrent Restore calls, concurrent writers and the archive's own
\*   crash recovery (create_recovery.go) are not modelled.
\* - The archive alias check (os.SameFile against the live file) is not
\*   modelled; it is exercised by restore_binding_property_test.go.

CONSTANTS DBNames, InitiallyMissing

\* "d3" is a plain filename that is not configured: verification may read it
\* (it stays inside the archive) but the archive database set must reject it.
Names3 == DBNames \cup {"d3"}

\* A name that escapes the archive directory. The pre-fix verifier joined it
\* onto the archive path and hashed/opened the file it named.
EscapeNames == {"../host"}

AllNames == Names3 \cup EscapeNames

Junk == "junk"
HostBytes == "host-bytes"
NoSum == "no-sum"
NoFile == "<no-file>"
\* Content tokens accepted as a readable SQLite database.
SqliteBytes == Names3 \cup {HostBytes}

\* Value domain for maps; wide enough that every action of every weakened
\* variant still produces a well-typed state.
Val == Names3 \cup {Junk, HostBytes, NoSum, NoFile}
       \cup {"orig-" \o n : n \in DBNames}

Phases == {"idle", "rejected", "preparing", "promoting", "rollingback",
           "success", "failed"}
VerifiedPhases == {"preparing", "promoting", "rollingback", "success", "failed"}

VARIABLES live, startLive, archive, meta, observed, preSnap, staged,
          prepared, promoted, needRollback, phase, readNames, failPoint

vars == <<live, startLive, archive, meta, observed, preSnap, staged,
          prepared, promoted, needRollback, phase, readNames, failPoint>>

\* Initial content of every archive file: the file for database n holds n.
CleanArchive == [n \in Names3 |-> n]

CleanSums == [n \in AllNames |-> IF n \in Names3 THEN n ELSE NoSum]

\* A well-formed but wrong metadata self-checksum: it differs from CleanMeta
\* in the duplicate flag, so TLC can compare it with Tag(...) without mixing
\* value types (a bare string would make the comparison ill-typed).
BadTag == <<DBNames, TRUE, CleanSums>>


\* metadata.json's Databases array is modelled as a set plus a duplicate flag:
\* ordering and count do not affect any transition, and the only behaviour of a
\* duplicate entry is that validateUniqueArchiveDatabaseNames rejects it.
Tag(names, dup, sums) == <<names, dup, sums>>

CleanMeta == [names |-> DBNames, dup |-> FALSE, sums |-> CleanSums,
              stored |-> Tag(DBNames, FALSE, CleanSums)]

InitialLive ==
    [n \in DBNames |-> IF n \in InitiallyMissing THEN NoFile ELSE "orig-" \o n]

NoStaged == [n \in DBNames |-> NoFile]

\* verify.go: metadata self-checksum.
MetaTagOK == meta.stored = Tag(meta.names, meta.dup, meta.sums)

\* validateDatabaseName: a plain filename whose join stays inside the archive.
MetaNamesSafe == \A n \in meta.names: n \in Names3

\* verifyArchiveContents: duplicate metadata entries are rejected.
MetaUnique == ~meta.dup

\* validateArchiveDatabaseSet: the archive describes exactly the configured set.
MetaSetOK == meta.names = DBNames

\* verifyDatabaseFile: the file exists, its hash equals the recorded checksum
\* and it opens as a SQLite database with at least one table. FileBytes reads
\* through the archive directory for plain names; an escaping name resolves to
\* the file outside the archive, which is the bug this guard prevents.
FileBytes(n) == IF n \in Names3 THEN archive[n] ELSE HostBytes

FileOK(n) ==
    /\ FileBytes(n) /= NoFile
    /\ FileBytes(n) = meta.sums[n]
    /\ FileBytes(n) \in SqliteBytes

MetaFilesOK == \A n \in meta.names: FileOK(n)

\* ---------------------------------------------------------------------------
\* Initial state
\* ---------------------------------------------------------------------------

Init ==
    /\ live = InitialLive
    /\ startLive = InitialLive
    /\ archive = CleanArchive
    /\ meta = CleanMeta
    /\ observed = [n \in DBNames |-> NoFile]
    /\ preSnap = [n \in DBNames |-> NoFile]
    /\ staged = [n \in DBNames |-> NoFile]
    /\ prepared = {}
    /\ promoted = {}
    /\ needRollback = {}
    /\ phase = "idle"
    /\ readNames = {}
    /\ failPoint = "none"

\* ---------------------------------------------------------------------------
\* Verification: verifiedArchiveMetadata + validateArchiveDatabaseSet
\* ---------------------------------------------------------------------------

\* Tag mismatch, duplicate or unsafe name: rejected before any database file
\* is stat'ed, hashed or opened (verify.go validates names before the loop).
VerifyRejectNoRead ==
    /\ phase = "idle"
    /\ ~(MetaTagOK /\ MetaNamesSafe /\ MetaUnique)
    /\ phase' = "rejected"
    /\ readNames' = {}
    /\ failPoint' = "verify"
    /\ UNCHANGED <<live, startLive, archive, meta, observed, preSnap, staged,
                   prepared, promoted, needRollback>>

\* Metadata is well formed but a database file is missing, tampered, or not a
\* readable SQLite database. Every listed file is read before the failure.
VerifyRejectBadFile ==
    /\ phase = "idle"
    /\ MetaTagOK
    /\ MetaNamesSafe
    /\ MetaUnique
    /\ ~MetaFilesOK
    /\ phase' = "rejected"
    /\ readNames' = meta.names
    /\ failPoint' = "verify"
    /\ UNCHANGED <<live, startLive, archive, meta, observed, preSnap, staged,
                   prepared, promoted, needRollback>>

\* Every file verifies but the archive is not the configured database set.
VerifyRejectSet ==
    /\ phase = "idle"
    /\ MetaTagOK
    /\ MetaNamesSafe
    /\ MetaUnique
    /\ MetaFilesOK
    /\ ~MetaSetOK
    /\ phase' = "rejected"
    /\ readNames' = meta.names
    /\ failPoint' = "verify"
    /\ UNCHANGED <<live, startLive, archive, meta, observed, preSnap, staged,
                   prepared, promoted, needRollback>>

\* Verified: remember the exact bytes and checksums observed now. Restore's
\* later copy is compared against these values, never against the archive.
VerifyAccept ==
    /\ phase = "idle"
    /\ MetaTagOK
    /\ MetaNamesSafe
    /\ MetaUnique
    /\ MetaFilesOK
    /\ MetaSetOK
    /\ phase' = "preparing"
    /\ observed' = [n \in DBNames |-> archive[n]]
    /\ startLive' = live
    /\ readNames' = meta.names
    /\ UNCHANGED <<live, archive, meta, preSnap, staged, prepared, promoted,
                   needRollback, failPoint>>

\* ---------------------------------------------------------------------------
\* Prepare: pre-restore snapshots plus verified copies into <dest>.tmp
\* ---------------------------------------------------------------------------

\* A successful prepare of one database. The copy must still hash to the value
\* observed during verification; stale WAL frames are abstracted by making the
\* snapshot equal to the live content.
Prepare(n) ==
    /\ phase = "preparing"
    /\ n \in DBNames
    /\ n \notin prepared
    /\ archive[n] = observed[n]
    /\ preSnap' = [preSnap EXCEPT ![n] = live[n]]
    /\ staged' = [staged EXCEPT ![n] = archive[n]]
    /\ prepared' = prepared \cup {n}
    /\ UNCHANGED <<live, startLive, archive, meta, observed, promoted,
                   needRollback, phase, readNames, failPoint>>

\* Any prepare step may fail (source swapped after verification, snapshot or
\* checksum error, mkdir/sync failure, metadata write). The error path only
\* removes the temp files; no live file has been replaced yet.
PrepareFail ==
    /\ phase = "preparing"
    /\ phase' = "failed"
    /\ failPoint' = "prepare"
    /\ staged' = NoStaged
    /\ UNCHANGED <<live, startLive, archive, meta, observed, preSnap, prepared,
                   promoted, needRollback, readNames>>

PrepareDone ==
    /\ phase = "preparing"
    /\ prepared = DBNames
    /\ phase' = "promoting"
    /\ UNCHANGED <<live, startLive, archive, meta, observed, preSnap, staged,
                   prepared, promoted, needRollback, readNames, failPoint>>

\* ---------------------------------------------------------------------------
\* Promotion: rename each <dest>.tmp over the live file, one database at a time
\* ---------------------------------------------------------------------------

Promote(n) ==
    /\ phase = "promoting"
    /\ n \in DBNames
    /\ n \notin promoted
    /\ staged[n] /= NoFile
    /\ live' = [live EXCEPT ![n] = staged[n]]
    /\ staged' = [staged EXCEPT ![n] = NoFile]
    /\ promoted' = promoted \cup {n}
    /\ needRollback' = needRollback \cup {n}
    /\ UNCHANGED <<startLive, archive, meta, observed, preSnap, prepared,
                   phase, readNames, failPoint>>

\* Rename failure, sidecar removal failure or directory sync failure after the
\* rename. The databases promoted so far must be rolled back.
PromoteFail ==
    /\ phase = "promoting"
    /\ phase' = "rollingback"
    /\ failPoint' = "promote"
    /\ UNCHANGED <<live, startLive, archive, meta, observed, preSnap, staged,
                   prepared, promoted, needRollback, readNames>>

PromoteDone ==
    /\ phase = "promoting"
    /\ promoted = DBNames
    /\ phase' = "success"
    /\ staged' = NoStaged
    /\ UNCHANGED <<live, startLive, archive, meta, observed, preSnap, prepared,
                   promoted, needRollback, readNames, failPoint>>

\* ---------------------------------------------------------------------------
\* Rollback: restore already promoted databases from their pre-restore snapshot
\* ---------------------------------------------------------------------------

Rollback(n) ==
    /\ phase = "rollingback"
    /\ n \in needRollback
    /\ live' = [live EXCEPT ![n] = preSnap[n]]
    /\ needRollback' = needRollback \ {n}
    /\ promoted' = promoted \ {n}
    /\ UNCHANGED <<startLive, archive, meta, observed, preSnap, staged,
                   prepared, phase, readNames, failPoint>>

RollbackDone ==
    /\ phase = "rollingback"
    /\ needRollback = {}
    /\ phase' = "failed"
    /\ staged' = NoStaged
    /\ UNCHANGED <<live, startLive, archive, meta, observed, preSnap, prepared,
                   promoted, needRollback, readNames, failPoint>>

\* ---------------------------------------------------------------------------
\* External mutations of the archive and of metadata.json
\* ---------------------------------------------------------------------------

\* A database file is rewritten without updating metadata.json. Before
\* verification this is rejected by the checksum; between verification and the
\* per-database copy it is rejected because the copy no longer matches the
\* observed checksum.
TamperArchive(n) ==
    /\ phase \in {"idle", "preparing"}
    /\ n \in DBNames
    /\ archive[n] /= Junk
    /\ archive' = [archive EXCEPT ![n] = Junk]
    /\ UNCHANGED <<live, startLive, meta, observed, preSnap, staged, prepared,
                   promoted, needRollback, phase, readNames, failPoint>>

\* metadata.json is corrupted without a matching checksum rewrite.
CorruptTag ==
    /\ phase = "idle"
    /\ meta = CleanMeta
    /\ meta' = [meta EXCEPT !.stored = BadTag]
    /\ UNCHANGED <<live, startLive, archive, observed, preSnap, staged,
                   prepared, promoted, needRollback, phase, readNames, failPoint>>

\* A self-consistent metadata.json (an attacker recomputes the metadata
\* checksum, which is a corruption check, not a signature) claiming checksums
\* that do not match any archive file.
BlessJunk ==
    /\ phase = "idle"
    /\ meta = CleanMeta
    /\ LET ss == [n \in AllNames |-> Junk]
       IN meta' = [names |-> DBNames, dup |-> FALSE, sums |-> ss,
                   stored |-> Tag(DBNames, FALSE, ss)]
    /\ UNCHANGED <<live, startLive, archive, observed, preSnap, staged,
                   prepared, promoted, needRollback, phase, readNames, failPoint>>

\* An archive database and its metadata checksum are rewritten together. The
\* hash matches, so only the SQLite table-presence check can reject it.
CorruptBoth(n) ==
    /\ phase = "idle"
    /\ meta = CleanMeta
    /\ n \in DBNames
    /\ archive[n] /= Junk
    /\ LET ss == [meta.sums EXCEPT ![n] = Junk]
       IN /\ archive' = [archive EXCEPT ![n] = Junk]
          /\ meta' = [names |-> meta.names, dup |-> meta.dup, sums |-> ss,
                      stored |-> Tag(meta.names, meta.dup, ss)]
    /\ UNCHANGED <<live, startLive, observed, preSnap, staged, prepared,
                   promoted, needRollback, phase, readNames, failPoint>>

\* Metadata names a plain file inside the archive that is not configured.
ForeignMeta(n) ==
    /\ phase = "idle"
    /\ meta = CleanMeta
    /\ n \in DBNames
    /\ meta' = [names |-> (DBNames \ {n}) \cup {"d3"}, dup |-> FALSE,
                sums |-> CleanSums, stored |-> Tag((DBNames \ {n}) \cup {"d3"}, FALSE, CleanSums)]
    /\ UNCHANGED <<live, startLive, archive, observed, preSnap, staged,
                   prepared, promoted, needRollback, phase, readNames, failPoint>>

\* Metadata lists one configured database twice.
DuplicateMeta(n) ==
    /\ phase = "idle"
    /\ meta = CleanMeta
    /\ n \in DBNames
    /\ meta' = [names |-> DBNames, dup |-> TRUE,
                sums |-> CleanSums, stored |-> Tag(DBNames, TRUE, CleanSums)]
    /\ UNCHANGED <<live, startLive, archive, observed, preSnap, staged,
                   prepared, promoted, needRollback, phase, readNames, failPoint>>

\* Metadata names ../host with a checksum that matches the file outside the
\* archive, keeping the configured cardinality. The metadata checksum is
\* recomputed so only validateDatabaseName (and the archive set check) stand
\* in the way.
HostileMeta(n) ==
    /\ phase = "idle"
    /\ meta = CleanMeta
    /\ n \in DBNames
    /\ LET ns == (DBNames \ {n}) \cup {"../host"}
           ss == [x \in AllNames |->
                     CASE x = "../host" -> HostBytes
                     [] x \in Names3 -> x
                     [] OTHER -> NoSum]
           stored == Tag(ns, FALSE, ss)
       IN meta' = [names |-> ns, dup |-> FALSE, sums |-> ss, stored |-> stored]
    /\ UNCHANGED <<live, startLive, archive, observed, preSnap, staged,
                   prepared, promoted, needRollback, phase, readNames, failPoint>>

\* ---------------------------------------------------------------------------
\* Next and invariants
\* ---------------------------------------------------------------------------

Next ==
    \/ VerifyRejectNoRead
    \/ VerifyRejectBadFile
    \/ VerifyRejectSet
    \/ VerifyAccept
    \/ \E n \in DBNames: Prepare(n)
    \/ PrepareFail
    \/ PrepareDone
    \/ \E n \in DBNames: Promote(n)
    \/ PromoteFail
    \/ PromoteDone
    \/ \E n \in DBNames: Rollback(n)
    \/ RollbackDone
    \/ \E n \in DBNames: TamperArchive(n)
    \/ CorruptTag
    \/ BlessJunk
    \/ \E n \in DBNames: CorruptBoth(n)
    \/ \E n \in DBNames: ForeignMeta(n)
    \/ \E n \in DBNames: DuplicateMeta(n)
    \/ \E n \in DBNames: HostileMeta(n)

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ phase \in Phases
    /\ failPoint \in {"none", "verify", "prepare", "promote"}
    /\ \A n \in DBNames: /\ live[n] \in Val
                         /\ startLive[n] \in Val
                         /\ preSnap[n] \in Val
                         /\ staged[n] \in Val
                         /\ observed[n] \in Val
    /\ \A n \in Names3: archive[n] \in Val
    /\ meta.names \subseteq AllNames
    /\ meta.dup \in BOOLEAN
    /\ \A n \in AllNames: meta.sums[n] \in Val
    /\ readNames \subseteq AllNames
    /\ prepared \subseteq DBNames
    /\ promoted \subseteq DBNames
    /\ needRollback \subseteq DBNames

\* I16 (success): every live database holds exactly the bytes recorded during
\* verification, those bytes are a readable SQLite database and their
\* checksum is the one metadata.json recorded. A file changed after the
\* checksum check is never promoted.
RestoredLiveIsVerified ==
    phase = "success" =>
        /\ \A n \in DBNames: live[n] = observed[n]
        /\ \A n \in DBNames: observed[n] \in SqliteBytes
        /\ \A n \in DBNames: observed[n] = meta.sums[n]

\* I16 (failure): a failed restore reports after rollback; every live
\* database is back at the content captured at the start of the attempt, no
\* replacement temp file remains and nothing is left in the promoted set.
AllOrNothing ==
    phase = "failed" =>
        /\ live = startLive
        /\ staged = NoStaged
        /\ promoted = {}

\* A verification failure returns before planRestore, so it cannot touch a
\* live file, stage a replacement or promote anything.
RejectedTouchesNothing ==
    phase = "rejected" =>
        /\ live = startLive
        /\ staged = NoStaged
        /\ promoted = {}
        /\ prepared = {}

\* Metadata binding at the point where verification accepted: the archive
\* names are exactly the configured databases (so every file it read was
\* inside the archive) and each observed file hash is the recorded checksum.
VerifiedArchivesBound ==
    phase \in VerifiedPhases =>
        /\ meta.names = DBNames
        /\ ~meta.dup
        /\ \A n \in DBNames: /\ observed[n] = meta.sums[n]
                             /\ observed[n] \in SqliteBytes

\* The name check precedes the file loop in verify.go: verification must never
\* read a path outside the archive directory, even for an archive it rejects.
OnlyArchiveFilesRead ==
    readNames \subseteq Names3

Inv == TypeOK
       /\ RestoredLiveIsVerified
       /\ AllOrNothing
       /\ RejectedTouchesNothing
       /\ VerifiedArchivesBound
       /\ OnlyArchiveFilesRead

====
