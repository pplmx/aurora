package sqlite

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/nft"
)

// nftSearchRunes is the alphabet the NFT property test generates stored text
// from. It includes the LIKE wildcards, the escape character, quotes, spaces,
// non-ASCII runes and an embedded NUL, the same divergence surfaces the token
// test covers.
var nftSearchRunes = []rune("abAB09 %_\\'\"-中éü\x00")

func newSearchableNFT(id, name string) *nft.NFT {
	return &nft.NFT{
		ID:          id,
		Name:        name,
		Description: "generated",
		Owner:       make([]byte, 32),
		Creator:     make([]byte, 32),
		BlockHeight: 1,
		Timestamp:   1,
	}
}

func saveSearchableNFT(t *testing.T, repo *NFTRepository, id, name string) {
	t.Helper()
	if err := repo.SaveNFT(newSearchableNFT(id, name)); err != nil {
		t.Fatalf("save nft %q: %v", id, err)
	}
}

func generatedNFTText(t *rapid.T, label string, max int) string {
	runes := rapid.SliceOfN(rapid.SampledFrom(nftSearchRunes), 0, max).Draw(t, label)
	return string(runes)
}

// referenceNFTSearch runs the pre-index LIKE query directly and returns the ids
// in ListNFTs order. It is the oracle ListMatchingNFTs must keep satisfying; the
// predicate is written out here instead of reusing the repository's constant so
// a change to the repository cannot silently change both sides.
func referenceNFTSearch(t *rapid.T, repo *NFTRepository, term string, limit, offset int) []string {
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
			SELECT id FROM nfts
			ORDER BY rowid DESC
			LIMIT ? OFFSET ?`, limit, offset)
	} else {
		rows, err = repo.GetDB().Query(`
			SELECT id FROM nfts
			WHERE lower(id) LIKE ? ESCAPE '\' OR lower(name) LIKE ? ESCAPE '\'
			ORDER BY rowid DESC
			LIMIT ? OFFSET ?`, like, like, limit, offset)
	}
	if err != nil {
		t.Fatalf("reference nft search: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan nft id: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate nft ids: %v", err)
	}
	return ids
}

// TestNFTSearchMatchesLikeOracle pins ListMatchingNFTs to the LIKE scan it
// replaced for generated rows and terms, including short/blank terms, wildcard
// and escape characters, non-ASCII text and stored NUL bytes. The documented
// order (newest rowid first) is part of the comparison.
func TestNFTSearchMatchesLikeOracle(t *testing.T) {
	repo, cleanup := setupNFTTestDB(t)
	defer cleanup()
	if !repo.ftsAvailable {
		t.Fatal("the NFT repository did not build its search index; the oracle would only re-test LIKE")
	}

	var seq atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		fields := make([]string, 0, 4)
		for i := 0; i < 2; i++ {
			id := fmt.Sprintf("%s-%d", generatedNFTText(t, fmt.Sprintf("id%d", i), 8), seq.Add(1))
			name := generatedNFTText(t, fmt.Sprintf("name%d", i), 14)
			if err := repo.SaveNFT(newSearchableNFT(id, name)); err != nil {
				t.Fatalf("save nft %q: %v", id, err)
			}
			fields = append(fields, id, name)
		}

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
			term = generatedNFTText(t, "term", 10)
		}

		limit := rapid.IntRange(0, 10).Draw(t, "limit")
		offset := rapid.IntRange(0, 5).Draw(t, "offset")
		want := referenceNFTSearch(t, repo, term, limit, offset)
		records, err := repo.ListMatchingNFTs(term, limit, offset)
		if err != nil {
			t.Fatalf("ListMatchingNFTs(%q, %d, %d): %v", term, limit, offset, err)
		}
		got := make([]string, len(records))
		for i, record := range records {
			got[i] = record.ID
		}
		if !equalStringSlices(got, want) {
			t.Fatalf("term %q limit %d offset %d: got %v, want LIKE oracle %v", term, limit, offset, got, want)
		}
	})
}

func matchingNFTIDs(t *testing.T, repo *NFTRepository, term string, limit, offset int) []string {
	t.Helper()
	records, err := repo.ListMatchingNFTs(term, limit, offset)
	if err != nil {
		t.Fatalf("ListMatchingNFTs(%q, %d, %d): %v", term, limit, offset, err)
	}
	ids := make([]string, len(records))
	for i, record := range records {
		ids[i] = record.ID
	}
	return ids
}

// TestNFTSearchReadsFTSIndex proves ListMatchingNFTs queries the index for a
// searchable term rather than silently taking the LIKE path.
func TestNFTSearchReadsFTSIndex(t *testing.T) {
	repo, cleanup := setupNFTTestDB(t)
	defer cleanup()
	saveSearchableNFT(t, repo, "nft-1", "needle-alpha")

	if got := matchingNFTIDs(t, repo, "needle", 10, 0); !equalStringSlices(got, []string{"nft-1"}) {
		t.Fatalf("search before dropping the index = %v, want [nft-1]", got)
	}

	if _, err := repo.GetDB().Exec(`DROP TABLE nfts_fts`); err != nil {
		t.Fatalf("drop nft search index: %v", err)
	}
	if _, err := repo.ListMatchingNFTs("needle", 10, 0); err == nil {
		t.Fatal("a searchable term must read the FTS index, not fall back to LIKE")
	}
	// Short terms never used the index and must keep working.
	if got := matchingNFTIDs(t, repo, "ne", 10, 0); !equalStringSlices(got, []string{"nft-1"}) {
		t.Fatalf("short-term fallback = %v, want [nft-1]", got)
	}
}

// TestNFTSearchIndexIsUsedAndMaintained proves the repository takes the FTS
// path and that the triggers keep it in step with the table: INSERT, UPDATE,
// DELETE and the INSERT OR REPLACE SaveNFT performs all leave the search
// results equal to what the LIKE scan would return. The maintenance assertion
// joins the live rows, so an index entry left behind by REPLACE (whose delete
// phase fires no delete trigger) is allowed only while it cannot surface as a
// result; the search assertions pin that.
func TestNFTSearchIndexIsUsedAndMaintained(t *testing.T) {
	repo, cleanup := setupNFTTestDB(t)
	defer cleanup()
	if !repo.ftsAvailable {
		t.Fatal("the NFT repository did not build its search index")
	}

	requireLiveNFTIndexRows := func(what string) {
		t.Helper()
		var rows, matched int
		if err := repo.GetDB().QueryRow(`SELECT COUNT(*) FROM nfts`).Scan(&rows); err != nil {
			t.Fatalf("%s: count nft rows: %v", what, err)
		}
		if err := repo.GetDB().QueryRow(
			`SELECT COUNT(*) FROM nfts n JOIN nfts_fts f ON f.rowid = n.rowid
			 WHERE f.id = lower(n.id) AND f.name = lower(n.name)`,
		).Scan(&matched); err != nil {
			t.Fatalf("%s: verify indexed text: %v", what, err)
		}
		if matched != rows {
			t.Fatalf("%s: %d of %d live rows carry stale indexed text", what, rows-matched, rows)
		}
	}

	saveSearchableNFT(t, repo, "nft-1", "needle-alpha")
	saveSearchableNFT(t, repo, "nft-2", "other-beta")
	if got := matchingNFTIDs(t, repo, "needle", 10, 0); !equalStringSlices(got, []string{"nft-1"}) {
		t.Fatalf("insert search = %v, want [nft-1]", got)
	}
	requireLiveNFTIndexRows("after insert")

	// UpdateNFT goes through the AFTER UPDATE trigger.
	if err := repo.UpdateNFT(&nft.NFT{ID: "nft-1", Name: "renamed-gamma", Owner: make([]byte, 32)}); err != nil {
		t.Fatalf("update nft: %v", err)
	}
	if got := matchingNFTIDs(t, repo, "needle", 10, 0); len(got) != 0 {
		t.Fatalf("old name still matches after UpdateNFT: %v", got)
	}
	if got := matchingNFTIDs(t, repo, "gamma", 10, 0); !equalStringSlices(got, []string{"nft-1"}) {
		t.Fatalf("updated name search = %v, want [nft-1]", got)
	}
	requireLiveNFTIndexRows("after update")

	// SaveNFT is INSERT OR REPLACE; replacing the same id must move the
	// searchable name, not leave the old one findable.
	saveSearchableNFT(t, repo, "nft-2", "replaced-delta")
	if got := matchingNFTIDs(t, repo, "other", 10, 0); len(got) != 0 {
		t.Fatalf("old name still matches after INSERT OR REPLACE: %v", got)
	}
	if got := matchingNFTIDs(t, repo, "delta", 10, 0); !equalStringSlices(got, []string{"nft-2"}) {
		t.Fatalf("replaced name search = %v, want [nft-2]", got)
	}
	requireLiveNFTIndexRows("after replace")

	// DeleteNFT must remove the row from the index as well.
	if err := repo.DeleteNFT("nft-2"); err != nil {
		t.Fatalf("delete nft: %v", err)
	}
	if got := matchingNFTIDs(t, repo, "delta", 10, 0); len(got) != 0 {
		t.Fatalf("deleted row still matches: %v", got)
	}
	requireLiveNFTIndexRows("after delete")

	// The REPLACE above left the nft-2 row's old index entry behind (SQLite
	// does not fire delete triggers for REPLACE), and the next insert reuses
	// that rowid because it is now the smallest free one. The trigger's own
	// INSERT inherits the OR REPLACE conflict resolution of SaveNFT's
	// statement, so the reused rowid must replace the stale entry instead of
	// failing with a rowid constraint error.
	saveSearchableNFT(t, repo, "nft-3", "fresh-epsilon")
	if got := matchingNFTIDs(t, repo, "epsilon", 10, 0); !equalStringSlices(got, []string{"nft-3"}) {
		t.Fatalf("rowid-reusing insert search = %v, want [nft-3]", got)
	}
	requireLiveNFTIndexRows("after rowid reuse")
}

// TestNFTSearchIndexBackfillsLegacyRows covers the self-bootstrap upgrade: a
// database whose assets predate the index gets the table, the triggers and all
// existing rows when the repository opens it.
func TestNFTSearchIndexBackfillsLegacyRows(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-nft-search.db")
	db, err := sql.Open("sqlite", DSN(dbPath))
	if err != nil {
		t.Fatalf("open legacy database: %v", err)
	}
	_, err = db.Exec(`CREATE TABLE nfts (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		description TEXT,
		image_url TEXT,
		token_uri TEXT,
		owner TEXT NOT NULL,
		creator TEXT NOT NULL,
		block_height INTEGER NOT NULL,
		timestamp INTEGER NOT NULL
	)`)
	if err != nil {
		t.Fatalf("create legacy nfts table: %v", err)
	}
	_, err = db.Exec(`INSERT INTO nfts
		(id, name, description, image_url, token_uri, owner, creator, block_height, timestamp)
		VALUES ('legacy-nft-1', 'Historic Marker', '', '', '', 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=', 'AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=', 1, 1)`)
	if err != nil {
		t.Fatalf("insert legacy nft: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close legacy database: %v", err)
	}

	repo, err := NewNFTRepository(dbPath)
	if err != nil {
		t.Fatalf("open repository over legacy database: %v", err)
	}
	defer func() { _ = repo.Close() }()
	if !repo.ftsAvailable {
		t.Fatal("reopening the legacy database did not build the search index")
	}

	records, err := repo.ListMatchingNFTs("historic", 10, 0)
	if err != nil {
		t.Fatalf("search legacy rows: %v", err)
	}
	if len(records) != 1 || records[0].ID != "legacy-nft-1" {
		t.Fatalf("legacy search = %v, want [legacy-nft-1]", records)
	}
	var indexed int
	if err := repo.GetDB().QueryRow(`SELECT COUNT(*) FROM nfts_fts`).Scan(&indexed); err != nil {
		t.Fatalf("count index rows: %v", err)
	}
	if indexed != 1 {
		t.Fatalf("backfilled index rows = %d, want 1", indexed)
	}
}

// TestNFTSearchDropsIndexFalsePositives pins the candidate re-check. The
// trigram tokenizer skips NUL bytes, so "ab\x00cd" is indexed with the trigram
// "abc" that lower(name) LIKE '%abc%' never matches.
func TestNFTSearchDropsIndexFalsePositives(t *testing.T) {
	repo, cleanup := setupNFTTestDB(t)
	defer cleanup()
	saveSearchableNFT(t, repo, "nul-nft", "ab\x00cd")

	var candidates int
	if err := repo.GetDB().QueryRow(
		`SELECT COUNT(*) FROM nfts_fts WHERE nfts_fts MATCH ?`, `"abc"`,
	).Scan(&candidates); err != nil {
		t.Fatalf("probe the raw index: %v", err)
	}
	if candidates != 1 {
		t.Fatalf("raw index candidates for \"abc\" = %d, want 1 (the re-check would be inert)", candidates)
	}
	if got := matchingNFTIDs(t, repo, "abc", 10, 0); len(got) != 0 {
		t.Fatalf("indexed search returned a row the LIKE scan does not match: %v", got)
	}
}
