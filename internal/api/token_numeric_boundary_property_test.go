package api

// Property coverage for the token numeric-boundary status-code bugs:
//
//   - B016: a negative decimals value reached the API as a 500 instead of a
//     400 INVALID_DECIMALS;
//   - B021: minting past MaxInt64 supply reached the API as a 500 instead of a
//     400 AMOUNT_TOO_LARGE;
//   - B023: crediting a balance that would exceed MaxInt64 reached the API as
//     a 500 instead of a 400 AMOUNT_TOO_LARGE.
//
// Each property boots the real server wiring (container, SQLite, handler
// classification) and drives generated boundary values through the same HTTP
// routes a client uses. This is deliberately not a copy of the sentinel ->
// status table: the generated value first reaches the real domain/repository
// guard, and the assertion is the client-visible status/code pair plus the
// absence of the 500 the bugs produced.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/token"
	"github.com/pplmx/aurora/internal/infra/migrate"
	"github.com/pplmx/aurora/internal/infra/store"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

const propertyAPIKey = "token-numeric-property-key"

// bootTokenPropertyServer applies the real migrations and boots the real
// server wiring in an isolated temp cwd, returning the server (for container
// access) and its router.
func bootTokenPropertyServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	resetForAPITest(t)
	t.Setenv("HOME", t.TempDir())
	viper.Set("api.key", propertyAPIKey)

	dbPath := store.Path()
	require.NotEmpty(t, dbPath)
	migPath, err := realMigrationsDirSmoke()
	require.NoError(t, err)
	m, err := migrate.New(dbPath, migPath)
	require.NoError(t, err)
	_, err = m.Up(0)
	require.NoError(t, err)
	_ = m.Close()

	srv, err := NewServer()
	require.NoError(t, err)
	t.Cleanup(func() { _ = srv.Close() })
	return srv, srv.Router()
}

func propertyRequest(router http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", propertyAPIKey)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func propertyErrorCode(t *rapid.T, rec *httptest.ResponseRecorder) string {
	var resp struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode error envelope %q: %v", rec.Body.String(), err)
	}
	return resp.Code
}

// assertDocumentedClientError asserts the response is the documented 4xx with
// wantCode and, critically, is not the 500 these three defects produced.
func assertDocumentedClientError(t *rapid.T, rec *httptest.ResponseRecorder, wantCode, context string) {
	if rec.Code == http.StatusInternalServerError {
		t.Fatalf("%s returned 500 (the bug: a client input error was classified as a server fault): %s",
			context, rec.Body.String())
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("%s returned %d, want 400: %s", context, rec.Code, rec.Body.String())
	}
	if code := propertyErrorCode(t, rec); code != wantCode {
		t.Fatalf("%s error code = %q, want %q (body %s)", context, code, wantCode, rec.Body.String())
	}
}

func drawPropertyKeyPair(t *rapid.T) (pubB64, privB64 string) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key pair: %v", err)
	}
	return base64.StdEncoding.EncodeToString(pub), base64.StdEncoding.EncodeToString(priv)
}

func drawPropertySymbol(testPrefix string, index int) string {
	// Token symbols are capped at 10 characters; the index keeps every
	// generated attempt on a distinct token row in the shared test database.
	return fmt.Sprintf("%s%05d", testPrefix, index)
}

func decodePropertyAmount(t *rapid.T, rec *httptest.ResponseRecorder) string {
	var resp struct {
		Amount string `json:"amount"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode amount response %q: %v", rec.Body.String(), err)
	}
	return resp.Amount
}

// TestTokenDecimalsBoundaryIsAClientError covers B016: every generated int8
// decimals value is driven through POST /token/create. Negative values used to
// be an unclassified 500; they must be 400 INVALID_DECIMALS with no token row.
// Non-negative values (including the 127 boundary) must still be accepted, so
// the property cannot pass by rejecting the whole generated range.
func TestTokenDecimalsBoundaryIsAClientError(t *testing.T) {
	_, router := bootTokenPropertyServer(t)
	ownerPub, _ := newKeyPairB64(t)
	iteration := 0

	rapid.Check(t, func(t *rapid.T) {
		iteration++
		decimals := rapid.Int8().Draw(t, "decimals")
		symbol := drawPropertySymbol("DEC", iteration)
		body := fmt.Sprintf(
			`{"name":"Decimals %d","symbol":"%s","total_supply":"1000","owner":"%s","decimals":%d}`,
			iteration, symbol, ownerPub, decimals)
		rec := propertyRequest(router, http.MethodPost, "/api/v1/token/create", body)

		if decimals < 0 {
			assertDocumentedClientError(t, rec, "INVALID_DECIMALS",
				fmt.Sprintf("token create with decimals %d", decimals))
			// The rejected create must not have persisted a token row.
			info := propertyRequest(router, http.MethodGet,
				"/api/v1/token/info?token_id="+url.QueryEscape(symbol), "")
			if info.Code != http.StatusNotFound {
				t.Fatalf("rejected create with decimals %d left token %q readable: %d %s",
					decimals, symbol, info.Code, info.Body.String())
			}
			return
		}

		if rec.Code != http.StatusOK {
			t.Fatalf("token create with valid decimals %d returned %d: %s",
				decimals, rec.Code, rec.Body.String())
		}
		info := propertyRequest(router, http.MethodGet,
			"/api/v1/token/info?token_id="+url.QueryEscape(symbol), "")
		if info.Code != http.StatusOK {
			t.Fatalf("created token with decimals %d is not readable: %d %s",
				decimals, info.Code, info.Body.String())
		}
		var stored struct {
			Decimals int8 `json:"decimals"`
		}
		if err := json.Unmarshal(info.Body.Bytes(), &stored); err != nil {
			t.Fatalf("decode token info %q: %v", info.Body.String(), err)
		}
		if stored.Decimals != decimals {
			t.Fatalf("stored decimals = %d, want %d", stored.Decimals, decimals)
		}
	})
}

// TestMintSupplySaturationIsAClientError covers B021: a generated near-ceiling
// supply plus an amount that would push it past MaxInt64 must answer 400
// AMOUNT_TOO_LARGE, never the 500 the bare repository error used to produce,
// and the rejected mint must leave the supply untouched.
func TestMintSupplySaturationIsAClientError(t *testing.T) {
	_, router := bootTokenPropertyServer(t)
	ownerPub, ownerPriv := newKeyPairB64(t)
	iteration := 0

	rapid.Check(t, func(t *rapid.T) {
		iteration++
		// gap is how much room the generated token has left below MaxInt64;
		// the mint amount is strictly larger, so the supply increment must be
		// refused by the repository's conditional UPDATE.
		gap := rapid.Int64Range(0, 1_000_000).Draw(t, "supplyGap")
		overflow := rapid.Int64Range(1, 1_000_000).Draw(t, "overflow")
		supply := int64(math.MaxInt64) - gap
		amount := gap + overflow
		symbol := drawPropertySymbol("SUP", iteration)

		createBody := fmt.Sprintf(
			`{"name":"Supply %d","symbol":"%s","total_supply":"%d","owner":"%s"}`,
			iteration, symbol, supply, ownerPub)
		rec := propertyRequest(router, http.MethodPost, "/api/v1/token/create", createBody)
		if rec.Code != http.StatusOK {
			t.Fatalf("create token at supply %d returned %d: %s", supply, rec.Code, rec.Body.String())
		}

		mintBody := fmt.Sprintf(
			`{"token_id":"%s","to":"%s","amount":"%d","private_key":"%s"}`,
			symbol, ownerPub, amount, ownerPriv)
		rec = propertyRequest(router, http.MethodPost, "/api/v1/token/mint", mintBody)
		assertDocumentedClientError(t, rec, "AMOUNT_TOO_LARGE",
			fmt.Sprintf("mint amount %d against supply %d (room %d)", amount, supply, gap))

		// A refused mint must not have grown the supply.
		info := propertyRequest(router, http.MethodGet,
			"/api/v1/token/info?token_id="+url.QueryEscape(symbol), "")
		if info.Code != http.StatusOK {
			t.Fatalf("read back token %q: %d %s", symbol, info.Code, info.Body.String())
		}
		var stored struct {
			TotalSupply string `json:"total_supply"`
		}
		if err := json.Unmarshal(info.Body.Bytes(), &stored); err != nil {
			t.Fatalf("decode token info %q: %v", info.Body.String(), err)
		}
		if stored.TotalSupply != strconv.FormatInt(supply, 10) {
			t.Fatalf("refused mint changed total supply to %q, want %d", stored.TotalSupply, supply)
		}
	})
}

// TestTransferCreditSaturationIsAClientError covers B023: the recipient
// balance is seeded at a generated distance below MaxInt64 (the same
// precondition the repository regression builds), then a generated transfer
// amount larger than that room must answer 400 AMOUNT_TOO_LARGE instead of 500,
// and the rolled-back transaction must leave both balances unchanged.
func TestTransferCreditSaturationIsAClientError(t *testing.T) {
	srv, router := bootTokenPropertyServer(t)
	ownerPub, ownerPriv := newKeyPairB64(t)
	iteration := 0

	rapid.Check(t, func(t *rapid.T) {
		iteration++
		room := rapid.Int64Range(0, 1_000_000).Draw(t, "recipientRoom")
		overflow := rapid.Int64Range(1, 1_000_000).Draw(t, "overflow")
		recipientPub, _ := drawPropertyKeyPair(t)
		symbol := drawPropertySymbol("BAL", iteration)

		// The token's whole supply (MaxInt64) sits with the owner, so the debit
		// always succeeds and only the credit side can overflow.
		createBody := fmt.Sprintf(
			`{"name":"Balance %d","symbol":"%s","total_supply":"%d","owner":"%s"}`,
			iteration, symbol, int64(math.MaxInt64), ownerPub)
		rec := propertyRequest(router, http.MethodPost, "/api/v1/token/create", createBody)
		if rec.Code != http.StatusOK {
			t.Fatalf("create saturated token returned %d: %s", rec.Code, rec.Body.String())
		}

		// Seed the recipient account near the ceiling through the same
		// repository the server uses. This is the corrupted/pre-saturated
		// balance state that only the defensive credit guard can observe; a
		// consistent ledger cannot reach it through public operations.
		recipientRaw, err := base64.StdEncoding.DecodeString(recipientPub)
		if err != nil {
			t.Fatalf("decode generated recipient key: %v", err)
		}
		seeded := int64(math.MaxInt64) - room
		if err := srv.container.TokenRepo.SetAccountBalance(
			token.TokenID(symbol), token.PublicKey(recipientRaw), token.NewAmount(seeded)); err != nil {
			t.Fatalf("seed recipient balance %d: %v", seeded, err)
		}

		amount := room + overflow
		transferBody := fmt.Sprintf(
			`{"token_id":"%s","from":"%s","to":"%s","amount":"%d","private_key":"%s"}`,
			symbol, ownerPub, recipientPub, amount, ownerPriv)
		rec = propertyRequest(router, http.MethodPost, "/api/v1/token/transfer", transferBody)
		assertDocumentedClientError(t, rec, "AMOUNT_TOO_LARGE",
			fmt.Sprintf("transfer amount %d onto a balance with %d room", amount, room))

		ownerBalance := propertyRequest(router, http.MethodGet,
			"/api/v1/token/balance?token_id="+url.QueryEscape(symbol)+"&owner="+url.QueryEscape(ownerPub), "")
		if ownerBalance.Code != http.StatusOK {
			t.Fatalf("read owner balance: %d %s", ownerBalance.Code, ownerBalance.Body.String())
		}
		if got := decodePropertyAmount(t, ownerBalance); got != strconv.FormatInt(int64(math.MaxInt64), 10) {
			t.Fatalf("refused transfer changed owner balance to %q, want %d", got, int64(math.MaxInt64))
		}
		recipientBalance := propertyRequest(router, http.MethodGet,
			"/api/v1/token/balance?token_id="+url.QueryEscape(symbol)+"&owner="+url.QueryEscape(recipientPub), "")
		if recipientBalance.Code != http.StatusOK {
			t.Fatalf("read recipient balance: %d %s", recipientBalance.Code, recipientBalance.Body.String())
		}
		if got := decodePropertyAmount(t, recipientBalance); got != strconv.FormatInt(seeded, 10) {
			t.Fatalf("refused transfer changed recipient balance to %q, want %d", got, seeded)
		}
	})
}
