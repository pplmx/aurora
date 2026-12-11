package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/token"
)

// pagingQueryValueGen produces the values a caller can put in ?limit= or
// ?offset=: decimal strings across the whole int range, signs, whitespace,
// floats, hex, overflow-length digit strings and non-numeric text. pageParams
// must turn every one of them into a defined, in-bounds page rather than
// passing the raw value or an unbounded zero to storage.
func pagingQueryValueGen() *rapid.Generator[string] {
	return rapid.Custom(func(t *rapid.T) string {
		switch rapid.IntRange(0, 6).Draw(t, "style") {
		case 0:
			return strconv.FormatInt(rapid.Int64Range(0, 1_000_000).Draw(t, "small"), 10)
		case 1:
			return fmt.Sprintf("-%d", rapid.IntRange(1, 1000).Draw(t, "negative"))
		case 2:
			return rapid.StringMatching(`[0-9]{19,25}`).Draw(t, "overflow")
		case 3:
			return rapid.SampledFrom([]string{"", "0", " 5", "5 ", "+5", "5.0", "0x10", "1e3", "abc", "١٢٣"}).
				Draw(t, "odd")
		case 4:
			return strconv.FormatInt(rapid.Int64Range(1<<40, 1<<62).Draw(t, "huge"), 10)
		case 5:
			return strconv.Itoa(rapid.IntRange(0, 3).Draw(t, "tiny"))
		default:
			return strconv.FormatInt(rapid.Int64Range(1, 1_000_000_000).Draw(t, "large"), 10)
		}
	})
}

// expectedPageLimit mirrors the documented paging contract: a missing,
// unparsable, zero or negative limit keeps the endpoint default; a positive
// one is clamped to the endpoint cap. The property reads it back from the
// limit the handler actually handed storage, so a raw or unbounded value would
// be caught even when the fake happens to return few rows.
func expectedPageLimit(raw string, defaultLimit, maxLimit int) int {
	if raw == "" {
		return defaultLimit
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed <= 0 {
		return defaultLimit
	}
	return min(parsed, maxLimit)
}

// expectedPageOffset mirrors the offset half of the contract: only a
// non-negative integer is accepted, and it is clamped to the endpoint cap;
// everything else starts at zero.
func expectedPageOffset(raw string, maxOffset int) int {
	if raw == "" {
		return 0
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed < 0 {
		return 0
	}
	return min(parsed, maxOffset)
}

// tokenListFixture builds a deterministic token collection whose ids encode
// their position, so an off-by-one offset or swapped limit produces the wrong
// ids rather than merely the wrong count.
func tokenListFixture(count int) []*token.Token {
	tokens := make([]*token.Token, count)
	for i := range tokens {
		tokens[i] = token.NewToken(
			token.TokenID(fmt.Sprintf("t%03d", i)),
			fmt.Sprintf("Token %03d", i),
			fmt.Sprintf("T%03d", i),
			token.NewAmount(int64(i+1)),
			[]byte{byte(i)},
		)
	}
	return tokens
}

// TestListEndpointsNeverPassAnUnboundedPage covers B076: the token
// list endpoint used to pass the caller's paging straight through (and pass no
// page at all by default), so a key holder could force an unbounded response.
// The property generates both paging parameters and the collection size; it
// asserts every response is a bounded page and that the limit/offset handed to
// storage equal the documented clamp — including for values strconv cannot
// represent.
func TestListEndpointsNeverPassAnUnboundedPage(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		count := rapid.IntRange(0, 150).Draw(t, "tokenCount")
		rawLimit := pagingQueryValueGen().Draw(t, "rawLimit")
		rawOffset := pagingQueryValueGen().Draw(t, "rawOffset")
		service := &tokenListService{tokens: tokenListFixture(count)}
		h := NewTokenHandler(service)

		query := url.Values{}
		query.Set("limit", rawLimit)
		query.Set("offset", rawOffset)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/token/list?"+query.Encode(), nil)
		rr := httptest.NewRecorder()
		h.List(rr, req)

		if rr.Code != http.StatusOK {
			t.Fatalf("limit=%q offset=%q returned %d, want 200: paging parameters "+
				"must never fail a request", rawLimit, rawOffset, rr.Code)
		}
		wantLimit := expectedPageLimit(rawLimit, defaultTokenListLimit, maxTokenListLimit)
		wantOffset := expectedPageOffset(rawOffset, maxTokenListOffset)
		if service.lastLimit != wantLimit {
			t.Fatalf("limit=%q reached storage as %d, want %d (default %d, cap %d)",
				rawLimit, service.lastLimit, wantLimit, defaultTokenListLimit, maxTokenListLimit)
		}
		if service.lastOffset != wantOffset {
			t.Fatalf("offset=%q reached storage as %d, want %d (cap %d)",
				rawOffset, service.lastOffset, wantOffset, maxTokenListOffset)
		}
		if service.lastLimit <= 0 || service.lastLimit > maxTokenListLimit {
			t.Fatalf("limit=%q reached storage unbounded as %d; the endpoint cap is %d",
				rawLimit, service.lastLimit, maxTokenListLimit)
		}
		if service.lastOffset < 0 || service.lastOffset > maxTokenListOffset {
			t.Fatalf("offset=%q reached storage as %d; the endpoint cap is %d",
				rawOffset, service.lastOffset, maxTokenListOffset)
		}

		var page []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode page: %v (body %s)", err, rr.Body.String())
		}
		if len(page) > service.lastLimit {
			t.Fatalf("limit=%q offset=%q returned %d rows, want at most %d",
				rawLimit, rawOffset, len(page), service.lastLimit)
		}
		wantIDs := tokenIDsInPage(count, wantOffset, wantLimit)
		if len(page) != len(wantIDs) {
			t.Fatalf("limit=%q offset=%q returned %d rows, want %d",
				rawLimit, rawOffset, len(page), len(wantIDs))
		}
		for i := range page {
			if page[i].ID != wantIDs[i] {
				t.Fatalf("limit=%q offset=%q row %d = %q, want %q",
					rawLimit, rawOffset, i, page[i].ID, wantIDs[i])
			}
		}
	})
}

func tokenIDsInPage(count, offset, limit int) []string {
	if offset >= count {
		return nil
	}
	end := min(offset+limit, count)
	ids := make([]string, 0, end-offset)
	for i := offset; i < end; i++ {
		ids = append(ids, fmt.Sprintf("t%03d", i))
	}
	return ids
}
