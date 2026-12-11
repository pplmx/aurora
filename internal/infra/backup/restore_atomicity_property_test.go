package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// restoreFailureInjector returns a removeSidecarFn that fails exactly once,
// immediately after one generated database has been promoted. That is the
// mid-restore window B103 closed: some live databases have already been
// renamed over, the rest have not, and the error path must undo the promoted
// ones instead of leaving the installation on mixed generations.
func restoreFailureInjector(t *rapid.T, failDest string) func(string) error {
	t.Helper()
	fired := false
	return func(path string) error {
		if !fired && strings.HasPrefix(path, failDest) {
			fired = true
			return errors.New("injected post-promotion sidecar cleanup failure")
		}
		return os.Remove(path)
	}
}

// TestMultiDatabaseRestoreIsAllOrNothing covers B103: a multi-database
// restore promoted files one by one and, when a later step failed, left the
// already-replaced databases at their new generation while the others stayed
// old — a split-brain install that returned an error but had still destroyed
// the previous state. The property generates the number of databases, which
// one has no pre-existing file, and the promotion step where the failure is
// injected; it asserts a failed restore leaves every live path exactly as it
// was (including removing a database that did not exist before) and that a
// success restores every archive.
func TestMultiDatabaseRestoreIsAllOrNothing(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tmp, err := os.MkdirTemp("", "aurora-restore-atomicity-*")
		if err != nil {
			t.Fatalf("mkdtemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmp) })

		n := rapid.IntRange(2, 4).Draw(t, "databaseCount")
		names := propertyDBNames(n)
		failIndex := rapid.IntRange(0, n-1).Draw(t, "failIndex")
		newIndex := rapid.IntRange(-1, n-1).Draw(t, "newIndex")
		injectFailure := rapid.Bool().Draw(t, "injectFailure")

		dstDir := filepath.Join(tmp, "dst")
		backupDir := filepath.Join(tmp, "backup")
		dbPaths := make(map[string]string, n)
		for i, name := range names {
			live := filepath.Join(dstDir, name+".db")
			dbPaths[name] = live
			if i != newIndex {
				propertyCreateDB(t, live,
					"CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)",
					fmt.Sprintf("INSERT INTO kv (k, v) VALUES ('answer', 'original-%d')", i),
				)
			}
			propertyCreateDB(t, filepath.Join(backupDir, name+".db"),
				"CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)",
				fmt.Sprintf("INSERT INTO kv (k, v) VALUES ('answer', 'archive-%d')", i),
			)
		}
		propertyWriteMeta(t, backupDir, names...)

		svc := NewBackupService(dbPaths)
		if injectFailure {
			svc.removeSidecarFn = restoreFailureInjector(t, filepath.Join(dstDir, names[failIndex]+".db"))
		}

		restoreErr := svc.Restore(context.Background(), backupDir)
		if injectFailure {
			if restoreErr == nil {
				t.Fatalf("restore with an injected failure after promoting %q reported success",
					names[failIndex])
			}
			if !strings.Contains(restoreErr.Error(), "rolled back") {
				t.Fatalf("failed restore error = %v, want it to report the rollback", restoreErr)
			}
			for i, name := range names {
				live := dbPaths[name]
				if i == newIndex {
					if _, statErr := os.Stat(live); !os.IsNotExist(statErr) {
						t.Fatalf("rollback left a database that did not exist before the restore: %s", live)
					}
					continue
				}
				if got, ok := propertyReadKV(t, live, "answer"); !ok || got != fmt.Sprintf("original-%d", i) {
					t.Fatalf("%s after a rolled-back restore = %q (present %v), want original-%d; "+
						"a failed multi-database restore must not leave a partially promoted set",
						name, got, ok, i)
				}
			}
		} else {
			if restoreErr != nil {
				t.Fatalf("restore without injection failed: %v", restoreErr)
			}
			for i, name := range names {
				if got, ok := propertyReadKV(t, dbPaths[name], "answer"); !ok || got != fmt.Sprintf("archive-%d", i) {
					t.Fatalf("%s after successful restore = %q (present %v), want archive-%d",
						name, got, ok, i)
				}
			}
		}

		// Neither outcome may leave a replacement temp beside a live database.
		for _, name := range names {
			if _, statErr := os.Stat(dbPaths[name] + ".tmp"); !os.IsNotExist(statErr) {
				t.Fatalf("restore left a temp sibling at %s.tmp (stat error %v)", dbPaths[name], statErr)
			}
		}
		// The archive itself is read-only input: it must be unchanged.
		for i, name := range names {
			if got, ok := propertyReadKV(t, filepath.Join(backupDir, name+".db"), "answer"); !ok ||
				got != fmt.Sprintf("archive-%d", i) {
				t.Fatalf("archive %s was modified: kv[answer] = %q (present %v)", name, got, ok)
			}
		}
	})
}
