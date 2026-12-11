package nft

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/infra/blockchain"
)

func nftZeroAddress() []byte {
	return make([]byte, ed25519.PublicKeySize)
}

// nftNearZeroAddress returns a valid-length key with exactly one non-zero byte.
// It is the smallest possible non-zero address, so a rule that rejects more
// than the all-zero key (for example by testing only the first byte) fails here.
func nftNearZeroAddress(t *rapid.T, label string) []byte {
	key := make([]byte, ed25519.PublicKeySize)
	position := rapid.IntRange(0, len(key)-1).Draw(t, label+"Position")
	key[position] = byte(rapid.IntRange(1, 255).Draw(t, label+"Byte"))
	return key
}

func generatedNFTKeyPair(t *rapid.T, label string) (ed25519.PublicKey, ed25519.PrivateKey) {
	seed := rapid.SliceOfN(rapid.Byte(), ed25519.SeedSize, ed25519.SeedSize).Draw(t, label)
	private := ed25519.NewKeyFromSeed(seed)
	return private.Public().(ed25519.PublicKey), private
}

// TestNFTZeroAddressRules pins B088: mint rejects only the all-zero owner with
// ErrZeroAddress, transfer rejects only the all-zero recipient with the same
// sentinel, and a near-zero address is accepted. A rejected call must leave the
// collection and the current owner untouched.
func TestNFTZeroAddressRules(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		repo := NewInmemRepo()
		service := NewServiceWithoutTx(repo)
		chain := blockchain.New()
		creator, creatorKey := generatedNFTKeyPair(t, "creator")
		name := generatedNFTName(t, "name")

		// Mint: the owner is either the all-zero key (rejected) or a near-zero
		// key (accepted).
		owner := nftNearZeroAddress(t, "owner")
		ownerIsZero := rapid.Bool().Draw(t, "ownerIsZero")
		if ownerIsZero {
			owner = nftZeroAddress()
		}
		_, err := service.Mint(NewNFT(name, "", "", "", creator, owner), chain)
		if ownerIsZero {
			if !errors.Is(err, ErrZeroAddress) {
				t.Fatalf("Mint with the all-zero owner = %v, want ErrZeroAddress", err)
			}
		} else if err != nil {
			t.Fatalf("Mint with a near-zero owner: %v", err)
		}
		if err != nil {
			// A rejected mint must not persist the asset or a partial audit row.
			assets, listErr := service.ListNFTs(0, 0)
			if listErr != nil {
				t.Fatalf("list NFTs after rejected mint: %v", listErr)
			}
			if len(assets) != 0 {
				t.Fatalf("rejected mint stored %d NFT(s)", len(assets))
			}
			return
		}

		// Transfer needs an asset whose owner key the test also holds.
		minted, err := service.Mint(NewNFT(name, "", "", "", creator, creator), chain)
		if err != nil {
			t.Fatalf("mint for transfer setup: %v", err)
		}
		recipient := nftNearZeroAddress(t, "recipient")
		recipientIsZero := rapid.Bool().Draw(t, "recipientIsZero")
		if recipientIsZero {
			recipient = nftZeroAddress()
		}
		_, err = service.Transfer(minted.ID, creator, recipient, creatorKey, chain)
		if recipientIsZero {
			if !errors.Is(err, ErrZeroAddress) {
				t.Fatalf("Transfer to the all-zero recipient = %v, want ErrZeroAddress", err)
			}
			stored, getErr := service.GetNFTByID(minted.ID)
			if getErr != nil {
				t.Fatalf("read NFT after rejected transfer: %v", getErr)
			}
			if !bytes.Equal(stored.Owner, creator) {
				t.Fatalf("rejected transfer changed owner to %x, want %x", stored.Owner, creator)
			}
		} else {
			if err != nil {
				t.Fatalf("Transfer to a near-zero recipient: %v", err)
			}
			stored, getErr := service.GetNFTByID(minted.ID)
			if getErr != nil {
				t.Fatalf("read NFT after transfer: %v", getErr)
			}
			if !bytes.Equal(stored.Owner, recipient) {
				t.Fatalf("owner = %x, want the generated recipient %x", stored.Owner, recipient)
			}
		}
	})
}
