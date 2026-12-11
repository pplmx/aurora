package lotteryapp

// Property coverage for B067 (ISS-256): the lottery use case serialized the
// on-chain audit record before deciding its Verified flag, so the immutable
// chain copy always said verified:false even though the DB, REST and CLI
// reported true. The property drives the real Create use case over a real
// SQLite repository and blockchain with generated draws, then compares the
// committed chain copy's Verified flag with an independent proof verification
// of the stored record.

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/lottery"
	"github.com/pplmx/aurora/internal/infra/blockchain"
	"github.com/pplmx/aurora/internal/infra/sqlite"
	"github.com/stretchr/testify/require"
)

// TestLotteryAuditBlockCarriesTheVerifiedDecision pins B067: for every
// generated valid draw, the on-chain JSON copy must be serialized only after
// verification, so its Verified field equals the independently verified proof
// outcome (true for a freshly drawn, untampered record) instead of being
// permanently false.
func TestLotteryAuditBlockCarriesTheVerifiedDecision(t *testing.T) {
	dir := t.TempDir()
	repo, err := sqlite.NewLotteryRepository(filepath.Join(dir, "aurora.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = repo.Close() })

	chain, err := blockchain.NewWithDB(repo.GetDB())
	require.NoError(t, err)
	uc := NewCreate(repo, chain)

	rapid.Check(t, func(t *rapid.T) {
		participants := drawParticipants(t)
		seed := rapid.StringMatching(`[A-Za-z0-9_-]{3,64}`).Draw(t, "seed")
		winnerCount := rapid.IntRange(1, len(participants)).Draw(t, "winnerCount")

		resp, err := uc.Execute(CreateLotteryRequest{
			Participants: strings.Join(participants, ","),
			Seed:         seed,
			WinnerCount:  winnerCount,
		})
		if err != nil {
			t.Fatalf("create draw with %d participants / %d winners: %v",
				len(participants), winnerCount, err)
		}
		if !resp.Verified {
			t.Fatalf("freshly drawn record was reported unverified: participants %v seed %q", participants, seed)
		}
		if resp.BlockHeight <= 0 {
			t.Fatalf("draw did not get a positive block height: %d", resp.BlockHeight)
		}

		stored, err := repo.GetByID(resp.ID)
		if err != nil {
			t.Fatalf("read stored draw %q: %v", resp.ID, err)
		}
		if stored == nil {
			t.Fatalf("stored draw %q not found", resp.ID)
		}
		if !stored.Verified || stored.BlockHeight != resp.BlockHeight {
			t.Fatalf("stored record verified=%v height=%d, response verified=%v height=%d",
				stored.Verified, stored.BlockHeight, resp.Verified, resp.BlockHeight)
		}

		// Verify the stored record through the independent audit path: a valid
		// proof must be the reason the serialized flag is true.
		report := VerifyRecord(stored)
		if !report.IntegrityOK || !report.ProofVerified {
			t.Fatalf("stored draw failed independent verification: integrity=%v proof=%v checks=%v",
				report.IntegrityOK, report.ProofVerified, report.Checks)
		}

		height := int(resp.BlockHeight)
		if height >= len(chain.Blocks) {
			t.Fatalf("chain has %d blocks but the draw claims height %d", len(chain.Blocks), height)
		}
		block := chain.Blocks[height]
		if block.Height != resp.BlockHeight {
			t.Fatalf("chain slot %d holds height %d", height, block.Height)
		}

		var chainRecord lottery.LotteryRecord
		if err := json.Unmarshal(block.Data, &chainRecord); err != nil {
			t.Fatalf("decode on-chain record at height %d: %v (%s)", height, err, block.Data)
		}
		if chainRecord.ID != resp.ID {
			t.Fatalf("on-chain record ID %q, want %q", chainRecord.ID, resp.ID)
		}
		if chainRecord.BlockHeight != resp.BlockHeight {
			t.Fatalf("on-chain block_height = %d, want %d", chainRecord.BlockHeight, resp.BlockHeight)
		}
		// The defect: this copy was serialized before verification and always
		// said false. It must now carry the same decision the audit path derives.
		if chainRecord.Verified != report.ProofVerified {
			t.Fatalf("on-chain Verified = %v, independently verified = %v (serialization must follow verification)",
				chainRecord.Verified, report.ProofVerified)
		}
		if chainRecord.Verified != stored.Verified {
			t.Fatalf("on-chain Verified = %v, stored record Verified = %v", chainRecord.Verified, stored.Verified)
		}
		if !chainRecord.Verified {
			t.Fatalf("valid on-chain record still says verified=false: %s", block.Data)
		}
	})
}

// drawParticipants returns 1..8 distinct generated participant names, each
// within the lottery name rules and stable across the same draw.
func drawParticipants(t *rapid.T) []string {
	n := rapid.IntRange(1, 8).Draw(t, "participantCount")
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("P%d", i)
	}
	return names
}
