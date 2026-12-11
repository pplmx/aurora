// Package bench holds the reproducible performance baseline for Aurora.
//
// The benchmarks are the measurement harness the optimisation phases compare
// against: each one runs the same public path the CLI, REST server and desktop
// use, against a seeded SQLite database whose size is part of the benchmark
// name (for example LotteryHistory/10000). Run them with `just bench`; the
// baseline report in docs/quality/ carries the recorded numbers and the machine
// they came from.
package bench

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/pplmx/aurora/internal/domain/lottery"
	"github.com/pplmx/aurora/internal/infra/blockchain"
	"github.com/pplmx/aurora/internal/records"
)

// benchParticipants builds n distinct valid participant names.
func benchParticipants(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("participant-%06d", i)
	}
	return names
}

// BenchmarkSelectWinners measures the winner-selection loop. The near-all
// case is deliberately included: it is the coupon-collector path where the
// selector keeps hashing until every participant has been drawn.
func BenchmarkSelectWinners(b *testing.B) {
	output := sha256.Sum256([]byte("baseline-seed"))
	cases := []struct {
		name  string
		n     int
		count int
	}{
		{"1000_of_10", 1000, 10},
		{"10000_of_10", 10000, 10},
		{"10000_nearall", 10000, 9999},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			participants := benchParticipants(tc.n)
			b.ResetTimer()
			for range b.N {
				if got := lottery.SelectWinners(output[:], participants, tc.count); len(got) != tc.count {
					b.Fatalf("selected %d winners, want %d", len(got), tc.count)
				}
			}
		})
	}
}

// BenchmarkVRFProve measures one proof, key generation excluded, because a draw
// pays for both but a re-verification (the audit path) pays only for Verify.
func BenchmarkVRFProve(b *testing.B) {
	_, sk, err := lottery.GenerateKeyPair()
	if err != nil {
		b.Fatalf("generate key: %v", err)
	}
	message := []byte("baseline-seed")
	b.ResetTimer()
	for range b.N {
		if _, _, err := lottery.VRFProve(sk, message); err != nil {
			b.Fatalf("prove: %v", err)
		}
	}
}

// BenchmarkVRFVerify measures verification of a fixed proof, the path
// `lottery verify` and the REST verify route take per record.
func BenchmarkVRFVerify(b *testing.B) {
	pk, sk, err := lottery.GenerateKeyPair()
	if err != nil {
		b.Fatalf("generate key: %v", err)
	}
	message := []byte("baseline-seed")
	output, proof, err := lottery.VRFProve(sk, message)
	if err != nil {
		b.Fatalf("prove: %v", err)
	}
	b.ResetTimer()
	for range b.N {
		if !lottery.VRFVerify(pk, message, output, proof) {
			b.Fatal("verify rejected a valid proof")
		}
	}
}

// BenchmarkNameToAddress measures the per-winner address derivation a draw pays
// once per selected winner.
func BenchmarkNameToAddress(b *testing.B) {
	for range b.N {
		_ = lottery.NameToAddress("participant-000001")
	}
}

// BenchmarkLotteryRecordJSON measures serialising a wide record: the import,
// export and chain-stamping paths all marshal it.
func BenchmarkLotteryRecordJSON(b *testing.B) {
	participants := benchParticipants(1000)
	winners := participants[:3]
	b.ResetTimer()
	for range b.N {
		if _, err := (&lottery.LotteryRecord{
			ID:           "record-1",
			BlockHeight:  1,
			Seed:         "baseline-seed",
			Participants: participants,
			Winners:      winners,
			VRFProof:     hex.EncodeToString(make([]byte, 96)),
			VRFOutput:    hex.EncodeToString(make([]byte, 32)),
			Timestamp:    1,
		}).ToJSON(); err != nil {
			b.Fatalf("marshal record: %v", err)
		}
	}
}

// BenchmarkRecordsParse measures decoding one ledger payload of each shape the
// window and `aurora blockchain records` render.
func BenchmarkRecordsParse(b *testing.B) {
	payloads := map[string]string{
		"token_transfer": "transfer|GLD|alice|bob",
		"voting_ballot":  "vote|voterpk|cand-1|session-1",
		"lottery_draw":   `{"id":"abc","seed":"s","participants":["A","B"],"winners":["B"],"verified":true}`,
		"oracle_value":   `{"source_id":"src-1","value":"42","timestamp":1}`,
	}
	for name, payload := range payloads {
		b.Run(name, func(b *testing.B) {
			for range b.N {
				if _, ok := records.Parse(payload); !ok {
					b.Fatal("payload did not decode")
				}
			}
		})
	}
}

// BenchmarkProofOfWorkRun measures one block mine at the production difficulty.
// The append benchmarks also pay this cost, so this isolates it.
func BenchmarkProofOfWorkRun(b *testing.B) {
	block := &blockchain.Block{
		Height:    1,
		PrevHash:  make([]byte, 32),
		Data:      []byte("baseline payload"),
		Timestamp: 1,
	}
	b.ResetTimer()
	for range b.N {
		pow := blockchain.NewProofOfWork(block)
		if _, _, err := pow.Run(context.Background()); err != nil {
			b.Fatalf("mine: %v", err)
		}
	}
}

// BenchmarkVRFKeyPair isolates key generation (two scalar/point operations plus
// 64 random bytes) from the proof itself.
func BenchmarkVRFKeyPair(b *testing.B) {
	for range b.N {
		if _, _, err := lottery.GenerateKeyPair(); err != nil {
			b.Fatalf("generate key: %v", err)
		}
	}
}
