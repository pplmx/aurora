package properties

import (
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/token"
	"github.com/pplmx/aurora/internal/domain/voting"
)

// TestVotingTextBoundsMatchTheDocumentedRule pins each free-text validator to
// its stated rule (trimmed-required fields are empty only when whitespace-only;
// optional fields only have the byte ceiling).
func TestVotingTextBoundsMatchTheDocumentedRule(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		text := rapid.StringN(0, 1200, -1).Draw(t, "text")

		wantNameOK := strings.TrimSpace(text) != "" && len(text) <= voting.MaxCandidateNameLength
		if got := voting.ValidateCandidateName(text) == nil; got != wantNameOK {
			t.Fatalf("ValidateCandidateName(%d bytes) = %v, want %v", len(text), got, wantNameOK)
		}
		wantPartyOK := len(text) <= voting.MaxCandidatePartyLength
		if got := voting.ValidateCandidateParty(text) == nil; got != wantPartyOK {
			t.Fatalf("ValidateCandidateParty(%d bytes) = %v, want %v", len(text), got, wantPartyOK)
		}
		wantProgramOK := len(text) <= voting.MaxCandidateProgramLength
		if got := voting.ValidateCandidateProgram(text) == nil; got != wantProgramOK {
			t.Fatalf("ValidateCandidateProgram(%d bytes) = %v, want %v", len(text), got, wantProgramOK)
		}
		wantTitleOK := strings.TrimSpace(text) != "" && len(text) <= voting.MaxSessionTitleLength
		if got := voting.ValidateSessionTitle(text) == nil; got != wantTitleOK {
			t.Fatalf("ValidateSessionTitle(%d bytes) = %v, want %v", len(text), got, wantTitleOK)
		}
		wantDescOK := len(text) <= voting.MaxSessionDescriptionLen
		if got := voting.ValidateSessionDescription(text) == nil; got != wantDescOK {
			t.Fatalf("ValidateSessionDescription(%d bytes) = %v, want %v", len(text), got, wantDescOK)
		}
	})
}

// TestTokenTextAndAmountBounds pins the token validators to their rules and
// checks that oversized amounts are refused before storage (BitLen > 63).
func TestTokenTextAndAmountBounds(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		text := rapid.StringN(0, 150, -1).Draw(t, "text")
		wantNameOK := text != "" && len(text) <= token.MaxTokenNameLength
		if got := token.ValidateTokenName(text) == nil; got != wantNameOK {
			t.Fatalf("ValidateTokenName(%d bytes) = %v, want %v", len(text), got, wantNameOK)
		}
		wantSymbolOK := text != "" && len(text) <= token.MaxTokenSymbolLength
		if got := token.ValidateTokenSymbol(text) == nil; got != wantSymbolOK {
			t.Fatalf("ValidateTokenSymbol(%d bytes) = %v, want %v", len(text), got, wantSymbolOK)
		}

		decimals := rapid.Int8Range(-128, 127).Draw(t, "decimals")
		if got := token.ValidateTokenDecimals(decimals) == nil; got != (decimals >= 0) {
			t.Fatalf("ValidateTokenDecimals(%d) = %v", decimals, got)
		}

		// Amounts are valid exactly when positive and representable in int64.
		digits := rapid.IntRange(1, 25).Draw(t, "digits")
		number := strings.Repeat("9", digits)
		amount, err := token.NewAmountFromString(number)
		if err != nil {
			t.Fatalf("parse amount %q: %v", number, err)
		}
		wantAmountOK := amount.BitLen() <= 63
		if got := token.ValidateAmount(amount) == nil; got != wantAmountOK {
			t.Fatalf("ValidateAmount(%d digits) = %v, want %v", digits, got, wantAmountOK)
		}
		if token.ValidateAmount(nil) == nil || token.ValidateAmount(token.NewAmount(0)) == nil {
			t.Fatal("nil and zero amounts must be refused")
		}
	})
}
