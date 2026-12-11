package properties

import (
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/voting"
)

// TestCommittedBallotIsWriteOnce covers the immutable-audit rule: re-saving an
// existing ballot id with different content must fail, and the stored ballot
// must remain the first one.
func TestCommittedBallotIsWriteOnce(t *testing.T) {
	h := newHarness(t)
	repo := h.VotingRepository()
	rapid.Check(t, func(t *rapid.T) {
		voteID := rapid.StringN(8, 24, -1).Draw(t, "voteID")
		voter := rapid.StringN(8, 24, -1).Draw(t, "voter")
		candidate := rapid.StringN(1, 16, -1).Draw(t, "candidate")
		first := voting.NewVote(voter, candidate, "sig-1", "message-1")
		first.ID = voteID
		if err := repo.SaveVote(first); err != nil {
			t.Fatalf("save first ballot: %v", err)
		}

		second := voting.NewVote(voter, candidate, "sig-2", "message-2")
		second.ID = voteID
		if err := repo.SaveVote(second); err == nil {
			t.Fatal("re-saving a committed ballot id succeeded")
		}

		ballots, err := repo.GetVotesByCandidate(candidate)
		if err != nil {
			t.Fatalf("read ballots: %v", err)
		}
		var stored *voting.Vote
		for _, ballot := range ballots {
			if ballot.ID == voteID {
				if stored != nil {
					t.Fatalf("ballot id %s stored twice", voteID)
				}
				stored = ballot
			}
		}
		if stored == nil {
			t.Fatalf("ballot %s disappeared", voteID)
		}
		if stored.Signature != "sig-1" || stored.Message != "message-1" {
			t.Fatalf("stored ballot was rewritten: %+v", stored)
		}

		// Read it back a second time and confirm the audit row is stable.
		again, err := repo.GetVotesByCandidate(candidate)
		if err != nil {
			t.Fatalf("second read: %v", err)
		}
		if len(again) != len(ballots) {
			t.Fatalf("ballot count changed between reads: %d then %d", len(ballots), len(again))
		}
	})
}
