package properties

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/app/container"
	"github.com/pplmx/aurora/internal/domain/token"
)

// TestTransferHistoryPagesPartitionTheStream covers TASK-093/ISS-086: the
// owner-filtered transfer history used to be paged over the whole token stream
// and filtered in memory, so a multi-owner token under-filled pages and the
// offset stepped through the wrong sequence. The full read is the oracle:
// concatenating every page of any size must reproduce it exactly, in order,
// with no repeated event, and every owner-filtered event must actually involve
// that owner (the bug also showed received transfers only one side).
func TestTransferHistoryPagesPartitionTheStream(t *testing.T) {
	h := newHarness(t)
	var symbols atomic.Uint64

	rapid.Check(t, func(t *rapid.T) {
		seeds := [3][]byte{
			rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "seed0"),
			rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "seed1"),
			rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "seed2"),
		}
		actors := []tokenActor{
			actorFromSeed(seeds[0]),
			actorFromSeed(seeds[1]),
			actorFromSeed(seeds[2]),
		}
		symbol := fmt.Sprintf("HP%06d", symbols.Add(1))
		tokenID := token.TokenID(symbol)
		if _, err := h.TokenService.CreateToken(&token.CreateTokenRequest{
			Name:        "History property token",
			Symbol:      symbol,
			TotalSupply: token.NewAmount(rapid.Int64Range(1, 1_000_000).Draw(t, "initialSupply")),
			Owner:       actors[0].public,
		}); err != nil {
			t.Fatalf("create token: %v", err)
		}

		// Failed transfers are fine: the read-back stream is the oracle, so a
		// rejected amount must simply not appear on either side of a page.
		steps := rapid.IntRange(0, 30).Draw(t, "steps")
		for i := 0; i < steps; i++ {
			fromIdx := rapid.IntRange(0, len(actors)-1).Draw(t, fmt.Sprintf("from%d", i))
			toIdx := rapid.IntRange(0, len(actors)-1).Draw(t, fmt.Sprintf("to%d", i))
			if fromIdx == toIdx {
				continue
			}
			_, _ = h.TokenService.Transfer(&token.TransferRequest{
				TokenID:    tokenID,
				From:       actors[fromIdx].public,
				To:         actors[toIdx].public,
				Amount:     token.NewAmount(rapid.Int64Range(1, 1000).Draw(t, fmt.Sprintf("amount%d", i))),
				PrivateKey: actors[fromIdx].private,
			})
		}

		for i, owner := range actors {
			assertOwnerHistoryPages(t, h, tokenID, owner.public, i)
		}
		assertTokenHistoryPages(t, h, tokenID)
	})
}

// assertOwnerHistoryPages compares every page size against the full
// owner-filtered stream and asserts the filter itself.
func assertOwnerHistoryPages(t *rapid.T, h *container.Container, tokenID token.TokenID, owner token.PublicKey, actorIdx int) {
	t.Helper()
	full, err := h.TokenService.GetTransferHistory(tokenID, owner, 10_000, 0)
	if err != nil {
		t.Fatalf("actor %d: full owner history: %v", actorIdx, err)
	}
	for _, event := range full {
		if string(event.From()) != string(owner) && string(event.To()) != string(owner) {
			t.Fatalf("actor %d: history returned a transfer that does not involve the owner", actorIdx)
		}
	}

	pageSize := rapid.IntRange(1, 7).Draw(t, fmt.Sprintf("ownerPageSize%d", actorIdx))
	var paged []*token.TransferEvent
	for offset := 0; ; offset += pageSize {
		page, err := h.TokenService.GetTransferHistory(tokenID, owner, pageSize, offset)
		if err != nil {
			t.Fatalf("actor %d: owner history page offset %d: %v", actorIdx, offset, err)
		}
		if len(page) == 0 {
			break
		}
		paged = append(paged, page...)
		if len(page) < pageSize {
			break
		}
		if offset > len(full)+pageSize {
			t.Fatalf("actor %d: paging did not terminate after the full stream ended", actorIdx)
		}
	}
	assertSameEvents(t, fmt.Sprintf("actor %d owner history", actorIdx), full, paged)
}

// assertTokenHistoryPages is the same partition property for the token-wide
// stream, which interleaves mint/approve/burn events in the audit log.
func assertTokenHistoryPages(t *rapid.T, h *container.Container, tokenID token.TokenID) {
	t.Helper()
	full, err := h.TokenService.GetTransferHistory(tokenID, nil, 10_000, 0)
	if err != nil {
		t.Fatalf("full token history: %v", err)
	}
	pageSize := rapid.IntRange(1, 7).Draw(t, "tokenPageSize")
	var paged []*token.TransferEvent
	for offset := 0; ; offset += pageSize {
		page, err := h.TokenService.GetTransferHistory(tokenID, nil, pageSize, offset)
		if err != nil {
			t.Fatalf("token history page offset %d: %v", offset, err)
		}
		if len(page) == 0 {
			break
		}
		paged = append(paged, page...)
		if len(page) < pageSize {
			break
		}
		if offset > len(full)+pageSize {
			t.Fatalf("paging did not terminate after the full token stream ended")
		}
	}
	assertSameEvents(t, "token history", full, paged)
}

// assertSameEvents compares two reads by event identity and order. IDs are
// unique per transfer, so a dropped or repeated page changes the sequence.
func assertSameEvents(t testTB, what string, want, got []*token.TransferEvent) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: paged read returned %d events, full read %d", what, len(got), len(want))
	}
	for i := range want {
		if got[i].ID() != want[i].ID() {
			t.Fatalf("%s: event %d id = %s, want %s", what, i, got[i].ID(), want[i].ID())
		}
	}
}

// TestTransferHistoryPagingIgnoresUnreadableAuditRows covers TASK-074/ISS-066:
// one corrupt audit row used to consume a SQL LIMIT slot, shortening a page and
// shifting the next offset, so a short page was not a reliable end marker.
// Corrupt rows are injected into the real events table between transfers; the
// readable stream is the oracle, and every page size must still partition it.
func TestTransferHistoryPagingIgnoresUnreadableAuditRows(t *testing.T) {
	h := newHarness(t)
	var symbols atomic.Uint64

	rapid.Check(t, func(t *rapid.T) {
		seeds := [2][]byte{
			rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "seed0"),
			rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "seed1"),
		}
		owner := actorFromSeed(seeds[0])
		other := actorFromSeed(seeds[1])
		initial := rapid.Int64Range(1, 1_000_000).Draw(t, "initialSupply")
		symbol := fmt.Sprintf("HC%06d", symbols.Add(1))
		tokenID := token.TokenID(symbol)
		if _, err := h.TokenService.CreateToken(&token.CreateTokenRequest{
			Name:        "Corrupt audit token",
			Symbol:      symbol,
			TotalSupply: token.NewAmount(initial),
			Owner:       owner.public,
		}); err != nil {
			t.Fatalf("create token: %v", err)
		}

		maxAmount := min(int64(1000), initial)
		steps := rapid.IntRange(1, 8).Draw(t, "steps")
		readable := 0
		for i := 0; i < steps; i++ {
			amount := rapid.Int64Range(1, maxAmount).Draw(t, fmt.Sprintf("amount%d", i))
			if amount > initial {
				amount = initial
			}
			if _, err := h.TokenService.Transfer(&token.TransferRequest{
				TokenID: tokenID, From: owner.public, To: other.public,
				Amount: token.NewAmount(amount), PrivateKey: owner.private,
			}); err == nil {
				readable++
			}
			if _, err := h.DB.Exec(
				`INSERT INTO events (id, event_type, module, agg_id, payload, timestamp)
				 VALUES (?, ?, ?, ?, ?, ?)`,
				fmt.Sprintf("corrupt-%s-%d", symbol, i), "token.transfer", "token",
				string(tokenID), []byte("this is not json"), time.Now().Unix(),
			); err != nil {
				t.Fatalf("inject corrupt audit row: %v", err)
			}
		}

		full, err := h.TokenService.GetTransferHistory(tokenID, nil, 10_000, 0)
		if err != nil {
			t.Fatalf("full token history: %v", err)
		}
		if len(full) != readable {
			t.Fatalf("full history returned %d readable transfers, want %d", len(full), readable)
		}
		pageSize := rapid.IntRange(1, 5).Draw(t, "pageSize")
		var paged []*token.TransferEvent
		for offset := 0; ; offset += pageSize {
			page, err := h.TokenService.GetTransferHistory(tokenID, nil, pageSize, offset)
			if err != nil {
				t.Fatalf("history page offset %d: %v", offset, err)
			}
			if len(page) == 0 {
				break
			}
			paged = append(paged, page...)
			if len(page) < pageSize {
				break
			}
			if offset > readable+pageSize {
				t.Fatalf("paging did not terminate after the readable stream ended")
			}
		}
		assertSameEvents(t, "corrupt-row token history", full, paged)
	})
}
