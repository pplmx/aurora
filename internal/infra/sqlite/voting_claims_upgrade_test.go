package sqlite

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestVotingRepositoryUpgradesLegacyClaimsSchema covers the self-bootstrap
// path: a database created before the claim carried its candidate id must be
// upgraded in place (column + backfill + tally index), without losing claims.
func TestVotingRepositoryUpgradesLegacyClaimsSchema(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-voting.db")
	db, err := sql.Open("sqlite", DSN(dbPath))
	require.NoError(t, err)

	// The pre-000009 claims table: same keys, no candidate_id.
	_, err = db.Exec(`CREATE TABLE session_vote_claims (
		session_id TEXT NOT NULL,
		voter_pk TEXT NOT NULL,
		vote_id TEXT NOT NULL UNIQUE,
		claimed_at INTEGER NOT NULL,
		PRIMARY KEY (session_id, voter_pk)
	)`)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TABLE votes (
		id TEXT PRIMARY KEY, voter_pk TEXT NOT NULL, candidate_id TEXT NOT NULL,
		signature TEXT NOT NULL, message TEXT NOT NULL, timestamp INTEGER NOT NULL,
		block_height INTEGER NOT NULL
	)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO votes (id, voter_pk, candidate_id, signature, message, timestamp, block_height)
		VALUES ('v1', 'voter-1', 'c1', 'sig', 'msg', 1, 1)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO session_vote_claims (session_id, voter_pk, vote_id, claimed_at)
		VALUES ('s1', 'voter-1', 'v1', 1)`)
	require.NoError(t, err)

	repo, err := NewVotingRepository(db)
	require.NoError(t, err)
	require.NoError(t, repo.ensureClaimCandidateColumn())

	counts, err := repo.CountVotesBySessionGrouped("s1")
	require.NoError(t, err)
	require.Equal(t, map[string]int{"c1": 1}, counts)

	var candidateID string
	require.NoError(t, db.QueryRow(`SELECT candidate_id FROM session_vote_claims WHERE vote_id = 'v1'`).Scan(&candidateID))
	require.Equal(t, "c1", candidateID)

	var tallyIndex int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_session_vote_claims_tally'`).Scan(&tallyIndex))
	require.Equal(t, 1, tallyIndex)
}
