package properties

import (
	"math"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/token"
)

// randomAmount generates the three states the money type must order without
// panicking: nil, a zero-value Amount whose embedded integer is unset, and a
// real value including the int64 extremes.
func randomAmount(t *rapid.T, label string) *token.Amount {
	switch rapid.IntRange(0, 2).Draw(t, label+"Kind") {
	case 0:
		return nil
	case 1:
		return &token.Amount{}
	default:
		return token.NewAmount(rapid.SampledFrom([]int64{
			math.MinInt64, -1, 0, 1, math.MaxInt64,
			rapid.Int64Range(math.MinInt64, math.MaxInt64).Draw(t, label+"Value"),
		}).Draw(t, label+"Pick"))
	}
}

// TestAmountComparisonIsATotalOrder covers the ISS-… panic: a nil or
// uninitialised Amount must compare as absent instead of dereferencing a nil
// big.Int, and the result must be a consistent total order (antisymmetric,
// transitive, only -1/0/1).
func TestAmountComparisonIsATotalOrder(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a := randomAmount(t, "a")
		b := randomAmount(t, "b")
		c := randomAmount(t, "c")

		ab := a.Cmp(b)
		if ab < -1 || ab > 1 {
			t.Fatalf("Cmp returned %d, want -1/0/1", ab)
		}
		if reverse := b.Cmp(a); reverse != -ab {
			t.Fatalf("Cmp is not antisymmetric: a.Cmp(b)=%d, b.Cmp(a)=%d", ab, reverse)
		}
		if ab <= 0 && b.Cmp(c) <= 0 && a.Cmp(c) > 0 {
			t.Fatal("Cmp is not transitive")
		}
		// The absent reading must agree with Sign/String.
		if a == nil || a.Int == nil {
			if a.Sign() != 0 || a.String() != "0" {
				t.Fatalf("absent amount signs as %d/%q", a.Sign(), a.String())
			}
		}
	})
}
