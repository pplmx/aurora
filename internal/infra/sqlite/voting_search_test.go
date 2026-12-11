package sqlite

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/voting"
	"github.com/stretchr/testify/require"
)

// votingSearchRunes is the alphabet the voting property tests generate stored
// text from. It deliberately includes the LIKE wildcards, the escape character,
// quotes, spaces, non-ASCII runes and an embedded NUL: the escaping, the
// ASCII-only SQL lower() and the trigram tokenizer's NUL handling are exactly
// where an index-backed search tends to diverge from the LIKE scan.
var votingSearchRunes = []rune("abAB09 %_\\'\"-中éü\x00")

// searchFatalf is the failure surface the id helpers need from both *testing.T
// and *rapid.T. rapid.T deliberately omits Helper, so it is not part of it.
type searchFatalf interface {
	Fatalf(format string, args ...any)
}

func generatedVotingText(t *rapid.T, label string, max int) string {
	runes := rapid.SliceOfN(rapid.SampledFrom(votingSearchRunes), 0, max).Draw(t, label)
	return string(runes)
}

// setupVotingSearchDB opens a file-backed voting database through the hardened
// DSN. A file database keeps the pooled connections on one store (the shared
// *sql.DB constructor would otherwise allow per-connection :memory: stores) and
// gives the legacy-backfill test a path it can hand to a second repository.
func setupVotingSearchDB(t *testing.T) (*VotingRepository, *sql.DB) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "voting-search.db")
	db, err := sql.Open("sqlite", DSN(dbPath))
	require.NoError(t, err, "open voting search database")
	repo, err := NewVotingRepository(db)
	require.NoError(t, err, "create voting repository")
	t.Cleanup(func() { _ = db.Close() })
	return repo, db
}

func newSearchableVoter(pk, name string, registeredAt int64) *voting.Voter {
	return &voting.Voter{PublicKey: pk, Name: name, RegisteredAt: registeredAt}
}

func newSearchableCandidate(id, name, party, program string, createdAt int64) *voting.Candidate {
	return &voting.Candidate{ID: id, Name: name, Party: party, Program: program, CreatedAt: createdAt}
}

func newSearchableSession(id, title, status string, createdAt int64) *voting.Session {
	return &voting.Session{
		ID: id, Title: title, Description: "generated", Status: status,
		StartTime: createdAt, EndTime: createdAt, Candidates: []string{"cand-1"}, CreatedAt: createdAt,
	}
}

func saveSearchableVoter(t *testing.T, repo *VotingRepository, pk, name string, registeredAt int64) {
	t.Helper()
	if err := repo.SaveVoter(newSearchableVoter(pk, name, registeredAt)); err != nil {
		t.Fatalf("save voter %q: %v", pk, err)
	}
}

func saveSearchableCandidate(t *testing.T, repo *VotingRepository, id, name, party, program string, createdAt int64) {
	t.Helper()
	if err := repo.SaveCandidate(newSearchableCandidate(id, name, party, program, createdAt)); err != nil {
		t.Fatalf("save candidate %q: %v", id, err)
	}
}

func saveSearchableSession(t *testing.T, repo *VotingRepository, id, title, status string, createdAt int64) {
	t.Helper()
	if err := repo.SaveSession(newSearchableSession(id, title, status, createdAt)); err != nil {
		t.Fatalf("save session %q: %v", id, err)
	}
}

// referenceVotingSearch runs the pre-index LIKE query directly and returns the
// ids (or public keys) in the listed order. It is the oracle the three voting
// searches must keep satisfying; the predicate is written out per table instead
// of reusing the repository's constants so a change to a repository cannot
// silently change both sides of the comparison.
func referenceVotingSearch(t *rapid.T, db *sql.DB, table, order, idColumn string, columns []string, term string, limit, offset int) []string {
	if limit <= 0 {
		limit = -1
	}
	if offset < 0 {
		offset = 0
	}
	query := fmt.Sprintf(`SELECT %s FROM %s ORDER BY %s LIMIT ? OFFSET ?`, idColumn, table, order)
	args := []any{limit, offset}
	if like, ok := likeContains(term); ok {
		predicates := make([]string, len(columns))
		for i, column := range columns {
			predicates[i] = fmt.Sprintf(`lower(%s) LIKE ? ESCAPE '\'`, column)
		}
		query = fmt.Sprintf(`SELECT %s FROM %s WHERE %s ORDER BY %s LIMIT ? OFFSET ?`,
			idColumn, table, strings.Join(predicates, " OR "), order)
		args = make([]any, 0, len(columns)+2)
		for range columns {
			args = append(args, like)
		}
		args = append(args, limit, offset)
	}
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatalf("reference %s search: %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan %s id: %v", table, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate %s ids: %v", table, err)
	}
	return ids
}

func generateVotingTerm(t *rapid.T, fields []string) string {
	// Half the terms are substrings of stored fields (so matches exist and the
	// generated length includes 1-2 runes), the rest are arbitrary generated
	// text (so misses, wildcards and escapes are exercised too).
	if rapid.Bool().Draw(t, "fromField") {
		field := rapid.SampledFrom(fields).Draw(t, "field")
		runes := []rune(field)
		if len(runes) > 0 {
			start := rapid.IntRange(0, len(runes)-1).Draw(t, "start")
			end := rapid.IntRange(start+1, len(runes)).Draw(t, "end")
			term := string(runes[start:end])
			if rapid.Bool().Draw(t, "caseFlip") {
				term = strings.ToUpper(term)
			}
			return term
		}
	}
	return generatedVotingText(t, "term", 10)
}

func votingSessionIDs(t searchFatalf, repo *VotingRepository, term string, limit, offset int) []string {
	sessions, err := repo.ListMatchingSessions(term, limit, offset)
	if err != nil {
		t.Fatalf("ListMatchingSessions(%q, %d, %d): %v", term, limit, offset, err)
	}
	ids := make([]string, len(sessions))
	for i, session := range sessions {
		ids[i] = session.ID
	}
	return ids
}

func votingCandidateIDs(t searchFatalf, repo *VotingRepository, term string, limit, offset int) []string {
	candidates, err := repo.ListMatchingCandidates(term, limit, offset)
	if err != nil {
		t.Fatalf("ListMatchingCandidates(%q, %d, %d): %v", term, limit, offset, err)
	}
	ids := make([]string, len(candidates))
	for i, candidate := range candidates {
		ids[i] = candidate.ID
	}
	return ids
}

func votingVoterIDs(t searchFatalf, repo *VotingRepository, term string, limit, offset int) []string {
	voters, err := repo.ListMatchingVoters(term, limit, offset)
	if err != nil {
		t.Fatalf("ListMatchingVoters(%q, %d, %d): %v", term, limit, offset, err)
	}
	ids := make([]string, len(voters))
	for i, voter := range voters {
		ids[i] = voter.PublicKey
	}
	return ids
}

// TestVotingSessionSearchMatchesLikeOracle pins ListMatchingSessions to the LIKE
// scan it replaced for generated rows and terms. The generated terms include
// short and blank terms (which must use the fallback), wildcard and escape
// characters, non-ASCII text and stored NUL bytes (where the trigram tokenizer
// and LIKE disagree, so the candidate re-check has to drop the extra row).
func TestVotingSessionSearchMatchesLikeOracle(t *testing.T) {
	repo, db := setupVotingSearchDB(t)
	require.True(t, repo.ftsAvailable, "the voting repository did not build its search indexes; the oracle would only re-test LIKE")

	var seq atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		fields := make([]string, 0, 6)
		for i := 0; i < 2; i++ {
			id := fmt.Sprintf("%s-%d", generatedVotingText(t, fmt.Sprintf("id%d", i), 8), seq.Add(1))
			title := generatedVotingText(t, fmt.Sprintf("title%d", i), 14)
			status := generatedVotingText(t, fmt.Sprintf("status%d", i), 4)
			createdAt := rapid.Int64Range(1, 4).Draw(t, fmt.Sprintf("created%d", i))
			if err := repo.SaveSession(newSearchableSession(id, title, status, createdAt)); err != nil {
				t.Fatalf("save session %q: %v", id, err)
			}
			fields = append(fields, id, title, status)
		}

		term := generateVotingTerm(t, fields)
		limit := rapid.IntRange(0, 10).Draw(t, "limit")
		offset := rapid.IntRange(0, 5).Draw(t, "offset")
		want := referenceVotingSearch(t, db, "voting_sessions", "created_at DESC, id", "id",
			[]string{"id", "title", "status"}, term, limit, offset)
		got := votingSessionIDs(t, repo, term, limit, offset)
		if !equalStringSlices(got, want) {
			t.Fatalf("term %q limit %d offset %d: got %v, want LIKE oracle %v", term, limit, offset, got, want)
		}
	})
}

// TestVotingCandidateSearchMatchesLikeOracle is the candidate surface's twin of
// the session oracle test.
func TestVotingCandidateSearchMatchesLikeOracle(t *testing.T) {
	repo, db := setupVotingSearchDB(t)
	require.True(t, repo.ftsAvailable, "the voting repository did not build its search indexes")

	var seq atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		fields := make([]string, 0, 8)
		for i := 0; i < 2; i++ {
			id := fmt.Sprintf("%s-%d", generatedVotingText(t, fmt.Sprintf("id%d", i), 8), seq.Add(1))
			name := generatedVotingText(t, fmt.Sprintf("name%d", i), 12)
			party := generatedVotingText(t, fmt.Sprintf("party%d", i), 6)
			program := generatedVotingText(t, fmt.Sprintf("program%d", i), 12)
			createdAt := rapid.Int64Range(1, 4).Draw(t, fmt.Sprintf("created%d", i))
			if err := repo.SaveCandidate(newSearchableCandidate(id, name, party, program, createdAt)); err != nil {
				t.Fatalf("save candidate %q: %v", id, err)
			}
			fields = append(fields, id, name, party, program)
		}

		term := generateVotingTerm(t, fields)
		limit := rapid.IntRange(0, 10).Draw(t, "limit")
		offset := rapid.IntRange(0, 5).Draw(t, "offset")
		want := referenceVotingSearch(t, db, "candidates", "created_at DESC, id", "id",
			[]string{"id", "name", "party", "program"}, term, limit, offset)
		got := votingCandidateIDs(t, repo, term, limit, offset)
		if !equalStringSlices(got, want) {
			t.Fatalf("term %q limit %d offset %d: got %v, want LIKE oracle %v", term, limit, offset, got, want)
		}
	})
}

// TestVotingVoterSearchMatchesLikeOracle is the voter surface's twin of the
// session oracle test. The voter id is the public key, which is also the list's
// tie-breaker column.
func TestVotingVoterSearchMatchesLikeOracle(t *testing.T) {
	repo, db := setupVotingSearchDB(t)
	require.True(t, repo.ftsAvailable, "the voting repository did not build its search indexes")

	var seq atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		fields := make([]string, 0, 4)
		for i := 0; i < 2; i++ {
			pk := fmt.Sprintf("%s-%d", generatedVotingText(t, fmt.Sprintf("pk%d", i), 8), seq.Add(1))
			name := generatedVotingText(t, fmt.Sprintf("name%d", i), 14)
			registeredAt := rapid.Int64Range(1, 4).Draw(t, fmt.Sprintf("registered%d", i))
			if err := repo.SaveVoter(newSearchableVoter(pk, name, registeredAt)); err != nil {
				t.Fatalf("save voter %q: %v", pk, err)
			}
			fields = append(fields, pk, name)
		}

		term := generateVotingTerm(t, fields)
		limit := rapid.IntRange(0, 10).Draw(t, "limit")
		offset := rapid.IntRange(0, 5).Draw(t, "offset")
		want := referenceVotingSearch(t, db, "voters", "registered_at DESC, public_key", "public_key",
			[]string{"name", "public_key"}, term, limit, offset)
		got := votingVoterIDs(t, repo, term, limit, offset)
		if !equalStringSlices(got, want) {
			t.Fatalf("term %q limit %d offset %d: got %v, want LIKE oracle %v", term, limit, offset, got, want)
		}
	})
}

// TestVotingSearchReadsFTSIndexes proves each search queries its own index for a
// searchable term rather than silently taking the LIKE path (the oracle tests
// cannot tell those apart when the index is correct). The three indexes are
// independent, so dropping one must not disturb the other two.
func TestVotingSearchReadsFTSIndexes(t *testing.T) {
	repo, _ := setupVotingSearchDB(t)
	saveSearchableVoter(t, repo, "voter-1", "needle-alpha", 1)
	saveSearchableCandidate(t, repo, "cand-1", "needle-alpha", "party", "program", 1)
	saveSearchableSession(t, repo, "sess-1", "needle-alpha", "draft", 1)

	if got := votingVoterIDs(t, repo, "needle", 10, 0); !equalStringSlices(got, []string{"voter-1"}) {
		t.Fatalf("voter search = %v, want [voter-1]", got)
	}
	if got := votingCandidateIDs(t, repo, "needle", 10, 0); !equalStringSlices(got, []string{"cand-1"}) {
		t.Fatalf("candidate search = %v, want [cand-1]", got)
	}
	if got := votingSessionIDs(t, repo, "needle", 10, 0); !equalStringSlices(got, []string{"sess-1"}) {
		t.Fatalf("session search = %v, want [sess-1]", got)
	}

	if _, err := repo.db.Exec(`DROP TABLE voting_sessions_fts`); err != nil {
		t.Fatalf("drop session search index: %v", err)
	}
	if _, err := repo.ListMatchingSessions("needle", 10, 0); err == nil {
		t.Fatal("a searchable session term must read the FTS index, not fall back to LIKE")
	}
	if got := votingCandidateIDs(t, repo, "needle", 10, 0); !equalStringSlices(got, []string{"cand-1"}) {
		t.Fatalf("candidate search broke with the session index: %v", got)
	}

	if _, err := repo.db.Exec(`DROP TABLE candidates_fts`); err != nil {
		t.Fatalf("drop candidate search index: %v", err)
	}
	if _, err := repo.ListMatchingCandidates("needle", 10, 0); err == nil {
		t.Fatal("a searchable candidate term must read the FTS index, not fall back to LIKE")
	}

	if _, err := repo.db.Exec(`DROP TABLE voters_fts`); err != nil {
		t.Fatalf("drop voter search index: %v", err)
	}
	if _, err := repo.ListMatchingVoters("needle", 10, 0); err == nil {
		t.Fatal("a searchable voter term must read the FTS index, not fall back to LIKE")
	}
	// Short terms never used an index and must keep working.
	if got := votingVoterIDs(t, repo, "ne", 10, 0); !equalStringSlices(got, []string{"voter-1"}) {
		t.Fatalf("short-term voter fallback = %v, want [voter-1]", got)
	}
}

// TestVotingSearchIndexesAreUsedAndMaintained proves the repository takes the
// FTS paths and that the triggers keep the three indexes in step with their
// tables: INSERT, UPDATE, INSERT OR REPLACE and DELETE leave the search results
// equal to what the LIKE scan would return. The maintenance assertion joins the
// live rows, so an index entry left behind by REPLACE (whose delete phase fires
// no delete trigger) is allowed only while it cannot surface as a result; the
// search assertions pin that.
func TestVotingSearchIndexesAreUsedAndMaintained(t *testing.T) {
	repo, _ := setupVotingSearchDB(t)
	require.True(t, repo.ftsAvailable, "the voting repository did not build its search indexes")

	requireLiveIndexRows := func(what string) {
		t.Helper()
		checks := []struct {
			table string
			query string
		}{
			{
				table: "voters",
				query: `SELECT COUNT(*) FROM voters v JOIN voters_fts f ON f.rowid = v.rowid
					WHERE f.name = lower(v.name) AND f.public_key = lower(v.public_key)`,
			},
			{
				table: "candidates",
				query: `SELECT COUNT(*) FROM candidates c JOIN candidates_fts f ON f.rowid = c.rowid
					WHERE f.id = lower(c.id) AND f.name = lower(c.name)
					  AND f.party = lower(c.party) AND f.program = lower(c.program)`,
			},
			{
				table: "voting_sessions",
				query: `SELECT COUNT(*) FROM voting_sessions s JOIN voting_sessions_fts f ON f.rowid = s.rowid
					WHERE f.id = lower(s.id) AND f.title = lower(s.title) AND f.status = lower(s.status)`,
			},
		}
		for _, check := range checks {
			var rows, matched int
			if err := repo.db.QueryRow(`SELECT COUNT(*) FROM ` + check.table).Scan(&rows); err != nil {
				t.Fatalf("%s: count %s rows: %v", what, check.table, err)
			}
			if err := repo.db.QueryRow(check.query).Scan(&matched); err != nil {
				t.Fatalf("%s: verify %s indexed text: %v", what, check.table, err)
			}
			if matched != rows {
				t.Fatalf("%s: %d of %d %s rows carry stale indexed text", what, rows-matched, rows, check.table)
			}
		}
	}

	saveSearchableVoter(t, repo, "voter-alpha", "needle-alpha", 1)
	saveSearchableCandidate(t, repo, "cand-alpha", "needle-alpha", "needle-party", "needle-program", 1)
	saveSearchableSession(t, repo, "sess-alpha", "needle-alpha", "needle-status", 1)

	if got := votingVoterIDs(t, repo, "needle", 10, 0); !equalStringSlices(got, []string{"voter-alpha"}) {
		t.Fatalf("insert voter search = %v, want [voter-alpha]", got)
	}
	if got := votingCandidateIDs(t, repo, "needle", 10, 0); !equalStringSlices(got, []string{"cand-alpha"}) {
		t.Fatalf("insert candidate search = %v, want [cand-alpha]", got)
	}
	if got := votingSessionIDs(t, repo, "needle", 10, 0); !equalStringSlices(got, []string{"sess-alpha"}) {
		t.Fatalf("insert session search = %v, want [sess-alpha]", got)
	}
	requireLiveIndexRows("after insert")

	// Voter and session have explicit update paths; candidates are REPLACEd
	// through SaveCandidate. All three must stop matching the old text.
	voter, err := repo.GetVoter("voter-alpha")
	require.NoError(t, err)
	voter.Name = "replaced-gamma"
	require.NoError(t, repo.UpdateVoter(voter))
	session, err := repo.GetSession("sess-alpha")
	require.NoError(t, err)
	session.Title = "replaced-gamma"
	session.Status = "replaced-gamma"
	require.NoError(t, repo.UpdateSession(session))
	saveSearchableCandidate(t, repo, "cand-alpha", "replaced-gamma", "replaced-gamma", "replaced-gamma", 1)

	if got := votingVoterIDs(t, repo, "needle", 10, 0); len(got) != 0 {
		t.Fatalf("voter old text still matches after update: %v", got)
	}
	if got := votingCandidateIDs(t, repo, "needle", 10, 0); len(got) != 0 {
		t.Fatalf("candidate old text still matches after replace: %v", got)
	}
	if got := votingSessionIDs(t, repo, "needle", 10, 0); len(got) != 0 {
		t.Fatalf("session old text still matches after update: %v", got)
	}
	if got := votingVoterIDs(t, repo, "gamma", 10, 0); !equalStringSlices(got, []string{"voter-alpha"}) {
		t.Fatalf("updated voter search = %v, want [voter-alpha]", got)
	}
	if got := votingCandidateIDs(t, repo, "gamma", 10, 0); !equalStringSlices(got, []string{"cand-alpha"}) {
		t.Fatalf("replaced candidate search = %v, want [cand-alpha]", got)
	}
	if got := votingSessionIDs(t, repo, "gamma", 10, 0); !equalStringSlices(got, []string{"sess-alpha"}) {
		t.Fatalf("updated session search = %v, want [sess-alpha]", got)
	}
	requireLiveIndexRows("after update")

	// There are no delete use cases for these registries; the maintenance
	// contract is still the trigger's, so exercise the DELETE statements
	// directly.
	if _, err := repo.db.Exec(`DELETE FROM voters WHERE public_key = 'voter-alpha'`); err != nil {
		t.Fatalf("delete voter: %v", err)
	}
	if _, err := repo.db.Exec(`DELETE FROM candidates WHERE id = 'cand-alpha'`); err != nil {
		t.Fatalf("delete candidate: %v", err)
	}
	if _, err := repo.db.Exec(`DELETE FROM voting_sessions WHERE id = 'sess-alpha'`); err != nil {
		t.Fatalf("delete session: %v", err)
	}
	if got := votingVoterIDs(t, repo, "gamma", 10, 0); len(got) != 0 {
		t.Fatalf("deleted voter still matches: %v", got)
	}
	if got := votingCandidateIDs(t, repo, "gamma", 10, 0); len(got) != 0 {
		t.Fatalf("deleted candidate still matches: %v", got)
	}
	if got := votingSessionIDs(t, repo, "gamma", 10, 0); len(got) != 0 {
		t.Fatalf("deleted session still matches: %v", got)
	}
	requireLiveIndexRows("after delete")

	// The candidate REPLACE above left its old index entry behind; the deletes
	// freed that rowid, so this insert reuses it. The trigger's own INSERT
	// inherits the OR REPLACE conflict resolution of SaveCandidate's statement,
	// so the reused rowid must replace the stale entry instead of failing.
	saveSearchableCandidate(t, repo, "cand-fresh", "fresh-epsilon", "party", "program", 1)
	if got := votingCandidateIDs(t, repo, "epsilon", 10, 0); !equalStringSlices(got, []string{"cand-fresh"}) {
		t.Fatalf("rowid-reusing candidate insert search = %v, want [cand-fresh]", got)
	}
	requireLiveIndexRows("after rowid reuse")
}

// TestVotingSearchIndexesBackfillLegacyRows covers the self-bootstrap upgrade: a
// database whose voting registries predate the indexes gets the three tables,
// their triggers and every existing row when the repository opens it.
func TestVotingSearchIndexesBackfillLegacyRows(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-voting-search.db")
	legacy, err := sql.Open("sqlite", DSN(dbPath))
	require.NoError(t, err, "open legacy database")
	_, err = legacy.Exec(`
		CREATE TABLE voters (
			public_key TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			has_voted INTEGER NOT NULL DEFAULT 0,
			vote_hash TEXT,
			registered_at INTEGER NOT NULL
		);
		CREATE TABLE candidates (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			party TEXT NOT NULL,
			program TEXT NOT NULL,
			description TEXT,
			image_url TEXT,
			vote_count INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		);
		CREATE TABLE voting_sessions (
			id TEXT PRIMARY KEY,
			title TEXT NOT NULL,
			description TEXT NOT NULL,
			start_time INTEGER NOT NULL,
			end_time INTEGER NOT NULL,
			status TEXT NOT NULL,
			candidates TEXT NOT NULL,
			created_at INTEGER NOT NULL
		);
		INSERT INTO voters (public_key, name, has_voted, vote_hash, registered_at)
			VALUES ('legacy-voter', 'Historic Marker', 0, NULL, 1);
		INSERT INTO candidates (id, name, party, program, description, image_url, vote_count, created_at)
			VALUES ('legacy-cand', 'Historic Marker', 'Party', 'Program', '', '', 0, 1);
		INSERT INTO voting_sessions (id, title, description, start_time, end_time, status, candidates, created_at)
			VALUES ('legacy-sess', 'Historic Marker', '', 1, 2, 'draft', '[]', 1);
	`)
	require.NoError(t, err, "create and seed legacy voting tables")
	require.NoError(t, legacy.Close())

	db, err := sql.Open("sqlite", DSN(dbPath))
	require.NoError(t, err, "reopen legacy database")
	defer func() { _ = db.Close() }()
	repo, err := NewVotingRepository(db)
	require.NoError(t, err, "open repository over legacy database")
	require.True(t, repo.ftsAvailable, "reopening the legacy database did not build the search indexes")

	if got := votingVoterIDs(t, repo, "historic", 10, 0); !equalStringSlices(got, []string{"legacy-voter"}) {
		t.Fatalf("legacy voter search = %v, want [legacy-voter]", got)
	}
	if got := votingCandidateIDs(t, repo, "historic", 10, 0); !equalStringSlices(got, []string{"legacy-cand"}) {
		t.Fatalf("legacy candidate search = %v, want [legacy-cand]", got)
	}
	if got := votingSessionIDs(t, repo, "historic", 10, 0); !equalStringSlices(got, []string{"legacy-sess"}) {
		t.Fatalf("legacy session search = %v, want [legacy-sess]", got)
	}
	for _, table := range []string{"voters_fts", "candidates_fts", "voting_sessions_fts"} {
		var indexed int
		if err := repo.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&indexed); err != nil {
			t.Fatalf("count %s rows: %v", table, err)
		}
		if indexed != 1 {
			t.Fatalf("backfilled %s rows = %d, want 1", table, indexed)
		}
	}
}

// TestVotingSearchDropsIndexFalsePositives pins the candidate re-check on each
// voting surface. The trigram tokenizer skips NUL bytes, so "ab\x00cd" is
// indexed with the trigram "abc" that lower(col) LIKE '%abc%' never matches.
// Returning those rows would make the indexed searches supersets of the scans
// they replaced.
func TestVotingSearchDropsIndexFalsePositives(t *testing.T) {
	repo, _ := setupVotingSearchDB(t)
	saveSearchableVoter(t, repo, "voter-nul", "ab\x00cd", 1)
	saveSearchableCandidate(t, repo, "cand-nul", "name", "party", "ab\x00cd", 1)
	saveSearchableSession(t, repo, "sess-nul", "ab\x00cd", "draft", 1)

	for _, table := range []string{"voters_fts", "candidates_fts", "voting_sessions_fts"} {
		var candidates int
		if err := repo.db.QueryRow(
			`SELECT COUNT(*) FROM `+table+` WHERE `+table+` MATCH ?`, `"abc"`,
		).Scan(&candidates); err != nil {
			t.Fatalf("probe %s: %v", table, err)
		}
		if candidates != 1 {
			t.Fatalf("raw %s candidates for \"abc\" = %d, want 1 (the re-check would be inert)", table, candidates)
		}
	}
	if got := votingVoterIDs(t, repo, "abc", 10, 0); len(got) != 0 {
		t.Fatalf("indexed voter search returned a row the LIKE scan does not match: %v", got)
	}
	if got := votingCandidateIDs(t, repo, "abc", 10, 0); len(got) != 0 {
		t.Fatalf("indexed candidate search returned a row the LIKE scan does not match: %v", got)
	}
	if got := votingSessionIDs(t, repo, "abc", 10, 0); len(got) != 0 {
		t.Fatalf("indexed session search returned a row the LIKE scan does not match: %v", got)
	}
}

// TestVotingSearchDenseTermFallsBackToScan covers the hybrid decision on all
// three surfaces: a term shared by more rows than maxFTSPageMatches must still
// return the complete result set (the LIKE fallback), not the bounded probe
// page, and paging inside that match set must stay correct.
func TestVotingSearchDenseTermFallsBackToScan(t *testing.T) {
	repo, _ := setupVotingSearchDB(t)

	const rows = maxFTSPageMatches + 8
	for i := 0; i < rows; i++ {
		saveSearchableVoter(t, repo, fmt.Sprintf("voter-dense-%03d", i), "shared-marker", int64(i+1))
		saveSearchableCandidate(t, repo, fmt.Sprintf("cand-dense-%03d", i), "shared-marker", "party", "program", int64(i+1))
		saveSearchableSession(t, repo, fmt.Sprintf("sess-dense-%03d", i), "shared-marker", "draft", int64(i+1))
	}

	if got := votingVoterIDs(t, repo, "shared-marker", 0, 0); len(got) != rows {
		t.Fatalf("dense voter search returned %d rows, want all %d", len(got), rows)
	}
	if got := votingCandidateIDs(t, repo, "shared-marker", 0, 0); len(got) != rows {
		t.Fatalf("dense candidate search returned %d rows, want all %d", len(got), rows)
	}
	if got := votingSessionIDs(t, repo, "shared-marker", 0, 0); len(got) != rows {
		t.Fatalf("dense session search returned %d rows, want all %d", len(got), rows)
	}
	if got := votingCandidateIDs(t, repo, "shared-marker", 10, 5); len(got) != 10 {
		t.Fatalf("dense candidate page = %d rows, want 10", len(got))
	}
}
