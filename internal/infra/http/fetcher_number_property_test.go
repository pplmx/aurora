package http

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/oracle"
)

// generatedNumberLexeme builds a JSON number whose exact text cannot survive a
// float64 round-trip: the integer part has at least 17 digits (past 2^53) and
// an odd last digit (so it is not representable exactly at that magnitude).
// This is the input class behind B069: the decoder used to unmarshal into
// float64 and the persisted value came back rounded.
func generatedNumberLexeme(t *rapid.T, label string) string {
	var b strings.Builder
	if rapid.Bool().Draw(t, label+"negative") {
		b.WriteByte('-')
	}
	digits := rapid.IntRange(17, 40).Draw(t, label+"digits")
	b.WriteByte(byte('1' + rapid.IntRange(0, 8).Draw(t, label+"first")))
	for i := 1; i < digits-1; i++ {
		b.WriteByte(byte('0' + rapid.IntRange(0, 9).Draw(t, label+fmt.Sprintf("digit%d", i))))
	}
	// Odd final digit: at a magnitude above 2^53 the float64 spacing is >= 2,
	// so an odd integer can never be exactly represented.
	b.WriteByte(byte('1' + 2*rapid.IntRange(0, 4).Draw(t, label+"last")))

	if rapid.Bool().Draw(t, label+"fraction") {
		b.WriteByte('.')
		fraction := rapid.IntRange(1, 20).Draw(t, label+"fractionDigits")
		for i := 0; i < fraction; i++ {
			b.WriteByte(byte('0' + rapid.IntRange(0, 9).Draw(t, label+fmt.Sprintf("fraction%d", i))))
		}
	}
	if rapid.Bool().Draw(t, label+"exponent") {
		b.WriteByte('e')
		if rapid.Bool().Draw(t, label+"exponentSign") {
			b.WriteByte('+')
		} else {
			b.WriteByte('-')
		}
		exponent := rapid.IntRange(0, 400).Draw(t, label+"exponentValue")
		fmt.Fprintf(&b, "%d", exponent)
	}
	return b.String()
}

// generatedJSONKey returns a short identifier that is safe to splice into a
// JSON object without escaping, and whose generated spelling makes a path
// mix-up visible in the assertion below.
func generatedJSONKey(t *rapid.T, label string) string {
	length := rapid.IntRange(1, 8).Draw(t, label+"len")
	var b strings.Builder
	for i := 0; i < length; i++ {
		b.WriteByte(byte('a' + rapid.IntRange(0, 25).Draw(t, label+fmt.Sprintf("char%d", i))))
	}
	return b.String()
}

// TestExtractByPathPreservesGeneratedNumberLexemes pins B069 at the extraction
// boundary: every accepted JSON number leaf is returned as the exact source
// lexeme, never parsed through float64. A sibling number with a different
// spelling guards against returning the wrong leaf.
func TestExtractByPathPreservesGeneratedNumberLexemes(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		outer := generatedJSONKey(t, "outer")
		leaf := generatedJSONKey(t, "leaf")
		// Keep the two keys distinct so the path actually selects between them.
		for leaf == outer {
			leaf += "x"
		}
		sibling := leaf + "Sibling"
		number := generatedNumberLexeme(t, "number")
		siblingNumber := generatedNumberLexeme(t, "siblingNumber")

		body := fmt.Sprintf(`{"%s":{"%s":%s,"%s":%s}}`, outer, leaf, number, sibling, siblingNumber)
		got, ok := extractByPath(body, outer+"."+leaf)
		if !ok {
			t.Fatalf("extractByPath(%q, %q) failed", body, outer+"."+leaf)
		}
		if got != number {
			t.Fatalf("extractByPath returned %q, want the exact source lexeme %q", got, number)
		}
		if got == siblingNumber {
			t.Fatalf("extractByPath returned the sibling number %q", siblingNumber)
		}
	})
}

// TestFetcherPreservesGeneratedLargeNumbers is the same contract through the
// real fetch path: a generated numeric leaf above float64 precision must be
// stored verbatim in OracleData.Value. Before the fix the fetcher decoded the
// body into interface{} (float64) and lost digits for every such input.
func TestFetcherPreservesGeneratedLargeNumbers(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		outer := generatedJSONKey(t, "outer")
		leaf := generatedJSONKey(t, "leaf")
		for leaf == outer {
			leaf += "x"
		}
		number := generatedNumberLexeme(t, "number")
		body := fmt.Sprintf(`{"%s":{"%s":%s}}`, outer, leaf, number)

		fetcher := &Fetcher{
			client: &http.Client{
				Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader(body)),
					}, nil
				}),
			},
			rateLimiter: NewRateLimiter(100, time.Minute),
		}
		source := &oracle.DataSource{
			ID:      generatedJSONKey(t, "source"),
			URL:     "https://example.com/data",
			Method:  http.MethodGet,
			Path:    outer + "." + leaf,
			Enabled: true,
		}

		data, err := fetcher.FetchData(source)
		if err != nil {
			t.Fatalf("FetchData(%q, %q): %v", body, source.Path, err)
		}
		if data.Value != number {
			t.Fatalf("OracleData.Value = %q, want the exact source lexeme %q", data.Value, number)
		}
	})
}
