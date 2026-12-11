package votingapp

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/voting"
	"github.com/pplmx/aurora/internal/infra/blockchain"
	"github.com/pplmx/aurora/internal/infra/sqlite"
)

// B050 ("链上审计块非事务，半写留下残块"): a ballot used to append its audit
// block before the vote row, tally and claim transaction committed, so a
// rejected ballot could leave a permanent on-chain block with no vote. The
// property generates a valid election (candidate roster, voter, session window)
// and injects a failure at each write inside the ballot transaction. It asserts
// the whole ballot is all-or-nothing across the SQLite rows, the tally and the
// ledger:
//
//   - injected failure: the error is reported, no block is persisted or kept in
//     memory, and no vote/claim/tally/voter flag remains;
//   - success: exactly one block is persisted, the block height is stamped into
//     the ballot row and the response, and the tally is exactly one for the
//     chosen candidate.

var (
	errInjectedVoteSave = errors.New("injected vote save failure")
	errInjectedTally    = errors.New("injected tally increment failure")
)

// propertyFailingVotingRepo wraps the real SQLite repository and fails one
// generated step of the ballot transaction. Every other method is the
// production implementation, and WithTx keeps the failure active for the
// transaction-scoped repository the use case mutates.
type propertyFailingVotingRepo struct {
	*sqlite.VotingRepository
	failSaveVote  bool
	failIncrement bool
	tx            *sql.Tx
}

func (r *propertyFailingVotingRepo) scope() *sqlite.VotingRepository {
	if r.tx == nil {
		return r.VotingRepository
	}
	scoped, ok := r.VotingRepository.WithTx(r.tx).(*sqlite.VotingRepository)
	if !ok {
		panic("sqlite.VotingRepository.WithTx returned an unexpected type")
	}
	return scoped
}

func (r *propertyFailingVotingRepo) WithTx(tx *sql.Tx) voting.Repository {
	return &propertyFailingVotingRepo{
		VotingRepository: r.VotingRepository,
		failSaveVote:     r.failSaveVote,
		failIncrement:    r.failIncrement,
		tx:               tx,
	}
}

func (r *propertyFailingVotingRepo) SaveVote(vote *voting.Vote) error {
	if r.failSaveVote {
		return errInjectedVoteSave
	}
	return r.scope().SaveVote(vote)
}

func (r *propertyFailingVotingRepo) IncrementCandidateVoteCount(candidateID string) error {
	if r.failIncrement {
		return errInjectedTally
	}
	return r.scope().IncrementCandidateVoteCount(candidateID)
}

func propertyScalarInt(t *rapid.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var value int
	if err := db.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func TestCastVoteKeepsLedgerAndBallotAtomicOnGeneratedFailures(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tmp, err := os.MkdirTemp("", "aurora-vote-atomicity-*")
		if err != nil {
			t.Fatalf("mkdtemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmp) })

		candidateCount := rapid.IntRange(1, 3).Draw(t, "candidateCount")
		chosen := rapid.IntRange(0, candidateCount-1).Draw(t, "chosenCandidate")
		failure := rapid.SampledFrom([]string{"none", "save_vote", "increment_tally"}).Draw(t, "failurePoint")
		voterName := fmt.Sprintf("voter-%s", rapid.StringMatching(`[a-z]{1,8}`).Draw(t, "voterName"))
		sessionTitle := fmt.Sprintf("election-%s", rapid.StringMatching(`[a-z]{1,8}`).Draw(t, "sessionTitle"))
		window := rapid.Int64Range(30, 600).Draw(t, "windowSeconds")

		db, err := sql.Open("sqlite", sqlite.DSN(filepath.Join(tmp, "aurora.db")))
		if err != nil {
			t.Fatalf("open voting db: %v", err)
		}
		t.Cleanup(func() { _ = db.Close() })

		base, err := sqlite.NewVotingRepository(db)
		if err != nil {
			t.Fatalf("voting repository: %v", err)
		}
		chain, err := blockchain.NewWithDB(db)
		if err != nil {
			t.Fatalf("blockchain: %v", err)
		}

		repo := &propertyFailingVotingRepo{
			VotingRepository: base,
			failSaveVote:     failure == "save_vote",
			failIncrement:    failure == "increment_tally",
		}

		publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatalf("generate voter key: %v", err)
		}
		publicKeyText := base64.StdEncoding.EncodeToString(publicKey)
		voter := voting.NewVoter(voterName)
		voter.PublicKey = publicKeyText
		if err := base.SaveVoter(voter); err != nil {
			t.Fatalf("save voter: %v", err)
		}

		candidates := make([]*voting.Candidate, 0, candidateCount)
		candidateIDs := make([]string, 0, candidateCount)
		for i := 0; i < candidateCount; i++ {
			candidate := voting.NewCandidate(
				fmt.Sprintf("candidate-%d-%s", i, rapid.StringMatching(`[a-z]{1,6}`).Draw(t, "candidateName")),
				"Independent", "platform")
			if err := base.SaveCandidate(candidate); err != nil {
				t.Fatalf("save candidate %d: %v", i, err)
			}
			candidates = append(candidates, candidate)
			candidateIDs = append(candidateIDs, candidate.ID)
		}

		now := time.Now().Unix()
		session := voting.NewSession(sessionTitle, "atomicity", candidateIDs, now-window, now+window)
		session.Status = voting.SessionStatusActive
		if err := base.SaveSession(session); err != nil {
			t.Fatalf("save session: %v", err)
		}

		useCase := NewCastVoteUseCase(repo, voting.NewEd25519Service(), sqlite.NewTxManager(db))
		useCase.SetChain(chain)

		response, err := useCase.Execute(CastVoteRequest{
			VoterPublicKey: publicKeyText,
			CandidateID:    candidateIDs[chosen],
			PrivateKey:     base64.StdEncoding.EncodeToString(privateKey),
			SessionID:      session.ID,
		})

		blockCount := propertyScalarInt(t, db, `SELECT COUNT(*) FROM blocks WHERE height > 0`)
		voteCount := propertyScalarInt(t, db, `SELECT COUNT(*) FROM votes`)
		claimCount := propertyScalarInt(t, db, `SELECT COUNT(*) FROM session_vote_claims`)
		mappingCount := propertyScalarInt(t, db, `SELECT COUNT(*) FROM vote_sessions`)
		hasVoted := propertyScalarInt(t, db, `SELECT has_voted FROM voters WHERE public_key = ?`, publicKeyText)

		if failure != "none" {
			wantErr := errInjectedVoteSave
			if failure == "increment_tally" {
				wantErr = errInjectedTally
			}
			if !errors.Is(err, wantErr) {
				t.Fatalf("%s failure error = %v, want the injected error", failure, err)
			}
			if response != nil {
				t.Fatalf("%s failure returned a vote response %+v; a rejected ballot must not report success", failure, response)
			}
			if blockCount != 0 || len(chain.Blocks) != 1 {
				t.Fatalf("%s failure left %d persisted block(s) and %d in-memory block(s); the audit block must roll back with the ballot",
					failure, blockCount, len(chain.Blocks))
			}
			if voteCount != 0 || claimCount != 0 || mappingCount != 0 {
				t.Fatalf("%s failure left votes=%d claims=%d mappings=%d, want all 0",
					failure, voteCount, claimCount, mappingCount)
			}
			if hasVoted != 0 {
				t.Fatalf("%s failure left the lifetime voter flag set", failure)
			}
			for i, candidate := range candidates {
				if got := propertyScalarInt(t, db, `SELECT vote_count FROM candidates WHERE id = ?`, candidate.ID); got != 0 {
					t.Fatalf("%s failure left candidate %d (%s) tally at %d, want 0", failure, i, candidate.ID, got)
				}
			}
			return
		}

		if err != nil {
			t.Fatalf("valid ballot failed: %v", err)
		}
		if response == nil || response.BlockHeight <= 0 || response.BlockHeight != int64(blockCount) {
			t.Fatalf("response block height = %+v, want a positive height matching the %d persisted block(s)",
				response, blockCount)
		}
		if blockCount != 1 || len(chain.Blocks) != 2 {
			t.Fatalf("accepted ballot state: persisted blocks=%d in-memory=%d, want 1/2",
				blockCount, len(chain.Blocks))
		}
		if voteCount != 1 || claimCount != 1 || mappingCount != 1 || hasVoted != 1 {
			t.Fatalf("accepted ballot state: votes=%d claims=%d mappings=%d hasVoted=%d, want all 1",
				voteCount, claimCount, mappingCount, hasVoted)
		}
		for i, candidate := range candidates {
			want := 0
			if i == chosen {
				want = 1
			}
			if got := propertyScalarInt(t, db, `SELECT vote_count FROM candidates WHERE id = ?`, candidate.ID); got != want {
				t.Fatalf("candidate %d (%s) tally = %d, want %d; the tally must follow the chosen candidate",
					i, candidate.ID, got, want)
			}
		}

		var stampedHeight int64
		if err := db.QueryRow(`SELECT block_height FROM votes WHERE candidate_id = ?`, candidateIDs[chosen]).
			Scan(&stampedHeight); err != nil {
			t.Fatalf("read stored ballot height: %v", err)
		}
		if stampedHeight != response.BlockHeight {
			t.Fatalf("stored ballot block height = %d, response = %d; the row and the chain must name the same block",
				stampedHeight, response.BlockHeight)
		}
		payload := chain.BlockData()[0]
		for _, want := range []string{publicKeyText, candidateIDs[chosen], session.ID} {
			if !bytes.Contains([]byte(payload), []byte(want)) {
				t.Fatalf("on-chain payload %q does not name %q", payload, want)
			}
		}
	})
}
