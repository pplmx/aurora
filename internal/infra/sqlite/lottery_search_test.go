package sqlite

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/pplmx/aurora/internal/domain/lottery"
	"github.com/stretchr/testify/require"
)

func saveSearchableRecord(t *testing.T, repo *LotteryRepository, id, seed string) {
	t.Helper()
	require.NoError(t, repo.Save(&lottery.LotteryRecord{
		ID: id, BlockHeight: 1, Seed: seed,
		Participants: []string{"alice", "bob"}, Winners: []string{"alice"},
		WinnerAddresses: []string{lottery.NameToAddress("alice")},
		VRFProof:        "proof", VRFOutput: "output", Timestamp: 1,
	}))
}

// TestLotterySearchIndexIsUsedAndMaintained proves the repository actually
// takes the FTS path and that the triggers keep it in step with INSERT OR
// REPLACE and DELETE. The LIKE oracle test covers result equivalence; this one
// covers wiring.
func TestLotterySearchIndexIsUsedAndMaintained(t *testing.T) {
	repo, err := NewLotteryRepository(filepath.Join(t.TempDir(), "search.db"))
	require.NoError(t, err)
	defer func() { _ = repo.Close() }()
	require.True(t, repo.ftsAvailable)

	saveSearchableRecord(t, repo, "r1", "needle-alpha")
	saveSearchableRecord(t, repo, "r2", "other-beta")

	ids := func(term string) []string {
		records, err := repo.ListMatching(term, 10, 0)
		require.NoError(t, err)
		out := make([]string, len(records))
		for i, record := range records {
			out[i] = record.ID
		}
		return out
	}
	require.Equal(t, []string{"r1"}, ids("needle"))

	// INSERT OR REPLACE deletes then inserts; the delete/insert triggers must
	// move the old seed out of the index.
	saveSearchableRecord(t, repo, "r1", "replaced-gamma")
	require.Empty(t, ids("needle"), "old seed must no longer match")
	require.Equal(t, []string{"r1"}, ids("gamma"))

	// A hard DELETE must remove the indexed row too.
	_, err = repo.GetDB().Exec(`DELETE FROM lottery_records WHERE id = 'r2'`)
	require.NoError(t, err)
	require.Empty(t, ids("other"))
}

// TestLotterySearchIndexBackfillsLegacyRows covers the self-bootstrap upgrade:
// a database whose records predate the index gets the table, triggers and all
// existing rows when the repository opens it.
func TestLotterySearchIndexBackfillsLegacyRows(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-search.db")
	db, err := sql.Open("sqlite", DSN(dbPath))
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TABLE lottery_records (
		id TEXT PRIMARY KEY, block_height INTEGER NOT NULL, seed TEXT NOT NULL,
		participants TEXT NOT NULL, winners TEXT NOT NULL,
		winner_addresses TEXT NOT NULL, vrf_proof TEXT NOT NULL,
		vrf_output TEXT NOT NULL, timestamp INTEGER NOT NULL, verified INTEGER NOT NULL DEFAULT 0
	)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO lottery_records
		(id, block_height, seed, participants, winners, winner_addresses, vrf_proof, vrf_output, timestamp, verified)
		VALUES ('legacy-1', 1, 'historic-marker', '[]', '[]', '[]', 'p', 'o', 1, 0)`)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	repo, err := NewLotteryRepository(dbPath)
	require.NoError(t, err)
	defer func() { _ = repo.Close() }()
	require.True(t, repo.ftsAvailable)

	records, err := repo.ListMatching("historic", 10, 0)
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, "legacy-1", records[0].ID)

	var indexed int
	require.NoError(t, repo.GetDB().QueryRow(`SELECT COUNT(*) FROM lottery_records_fts`).Scan(&indexed))
	require.Equal(t, 1, indexed)
}

// TestLotterySearchDenseTermFallsBackToScan covers the hybrid decision: a term
// shared by more rows than maxFTSPageMatches must still return the complete
// result set (the LIKE fallback), not the bounded probe page.
func TestLotterySearchDenseTermFallsBackToScan(t *testing.T) {
	repo, err := NewLotteryRepository(filepath.Join(t.TempDir(), "dense.db"))
	require.NoError(t, err)
	defer func() { _ = repo.Close() }()

	const records = maxFTSPageMatches + 44
	for i := 0; i < records; i++ {
		require.NoError(t, repo.Save(&lottery.LotteryRecord{
			ID:              fmt.Sprintf("dense-%03d", i),
			BlockHeight:     int64(i + 1),
			Seed:            "shared-marker",
			Participants:    []string{"alice"},
			Winners:         []string{"alice"},
			WinnerAddresses: []string{lottery.NameToAddress("alice")},
			VRFProof:        "proof",
			VRFOutput:       "output",
			Timestamp:       int64(i + 1),
		}))
	}
	got, err := repo.ListMatching("shared-marker", 0, 0)
	require.NoError(t, err)
	require.Len(t, got, records, "a dense search must return every match, not the probe page")
}

// TestLotterySearchDropsIndexFalsePositives pins the candidate re-check. The
// trigram tokenizer skips NUL bytes, so a seed of "ab\x00cd" is indexed with
// the trigram "abc"; lower(seed) LIKE '%abc%' stops at the NUL and never
// matches it. Returning that row would make the indexed search a superset of
// the scan it replaced.
func TestLotterySearchDropsIndexFalsePositives(t *testing.T) {
	repo, err := NewLotteryRepository(filepath.Join(t.TempDir(), "nul.db"))
	require.NoError(t, err)
	defer func() { _ = repo.Close() }()

	saveSearchableRecord(t, repo, "nul-row", "ab\x00cd")

	var candidates int
	require.NoError(t, repo.GetDB().QueryRow(
		`SELECT COUNT(*) FROM lottery_records_fts WHERE lottery_records_fts MATCH ?`, `"abc"`,
	).Scan(&candidates))
	require.Equal(t, 1, candidates, "the raw index must contain the false positive, or the re-check is inert")

	records, err := repo.ListMatching("abc", 10, 0)
	require.NoError(t, err)
	require.Empty(t, records, "indexed search returned a row the LIKE scan does not match")
}
