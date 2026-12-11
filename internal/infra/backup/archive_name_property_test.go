package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// generatedDatabaseName returns a hostile archive database name: a traversal
// form, an absolute-looking path, a nested path or one of the special names
// the joiner must reject. The pre-fix code joined the name onto the archive
// directory without validating it, so Verify/Restore stat'ed and opened a file
// outside the archive.
func generatedDatabaseName(t *rapid.T, label string) string {
	body := "victim-" + rapid.StringOfN(
		rapid.RuneFrom([]rune("abcdefghijklmnopqrstuvwxyz0123456789")), 1, 8, -1,
	).Draw(t, label+"Body")

	switch rapid.IntRange(0, 5).Draw(t, label+"Kind") {
	case 0:
		return strings.Repeat("../", rapid.IntRange(1, 3).Draw(t, label+"Depth")) + body
	case 1:
		return strings.Repeat(`..\`, rapid.IntRange(1, 3).Draw(t, label+"Depth")) + body
	case 2:
		return "sub/" + body
	case 3:
		return "/abs/" + body
	case 4:
		return body + "/nested"
	default:
		return []string{".", "..", ""}[rapid.IntRange(0, 2).Draw(t, label+"Special")]
	}
}

// pathWithin reports whether path stays inside root. Tests only materialise
// fixture files inside their own temporary tree; on a platform where a
// generated name escapes it, the case still asserts rejection but cannot
// simulate the pre-fix acceptance (there is no victim file to read).
func pathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// generatedArchiveDB creates a valid SQLite database with one table so the
// pre-fix verifier (file exists, has a table, checksum matches) would accept
// the archive entry.
func generatedArchiveDB(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	_, err = db.Exec("CREATE TABLE probe (id INTEGER PRIMARY KEY)")
	return err
}

// writeGeneratedArchive lays out an archive whose metadata names exactly the
// given databases and whose per-database file is valid at the path the pre-fix
// joiner would compute. Missing files are left missing.
func writeGeneratedArchive(t *rapid.T, backupDir string, names []string) {
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatalf("create archive dir: %v", err)
	}
	checksums := make(map[string]string, len(names))
	for _, name := range names {
		dbPath := filepath.Join(backupDir, name+".db")
		if !pathWithin(filepath.Dir(backupDir), dbPath) {
			continue
		}
		if err := generatedArchiveDB(dbPath); err != nil {
			t.Fatalf("create archive database for %q: %v", name, err)
		}
		sum, err := fileSHA256(dbPath)
		if err != nil {
			t.Fatalf("checksum archive database for %q: %v", name, err)
		}
		checksums[name] = sum
	}

	meta := BackupMetadata{
		Version:           "1.2",
		Timestamp:         "2026-12-11T00:00:00Z",
		Databases:         names,
		SchemaVersion:     1,
		DatabaseChecksums: checksums,
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("marshal generated metadata: %v", err)
	}
	meta.Checksum = sha256hex(raw)
	raw, err = json.MarshalIndent(meta, "", "  ")
	if err != nil {
		t.Fatalf("marshal generated metadata: %v", err)
	}
	if err := os.WriteFile(filepath.Join(backupDir, "metadata.json"), raw, 0o600); err != nil {
		t.Fatalf("write generated metadata: %v", err)
	}
}

// TestArchiveDatabaseNameNeverEscapesTheArchive covers B031/TASK-135/ISS-126:
// metadata is operator-supplied (Verify/Restore runs on whatever archive is
// passed), and the database name was joined onto the archive path without
// validation. A name like "../../host" made Verify stat, hash and open an
// arbitrary host file. The property generates traversal/absolute/special names
// and asserts both Verify and Restore reject the archive; a benign generated
// name is the positive control, so a blanket rejection cannot pass.
func TestArchiveDatabaseNameNeverEscapesTheArchive(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		root, err := os.MkdirTemp("", "aurora-archive-name-property-")
		if err != nil {
			t.Fatalf("temp dir: %v", err)
		}
		defer func() { _ = os.RemoveAll(root) }()
		backupDir := filepath.Join(root, "backup")

		// Every configured database is absent, so the only guard left between
		// the archive and an arbitrary host path is the name validation.
		service := NewBackupService(map[string]string{})

		// Positive control: a plain generated filename is accepted.
		benign := "db-" + rapid.StringOfN(
			rapid.RuneFrom([]rune("abcdefghijklmnopqrstuvwxyz0123456789")), 1, 8, -1,
		).Draw(t, "benignName")
		writeGeneratedArchive(t, backupDir, []string{benign})
		if err := service.Verify(context.Background(), backupDir); err != nil {
			t.Fatalf("benign archive name %q was rejected: %v", benign, err)
		}

		// Hostile cases share the outer root but get their own archive so the
		// positive control cannot mask a rejection.
		hostile := generatedDatabaseName(t, "hostileName")
		hostileDir := filepath.Join(root, "hostile")
		writeGeneratedArchive(t, hostileDir, []string{hostile})

		if err := service.Verify(context.Background(), hostileDir); err == nil {
			t.Fatalf("Verify accepted hostile database name %q", hostile)
		}
		if err := service.Restore(context.Background(), hostileDir); err == nil {
			t.Fatalf("Restore accepted hostile database name %q", hostile)
		}
	})
}
