package api

// Property coverage for B030 (ISS-079 / ISS-080): the API server did not read
// the documented AURORA_API_KEY environment variable and did not subscribe the
// audit handler to its event bus, so a configured key was ignored and token
// audit events were dropped on the HTTP path. This property generates keys,
// tokens and transfer amounts and boots the real server wiring for each case:
// the environment-configured key must be the one the router accepts, and the
// generated transfer must land in token history.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/config"
	"github.com/pplmx/aurora/internal/infra/migrate"
	"github.com/pplmx/aurora/internal/infra/store"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

// apiKeyRequest performs one request with the given X-API-Key value (an empty
// string sends no header).
func apiKeyRequest(router http.Handler, apiKey, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if apiKey != "" {
		req.Header.Set("X-API-Key", apiKey)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// TestConfiguredAPIKeyAndAuditSubscriptionAreWired drives the B030 wiring with
// generated values. Every case:
//
//  1. generates AURORA_API_KEY and loads config through the production
//     config.Load path, asserting the documented env variable wins;
//  2. boots the real server + router, then checks a missing key and a wrong
//     key are rejected with 401 while the configured key reaches the handler;
//  3. creates a token and transfers a generated amount, then reads token
//     history and asserts exactly that transfer was persisted by the audit
//     subscription.
func TestConfiguredAPIKeyAndAuditSubscriptionAreWired(t *testing.T) {
	resetForAPITest(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AURORA_ENV", "development")
	// Register the env cleanup once; each generated case overwrites the value.
	t.Setenv("AURORA_API_KEY", "bootstrap")

	// The database file is shared across generated boots; apply the real
	// migrations once so each boot only opens the already-migrated store.
	dbPath := store.Path()
	require.NotEmpty(t, dbPath)
	migPath, err := realMigrationsDirSmoke()
	require.NoError(t, err)
	m, err := migrate.New(dbPath, migPath)
	require.NoError(t, err)
	_, err = m.Up(0)
	require.NoError(t, err)
	_ = m.Close()

	iteration := 0
	rapid.Check(t, func(t *rapid.T) {
		iteration++
		apiKey := rapid.StringMatching(`[A-Za-z0-9._~-]{8,40}`).Draw(t, "apiKey")
		if err := os.Setenv("AURORA_API_KEY", apiKey); err != nil {
			t.Fatalf("set AURORA_API_KEY: %v", err)
		}
		viper.Reset()
		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("config.Load with generated API key: %v", err)
		}
		if cfg.API.Key != apiKey {
			t.Fatalf("config.Load API key = %q, want the generated AURORA_API_KEY %q",
				cfg.API.Key, apiKey)
		}
		if got := config.GetAPIKey(); got != apiKey {
			t.Fatalf("config.GetAPIKey() = %q, want the environment key %q", got, apiKey)
		}

		srv, err := NewServer()
		if err != nil {
			t.Fatalf("boot server with configured API key: %v", err)
		}
		defer func() { _ = srv.Close() }()
		router := srv.Router()

		// No key and a wrong key must not reach a handler.
		if rec := apiKeyRequest(router, "", http.MethodGet, "/api/v1/token/info?token_id=NOPE", ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("request without an API key returned %d, want 401: %s", rec.Code, rec.Body.String())
		}
		wrongKey := apiKey + "-wrong"
		if rec := apiKeyRequest(router, wrongKey, http.MethodGet, "/api/v1/token/info?token_id=NOPE", ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("request with wrong API key %q returned %d, want 401: %s",
				wrongKey, rec.Code, rec.Body.String())
		}
		// The configured key passes authentication: an unknown token is then a
		// handler-level 404, not a router-level 401.
		if rec := apiKeyRequest(router, apiKey, http.MethodGet, "/api/v1/token/info?token_id=NOPE", ""); rec.Code != http.StatusNotFound {
			t.Fatalf("request with configured API key returned %d, want 404 from the handler: %s",
				rec.Code, rec.Body.String())
		}

		ownerPub, ownerPriv := drawPropertyKeyPair(t)
		recipientPub, _ := drawPropertyKeyPair(t)
		symbol := drawPropertySymbol("KEY", iteration)
		supply := rapid.Int64Range(1_000, 1_000_000).Draw(t, "supply")
		amount := rapid.Int64Range(1, supply).Draw(t, "amount")

		createBody := fmt.Sprintf(
			`{"name":"Key Token %d","symbol":"%s","total_supply":"%d","owner":"%s"}`,
			iteration, symbol, supply, ownerPub)
		if rec := apiKeyRequest(router, apiKey, http.MethodPost, "/api/v1/token/create", createBody); rec.Code != http.StatusOK {
			t.Fatalf("create token over HTTP with configured key returned %d: %s", rec.Code, rec.Body.String())
		}

		transferBody := fmt.Sprintf(
			`{"token_id":"%s","from":"%s","to":"%s","amount":"%d","private_key":"%s"}`,
			symbol, ownerPub, recipientPub, amount, ownerPriv)
		if rec := apiKeyRequest(router, apiKey, http.MethodPost, "/api/v1/token/transfer", transferBody); rec.Code != http.StatusOK {
			t.Fatalf("transfer over HTTP with configured key returned %d: %s", rec.Code, rec.Body.String())
		}

		historyPath := fmt.Sprintf("/api/v1/token/history?token_id=%s&owner=%s&limit=10",
			url.QueryEscape(symbol), url.QueryEscape(ownerPub))
		rec := apiKeyRequest(router, apiKey, http.MethodGet, historyPath, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("read token history over HTTP: %d %s", rec.Code, rec.Body.String())
		}
		var history []struct {
			Amount string `json:"amount"`
			From   string `json:"from"`
			To     string `json:"to"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &history); err != nil {
			t.Fatalf("decode token history %q: %v", rec.Body.String(), err)
		}
		if len(history) != 1 {
			t.Fatalf("token history has %d rows, want exactly 1: the generated transfer was not persisted by the audit subscription (%s)",
				len(history), rec.Body.String())
		}
		if history[0].Amount != fmt.Sprintf("%d", amount) {
			t.Fatalf("history amount = %q, want generated amount %d", history[0].Amount, amount)
		}
		if history[0].From != ownerPub || history[0].To != recipientPub {
			t.Fatalf("history row endpoints = %s -> %s, want %s -> %s",
				history[0].From, history[0].To, ownerPub, recipientPub)
		}
	})
}
