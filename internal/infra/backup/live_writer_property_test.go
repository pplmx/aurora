package backup

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	_ "modernc.org/sqlite"

	"github.com/pplmx/aurora/internal/infra/sqlite"
)

// liveWriterProbeTimeout is how long the test waits after starting a backup
// before releasing the writer lock. It is a correctness check, not a race
// margin: a correct backup cannot complete while another connection holds an
// EXCLUSIVE lock on a rollback-journal database, so it must still be in flight
// when the probe fires. The old bare-DSN implementation failed instantly and
// is therefore already done (with an error) at that point.
const liveWriterProbeTimeout = 20 * time.Millisecond

// TestCreateToleratesGeneratedLiveWriterLoad is the generated form of the
// B099 defect. Backup opens the source with sqlite.DSN (busy_timeout=5000);
// the pre-fix build used a bare DSN whose busy timeout is 0, so a source that
// another process held the write lock on failed immediately with
// "database is locked".
//
// The property generates the committed row count and values, then parks a
// dedicated writer connection in an EXCLUSIVE transaction (the lock state
// during a writer's commit critical section, and the one a zero-timeout reader
// cannot wait out). A bare-DSN probe asserts that the lock is really held and
// would fail the old reader. The backup must still be running while the lock
// is held, then complete once the writer commits - not fail busy - and its
// archive must carry every row committed before the live transaction, exactly.
// WAL mode is intentionally not used: readers there do not block on a writer,
// so it cannot distinguish the fixed DSN from the broken one.
func TestCreateToleratesGeneratedLiveWriterLoad(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tmp, err := os.MkdirTemp("", "aurora-live-writer-*")
		if err != nil {
			t.Fatalf("mkdtemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmp) })

		// Rollback-journal mode is the production default (store.Open/the
		// repositories never switch to WAL); VACUUM INTO against it needs a
		// shared read lock, which an EXCLUSIVE writer denies.
		live := filepath.Join(tmp, "live", "aurora.db")
		if err := os.MkdirAll(filepath.Dir(live), 0o755); err != nil {
			t.Fatalf("mkdir live: %v", err)
		}
		seed, err := sql.Open("sqlite", sqlite.DSN(live))
		if err != nil {
			t.Fatalf("open seed db: %v", err)
		}
		if _, err := seed.Exec("CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)"); err != nil {
			_ = seed.Close()
			t.Fatalf("create table: %v", err)
		}
		rows := rapid.IntRange(1, 25).Draw(t, "rows")
		expected := make(map[string]string, rows)
		for i := range rows {
			key := fmt.Sprintf("row-%02d", i)
			value := fmt.Sprintf("%s-%s", key,
				rapid.StringMatching(`[a-z0-9]{1,16}`).Draw(t, fmt.Sprintf("value%d", i)))
			if _, err := seed.Exec("INSERT INTO kv (k, v) VALUES (?, ?)", key, value); err != nil {
				_ = seed.Close()
				t.Fatalf("insert %s: %v", key, err)
			}
			expected[key] = value
		}
		if err := seed.Close(); err != nil {
			t.Fatalf("close seed db: %v", err)
		}

		// The live writer: BEGIN EXCLUSIVE is SQLite's exclusive lock state,
		// the phase during which a commit excludes every other reader. The
		// inserted row stays uncommitted while the backup starts, so the
		// archive must not expose a half-visible write.
		writer, err := sql.Open("sqlite", sqlite.DSN(live))
		if err != nil {
			t.Fatalf("open writer: %v", err)
		}
		defer func() { _ = writer.Close() }()
		writer.SetMaxOpenConns(1)
		conn, err := writer.Conn(context.Background())
		if err != nil {
			t.Fatalf("pin writer connection: %v", err)
		}
		defer func() { _ = conn.Close() }()
		if _, err := conn.ExecContext(context.Background(), "BEGIN EXCLUSIVE"); err != nil {
			t.Fatalf("begin exclusive: %v", err)
		}
		committed := false
		defer func() {
			if !committed {
				_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			}
		}()
		inflightKey := "inflight-" + rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(t, "inflightKey")
		if _, err := conn.ExecContext(context.Background(),
			"INSERT INTO kv (k, v) VALUES (?, ?)", inflightKey, "uncommitted"); err != nil {
			t.Fatalf("insert inflight row: %v", err)
		}

		// Fixture precondition: with the bare DSN the old code used, any read
		// now fails immediately. This proves the generated case really holds
		// the lock that made the unhardened backup fail, instead of trusting
		// that BEGIN EXCLUSIVE does what the test claims.
		probe, err := sql.Open("sqlite", live)
		if err != nil {
			t.Fatalf("open bare probe: %v", err)
		}
		var probeCount int
		probeErr := probe.QueryRow("SELECT COUNT(*) FROM kv").Scan(&probeCount)
		_ = probe.Close()
		if probeErr == nil {
			t.Fatalf("fixture: a bare-DSN read succeeded (%d rows) while the writer held "+
				"BEGIN EXCLUSIVE; the case cannot exercise the busy path", probeCount)
		}
		if !strings.Contains(probeErr.Error(), "database is locked") &&
			!strings.Contains(probeErr.Error(), "SQLITE_BUSY") {
			t.Fatalf("fixture: bare-DSN read failed with %v, want SQLITE_BUSY", probeErr)
		}

		svc := NewBackupService(map[string]string{"aurora": live})
		output := filepath.Join(tmp, "snapshot")
		type createResult struct {
			result *BackupResult
			err    error
		}
		done := make(chan createResult, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		go func() {
			result, err := svc.Create(ctx, output)
			done <- createResult{result: result, err: err}
		}()

		// The backup must be waiting on the live writer, not finished: with the
		// fixed DSN it blocks until the lock is released; with the old bare DSN
		// it would already have returned the busy error.
		select {
		case res := <-done:
			t.Fatalf("backup against a live writer returned before the lock was "+
				"released: err=%v; a zero-busy-timeout source open fails instantly "+
				"instead of waiting", res.err)
		case <-time.After(liveWriterProbeTimeout):
		}

		if _, err := conn.ExecContext(context.Background(), "COMMIT"); err != nil {
			t.Fatalf("commit live writer: %v", err)
		}
		committed = true

		var res createResult
		select {
		case res = <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("backup did not finish after the live writer committed")
		}
		if res.err != nil {
			if strings.Contains(res.err.Error(), "database is locked") ||
				strings.Contains(res.err.Error(), "SQLITE_BUSY") {
				t.Fatalf("backup failed with the live-writer busy error instead of "+
					"waiting for the writer: %v", res.err)
			}
			t.Fatalf("backup with a live writer: %v", res.err)
		}
		if res.result == nil || res.result.Dir == "" {
			t.Fatalf("backup result = %+v", res.result)
		}
		if err := svc.Verify(context.Background(), res.result.Dir); err != nil {
			t.Fatalf("backup created against a live writer does not verify: %v", err)
		}

		// Every row committed before the live transaction must be present with
		// its exact value; the uncommitted row may or may not be in the point-
		// in-time snapshot, but a torn/partial database fails the read or the
		// value comparison. A snapshot missing committed rows is the B094 class
		// regression and must not come back through this path either.
		snapshot, err := sql.Open("sqlite", filepath.Join(res.result.Dir, "aurora.db"))
		if err != nil {
			t.Fatalf("open snapshot: %v", err)
		}
		defer func() { _ = snapshot.Close() }()
		for key, want := range expected {
			var got string
			if err := snapshot.QueryRow("SELECT v FROM kv WHERE k = ?", key).Scan(&got); err != nil {
				t.Fatalf("snapshot is missing committed row %s: %v", key, err)
			}
			if got != want {
				t.Fatalf("snapshot row %s = %q, want committed %q", key, got, want)
			}
		}
		var extra int
		if err := snapshot.QueryRow("SELECT COUNT(*) FROM kv WHERE k LIKE 'inflight-%'").Scan(&extra); err != nil {
			t.Fatalf("count inflight rows in snapshot: %v", err)
		}
		if extra > 1 {
			t.Fatalf("snapshot exposes %d inflight rows, want at most the one the writer committed", extra)
		}
	})
}
