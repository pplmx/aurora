package middleware

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// corsOriginGen builds the shape a browser sends in Origin: scheme, host and
// an optional port. The host is lowercase because browsers serialize it that
// way; the generator excludes "*" so the wildcard assertion stays meaningful.
func corsOriginGen() *rapid.Generator[string] {
	return rapid.Custom(func(t *rapid.T) string {
		scheme := rapid.SampledFrom([]string{"http", "https"}).Draw(t, "scheme")
		host := rapid.StringMatching(`[a-z][a-z0-9.-]{0,20}\.[a-z]{2,6}`).Draw(t, "host")
		port := rapid.SampledFrom([]string{"", ":80", ":443", ":8443", ":3000"}).Draw(t, "port")
		return scheme + "://" + host + port
	})
}

// corsNearMissGen derives origins that share a prefix, suffix, or case-folded
// spelling with an allow-listed origin but are not equal to it. An allow-list
// that used prefix/suffix/substring matching instead of equality would grant
// browser reads to every one of them.
func corsNearMissGen() *rapid.Generator[string] {
	return rapid.Custom(func(t *rapid.T) string {
		base := corsOriginGen().Draw(t, "base")
		switch rapid.IntRange(0, 5).Draw(t, "variant") {
		case 0:
			return base + "/"
		case 1:
			return base + ".evil.example"
		case 2:
			return strings.ToUpper(base)
		case 3:
			return base + "@evil.example"
		case 4:
			return "https://evil.example." + strings.TrimPrefix(base, "http://")
		default:
			return base + ":0"
		}
	})
}

// TestCORSOnlyEchoesExactlyAllowlistedOrigins covers B024: CORS used
// to answer every Origin with `Access-Control-Allow-Origin: *`, so any web page
// could fetch the API's HTML — which embeds the API key — from a browser and
// read the key cross-origin. The property generates the allow-list, the
// request Origin (exact, near-miss, or unrelated), and the method; it asserts
// the response readable by a browser is granted to exactly the configured
// origins, never to a wildcard or a lookalike.
func TestCORSOnlyEchoesExactlyAllowlistedOrigins(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		allowed := rapid.SliceOfNDistinct(corsOriginGen(), 0, 4, func(s string) string { return s }).
			Draw(t, "allowed")
		var origin string
		switch rapid.IntRange(0, 2).Draw(t, "originStyle") {
		case 0:
			origin = corsOriginGen().Draw(t, "origin")
		case 1:
			origin = corsNearMissGen().Draw(t, "origin")
		default:
			// Half the cases probe a lookalike of an actually configured
			// origin: that is where a wildcard or fuzzy match leaks.
			if len(allowed) > 0 {
				origin = rapid.SampledFrom(allowed).Draw(t, "listedOrigin")
			} else {
				origin = corsOriginGen().Draw(t, "origin")
			}
		}
		handlerCalled := false
		wrapped := CORS(allowed)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			handlerCalled = true
			_, _ = w.Write([]byte("sensitive-page"))
		}))

		method := rapid.SampledFrom([]string{
			http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodOptions,
		}).Draw(t, "method")
		req := httptest.NewRequest(method, "/api/v1/status", nil)
		req.Header.Set("Origin", origin)
		rr := httptest.NewRecorder()
		wrapped.ServeHTTP(rr, req)

		wantAllowed := slices.Contains(allowed, origin)
		acao := rr.Header().Get("Access-Control-Allow-Origin")
		if wantAllowed {
			if acao != origin {
				t.Fatalf("allow-listed origin %q got ACAO %q, want the exact origin echoed", origin, acao)
			}
		} else if acao != "" {
			t.Fatalf("origin %q not in allow-list %q got ACAO %q; a cross-origin browser "+
				"must not be told it can read the response", origin, allowed, acao)
		}
		if acao == "*" {
			t.Fatalf("CORS emitted a wildcard ACAO for origin %q (allow-list %q)", origin, allowed)
		}
		if got := rr.Header().Get("Vary"); !strings.Contains(got, "Origin") {
			t.Fatalf("Vary = %q, want it to contain Origin so a cache cannot serve one "+
				"origin's CORS decision to another", got)
		}

		if method == http.MethodOptions {
			if rr.Code != http.StatusNoContent {
				t.Fatalf("preflight status = %d, want 204", rr.Code)
			}
			if handlerCalled {
				t.Fatal("preflight must not reach the route handler")
			}
			if rr.Body.Len() != 0 {
				t.Fatalf("preflight body = %q, want empty", rr.Body.String())
			}
			return
		}
		if rr.Code != http.StatusOK || !handlerCalled {
			t.Fatalf("%s status = %d (handler called %v), want 200 from the handler", method, rr.Code, handlerCalled)
		}
		if rr.Body.String() != "sensitive-page" {
			t.Fatalf("%s body = %q, want the handler payload", method, rr.Body.String())
		}
	})
}
