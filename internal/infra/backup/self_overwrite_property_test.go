package backup

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// aliasSpelling returns one path spelling that names the same live database as
// livePath: the path itself, a "./" form, a "sub/.." form, a symlink to the
// file, a path through a symlinked directory, a hard link, or a relative path
// from the test's working directory. B092's dangerous alias was the plain
// directory-vs-./data spelling; the others pin that os.SameFile, not string
// equality, is what guards the live file.
func aliasSpelling(t *rapid.T, root, livePath string, variant int) (string, error) {
	base := filepath.Base(livePath)
	switch variant {
	case 1:
		return filepath.Dir(livePath) + string(os.PathSeparator) + "." + string(os.PathSeparator) + base, nil
	case 2:
		sub := filepath.Join(filepath.Dir(livePath), "sub")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			return "", err
		}
		return filepath.Join(sub, "..", base), nil
	case 3:
		if runtime.GOOS == "windows" {
			return livePath, nil
		}
		link := filepath.Join(root, "link-"+base)
		if err := os.Symlink(livePath, link); err != nil {
			return "", err
		}
		return link, nil
	case 4:
		if runtime.GOOS == "windows" {
			return livePath, nil
		}
		linkDir := filepath.Join(root, "linkdir")
		if err := os.Symlink(filepath.Dir(livePath), linkDir); err != nil {
			return "", err
		}
		return filepath.Join(linkDir, base), nil
	case 5:
		link := filepath.Join(root, "hard-"+base)
		if err := os.Link(livePath, link); err != nil {
			return "", err
		}
		return link, nil
	case 6:
		workDir, err := os.Getwd()
		if err != nil {
			return "", err
		}
		return filepath.Rel(workDir, livePath)
	default:
		return livePath, nil
	}
}

// makeLiveDB creates the live database with a marker row and returns its path.
func makeLiveDB(t *rapid.T, dir string) string {
	livePath := filepath.Join(dir, "aurora.db")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create live dir: %v", err)
	}
	db, err := sql.Open("sqlite", livePath)
	if err != nil {
		t.Fatalf("open live db: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec("CREATE TABLE test (id INTEGER PRIMARY KEY, v TEXT NOT NULL)"); err != nil {
		t.Fatalf("create live schema: %v", err)
	}
	if _, err := db.Exec("INSERT INTO test (id, v) VALUES (42, 'LIVE')"); err != nil {
		t.Fatalf("insert live marker: %v", err)
	}
	return livePath
}

// liveMarkerCount opens path read-only and counts the marker row.
func liveMarkerCount(path string) (int, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = db.Close() }()
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM test WHERE id = 42 AND v = 'LIVE'").Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// TestCreateRefusesEveryAliasOfTheLiveDatabase covers B092/ISS-071/TASK-079:
// running `backup create` with an output directory that holds the live
// database used to truncate that database to zero bytes and report success.
// The property generates path spellings of the same live file — including
// symlink, directory-symlink and hard-link aliases — and asserts the backup is
// refused with an explicit alias error, while a distinct output directory
// still succeeds and both the live marker and the backup set stay intact.
func TestCreateRefusesEveryAliasOfTheLiveDatabase(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		root, err := os.MkdirTemp("", "aurora-self-overwrite-property-")
		if err != nil {
			t.Fatalf("temp dir: %v", err)
		}
		defer func() { _ = os.RemoveAll(root) }()

		dataDir := filepath.Join(root, "data")
		livePath := makeLiveDB(t, dataDir)
		before, err := liveMarkerCount(livePath)
		if err != nil {
			t.Fatalf("read live marker before backup: %v", err)
		}
		if before != 1 {
			t.Fatalf("live marker before backup = %d, want 1", before)
		}

		variant := rapid.IntRange(0, 6).Draw(t, "aliasVariant")
		aliasPath, err := aliasSpelling(t, root, livePath, variant)
		if err != nil {
			t.Fatalf("build alias spelling %d: %v", variant, err)
		}
		service := NewBackupService(map[string]string{"aurora": aliasPath})

		// The output directory is the live database's own directory: the
		// derived <name>.db destination is (an alias of) the source.
		if _, err := service.Create(context.Background(), dataDir); err == nil {
			t.Fatalf("Create into the live database's directory via alias variant %d (%q) succeeded, want refusal", variant, aliasPath)
		} else if !strings.Contains(err.Error(), "into itself") {
			t.Fatalf("Create refusal for alias variant %d = %v, want an 'into itself' error", variant, err)
		}
		after, err := liveMarkerCount(livePath)
		if err != nil {
			t.Fatalf("read live marker after refused backup: %v", err)
		}
		if after != 1 {
			t.Fatalf("refused backup damaged the live database: marker count %d, want 1", after)
		}

		// Positive control: the same aliased source backed up into a distinct
		// directory must still work, so the refusal is not a blanket failure.
		output := filepath.Join(root, "backup")
		if _, err := service.Create(context.Background(), output); err != nil {
			t.Fatalf("Create into a distinct directory via alias variant %d failed: %v", variant, err)
		}
		if err := service.Verify(context.Background(), output); err != nil {
			t.Fatalf("Verify of the positive-control backup failed: %v", err)
		}
		backupMarker, err := liveMarkerCount(filepath.Join(output, "aurora.db"))
		if err != nil {
			t.Fatalf("read backup marker: %v", err)
		}
		if backupMarker != 1 {
			t.Fatalf("backup marker count = %d, want 1", backupMarker)
		}
		finalMarker, err := liveMarkerCount(livePath)
		if err != nil {
			t.Fatalf("read live marker after successful backup: %v", err)
		}
		if finalMarker != 1 {
			t.Fatalf("a successful backup damaged the live database: marker count %d, want 1", finalMarker)
		}
	})
}
