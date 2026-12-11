//go:build !windows

package backup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"pgregory.net/rapid"
)

// B100 ("恢复的数据库副本权限过宽"): restore staged the replacement with the
// process umask and did not tighten the hidden pre-restore copies, so a
// 0644-by-default file could expose a full database (with Oracle headers) to
// every local user. The property generates the pre-existing modes of the live
// database, the archive copies and any legacy staging directory, then asserts
// restore leaves every copy it produces owner-only while leaving the archive's
// own modes untouched.

func propertyAssertMode(t *rapid.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s mode = %o, want %o", path, got, want)
	}
}

func TestRestoreKeepsGeneratedDatabaseCopiesPrivate(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tmp, err := os.MkdirTemp("", "aurora-restore-perm-*")
		if err != nil {
			t.Fatalf("mkdtemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmp) })

		databaseCount := rapid.IntRange(1, 2).Draw(t, "databaseCount")
		names := propertyDBNames(databaseCount)
		liveMode := rapid.SampledFrom([]os.FileMode{
			0o600, 0o640, 0o644, 0o660, 0o664, 0o666,
		}).Draw(t, "liveMode")
		archiveMode := rapid.SampledFrom([]os.FileMode{
			0o600, 0o640, 0o644, 0o664, 0o666,
		}).Draw(t, "archiveMode")
		hasLegacyStaging := rapid.Bool().Draw(t, "hasLegacyStaging")
		stagingMode := rapid.SampledFrom([]os.FileMode{
			0o711, 0o750, 0o755, 0o775, 0o777,
		}).Draw(t, "stagingMode")

		dbPaths := make(map[string]string, databaseCount)
		for i, name := range names {
			live := filepath.Join(tmp, "live", name+".db")
			propertyCreateDB(t, live,
				"CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)",
				fmt.Sprintf("INSERT INTO kv (k, v) VALUES ('answer', 'live-%d')", i),
			)
			if err := os.Chmod(live, liveMode); err != nil {
				t.Fatalf("chmod live %s to %o: %v", name, liveMode, err)
			}
			dbPaths[name] = live
		}

		backupDir := filepath.Join(tmp, "backup")
		for i, name := range names {
			archive := filepath.Join(backupDir, name+".db")
			propertyCreateDB(t, archive,
				"CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)",
				fmt.Sprintf("INSERT INTO kv (k, v) VALUES ('answer', 'archive-%d')", i),
			)
			if err := os.Chmod(archive, archiveMode); err != nil {
				t.Fatalf("chmod archive %s to %o: %v", name, archiveMode, err)
			}
		}
		propertyWriteMeta(t, backupDir, names...)

		stagingDir := backupDir + ".pre_restore"
		if hasLegacyStaging {
			if err := os.Mkdir(stagingDir, 0o700); err != nil {
				t.Fatalf("create legacy staging dir: %v", err)
			}
			if err := os.Chmod(stagingDir, stagingMode); err != nil {
				t.Fatalf("chmod legacy staging dir to %o: %v", stagingMode, err)
			}
		}

		svc := NewBackupService(dbPaths)
		if err := svc.Restore(context.Background(), backupDir); err != nil {
			t.Fatalf("restore failed: %v", err)
		}

		propertyAssertMode(t, stagingDir, 0o700)
		for i, name := range names {
			staged := filepath.Join(stagingDir, name+".db")
			propertyAssertMode(t, staged, 0o600)
			propertyAssertMode(t, dbPaths[name], 0o600)
			if got, ok := propertyReadKV(t, dbPaths[name], "answer"); !ok || got != fmt.Sprintf("archive-%d", i) {
				t.Fatalf("restored %s content = %q, want archive-%d", name, got, i)
			}
			propertyAssertMode(t, filepath.Join(backupDir, name+".db"), archiveMode)
		}
		propertyAssertMode(t, filepath.Join(stagingDir, "metadata.json"), 0o600)
	})
}
