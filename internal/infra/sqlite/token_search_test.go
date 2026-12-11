package sqlite

import (
	"database/sql"
	"encoding/base64"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/token"
)

// tokenSearchRunes is the alphabet the token property test generates stored
// text from. It deliberately includes the LIKE wildcards, the escape character,
// quotes, spaces, non-ASCII runes and an embedded NUL: the escaping, the
// ASCII-only SQL lower() and the trigram tokenizer's NUL handling are exactly
// where an index-backed search tends to diverge from the LIKE scan.
var tokenSearchRunes = []rune("abAB09 %_\\'\"-中éü\x00")

// newSearchableToken builds a token row with a chosen creation time so the
// property test can exercise the created_at DESC, id ordering (including ties)
// without depending on the wall clock.
func newSearchableToken(id, name, symbol string, createdAt int64) *token.Token {
	return token.NewTokenFromRecord(
		token.TokenID(id), name, symbol, token.NewAmount(100),
		token.PublicKey(make([]byte, 32)), 8, true, true, time.Unix(createdAt, 0),
	)
}

func saveSearchableToken(t *testing.T, repo *TokenRepository, id, name, symbol string, createdAt int64) {
	t.Helper()
	if err := repo.SaveToken(newSearchableToken(id, name, symbol, createdAt)); err != nil {
		t.Fatalf("save token %q: %v", id, err)
	}
}

func generatedTokenText(t *rapid.T, label string, max int) string {
	runes := rapid.SliceOfN(rapid.SampledFrom(tokenSearchRunes), 0, max).Draw(t, label)
	return string(runes)
}

// referenceTokenSearch runs the pre-index LIKE query directly and returns the
// ids in ListTokens order. It is the oracle ListMatchingTokens must keep
// satisfying; the predicate is written out here instead of reusing the
// repository's constant so a change to the repository cannot silently change
// both sides of the comparison.
func referenceTokenSearch(t *rapid.T, repo *TokenRepository, term string, limit, offset int) []string {
	if limit <= 0 {
		limit = -1
	}
	if offset < 0 {
		offset = 0
	}
	like, ok := likeContains(term)
	var rows *sql.Rows
	var err error
	if !ok {
		rows, err = repo.GetDB().Query(`
			SELECT id FROM tokens
			ORDER BY created_at DESC, id
			LIMIT ? OFFSET ?`, limit, offset)
	} else {
		rows, err = repo.GetDB().Query(`
			SELECT id FROM tokens
			WHERE lower(id) LIKE ? ESCAPE '\' OR lower(name) LIKE ? ESCAPE '\'
			   OR lower(symbol) LIKE ? ESCAPE '\'
			ORDER BY created_at DESC, id
			LIMIT ? OFFSET ?`, like, like, like, limit, offset)
	}
	if err != nil {
		t.Fatalf("reference token search: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan token id: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate token ids: %v", err)
	}
	return ids
}

// TestTokenSearchMatchesLikeOracle pins ListMatchingTokens to the LIKE scan it
// replaced for generated rows and terms. The generated terms include short and
// blank terms (which must use the fallback), wildcard and escape characters,
// non-ASCII text and stored NUL bytes (where the trigram tokenizer and LIKE
// disagree, so the candidate re-check has to drop the extra row).
func TestTokenSearchMatchesLikeOracle(t *testing.T) {
	repo, cleanup := setupTokenTestDB(t)
	defer cleanup()
	if !repo.ftsAvailable {
		t.Fatal("the token repository did not build its search index; the oracle would only re-test LIKE")
	}

	var seq atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		fields := make([]string, 0, 6)
		for i := 0; i < 2; i++ {
			id := fmt.Sprintf("%s-%d", generatedTokenText(t, fmt.Sprintf("id%d", i), 8), seq.Add(1))
			name := generatedTokenText(t, fmt.Sprintf("name%d", i), 14)
			symbol := generatedTokenText(t, fmt.Sprintf("symbol%d", i), 6)
			createdAt := rapid.Int64Range(0, 4).Draw(t, fmt.Sprintf("created%d", i))
			if err := repo.SaveToken(newSearchableToken(id, name, symbol, createdAt)); err != nil {
				t.Fatalf("save token %q: %v", id, err)
			}
			fields = append(fields, id, name, symbol)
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
			term = generatedTokenText(t, "term", 10)
		}

		limit := rapid.IntRange(0, 10).Draw(t, "limit")
		offset := rapid.IntRange(0, 5).Draw(t, "offset")
		want := referenceTokenSearch(t, repo, term, limit, offset)
		records, err := repo.ListMatchingTokens(term, limit, offset)
		if err != nil {
			t.Fatalf("ListMatchingTokens(%q, %d, %d): %v", term, limit, offset, err)
		}
		got := make([]string, len(records))
		for i, record := range records {
			got[i] = string(record.ID())
		}
		if !equalStringSlices(got, want) {
			t.Fatalf("term %q limit %d offset %d: got %v, want LIKE oracle %v", term, limit, offset, got, want)
		}
	})
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func tokenIDs(t *testing.T, repo *TokenRepository, term string, limit, offset int) []string {
	t.Helper()
	records, err := repo.ListMatchingTokens(term, limit, offset)
	if err != nil {
		t.Fatalf("ListMatchingTokens(%q, %d, %d): %v", term, limit, offset, err)
	}
	ids := make([]string, len(records))
	for i, record := range records {
		ids[i] = string(record.ID())
	}
	return ids
}

// TestTokenSearchReadsFTSIndex proves ListMatchingTokens queries the index for
// a searchable term rather than silently taking the LIKE path (the oracle test
// cannot tell those apart when the index is correct).
func TestTokenSearchReadsFTSIndex(t *testing.T) {
	repo, cleanup := setupTokenTestDB(t)
	defer cleanup()
	saveSearchableToken(t, repo, "T1", "needle-alpha", "N1", 1)

	if got := tokenIDs(t, repo, "needle", 10, 0); !equalStringSlices(got, []string{"T1"}) {
		t.Fatalf("search before dropping the index = %v, want [T1]", got)
	}

	if _, err := repo.GetDB().Exec(`DROP TABLE tokens_fts`); err != nil {
		t.Fatalf("drop token search index: %v", err)
	}
	if _, err := repo.ListMatchingTokens("needle", 10, 0); err == nil {
		t.Fatal("a searchable term must read the FTS index, not fall back to LIKE")
	}
	// Short terms never used the index and must keep working.
	if got := tokenIDs(t, repo, "ne", 10, 0); !equalStringSlices(got, []string{"T1"}) {
		t.Fatalf("short-term fallback = %v, want [T1]", got)
	}
}

// TestTokenSearchIndexIsUsedAndMaintained proves the repository takes the FTS
// path and that the triggers keep it in step with the table: an INSERT indexes
// a row, an UPDATE moves its indexed text, and a DELETE removes it. The LIKE
// oracle test covers result equivalence; this one covers wiring and maintenance.
func TestTokenSearchIndexIsUsedAndMaintained(t *testing.T) {
	repo, cleanup := setupTokenTestDB(t)
	defer cleanup()
	if !repo.ftsAvailable {
		t.Fatal("the token repository did not build its search index")
	}

	saveSearchableToken(t, repo, "T1", "needle-alpha", "N1", 1)
	saveSearchableToken(t, repo, "T2", "other-beta", "N2", 2)

	requireIndexedTokenRows := func(what string) {
		t.Helper()
		var indexed, rows int
		if err := repo.GetDB().QueryRow(`SELECT COUNT(*) FROM tokens_fts`).Scan(&indexed); err != nil {
			t.Fatalf("%s: count index rows: %v", what, err)
		}
		if err := repo.GetDB().QueryRow(`SELECT COUNT(*) FROM tokens`).Scan(&rows); err != nil {
			t.Fatalf("%s: count token rows: %v", what, err)
		}
		if indexed != rows {
			t.Fatalf("%s: index has %d rows, table has %d", what, indexed, rows)
		}
		var matched int
		if err := repo.GetDB().QueryRow(
			`SELECT COUNT(*) FROM tokens t JOIN tokens_fts f ON f.rowid = t.rowid
			 WHERE f.id = lower(t.id) AND f.name = lower(t.name) AND f.symbol = lower(t.symbol)`,
		).Scan(&matched); err != nil {
			t.Fatalf("%s: verify indexed text: %v", what, err)
		}
		if matched != rows {
			t.Fatalf("%s: %d of %d rows carry stale indexed text", what, rows-matched, rows)
		}
	}

	if got := tokenIDs(t, repo, "needle", 10, 0); !equalStringSlices(got, []string{"T1"}) {
		t.Fatalf("insert search = %v, want [T1]", got)
	}
	requireIndexedTokenRows("after insert")

	// TokenRepository has no rename use case, so exercise the UPDATE trigger
	// through the store directly; the search must stop matching the old name.
	if _, err := repo.GetDB().Exec(`UPDATE tokens SET name = 'replaced-gamma' WHERE id = 'T1'`); err != nil {
		t.Fatalf("update token name: %v", err)
	}
	if got := tokenIDs(t, repo, "needle", 10, 0); len(got) != 0 {
		t.Fatalf("old name still matches after UPDATE: %v", got)
	}
	if got := tokenIDs(t, repo, "gamma", 10, 0); !equalStringSlices(got, []string{"T1"}) {
		t.Fatalf("new name search = %v, want [T1]", got)
	}
	requireIndexedTokenRows("after update")

	if _, err := repo.GetDB().Exec(`DELETE FROM tokens WHERE id = 'T2'`); err != nil {
		t.Fatalf("delete token: %v", err)
	}
	if got := tokenIDs(t, repo, "other", 10, 0); len(got) != 0 {
		t.Fatalf("deleted row still matches: %v", got)
	}
	requireIndexedTokenRows("after delete")
}

// TestTokenSearchIndexBackfillsLegacyRows covers the self-bootstrap upgrade: a
// database whose tokens predate the index gets the table, the triggers and all
// existing rows when the repository opens it.
func TestTokenSearchIndexBackfillsLegacyRows(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-token-search.db")
	db, err := sql.Open("sqlite", DSN(dbPath))
	if err != nil {
		t.Fatalf("open legacy database: %v", err)
	}
	_, err = db.Exec(`CREATE TABLE tokens (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		symbol TEXT NOT NULL,
		total_supply TEXT NOT NULL,
		decimals INTEGER DEFAULT 8,
		owner TEXT NOT NULL,
		is_mintable INTEGER DEFAULT 1,
		is_burnable INTEGER DEFAULT 1,
		created_at INTEGER
	)`)
	if err != nil {
		t.Fatalf("create legacy tokens table: %v", err)
	}
	_, err = db.Exec(`INSERT INTO tokens
		(id, name, symbol, total_supply, decimals, owner, is_mintable, is_burnable, created_at)
		VALUES ('legacy-1', 'Historic Marker', 'HST', '100', 8, ?, 1, 1, 1)`,
		base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatalf("insert legacy token: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close legacy database: %v", err)
	}

	repo, err := NewTokenRepository(dbPath)
	if err != nil {
		t.Fatalf("open repository over legacy database: %v", err)
	}
	defer func() { _ = repo.Close() }()
	if !repo.ftsAvailable {
		t.Fatal("reopening the legacy database did not build the search index")
	}

	records, err := repo.ListMatchingTokens("historic", 10, 0)
	if err != nil {
		t.Fatalf("search legacy rows: %v", err)
	}
	if len(records) != 1 || string(records[0].ID()) != "legacy-1" {
		t.Fatalf("legacy search = %v, want [legacy-1]", records)
	}
	var indexed int
	if err := repo.GetDB().QueryRow(`SELECT COUNT(*) FROM tokens_fts`).Scan(&indexed); err != nil {
		t.Fatalf("count index rows: %v", err)
	}
	if indexed != 1 {
		t.Fatalf("backfilled index rows = %d, want 1", indexed)
	}
}

// TestTokenSearchDropsIndexFalsePositives pins the candidate re-check. The
// trigram tokenizer skips NUL bytes, so "ab\x00cd" is indexed with the trigram
// "abc" that lower(name) LIKE '%abc%' never matches. Returning that row would
// make the indexed search a superset of the scan it replaced.
func TestTokenSearchDropsIndexFalsePositives(t *testing.T) {
	repo, cleanup := setupTokenTestDB(t)
	defer cleanup()
	saveSearchableToken(t, repo, "NUL-ROW", "ab\x00cd", "NUL", 1)

	var candidates int
	if err := repo.GetDB().QueryRow(
		`SELECT COUNT(*) FROM tokens_fts WHERE tokens_fts MATCH ?`, `"abc"`,
	).Scan(&candidates); err != nil {
		t.Fatalf("probe the raw index: %v", err)
	}
	if candidates != 1 {
		t.Fatalf("raw index candidates for \"abc\" = %d, want 1 (the re-check would be inert)", candidates)
	}
	if got := tokenIDs(t, repo, "abc", 10, 0); len(got) != 0 {
		t.Fatalf("indexed search returned a row the LIKE scan does not match: %v", got)
	}
}
