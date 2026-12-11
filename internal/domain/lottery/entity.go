// Package lottery provides VRF-based transparent lottery functionality.
// It implements verifiable random function (VRF) to ensure fair and
// transparent winner selection that can be verified on-chain.
package lottery

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"math/bits"
	"regexp"
	"strings"
	"time"
)

const (
	MaxParticipants          = 10000
	MaxWinners               = 100
	MinSeedLength            = 3
	MaxSeedLength            = 256
	MaxParticipantNameLength = 100
	// DefaultWinnerCount is applied when a create request omits winner_count
	// (JSON zero value), matching the CLI's omitted `-c` fallback to the
	// configured lottery.defaultCount (3). See the create use case.
	DefaultWinnerCount = 3
)

var (
	validNameRegex = regexp.MustCompile(`^[\p{L}\p{N}\s\-_]+$`)
)

type LotteryRecord struct {
	ID              string   `json:"id"`
	BlockHeight     int64    `json:"block_height"`
	Seed            string   `json:"seed"`
	Participants    []string `json:"participants"`
	Winners         []string `json:"winners"`
	WinnerAddresses []string `json:"winner_addresses"`
	VRFProof        string   `json:"vrf_proof"`
	VRFOutput       string   `json:"vrf_output"`
	VRFPublicKey    string   `json:"vrf_public_key"`
	Timestamp       int64    `json:"timestamp"`
	Verified        bool     `json:"verified"`
}

// Validate checks the record's own shape: a usable seed, a participant list, and
// no more winners than participants.
//
// It deliberately does not check that WinnerAddresses lines up with Winners, or that
// the addresses are the ones the names derive. Those are integrity questions, and
// answering them needs the derivation; VerifyRecord in the app layer answers them, and
// every path that admits a record from outside — an export, an import — runs both. A
// caller that only wants to know whether a record is well-formed gets the cheap check.
func (r *LotteryRecord) Validate() error {
	if err := ValidateSeed(r.Seed); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	if err := ValidateParticipants(r.Participants); err != nil {
		return fmt.Errorf("participants: %w", err)
	}
	if err := ValidateWinnerCount(len(r.Winners), len(r.Participants)); err != nil {
		return fmt.Errorf("winners: %w", err)
	}
	return nil
}

func (r *LotteryRecord) ToJSON() (string, error) {
	data, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func SelectWinners(output []byte, participants []string, count int) []string {
	if len(participants) == 0 {
		return []string{}
	}

	if count >= len(participants) {
		result := make([]string, len(participants))
		copy(result, participants)
		return result
	}

	// The draw's output is a 32-byte VRF value. Reducing it with big.Int
	// allocated three values per round and the near-all coupon-collector path
	// runs ~n·ln(n) rounds, so that path spent most of its time in the
	// allocator. The fixed-width reducer below is the same arithmetic without
	// the allocations; other lengths (exported callers, tests) keep the
	// big.Int path so the selection sequence is unchanged for every input.
	if len(output) == 32 {
		return selectWinnersFixedWidth(output, participants, count)
	}
	return selectWinnersBigInt(output, participants, count)
}

// selectWinnersFixedWidth is SelectWinners for a 32-byte output: identical
// indexes, no per-round big.Int allocation. The roster cap keeps the []bool
// bookkeeping small; a direct caller passing a larger slice keeps the map so
// this function never allocates a bitmap the size of an absurd roster.
func selectWinnersFixedWidth(output []byte, participants []string, count int) []string {
	// A bitmap is cheaper than a map only when the draw is dense; for a small
	// winner count the bitmap's O(roster) allocation would dominate.
	if len(participants) <= 1<<20 && count >= len(participants)/4 {
		return selectWinnersFixedWidthSlice(output, participants, count)
	}
	return selectWinnersFixedWidthMap(output, participants, count)
}

func selectWinnersFixedWidthSlice(output []byte, participants []string, count int) []string {
	winners := make([]string, 0, count)
	used := make([]bool, len(participants))
	n := uint64(len(participants))
	var current [32]byte
	copy(current[:], output)

	for len(winners) < count {
		idx := int(mod256ByN(current, n))
		if !used[idx] {
			used[idx] = true
			winners = append(winners, participants[idx])
		}
		current = sha256.Sum256(current[:])
	}
	return winners
}

func selectWinnersFixedWidthMap(output []byte, participants []string, count int) []string {
	winners := make([]string, 0, count)
	used := make(map[int]bool, count*2)
	n := uint64(len(participants))
	var current [32]byte
	copy(current[:], output)

	for len(winners) < count {
		idx := int(mod256ByN(current, n))
		if !used[idx] {
			used[idx] = true
			winners = append(winners, participants[idx])
		}
		current = sha256.Sum256(current[:])
	}
	return winners
}

// mod256ByN returns the 256-bit big-endian value v modulo n, for n > 0, using
// four 128/64-bit divisions instead of allocating a big.Int.
func mod256ByN(v [32]byte, n uint64) uint64 {
	var rem uint64
	for i := 0; i < 32; i += 8 {
		word := binary.BigEndian.Uint64(v[i : i+8])
		_, rem = bits.Div64(rem, word, n)
	}
	return rem
}

// selectWinnersBigInt is the original arbitrary-width implementation, kept for
// non-32-byte outputs so an exported caller sees the same winners as before.
func selectWinnersBigInt(output []byte, participants []string, count int) []string {
	winners := make([]string, 0, count)
	used := make(map[int]bool)

	current := make([]byte, len(output))
	copy(current, output)

	for len(winners) < count && len(used) < len(participants) {
		num := new(big.Int).SetBytes(current)
		mod := big.NewInt(int64(len(participants)))
		idx := int(num.Mod(num, mod).Int64())

		if !used[idx] {
			used[idx] = true
			winners = append(winners, participants[idx])
		}

		hash := sha256.Sum256(current)
		current = hash[:]
	}

	return winners
}

// LotteryRecordID derives the deterministic identifier for a draw from its
// seed and VRF output. The identifier is part of the record's integrity
// surface: importers use it for collision detection, so verification must
// recompute it rather than trusting untrusted JSON metadata.
func LotteryRecordID(seed string, output []byte) string {
	idSrc := make([]byte, 0, len(seed)+len(output))
	idSrc = append(idSrc, seed...)
	idSrc = append(idSrc, output...)
	idHash := sha256.Sum256(idSrc)
	return hex.EncodeToString(idHash[:])[:16]
}

func CreateLotteryRecord(
	seed string,
	participants []string,
	winners []string,
	winnerAddrs []string,
	output []byte,
	proof []byte,
	publicKey string,
	blockHeight int64,
) *LotteryRecord {
	// Build a record ID that is unique per draw. The VRF `output` is the
	// critical disambiguator: it is derived from a freshly-generated
	// keypair inside DrawWinners, so two records produced by different
	// draws (even with the same seed and participants) will have distinct
	// outputs and therefore distinct IDs.
	//
	// Why this matters: the repository uses INSERT OR REPLACE keyed on
	// the ID, so two records with the same ID would silently overwrite
	// one another — unacceptable for an audit trail.
	return &LotteryRecord{
		ID:              LotteryRecordID(seed, output),
		Seed:            seed,
		Participants:    participants,
		Winners:         winners,
		WinnerAddresses: winnerAddrs,
		VRFProof:        hex.EncodeToString(proof),
		VRFOutput:       hex.EncodeToString(output),
		VRFPublicKey:    publicKey,
		BlockHeight:     blockHeight,
		Timestamp:       time.Now().Unix(),
	}
}

func ValidateParticipantName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return ErrEmptyParticipantName
	}
	if len(name) > MaxParticipantNameLength {
		return ErrParticipantNameTooLong
	}
	if !validNameRegex.MatchString(name) {
		return ErrInvalidParticipantName
	}
	return nil
}

func ValidateSeed(seed string) error {
	seed = strings.TrimSpace(seed)
	if len(seed) < MinSeedLength {
		return ErrSeedTooShort
	}
	if len(seed) > MaxSeedLength {
		return ErrSeedTooLong
	}
	return nil
}

func ValidateParticipants(participants []string) error {
	if len(participants) == 0 {
		return ErrNoParticipants
	}
	if len(participants) > MaxParticipants {
		return ErrTooManyParticipants
	}

	seen := make(map[string]bool)
	for _, p := range participants {
		p = strings.TrimSpace(p)
		if err := ValidateParticipantName(p); err != nil {
			return fmt.Errorf("invalid participant: %w", err)
		}
		if seen[p] {
			return ErrDuplicateParticipant
		}
		seen[p] = true
	}
	return nil
}

func ValidateWinnerCount(count, participantCount int) error {
	if count <= 0 {
		return ErrWinnerCountNotPositive
	}
	if count > MaxWinners {
		return ErrTooManyWinners
	}
	if count > participantCount {
		return ErrWinnersExceedParticipants
	}
	return nil
}

func SanitizeString(s string) string {
	s = strings.TrimSpace(s)
	s = regexp.MustCompile(`[\x00-\x1F\x7F]`).ReplaceAllString(s, "")
	return s
}

func NameToAddress(name string) string {
	h := sha256.Sum256([]byte(name))
	return "0x" + hex.EncodeToString(h[:20])
}
