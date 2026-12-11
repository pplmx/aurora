package sqlite

import (
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

// I23's second half (phase 1 properties): the FTS index has two independent
// DDL sources — migrations 000010-000012 and ensureFTSTable in search.go. The
// schema-equivalence test in internal/infra/migrate proves the databases those
// paths build agree; this file pins the sources themselves. It parses the real
// migration files, renders the same objects with ensureFTSTable for all seven
// search tables, and requires the normalized DDL to be identical object by
// object (the virtual table plus its _ai/_ad/_au triggers). A change to one
// side that is not mirrored in the other fails with both statements quoted.
//
// The check is text-level on purpose: comparing generated objects to what
// SQLite stores would let ensureFTSTable and sqlite_master drift together from
// the migration files, because the migration only stores what it was given.

// ftsSearchIndexes is every FTS index the self-bootstrap path installs. The
// list is explicit so the test cannot silently cover fewer surfaces; when a
// repository gains a search index, add it here (the migrate-package
// equivalence test fails anyway if the new table is not in migrations).
var ftsSearchIndexes = []ftsTable{
	lotterySearch.index,
	tokenSearch.index,
	nftSearch.index,
	oracleSearch.index,
	votingSessionSearch.index,
	votingCandidateSearch.index,
	votingVoterSearch.index,
}

var ftsTriggerSuffixes = []string{"_ai", "_ad", "_au"}

var (
	migrationVirtualTablePattern = regexp.MustCompile(`(?is)CREATE\s+VIRTUAL\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-z0-9_]+)\s+USING\s+fts5\s*\(.*?\)\s*;`)
	migrationTriggerPattern      = regexp.MustCompile(`(?is)CREATE\s+TRIGGER\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-z0-9_]+)\s+AFTER\s+(?:INSERT|DELETE|UPDATE)\s+ON\s+[a-z0-9_]+\s+BEGIN\s+.*?END\s*;`)
)

// migrationFTSDDL is one parsed statement and the file it came from, so a
// failure names the migration to edit rather than only the object.
type migrationFTSDDL struct {
	SQL  string
	File string
}

// migrationsDirectory resolves the repository's migrations/ directory from
// this source file; tests must not depend on the process working directory.
func migrationsDirectory(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	require.True(t, ok, "runtime.Caller must resolve this test file")
	return filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "migrations"))
}

// parseMigrationFTSDDL extracts every fts5 virtual table and maintenance
// trigger declared by the up migrations. Reading all migrations (not only
// 000010-000012) means a future search-index migration that the runtime does
// not create is caught as an extra object instead of being ignored.
func parseMigrationFTSDDL(t *testing.T) (tables, triggers map[string]migrationFTSDDL) {
	t.Helper()
	dir := migrationsDirectory(t)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err, "read migrations directory")

	tables = make(map[string]migrationFTSDDL)
	triggers = make(map[string]migrationFTSDDL)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err, "read migration %s", name)
		for _, match := range migrationVirtualTablePattern.FindAllStringSubmatch(string(body), -1) {
			object, objectName := match[0], match[1]
			require.NotContains(t, tables, objectName,
				"%s declares the fts5 virtual table %s twice", name, objectName)
			tables[objectName] = migrationFTSDDL{SQL: object, File: name}
		}
		for _, match := range migrationTriggerPattern.FindAllStringSubmatch(string(body), -1) {
			object, objectName := match[0], match[1]
			require.NotContains(t, triggers, objectName,
				"%s declares the trigger %s twice", name, objectName)
			triggers[objectName] = migrationFTSDDL{SQL: object, File: name}
		}
	}
	require.NotEmpty(t, tables, "no fts5 virtual tables found in %s/*.up.sql", dir)
	require.NotEmpty(t, triggers, "no FTS maintenance triggers found in %s/*.up.sql", dir)
	return tables, triggers
}

// normalizeFTSDDL is the text normalization shared by both sides of the
// comparison: trim, drop a trailing semicolon and the IF NOT EXISTS clause
// (SQLite stores CREATE ... without it, the files spell it), collapse
// whitespace, and fold case. The statements contain no meaningful
// case-sensitive tokens, so folding the whole statement is safe here.
func normalizeFTSDDL(raw string) string {
	text := strings.TrimSpace(raw)
	text = strings.TrimSuffix(text, ";")
	text = regexp.MustCompile(`(?i)\bIF\s+NOT\s+EXISTS\b`).ReplaceAllString(text, "")
	text = regexp.MustCompile(`\s+`).ReplaceAllString(text, " ")
	return strings.ToLower(strings.TrimSpace(text))
}

// generatedFTSDDL renders one index with ensureFTSTable against a throwaway
// table that only carries the indexed columns. The trigger bodies the helper
// installs depend only on the base table and column names, not on the base
// table's own DDL, so a stub is enough and keeps the test about trigger and
// virtual-table text.
func generatedFTSDDL(t *testing.T, index ftsTable) map[string]string {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "fts.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	columnDDL := make([]string, len(index.columns))
	for i, column := range index.columns {
		columnDDL[i] = column + " TEXT"
	}
	_, err = db.Exec("CREATE TABLE " + index.base + " (" + strings.Join(columnDDL, ", ") + ")")
	require.NoError(t, err)
	require.NoError(t, ensureFTSTable(db, index), "ensureFTSTable(%s)", index.base)

	names := append([]string{index.name()}, prefixedTriggers(index)...)
	objects := make(map[string]string, len(names))
	for _, name := range names {
		var sqlText string
		err := db.QueryRow(
			`SELECT sql FROM sqlite_master WHERE name = ? AND type IN ('table', 'trigger')`, name,
		).Scan(&sqlText)
		require.NoError(t, err, "generated object %s is missing from sqlite_master", name)
		objects[name] = normalizeFTSDDL(sqlText)
	}
	return objects
}

func prefixedTriggers(index ftsTable) []string {
	names := make([]string, 0, len(ftsTriggerSuffixes))
	for _, suffix := range ftsTriggerSuffixes {
		names = append(names, index.name()+suffix)
	}
	return names
}

func sortedKeys[V any](objects map[string]V) []string {
	keys := make([]string, 0, len(objects))
	for key := range objects {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// TestFTSMigrationDDLMatchesEnsureFTSTable is the direct drift guard: for all
// seven search tables, the virtual table and each of the three trigger
// statements in the migration files must be the same normalized DDL the Go
// generator installs.
func TestFTSMigrationDDLMatchesEnsureFTSTable(t *testing.T) {
	migratedTables, migratedTriggers := parseMigrationFTSDDL(t)
	require.Len(t, ftsSearchIndexes, 7, "I23 covers seven search surfaces")

	seen := make(map[string]bool, len(ftsSearchIndexes))
	for _, index := range ftsSearchIndexes {
		name := index.name()
		require.False(t, seen[name], "ftsSearchIndexes lists %s twice", name)
		seen[name] = true

		generated := generatedFTSDDL(t, index)

		migratedTable, ok := migratedTables[name]
		require.True(t, ok, "migrations must declare the fts5 virtual table %s", name)
		require.Equal(t, normalizeFTSDDL(migratedTable.SQL), generated[name],
			"FTS virtual table %s drifted between %s and ensureFTSTable\n  migration: %s\n  generator: %s",
			name, migratedTable.File, migratedTable.SQL, generated[name])

		for _, triggerName := range prefixedTriggers(index) {
			migratedTrigger, ok := migratedTriggers[triggerName]
			require.True(t, ok, "migrations must declare the trigger %s", triggerName)
			require.Equal(t, normalizeFTSDDL(migratedTrigger.SQL), generated[triggerName],
				"FTS trigger %s drifted between %s and ensureFTSTable\n  migration: %s\n  generator: %s",
				triggerName, migratedTrigger.File, migratedTrigger.SQL, generated[triggerName])
		}
	}

	expectedTables := make(map[string]bool, len(ftsSearchIndexes))
	expectedTriggers := make(map[string]bool, len(ftsSearchIndexes)*len(ftsTriggerSuffixes))
	for _, index := range ftsSearchIndexes {
		expectedTables[index.name()] = true
		for _, triggerName := range prefixedTriggers(index) {
			expectedTriggers[triggerName] = true
		}
	}
	// The reverse direction: an FTS object in a migration that the runtime
	// bootstrap does not create is the same drift seen from the other side.
	require.Equal(t, sortedKeys(expectedTables), sortedKeys(migratedTables),
		"migration fts5 virtual tables and ensureFTSTable's indexes differ")
	require.Equal(t, sortedKeys(expectedTriggers), sortedKeys(migratedTriggers),
		"migration FTS triggers and ensureFTSTable's triggers differ")
}
