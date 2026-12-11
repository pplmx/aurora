package backup

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"

	_ "modernc.org/sqlite"
)

// openWALLiveDB creates a WAL-mode database and leaves the writer connection
// open, so the generated commits stay in an uncheckpointed -wal file exactly
// like a running server. The caller must close every returned handle; until
// then the main .db snapshot alone does not contain the rows.
func openWALLiveDB(t *rapid.T, path, prefix string, rows int) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open live db %s: %v", path, err)
	}
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		_ = db.Close()
		t.Fatalf("enable WAL on %s: %v", path, err)
	}
	if _, err := db.Exec("CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)"); err != nil {
		_ = db.Close()
		t.Fatalf("create table on %s: %v", path, err)
	}
	for i := range rows {
		key := fmt.Sprintf("%s-%d", prefix, i)
		value := fmt.Sprintf("%s-value-%d-%s", prefix, i,
			rapid.StringMatching(`[a-z0-9]{1,12}`).Draw(t, fmt.Sprintf("%sValue%d", prefix, i)))
		if _, err := db.Exec("INSERT INTO kv (k, v) VALUES (?, ?)", key, value); err != nil {
			_ = db.Close()
			t.Fatalf("insert %s into %s: %v", key, path, err)
		}
	}
	return db
}

// TestRestoreUndoSnapshotIsWALComplete covers the WAL-completeness half of
// B096/ISS-108: the pre-restore safety copy was a raw .db copy, so commits that
// were still only in the live -wal file were missing from the undo snapshot —
// a rollback would have silently resurrected an older database. The property
// generates the number of databases and the rows committed to each live WAL;
// it asserts every one of those rows is present in the pre-restore archive and
// that the archive is itself verifiable with the same metadata rules Restore
// enforces.
func TestRestoreUndoSnapshotIsWALComplete(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tmp, err := os.MkdirTemp("", "aurora-restore-wal-*")
		if err != nil {
			t.Fatalf("mkdtemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmp) })

		n := rapid.IntRange(1, 3).Draw(t, "databaseCount")
		names := propertyDBNames(n)
		dstDir := filepath.Join(tmp, "dst")
		backupDir := filepath.Join(tmp, "backup")
		dbPaths := make(map[string]string, n)

		type walRow struct {
			key   string
			value string
		}
		walRows := make(map[string][]walRow, n)
		conns := make([]*sql.DB, 0, n)
		defer func() {
			for _, conn := range conns {
				_ = conn.Close()
			}
		}()

		for i, name := range names {
			live := filepath.Join(dstDir, name+".db")
			dbPaths[name] = live
			rows := rapid.IntRange(1, 4).Draw(t, "walRows"+name)
			conn := openWALLiveDB(t, live, fmt.Sprintf("wal-%d", i), rows)
			conns = append(conns, conn)

			// Record the exact committed rows so the assertion compares
			// values, not just a count: a snapshot that mixed databases
			// would still pass a row count.
			for r := range rows {
				value, ok := propertyReadKV(t, live, fmt.Sprintf("wal-%d-%d", i, r))
				if !ok {
					t.Fatalf("precondition: live %s is missing wal-%d-%d", name, i, r)
				}
				walRows[name] = append(walRows[name], walRow{
					key:   fmt.Sprintf("wal-%d-%d", i, r),
					value: value,
				})
			}
			propertyCreateDB(t, filepath.Join(backupDir, name+".db"),
				"CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)",
				fmt.Sprintf("INSERT INTO kv (k, v) VALUES ('arch-%d', 'archive-%d')", i, i),
			)
		}
		propertyWriteMeta(t, backupDir, names...)

		svc := NewBackupService(dbPaths)
		if err := svc.Restore(context.Background(), backupDir); err != nil {
			t.Fatalf("restore: %v", err)
		}

		preRestoreDir := backupDir + ".pre_restore"
		if err := svc.Verify(context.Background(), preRestoreDir); err != nil {
			t.Fatalf("pre-restore archive is not verifiable: %v; the undo copy must be a "+
				"complete archive an operator can restore", err)
		}
		for i, name := range names {
			preDB := filepath.Join(preRestoreDir, name+".db")
			if !propertyTableExists(t, preDB, "kv") {
				t.Fatalf("pre-restore snapshot for %s is not a usable database", name)
			}
			for _, row := range walRows[name] {
				got, ok := propertyReadKV(t, preDB, row.key)
				if !ok || got != row.value {
					t.Fatalf("pre-restore snapshot for %s misses wal commit kv[%s] = %q "+
						"(got %q, present %v); a raw .db copy omits frames that were only in -wal",
						name, row.key, row.value, got, ok)
				}
			}
			// The promoted destination is the archive generation, and the
			// old WAL generation must not remain readable through it.
			if got, ok := propertyReadKV(t, dbPaths[name], fmt.Sprintf("arch-%d", i)); !ok || got != fmt.Sprintf("archive-%d", i) {
				t.Fatalf("restored %s kv[arch-%d] = %q (present %v), want archive-%d",
					name, i, got, ok, i)
			}
			for _, row := range walRows[name] {
				if _, ok := propertyReadKV(t, dbPaths[name], row.key); ok {
					t.Fatalf("restored %s still exposes pre-restore row %s; a stale sidecar "+
						"replayed the old generation", name, row.key)
				}
			}
		}
	})
}

// TestRestoreRefusesGeneratedArchiveAliases covers the alias half of
// B096/ISS-108: when an archive database is a hard link or symlink to the live
// database, restore read and then overwrote the same inode — a silent
// self-restore that appeared to succeed. The property generates the database
// set and which member is aliased; it asserts the restore is refused before any
// live file is touched and that no safety copy or temp file is created.
func TestRestoreRefusesGeneratedArchiveAliases(t *testing.T) {
	for _, kind := range []string{"hardlink", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			rapid.Check(t, func(t *rapid.T) {
				tmp, err := os.MkdirTemp("", "aurora-restore-alias-*")
				if err != nil {
					t.Fatalf("mkdtemp: %v", err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(tmp) })

				n := rapid.IntRange(1, 3).Draw(t, "databaseCount")
				names := propertyDBNames(n)
				aliasIndex := rapid.IntRange(0, n-1).Draw(t, "aliasIndex")
				dstDir := filepath.Join(tmp, "dst")
				backupDir := filepath.Join(tmp, "backup")
				dbPaths := make(map[string]string, n)

				for i, name := range names {
					live := filepath.Join(dstDir, name+".db")
					dbPaths[name] = live
					propertyCreateDB(t, live,
						"CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)",
						fmt.Sprintf("INSERT INTO kv (k, v) VALUES ('answer', 'original-%d')", i),
					)
					archiveDB := filepath.Join(backupDir, name+".db")
					if i == aliasIndex {
						if kind == "hardlink" {
							if linkErr := os.Link(live, archiveDB); linkErr != nil {
								t.Skipf("hard links unavailable: %v", linkErr)
							}
						} else if linkErr := os.Symlink(live, archiveDB); linkErr != nil {
							t.Skipf("symlinks unavailable: %v", linkErr)
						}
						continue
					}
					propertyCreateDB(t, archiveDB,
						"CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)",
						fmt.Sprintf("INSERT INTO kv (k, v) VALUES ('answer', 'archive-%d')", i),
					)
				}
				propertyWriteMeta(t, backupDir, names...)

				svc := NewBackupService(dbPaths)
				restoreErr := svc.Restore(context.Background(), backupDir)
				if restoreErr == nil {
					t.Fatalf("restore accepted an archive whose %s database %q aliases the live "+
						"database; a self-restore must be refused", kind, names[aliasIndex])
				}
				wantFragment := "aliases"
				if kind == "symlink" {
					wantFragment = "not a regular file"
				}
				if !strings.Contains(restoreErr.Error(), wantFragment) {
					t.Fatalf("alias refusal error = %v, want it to name %q", restoreErr, wantFragment)
				}

				for i, name := range names {
					if got, ok := propertyReadKV(t, dbPaths[name], "answer"); !ok ||
						got != fmt.Sprintf("original-%d", i) {
						t.Fatalf("%s after refused restore = %q (present %v), want original-%d; "+
							"nothing may be promoted before every archive member is accepted",
							name, got, ok, i)
					}
				}
				if _, statErr := os.Stat(backupDir + ".pre_restore"); !os.IsNotExist(statErr) {
					t.Fatalf("refused restore created a pre-restore directory (stat error %v)", statErr)
				}
				for _, name := range names {
					if _, statErr := os.Stat(dbPaths[name] + ".tmp"); !os.IsNotExist(statErr) {
						t.Fatalf("refused restore left a temp sibling at %s.tmp", dbPaths[name])
					}
				}
			})
		})
	}
}
