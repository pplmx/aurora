package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// B097 ("备份元数据非原子写，restore 目标非原子替换"): Create used to overwrite
// the visible snapshot set and then os.WriteFile the live metadata.json, so a
// failure after promotion (or mid-write) left new databases under missing or
// truncated metadata — the previous good set was gone. Restore likewise used to
// copy straight over the live file. The properties generate the database count,
// the post-promotion failure point and the restore-preparation failure, and
// assert the visible set is only ever replaced by a complete, verifiable
// generation.

var (
	errPropertyPromotion     = errors.New("injected snapshot promotion failure")
	errPropertyMetadataWrite = errors.New("injected metadata write failure")
	errPropertyRestoreCopy   = errors.New("injected restore copy sync failure")
)

// propertyAssertNoVisibleTemps rejects any temp or rollback entry left in a
// backup directory: a failed run must not leave a file that looks like a
// complete part of the set.
func propertyAssertNoVisibleTemps(t *rapid.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read backup dir %s: %v", dir, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".tmp") || strings.HasPrefix(name, createRollbackPrefix) {
			t.Fatalf("backup dir %s still contains transient entry %q after the run", dir, name)
		}
	}
}

func propertyReadBytes(t *rapid.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

// TestCreateKeepsThePreviousVerifiedSetOnGeneratedFailure drives a second
// Create over an existing backup set with a failure injected at a generated
// post-promotion point. The invariant is either a complete new generation or
// the exact previous one; never a mixture.
func TestCreateKeepsThePreviousVerifiedSetOnGeneratedFailure(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tmp, err := os.MkdirTemp("", "aurora-create-atomicity-*")
		if err != nil {
			t.Fatalf("mkdtemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmp) })

		databaseCount := rapid.IntRange(1, 3).Draw(t, "databaseCount")
		names := propertyDBNames(databaseCount)
		failIndex := rapid.IntRange(0, databaseCount-1).Draw(t, "failIndex")
		failurePoint := rapid.SampledFrom([]string{"promote", "metadata", "none"}).Draw(t, "failurePoint")

		dbPaths := make(map[string]string, databaseCount)
		for i, name := range names {
			live := filepath.Join(tmp, "live", name+".db")
			propertyCreateDB(t, live,
				"CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)",
				fmt.Sprintf("INSERT INTO kv (k, v) VALUES ('answer', 'previous-%d')", i),
			)
			dbPaths[name] = live
		}

		output := filepath.Join(tmp, "out")
		svc := NewBackupService(dbPaths)
		if _, err := svc.Create(context.Background(), output); err != nil {
			t.Fatalf("initial Create: %v", err)
		}
		previousDB := make(map[string][]byte, databaseCount)
		for _, name := range names {
			previousDB[name] = propertyReadBytes(t, filepath.Join(output, name+".db"))
		}
		previousMeta := propertyReadBytes(t, filepath.Join(output, "metadata.json"))

		// Move every live database to a new generation so a mixed set is
		// detectable from its content, not only from timestamps.
		for i, name := range names {
			propertyCreateDB(t, dbPaths[name],
				fmt.Sprintf("UPDATE kv SET v = 'next-%d' WHERE k = 'answer'", i))
		}

		switch failurePoint {
		case "promote":
			calls := 0
			svc.renameFn = func(src, dst string) error {
				calls++
				if calls == failIndex+1 {
					return errPropertyPromotion
				}
				return os.Rename(src, dst)
			}
		case "metadata":
			svc.writeFileFn = func(path string, data []byte, perm os.FileMode) error {
				// Simulate a short write at the metadata temp target: the bytes
				// reach the filesystem, then the call reports failure.
				truncated := data[:len(data)/2]
				if err := os.WriteFile(path, truncated, perm); err != nil {
					return err
				}
				return errPropertyMetadataWrite
			}
		}

		_, createErr := svc.Create(context.Background(), output)

		if failurePoint == "none" {
			if createErr != nil {
				t.Fatalf("Create without injection failed: %v", createErr)
			}
			if err := svc.Verify(context.Background(), output); err != nil {
				t.Fatalf("new generation does not verify: %v", err)
			}
			propertyAssertNewGeneration(t, output, names)
			propertyAssertNoVisibleTemps(t, output)
			return
		}

		wantErr := errPropertyPromotion
		if failurePoint == "metadata" {
			wantErr = errPropertyMetadataWrite
		}
		if !errors.Is(createErr, wantErr) {
			t.Fatalf("%s failure error = %v, want the injected error", failurePoint, createErr)
		}
		if err := svc.Verify(context.Background(), output); err != nil {
			t.Fatalf("previous generation no longer verifies after a %s failure: %v", failurePoint, err)
		}
		for _, name := range names {
			if got, want := propertyReadBytes(t, filepath.Join(output, name+".db")), previousDB[name]; string(got) != string(want) {
				t.Fatalf("%s after a %s failure differs from the previous verified snapshot", name, failurePoint)
			}
		}
		if got := propertyReadBytes(t, filepath.Join(output, "metadata.json")); string(got) != string(previousMeta) {
			t.Fatalf("metadata.json after a %s failure differs from the previous commit record", failurePoint)
		}
		for i, name := range names {
			if got, ok := propertyReadKV(t, dbPaths[name], "answer"); !ok || got != fmt.Sprintf("next-%d", i) {
				t.Fatalf("live database %s = %q (present %v) after a failed backup, want next-%d; "+
					"Create must not touch live sources", name, got, ok, i)
			}
		}
		propertyAssertNoVisibleTemps(t, output)
	})
}

// propertyAssertNewGeneration checks the successful branch: every visible
// snapshot is the new source content and metadata's recorded hashes match the
// bytes actually stored.
func propertyAssertNewGeneration(t *rapid.T, output string, names []string) {
	t.Helper()
	raw := propertyReadBytes(t, filepath.Join(output, "metadata.json"))
	var metadata BackupMetadata
	if err := json.Unmarshal(raw, &metadata); err != nil {
		t.Fatalf("new metadata is not valid JSON: %v", err)
	}
	for i, name := range names {
		got, ok := propertyReadKV(t, filepath.Join(output, name+".db"), "answer")
		if !ok || got != fmt.Sprintf("next-%d", i) {
			t.Fatalf("backed-up %s = %q (present %v), want next-%d", name, got, ok, i)
		}
		sum, err := fileSHA256(filepath.Join(output, name+".db"))
		if err != nil {
			t.Fatalf("hash %s: %v", name, err)
		}
		if metadata.DatabaseChecksums[name] != sum {
			t.Fatalf("metadata checksum for %s = %q, want the stored bytes' hash %q",
				name, metadata.DatabaseChecksums[name], sum)
		}
	}
}

// TestRestorePreparationFailureLeavesLiveSetIntact covers the other half of
// B097: the replacement file was an incomplete copy written directly over the
// live database. The property fails the durable sync of the staged restore copy
// and asserts every live database still holds its previous content with no
// replacement temp left behind.
func TestRestorePreparationFailureLeavesLiveSetIntact(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tmp, err := os.MkdirTemp("", "aurora-restore-prep-*")
		if err != nil {
			t.Fatalf("mkdtemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmp) })

		databaseCount := rapid.IntRange(1, 3).Draw(t, "databaseCount")
		names := propertyDBNames(databaseCount)
		failIndex := rapid.IntRange(0, databaseCount-1).Draw(t, "failIndex")

		dbPaths := make(map[string]string, databaseCount)
		for i, name := range names {
			live := filepath.Join(tmp, "live", name+".db")
			propertyCreateDB(t, live,
				"CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)",
				fmt.Sprintf("INSERT INTO kv (k, v) VALUES ('answer', 'current-%d')", i),
			)
			dbPaths[name] = live
		}

		backupDir := filepath.Join(tmp, "backup")
		for i, name := range names {
			propertyCreateDB(t, filepath.Join(backupDir, name+".db"),
				"CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)",
				fmt.Sprintf("INSERT INTO kv (k, v) VALUES ('answer', 'archive-%d')", i),
			)
		}
		propertyWriteMeta(t, backupDir, names...)

		svc := NewBackupService(dbPaths)
		originalSync := syncFileFn
		syncFileFn = func(f *os.File) error {
			if strings.HasSuffix(f.Name(), filepath.Join("live", names[failIndex])+".db.tmp") {
				return errPropertyRestoreCopy
			}
			return originalSync(f)
		}
		defer func() { syncFileFn = originalSync }()

		err = svc.Restore(context.Background(), backupDir)
		if !errors.Is(err, errPropertyRestoreCopy) {
			t.Fatalf("restore error = %v, want the injected staged-copy sync failure", err)
		}
		for i, name := range names {
			got, ok := propertyReadKV(t, dbPaths[name], "answer")
			if !ok || got != fmt.Sprintf("current-%d", i) {
				t.Fatalf("%s after a failed restore = %q (present %v), want current-%d; "+
					"an incomplete staged copy must never replace the live database", name, got, ok, i)
			}
			if _, statErr := os.Stat(dbPaths[name] + ".tmp"); !os.IsNotExist(statErr) {
				t.Fatalf("failed restore left a replacement temp beside %s (stat error %v)", name, statErr)
			}
		}
		if err := svc.Verify(context.Background(), backupDir); err != nil {
			t.Fatalf("archive was modified by the failed restore: %v", err)
		}
	})
}
