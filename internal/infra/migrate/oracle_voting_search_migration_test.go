package migrate

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/pplmx/aurora/internal/domain/oracle"
	"github.com/pplmx/aurora/internal/domain/voting"
	"github.com/pplmx/aurora/internal/infra/sqlite"
	"github.com/stretchr/testify/require"
)

// oracleVotingSearchObjects lists every object migration 000012 creates: the
// four trigram tables and their three maintenance triggers each.
func oracleVotingSearchObjects() []string {
	return []string{
		"data_sources_fts", "data_sources_fts_ai", "data_sources_fts_ad", "data_sources_fts_au",
		"voting_sessions_fts", "voting_sessions_fts_ai", "voting_sessions_fts_ad", "voting_sessions_fts_au",
		"candidates_fts", "candidates_fts_ai", "candidates_fts_ad", "candidates_fts_au",
		"voters_fts", "voters_fts_ai", "voters_fts_ad", "voters_fts_au",
	}
}

// countSchemaObjects returns how many of the given objects exist in sqlite_master.
func countSchemaObjects(t *testing.T, db *sql.DB, objects []string) int {
	t.Helper()
	placeholders := ""
	for i := range objects {
		if i > 0 {
			placeholders += ", "
		}
		placeholders += "?"
	}
	args := make([]any, len(objects))
	for i, object := range objects {
		args[i] = object
	}
	var found int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE name IN (`+placeholders+`)`, args...,
	).Scan(&found))
	return found
}

// TestRealMigrations_OracleVotingSearchIndexUpgradeAndRollback covers migration
// 000012 in both directions: the triggers feed all four indexes for rows written
// after it exists, rollback drops only the derived tables and triggers, and
// re-applying backfills rows written while the indexes were gone.
func TestRealMigrations_OracleVotingSearchIndexUpgradeAndRollback(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "aurora.db")
	m, err := New(dbPath, realMigrationsDir())
	require.NoError(t, err)
	defer func() { _ = m.Close() }()

	version, err := m.Up(0)
	require.NoError(t, err)
	require.Equal(t, uint(12), version)

	db, err := sql.Open("sqlite", sqlite.DSN(dbPath))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	_, err = db.Exec(`
		INSERT INTO data_sources (id, name, url, type, created_at)
			VALUES ('src-1', 'Oracle Marker', 'https://example.invalid/oracle', 'json', 1);
		INSERT INTO voting_sessions (id, title, description, start_time, end_time, status, candidates, created_at)
			VALUES ('sess-1', 'Session Marker', '', 1, 2, 'active', '[]', 1);
		INSERT INTO candidates (id, name, party, program, description, image_url, vote_count, created_at)
			VALUES ('cand-1', 'Candidate Marker', 'Party', 'Program', '', '', 0, 1);
		INSERT INTO voters (public_key, name, has_voted, vote_hash, registered_at)
			VALUES ('voter-1', 'Voter Marker', 0, NULL, 1);
	`)
	require.NoError(t, err)

	indexed := map[string]int{}
	for _, table := range []string{"data_sources_fts", "voting_sessions_fts", "candidates_fts", "voters_fts"} {
		var count int
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&count))
		indexed[table] = count
	}
	require.Equal(t, 1, indexed["data_sources_fts"], "the insert trigger must index new sources")
	require.Equal(t, 1, indexed["voting_sessions_fts"], "the insert trigger must index new sessions")
	require.Equal(t, 1, indexed["candidates_fts"], "the insert trigger must index new candidates")
	require.Equal(t, 1, indexed["voters_fts"], "the insert trigger must index new voters")

	version, err = m.Down(1)
	require.NoError(t, err)
	require.Equal(t, uint(11), version)
	require.Zero(t, countSchemaObjects(t, db, oracleVotingSearchObjects()),
		"000012 rollback must drop every derived index and trigger")
	var sources, sessions, candidates, voters int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM data_sources`).Scan(&sources))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM voting_sessions`).Scan(&sessions))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM candidates`).Scan(&candidates))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM voters`).Scan(&voters))
	require.Equal(t, 1, sources, "rollback must keep the source rows")
	require.Equal(t, 1, sessions, "rollback must keep the session rows")
	require.Equal(t, 1, candidates, "rollback must keep the candidate rows")
	require.Equal(t, 1, voters, "rollback must keep the voter rows")

	version, err = m.Up(0)
	require.NoError(t, err)
	require.Equal(t, uint(12), version)
	for _, table := range []string{"data_sources_fts", "voting_sessions_fts", "candidates_fts", "voters_fts"} {
		var count int
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&count))
		require.Equal(t, 1, count, "re-applying 000012 must backfill %s", table)
	}
	var sourceID, sessionID, candidateID, voterPK string
	require.NoError(t, db.QueryRow(`SELECT id FROM data_sources_fts WHERE data_sources_fts MATCH '"marker"'`).Scan(&sourceID))
	require.Equal(t, "src-1", sourceID)
	require.NoError(t, db.QueryRow(`SELECT id FROM voting_sessions_fts WHERE voting_sessions_fts MATCH '"marker"'`).Scan(&sessionID))
	require.Equal(t, "sess-1", sessionID)
	require.NoError(t, db.QueryRow(`SELECT id FROM candidates_fts WHERE candidates_fts MATCH '"marker"'`).Scan(&candidateID))
	require.Equal(t, "cand-1", candidateID)
	require.NoError(t, db.QueryRow(`SELECT public_key FROM voters_fts WHERE voters_fts MATCH '"marker"'`).Scan(&voterPK))
	require.Equal(t, "voter-1", voterPK)

	// The rollback dropped the triggers with the tables; re-applying 000012
	// must recreate them, not merely backfill once.
	_, err = db.Exec(`
		INSERT INTO data_sources (id, name, url, type, created_at)
			VALUES ('src-2', 'Fresh Marker', 'https://example.invalid/fresh', 'json', 2);
		INSERT INTO voters (public_key, name, has_voted, vote_hash, registered_at)
			VALUES ('voter-2', 'Fresh Marker', 0, NULL, 2);
	`)
	require.NoError(t, err)
	var freshSources, freshVoters int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM data_sources_fts WHERE data_sources_fts MATCH '"fresh"'`).Scan(&freshSources))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM voters_fts WHERE voters_fts MATCH '"fresh"'`).Scan(&freshVoters))
	require.Equal(t, 1, freshSources, "000012 must recreate the source insert trigger")
	require.Equal(t, 1, freshVoters, "000012 must recreate the voter insert trigger")
}

// TestRealMigrations_AcceptsBootstrappedOracleVotingSearchIndexes proves the
// migration does not fight the self-bootstrap path: a database opened by the
// repositories already has the four index tables, their triggers and backfilled
// rows (a fresh API/desktop database never runs migrations), and applying 000012
// over it must be a no-op that keeps those rows searchable.
func TestRealMigrations_AcceptsBootstrappedOracleVotingSearchIndexes(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "aurora.db")

	oracleRepo, err := sqlite.NewOracleRepository(dbPath)
	require.NoError(t, err)
	require.NoError(t, oracleRepo.SaveSource(&oracle.DataSource{
		ID: "bootstrapped-src", Name: "Bootstrapped Feed",
		URL: "https://example.invalid/bootstrapped", Type: "json", Enabled: true, CreatedAt: 1,
	}))
	require.NoError(t, oracleRepo.Close())

	db, err := sql.Open("sqlite", sqlite.DSN(dbPath))
	require.NoError(t, err)
	votingRepo, err := sqlite.NewVotingRepository(db)
	require.NoError(t, err)
	require.NoError(t, votingRepo.SaveVoter(&voting.Voter{
		PublicKey: "bootstrapped-voter", Name: "Bootstrapped Voter", RegisteredAt: 1,
	}))
	require.NoError(t, votingRepo.SaveCandidate(&voting.Candidate{
		ID: "bootstrapped-cand", Name: "Bootstrapped Candidate",
		Party: "Independent", Program: "Bootstrapped Program", CreatedAt: 1,
	}))
	require.NoError(t, votingRepo.SaveSession(&voting.Session{
		ID: "bootstrapped-sess", Title: "Bootstrapped Session", Description: "",
		StartTime: 1, EndTime: 2, Status: voting.SessionStatusActive,
		Candidates: []string{"bootstrapped-cand"}, CreatedAt: 1,
	}))
	require.NoError(t, db.Close())

	m, err := New(dbPath, realMigrationsDir())
	require.NoError(t, err)
	version, err := m.Up(0)
	require.NoError(t, err, "migration must accept already-bootstrapped search indexes")
	require.Equal(t, uint(12), version)
	require.NoError(t, m.Close())

	oracleRepo, err = sqlite.NewOracleRepository(dbPath)
	require.NoError(t, err)
	defer func() { _ = oracleRepo.Close() }()
	sources, err := oracleRepo.ListMatchingSources("bootstrapped", 10, 0)
	require.NoError(t, err)
	require.Len(t, sources, 1)
	require.Equal(t, "bootstrapped-src", sources[0].ID)

	db, err = sql.Open("sqlite", sqlite.DSN(dbPath))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	votingRepo, err = sqlite.NewVotingRepository(db)
	require.NoError(t, err)

	voters, err := votingRepo.ListMatchingVoters("bootstrapped", 10, 0)
	require.NoError(t, err)
	require.Len(t, voters, 1, "migration must keep the bootstrapped voter searchable")
	require.Equal(t, "bootstrapped-voter", voters[0].PublicKey)

	candidates, err := votingRepo.ListMatchingCandidates("bootstrapped", 10, 0)
	require.NoError(t, err)
	require.Len(t, candidates, 1, "migration must keep the bootstrapped candidate searchable")
	require.Equal(t, "bootstrapped-cand", candidates[0].ID)

	sessions, err := votingRepo.ListMatchingSessions("bootstrapped", 10, 0)
	require.NoError(t, err)
	require.Len(t, sessions, 1, "migration must keep the bootstrapped session searchable")
	require.Equal(t, "bootstrapped-sess", sessions[0].ID)
}
