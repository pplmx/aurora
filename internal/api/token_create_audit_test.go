package api

// R17 over the real HTTP surface: creating a token must leave exactly one
// token.create audit row in the same database, with no outbox row, while the
// create response itself is unchanged and /token/history stays transfer-only.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"

	"github.com/pplmx/aurora/internal/infra/migrate"
	"github.com/pplmx/aurora/internal/infra/store"
)

func TestTokenCreateAudit_DefaultWiringRecordsCreateEvent(t *testing.T) {
	resetForAPITest(t)
	const apiKey = "smoke-token-create-audit"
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

	ownerPub, _ := newKeyPairB64(t)
	createBody := fmt.Sprintf(
		`{"name":"Create Audit","symbol":"CRA","total_supply":"1000","owner":"%s"}`, ownerPub)

	rr := request(http.MethodPost, "/api/v1/token/create", createBody)
	require.Equal(t, http.StatusOK, rr.Code, "create body: %s", rr.Body.String())

	var (
		module  string
		aggID   string
		payload []byte
	)
	require.NoError(t, srv.db.QueryRow(`
		SELECT module, agg_id, payload FROM events WHERE event_type = 'token.create'`).
		Scan(&module, &aggID, &payload))
	require.Equal(t, "token", module)
	require.Equal(t, "CRA", aggID)

	var fields map[string]any
	require.NoError(t, json.Unmarshal(payload, &fields))
	require.Equal(t, "Create Audit", fields["name"])
	require.Equal(t, "CRA", fields["symbol"])
	require.Equal(t, "1000", fields["total_supply"])
	require.Equal(t, ownerPub, fields["owner"])
	require.Equal(t, float64(8), fields["decimals"])
	_, hasBlockHeight := fields["block_height"]
	require.False(t, hasBlockHeight,
		"a create appends no chain block, so the event must not claim a height")

	require.Equal(t, 1, countServerRows(t, srv, `SELECT COUNT(*) FROM events WHERE event_type = 'token.create'`))
	require.Equal(t, 1, countServerRows(t, srv, `SELECT COUNT(*) FROM tokens WHERE id = 'CRA'`))
	require.Equal(t, 1, countServerRows(t, srv, `SELECT COUNT(*) FROM accounts WHERE token_id = 'CRA'`))
	require.Zero(t, countServerRows(t, srv, `SELECT COUNT(*) FROM pending_events`),
		"the default HTTP wiring must capture the event in the create transaction")

	// /token/history is the transfer-only reader: a freshly created token has
	// no transfers, so the create event must not leak into it.
	historyURL := "/api/v1/token/history?token_id=CRA&owner=" + url.QueryEscape(ownerPub)
	rr = request(http.MethodGet, historyURL, "")
	require.Equal(t, http.StatusOK, rr.Code, "history body: %s", rr.Body.String())
	var history []json.RawMessage
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &history))
	require.Empty(t, history, "the create event must not appear in transfer history")

	// A duplicate create is still a client error and writes no second event.
	rr = request(http.MethodPost, "/api/v1/token/create", createBody)
	require.Equal(t, http.StatusConflict, rr.Code, "duplicate create body: %s", rr.Body.String())
	var errResp struct {
		Code string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &errResp))
	require.Equal(t, "TOKEN_EXISTS", errResp.Code)
	require.Equal(t, 1, countServerRows(t, srv, `SELECT COUNT(*) FROM events WHERE event_type = 'token.create'`),
		"a rejected duplicate create must not write a phantom event")
	require.Zero(t, countServerRows(t, srv, `SELECT COUNT(*) FROM pending_events`))
}
