package properties

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/lottery"
	"github.com/pplmx/aurora/internal/infra/backup"
	"github.com/pplmx/aurora/internal/infra/sqlite"
)

// TestBackupRestoreRoundTrip covers the recovery path: whatever records were in
// the live database come back, with their identity and winner list intact,
// after backup → verify → restore into a different file.
func TestBackupRestoreRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		dir, err := os.MkdirTemp("", "aurora-prop-backup-*")
		if err != nil {
			t.Fatalf("temp dir: %v", err)
		}
		defer func() { _ = os.RemoveAll(dir) }()

		sourcePath := filepath.Join(dir, "live", "aurora.db")
		repo, err := sqlite.NewLotteryRepository(sourcePath)
		if err != nil {
			t.Fatalf("open source repo: %v", err)
		}
		n := rapid.IntRange(1, 20).Draw(t, "records")
		expected := make([]*lottery.LotteryRecord, 0, n)
		for i := 0; i < n; i++ {
			record := &lottery.LotteryRecord{
				ID:              fmt.Sprintf("rec-%03d", i),
				BlockHeight:     int64(i + 1),
				Seed:            fmt.Sprintf("seed-%d", i),
				Participants:    []string{"alice", "bob", "carol"},
				Winners:         []string{fmt.Sprintf("winner-%d", i)},
				WinnerAddresses: []string{lottery.NameToAddress(fmt.Sprintf("winner-%d", i))},
				VRFProof:        fmt.Sprintf("%096x", i),
				VRFOutput:       fmt.Sprintf("%064x", i),
				Timestamp:       time.Now().Unix() + int64(i),
				Verified:        true,
			}
			if err := repo.Save(record); err != nil {
				t.Fatalf("save record %d: %v", i, err)
			}
			expected = append(expected, record)
		}
		if err := repo.Close(); err != nil {
			t.Fatalf("close source repo: %v", err)
		}

		backupDir := filepath.Join(dir, "snapshot")
		creator := backup.NewBackupService(map[string]string{"aurora": sourcePath})
		result, err := creator.Create(context.Background(), backupDir)
		if err != nil {
			t.Fatalf("backup create: %v", err)
		}
		if result == nil || result.Dir == "" {
			t.Fatalf("backup result = %+v", result)
		}
		if err := creator.Verify(context.Background(), result.Dir); err != nil {
			t.Fatalf("backup verify: %v", err)
		}

		restoredPath := filepath.Join(dir, "restored", "aurora.db")
		if err := os.MkdirAll(filepath.Dir(restoredPath), 0o750); err != nil {
			t.Fatalf("create restore directory: %v", err)
		}
		restorer := backup.NewBackupService(map[string]string{"aurora": restoredPath})
		if err := restorer.Restore(context.Background(), result.Dir); err != nil {
			t.Fatalf("restore: %v", err)
		}

		restored, err := sqlite.NewLotteryRepository(restoredPath)
		if err != nil {
			t.Fatalf("open restored repo: %v", err)
		}
		defer func() { _ = restored.Close() }()
		for _, want := range expected {
			got, err := restored.GetByID(want.ID)
			if err != nil {
				t.Fatalf("read restored %s: %v", want.ID, err)
			}
			if got == nil {
				t.Fatalf("restored record %s is missing", want.ID)
			}
			if got.Seed != want.Seed || len(got.Winners) != len(want.Winners) || got.Winners[0] != want.Winners[0] {
				t.Fatalf("restored record %s = %+v, want seed %q winner %v", want.ID, got, want.Seed, want.Winners)
			}
		}
		if count, err := restored.Count(); err != nil || count != n {
			t.Fatalf("restored count = %d, %v; want %d", count, err, n)
		}
	})
}

// TestBackupRejectsTamperedSnapshot is the negative direction: a snapshot whose
// database bytes no longer match the metadata checksum must fail verification
// before a restore could overwrite live data.
func TestBackupRejectsTamperedSnapshot(t *testing.T) {
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "live", "aurora.db")
	repo, err := sqlite.NewLotteryRepository(sourcePath)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	if err := repo.Save(&lottery.LotteryRecord{
		ID: "rec-1", BlockHeight: 1, Seed: "seed", Participants: []string{"a"},
		Winners: []string{"a"}, WinnerAddresses: []string{"0x1"},
		VRFProof: fmt.Sprintf("%096x", 1), VRFOutput: fmt.Sprintf("%064x", 1),
	}); err != nil {
		t.Fatalf("save: %v", err)
	}
	_ = repo.Close()

	service := backup.NewBackupService(map[string]string{"aurora": sourcePath})
	result, err := service.Create(context.Background(), filepath.Join(dir, "snapshot"))
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	dbFile := filepath.Join(result.Dir, "aurora.db")
	data, err := os.ReadFile(dbFile)
	if err != nil {
		t.Fatalf("read backup db: %v", err)
	}
	data[len(data)/2] ^= 0xff
	if err := os.WriteFile(dbFile, data, 0o600); err != nil {
		t.Fatalf("tamper backup db: %v", err)
	}
	if err := service.Verify(context.Background(), result.Dir); err == nil {
		t.Fatal("a tampered backup verified successfully")
	}
}
