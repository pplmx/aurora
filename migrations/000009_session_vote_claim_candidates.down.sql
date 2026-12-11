-- Aurora v2.0: denormalize the ballot's candidate onto its session claim - Rollback
-- Version: 000009
--
-- Claims are the duplicate-ballot audit, so the rollback keeps them and only
-- drops the denormalized column. The table is rebuilt for the same reason the
-- up migration rebuilds it: DROP COLUMN is not universally available and the
-- copy must work on both the upgraded and the never-upgraded shape.
CREATE TABLE session_vote_claims_v9_down (
    session_id TEXT NOT NULL,
    voter_pk TEXT NOT NULL,
    vote_id TEXT NOT NULL UNIQUE,
    claimed_at INTEGER NOT NULL,
    PRIMARY KEY (session_id, voter_pk)
);

INSERT INTO session_vote_claims_v9_down
    (session_id, voter_pk, vote_id, claimed_at)
SELECT session_id, voter_pk, vote_id, claimed_at FROM session_vote_claims;

DROP TABLE session_vote_claims;
ALTER TABLE session_vote_claims_v9_down RENAME TO session_vote_claims;

CREATE INDEX IF NOT EXISTS idx_session_vote_claims_voter
    ON session_vote_claims(voter_pk);
