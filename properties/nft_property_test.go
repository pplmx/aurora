package properties

import (
	"crypto/ed25519"
	"fmt"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/app/container"
	"github.com/pplmx/aurora/internal/domain/nft"
)

type nftActor struct {
	public  ed25519.PublicKey
	private ed25519.PrivateKey
}

func nftActorFromSeed(seed []byte) nftActor {
	private := ed25519.NewKeyFromSeed(seed)
	public := private.Public().(ed25519.PublicKey)
	return nftActor{public: public, private: private}
}

type nftModel struct {
	owner ed25519.PublicKey // nil means burned/absent
	ops   int
}

func nftService(h *container.Container) *nft.NFTService {
	return nft.NewService(h.NFTRepository(), h.NFTTransactions())
}

// TestNFTOwnershipAndHistoryInvariants covers the NFT lifecycle under arbitrary
// accepted and rejected operations: an asset has exactly one owner, a rejected
// operation changes neither owner nor history, the accepted operations are all
// in the audit trail, and burning deletes the asset but keeps its history.
func TestNFTOwnershipAndHistoryInvariants(t *testing.T) {
	h := newHarness(t)
	service := nftService(h)
	var seq atomic.Uint64

	rapid.Check(t, func(t *rapid.T) {
		seeds := [3][]byte{
			rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "seed0"),
			rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "seed1"),
			rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "seed2"),
		}
		actors := []nftActor{nftActorFromSeed(seeds[0]), nftActorFromSeed(seeds[1]), nftActorFromSeed(seeds[2])}

		nAssets := rapid.IntRange(1, 2).Draw(t, "assets")
		models := make([]nftModel, 0, nAssets)
		ids := make([]string, 0, nAssets)
		for i := 0; i < nAssets; i++ {
			creator := actors[rapid.IntRange(0, len(actors)-1).Draw(t, fmt.Sprintf("creator%d", i))]
			asset := nft.NewNFT(
				fmt.Sprintf("Asset %d", seq.Add(1)), "property", "", "",
				creator.public, creator.public,
			)
			minted, err := service.Mint(asset, h.Chain)
			if err != nil {
				t.Fatalf("mint: %v", err)
			}
			models = append(models, nftModel{owner: append(ed25519.PublicKey(nil), creator.public...), ops: 1})
			ids = append(ids, minted.ID)
		}
		startBlocks := h.Chain.Len()

		steps := rapid.IntRange(5, 20).Draw(t, "steps")
		for i := 0; i < steps; i++ {
			which := rapid.IntRange(0, len(ids)-1).Draw(t, fmt.Sprintf("nft%d", i))
			model := models[which]
			id := ids[which]
			op := rapid.IntRange(0, 2).Draw(t, fmt.Sprintf("op%d", i))
			before := models[which]

			switch {
			case model.owner == nil:
				// A burned asset must stay gone; any transfer/burn attempt fails.
				to := actors[rapid.IntRange(0, len(actors)-1).Draw(t, fmt.Sprintf("deadTo%d", i))]
				if _, err := service.Transfer(id, actors[0].public, to.public, actors[0].private, h.Chain); err == nil {
					t.Fatalf("transfer of a burned NFT succeeded")
				}
				if err := service.Burn(id, actors[0].public, actors[0].private, h.Chain); err == nil {
					t.Fatalf("burn of a burned NFT succeeded")
				}
			case op >= 1: // burn
				owner := model.owner
				ownerActor := actorFor(actors, owner)
				key := ownerActor.private
				if op == 1 {
					// Occasionally present a key that does not own the asset.
					key = actors[(indexOf(actors, owner)+1)%len(actors)].private
				}
				err := service.Burn(id, owner, key, h.Chain)
				if err == nil {
					models[which].owner = nil
					models[which].ops++
				} else if op == 1 {
					// Wrong key must be rejected without touching the asset.
					assertNFT(t, service, id, before)
				}
			default: // transfer
				from := model.owner
				fromActor := actorFor(actors, from)
				to := actors[rapid.IntRange(0, len(actors)-1).Draw(t, fmt.Sprintf("to%d", i))]
				key := fromActor.private
				if rapid.Bool().Draw(t, fmt.Sprintf("forge%d", i)) && len(actors) > 1 {
					key = actors[(indexOf(actors, from)+1)%len(actors)].private
				}
				_, err := service.Transfer(id, from, to.public, key, h.Chain)
				if err == nil {
					models[which].owner = append(ed25519.PublicKey(nil), to.public...)
					models[which].ops++
				} else {
					assertNFT(t, service, id, before)
				}
			}

			assertNFT(t, service, id, models[which])
		}

		// One accepted operation appends one ledger block; rejections append none.
		accepted := 0
		for _, m := range models {
			accepted += m.ops
		}
		// Every asset starts with a mint op; accepted operations beyond those
		// are transfers/burns.
		accepted -= nAssets
		if got := h.Chain.Len(); got != startBlocks+accepted {
			t.Fatalf("ledger grew by %d blocks, want %d accepted operations", got-startBlocks, accepted)
		}
	})
}

func assertNFT(t *rapid.T, service *nft.NFTService, id string, want nftModel) {
	t.Helper()
	stored, err := service.GetNFTByID(id)
	if err != nil {
		t.Fatalf("read NFT: %v", err)
	}
	if want.owner == nil {
		if stored != nil {
			t.Fatalf("burned NFT %s is still stored", id)
		}
	} else {
		if stored == nil {
			t.Fatalf("NFT %s disappeared", id)
		}
		if string(stored.Owner) != string(want.owner) {
			t.Fatalf("owner = %x, want %x", stored.Owner[:2], want.owner[:2])
		}
	}
	ops, err := service.GetOperations(id, 0, 0)
	if err != nil {
		t.Fatalf("read NFT operations: %v", err)
	}
	if len(ops) != want.ops {
		t.Fatalf("NFT %s has %d operations, want %d", id, len(ops), want.ops)
	}
	if want.owner == nil {
		// Burn deletes the asset row but its audit trail must survive
		// (ISS-085: a cascade FK wiped the just-written burn operation).
		foundBurn := false
		for _, op := range ops {
			if op.Type == "burn" {
				foundBurn = true
			}
		}
		if !foundBurn {
			t.Fatalf("burned NFT %s lost its burn operation", id)
		}
	}
}

func indexOf(actors []nftActor, key ed25519.PublicKey) int {
	for i, a := range actors {
		if string(a.public) == string(key) {
			return i
		}
	}
	return 0
}

func actorFor(actors []nftActor, key ed25519.PublicKey) nftActor {
	return actors[indexOf(actors, key)]
}

// TestConcurrentNFTTransfersHaveOneWinner covers the atomic ownership
// primitive: concurrent transfers of the same asset from the same owner must
// produce one winner, one new owner, and one audit operation, never a lost or
// double ownership change.
func TestConcurrentNFTTransfersHaveOneWinner(t *testing.T) {
	h := newHarness(t)
	service := nftService(h)
	owner := nftActorFromSeed([]byte("0123456789abcdef0123456789abcdef"))
	alice := nftActorFromSeed([]byte("abcdef0123456789abcdef0123456789"))
	bob := nftActorFromSeed([]byte("fedcba9876543210fedcba9876543210"))
	asset := nft.NewNFT("Race", "atomic", "", "", owner.public, owner.public)
	minted, err := service.Mint(asset, h.Chain)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}

	type result struct {
		to  string
		err error
	}
	results := make(chan result, 8)
	for i := 0; i < 4; i++ {
		go func() {
			_, err := service.Transfer(minted.ID, owner.public, alice.public, owner.private, h.Chain)
			results <- result{to: "alice", err: err}
		}()
		go func() {
			_, err := service.Transfer(minted.ID, owner.public, bob.public, owner.private, h.Chain)
			results <- result{to: "bob", err: err}
		}()
	}
	successes := map[string]int{}
	for i := 0; i < 8; i++ {
		res := <-results
		if res.err == nil {
			successes[res.to]++
		}
	}
	if successes["alice"]+successes["bob"] != 1 {
		t.Fatalf("concurrent transfers produced %v successes, want exactly one", successes)
	}
	stored, err := service.GetNFTByID(minted.ID)
	if err != nil {
		t.Fatalf("read NFT: %v", err)
	}
	want := alice.public
	if successes["bob"] == 1 {
		want = bob.public
	}
	if string(stored.Owner) != string(want) {
		t.Fatalf("owner = %x, want the winner %x", stored.Owner[:2], want[:2])
	}
	ops, err := service.GetOperations(minted.ID, 0, 0)
	if err != nil {
		t.Fatalf("operations: %v", err)
	}
	if len(ops) != 2 {
		t.Fatalf("operations = %d, want mint + one transfer (2)", len(ops))
	}
}
