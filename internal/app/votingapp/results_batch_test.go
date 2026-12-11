package votingapp

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pplmx/aurora/internal/domain/voting"
)

// batchMockRepo adds the optional batched capabilities on top of the original
// mock and fails loudly if the use case falls back to a point query: the whole
// point of the capability is that the page does not pay one round trip per
// candidate.
type batchMockRepo struct {
	*mockVotingRepo
	grouped        map[string]int
	groupedErr     error
	candidatesByID map[string]*voting.Candidate
	candidatesErr  error
	groupedCalls   int
	candidateCalls int
}

func (r *batchMockRepo) CountVotesBySessionGrouped(string) (map[string]int, error) {
	r.groupedCalls++
	return r.grouped, r.groupedErr
}

func (r *batchMockRepo) GetCandidatesByIDs([]string) (map[string]*voting.Candidate, error) {
	r.candidateCalls++
	return r.candidatesByID, r.candidatesErr
}

func (r *batchMockRepo) GetCandidate(string) (*voting.Candidate, error) {
	panic("GetCandidate must not be called when the batched capability exists")
}

func (r *batchMockRepo) CountVotesBySession(string, string) (int, error) {
	panic("CountVotesBySession must not be called when the grouped capability exists")
}

// TestGetResultsUseCase_BatchedPathMatchesPerCandidatePath pins the equivalence:
// the optional batched reads must produce exactly the same response as the
// original per-candidate path, including the zero row for a deleted candidate
// and the duplicate rows for a (legacy) duplicated roster.
func TestGetResultsUseCase_BatchedPathMatchesPerCandidatePath(t *testing.T) {
	base := &mockVotingRepo{
		candidates: []*voting.Candidate{
			{ID: "c1", Name: "Alice", Party: "A"},
			{ID: "c2", Name: "Bob", Party: "B"},
		},
		sessions: []*voting.Session{
			{ID: "s1", Candidates: []string{"c1", "c2", "deleted", "c1"}},
		},
		votes: []*voting.Vote{
			{ID: "v1", CandidateID: "c1", SessionID: "s1"},
			{ID: "v2", CandidateID: "c1", SessionID: "s1"},
			{ID: "v3", CandidateID: "c2", SessionID: "s1"},
		},
	}
	want, err := NewGetResultsUseCase(base).Execute("s1")
	require.NoError(t, err)

	batched := &batchMockRepo{
		mockVotingRepo: base,
		grouped:        map[string]int{"c1": 2, "c2": 1, "deleted": 0},
		candidatesByID: map[string]*voting.Candidate{
			"c1": base.candidates[0],
			"c2": base.candidates[1],
		},
	}
	got, err := NewGetResultsUseCase(batched).Execute("s1")
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.Equal(t, 1, batched.groupedCalls)
	require.Equal(t, 1, batched.candidateCalls)
}

// TestGetResultsUseCase_BatchReadErrorsSurface keeps the ISS-168 direction for
// the new path: a batched read failure is a real error, not a silent zero.
func TestGetResultsUseCase_BatchReadErrorsSurface(t *testing.T) {
	base := &mockVotingRepo{
		sessions: []*voting.Session{{ID: "s1", Candidates: []string{"c1"}}},
	}
	t.Run("grouped tally", func(t *testing.T) {
		repo := &batchMockRepo{mockVotingRepo: base, groupedErr: errors.New("database is locked")}
		_, err := NewGetResultsUseCase(repo).Execute("s1")
		require.Error(t, err)
	})
	t.Run("candidate batch", func(t *testing.T) {
		repo := &batchMockRepo{
			mockVotingRepo: base,
			grouped:        map[string]int{"c1": 1},
			candidatesErr:  errors.New("database is locked"),
		}
		_, err := NewGetResultsUseCase(repo).Execute("s1")
		require.Error(t, err)
	})
}
