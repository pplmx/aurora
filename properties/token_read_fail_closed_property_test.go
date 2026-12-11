package properties

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/token"
)

// generatedUnknownTokenID returns a token id that cannot be the token created
// by this case: the known symbol always starts with "RF", so prefixing the
// random body with "Z" makes the two disjoint while still generating arbitrary
// never-created ids.
func generatedUnknownTokenID(t *rapid.T, label string) token.TokenID {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-"
	body := rapid.StringOfN(rapid.RuneFrom([]rune(alphabet)), 0, 10, -1).Draw(t, label)
	return token.TokenID("Z" + body)
}

// TestUnknownTokenReadsFailClosed covers B116/ISS-250: the read paths
// (balance, allowance, history) did not apply the existence guard every
// mutator applied, so a never-created token_id read back as a legitimate zero
// balance or an empty history. That masks an unknown resource as "no
// activity" and made /token/balance disagree with /token/info's 404.
//
// The property drives the real composition root (SQLite repositories, not a
// mock): for generated unknown ids every read path must fail closed with
// ErrTokenNotFound, while a *known* token read with an unknown but well-formed
// owner key must still return a zero balance / empty history — the guard must
// distinguish "unknown token" from "known token, inactive account".
func TestUnknownTokenReadsFailClosed(t *testing.T) {
	h := newHarness(t)
	var symbols atomic.Uint64

	rapid.Check(t, func(t *rapid.T) {
		owner := actorFromSeed(rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "ownerSeed"))
		other := actorFromSeed(rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "otherSeed"))
		supply := rapid.Int64Range(1, 1_000_000).Draw(t, "supply")

		symbol := fmt.Sprintf("RF%06d", symbols.Add(1))
		tokenID := token.TokenID(symbol)
		if _, err := h.TokenService.CreateToken(&token.CreateTokenRequest{
			Name:        "Read fail-closed token",
			Symbol:      symbol,
			TotalSupply: token.NewAmount(supply),
			Owner:       owner.public,
		}); err != nil {
			t.Fatalf("create token: %v", err)
		}

		// Positive control: the known token still answers its owner, so the
		// property rejects an implementation that made every read fail.
		balance, err := h.TokenService.GetBalance(tokenID, owner.public)
		if err != nil {
			t.Fatalf("known token balance: %v", err)
		}
		if got := balance.Int64(); got != supply {
			t.Fatalf("known token balance = %d, want %d", got, supply)
		}
		history, err := h.TokenService.GetTransferHistory(tokenID, owner.public, 10, 0)
		if err != nil {
			t.Fatalf("known token history: %v", err)
		}
		if len(history) != 0 {
			t.Fatalf("fresh token history has %d events, want 0", len(history))
		}

		// Contrast: an unknown account on a real token is an empty account,
		// not an unknown token.
		unknownAccountBalance, err := h.TokenService.GetBalance(tokenID, other.public)
		if err != nil {
			t.Fatalf("unknown account balance on a real token: %v", err)
		}
		if got := unknownAccountBalance.Int64(); got != 0 {
			t.Fatalf("unknown account balance on a real token = %d, want 0", got)
		}
		unknownAccountAllowance, err := h.TokenService.GetAllowance(tokenID, other.public, owner.public)
		if err != nil {
			t.Fatalf("unknown account allowance on a real token: %v", err)
		}
		if got := unknownAccountAllowance.Int64(); got != 0 {
			t.Fatalf("unknown account allowance on a real token = %d, want 0", got)
		}
		unknownAccountHistory, err := h.TokenService.GetTransferHistory(tokenID, other.public, 10, 0)
		if err != nil {
			t.Fatalf("unknown account history on a real token: %v", err)
		}
		if len(unknownAccountHistory) != 0 {
			t.Fatalf("unknown account history on a real token has %d events, want 0", len(unknownAccountHistory))
		}

		unknownIDs := rapid.IntRange(1, 4).Draw(t, "unknownIDs")
		for i := 0; i < unknownIDs; i++ {
			unknownID := generatedUnknownTokenID(t, fmt.Sprintf("unknownID%d", i))
			// A random well-formed key, so a failure cannot be blamed on a
			// malformed argument short-circuiting the guard.
			probe := actorFromSeed(rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, fmt.Sprintf("probeSeed%d", i)))

			if _, err := h.TokenService.GetTokenInfo(unknownID); !errors.Is(err, token.ErrTokenNotFound) {
				t.Fatalf("GetTokenInfo(%q) = %v, want ErrTokenNotFound", unknownID, err)
			}
			if _, err := h.TokenService.GetBalance(unknownID, probe.public); !errors.Is(err, token.ErrTokenNotFound) {
				t.Fatalf("GetBalance(%q) = %v, want ErrTokenNotFound", unknownID, err)
			}
			if _, err := h.TokenService.GetAllowance(unknownID, probe.public, other.public); !errors.Is(err, token.ErrTokenNotFound) {
				t.Fatalf("GetAllowance(%q) = %v, want ErrTokenNotFound", unknownID, err)
			}
			if _, err := h.TokenService.GetTransferHistory(unknownID, probe.public, 10, 0); !errors.Is(err, token.ErrTokenNotFound) {
				t.Fatalf("GetTransferHistory(%q, owner) = %v, want ErrTokenNotFound", unknownID, err)
			}
			if _, err := h.TokenService.GetTransferHistory(unknownID, nil, 10, 0); !errors.Is(err, token.ErrTokenNotFound) {
				t.Fatalf("GetTransferHistory(%q, token-wide) = %v, want ErrTokenNotFound", unknownID, err)
			}
		}
	})
}
