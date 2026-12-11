package sqlite_test

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pplmx/aurora/internal/domain/lottery"
	"github.com/pplmx/aurora/internal/infra/migrate"
	"github.com/pplmx/aurora/internal/infra/sqlite"
)

// bulkMigrationDir resolves the repository's migrations/ directory from this
// source file's location, like internal/infra/migrate's tests do.
func bulkMigrationDir() string {
	_, thisFile, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "migrations"))
}

func bulkMigrationRecords(n int) []*lottery.LotteryRecord {
	records := make([]*lottery.LotteryRecord, n)
	for i := range records {
		number := fmt.Sprintf("%03d", i)
		records[i] = &lottery.LotteryRecord{
			ID:              "Migrated-ID-" + number,
			BlockHeight:     int64(i + 1),
			Seed:            "Migrated-Marker-" + number,
			Participants:    []string{"Alice_" + number, "中-" + number},
			Winners:         []string{"winner-" + number},
			WinnerAddresses: []string{lottery.NameToAddress("alice" + number)},
			VRFProof:        "0xproof-" + number,
			VRFOutput:       "0xoutput-" + number,
			VRFPublicKey:    "public-key-" + number,
			Timestamp:       1_700_000_000 + int64(i),
			Verified:        i%2 == 0,
		}
		if i%4 == 3 {
			records[i].VRFPublicKey = ""
		}
	}
	return records
}

func bulkMigrationRowCounts(t *testing.T, db *sql.DB) (base, indexed int) {
	t.Helper()
	require.NoError(t, db.QueryRow(
		`SELECT (SELECT COUNT(*) FROM lottery_records), (SELECT COUNT(*) FROM lottery_records_fts)`,
	).Scan(&base, &indexed))
	return base, indexed
}

func bulkMigrationTriggerCount(t *testing.T, db *sql.DB) int {
	t.Helper()
	var triggers int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND name LIKE 'lottery_records_fts_%'`,
	).Scan(&triggers))
	return triggers
}

func bulkMigrationSearchIDs(t *testing.T, repo *sqlite.LotteryRepository, term string) []string {
	t.Helper()
	records, err := repo.ListMatching(term, 0, 0)
	require.NoError(t, err)
	ids := make([]string, len(records))
	for i, record := range records {
		ids[i] = record.ID
	}
	return ids
}

// assertBulkMigrationIndexIntact checks the invariant every schema path must
// leave behind: one index row per stored draw, the three maintenance triggers,
// and a search that reads the index and returns every imported draw.
func assertBulkMigrationIndexIntact(t *testing.T, repo *sqlite.LotteryRepository, want int) {
	t.Helper()
	base, indexed := bulkMigrationRowCounts(t, repo.GetDB())
	assert.Equal(t, want, base, "stored draws")
	assert.Equal(t, base, indexed, "one index row per base row")
	assert.Equal(t, 3, bulkMigrationTriggerCount(t, repo.GetDB()), "the three maintenance triggers")
	ids := bulkMigrationSearchIDs(t, repo, "migrated-marker")
	assert.Len(t, ids, want, "the index search must return every imported draw")
	assert.Len(t, bulkMigrationSearchIDs(t, repo, "中"), want, "non-ASCII search through the index")
}

// TestBulkSaveBatchOnMigratedDatabase applies the real migrations, imports one
// bulk chunk, then rolls the three search-index migrations back and lets the
// repository self-bootstrap the index again before replaying them. The rows
// must survive every step, the index must stay 1:1, and the bulk commit must
// leave the schema migration 000010 installs.
func TestBulkSaveBatchOnMigratedDatabase(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "migrated.db")
	migrator, err := migrate.New(dbPath, bulkMigrationDir())
	require.NoError(t, err)
	version, err := migrator.Up(0)
	require.NoError(t, err)
	require.Equal(t, uint(12), version, "the checkout's migrations end at 000012")
	require.NoError(t, migrator.Close())

	repo, err := sqlite.NewLotteryRepository(dbPath)
	require.NoError(t, err)
	records := bulkMigrationRecords(32)
	require.NoError(t, repo.SaveBatch(records))
	assertBulkMigrationIndexIntact(t, repo, len(records))
	require.NoError(t, repo.Close())

	// Rolling 000010-12 back drops the search indexes. Reopening the repository
	// self-bootstraps the lottery index and backfills the stored draws, which is
	// the upgrade path a reverted binary or an older database takes.
	migrator, err = migrate.New(dbPath, bulkMigrationDir())
	require.NoError(t, err)
	version, err = migrator.Down(3)
	require.NoError(t, err)
	require.Equal(t, uint(9), version)
	require.NoError(t, migrator.Close())

	db, err := sql.Open("sqlite", sqlite.DSN(dbPath))
	require.NoError(t, err)
	var ftsTables int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'lottery_records_fts'`,
	).Scan(&ftsTables))
	assert.Zero(t, ftsTables, "000010's rollback drops the index")
	require.NoError(t, db.Close())

	repo, err = sqlite.NewLotteryRepository(dbPath)
	require.NoError(t, err)
	assertBulkMigrationIndexIntact(t, repo, len(records))
	require.NoError(t, repo.Close())

	// Replaying the migrations over a bootstrapped database must be idempotent:
	// the CREATE IF NOT EXISTS DDL keeps the existing objects and the backfill
	// finds no missing rowid.
	migrator, err = migrate.New(dbPath, bulkMigrationDir())
	require.NoError(t, err)
	version, err = migrator.Up(0)
	require.NoError(t, err)
	require.Equal(t, uint(12), version)
	require.NoError(t, migrator.Close())

	repo, err = sqlite.NewLotteryRepository(dbPath)
	require.NoError(t, err)
	assertBulkMigrationIndexIntact(t, repo, len(records))
	require.NoError(t, repo.Close())
}

// TestBulkSaveBatchOnBootstrappedDatabaseThenMigrations pins the other order:
// a fresh install that never ran migrations (the API/desktop self-bootstrap
// path) imports through the bulk path, and the later migration run over those
// objects changes neither the data nor the index.
func TestBulkSaveBatchOnBootstrappedDatabaseThenMigrations(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "bootstrapped.db")
	migrator, err := migrate.New(dbPath, bulkMigrationDir())
	require.NoError(t, err)
	version, err := migrator.Up(9)
	require.NoError(t, err)
	require.Equal(t, uint(9), version, "stop before the search-index migrations")
	require.NoError(t, migrator.Close())

	repo, err := sqlite.NewLotteryRepository(dbPath)
	require.NoError(t, err)
	records := bulkMigrationRecords(32)
	require.NoError(t, repo.SaveBatch(records))
	assertBulkMigrationIndexIntact(t, repo, len(records))
	require.NoError(t, repo.Close())

	migrator, err = migrate.New(dbPath, bulkMigrationDir())
	require.NoError(t, err)
	version, err = migrator.Up(0)
	require.NoError(t, err)
	require.Equal(t, uint(12), version, "000010-12 apply over the bootstrapped objects")
	require.NoError(t, migrator.Close())

	repo, err = sqlite.NewLotteryRepository(dbPath)
	require.NoError(t, err)
	assertBulkMigrationIndexIntact(t, repo, len(records))
	require.NoError(t, repo.Close())
}
