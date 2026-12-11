package bench

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/pplmx/aurora/internal/infra/sqlite"
)

// The paired benchmarks below answer one question: on the same database, how
// long does an indexed ListMatching<X> take compared with the LIKE scan it
// replaced? Each FTS sub-benchmark is paired with a raw LIKE sub-benchmark that
// runs the fallback predicate through the repository's own connection, so the
// ratio is measurable with one command:
//
//	CGO_ENABLED=0 go test ./bench -run '^$' -bench 'OracleVotingSearchIndex' -benchtime=300ms -count=1
//
// Each surface is measured at 10k and 100k rows. Four term shapes are measured
// because the index's cost depends on the term's trigrams as well as on the row
// count: an id-shaped term matches one row, a distinctive name has rare
// trigrams, a three-rune term is the shortest term the index can use (a single
// trigram), and a dense term matches every row (the bounded probe goes broad and
// the repository falls back to the scan — that is the hybrid decision's cost,
// not a win, and it is reported alongside the others).

// oracleLikeFallback is the exact predicate ListMatchingSources runs when the
// term is short, blank, broad or the index is unavailable.
const oracleLikeFallback = `SELECT id, name, url, type, method, headers, path, interval, enabled, created_at
	FROM data_sources
	WHERE lower(id) LIKE ? ESCAPE '\' OR lower(name) LIKE ? ESCAPE '\'
	   OR lower(type) LIKE ? ESCAPE '\' OR lower(url) LIKE ? ESCAPE '\'
	ORDER BY created_at DESC, id
	LIMIT ? OFFSET ?`

// votingSessionLikeFallback is the exact predicate ListMatchingSessions runs on
// the same fallback conditions.
const votingSessionLikeFallback = `SELECT id, title, description, start_time, end_time, status, candidates, created_at
	FROM voting_sessions
	WHERE lower(id) LIKE ? ESCAPE '\' OR lower(title) LIKE ? ESCAPE '\'
	   OR lower(status) LIKE ? ESCAPE '\'
	ORDER BY created_at DESC, id
	LIMIT ? OFFSET ?`

// votingCandidateLikeFallback is the exact predicate ListMatchingCandidates runs
// on the same fallback conditions.
const votingCandidateLikeFallback = `SELECT id, name, party, program, description, image_url, vote_count, created_at
	FROM candidates
	WHERE lower(id) LIKE ? ESCAPE '\' OR lower(name) LIKE ? ESCAPE '\'
	   OR lower(party) LIKE ? ESCAPE '\' OR lower(program) LIKE ? ESCAPE '\'
	ORDER BY created_at DESC, id
	LIMIT ? OFFSET ?`

// votingVoterLikeFallback is the exact predicate ListMatchingVoters runs on the
// same fallback conditions.
const votingVoterLikeFallback = `SELECT public_key, name, has_voted, COALESCE(vote_hash, ''), registered_at
	FROM voters
	WHERE lower(name) LIKE ? ESCAPE '\' OR lower(public_key) LIKE ? ESCAPE '\'
	ORDER BY registered_at DESC, public_key
	LIMIT ? OFFSET ?`

// seedOracleSearchSources inserts n data sources directly, so the measured
// queries see the same store a migrated database would hold and seeding happens
// through the FTS insert trigger.
func seedOracleSearchSources(b *testing.B, repo *sqlite.OracleRepository, n int) {
	b.Helper()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix()

	tx, err := repo.GetDB().Begin()
	if err != nil {
		b.Fatalf("begin oracle search seed: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`INSERT INTO data_sources
		(id, name, url, type, method, headers, path, interval, enabled, created_at)
		VALUES (?, ?, ?, 'json', 'GET', '', '', 60, 1, ?)`)
	if err != nil {
		b.Fatalf("prepare oracle search seed: %v", err)
	}
	defer func() { _ = stmt.Close() }()
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("Feed %05d", i)
		if i == benchmarkSpecialRow {
			name = "Zephyrion Zzq Sunrise"
		}
		if _, err := stmt.Exec(
			fmt.Sprintf("SRC-%05d", i), name,
			fmt.Sprintf("https://example.invalid/feed/%05d", i), base+int64(i),
		); err != nil {
			b.Fatalf("seed oracle source %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit oracle search seed: %v", err)
	}
}

// seedVotingSearchRows writes the three voting registries the search surfaces
// read. The rows match what the repositories would write and are inserted
// directly so seeding does not pay one commit per row.
func seedVotingSearchRows(b *testing.B, db *sql.DB, n int) {
	b.Helper()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix()

	tx, err := db.Begin()
	if err != nil {
		b.Fatalf("begin voting search seed: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	voters, err := tx.Prepare(`INSERT INTO voters
		(public_key, name, has_voted, vote_hash, registered_at) VALUES (?, ?, 0, NULL, ?)`)
	if err != nil {
		b.Fatalf("prepare voter search seed: %v", err)
	}
	defer func() { _ = voters.Close() }()
	candidates, err := tx.Prepare(`INSERT INTO candidates
		(id, name, party, program, description, image_url, vote_count, created_at)
		VALUES (?, ?, 'Independent', 'benchmark program', '', '', 0, ?)`)
	if err != nil {
		b.Fatalf("prepare candidate search seed: %v", err)
	}
	defer func() { _ = candidates.Close() }()
	sessions, err := tx.Prepare(`INSERT INTO voting_sessions
		(id, title, description, start_time, end_time, status, candidates, created_at)
		VALUES (?, ?, 'benchmark election', 0, 0, 'active', '[]', ?)`)
	if err != nil {
		b.Fatalf("prepare session search seed: %v", err)
	}
	defer func() { _ = sessions.Close() }()
	for i := 0; i < n; i++ {
		voterName := fmt.Sprintf("Voter %05d", i)
		candidateName := fmt.Sprintf("Candidate %05d", i)
		sessionTitle := fmt.Sprintf("Election %05d", i)
		if i == benchmarkSpecialRow {
			voterName = "Zephyrion Zzq Sunrise"
			candidateName = "Zephyrion Zzq Sunrise"
			sessionTitle = "Zephyrion Zzq Sunrise"
		}
		if _, err := voters.Exec(fmt.Sprintf("VOTER-%05d", i), voterName, base+int64(i)); err != nil {
			b.Fatalf("seed voter %d: %v", i, err)
		}
		if _, err := candidates.Exec(fmt.Sprintf("CAND-%05d", i), candidateName, base+int64(i)); err != nil {
			b.Fatalf("seed candidate %d: %v", i, err)
		}
		if _, err := sessions.Exec(fmt.Sprintf("SESS-%05d", i), sessionTitle, base+int64(i)); err != nil {
			b.Fatalf("seed session %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit voting search seed: %v", err)
	}
}

// benchmarkOracleSearch measures the paired index/LIKE costs for the oracle
// source surface at one dataset size.
func benchmarkOracleSearch(b *testing.B, repo *sqlite.OracleRepository) {
	b.Run("FTS_SingleMatch", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			sources, err := repo.ListMatchingSources("SRC-05000", 20, 0)
			if err != nil || len(sources) != 1 {
				b.Fatalf("fts oracle search: %v (rows=%d)", err, len(sources))
			}
		}
	})
	b.Run("Like_SingleMatch", func(b *testing.B) {
		like := "%src-05000%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, repo.GetDB(), oracleLikeFallback, like, like, like, like, 20, 0); scanned != 1 {
				b.Fatalf("like oracle search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_NameMatch", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			sources, err := repo.ListMatchingSources("zephyrion", 20, 0)
			if err != nil || len(sources) != 1 {
				b.Fatalf("name fts oracle search: %v (rows=%d)", err, len(sources))
			}
		}
	})
	b.Run("Like_NameMatch", func(b *testing.B) {
		like := "%zephyrion%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, repo.GetDB(), oracleLikeFallback, like, like, like, like, 20, 0); scanned != 1 {
				b.Fatalf("name like oracle search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_ThreeRune", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			sources, err := repo.ListMatchingSources("zzq", 20, 0)
			if err != nil || len(sources) != 1 {
				b.Fatalf("three-rune fts oracle search: %v (rows=%d)", err, len(sources))
			}
		}
	})
	b.Run("Like_ThreeRune", func(b *testing.B) {
		like := "%zzq%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, repo.GetDB(), oracleLikeFallback, like, like, like, like, 20, 0); scanned != 1 {
				b.Fatalf("three-rune like oracle search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_Dense", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			// Every source matches "feed", so the bounded probe goes broad and
			// the repository falls back to the scan; this measures the hybrid
			// decision's ceiling, not a win.
			sources, err := repo.ListMatchingSources("feed", 20, 0)
			if err != nil || len(sources) != 20 {
				b.Fatalf("dense fts oracle search: %v (rows=%d)", err, len(sources))
			}
		}
	})
	b.Run("Like_Dense", func(b *testing.B) {
		like := "%feed%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, repo.GetDB(), oracleLikeFallback, like, like, like, like, 20, 0); scanned != 20 {
				b.Fatalf("dense like oracle search rows = %d, want 20", scanned)
			}
		}
	})
}

// benchmarkSessionSearch is the session surface's pair.
func benchmarkSessionSearch(b *testing.B, repo *sqlite.VotingRepository, db *sql.DB) {
	b.Run("FTS_SingleMatch", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			sessions, err := repo.ListMatchingSessions("SESS-05000", 20, 0)
			if err != nil || len(sessions) != 1 {
				b.Fatalf("fts session search: %v (rows=%d)", err, len(sessions))
			}
		}
	})
	b.Run("Like_SingleMatch", func(b *testing.B) {
		like := "%sess-05000%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, db, votingSessionLikeFallback, like, like, like, 20, 0); scanned != 1 {
				b.Fatalf("like session search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_NameMatch", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			sessions, err := repo.ListMatchingSessions("zephyrion", 20, 0)
			if err != nil || len(sessions) != 1 {
				b.Fatalf("name fts session search: %v (rows=%d)", err, len(sessions))
			}
		}
	})
	b.Run("Like_NameMatch", func(b *testing.B) {
		like := "%zephyrion%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, db, votingSessionLikeFallback, like, like, like, 20, 0); scanned != 1 {
				b.Fatalf("name like session search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_ThreeRune", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			sessions, err := repo.ListMatchingSessions("zzq", 20, 0)
			if err != nil || len(sessions) != 1 {
				b.Fatalf("three-rune fts session search: %v (rows=%d)", err, len(sessions))
			}
		}
	})
	b.Run("Like_ThreeRune", func(b *testing.B) {
		like := "%zzq%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, db, votingSessionLikeFallback, like, like, like, 20, 0); scanned != 1 {
				b.Fatalf("three-rune like session search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_Dense", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			sessions, err := repo.ListMatchingSessions("election", 20, 0)
			if err != nil || len(sessions) != 20 {
				b.Fatalf("dense fts session search: %v (rows=%d)", err, len(sessions))
			}
		}
	})
	b.Run("Like_Dense", func(b *testing.B) {
		like := "%election%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, db, votingSessionLikeFallback, like, like, like, 20, 0); scanned != 20 {
				b.Fatalf("dense like session search rows = %d, want 20", scanned)
			}
		}
	})
}

// benchmarkCandidateSearch is the candidate surface's pair.
func benchmarkCandidateSearch(b *testing.B, repo *sqlite.VotingRepository, db *sql.DB) {
	b.Run("FTS_SingleMatch", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			candidates, err := repo.ListMatchingCandidates("CAND-05000", 20, 0)
			if err != nil || len(candidates) != 1 {
				b.Fatalf("fts candidate search: %v (rows=%d)", err, len(candidates))
			}
		}
	})
	b.Run("Like_SingleMatch", func(b *testing.B) {
		like := "%cand-05000%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, db, votingCandidateLikeFallback, like, like, like, like, 20, 0); scanned != 1 {
				b.Fatalf("like candidate search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_NameMatch", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			candidates, err := repo.ListMatchingCandidates("zephyrion", 20, 0)
			if err != nil || len(candidates) != 1 {
				b.Fatalf("name fts candidate search: %v (rows=%d)", err, len(candidates))
			}
		}
	})
	b.Run("Like_NameMatch", func(b *testing.B) {
		like := "%zephyrion%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, db, votingCandidateLikeFallback, like, like, like, like, 20, 0); scanned != 1 {
				b.Fatalf("name like candidate search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_ThreeRune", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			candidates, err := repo.ListMatchingCandidates("zzq", 20, 0)
			if err != nil || len(candidates) != 1 {
				b.Fatalf("three-rune fts candidate search: %v (rows=%d)", err, len(candidates))
			}
		}
	})
	b.Run("Like_ThreeRune", func(b *testing.B) {
		like := "%zzq%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, db, votingCandidateLikeFallback, like, like, like, like, 20, 0); scanned != 1 {
				b.Fatalf("three-rune like candidate search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_Dense", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			candidates, err := repo.ListMatchingCandidates("candidate", 20, 0)
			if err != nil || len(candidates) != 20 {
				b.Fatalf("dense fts candidate search: %v (rows=%d)", err, len(candidates))
			}
		}
	})
	b.Run("Like_Dense", func(b *testing.B) {
		like := "%candidate%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, db, votingCandidateLikeFallback, like, like, like, like, 20, 0); scanned != 20 {
				b.Fatalf("dense like candidate search rows = %d, want 20", scanned)
			}
		}
	})
}

// benchmarkVoterSearch is the voter surface's pair.
func benchmarkVoterSearch(b *testing.B, repo *sqlite.VotingRepository, db *sql.DB) {
	b.Run("FTS_SingleMatch", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			voters, err := repo.ListMatchingVoters("VOTER-05000", 20, 0)
			if err != nil || len(voters) != 1 {
				b.Fatalf("fts voter search: %v (rows=%d)", err, len(voters))
			}
		}
	})
	b.Run("Like_SingleMatch", func(b *testing.B) {
		like := "%voter-05000%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, db, votingVoterLikeFallback, like, like, 20, 0); scanned != 1 {
				b.Fatalf("like voter search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_NameMatch", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			voters, err := repo.ListMatchingVoters("zephyrion", 20, 0)
			if err != nil || len(voters) != 1 {
				b.Fatalf("name fts voter search: %v (rows=%d)", err, len(voters))
			}
		}
	})
	b.Run("Like_NameMatch", func(b *testing.B) {
		like := "%zephyrion%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, db, votingVoterLikeFallback, like, like, 20, 0); scanned != 1 {
				b.Fatalf("name like voter search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_ThreeRune", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			voters, err := repo.ListMatchingVoters("zzq", 20, 0)
			if err != nil || len(voters) != 1 {
				b.Fatalf("three-rune fts voter search: %v (rows=%d)", err, len(voters))
			}
		}
	})
	b.Run("Like_ThreeRune", func(b *testing.B) {
		like := "%zzq%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, db, votingVoterLikeFallback, like, like, 20, 0); scanned != 1 {
				b.Fatalf("three-rune like voter search rows = %d, want 1", scanned)
			}
		}
	})
	b.Run("FTS_Dense", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			voters, err := repo.ListMatchingVoters("voter", 20, 0)
			if err != nil || len(voters) != 20 {
				b.Fatalf("dense fts voter search: %v (rows=%d)", err, len(voters))
			}
		}
	})
	b.Run("Like_Dense", func(b *testing.B) {
		like := "%voter%"
		b.ResetTimer()
		for range b.N {
			if scanned := countLikeRows(b, db, votingVoterLikeFallback, like, like, 20, 0); scanned != 20 {
				b.Fatalf("dense like voter search rows = %d, want 20", scanned)
			}
		}
	})
}

// BenchmarkOracleVotingSearchIndex pairs every new index path with the LIKE
// scan it replaced at 10k and 100k rows. Run with:
//
//	CGO_ENABLED=0 go test ./bench -run '^$' -bench 'OracleVotingSearchIndex' -benchtime=300ms -count=1
func BenchmarkOracleVotingSearchIndex(b *testing.B) {
	for _, size := range []int{benchmarkSearchRows, benchmarkLargeSearchRows} {
		b.Run(fmt.Sprintf("oracle_size_%d", size), func(b *testing.B) {
			repo := newOracleRepo(b)
			seedOracleSearchSources(b, repo, size)
			benchmarkOracleSearch(b, repo)
		})
		b.Run(fmt.Sprintf("voting_size_%d", size), func(b *testing.B) {
			repo, db := newVotingRepo(b)
			seedVotingSearchRows(b, db, size)
			b.Run("sessions", func(b *testing.B) { benchmarkSessionSearch(b, repo, db) })
			b.Run("candidates", func(b *testing.B) { benchmarkCandidateSearch(b, repo, db) })
			b.Run("voters", func(b *testing.B) { benchmarkVoterSearch(b, repo, db) })
		})
	}
}
