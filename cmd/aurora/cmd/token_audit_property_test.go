package cmd

// Property coverage for B111 (TASK-113 / ISS-105): the CLI composition did not
// subscribe the audit handler to its event bus, so token operations performed
// through the CLI never appeared in `token history`. The existing regression
// pins one fixed transfer; this property varies the token, owner, mint and
// transfer values and asserts the exact generated amount and recipient land in
// the CLI's history and balance surfaces.

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"

	"pgregory.net/rapid"
)

// cliHistoryRow mirrors the JSON shape of one transfer history row, so the
// property can assert exact values instead of the text renderer's truncated
// keys.
type cliHistoryRow struct {
	Amount      string `json:"amount"`
	From        string `json:"from"`
	To          string `json:"to"`
	BlockHeight int64  `json:"block_height"`
}

type cliBalance struct {
	Amount string `json:"amount"`
}

// TestCLITokenOperationsLandInHistory covers B111 with generated values: a
// token created through the real CLI commands, an optional mint, then a
// transfer of a generated amount to a generated recipient. `token history` must
// report exactly one transfer carrying that amount and recipient, and
// `token balance` must report the same amount for the recipient. A missing
// audit subscription produces an empty (or mint-polluted) history and fails the
// property.
func TestCLITokenOperationsLandInHistory(t *testing.T) {
	withTempDir(t, func(t *testing.T) {
		iteration := 0
		rapid.Check(t, func(rt *rapid.T) {
			iteration++
			symbol := fmt.Sprintf("C%05d", iteration)
			supply := rapid.Int64Range(10, 1_000_000).Draw(rt, "supply")
			minted := int64(0)
			if rapid.Bool().Draw(rt, "doMint") {
				minted = rapid.Int64Range(1, 1_000).Draw(rt, "minted")
			}
			amount := rapid.Int64Range(1, supply+minted).Draw(rt, "transferAmount")

			recipientRaw := make([]byte, ed25519.PublicKeySize)
			nonZero := false
			for i := range recipientRaw {
				recipientRaw[i] = byte(rapid.IntRange(0, 255).Draw(rt, fmt.Sprintf("recipientByte%d", i)))
				nonZero = nonZero || recipientRaw[i] != 0
			}
			if !nonZero {
				recipientRaw[0] = 1
			}
			recipient := base64.StdEncoding.EncodeToString(recipientRaw)

			out, err := runCmd(t, "token", "create",
				"--name", fmt.Sprintf("CLI Property %d", iteration),
				"--symbol", symbol,
				"--supply", strconv.FormatInt(supply, 10))
			if err != nil {
				rt.Fatalf("token create for generated supply %d: %v", supply, err)
			}
			ownerPub := extractField(t, out, "Owner Public Key:")
			ownerPriv := extractField(t, out, "Owner Private Key:")
			if ownerPub == "" || ownerPriv == "" {
				rt.Fatalf("token create output lacks the owner key pair:\n%s", out)
			}

			if minted > 0 {
				if _, err := runCmd(t, "token", "mint",
					"--token", symbol, "--to", ownerPub,
					"--amount", strconv.FormatInt(minted, 10),
					"--private-key", ownerPriv); err != nil {
					rt.Fatalf("token mint for generated amount %d: %v", minted, err)
				}
			}

			if _, err := runCmd(t, "token", "transfer",
				"--token", symbol, "--from", ownerPub, "--to", recipient,
				"--amount", strconv.FormatInt(amount, 10),
				"--private-key", ownerPriv); err != nil {
				rt.Fatalf("token transfer of generated amount %d to %s: %v", amount, recipient, err)
			}

			historyJSON, err := runCmd(t, "token", "history",
				"--token", symbol, "--owner", ownerPub, "--limit", "10", "--json")
			if err != nil {
				rt.Fatalf("token history after CLI transfer: %v", err)
			}
			var history []cliHistoryRow
			if err := json.Unmarshal([]byte(historyJSON), &history); err != nil {
				rt.Fatalf("decode token history JSON %q: %v", historyJSON, err)
			}
			if len(history) != 1 {
				rt.Fatalf("token history has %d rows, want exactly 1 (minted %d; the generated transfer was not persisted by the audit subscription): %s",
					len(history), minted, historyJSON)
			}
			if want := strconv.FormatInt(amount, 10); history[0].Amount != want {
				rt.Fatalf("history amount = %q, want generated amount %s", history[0].Amount, want)
			}
			if history[0].From != ownerPub || history[0].To != recipient {
				rt.Fatalf("history row endpoints = %s -> %s, want %s -> %s",
					history[0].From, history[0].To, ownerPub, recipient)
			}
			if history[0].BlockHeight <= 0 {
				rt.Fatalf("history row has no positive block height: %d", history[0].BlockHeight)
			}

			balanceJSON, err := runCmd(t, "token", "balance", "--token", symbol, "--owner", recipient, "--json")
			if err != nil {
				rt.Fatalf("recipient balance after CLI transfer: %v", err)
			}
			var balance cliBalance
			if err := json.Unmarshal([]byte(balanceJSON), &balance); err != nil {
				rt.Fatalf("decode recipient balance JSON %q: %v", balanceJSON, err)
			}
			if want := strconv.FormatInt(amount, 10); balance.Amount != want {
				rt.Fatalf("recipient balance = %q, want the generated transfer amount %s", balance.Amount, want)
			}
		})
	})
}
