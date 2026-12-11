package handler

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/nft"
)

var base64Alphabet = []rune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/")

// base64InvalidRunes are outside the standard base64 alphabet, so inserting one
// anywhere guarantees DecodeString fails. CR/LF are deliberately absent because
// the decoder strips them, and '=' is absent because it is valid padding at the
// very end; the middle-padding style below covers it.
var base64InvalidRunes = []rune("!#$%&()*,.:;<>?@[]^_`{|}~ \t")

func generatedBase64Text(t *rapid.T, label string, length int) string {
	runes := make([]rune, length)
	for i := range runes {
		runes[i] = base64Alphabet[rapid.IntRange(0, len(base64Alphabet)-1).Draw(t, label+"Char")]
	}
	return string(runes)
}

// generatedMalformedBase64 builds a value that base64.StdEncoding must reject:
// a foreign rune among valid characters, a length that is not a whole number of
// quanta, or padding in the middle instead of at the end.
func generatedMalformedBase64(t *rapid.T, label string) string {
	switch rapid.IntRange(0, 2).Draw(t, label+"Style") {
	case 0:
		valid := []rune(generatedBase64Text(t, label+"Valid", rapid.IntRange(0, 16).Draw(t, label+"ValidLen")))
		invalid := rapid.SampledFrom(base64InvalidRunes).Draw(t, label+"Invalid")
		at := rapid.IntRange(0, len(valid)).Draw(t, label+"At")
		out := make([]rune, 0, len(valid)+1)
		out = append(out, valid[:at]...)
		out = append(out, invalid)
		out = append(out, valid[at:]...)
		return string(out)
	case 1:
		length := 4*rapid.IntRange(0, 5).Draw(t, label+"Quanta") + 1
		return generatedBase64Text(t, label+"QuantaText", length)
	default:
		length := rapid.IntRange(2, 12).Draw(t, label+"PadLen")
		valid := []rune(generatedBase64Text(t, label+"PadText", length))
		at := rapid.IntRange(0, len(valid)-1).Draw(t, label+"PadAt")
		out := make([]rune, 0, len(valid)+1)
		out = append(out, valid[:at]...)
		out = append(out, '=')
		out = append(out, valid[at:]...)
		return string(out)
	}
}

func recordedErrorCode(t *rapid.T, rr *httptest.ResponseRecorder) string {
	t.Helper()
	var resp ErrorResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode error envelope %q: %v", rr.Body.String(), err)
	}
	return resp.Code
}

func assertInvalidBase64Response(t *rapid.T, endpoint string, rr *httptest.ResponseRecorder) {
	t.Helper()
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("%s with malformed base64 returned %d, want 400 (body %s)", endpoint, rr.Code, rr.Body.String())
	}
	if code := recordedErrorCode(t, rr); code != "INVALID_BASE64" {
		t.Fatalf("%s error code = %q, want INVALID_BASE64", endpoint, code)
	}
}

// TestMalformedBase64IsAClientError pins B082: an undecodable client key is a
// 4xx INVALID_BASE64 response on the real handlers, never the unclassified 500
// the raw stdlib error used to produce. The generator asserts its own output is
// rejected by base64.StdEncoding, so the property cannot pass by feeding valid
// strings.
func TestMalformedBase64IsAClientError(t *testing.T) {
	tokenHandler := NewTokenHandler(fakeTokenServiceFull{})
	nftHandler := newTestNFTHandler(nft.NewInmemRepo(), nil)

	rapid.Check(t, func(t *rapid.T) {
		value := generatedMalformedBase64(t, "value")
		if _, err := base64.StdEncoding.DecodeString(value); err == nil {
			t.Fatalf("generator produced valid base64 %q", value)
		}

		balanceQuery := url.Values{
			"token_id": {"T"},
			"owner":    {value},
		}
		balanceReq := httptest.NewRequest(http.MethodGet, "/api/v1/token/balance?"+balanceQuery.Encode(), nil)
		balanceRec := httptest.NewRecorder()
		tokenHandler.Balance(balanceRec, balanceReq)
		assertInvalidBase64Response(t, "token balance", balanceRec)

		listQuery := url.Values{"owner": {value}}
		listReq := httptest.NewRequest(http.MethodGet, "/api/v1/nft/list?"+listQuery.Encode(), nil)
		listRec := httptest.NewRecorder()
		nftHandler.List(listRec, listReq)
		assertInvalidBase64Response(t, "nft list", listRec)
	})
}
