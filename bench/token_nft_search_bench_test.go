package bench

import (
	"database/sql"
	"encoding/base64"
	"fmt"
	"testing"
	"time"

	"github.com/pplmx/aurora/internal/infra/sqlite"
)

// The paired search benchmarks below answer one question: on the same 10k-row
// database, how long does the indexed ListMatching<T> take compared with the
// LIKE scan it replaced? Each FTS sub-benchmark is paired with a raw LIKE
// sub-benchmark that runs the fallback predicate through the repository's own
// connection, so the ratio is measurable with one command:
//
//	CGO_ENABLED=0 go test ./bench -run '^$' -bench 'SearchIndex' -benchtime=300ms -count=1
//
// Three single-match term shapes are measured because the index's cost depends
// on the term's trigrams, not on how many rows match: an id-shaped term has
// six or seven trigrams that all occur in most rows, a distinctive name has
// rare trigrams, and a three-rune term is the shortest term the index can use
// (a single trigram). A dense term matching every row is the fallback case.
const benchmarkSearchRows = 10_000

// benchmarkLargeSearchRows is the 100k dataset where the LIKE scan's linear
// cost shows what the index saves once the store is large.
const benchmarkLargeSearchRows = 100_000

// benchmarkSpecialRow is the one row whose name carries the distinctive words
// the name and three-rune benchmarks search for.
const benchmarkSpecialRow = 5_000

// tokenLikeFallback is the exact predicate ListMatchingTokens runs when the
// term is short, blank, broad or the index is unavailable.
const tokenLikeFallback = `SELECT id, name, symbol, total_supply, decimals, owner, is_mintable, is_burnable, created_at
	FROM tokens
	WHERE lower(id) LIKE ? ESCAPE '\' OR lower(name) LIKE ? ESCAPE '\'
	   OR lower(symbol) LIKE ? ESCAPE '\'
	ORDER BY created_at DESC, id
	LIMIT ? OFFSET ?`

// nftLikeFallback is the exact predicate ListMatchingNFTs runs on the same
// fallback conditions.
const nftLikeFallback = `SELECT id, name, description, image_url, token_uri, owner, creator, block_height, timestamp
	FROM nfts
	WHERE lower(id) LIKE ? ESCAPE '\' OR lower(name) LIKE ? ESCAPE '\'
	ORDER BY rowid DESC
	LIMIT ? OFFSET ?`

// countLikeRows drains one page of the raw LIKE query, which is the work the
// indexed path replaces. It returns the number of rows the page produced so the
// benchmark fails if the baseline accidentally stops matching.
func countLikeRows(b *testing.B, db *sql.DB, query string, args ...any) int {
	b.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		b.Fatalf("raw like search: %v", err)
	}
	defer func() { _ = rows.Close() }()
	scanned := 0
	for rows.Next() {
		scanned++
	}
	if err := rows.Err(); err != nil {
		b.Fatalf("raw like search rows: %v", err)
	}
	return scanned
}

func seedSearchTokens(b *testing.B, repo *sqlite.TokenRepository, n int) {
	b.Helper()
	owner := base64.StdEncoding.EncodeToString(make([]byte, 32))
	createdBase := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix()

	tx, err := repo.GetDB().Begin()
	if err != nil {
		b.Fatalf("begin token search seed: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`INSERT INTO tokens
		(id, name, symbol, total_supply, decimals, owner, is_mintable, is_burnable, created_at)
		VALUES (?, ?, ?, '100', 8, ?, 1, 1, ?)`)
	if err != nil {
		b.Fatalf("prepare token search seed: %v", err)
	}
	defer func() { _ = stmt.Close() }()
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("Token %05d", i)
		if i == benchmarkSpecialRow {
			name = "Zephyrion Zzq Sunrise"
		}
		if _, err := stmt.Exec(
			fmt.Sprintf("TOK-%05d", i), name,
			fmt.Sprintf("TK%05d", i), owner, createdBase+int64(i),
		); err != nil {
			b.Fatalf("seed token row %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit token search seed: %v", err)
	}
}

func seedSearchNFTs(b *testing.B, repo *sqlite.NFTRepository, n int) {
	b.Helper()
	owner := base64.StdEncoding.EncodeToString(make([]byte, 32))
	creator := base64.StdEncoding.EncodeToString([]byte{1, 2, 3})
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix()

	tx, err := repo.GetDB().Begin()
	if err != nil {
		b.Fatalf("begin nft search seed: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`INSERT INTO nfts
		(id, name, description, image_url, token_uri, owner, creator, block_height, timestamp)
		VALUES (?, ?, 'benchmark asset', '', '', ?, ?, ?, ?)`)
	if err != nil {
		b.Fatalf("prepare nft search seed: %v", err)
	}
	defer func() { _ = stmt.Close() }()
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("Asset %05d", i)
		if i == benchmarkSpecialRow {
			name = "Zephyrion Zzq Sunrise"
		}
		if _, err := stmt.Exec(
			fmt.Sprintf("NFT-%05d", i), name,
			owner, creator, int64(i+1), base+int64(i),
		); err != nil {
			b.Fatalf("seed nft row %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit nft search seed: %v", err)
	}
}

// benchmarkTokenSearch measures the paired index/LIKE costs at one dataset
// size. The parent benchmark seeds a fresh database per size, so the 10k and
// 100k rows describe the same query shape rather than two different stores.
func benchmarkTokenSearch(b *testing.B, repo *sqlite.TokenRepository) {
	b.Run("FTS_SingleMatch", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			records, err := repo.ListMatchingTokens("TOK-05000", 20, 0)
			if err != nil || len(records) != 1 {
				b.Fatalf("fts token search: %v (rows=%d)", err, len(records))
			}
		}
	})
	b.Run("Like_SingleMatch", func(b *testing.B) {
		like := "%tok-05000%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, repo.GetDB(), tokenLikeFallback, like, like, like, 20, 0); scanned != 1 {
				b.Fatalf("like token search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_NameMatch", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			records, err := repo.ListMatchingTokens("zephyrion", 20, 0)
			if err != nil || len(records) != 1 {
				b.Fatalf("name fts token search: %v (rows=%d)", err, len(records))
			}
		}
	})
	b.Run("Like_NameMatch", func(b *testing.B) {
		like := "%zephyrion%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, repo.GetDB(), tokenLikeFallback, like, like, like, 20, 0); scanned != 1 {
				b.Fatalf("name like token search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_ThreeRune", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			records, err := repo.ListMatchingTokens("zzq", 20, 0)
			if err != nil || len(records) != 1 {
				b.Fatalf("three-rune fts token search: %v (rows=%d)", err, len(records))
			}
		}
	})
	b.Run("Like_ThreeRune", func(b *testing.B) {
		like := "%zzq%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, repo.GetDB(), tokenLikeFallback, like, like, like, 20, 0); scanned != 1 {
				b.Fatalf("three-rune like token search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_Dense", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			// Every name contains "token", so the bounded probe goes broad and
			// the repository falls back to the scan; this measures the hybrid
			// decision's ceiling, not a win.
			records, err := repo.ListMatchingTokens("token", 20, 0)
			if err != nil || len(records) != 20 {
				b.Fatalf("dense fts token search: %v (rows=%d)", err, len(records))
			}
		}
	})
	b.Run("Like_Dense", func(b *testing.B) {
		like := "%token%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, repo.GetDB(), tokenLikeFallback, like, like, like, 20, 0); scanned != 20 {
				b.Fatalf("dense like token search rows = %d, want 20", scanned)
			}
		}
	})
}

// BenchmarkTokenSearchIndex pairs the new index path with the LIKE scan it
// replaced at 10k and 100k rows. Run with:
//
//	CGO_ENABLED=0 go test ./bench -run '^$' -bench 'SearchIndex' -benchtime=300ms -count=1
func BenchmarkTokenSearchIndex(b *testing.B) {
	for _, size := range []int{benchmarkSearchRows, benchmarkLargeSearchRows} {
		b.Run(fmt.Sprintf("size_%d", size), func(b *testing.B) {
			repo := newTokenRepo(b)
			seedSearchTokens(b, repo, size)
			benchmarkTokenSearch(b, repo)
		})
	}
}

// benchmarkNFTSearch is the NFT twin of benchmarkTokenSearch.
func benchmarkNFTSearch(b *testing.B, repo *sqlite.NFTRepository) {
	b.Run("FTS_SingleMatch", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			assets, err := repo.ListMatchingNFTs("NFT-05000", 20, 0)
			if err != nil || len(assets) != 1 {
				b.Fatalf("fts nft search: %v (rows=%d)", err, len(assets))
			}
		}
	})
	b.Run("Like_SingleMatch", func(b *testing.B) {
		like := "%nft-05000%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, repo.GetDB(), nftLikeFallback, like, like, 20, 0); scanned != 1 {
				b.Fatalf("like nft search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_NameMatch", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			assets, err := repo.ListMatchingNFTs("zephyrion", 20, 0)
			if err != nil || len(assets) != 1 {
				b.Fatalf("name fts nft search: %v (rows=%d)", err, len(assets))
			}
		}
	})
	b.Run("Like_NameMatch", func(b *testing.B) {
		like := "%zephyrion%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, repo.GetDB(), nftLikeFallback, like, like, 20, 0); scanned != 1 {
				b.Fatalf("name like nft search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_ThreeRune", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			assets, err := repo.ListMatchingNFTs("zzq", 20, 0)
			if err != nil || len(assets) != 1 {
				b.Fatalf("three-rune fts nft search: %v (rows=%d)", err, len(assets))
			}
		}
	})
	b.Run("Like_ThreeRune", func(b *testing.B) {
		like := "%zzq%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, repo.GetDB(), nftLikeFallback, like, like, 20, 0); scanned != 1 {
				b.Fatalf("three-rune like nft search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_Dense", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			assets, err := repo.ListMatchingNFTs("asset", 20, 0)
			if err != nil || len(assets) != 20 {
				b.Fatalf("dense fts nft search: %v (rows=%d)", err, len(assets))
			}
		}
	})
	b.Run("Like_Dense", func(b *testing.B) {
		like := "%asset%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, repo.GetDB(), nftLikeFallback, like, like, 20, 0); scanned != 20 {
				b.Fatalf("dense like nft search rows = %d, want 20", scanned)
			}
		}
	})
}

// BenchmarkNFTSearchIndex is the NFT twin of BenchmarkTokenSearchIndex.
func BenchmarkNFTSearchIndex(b *testing.B) {
	for _, size := range []int{benchmarkSearchRows, benchmarkLargeSearchRows} {
		b.Run(fmt.Sprintf("size_%d", size), func(b *testing.B) {
			repo := newNFTRepo(b)
			seedSearchNFTs(b, repo, size)
			benchmarkNFTSearch(b, repo)
		})
	}
}
