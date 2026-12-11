package cmd

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// propertyLotteryRecord is the subset of `lottery history --json` the generated
// lifecycle property checks. Decoding the document instead of matching text
// keeps the assertion on the values the command actually reports.
type propertyLotteryRecord struct {
	ID           string   `json:"id"`
	BlockHeight  int64    `json:"block_height"`
	Seed         string   `json:"seed"`
	Participants []string `json:"participants"`
	Winners      []string `json:"winners"`
	Verified     bool     `json:"verified"`
}

// TestLotteryResetLifecycleKeepsChainHandleUsable is the generated form of the
// B048 defect. `lottery reset` and `lottery db-info` used to Close the
// process-wide blockchain *sql.DB while leaving its sync.Once armed, so the
// next command in the same process received the closed handle. A real CLI
// process runs one command, but a composable flow (and these in-process tests)
// runs several.
//
// The property generates the participant list, seed, winner count, how many
// draws exist before a reset, and whether extra draws happen between commands.
// After every generated reset the chain, history and db-info must be genuinely
// empty, and every later create/verify must reuse a usable handle. Randomising
// the state before each reset matters: a closed singleton is only observable
// when a follow-up command actually runs, and the generated mixes vary which
// command follows the reset/db-info.
func TestLotteryResetLifecycleKeepsChainHandleUsable(t *testing.T) {
	withTempDir(t, func(t *testing.T) {
		setTestLocale(t, "en")

		rapid.Check(t, func(rt *rapid.T) {
			// run executes one command through the real root command and
			// reports the captured output; any command error fails the
			// generated case with enough context to reproduce it.
			run := func(context string, args ...string) string {
				rt.Helper()
				out, err := runCmd(t, args...)
				if err != nil {
					rt.Fatalf("%s: `%s` failed: %v (output: %s)",
						context, strings.Join(args, " "), err, out)
				}
				return out
			}
			blocks := func(context string) int {
				rt.Helper()
				var info struct {
					Blocks int `json:"blocks"`
				}
				out := run(context, "lottery", "db-info", "--json")
				if err := json.Unmarshal([]byte(out), &info); err != nil {
					rt.Fatalf("%s: decode db-info %q: %v", context, out, err)
				}
				return info.Blocks
			}
			history := func(context string) []propertyLotteryRecord {
				rt.Helper()
				out := run(context, "lottery", "history", "--json")
				var records []propertyLotteryRecord
				if err := json.Unmarshal([]byte(out), &records); err != nil {
					rt.Fatalf("%s: decode history %q: %v", context, out, err)
				}
				return records
			}
			assertChainValid := func(context string) {
				rt.Helper()
				var report struct {
					Valid bool `json:"valid"`
				}
				out := run(context, "blockchain", "verify", "--json")
				if err := json.Unmarshal([]byte(out), &report); err != nil {
					rt.Fatalf("%s: decode verify %q: %v", context, out, err)
				}
				if !report.Valid {
					rt.Fatalf("%s: chain reported invalid after a reset/db-info cycle", context)
				}
			}
			assertEmpty := func(context string) {
				rt.Helper()
				if got := blocks(context + " db-info"); got != 0 {
					rt.Fatalf("%s: db-info blocks = %d, want 0 after reset", context, got)
				}
				if got := len(history(context + " history")); got != 0 {
					rt.Fatalf("%s: history has %d records, want none after reset", context, got)
				}
				assertChainValid(context + " verify")
			}

			// Every generated case starts from a clean store, so a shrink or
			// replay attempt sees the same initial state regardless of how the
			// previous case left the shared singleton.
			run("pre-case reset", "lottery", "reset", "--confirm")
			assertEmpty("pre-case")

			participants := propertyParticipants(rt)
			seed := rapid.StringMatching(`[a-z0-9-]{3,32}`).Draw(rt, "seed")
			winnerCount := rapid.IntRange(1, len(participants)).Draw(rt, "winnerCount")
			preResetDraws := rapid.IntRange(0, 3).Draw(rt, "preResetDraws")

			// Draws before the reset give the destructive command something to
			// delete; each must land on the chain and in the history.
			for i := 0; i < preResetDraws; i++ {
				run(fmt.Sprintf("pre-reset create %d", i), "lottery", "create",
					"--participants", strings.Join(participants, ","),
					"--seed", fmt.Sprintf("%s-before-%d", seed, i), "--count", "1")
			}
			if got := blocks("pre-reset"); got != preResetDraws {
				rt.Fatalf("db-info blocks = %d before reset, want %d", got, preResetDraws)
			}

			// Randomly create once more directly after db-info, without a reset
			// in between: this is the pure "db-info must not poison the
			// singleton" ordering.
			if rapid.Bool().Draw(rt, "drawAfterDBInfo") {
				run("post-db-info create", "lottery", "create",
					"--participants", strings.Join(participants, ","),
					"--seed", seed+"-after-db-info", "--count", "1")
				preResetDraws++
				if got := blocks("post-db-info"); got != preResetDraws {
					rt.Fatalf("db-info blocks = %d after create, want %d", got, preResetDraws)
				}
			}

			// The reset: both the persisted blocks and the in-memory chain must
			// return to genesis, and the process-wide handle must stay usable.
			run("reset", "lottery", "reset", "--confirm")
			assertEmpty("after reset")

			// The first draw after the reset must start at block height #1 and
			// report back exactly the generated seed and participants.
			run("post-reset create", "lottery", "create",
				"--participants", strings.Join(participants, ","),
				"--seed", seed, "--count", fmt.Sprint(winnerCount))
			records := history("post-reset")
			if len(records) != 1 {
				rt.Fatalf("history has %d records after one post-reset create, want 1", len(records))
			}
			record := records[0]
			if record.Seed != seed {
				rt.Fatalf("history seed = %q, want generated %q", record.Seed, seed)
			}
			if record.BlockHeight != 1 {
				rt.Fatalf("post-reset draw block height = %d, want 1", record.BlockHeight)
			}
			if !slices.Equal(record.Participants, participants) {
				rt.Fatalf("history participants = %v, want %v", record.Participants, participants)
			}
			if len(record.Winners) != winnerCount {
				rt.Fatalf("history winners = %v, want %d winners", record.Winners, winnerCount)
			}
			for _, winner := range record.Winners {
				if !slices.Contains(participants, winner) {
					rt.Fatalf("winner %q is not one of the generated participants %v", winner, participants)
				}
			}
			if !record.Verified {
				rt.Fatal("post-reset draw is not marked verified")
			}
			if got := blocks("post-reset"); got != 1 {
				rt.Fatalf("db-info blocks = %d after one post-reset create, want 1", got)
			}
			assertChainValid("post-reset")

			// Optionally run another db-info → create → verify turn, so a
			// second command ordering after the first draw is generated too.
			if rapid.Bool().Draw(rt, "secondCreate") {
				secondSeed := seed + "-second"
				run("second create", "lottery", "create",
					"--participants", strings.Join(participants, ","),
					"--seed", secondSeed, "--count", "1")
				if got := blocks("second create"); got != 2 {
					rt.Fatalf("db-info blocks = %d after a second create, want 2", got)
				}
				second := history("second create")
				if len(second) != 2 {
					rt.Fatalf("history has %d records after two creates, want 2", len(second))
				}
				assertChainValid("second create")
			}

			// A final optional reset leaves the singleton exercised one more
			// time; the next generated case normalises again if this is the
			// last one.
			if rapid.Bool().Draw(rt, "resetAgain") {
				run("second reset", "lottery", "reset", "--confirm")
				assertEmpty("after second reset")
			}
		})
	})
}

// propertyParticipants generates a 2..8-entry list of distinct, valid names.
// The random suffix keeps the value space open while the index guarantees
// uniqueness, which the lottery validator requires.
func propertyParticipants(rt *rapid.T) []string {
	rt.Helper()
	count := rapid.IntRange(2, 8).Draw(rt, "participants")
	suffix := rapid.StringMatching(`[a-z]{3,8}`).Draw(rt, "participantSuffix")
	participants := make([]string, count)
	for i := range count {
		participants[i] = fmt.Sprintf("player-%d-%s", i, suffix)
	}
	return participants
}
