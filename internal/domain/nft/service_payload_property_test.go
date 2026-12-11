package nft

import (
	"crypto/ed25519"
	"encoding/base64"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/infra/blockchain"
)

// generatedNFTName returns a non-empty printable name without the payload's
// field separator, so the assertion below tests key encoding rather than the
// free-text value.
func generatedNFTName(t *rapid.T, label string) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 -_"
	length := rapid.IntRange(1, 80).Draw(t, label+"Length")
	runes := make([]byte, 0, length)
	for i := 0; i < length; i++ {
		runes = append(runes, alphabet[rapid.IntRange(0, len(alphabet)-1).Draw(t, label+"Char")])
	}
	return string(runes)
}

// TestNFTMintPayloadEncodesGeneratedOwner pins B072: the mint audit payload's
// owner field is base64 of the generated key. Raw 32-byte key material is
// almost never printable and can never equal the base64 text, so the pre-fix
// `%s` formatting fails both assertions. The id/name fields are checked too, so
// a field-order mix-up cannot pass.
func TestNFTMintPayloadEncodesGeneratedOwner(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		seed := rapid.SliceOfN(rapid.Byte(), ed25519.SeedSize, ed25519.SeedSize).Draw(t, "seed")
		private := ed25519.NewKeyFromSeed(seed)
		owner := private.Public().(ed25519.PublicKey)
		name := generatedNFTName(t, "name")

		repo := NewInmemRepo()
		service := NewServiceWithoutTx(repo)
		chain := blockchain.New()

		minted, err := service.Mint(NewNFT(name, "", "", "", owner, owner), chain)
		if err != nil {
			t.Fatalf("mint: %v", err)
		}

		entries := chain.BlockEntriesPage(0, 0)
		if len(entries) != 1 {
			t.Fatalf("ledger has %d payloads, want the mint record only", len(entries))
		}
		payload := entries[0].Data
		for i := 0; i < len(payload); i++ {
			if b := payload[i]; b < 0x20 || b > 0x7e {
				t.Fatalf("mint payload %q contains non-printable byte 0x%02x at offset %d", payload, b, i)
			}
		}

		fields := strings.Split(payload, "|")
		if len(fields) != 3 {
			t.Fatalf("mint payload %q must have three fields", payload)
		}
		if fields[0] != minted.ID {
			t.Fatalf("payload id = %q, want %q", fields[0], minted.ID)
		}
		if fields[1] != name {
			t.Fatalf("payload name = %q, want %q", fields[1], name)
		}
		wantOwner := base64.StdEncoding.EncodeToString(owner)
		if fields[2] != wantOwner {
			t.Fatalf("payload owner = %q, want base64 %q", fields[2], wantOwner)
		}
		decoded, err := base64.StdEncoding.DecodeString(fields[2])
		if err != nil {
			t.Fatalf("owner field is not valid base64: %v", err)
		}
		if string(decoded) != string(owner) {
			t.Fatalf("owner field decodes to %x, want %x", decoded, owner)
		}
	})
}
