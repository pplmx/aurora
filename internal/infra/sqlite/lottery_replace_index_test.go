package sqlite

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestReplacingARecordLeavesNoStaleIndexRow covers the per-record write path:
// INSERT OR REPLACE does not fire the FTS delete trigger (recursive triggers
// are off), so replacing an id used to leave an index row behind. The search
// re-check hid it, but the index accumulated orphans and a later rowid reuse
// could carry the wrong text. Saving over an id must leave exactly one base
// and one index row, with the old text gone and the new text searchable.
func TestReplacingARecordLeavesNoStaleIndexRow(t *testing.T) {
	repo, err := NewLotteryRepository(filepath.Join(t.TempDir(), "replace.db"))
	require.NoError(t, err)
	defer func() { _ = repo.Close() }()
	require.True(t, repo.ftsAvailable)

	saveSearchableRecord(t, repo, "replace-1", "first-marker")
	saveSearchableRecord(t, repo, "replace-1", "second-marker")

	var base, indexed int
	require.NoError(t, repo.GetDB().QueryRow(`SELECT COUNT(*) FROM lottery_records`).Scan(&base))
	require.NoError(t, repo.GetDB().QueryRow(`SELECT COUNT(*) FROM lottery_records_fts`).Scan(&indexed))
	require.Equal(t, 1, base)
	require.Equal(t, base, indexed, "a replaced record must not leave a stale index row")

	records, err := repo.ListMatching("first", 10, 0)
	require.NoError(t, err)
	require.Empty(t, records, "the old seed must no longer be indexed")
	records, err = repo.ListMatching("second", 10, 0)
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, "replace-1", records[0].ID)
}
