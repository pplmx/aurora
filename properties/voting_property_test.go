package properties

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/app/container"
	"github.com/pplmx/aurora/internal/app/votingapp"
	"github.com/pplmx/aurora/internal/domain/voting"
)

// countingBus is not needed: the real container wires the audit bus. The
// fixture only needs the repositories and the ledger.

func registerVoters(t testTB, h *container.Container, n int, seq *atomic.Uint64) []*votingapp.VoterResponse {
	t.Helper()
	uc := votingapp.NewRegisterVoterUseCase(h.VotingRepository())
	voters := make([]*votingapp.VoterResponse, n)
	for i := range voters {
		v, err := uc.Execute(votingapp.RegisterVoterRequest{
			Name: fmt.Sprintf("voter-%d-%d", seq.Add(1), i),
		})
		if err != nil {
			t.Fatalf("register voter %d: %v", i, err)
		}
		voters[i] = v
	}
	return voters
}

func registerCandidates(t testTB, h *container.Container, n int, seq *atomic.Uint64) []*votingapp.CandidateResponse {
	t.Helper()
	uc := votingapp.NewRegisterCandidateUseCase(h.VotingRepository())
	candidates := make([]*votingapp.CandidateResponse, n)
	for i := range candidates {
		c, err := uc.Execute(votingapp.RegisterCandidateRequest{
			Name:    fmt.Sprintf("candidate-%d-%d", seq.Add(1), i),
			Party:   "Independent",
			Program: "property test",
		})
		if err != nil {
			t.Fatalf("register candidate %d: %v", i, err)
		}
		candidates[i] = c
	}
	return candidates
}

func openActiveSession(t testTB, h *container.Container, title string, candidateIDs []string) string {
	t.Helper()
	now := time.Now().Unix()
	created, err := votingapp.NewCreateSessionUseCase(h.VotingRepository()).Execute(votingapp.CreateSessionRequest{
		Title:        title,
		Description:  "property test",
		CandidateIDs: candidateIDs,
		StartTime:    now - 60,
		EndTime:      now + 3600,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	repo := h.VotingRepository()
	session, err := repo.GetSession(created.ID)
	if err != nil {
		t.Fatalf("read created session: %v", err)
	}
	session.Status = voting.SessionStatusActive
	if err := repo.UpdateSession(session); err != nil {
		t.Fatalf("activate session: %v", err)
	}
	return session.ID
}

// TestVotingTallyMatchesAcceptedBallots pins the counting contract: the results
// endpoint reports exactly the ballots the cast path accepted, per session and
// per candidate, and a rejected duplicate ballot changes neither the tally nor
// the ledger.
func TestVotingTallyMatchesAcceptedBallots(t *testing.T) {
	h := newHarness(t)
	var seq atomic.Uint64

	rapid.Check(t, func(t *rapid.T) {
		nVoters := rapid.IntRange(2, 4).Draw(t, "voters")
		nCandidates := rapid.IntRange(2, 4).Draw(t, "candidates")
		voters := registerVoters(t, h, nVoters, &seq)
		candidates := registerCandidates(t, h, nCandidates, &seq)

		// Two overlapping sessions: candidate 0 appears in both, which is the
		// "same candidate, different election" shape the session-scoped tally
		// exists for. A candidate outside both rosters gives the rejection path.
		rosterA := []string{candidates[0].ID, candidates[1].ID}
		rosterB := []string{candidates[0].ID, candidates[nCandidates-1].ID}
		sessionA := openActiveSession(t, h, fmt.Sprintf("A-%d", seq.Add(1)), rosterA)
		sessionB := openActiveSession(t, h, fmt.Sprintf("B-%d", seq.Add(1)), rosterB)
		rosterIDs := [2][]string{rosterA, rosterB}
		sessionIDs := [2]string{sessionA, sessionB}

		cast := votingapp.NewCastVoteUseCase(h.VotingRepository(), voting.NewEd25519Service(), h.VotingTransactions())
		cast.SetChain(h.Chain)

		attempts := rapid.IntRange(6, 24).Draw(t, "attempts")
		// Track expected counts only for accepted ballots.
		expected := map[string]map[string]int{sessionA: {}, sessionB: {}}
		accepted := 0
		startBlocks := h.Chain.Len()

		for i := 0; i < attempts; i++ {
			voterIdx := rapid.IntRange(0, nVoters-1).Draw(t, fmt.Sprintf("voter%d", i))
			sessionIdx := rapid.IntRange(0, 1).Draw(t, fmt.Sprintf("session%d", i))
			// Deliberately include a candidate outside the chosen roster.
			candidateIdx := rapid.IntRange(0, nCandidates-1).Draw(t, fmt.Sprintf("candidate%d", i))

			_, err := cast.Execute(votingapp.CastVoteRequest{
				SessionID:      sessionIDs[sessionIdx],
				VoterPublicKey: voters[voterIdx].PublicKey,
				CandidateID:    candidates[candidateIdx].ID,
				PrivateKey:     voters[voterIdx].PrivateKey,
			})
			inRoster := contains(rosterIDs[sessionIdx], candidates[candidateIdx].ID)
			switch {
			case err == nil:
				if !inRoster {
					t.Fatalf("ballot %d accepted for candidate outside session roster", i)
				}
				if expected[sessionIDs[sessionIdx]] == nil {
					expected[sessionIDs[sessionIdx]] = map[string]int{}
				}
				expected[sessionIDs[sessionIdx]][candidates[candidateIdx].ID]++
				accepted++
			case errors.Is(err, voting.ErrAlreadyVoted):
				// A duplicate ballot must not exist in the tally; the model only
				// updates on accepted calls, so nothing to do.
			case errors.Is(err, voting.ErrCandidateNotInSession):
				if inRoster {
					t.Fatalf("ballot %d rejected for a candidate in the roster: %v", i, err)
				}
			default:
				t.Fatalf("ballot %d failed unexpectedly: %v", i, err)
			}
		}

		if got := h.Chain.Len(); got != startBlocks+accepted {
			t.Fatalf("ledger grew by %d blocks, want one per accepted ballot (%d)", got-startBlocks, accepted)
		}

		results := votingapp.NewGetResultsUseCase(h.VotingRepository())
		for idx, sessionID := range sessionIDs {
			got, err := results.Execute(sessionID)
			if err != nil {
				t.Fatalf("results for session %d: %v", idx, err)
			}
			if got.SessionID != sessionID {
				t.Fatalf("results session id = %q, want %q", got.SessionID, sessionID)
			}
			if len(got.Candidates) != len(rosterIDs[idx]) {
				t.Fatalf("session %d reports %d candidates, want %d", idx, len(got.Candidates), len(rosterIDs[idx]))
			}
			total := 0
			for pos, candidate := range got.Candidates {
				if candidate.ID != rosterIDs[idx][pos] {
					t.Fatalf("candidate order changed: position %d is %q, want %q", pos, candidate.ID, rosterIDs[idx][pos])
				}
				want := expected[sessionID][candidate.ID]
				if candidate.VoteCount != want {
					t.Fatalf("session %d candidate %q tally = %d, want %d", idx, candidate.ID, candidate.VoteCount, want)
				}
				total += candidate.VoteCount
			}
			if got.TotalVotes != total {
				t.Fatalf("session %d total = %d, want sum of tallies %d", idx, got.TotalVotes, total)
			}
			// Session scoping: a candidate that appears only in session B must
			// never appear in session A's results. With two candidates the
			// rosters are identical, so there is no exclusive candidate to check.
			if idx == 0 && nCandidates >= 3 {
				onlyB := candidates[nCandidates-1].ID
				for _, candidate := range got.Candidates {
					if candidate.ID == onlyB {
						t.Fatalf("session A reports %q, which is only on session B's roster", onlyB)
					}
				}
			}
		}
	})
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// TestVotingRejectsForgedBallots covers the signature binding: knowing a
// registered voter's public key is not enough to cast their ballot, and a
// rejected forgery leaves the tally and the ledger unchanged.
func TestVotingRejectsForgedBallots(t *testing.T) {
	h := newHarness(t)
	var seq atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		voters := registerVoters(t, h, 2, &seq)
		candidates := registerCandidates(t, h, 1, &seq)
		sessionID := openActiveSession(t, h, fmt.Sprintf("forged-%d", seq.Add(1)), []string{candidates[0].ID})

		cast := votingapp.NewCastVoteUseCase(h.VotingRepository(), voting.NewEd25519Service(), h.VotingTransactions())
		cast.SetChain(h.Chain)
		blocksBefore := h.Chain.Len()

		_, err := cast.Execute(votingapp.CastVoteRequest{
			SessionID:      sessionID,
			VoterPublicKey: voters[0].PublicKey,
			CandidateID:    candidates[0].ID,
			PrivateKey:     voters[1].PrivateKey, // someone else's key
		})
		if !errors.Is(err, voting.ErrInvalidSignature) {
			t.Fatalf("forged ballot error = %v, want ErrInvalidSignature", err)
		}
		if got := h.Chain.Len(); got != blocksBefore {
			t.Fatalf("rejected forgery appended %d blocks", got-blocksBefore)
		}
		results, err := votingapp.NewGetResultsUseCase(h.VotingRepository()).Execute(sessionID)
		if err != nil {
			t.Fatalf("results: %v", err)
		}
		if results.TotalVotes != 0 {
			t.Fatalf("forged ballot was counted: total=%d", results.TotalVotes)
		}
	})
}

// TestVotingLifecycleGate checks that a ballot is admitted only while the
// session is explicitly active AND inside its configured window. The four
// rejected combinations are the historical lifecycle holes (draft, ended,
// before start, after end).
func TestVotingLifecycleGate(t *testing.T) {
	h := newHarness(t)
	var seq atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		voters := registerVoters(t, h, 1, &seq)
		candidates := registerCandidates(t, h, 1, &seq)

		status := rapid.SampledFrom([]string{
			voting.SessionStatusDraft, voting.SessionStatusActive, voting.SessionStatusEnded,
		}).Draw(t, "status")
		window := rapid.SampledFrom([]string{"past", "current", "future"}).Draw(t, "window")
		now := time.Now().Unix()
		var start, end int64
		switch window {
		case "past":
			start, end = now-7200, now-3600
		case "current":
			start, end = now-3600, now+3600
		default:
			start, end = now+3600, now+7200
		}

		created, err := votingapp.NewCreateSessionUseCase(h.VotingRepository()).Execute(votingapp.CreateSessionRequest{
			Title:        fmt.Sprintf("lifecycle-%d", seq.Add(1)),
			Description:  "property test",
			CandidateIDs: []string{candidates[0].ID},
			StartTime:    start,
			EndTime:      end,
		})
		if err != nil {
			t.Fatalf("create session: %v", err)
		}
		repo := h.VotingRepository()
		session, err := repo.GetSession(created.ID)
		if err != nil {
			t.Fatalf("read session: %v", err)
		}
		session.Status = status
		if err := repo.UpdateSession(session); err != nil {
			t.Fatalf("set status: %v", err)
		}

		cast := votingapp.NewCastVoteUseCase(repo, voting.NewEd25519Service(), h.VotingTransactions())
		cast.SetChain(h.Chain)
		blocksBefore := h.Chain.Len()
		_, castErr := cast.Execute(votingapp.CastVoteRequest{
			SessionID:      session.ID,
			VoterPublicKey: voters[0].PublicKey,
			CandidateID:    candidates[0].ID,
			PrivateKey:     voters[0].PrivateKey,
		})
		shouldAccept := status == voting.SessionStatusActive && window == "current"
		if shouldAccept && castErr != nil {
			t.Fatalf("active session inside its window rejected the ballot: %v", castErr)
		}
		if !shouldAccept && castErr == nil {
			t.Fatalf("session status=%s window=%s accepted a ballot", status, window)
		}
		results, err := votingapp.NewGetResultsUseCase(repo).Execute(session.ID)
		if err != nil {
			t.Fatalf("results: %v", err)
		}
		wantVotes := 0
		if shouldAccept {
			wantVotes = 1
		}
		if results.TotalVotes != wantVotes {
			t.Fatalf("total votes = %d, want %d (status=%s window=%s)", results.TotalVotes, wantVotes, status, window)
		}
		if got := h.Chain.Len(); got-blocksBefore != wantVotes {
			t.Fatalf("ledger grew by %d blocks, want %d", got-blocksBefore, wantVotes)
		}
	})
}

// TestSessionCreationValidation covers the roster and window rules: duplicate
// candidate ids and dangling references are refused, an end before start is
// refused, and a rejected create leaves no session row behind.
func TestSessionCreationValidation(t *testing.T) {
	h := newHarness(t)
	var seq atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		candidates := registerCandidates(t, h, 2, &seq)
		repo := h.VotingRepository()
		before, err := repo.ListSessions(0, 0)
		if err != nil {
			t.Fatalf("list sessions: %v", err)
		}
		now := time.Now().Unix()
		uc := votingapp.NewCreateSessionUseCase(repo)

		_, err = uc.Execute(votingapp.CreateSessionRequest{
			Title:        fmt.Sprintf("dup-%d", seq.Add(1)),
			Description:  "duplicate roster",
			CandidateIDs: []string{candidates[0].ID, candidates[0].ID},
			StartTime:    now, EndTime: now + 3600,
		})
		if !errors.Is(err, voting.ErrDuplicateCandidate) {
			t.Fatalf("duplicate roster error = %v, want ErrDuplicateCandidate", err)
		}

		_, err = uc.Execute(votingapp.CreateSessionRequest{
			Title:        fmt.Sprintf("dangling-%d", seq.Add(1)),
			Description:  "missing candidate",
			CandidateIDs: []string{"does-not-exist"},
			StartTime:    now, EndTime: now + 3600,
		})
		if !errors.Is(err, voting.ErrCandidateNotFound) {
			t.Fatalf("dangling roster error = %v, want ErrCandidateNotFound", err)
		}

		_, err = uc.Execute(votingapp.CreateSessionRequest{
			Title:        fmt.Sprintf("window-%d", seq.Add(1)),
			Description:  "bad window",
			CandidateIDs: []string{candidates[0].ID},
			StartTime:    now + 3600, EndTime: now,
		})
		if !errors.Is(err, voting.ErrInvalidSessionTime) {
			t.Fatalf("inverted window error = %v, want ErrInvalidSessionTime", err)
		}

		after, err := repo.ListSessions(0, 0)
		if err != nil {
			t.Fatalf("list sessions after: %v", err)
		}
		if len(after) != len(before) {
			t.Fatalf("rejected creates persisted %d sessions", len(after)-len(before))
		}
	})
}

// TestVotingDuplicateBallotIsRejected deterministically covers the one-ballot
// rule: the first ballot is accepted, the second for the same voter/session is
// ErrAlreadyVoted, and the tally counts exactly one.
func TestVotingDuplicateBallotIsRejected(t *testing.T) {
	h := newHarness(t)
	var seq atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		voters := registerVoters(t, h, 1, &seq)
		candidates := registerCandidates(t, h, 1, &seq)
		sessionID := openActiveSession(t, h, fmt.Sprintf("dup-%d", seq.Add(1)), []string{candidates[0].ID})
		cast := votingapp.NewCastVoteUseCase(h.VotingRepository(), voting.NewEd25519Service(), h.VotingTransactions())
		cast.SetChain(h.Chain)
		req := votingapp.CastVoteRequest{
			SessionID: sessionID, VoterPublicKey: voters[0].PublicKey,
			CandidateID: candidates[0].ID, PrivateKey: voters[0].PrivateKey,
		}
		if _, err := cast.Execute(req); err != nil {
			t.Fatalf("first ballot: %v", err)
		}
		if _, err := cast.Execute(req); !errors.Is(err, voting.ErrAlreadyVoted) {
			t.Fatalf("second ballot error = %v, want ErrAlreadyVoted", err)
		}
		results, err := votingapp.NewGetResultsUseCase(h.VotingRepository()).Execute(sessionID)
		if err != nil {
			t.Fatalf("results: %v", err)
		}
		if results.TotalVotes != 1 {
			t.Fatalf("total votes = %d, want 1", results.TotalVotes)
		}
	})
}

// TestConcurrentDuplicateBallotsHaveOneWinner covers the session claim under
// concurrency: several identical ballots race, exactly one is accepted, the
// tally counts one, and the ledger grows by one block.
func TestConcurrentDuplicateBallotsHaveOneWinner(t *testing.T) {
	h := newHarness(t)
	var seq atomic.Uint64
	voters := registerVoters(t, h, 1, &seq)
	candidates := registerCandidates(t, h, 1, &seq)
	sessionID := openActiveSession(t, h, fmt.Sprintf("race-%d", seq.Add(1)), []string{candidates[0].ID})
	cast := votingapp.NewCastVoteUseCase(h.VotingRepository(), voting.NewEd25519Service(), h.VotingTransactions())
	cast.SetChain(h.Chain)
	blocksBefore := h.Chain.Len()
	req := votingapp.CastVoteRequest{
		SessionID: sessionID, VoterPublicKey: voters[0].PublicKey,
		CandidateID: candidates[0].ID, PrivateKey: voters[0].PrivateKey,
	}
	const racers = 8
	errs := make(chan error, racers)
	for i := 0; i < racers; i++ {
		go func() {
			_, err := cast.Execute(req)
			errs <- err
		}()
	}
	successes := 0
	duplicates := 0
	for i := 0; i < racers; i++ {
		err := <-errs
		switch {
		case err == nil:
			successes++
		case errors.Is(err, voting.ErrAlreadyVoted):
			duplicates++
		default:
			t.Fatalf("unexpected concurrent ballot error: %v", err)
		}
	}
	if successes != 1 || duplicates != racers-1 {
		t.Fatalf("successes=%d duplicates=%d, want 1 and %d", successes, duplicates, racers-1)
	}
	results, err := votingapp.NewGetResultsUseCase(h.VotingRepository()).Execute(sessionID)
	if err != nil {
		t.Fatalf("results: %v", err)
	}
	if results.TotalVotes != 1 {
		t.Fatalf("total votes = %d, want 1", results.TotalVotes)
	}
	if got := h.Chain.Len(); got != blocksBefore+1 {
		t.Fatalf("ledger grew by %d blocks, want 1", got-blocksBefore)
	}
}
