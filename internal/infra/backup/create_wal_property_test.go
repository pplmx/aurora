package backup

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"pgregory.net/rapid"

	_ "modernc.org/sqlite"
)

// TestCreateSnapshotIncludesEveryWALCommit covers B094/ISS-082: Create used a
// best-effort `PRAGMA wal_checkpoint(TRUNCATE)` followed by a bare copy of the
// .db file. A busy/partial checkpoint result was ignored, so a live server
// whose recent commits (including the schema) were still only in -wal produced
// a backup that silently missed them. The property generates several live WAL
// databases with distinguishable committed rows, keeps the writers open so the
// frames stay uncheckpointed, and asserts the archive contains every one of
// those exact rows and verifies as a complete backup set.
func TestCreateSnapshotIncludesEveryWALCommit(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tmp, err := os.MkdirTemp("", "aurora-create-wal-*")
		if err != nil {
			t.Fatalf("mkdtemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmp) })

		n := rapid.IntRange(1, 3).Draw(t, "databaseCount")
		names := propertyDBNames(n)
		dbPaths := make(map[string]string, n)
		type walRow struct {
			key   string
			value string
		}
		expected := make(map[string][]walRow, n)
		conns := make([]*sql.DB, 0, n)
		defer func() {
			for _, conn := range conns {
				_ = conn.Close()
			}
		}()

		for i, name := range names {
			live := filepath.Join(tmp, "live", name+".db")
			dbPaths[name] = live
			rows := rapid.IntRange(1, 5).Draw(t, "walRows"+name)
			conn := openWALLiveDB(t, live, fmt.Sprintf("wal-%d", i), rows)
			conns = append(conns, conn)
			for r := range rows {
				key := fmt.Sprintf("wal-%d-%d", i, r)
				value, ok := propertyReadKV(t, live, key)
				if !ok {
					t.Fatalf("precondition: live %s is missing %s", name, key)
				}
				expected[name] = append(expected[name], walRow{key: key, value: value})
			}
		}

		output := filepath.Join(tmp, "backup")
		svc := NewBackupService(dbPaths)
		if _, err := svc.Create(context.Background(), output); err != nil {
			t.Fatalf("create backup: %v", err)
		}
		if err := svc.Verify(context.Background(), output); err != nil {
			t.Fatalf("created backup does not verify: %v; a snapshot missing WAL frames is "+
				"not a complete backup", err)
		}

		for _, name := range names {
			archiveDB := filepath.Join(output, name+".db")
			for _, row := range expected[name] {
				got, ok := propertyReadKV(t, archiveDB, row.key)
				if !ok || got != row.value {
					t.Fatalf("backup of %s misses committed WAL row kv[%s] = %q "+
						"(got %q, present %v); a checkpoint-then-copy backup omits frames "+
						"that were still in -wal", name, row.key, row.value, got, ok)
				}
			}
			// VACUUM INTO writes a single self-contained database; a sidecar
			// next to the archive would mean the backup depends on frames it
			// did not carry.
			for _, suffix := range []string{"-wal", "-shm", "-journal"} {
				if _, statErr := os.Stat(archiveDB + suffix); !os.IsNotExist(statErr) {
					t.Fatalf("backup %s left a %s sidecar; the archive must be "+
						"self-contained", name, suffix)
				}
			}
		}
	})
}
