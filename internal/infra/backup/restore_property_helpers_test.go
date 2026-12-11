package backup

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"

	"pgregory.net/rapid"

	_ "modernc.org/sqlite"
)

// propertyCreateDB creates a SQLite database at path with the given statements
// applied. It mirrors newDB but takes rapid.T, because each generated case owns
// its own temporary tree and the helpers cannot assume *testing.T.
func propertyCreateDB(t *rapid.T, path string, statements ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() { _ = db.Close() }()
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("exec %q on %s: %v", statement, path, err)
		}
	}
}

// propertyWriteMeta writes a legacy-format metadata.json (no per-database
// checksums, which Verify still accepts) describing exactly names. Restore
// validates the archive set against the running configuration, so the set must
// match the service under test.
func propertyWriteMeta(t *rapid.T, dir string, names ...string) {
	t.Helper()
	meta := BackupMetadata{
		Version:       "1.2",
		Timestamp:     "2026-04-30T00:00:00Z",
		Databases:     names,
		SchemaVersion: 1,
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("marshal metadata: %v", err)
	}
	meta.Checksum = sha256hex(raw)
	raw, err = json.MarshalIndent(meta, "", "  ")
	if err != nil {
		t.Fatalf("marshal metadata: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), raw, 0o644); err != nil {
		t.Fatalf("write metadata: %v", err)
	}
}

// propertyReadKV reads kv[k] from a database, reporting whether the row
// exists. A read error is a case failure: the generated state must always leave
// a readable database behind.
func propertyReadKV(t *rapid.T, path, key string) (string, bool) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() { _ = db.Close() }()
	var value string
	if err := db.QueryRow("SELECT v FROM kv WHERE k = ?", key).Scan(&value); err != nil {
		if err == sql.ErrNoRows {
			return "", false
		}
		t.Fatalf("read kv[%s] from %s: %v", key, path, err)
	}
	return value, true
}

// propertyTableExists reports whether the database has the kv table, which
// distinguishes "file replaced with the archive" from "file left untouched by a
// refused restore".
func propertyTableExists(t *rapid.T, path, table string) bool {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() { _ = db.Close() }()
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&count); err != nil {
		t.Fatalf("inspect %s: %v", path, err)
	}
	return count == 1
}

// propertyDBNames returns the first n of a fixed name pool. Fixed names keep
// promotions ordered predictably (planRestore sorts the configured set), so a
// generated failure index names a concrete database.
func propertyDBNames(n int) []string {
	return []string{"alpha", "beta", "gamma", "delta"}[:n]
}
