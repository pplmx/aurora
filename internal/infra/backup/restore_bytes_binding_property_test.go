package backup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// B064 ("恢复未绑定已校验字节，校验后可被替换"): Restore re-verifies the archive,
// then copies each database to its staging temp. If the archive bytes change
// between the verification and that copy, trusting the earlier check would
// bless different contents. The fix compares the hash of the bytes actually
// copied with the hash observed during verification. The property generates the
// database count, which archive entry is tampered with and how, and drives the
// production steps in order (verifiedArchiveMetadata → planRestore →
// prepareRestore) with the tamper inserted between verification and copy.
//
// Pre-fix, prepareRestore copied the archive file without the comparison, so the
// tampered branch reproduces the defect instead of proving the fix.

func propertyTamperArchive(t *rapid.T, path, tmpDir string, kind string) {
	t.Helper()
	switch kind {
	case "replace":
		swapped := filepath.Join(tmpDir, "swapped-archive.db")
		propertyCreateDB(t, swapped,
			"CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)",
			"INSERT INTO kv (k, v) VALUES ('answer', 'swapped')",
		)
		if err := os.WriteFile(path, propertyReadBytes(t, swapped), 0o600); err != nil {
			t.Fatalf("replace archive database: %v", err)
		}
	case "append":
		data := propertyReadBytes(t, path)
		junk := []byte(rapid.StringMatching(`[a-z]{1,32}`).Draw(t, "appendedBytes"))
		if err := os.WriteFile(path, append(data, junk...), 0o600); err != nil {
			t.Fatalf("append to archive database: %v", err)
		}
	case "truncate":
		data := propertyReadBytes(t, path)
		cut := rapid.IntRange(1, 16).Draw(t, "truncatedBytes")
		if cut >= len(data) {
			cut = len(data) / 2
		}
		if err := os.WriteFile(path, data[:len(data)-cut], 0o600); err != nil {
			t.Fatalf("truncate archive database: %v", err)
		}
	}
}

func TestRestoreBindsStagedCopyToVerifiedBytes(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tmp, err := os.MkdirTemp("", "aurora-restore-binding-*")
		if err != nil {
			t.Fatalf("mkdtemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmp) })

		databaseCount := rapid.IntRange(1, 3).Draw(t, "databaseCount")
		names := propertyDBNames(databaseCount)
		tamper := rapid.Bool().Draw(t, "tamperAfterVerification")
		tamperIndex := rapid.IntRange(0, databaseCount-1).Draw(t, "tamperedDatabase")
		tamperKind := rapid.SampledFrom([]string{"replace", "append", "truncate"}).Draw(t, "tamperKind")

		dbPaths := make(map[string]string, databaseCount)
		for i, name := range names {
			live := filepath.Join(tmp, "live", name+".db")
			propertyCreateDB(t, live,
				"CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)",
				fmt.Sprintf("INSERT INTO kv (k, v) VALUES ('answer', 'live-%d')", i),
			)
			dbPaths[name] = live
		}

		backupDir := filepath.Join(tmp, "backup")
		svc := NewBackupService(dbPaths)
		if _, err := svc.Create(context.Background(), backupDir); err != nil {
			t.Fatalf("create archive: %v", err)
		}

		metadata, err := svc.verifiedArchiveMetadata(context.Background(), backupDir)
		if err != nil {
			t.Fatalf("verify archive: %v", err)
		}
		operations, err := svc.planRestore(backupDir, metadata)
		if err != nil {
			t.Fatalf("plan restore: %v", err)
		}
		preRestoreDir := backupDir + ".pre_restore"
		if err := os.Mkdir(preRestoreDir, 0o700); err != nil {
			t.Fatalf("create pre-restore dir: %v", err)
		}

		if tamper {
			propertyTamperArchive(t, operations[tamperIndex].backupPath, tmp, tamperKind)
		}

		prepareErr := prepareRestore(operations, preRestoreDir)

		if tamper {
			cleanupRestoreTemps(operations)
			if prepareErr == nil {
				t.Fatalf("%s tampering of %q after verification was staged without error; "+
					"the restore copy must be bound to the verified bytes",
					tamperKind, operations[tamperIndex].name)
			}
			if !strings.Contains(prepareErr.Error(), "checksum mismatch after verification") {
				t.Fatalf("tamper error = %v, want it to name the verified-bytes checksum mismatch", prepareErr)
			}
			for i, name := range names {
				if got, ok := propertyReadKV(t, dbPaths[name], "answer"); !ok || got != fmt.Sprintf("live-%d", i) {
					t.Fatalf("%s after a refused tampered restore = %q, want live-%d", name, got, i)
				}
				if _, statErr := os.Stat(dbPaths[name] + ".tmp"); !os.IsNotExist(statErr) {
					t.Fatalf("refused restore left a staged temp beside %s (stat error %v)", name, statErr)
				}
			}
			return
		}

		if prepareErr != nil {
			t.Fatalf("pristine archive failed to stage: %v", prepareErr)
		}
		for _, op := range operations {
			sum, err := fileSHA256(op.tmpPath)
			if err != nil {
				t.Fatalf("hash staged %s: %v", op.name, err)
			}
			if sum != op.expectedChecksum {
				t.Fatalf("staged %s hash = %q, want the verified checksum %q",
					op.name, sum, op.expectedChecksum)
			}
			if _, statErr := os.Stat(op.tmpPath); statErr != nil {
				t.Fatalf("staged %s missing: %v", op.name, statErr)
			}
		}
		cleanupRestoreTemps(operations)
	})
}
