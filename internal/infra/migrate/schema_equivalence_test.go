package migrate

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/pplmx/aurora/internal/infra/blockchain"
	"github.com/pplmx/aurora/internal/infra/events"
	"github.com/pplmx/aurora/internal/infra/sqlite"
	"github.com/pplmx/aurora/internal/infra/store"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

// I23 (phase 1 properties): a database built by the numbered migrations and a
// database built by the runtime self-bootstrap must end with the same schema.
//
// The earlier coverage was behavioural: it applied the real migrations, poked
// a few named objects, and exercised 000010-000012 up/down/up. This file makes
// I23 structural instead: it dumps every sqlite_master object from both
// creation paths, normalizes the DDL, and requires that every object both
// paths own is identical (name, type and normalized SQL — including the seven
// FTS5 virtual tables, their 35 shadow tables and the 21 maintenance
// triggers). Objects only one path creates are enumerated in the allowlists
// below with a reason; an unexpected one-sided object, a SQL drift in a shared
// object, or a stale allowlist entry fails the test. Nothing is ignored
// silently.
//
// The tests use two paths the product really runs:
//   - migrations: `aurora migrate up` / the operator upgrade path;
//   - self-bootstrap: what internal/app/container.Open does on a first start,
//     opened here in the same order (cmd/api and the desktop never migrate by
//     default).
//
// The file pins migrations 000010-000012 (the FTS index DDL); a later schema
// migration must revisit it, which is the point: the two maintenance paths
// cannot drift unnoticed.

// schemaObject is one row of sqlite_master with its DDL normalized for
// comparison. Auto-created objects (sqlite_autoindex_*) have no SQL text, so
// their SQL stays empty and only their name/type participate.
type schemaObject struct {
	Type string
	Name string
	SQL  string
}

func schemaKey(object schemaObject) string { return object.Type + ":" + object.Name }

var (
	whitespaceRunPattern = regexp.MustCompile(`\s+`)
	ifNotExistsPattern   = regexp.MustCompile(`(?i)\bIF\s+NOT\s+EXISTS\b`)
	quotedIdentifier     = regexp.MustCompile(`"([A-Za-z_][A-Za-z0-9_]*)"`)
)

// normalizeSchemaSQL reduces DDL to the form both creation paths execute
// identically. The normalization is deliberately narrow:
//
//   - whitespace runs collapse to one space: the Go generator indents with
//     tabs while the migration files use newlines and four spaces;
//   - "IF NOT EXISTS" is dropped: the generator and the files spell it in
//     different places, and SQLite itself drops it when it rewrites DDL;
//   - double quotes around a bare identifier are dropped: ALTER TABLE ...
//     RENAME in migration 000009 stores the rebuilt session_vote_claims as
//     CREATE TABLE "session_vote_claims", while a directly created table has
//     no quotes. SQLite treats both identically; keeping the quote would make
//     the comparison depend on which route rebuilt the table;
//   - trailing semicolons are dropped (the generator omits the one the
//     migration files carry);
//   - ASCII case is folded outside string literals. Single-quoted literals —
//     FTS5 tokenizer options and DEFAULT values — keep their exact spelling so
//     a changed default cannot hide behind case folding.
//
// This is a comparison normalization, not a parse: two DDL statements that
// differ semantically cannot collapse to the same normalized text, but this
// code relies on SQLite accepting the original DDL (which the migration path
// proves by applying it).
func normalizeSchemaSQL(raw string) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	text = strings.TrimSuffix(text, ";")
	text = ifNotExistsPattern.ReplaceAllString(text, "")
	text = quotedIdentifier.ReplaceAllString(text, "$1")
	text = whitespaceRunPattern.ReplaceAllString(text, " ")
	return strings.TrimSpace(foldSQLCase(text))
}

// foldSQLCase lowercases ASCII outside single-quoted literals. Schema DDL is
// ASCII here; SQLite identifiers are case-insensitive, but string literal
// values are not, so those are preserved.
func foldSQLCase(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	inLiteral := false
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if inLiteral {
			out.WriteByte(ch)
			if ch != '\'' {
				continue
			}
			if i+1 < len(text) && text[i+1] == '\'' { // escaped quote: ''
				out.WriteByte(text[i+1])
				i++
				continue
			}
			inLiteral = false
			continue
		}
		switch {
		case ch == '\'':
			inLiteral = true
			out.WriteByte(ch)
		case ch >= 'A' && ch <= 'Z':
			out.WriteByte(ch + ('a' - 'A'))
		default:
			out.WriteByte(ch)
		}
	}
	return out.String()
}

// dumpSchema reads every object sqlite_master exposes. sql is COALESCEd
// because implicit indexes are rows too; they still have to match by name and
// parent, which is why they are never removed from the dump.
func dumpSchema(t *testing.T, dbPath string) map[string]schemaObject {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	rows, err := db.Query(`SELECT type, name, COALESCE(sql, '') FROM sqlite_master ORDER BY type, name`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()

	objects := make(map[string]schemaObject)
	for rows.Next() {
		var object schemaObject
		require.NoError(t, rows.Scan(&object.Type, &object.Name, &object.SQL))
		key := schemaKey(object)
		require.NotContains(t, objects, key, "sqlite_master returned a duplicate object")
		object.SQL = normalizeSchemaSQL(object.SQL)
		objects[key] = object
	}
	require.NoError(t, rows.Err())
	require.NotEmpty(t, objects, "schema dump is empty, the comparison would be vacuous")
	return objects
}

// applyMigrations builds a database through the numbered migrations only: the
// `aurora migrate up` path and the operator upgrade path.
func applyMigrations(t *testing.T, dbPath string) {
	t.Helper()
	m, err := New(dbPath, realMigrationsDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })
	version, err := m.Up(0)
	require.NoError(t, err)
	require.Equal(t, uint(12), version, "I23's FTS assertions pin migrations 000010-000012")
}

// bootstrapSelfSchema opens the storage-facing part of the composition root
// (internal/app/container.Open) on dbPath, in the order that function opens
// it: shared pool, lottery, voting, NFT, token, event store, replay
// protection, blockchain ledger, oracle. No migration runs here — this is the
// API/desktop first-start path.
func bootstrapSelfSchema(t *testing.T, dbPath string) {
	t.Helper()
	db, err := store.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	lotteryRepo, err := sqlite.NewLotteryRepository(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = lotteryRepo.Close() })

	// The voting repository shares the composition root's handle and has no
	// Close of its own.
	_, err = sqlite.NewVotingRepository(db)
	require.NoError(t, err)

	nftRepo, err := sqlite.NewNFTRepository(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = nftRepo.Close() })

	tokenRepo, err := sqlite.NewTokenRepository(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tokenRepo.Close() })

	eventStore, err := events.NewSQLiteEventStore(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = eventStore.Close() })

	replay, err := events.NewSQLiteReplayProtection(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = replay.Close() })

	_, err = blockchain.NewWithDB(db)
	require.NoError(t, err)

	oracleRepo, err := sqlite.NewOracleRepository(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = oracleRepo.Close() })
}

// applyMigrationsOver runs the real migrations against an already-opened
// database (the upgrade path), without assuming it is empty.
func applyMigrationsOver(t *testing.T, dbPath string) {
	t.Helper()
	m, err := New(dbPath, realMigrationsDir())
	require.NoError(t, err)
	version, err := m.Up(0)
	require.NoError(t, err)
	require.Equal(t, uint(12), version)
	require.NoError(t, m.Close())
}

// ftsSearchTables are the seven base tables that own a trigram search index.
// Both creation paths must produce the virtual table, its five fts5 shadow
// tables and its three maintenance triggers; this is the core of I23 because
// migrations 000010-000012 and ensureFTSTable are independent DDL sources.
var ftsSearchTables = []string{
	"lottery_records",
	"tokens",
	"nfts",
	"data_sources",
	"voting_sessions",
	"candidates",
	"voters",
}

var ftsShadowTableSuffixes = []string{"_data", "_idx", "_content", "_docsize", "_config"}

// assertFTSSchemaComplete proves the dump really contains every derived search
// object both paths are supposed to own, so a passing equivalence test cannot
// be an empty-set comparison.
func assertFTSSchemaComplete(t *testing.T, objects map[string]schemaObject) {
	t.Helper()
	for _, base := range ftsSearchTables {
		index := base + "_fts"
		virtualTable, ok := objects["table:"+index]
		require.True(t, ok, "schema must contain the %s FTS5 virtual table", index)
		require.Contains(t, virtualTable.SQL, "create virtual table "+index+" using fts5")
		for _, suffix := range ftsShadowTableSuffixes {
			require.Contains(t, objects, "table:"+index+suffix,
				"schema must contain the fts5 shadow table %s%s", index, suffix)
		}
		for _, suffix := range []string{"_ai", "_ad", "_au"} {
			require.Contains(t, objects, "trigger:"+index+suffix,
				"schema must contain the %s%s maintenance trigger", index, suffix)
		}
	}
}

// assertNoDuplicateObjects is a secondary guard: SQLite enforces schema-name
// uniqueness, so the primary "no leftover objects" check is the full-schema
// equality, but this line fails loudly if a future driver or a manual schema
// edit ever produced a duplicate row.
func assertNoDuplicateObjects(t *testing.T, dbPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	rows, err := db.Query(`SELECT type, name, COUNT(*) FROM sqlite_master GROUP BY type, name HAVING COUNT(*) > 1`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var duplicates []string
	for rows.Next() {
		var objectType, name string
		var count int
		require.NoError(t, rows.Scan(&objectType, &name, &count))
		duplicates = append(duplicates, fmt.Sprintf("%s:%s appears %d times", objectType, name, count))
	}
	require.NoError(t, rows.Err())
	require.Empty(t, duplicates, "sqlite_master must not contain duplicate objects")
}

// schemaAllowlist names the objects one creation path owns and the other does
// not, with the reason. Both maps are exact: an allowlisted object that no
// longer appears one-sided fails the test, so the lists cannot rot into a
// blanket "ignore differences" switch.
type schemaAllowlist struct {
	migrationOnly     map[string]string
	selfBootstrapOnly map[string]string
}

// migrationOnlyObjects are created by migrations and never by the runtime
// self-bootstrap. Three kinds: the migration runner's own bookkeeping, the
// legacy token_transfers table, and block-ledger indexes the chain runtime
// does not create.
var migrationOnlyObjects = map[string]string{
	"table:schema_migrations":                  "migration runner bookkeeping (ensureVersionTable), exists only after a migrate run",
	"index:version_unique":                     "migration runner's explicit unique index on schema_migrations(version)",
	"table:token_transfers":                    "v1.2 transfer-history table owned by migration 000002; no repository reads or writes it",
	"index:idx_token_transfers_token":          "index on the migration-owned token_transfers table",
	"index:idx_token_transfers_from":           "index on the migration-owned token_transfers table",
	"index:idx_token_transfers_to":             "index on the migration-owned token_transfers table",
	"index:sqlite_autoindex_token_transfers_1": "implicit index of token_transfers' TEXT PRIMARY KEY, created with the table",
	"index:idx_blocks_height":                  "migration 000001 ledger index; blockchain.NewWithDB creates the blocks table but no indexes",
	"index:idx_blocks_hash":                    "migration 000001 ledger index; blockchain.NewWithDB creates the blocks table but no indexes",
	"index:idx_blocks_created_at":              "migration 000001 ledger index; blockchain.NewWithDB creates the blocks table but no indexes",
}

// selfBootstrapOnlyObjects are created by the runtime self-bootstrap and never
// by migrations. Two kinds: tables owned by the event store/replay protection
// (documented in infra/events: no migration creates them), and repository-owned
// read-path pagination indexes added after migration 000012 was written.
var selfBootstrapOnlyObjects = map[string]string{
	"table:events":                            "audit event store table owned by infra/events.NewSQLiteEventStore; infra/events documents that no migration creates it",
	"index:idx_events_type":                   "index on the self-bootstrap-owned events table",
	"index:idx_events_module":                 "index on the self-bootstrap-owned events table",
	"index:idx_events_agg":                    "index on the self-bootstrap-owned events table",
	"index:idx_events_timestamp":              "index on the self-bootstrap-owned events table",
	"index:idx_events_agg_ts":                 "composite history index on the self-bootstrap-owned events table",
	"index:idx_events_agg_type_ts":            "composite history index on the self-bootstrap-owned events table",
	"index:sqlite_autoindex_events_1":         "implicit index of events' TEXT PRIMARY KEY, created with the table",
	"table:pending_events":                    "durable outbox table owned by infra/events.NewSQLiteEventStore; no migration creates it",
	"index:idx_pending_next":                  "index on the self-bootstrap-owned pending_events table",
	"index:sqlite_autoindex_pending_events_1": "implicit index of pending_events' TEXT PRIMARY KEY, created with the table",
	"table:nonces":                            "replay-protection table owned by infra/events.NewSQLiteReplayProtection; no migration creates it",
	"index:sqlite_autoindex_nonces_1":         "implicit index of nonces' composite PRIMARY KEY, created with the table",
	"index:idx_candidates_page":               "voting repository read-path pagination index; migrations stopped at 000012, every repository open recreates it",
	"index:idx_sessions_created":              "voting repository read-path pagination index; migrations stopped at 000012, every repository open recreates it",
	"index:idx_sessions_page":                 "voting repository read-path pagination index; migrations stopped at 000012, every repository open recreates it",
	"index:idx_voters_page":                   "voting repository read-path pagination index; migrations stopped at 000012, every repository open recreates it",
	"index:idx_oracle_sources_created":        "oracle repository read-path pagination index; migrations stopped at 000012, every repository open recreates it",
	"index:idx_oracle_sources_page":           "oracle repository read-path pagination index; migrations stopped at 000012, every repository open recreates it",
}

// assertSchemaEquivalent compares every sqlite_master object of the migration
// path against the self-bootstrap path. Shared objects must have identical
// normalized DDL; one-sided objects must be allowlisted with a non-empty
// reason and must still be one-sided (a stale entry fails). All problems are
// reported together with the exact object and SQL.
func assertSchemaEquivalent(t *testing.T, migrated, bootstrapped map[string]schemaObject, allow schemaAllowlist) {
	t.Helper()
	var problems []string
	usedMigrationOnly := make(map[string]bool, len(allow.migrationOnly))
	usedSelfBootstrapOnly := make(map[string]bool, len(allow.selfBootstrapOnly))

	shared := 0
	for key, migratedObject := range migrated {
		bootstrappedObject, ok := bootstrapped[key]
		if !ok {
			reason, allowed := allow.migrationOnly[key]
			switch {
			case !allowed:
				problems = append(problems, fmt.Sprintf(
					"object only the migration path creates (not allowlisted): %s\n  SQL: %s",
					key, migratedObject.SQL))
			case strings.TrimSpace(reason) == "":
				problems = append(problems, fmt.Sprintf("allowlist entry %s has no reason", key))
			default:
				usedMigrationOnly[key] = true
			}
			continue
		}
		if migratedObject.SQL != bootstrappedObject.SQL {
			problems = append(problems, fmt.Sprintf(
				"DDL drift for %s:\n  migrations: %s\n  bootstrap:  %s",
				key, migratedObject.SQL, bootstrappedObject.SQL))
		}
		shared++
	}
	for key, bootstrappedObject := range bootstrapped {
		if _, ok := migrated[key]; ok {
			continue
		}
		reason, allowed := allow.selfBootstrapOnly[key]
		switch {
		case !allowed:
			problems = append(problems, fmt.Sprintf(
				"object only the self-bootstrap path creates (not allowlisted): %s\n  SQL: %s",
				key, bootstrappedObject.SQL))
		case strings.TrimSpace(reason) == "":
			problems = append(problems, fmt.Sprintf("allowlist entry %s has no reason", key))
		default:
			usedSelfBootstrapOnly[key] = true
		}
	}
	for key := range allow.migrationOnly {
		if !usedMigrationOnly[key] {
			problems = append(problems, fmt.Sprintf(
				"stale migration-only allowlist entry %s: the object is no longer migration-only", key))
		}
	}
	for key := range allow.selfBootstrapOnly {
		if !usedSelfBootstrapOnly[key] {
			problems = append(problems, fmt.Sprintf(
				"stale self-bootstrap-only allowlist entry %s: the object is no longer self-bootstrap-only", key))
		}
	}
	require.NotZero(t, shared, "the two schemas share no objects, the comparison would be vacuous")
	if len(problems) > 0 {
		sort.Strings(problems)
		t.Fatalf("I23 schema equivalence failed with %d problem(s):\n%s",
			len(problems), strings.Join(problems, "\n"))
	}
}

// TestMigratedAndSelfBootstrappedSchemasAreEquivalent is the I23 invariant:
// the two documented creation paths own the same schema for every object both
// of them create.
func TestMigratedAndSelfBootstrappedSchemasAreEquivalent(t *testing.T) {
	dir := t.TempDir()
	migratedPath := filepath.Join(dir, "migrated.db")
	bootstrappedPath := filepath.Join(dir, "bootstrapped.db")

	applyMigrations(t, migratedPath)
	bootstrapSelfSchema(t, bootstrappedPath)

	migrated := dumpSchema(t, migratedPath)
	bootstrapped := dumpSchema(t, bootstrappedPath)

	assertFTSSchemaComplete(t, migrated)
	assertFTSSchemaComplete(t, bootstrapped)
	assertNoDuplicateObjects(t, migratedPath)
	assertNoDuplicateObjects(t, bootstrappedPath)
	assertSchemaEquivalent(t, migrated, bootstrapped, schemaAllowlist{
		migrationOnly:     migrationOnlyObjects,
		selfBootstrapOnly: selfBootstrapOnlyObjects,
	})
}

// TestMigrationsOverSelfBootstrapConverge covers the upgrade of a database
// that was already created by the runtime: applying migrations 1..12 must add
// everything the migration path owns without altering or losing anything the
// repositories created. Only the documented self-bootstrap-only objects may
// remain one-sided.
func TestMigrationsOverSelfBootstrapConverge(t *testing.T) {
	dir := t.TempDir()
	migratedPath := filepath.Join(dir, "migrated.db")
	bootstrappedPath := filepath.Join(dir, "bootstrapped-then-migrated.db")

	applyMigrations(t, migratedPath)
	bootstrapSelfSchema(t, bootstrappedPath)
	applyMigrationsOver(t, bootstrappedPath)

	migrated := dumpSchema(t, migratedPath)
	converged := dumpSchema(t, bootstrappedPath)

	assertFTSSchemaComplete(t, migrated)
	assertFTSSchemaComplete(t, converged)
	assertNoDuplicateObjects(t, bootstrappedPath)
	// The migration-only objects must now exist on the bootstrapped database
	// too; assertSchemaEquivalent with an empty migration allowlist proves it
	// object by object, and these named checks make the intent readable.
	for _, key := range []string{
		"table:schema_migrations",
		"index:version_unique",
		"table:token_transfers",
		"index:idx_blocks_hash",
	} {
		require.Contains(t, converged, key, "applying migrations to a bootstrapped database must add %s", key)
	}
	assertSchemaEquivalent(t, migrated, converged, schemaAllowlist{
		selfBootstrapOnly: selfBootstrapOnlyObjects,
	})
}

// TestMigrationsUpDownUpIsIdempotent covers the second half of I23: rolling
// back each FTS migration and re-applying it returns the exact schema the
// database started with, with no duplicate, lost or leftover objects.
func TestMigrationsUpDownUpIsIdempotent(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "aurora.db")
	m, err := New(dbPath, realMigrationsDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })

	version, err := m.Up(0)
	require.NoError(t, err)
	require.Equal(t, uint(12), version)
	baseline := dumpSchema(t, dbPath)
	assertFTSSchemaComplete(t, baseline)
	assertNoDuplicateObjects(t, dbPath)

	cases := []struct {
		name          string
		steps         int
		wantVersion   uint
		droppedIndex  string
		keptBaseTable string
	}{
		{"000012", 1, 11, "data_sources_fts", "data_sources"},
		{"000011", 2, 10, "tokens_fts", "tokens"},
		{"000010", 3, 9, "lottery_records_fts", "lottery_records"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			version, err := m.Down(tc.steps)
			require.NoError(t, err)
			require.Equal(t, tc.wantVersion, version)

			rolledBack := dumpSchema(t, dbPath)
			// The derived index and its triggers are gone, the rows are not.
			require.NotContains(t, rolledBack, "table:"+tc.droppedIndex)
			require.NotContains(t, rolledBack, "trigger:"+tc.droppedIndex+"_ai")
			require.Contains(t, rolledBack, "table:"+tc.keptBaseTable)

			version, err = m.Up(0)
			require.NoError(t, err)
			require.Equal(t, uint(12), version)
			reapplied := dumpSchema(t, dbPath)
			require.Equal(t, baseline, reapplied, "up/down/up must restore the exact schema")
			assertFTSSchemaComplete(t, reapplied)
			assertNoDuplicateObjects(t, dbPath)
		})
	}

	// An Up at head is a no-op, not a second copy of the schema.
	version, err = m.Up(0)
	require.NoError(t, err)
	require.Equal(t, uint(12), version)
	require.Equal(t, baseline, dumpSchema(t, dbPath), "Up at head must not change the schema")
}
