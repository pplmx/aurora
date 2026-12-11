-- Aurora v2.0: denormalize the ballot's candidate onto its session claim
-- Version: 000009
--
-- The results page counted a session's ballots by joining every claim in the
-- session back to votes and grouping by candidate, so a results page paid one
-- vote-table lookup per ballot. The claim already names its vote; storing the
-- candidate beside it lets the tally read a covering index.
--
-- The table is rebuilt rather than ALTERed because SQLite's ADD COLUMN has no
-- IF NOT EXISTS: a self-bootstrapped database may already have the column
-- (the repository upgrades it before migrations run), and a migration that
-- added it unconditionally would fail there. The copy below only reads the
-- columns every version of the table has, then backfills from the immutable
-- vote rows, so it produces the same final schema on either input.
CREATE TABLE session_vote_claims_v9 (
    session_id TEXT NOT NULL,
    voter_pk TEXT NOT NULL,
    vote_id TEXT NOT NULL UNIQUE,
    candidate_id TEXT NOT NULL DEFAULT '',
    claimed_at INTEGER NOT NULL,
    PRIMARY KEY (session_id, voter_pk)
);

INSERT INTO session_vote_claims_v9
    (session_id, voter_pk, vote_id, candidate_id, claimed_at)
SELECT session_id, voter_pk, vote_id, '', claimed_at FROM session_vote_claims;

DROP TABLE session_vote_claims;
ALTER TABLE session_vote_claims_v9 RENAME TO session_vote_claims;

UPDATE session_vote_claims
SET candidate_id = COALESCE(
    (SELECT votes.candidate_id FROM votes WHERE votes.id = session_vote_claims.vote_id),
    ''
)
WHERE candidate_id = '';

CREATE INDEX IF NOT EXISTS idx_session_vote_claims_voter
    ON session_vote_claims(voter_pk);
CREATE INDEX IF NOT EXISTS idx_session_vote_claims_tally
    ON session_vote_claims(session_id, candidate_id);
