package middleware

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// rateLimitPeerHostGen builds a bare address for the direct TCP peer. It
// avoids the loopback/documentation ranges only to make the generated values
// visually distinct from the spoofed header values below; the limiter itself
// does not consult the SSRF block list.
func rateLimitPeerHostGen() *rapid.Generator[string] {
	return rapid.Custom(func(t *rapid.T) string {
		switch rapid.IntRange(0, 2).Draw(t, "family") {
		case 0:
			return fmt.Sprintf("%d.%d.%d.%d",
				rapid.IntRange(1, 223).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"),
				rapid.IntRange(0, 255).Draw(t, "c"),
				rapid.IntRange(1, 254).Draw(t, "d"))
		case 1:
			return fmt.Sprintf("2001:%x:%x::%x",
				rapid.IntRange(0, 0xffff).Draw(t, "g1"),
				rapid.IntRange(0, 0xffff).Draw(t, "g2"),
				rapid.IntRange(1, 0xffff).Draw(t, "g3"))
		default:
			return fmt.Sprintf("203.0.113.%d", rapid.IntRange(2, 250).Draw(t, "doc"))
		}
	})
}

// withRateLimitPort attaches a random port to a bare host. The limiter keys on
// the host alone, so varying the port must not change the bucket.
func withRateLimitPort(t *rapid.T, label, host string) string {
	return net.JoinHostPort(host, fmt.Sprint(rapid.IntRange(1024, 65535).Draw(t, label+"Port")))
}

// spoofedRateLimitHeaders writes a client-supplied forwarding header, the
// vector ISS-073 rotated to mint a fresh bucket per request. The set covers
// the three headers chi's RealIP used to trust.
func spoofedRateLimitHeaders(t *rapid.T, label, host string) (name, value string) {
	switch rapid.IntRange(0, 3).Draw(t, label+"Header") {
	case 0:
		return "X-Forwarded-For", host
	case 1:
		return "X-Forwarded-For", host + ", 10.0.0.1"
	case 2:
		return "X-Real-IP", host
	default:
		return "True-Client-IP", host
	}
}

func sendRateLimitedRequest(t *rapid.T, handler http.Handler, peer string, header, value, method string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/v1/token/list", nil)
	req.RemoteAddr = peer
	if header != "" {
		req.Header.Set(header, value)
	}
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	return rr
}

func requireRateLimitError(t *rapid.T, rr *httptest.ResponseRecorder, peer, header, value string) {
	t.Helper()
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("peer %s with spoofed %s=%q got status %d, want 429: rotating a "+
			"client-supplied forwarding header must not buy a new budget",
			peer, header, value, rr.Code)
	}
	var body struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("429 body %q is not JSON: %v", rr.Body.String(), err)
	}
	if body.Code != "RATE_LIMITED" {
		t.Fatalf("429 code = %q, want RATE_LIMITED", body.Code)
	}
	if retry := rr.Header().Get("Retry-After"); retry == "" || retry == "0" {
		t.Fatalf("429 Retry-After = %q, want a positive whole-second hint", retry)
	}
}

// TestRateLimitKeysOnTheSocketPeerNotForwardedHeaders covers B027/ISS-073: the
// limiter used to key its bucket on r.RemoteAddr after chi's RealIP had
// rewritten that address from X-Forwarded-For / X-Real-IP / True-Client-IP, so
// a directly connected attacker could rotate the header and bypass the limit.
// The property generates the peer, the configured budget, the rotation
// headers, and the request method; it asserts that the (limit+1)th request
// from one socket peer is refused no matter what the caller claims to be, that
// the refused response names the rate limit, and that a different peer still
// gets its own budget.
func TestRateLimitKeysOnTheSocketPeerNotForwardedHeaders(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		limit := rapid.IntRange(1, 5).Draw(t, "limit")
		now := time.Unix(rapid.Int64Range(1, 1_000_000).Draw(t, "epoch"), 0)
		window := time.Duration(rapid.IntRange(30, 120).Draw(t, "windowSeconds")) * time.Second
		limiter := NewFixedWindowLimiter(limit, window, func() time.Time { return now })
		handler := rateLimitChain(limiter, nil)

		peerHost := rateLimitPeerHostGen().Draw(t, "peerHost")
		peer := withRateLimitPort(t, "peer", peerHost)
		method := rapid.SampledFrom([]string{http.MethodGet, http.MethodPost}).Draw(t, "method")
		// A direct client is allowed exactly `limit` requests; every rotation
		// after that must hit the same bucket.
		for i := range limit {
			spoofHost := rateLimitPeerHostGen().Draw(t, fmt.Sprintf("allowedHost%d", i))
			header, value := spoofedRateLimitHeaders(t, fmt.Sprintf("allowed%d", i), spoofHost)
			rr := sendRateLimitedRequest(t, handler, peer, header, value, method)
			if rr.Code != http.StatusOK {
				t.Fatalf("request %d/%d from peer %s with %s=%q got %d, want 200; "+
					"the client is within its budget", i+1, limit, peer, header, value, rr.Code)
			}
		}
		for i := range 3 {
			spoofHost := rateLimitPeerHostGen().Draw(t, fmt.Sprintf("spoofedHost%d", i))
			header, value := spoofedRateLimitHeaders(t, fmt.Sprintf("spoofed%d", i), spoofHost)
			rr := sendRateLimitedRequest(t, handler, peer, header, value, method)
			requireRateLimitError(t, rr, peer, header, value)
		}

		// The budget is per peer: a second, unrelated socket peer still has
		// its full allowance, so a shared spoofed header does not over-limit
		// unrelated clients.
		otherHost := rateLimitPeerHostGen().Draw(t, "otherHost")
		if otherHost == peerHost {
			return
		}
		other := withRateLimitPort(t, "other", otherHost)
		spoofHost := rateLimitPeerHostGen().Draw(t, "otherSpoofHost")
		header, value := spoofedRateLimitHeaders(t, "other", spoofHost)
		if rr := sendRateLimitedRequest(t, handler, other, header, value, method); rr.Code != http.StatusOK {
			t.Fatalf("peer %s got %d, want 200; another peer's exhausted budget must "+
				"not leak (shared header %s=%q)", other, rr.Code, header, value)
		}

		// Advancing one full window reopens the first peer's budget.
		now = now.Add(window)
		spoofHost = rateLimitPeerHostGen().Draw(t, "afterWindowHost")
		header, value = spoofedRateLimitHeaders(t, "afterWindow", spoofHost)
		if rr := sendRateLimitedRequest(t, handler, peer, header, value, method); rr.Code != http.StatusOK {
			t.Fatalf("peer %s got %d after the window elapsed, want 200", peer, rr.Code)
		}
	})
}

// TestRateLimitTrustedProxyKeepsPerClientBudgets pins the other side of B027:
// a socket peer inside the operator's trusted-proxy allow-list is the one case
// where the forwarded client address is believable, so distinct real clients
// behind that proxy must keep distinct budgets instead of sharing the proxy's
// single bucket. Two clients are generated with distinguishable addresses;
// the first exhausts its allowance and is refused, while a request from the
// second must still succeed on its own budget.
func TestRateLimitTrustedProxyKeepsPerClientBudgets(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		limit := rapid.IntRange(1, 4).Draw(t, "limit")
		hosts := rapid.SliceOfNDistinct(
			rateLimitPeerHostGen(), 3, 3, func(s string) string { return s },
		).Draw(t, "hosts")
		proxyHost, hostA, hostB := hosts[0], hosts[1], hosts[2]
		proxy := withRateLimitPort(t, "proxy", proxyHost)

		now := time.Unix(5_000_000, 0)
		limiter := NewFixedWindowLimiter(limit, time.Minute, func() time.Time { return now })
		handler := rateLimitChain(limiter, []string{proxyHost})

		send := func(client string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/token/list", nil)
			req.RemoteAddr = proxy
			req.Header.Set("X-Forwarded-For", client)
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			return rr
		}

		for i := range limit {
			if rr := send(hostA); rr.Code != http.StatusOK {
				t.Fatalf("client %s behind trusted proxy got %d on request %d/%d, want 200",
					hostA, rr.Code, i+1, limit)
			}
		}
		if rr := send(hostA); rr.Code != http.StatusTooManyRequests {
			t.Fatalf("client %s behind trusted proxy got %d after its budget, want 429",
				hostA, rr.Code)
		}
		// The other client through the same proxy still has its own budget.
		if rr := send(hostB); rr.Code != http.StatusOK {
			t.Fatalf("client %s behind trusted proxy got %d, want 200; per-client "+
				"budgets must not collapse onto the proxy address", hostB, rr.Code)
		}
	})
}
