package sqlite

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/oracle"
	"github.com/stretchr/testify/require"
)

// oracleSearchRunes is the alphabet the oracle property test generates stored
// text from. It deliberately includes the LIKE wildcards, the escape character,
// quotes, spaces, non-ASCII runes and an embedded NUL: the escaping, the
// ASCII-only SQL lower() and the trigram tokenizer's NUL handling are exactly
// where an index-backed search tends to diverge from the LIKE scan.
var oracleSearchRunes = []rune("abAB09 %_\\'\"-中éü\x00")

// newSearchableSource builds a source row with a chosen creation time so the
// property test can exercise the created_at DESC, id ordering (including ties)
// without depending on the wall clock.
func newSearchableSource(id, name, typ, url string, createdAt int64) *oracle.DataSource {
	return &oracle.DataSource{
		ID: id, Name: name, Type: typ, URL: url,
		Method: "GET", Interval: 60, Enabled: true, CreatedAt: createdAt,
	}
}

func saveSearchableSource(t *testing.T, repo *OracleRepository, id, name, typ, url string, createdAt int64) {
	t.Helper()
	if err := repo.SaveSource(newSearchableSource(id, name, typ, url, createdAt)); err != nil {
		t.Fatalf("save source %q: %v", id, err)
	}
}

func generatedOracleText(t *rapid.T, label string, max int) string {
	runes := rapid.SliceOfN(rapid.SampledFrom(oracleSearchRunes), 0, max).Draw(t, label)
	return string(runes)
}

// referenceOracleSearch runs the pre-index LIKE query directly and returns the
// ids in ListSources order. It is the oracle ListMatchingSources must keep
// satisfying; the predicate is written out here instead of reusing the
// repository's constant so a change to the repository cannot silently change
// both sides of the comparison.
func referenceOracleSearch(t *rapid.T, repo *OracleRepository, term string, limit, offset int) []string {
	if limit <= 0 {
		limit = -1
	}
	if offset < 0 {
		offset = 0
	}
	like, ok := likeContains(term)
	query := `
		SELECT id FROM data_sources
		ORDER BY created_at DESC, id
		LIMIT ? OFFSET ?`
	args := []any{limit, offset}
	if ok {
		query = `
			SELECT id FROM data_sources
			WHERE lower(id) LIKE ? ESCAPE '\' OR lower(name) LIKE ? ESCAPE '\'
			   OR lower(type) LIKE ? ESCAPE '\' OR lower(url) LIKE ? ESCAPE '\'
			ORDER BY created_at DESC, id
			LIMIT ? OFFSET ?`
		args = []any{like, like, like, like, limit, offset}
	}
	rows, err := repo.GetDB().Query(query, args...)
	if err != nil {
		t.Fatalf("reference oracle search: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan source id: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate source ids: %v", err)
	}
	return ids
}

// TestOracleSearchMatchesLikeOracle pins ListMatchingSources to the LIKE scan it
// replaced for generated rows and terms. The generated terms include short and
// blank terms (which must use the fallback), wildcard and escape characters,
// non-ASCII text and stored NUL bytes (where the trigram tokenizer and LIKE
// disagree, so the candidate re-check has to drop the extra row).
func TestOracleSearchMatchesLikeOracle(t *testing.T) {
	repo, cleanup := setupOracleTestDB(t)
	defer cleanup()
	require.True(t, repo.ftsAvailable, "the oracle repository did not build its search index; the oracle would only re-test LIKE")

	var seq atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		fields := make([]string, 0, 8)
		for i := 0; i < 2; i++ {
			id := fmt.Sprintf("%s-%d", generatedOracleText(t, fmt.Sprintf("id%d", i), 8), seq.Add(1))
			name := generatedOracleText(t, fmt.Sprintf("name%d", i), 14)
			typ := generatedOracleText(t, fmt.Sprintf("type%d", i), 4)
			url := generatedOracleText(t, fmt.Sprintf("url%d", i), 12)
			createdAt := rapid.Int64Range(1, 4).Draw(t, fmt.Sprintf("created%d", i))
			if err := repo.SaveSource(newSearchableSource(id, name, typ, url, createdAt)); err != nil {
				t.Fatalf("save source %q: %v", id, err)
			}
			fields = append(fields, id, name, typ, url)
		}

		// Half the terms are substrings of stored fields (so matches exist and
		// the generated length includes 1-2 runes), the rest are arbitrary
		// generated text (so misses, wildcards and escapes are exercised too).
		var term string
		if rapid.Bool().Draw(t, "fromField") {
			field := rapid.SampledFrom(fields).Draw(t, "field")
			runes := []rune(field)
			if len(runes) > 0 {
				start := rapid.IntRange(0, len(runes)-1).Draw(t, "start")
				end := rapid.IntRange(start+1, len(runes)).Draw(t, "end")
				term = string(runes[start:end])
				if rapid.Bool().Draw(t, "caseFlip") {
					term = strings.ToUpper(term)
				}
			}
		} else {
			term = generatedOracleText(t, "term", 10)
		}

		limit := rapid.IntRange(0, 10).Draw(t, "limit")
		offset := rapid.IntRange(0, 5).Draw(t, "offset")
		want := referenceOracleSearch(t, repo, term, limit, offset)
		sources, err := repo.ListMatchingSources(term, limit, offset)
		if err != nil {
			t.Fatalf("ListMatchingSources(%q, %d, %d): %v", term, limit, offset, err)
		}
		got := make([]string, len(sources))
		for i, source := range sources {
			got[i] = source.ID
		}
		if !equalStringSlices(got, want) {
			t.Fatalf("term %q limit %d offset %d: got %v, want LIKE oracle %v", term, limit, offset, got, want)
		}
	})
}

func oracleSourceIDs(t *testing.T, repo *OracleRepository, term string, limit, offset int) []string {
	t.Helper()
	sources, err := repo.ListMatchingSources(term, limit, offset)
	if err != nil {
		t.Fatalf("ListMatchingSources(%q, %d, %d): %v", term, limit, offset, err)
	}
	ids := make([]string, len(sources))
	for i, source := range sources {
		ids[i] = source.ID
	}
	return ids
}

// TestOracleSearchReadsFTSIndex proves ListMatchingSources queries the index for
// a searchable term rather than silently taking the LIKE path (the oracle test
// cannot tell those apart when the index is correct).
func TestOracleSearchReadsFTSIndex(t *testing.T) {
	repo, cleanup := setupOracleTestDB(t)
	defer cleanup()
	saveSearchableSource(t, repo, "src-1", "needle-alpha", "json", "https://example.invalid/alpha", 1)

	if got := oracleSourceIDs(t, repo, "needle", 10, 0); !equalStringSlices(got, []string{"src-1"}) {
		t.Fatalf("search before dropping the index = %v, want [src-1]", got)
	}

	if _, err := repo.GetDB().Exec(`DROP TABLE data_sources_fts`); err != nil {
		t.Fatalf("drop oracle search index: %v", err)
	}
	if _, err := repo.ListMatchingSources("needle", 10, 0); err == nil {
		t.Fatal("a searchable term must read the FTS index, not fall back to LIKE")
	}
	// Short terms never used the index and must keep working.
	if got := oracleSourceIDs(t, repo, "ne", 10, 0); !equalStringSlices(got, []string{"src-1"}) {
		t.Fatalf("short-term fallback = %v, want [src-1]", got)
	}
}

// TestOracleSearchIndexIsUsedAndMaintained proves the repository takes the FTS
// path and that the triggers keep it in step with the table: an INSERT (and
// INSERT OR REPLACE), an UPDATE and a DELETE are all reflected in the index.
// The LIKE oracle test covers result equivalence; this one covers wiring and
// maintenance.
func TestOracleSearchIndexIsUsedAndMaintained(t *testing.T) {
	repo, cleanup := setupOracleTestDB(t)
	defer cleanup()
	require.True(t, repo.ftsAvailable, "the oracle repository did not build its search index")

	saveSearchableSource(t, repo, "src-alpha", "needle-alpha", "json", "https://example.invalid/alpha", 1)
	saveSearchableSource(t, repo, "src-other", "other-beta", "xml", "https://example.invalid/other", 2)

	// The assertion joins the live rows rather than comparing counts: SQLite
	// does not fire delete triggers for the delete phase of INSERT OR REPLACE,
	// so a stale-ish entry may remain after a replace. It cannot surface as a
	// result (the page query joins back on the base table's rowid and re-checks
	// LIKE), which the search assertions below pin; the join proves every live
	// row's indexed text is current.
	requireLiveSourceIndexRows := func(what string) {
		t.Helper()
		var rows int
		if err := repo.GetDB().QueryRow(`SELECT COUNT(*) FROM data_sources`).Scan(&rows); err != nil {
			t.Fatalf("%s: count source rows: %v", what, err)
		}
		var matched int
		if err := repo.GetDB().QueryRow(
			`SELECT COUNT(*) FROM data_sources d JOIN data_sources_fts f ON f.rowid = d.rowid
			 WHERE f.id = lower(d.id) AND f.name = lower(d.name)
			   AND f.type = lower(d.type) AND f.url = lower(d.url)`,
		).Scan(&matched); err != nil {
			t.Fatalf("%s: verify indexed text: %v", what, err)
		}
		if matched != rows {
			t.Fatalf("%s: %d of %d rows carry stale indexed text", what, rows-matched, rows)
		}
	}

	if got := oracleSourceIDs(t, repo, "needle", 10, 0); !equalStringSlices(got, []string{"src-alpha"}) {
		t.Fatalf("insert search = %v, want [src-alpha]", got)
	}
	requireLiveSourceIndexRows("after insert")

	// UpdateSource is the repository's rename path; the search must stop
	// matching the old name and start matching the new one.
	source, err := repo.GetSource("src-alpha")
	if err != nil {
		t.Fatalf("get source: %v", err)
	}
	source.Name = "replaced-gamma"
	if err := repo.UpdateSource(source); err != nil {
		t.Fatalf("update source: %v", err)
	}
	if got := oracleSourceIDs(t, repo, "needle", 10, 0); len(got) != 0 {
		t.Fatalf("old name still matches after UPDATE: %v", got)
	}
	if got := oracleSourceIDs(t, repo, "gamma", 10, 0); !equalStringSlices(got, []string{"src-alpha"}) {
		t.Fatalf("new name search = %v, want [src-alpha]", got)
	}
	requireLiveSourceIndexRows("after update")

	// SaveSource is INSERT OR REPLACE, so it exercises the delete and insert
	// triggers together.
	if err := repo.SaveSource(newSearchableSource("src-alpha", "replaced-delta", "csv", "https://example.invalid/delta", 1)); err != nil {
		t.Fatalf("replace source: %v", err)
	}
	if got := oracleSourceIDs(t, repo, "gamma", 10, 0); len(got) != 0 {
		t.Fatalf("old text still matches after INSERT OR REPLACE: %v", got)
	}
	if got := oracleSourceIDs(t, repo, "delta", 10, 0); !equalStringSlices(got, []string{"src-alpha"}) {
		t.Fatalf("replaced search = %v, want [src-alpha]", got)
	}
	requireLiveSourceIndexRows("after replace")

	if err := repo.DeleteSource("src-other"); err != nil {
		t.Fatalf("delete source: %v", err)
	}
	if got := oracleSourceIDs(t, repo, "other", 10, 0); len(got) != 0 {
		t.Fatalf("deleted row still matches: %v", got)
	}
	requireLiveSourceIndexRows("after delete")
}

// TestOracleSearchIndexBackfillsLegacyRows covers the self-bootstrap upgrade: a
// database whose sources predate the index gets the table, the triggers and all
// existing rows when the repository opens it.
func TestOracleSearchIndexBackfillsLegacyRows(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-oracle-search.db")
	db, err := sql.Open("sqlite", DSN(dbPath))
	if err != nil {
		t.Fatalf("open legacy database: %v", err)
	}
	_, err = db.Exec(`CREATE TABLE data_sources (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		url TEXT NOT NULL,
		type TEXT,
		method TEXT DEFAULT 'GET',
		headers TEXT,
		path TEXT,
		interval INTEGER DEFAULT 60,
		enabled INTEGER DEFAULT 1,
		created_at INTEGER
	)`)
	if err != nil {
		t.Fatalf("create legacy data_sources table: %v", err)
	}
	_, err = db.Exec(`INSERT INTO data_sources
		(id, name, url, type, method, headers, path, interval, enabled, created_at)
		VALUES ('legacy-src', 'Historic Marker', 'https://example.invalid/historic', 'json',
			'GET', '', '', 60, 1, 1)`)
	if err != nil {
		t.Fatalf("insert legacy source: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close legacy database: %v", err)
	}

	repo, err := NewOracleRepository(dbPath)
	if err != nil {
		t.Fatalf("open repository over legacy database: %v", err)
	}
	defer func() { _ = repo.Close() }()
	require.True(t, repo.ftsAvailable, "reopening the legacy database did not build the search index")

	if got := oracleSourceIDs(t, repo, "historic", 10, 0); !equalStringSlices(got, []string{"legacy-src"}) {
		t.Fatalf("legacy search = %v, want [legacy-src]", got)
	}
	var indexed int
	if err := repo.GetDB().QueryRow(`SELECT COUNT(*) FROM data_sources_fts`).Scan(&indexed); err != nil {
		t.Fatalf("count index rows: %v", err)
	}
	if indexed != 1 {
		t.Fatalf("backfilled index rows = %d, want 1", indexed)
	}
}

// TestOracleSearchDropsIndexFalsePositives pins the candidate re-check. The
// trigram tokenizer skips NUL bytes, so "ab\x00cd" is indexed with the trigram
// "abc" that lower(name) LIKE '%abc%' never matches. Returning that row would
// make the indexed search a superset of the scan it replaced.
func TestOracleSearchDropsIndexFalsePositives(t *testing.T) {
	repo, cleanup := setupOracleTestDB(t)
	defer cleanup()
	saveSearchableSource(t, repo, "NUL-ROW", "ab\x00cd", "json", "https://example.invalid/nul", 1)

	var candidates int
	if err := repo.GetDB().QueryRow(
		`SELECT COUNT(*) FROM data_sources_fts WHERE data_sources_fts MATCH ?`, `"abc"`,
	).Scan(&candidates); err != nil {
		t.Fatalf("probe the raw index: %v", err)
	}
	if candidates != 1 {
		t.Fatalf("raw index candidates for \"abc\" = %d, want 1 (the re-check would be inert)", candidates)
	}
	if got := oracleSourceIDs(t, repo, "abc", 10, 0); len(got) != 0 {
		t.Fatalf("indexed search returned a row the LIKE scan does not match: %v", got)
	}
}

// TestOracleSearchDenseTermFallsBackToScan covers the hybrid decision: a term
// shared by more rows than maxFTSPageMatches must still return the complete
// result set (the LIKE fallback), not the bounded probe page.
func TestOracleSearchDenseTermFallsBackToScan(t *testing.T) {
	repo, cleanup := setupOracleTestDB(t)
	defer cleanup()

	const sources = maxFTSPageMatches + 8
	for i := 0; i < sources; i++ {
		saveSearchableSource(t, repo, fmt.Sprintf("src-dense-%03d", i), "shared-marker feed", "json", "https://example.invalid/dense", int64(i+1))
	}
	got, err := repo.ListMatchingSources("shared-marker", 0, 0)
	if err != nil {
		t.Fatalf("dense oracle search: %v", err)
	}
	if len(got) != sources {
		t.Fatalf("dense search returned %d rows, want all %d", len(got), sources)
	}
}
