// Reading a session's tally: the counting rule lives here, apart from the
// session lifecycle that produces the window and the ballot path that fills it.
package votingapp

import (
	"errors"
	"fmt"

	"github.com/pplmx/aurora/internal/domain/repoerr"
	"github.com/pplmx/aurora/internal/domain/voting"
)

// GetResultsUseCase returns the per-candidate tally for a session from its
// declared candidate roster, plus the total vote count (v1.23 Voting Results
// API). Votes are counted from the session's claim-winning ballots, not from
// the candidate's global lifetime vote_count: a candidate reused in another
// election must not carry those votes into this result (ISS-299).
type GetResultsUseCase struct {
	repo voting.Repository
}

// sessionTallyGroupReader is the optional batched-tally capability of a
// repository. The SQLite repository implements it with one grouped scan; a
// repository that does not (in-memory fakes, older adapters) keeps the
// per-candidate path. The use case must produce the same answer either way.
type sessionTallyGroupReader interface {
	CountVotesBySessionGrouped(sessionID string) (map[string]int, error)
}

// candidateBatchReader is the optional batched-candidate capability: one query
// for the whole roster instead of one point query per candidate.
type candidateBatchReader interface {
	GetCandidatesByIDs(ids []string) (map[string]*voting.Candidate, error)
}

func NewGetResultsUseCase(repo voting.Repository) *GetResultsUseCase {
	return &GetResultsUseCase{repo: repo}
}

func (uc *GetResultsUseCase) Execute(sessionID string) (*ResultsResponse, error) {
	session, err := uc.repo.GetSession(sessionID)
	if err != nil {
		if errors.Is(err, repoerr.ErrNotFound) {
			return nil, voting.ErrSessionNotFound
		}
		return nil, fmt.Errorf("failed to get session: %w", err)
	}
	if session == nil {
		return nil, voting.ErrSessionNotFound
	}

	// A page with C candidates used to pay one point query per candidate twice:
	// once for the candidate row and once for its session tally, and the tally
	// query re-scanned every claim in the session. Both capabilities are
	// optional so fakes and older repositories keep the per-candidate path.
	grouped, hasGrouped := uc.repo.(sessionTallyGroupReader)
	batched, hasBatched := uc.repo.(candidateBatchReader)

	var counts map[string]int
	if hasGrouped {
		counts, err = grouped.CountVotesBySessionGrouped(session.ID)
		if err != nil {
			return nil, fmt.Errorf("failed to count votes for session %s: %w", session.ID, err)
		}
	}
	var fetched map[string]*voting.Candidate
	if hasBatched && len(session.Candidates) > 0 {
		fetched, err = batched.GetCandidatesByIDs(session.Candidates)
		if err != nil {
			return nil, fmt.Errorf("failed to read candidates for session %s: %w", session.ID, err)
		}
	}

	candidates := make([]CandidateResult, 0, len(session.Candidates))
	total := 0
	for _, cid := range session.Candidates {
		var c *voting.Candidate
		if hasBatched {
			c = fetched[cid]
		} else {
			c, err = uc.repo.GetCandidate(cid)
			if err != nil {
				if errors.Is(err, repoerr.ErrNotFound) {
					// A candidate that has since been deleted still counts as 0
					// (same as the c == nil branch for in-memory fakes below).
					candidates = append(candidates, CandidateResult{ID: cid})
					continue
				}
				// A REAL read failure must abort the report: swallowing it here
				// silently under-counted the candidate and the total (L3, ISS-168).
				return nil, fmt.Errorf("failed to read candidate %s: %w", cid, err)
			}
		}
		if c == nil {
			// A candidate that has since been deleted still counts as 0.
			candidates = append(candidates, CandidateResult{ID: cid})
			continue
		}
		var voteCount int
		if hasGrouped {
			voteCount = counts[cid]
		} else {
			voteCount, err = uc.repo.CountVotesBySession(session.ID, cid)
			if err != nil {
				return nil, fmt.Errorf("failed to count votes for candidate %s: %w", cid, err)
			}
		}
		candidates = append(candidates, CandidateResult{
			ID:        c.ID,
			Name:      c.Name,
			Party:     c.Party,
			VoteCount: voteCount,
		})
		total += voteCount
	}

	return &ResultsResponse{
		SessionID:  session.ID,
		TotalVotes: total,
		Candidates: candidates,
	}, nil
}

// containsString reports whether list contains target (small lists; linear scan).
func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}
