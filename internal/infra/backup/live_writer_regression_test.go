package backup

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pplmx/aurora/internal/domain/lottery"
	"github.com/pplmx/aurora/internal/infra/sqlite"
)

// TestBackupCreateToleratesALiveWriter is the B099 regression: opening the
// source while another connection held the write lock used to fail the backup
// with SQLITE_BUSY immediately. The snapshot must either wait for the writer
// (the DSN's busy timeout) or succeed via SQLite's snapshot machinery; what it
// must not do is fail with "database is locked" while the writer finishes.
func TestBackupCreateToleratesALiveWriter(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "live", "aurora.db")
	repo, err := sqlite.NewLotteryRepository(srcPath)
	require.NoError(t, err)
	require.NoError(t, repo.Save(&lottery.LotteryRecord{
		ID: "live-1", BlockHeight: 1, Seed: "live-writer",
		Participants: []string{"alice"}, Winners: []string{"alice"},
		WinnerAddresses: []string{lottery.NameToAddress("alice")},
		VRFProof:        "proof", VRFOutput: "output", Timestamp: 1,
	}))
	require.NoError(t, repo.Close())

	blocker, err := sql.Open("sqlite", sqlite.DSN(srcPath))
	require.NoError(t, err)
	defer func() { _ = blocker.Close() }()
	tx, err := blocker.Begin()
	require.NoError(t, err)
	_, err = tx.Exec(`UPDATE lottery_records SET seed = seed WHERE id = 'live-1'`)
	require.NoError(t, err, "the blocker must hold the write lock")

	// Release the writer while the backup is in flight. If the backup returns
	// before this fires, SQLite found a safe snapshot without waiting, which is
	// also acceptable; a busy error is not.
	go func() {
		time.Sleep(250 * time.Millisecond)
		_ = tx.Commit()
	}()

	service := NewBackupService(map[string]string{"aurora": srcPath})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := service.Create(ctx, filepath.Join(dir, "snapshot"))
	if err != nil {
		if strings.Contains(err.Error(), "database is locked") || strings.Contains(err.Error(), "SQLITE_BUSY") {
			t.Fatalf("backup failed with the live-writer busy error instead of waiting: %v", err)
		}
		t.Fatalf("backup with a live writer: %v", err)
	}
	require.NoError(t, service.Verify(ctx, result.Dir))

	snapshot, err := sql.Open("sqlite", sqlite.DSN(filepath.Join(result.Dir, "aurora.db")))
	require.NoError(t, err)
	defer func() { _ = snapshot.Close() }()
	var id string
	require.NoError(t, snapshot.QueryRow(`SELECT id FROM lottery_records`).Scan(&id))
	require.Equal(t, "live-1", id, "snapshot must contain the live record")
}
