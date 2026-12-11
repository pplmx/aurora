package token

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/infra/blockchain"
)

// generatedTokenKeyPair derives a valid Ed25519 identity from generated seed
// bytes, so a failing case can be replayed from its printed seed.
func generatedTokenKeyPair(t *rapid.T, label string) (PublicKey, PrivateKey) {
	seed := rapid.SliceOfN(rapid.Byte(), ed25519.SeedSize, ed25519.SeedSize).Draw(t, label)
	private := ed25519.NewKeyFromSeed(seed)
	public := private.Public().(ed25519.PublicKey)
	return PublicKey(public), PrivateKey(private)
}

// generatedAddressKey returns a 32-byte key that is guaranteed not to be the
// zero address, with the non-zero byte placed at a generated position. That
// covers near-zero keys a prefix-only zero check would wrongly accept.
func generatedAddressKey(t *rapid.T, label string) PublicKey {
	key := rapid.SliceOfN(rapid.Byte(), ed25519.PublicKeySize, ed25519.PublicKeySize).Draw(t, label)
	position := rapid.IntRange(0, len(key)-1).Draw(t, label+"Position")
	key[position] = byte(rapid.IntRange(1, 255).Draw(t, label+"Byte"))
	return PublicKey(key)
}

func assertPrintablePayload(t *rapid.T, data string) {
	t.Helper()
	for i := 0; i < len(data); i++ {
		if b := data[i]; b < 0x20 || b > 0x7e {
			t.Fatalf("audit payload %q contains non-printable byte 0x%02x at offset %d", data, b, i)
		}
	}
}

// TestAuditPayloadsEncodeGeneratedKeys pins B071: the token ledger payloads
// (mint/transfer/burn) must carry base64 keys, never raw key bytes. Generated
// keys contain arbitrary bytes, so a raw-byte payload is either non-printable
// or its field text cannot equal the base64 encoding. The exact field positions
// also catch a from/to mix-up.
func TestAuditPayloadsEncodeGeneratedKeys(t *testing.T) {
	var symbols atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		repo := NewMockRepository()
		eventStore := NewMockEventStore()
		chain := blockchain.New()
		service := NewService(repo, newMockTxManager(), newMockEventBus(eventStore), eventStore, newMockReplayProtection(), chain)

		owner, ownerPriv := generatedTokenKeyPair(t, "owner")
		recipient := generatedAddressKey(t, "recipient")
		third := generatedAddressKey(t, "third")
		initial := rapid.Int64Range(10, 1_000_000).Draw(t, "initialSupply")
		mintAmount := rapid.Int64Range(1, initial/2).Draw(t, "mintAmount")
		transferAmount := rapid.Int64Range(1, initial/2).Draw(t, "transferAmount")
		burnAmount := rapid.Int64Range(1, initial/2).Draw(t, "burnAmount")
		symbol := fmt.Sprintf("P%06d", symbols.Add(1))

		if _, err := service.CreateToken(&CreateTokenRequest{
			Name:        "Payload property",
			Symbol:      symbol,
			TotalSupply: NewAmount(initial),
			Owner:       owner,
		}); err != nil {
			t.Fatalf("create token: %v", err)
		}
		if _, err := service.Mint(&MintRequest{
			TokenID: TokenID(symbol), To: recipient, Amount: NewAmount(mintAmount), PrivateKey: ownerPriv,
		}); err != nil {
			t.Fatalf("mint: %v", err)
		}
		if _, err := service.Transfer(&TransferRequest{
			TokenID: TokenID(symbol), From: owner, To: third, Amount: NewAmount(transferAmount), PrivateKey: ownerPriv,
		}); err != nil {
			t.Fatalf("transfer: %v", err)
		}
		if _, err := service.Burn(&BurnRequest{
			TokenID: TokenID(symbol), From: owner, Amount: NewAmount(burnAmount), PrivateKey: ownerPriv,
		}); err != nil {
			t.Fatalf("burn: %v", err)
		}

		entries := chain.BlockEntriesPage(0, 0)
		if len(entries) != 3 {
			t.Fatalf("ledger has %d payloads, want the mint, transfer and burn records", len(entries))
		}
		payloads := make(map[string]string, len(entries))
		for _, entry := range entries {
			assertPrintablePayload(t, entry.Data)
			kind, _, _ := strings.Cut(entry.Data, "|")
			payloads[kind] = entry.Data
		}

		fromB64 := base64.StdEncoding.EncodeToString(owner)
		recipientB64 := base64.StdEncoding.EncodeToString(recipient)
		thirdB64 := base64.StdEncoding.EncodeToString(third)

		mintFields := strings.Split(payloads["mint"], "|")
		if len(mintFields) != 3 || mintFields[1] != symbol || mintFields[2] != recipientB64 {
			t.Fatalf("mint payload = %q, want mint|%s|%s", payloads["mint"], symbol, recipientB64)
		}
		transferFields := strings.Split(payloads["transfer"], "|")
		if len(transferFields) != 4 || transferFields[1] != symbol ||
			transferFields[2] != fromB64 || transferFields[3] != thirdB64 {
			t.Fatalf("transfer payload = %q, want transfer|%s|%s|%s", payloads["transfer"], symbol, fromB64, thirdB64)
		}
		burnFields := strings.Split(payloads["burn"], "|")
		if len(burnFields) != 3 || burnFields[1] != symbol || burnFields[2] != fromB64 {
			t.Fatalf("burn payload = %q, want burn|%s|%s", payloads["burn"], symbol, fromB64)
		}

		// The recorded field must decode back to the exact generated key, not
		// merely look like base64.
		for label, tc := range map[string]struct {
			encoded string
			want    []byte
		}{
			"mint recipient":     {recipientB64, recipient},
			"transfer sender":    {fromB64, owner},
			"transfer recipient": {thirdB64, third},
			"burn sender":        {fromB64, owner},
		} {
			decoded, err := base64.StdEncoding.DecodeString(tc.encoded)
			if err != nil {
				t.Fatalf("%s field is not valid base64: %v", label, err)
			}
			if string(decoded) != string(tc.want) {
				t.Fatalf("%s field decoded to %x, want %x", label, decoded, tc.want)
			}
		}
	})
}
