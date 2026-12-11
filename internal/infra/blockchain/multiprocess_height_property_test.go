package blockchain

// Property coverage for B008 (ISS-242 / TASK-244): the ledger's block height
// used to be reserved from a process's in-memory view, so a process that
// booted before another process committed reused a height and INSERT OR
// REPLACE silently overwrote the committed block. This property drives the
// real multi-process harness (independent SQLite handles on one file, the same
// model as internal/infra/blockchain/multiprocess_test.go) with generated
// process counts and generated gaps committed between a process's boot and its
// append, then asserts the committed ledger is never overwritten or left with
// a hole.

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

// propertyCase is the subset of testing.T and rapid.T this file's helpers
// need, so one helper can serve both the test body and a generated case.
type propertyCase interface {
	Helper()
	Fatalf(format string, args ...any)
}

type committedRow struct {
	hash     string
	prevHash string
	data     string
}

// openProcessHandle opens an independent SQLite handle onto the shared ledger
// file, exactly as a separate Aurora process would (see openSecondHandle).
func openProcessHandle(t propertyCase, dbPath string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath+"?_foreign_keys=ON&_txlock=immediate&_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open shared ledger handle: %v", err)
	}
	return db
}

// bindProcessChain builds an in-memory chain booted against the shared file:
// bindChainToDB loads the persisted tail, so the chain's view is frozen at this
// moment even when a peer commits afterwards.
func bindProcessChain(t propertyCase, db *sql.DB) *Chain {
	t.Helper()
	chain := &Chain{Blocks: []*Block{Genesis()}}
	if err := bindChainToDB(chain, db); err != nil {
		t.Fatalf("bind process chain: %v", err)
	}
	return chain
}

func readCommittedLedger(t propertyCase, db *sql.DB) map[int64]committedRow {
	t.Helper()
	rows, err := db.Query("SELECT height, hash, previous_hash, data FROM blocks ORDER BY height")
	if err != nil {
		t.Fatalf("read committed ledger: %v", err)
	}
	defer func() { _ = rows.Close() }()

	ledger := map[int64]committedRow{}
	for rows.Next() {
		var height int64
		var row committedRow
		if err := rows.Scan(&height, &row.hash, &row.prevHash, &row.data); err != nil {
			t.Fatalf("scan committed ledger: %v", err)
		}
		ledger[height] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate committed ledger: %v", err)
	}
	return ledger
}

func assertContiguousHeights(t propertyCase, ledger map[int64]committedRow) {
	t.Helper()
	heights := make([]int64, 0, len(ledger))
	for height := range ledger {
		heights = append(heights, height)
	}
	sort.Slice(heights, func(i, j int) bool { return heights[i] < heights[j] })
	for want, height := range heights {
		if height != int64(want) {
			t.Fatalf("committed heights are not contiguous: slot %d holds height %d (all heights %v)",
				want, height, heights)
		}
	}
}

func assertSnapshotsUnchanged(t propertyCase, before, after map[int64]committedRow, context string) {
	t.Helper()
	for height, old := range before {
		got, ok := after[height]
		if !ok {
			t.Fatalf("%s: committed block at height %d disappeared", context, height)
		}
		if got != old {
			t.Fatalf("%s: committed block at height %d was overwritten (before %+v, after %+v)",
				context, height, old, got)
		}
	}
}

func assertPayloadCommittedExactlyOnce(t propertyCase, ledger map[int64]committedRow, payload string) {
	t.Helper()
	seen := 0
	for _, row := range ledger {
		if row.data == payload {
			seen++
		}
	}
	if seen != 1 {
		t.Fatalf("payload %q is committed %d times, want exactly once", payload, seen)
	}
}

// TestMultiProcessHeightReservationNeverOverwritesCommittedBlocks is the B008
// property. Each generated case runs two phases against one SQLite file:
//
//  1. N generated "processes" boot before any commit (the ISS-242
//     precondition), then append one block each concurrently. All payloads must
//     land at distinct contiguous heights.
//  2. For each of M generated stale processes: it boots, a peer commits a
//     generated gap of 1..3 blocks while the process is idle, then the stale
//     process appends. The append must reconcile with the DB-authoritative tail
//     (next free height, contiguous) instead of reusing its stale height and
//     overwriting a committed payload.
//
// A final generated append after taking a byte snapshot of the whole ledger
// proves no committed row is ever replaced. The concurrent phase is bounded to
// one block per process, so a loser needs at most N-1 retries — below the
// chain's maxHeightRetries — keeping the property deterministic rather than
// probing the bounded-retry failure mode.
func TestMultiProcessHeightReservationNeverOverwritesCommittedBlocks(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		dir, err := os.MkdirTemp("", "aurora-b008-*")
		if err != nil {
			t.Fatalf("temp dir: %v", err)
		}
		defer func() { _ = os.RemoveAll(dir) }()
		dbPath := filepath.Join(dir, "aurora.db")

		var handles []*sql.DB
		closeHandles := func() {
			for _, db := range handles {
				_ = db.Close()
			}
		}
		defer closeHandles()

		// Phase 1: N processes each boot against the empty ledger, then race
		// to commit their one block.
		writers := rapid.IntRange(2, 4).Draw(t, "writers")
		chains := make([]*Chain, writers)
		payloads := make([]string, writers)
		for i := range chains {
			db := openProcessHandle(t, dbPath)
			handles = append(handles, db)
			chains[i] = bindProcessChain(t, db)
			payloads[i] = fmt.Sprintf("writer-%d-%s", i,
				rapid.StringMatching(`[a-z0-9]{4,12}`).Draw(t, fmt.Sprintf("writerPayload%d", i)))
		}

		heights := make([]int64, writers)
		errs := make([]error, writers)
		var wg sync.WaitGroup
		for i := range chains {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				heights[i], errs[i] = chains[i].AddBlock(payloads[i])
			}(i)
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("concurrent process %d failed to append: %v", i, err)
			}
		}

		ledger := readCommittedLedger(t, handles[0])
		assertContiguousHeights(t, ledger)
		if len(ledger) != writers+1 {
			t.Fatalf("ledger holds %d blocks, want %d (genesis + %d writers)",
				len(ledger), writers+1, writers)
		}
		for i, payload := range payloads {
			assertPayloadCommittedExactlyOnce(t, ledger, payload)
			row, ok := ledger[heights[i]]
			if !ok {
				t.Fatalf("writer %d reported height %d but no block is committed there", i, heights[i])
			}
			if row.data != payload {
				t.Fatalf("writer %d reported height %d, which holds %q, want %q",
					i, heights[i], row.data, payload)
			}
		}

		// Phase 2: stale processes. Each boots, a peer advances the ledger by a
		// generated gap, and only then does the process append.
		tail := int64(writers)
		staleProcesses := rapid.IntRange(1, 3).Draw(t, "staleProcesses")
		for process := 0; process < staleProcesses; process++ {
			staleDB := openProcessHandle(t, dbPath)
			handles = append(handles, staleDB)
			stale := bindProcessChain(t, staleDB)

			peerDB := openProcessHandle(t, dbPath)
			handles = append(handles, peerDB)
			peer := bindProcessChain(t, peerDB)

			gap := rapid.IntRange(1, 3).Draw(t, fmt.Sprintf("gap%d", process))
			for g := 0; g < gap; g++ {
				peerPayload := fmt.Sprintf("peer-%d-%d-%s", process, g,
					rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(t, fmt.Sprintf("peerPayload%d_%d", process, g)))
				if _, err := peer.AddBlock(peerPayload); err != nil {
					t.Fatalf("peer block %d in gap %d failed: %v", g, process, err)
				}
				tail++
				ledger = readCommittedLedger(t, handles[0])
				if row, ok := ledger[tail]; !ok || row.data != peerPayload {
					t.Fatalf("peer gap block %d in process %d did not commit at height %d", g, process, tail)
				}
			}
			// Snapshot the ledger including the peer's gap blocks, so the stale
			// append is checked against every committed block it could clobber.
			before := readCommittedLedger(t, handles[0])

			stalePayload := fmt.Sprintf("stale-%d-%s", process,
				rapid.StringMatching(`[a-z0-9]{4,12}`).Draw(t, fmt.Sprintf("stalePayload%d", process)))
			height, err := stale.AddBlock(stalePayload)
			if err != nil {
				t.Fatalf("stale process %d could not append: %v", process, err)
			}
			tail++
			if height != tail {
				t.Fatalf("stale process %d appended at height %d, want the DB-authoritative next height %d",
					process, height, tail)
			}

			after := readCommittedLedger(t, handles[0])
			assertContiguousHeights(t, after)
			assertSnapshotsUnchanged(t, before, after, fmt.Sprintf("stale process %d", process))
			if row, ok := after[height]; !ok || row.data != stalePayload {
				t.Fatalf("stale process %d payload is not committed at height %d", process, height)
			}
		}

		// A later process boot must continue from the shared tail, and the
		// whole ledger must still pass the integrity check.
		reloaded := bindProcessChain(t, handles[0])
		snapshot := readCommittedLedger(t, handles[0])
		finalPayload := "final-" + rapid.StringMatching(`[a-z0-9]{4,12}`).Draw(t, "finalPayload")
		finalHeight, err := reloaded.AddBlock(finalPayload)
		if err != nil {
			t.Fatalf("final append failed: %v", err)
		}
		if finalHeight != tail+1 {
			t.Fatalf("final append height = %d, want %d", finalHeight, tail+1)
		}
		committed := readCommittedLedger(t, handles[0])
		assertSnapshotsUnchanged(t, snapshot, committed, "final append")
		assertContiguousHeights(t, committed)
		if row, ok := committed[finalHeight]; !ok || row.data != finalPayload {
			t.Fatalf("final payload is not committed at height %d", finalHeight)
		}

		fresh := bindProcessChain(t, handles[0])
		if report := fresh.VerifyIntegrity(); !report.Valid {
			t.Fatalf("shared ledger does not verify after generated multi-process appends: index %d: %s",
				report.FirstBrokenIndex, report.FirstBrokenReason)
		}
		if got := len(fresh.Blocks); got != int(tail+2) {
			t.Fatalf("reloaded chain has %d blocks, want %d (genesis + %d committed)",
				got, tail+2, tail+1)
		}
	})
}
