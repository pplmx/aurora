package properties

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/app/votingapp"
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

// groupedTallier is the optional denormalized-tally capability the SQLite
// repository adds for the results page.
type groupedTallier interface {
	CountVotesBySessionGrouped(sessionID string) (map[string]int, error)
}

// TestGroupedSessionTallyMatchesPerCandidateTally guards the denormalized
// candidate_id on session claims: for arbitrary accepted ballots, the one
// grouped index read must equal the per-candidate claim join, so the
// optimization cannot drift from the audit source of truth.
func TestGroupedSessionTallyMatchesPerCandidateTally(t *testing.T) {
	h := newHarness(t)
	var seq atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		nVoters := rapid.IntRange(2, 5).Draw(t, "voters")
		nCandidates := rapid.IntRange(2, 5).Draw(t, "candidates")
		voters := registerVoters(t, h, nVoters, &seq)
		candidates := registerCandidates(t, h, nCandidates, &seq)
		roster := make([]string, 0, len(candidates))
		for _, c := range candidates {
			roster = append(roster, c.ID)
		}
		sessionID := openActiveSession(t, h, fmt.Sprintf("tally-%d", seq.Add(1)), roster)

		cast := votingapp.NewCastVoteUseCase(h.VotingRepository(), voting.NewEd25519Service(), h.VotingTransactions())
		cast.SetChain(h.Chain)
		attempts := rapid.IntRange(5, 30).Draw(t, "attempts")
		for i := 0; i < attempts; i++ {
			voter := voters[rapid.IntRange(0, len(voters)-1).Draw(t, fmt.Sprintf("voter%d", i))]
			candidate := candidates[rapid.IntRange(0, len(candidates)-1).Draw(t, fmt.Sprintf("candidate%d", i))]
			_, err := cast.Execute(votingapp.CastVoteRequest{
				SessionID: sessionID, VoterPublicKey: voter.PublicKey,
				CandidateID: candidate.ID, PrivateKey: voter.PrivateKey,
			})
			if err != nil && !errors.Is(err, voting.ErrAlreadyVoted) {
				t.Fatalf("cast ballot %d: %v", i, err)
			}
		}

		repo := h.VotingRepository()
		tallier, ok := repo.(groupedTallier)
		if !ok {
			t.Fatal("the SQLite repository must implement the grouped tally capability")
		}
		grouped, err := tallier.CountVotesBySessionGrouped(sessionID)
		if err != nil {
			t.Fatalf("grouped tally: %v", err)
		}
		total := 0
		for _, candidate := range candidates {
			want, err := repo.CountVotesBySession(sessionID, candidate.ID)
			if err != nil {
				t.Fatalf("per-candidate tally: %v", err)
			}
			if got := grouped[candidate.ID]; got != want {
				t.Fatalf("grouped tally for %s = %d, want %d", candidate.ID, got, want)
			}
			total += want
		}
		groupedTotal := 0
		for _, count := range grouped {
			groupedTotal += count
		}
		if groupedTotal != total {
			t.Fatalf("grouped total = %d, want %d", groupedTotal, total)
		}
	})
}
