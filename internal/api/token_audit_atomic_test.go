package api

// A2 (R15) contract delta over the real HTTP surface: the default SQLite
// wiring records audit events inside the token operation, so an audit-write
// failure is an ordinary 500 INTERNAL_ERROR with nothing committed -- not the
// fallback-only AUDIT_PUBLISH_FAILED "committed, do not retry" response. The
// success path stays immediately visible in history because the events row
// commits with the transfer.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/pplmx/aurora/internal/infra/migrate"
	"github.com/pplmx/aurora/internal/infra/store"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

func TestTokenAuditAtomic_DefaultWiringFailureIsGeneric500(t *testing.T) {
	resetForAPITest(t)
	const apiKey = "smoke-token-atomic-audit"
	viper.Set("api.key", apiKey)

	dbPath := store.Path()
	require.NotEmpty(t, dbPath)
	migPath, err := realMigrationsDirSmoke()
	require.NoError(t, err)
	m, err := migrate.New(dbPath, migPath)
	require.NoError(t, err, "migrator should init")
	_, err = m.Up(0)
	require.NoError(t, err, "applying real migrations must not fail")
	_ = m.Close()

	srv, err := NewServer()
	require.NoError(t, err, "NewServer should boot against a temp DB")
	t.Cleanup(func() { _ = srv.Close() })
	router := srv.Router()

	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", apiKey)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		return rr
	}

	ownerPub, ownerPriv := newKeyPairB64(t)
	recipientPub, _ := newKeyPairB64(t)

	rr := request(http.MethodPost, "/api/v1/token/create", fmt.Sprintf(
		`{"name":"Atomic Audit","symbol":"ATOM","total_supply":"1000","owner":"%s"}`, ownerPub))
	require.Equal(t, http.StatusOK, rr.Code, "create body: %s", rr.Body.String())

	// Success path: the audit row commits with the transfer, so history is
	// immediately readable with no drainer or publish step.
	rr = request(http.MethodPost, "/api/v1/token/transfer", fmt.Sprintf(
		`{"token_id":"ATOM","from":"%s","to":"%s","amount":"10","private_key":"%s"}`,
		ownerPub, recipientPub, ownerPriv))
	require.Equal(t, http.StatusOK, rr.Code, "transfer body: %s", rr.Body.String())

	historyURL := "/api/v1/token/history?token_id=ATOM&owner=" + url.QueryEscape(ownerPub)
	rr = request(http.MethodGet, historyURL, "")
	require.Equal(t, http.StatusOK, rr.Code, "history body: %s", rr.Body.String())
	var history []struct {
		Amount string `json:"amount"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &history))
	require.Len(t, history, 1)
	require.Equal(t, "10", history[0].Amount)

	blocksBefore := countServerRows(t, srv, `SELECT COUNT(*) FROM blocks WHERE height > 0`)

	// Make the audit write fail on the next transfer. The token operation's
	// transaction includes this INSERT, so the transfer must roll back.
	_, err = srv.db.Exec(`
		CREATE TRIGGER refuse_token_transfer_audit
		BEFORE INSERT ON events
		WHEN NEW.event_type = 'token.transfer'
		BEGIN
			SELECT RAISE(ABORT, 'injected audit write failure');
		END`)
	require.NoError(t, err)

	rr = request(http.MethodPost, "/api/v1/token/transfer", fmt.Sprintf(
		`{"token_id":"ATOM","from":"%s","to":"%s","amount":"20","private_key":"%s"}`,
		ownerPub, recipientPub, ownerPriv))
	require.Equal(t, http.StatusInternalServerError, rr.Code, "failing body: %s", rr.Body.String())

	var errResp struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &errResp))
	require.Equal(t, "INTERNAL_ERROR", errResp.Code,
		"an audit write failure in the default wiring is an ordinary server error")
	require.NotEqual(t, "AUDIT_PUBLISH_FAILED", errResp.Code)
	require.NotContains(t, errResp.Error, "committed",
		"the generic 500 must not claim the write committed")

	// Nothing moved and nothing was audited: balances, chain and history keep
	// the successful transfer's state.
	for owner, want := range map[string]string{ownerPub: "990", recipientPub: "10"} {
		balanceURL := "/api/v1/token/balance?token_id=ATOM&owner=" + url.QueryEscape(owner)
		rr := request(http.MethodGet, balanceURL, "")
		require.Equal(t, http.StatusOK, rr.Code, "balance body: %s", rr.Body.String())
		var balance struct {
			Amount string `json:"amount"`
		}
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &balance))
		require.Equal(t, want, balance.Amount)
	}
	require.Equal(t, blocksBefore, countServerRows(t, srv, `SELECT COUNT(*) FROM blocks WHERE height > 0`))
	require.Zero(t, countServerRows(t, srv, `SELECT COUNT(*) FROM pending_events`))

	rr = request(http.MethodGet, historyURL, "")
	require.Equal(t, http.StatusOK, rr.Code, "history body: %s", rr.Body.String())
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &history))
	require.Len(t, history, 1, "the failed transfer must not add an audit row")
}

func countServerRows(t *testing.T, srv *Server, query string) int {
	t.Helper()
	var count int
	require.NoError(t, srv.db.QueryRow(query).Scan(&count))
	return count
}
