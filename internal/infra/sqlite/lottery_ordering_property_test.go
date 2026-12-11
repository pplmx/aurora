package sqlite

import (
	"fmt"
	"path/filepath"
	"sort"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/lottery"
)

// lotteryOrderIDs extracts the ids of a page in read order.
func lotteryOrderIDs(records []*lottery.LotteryRecord) []string {
	ids := make([]string, len(records))
	for i, record := range records {
		ids[i] = record.ID
	}
	return ids
}

func assertLotteryOrder(t *rapid.T, label string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s returned %d rows, want %d (%v vs %v)", label, len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s order = %v, want %v", label, got, want)
		}
	}
}

// TestLotteryListOrderIsTotalAcrossSameSecondDraws pins B075. The repository
// must order by timestamp DESC, block_height DESC, id: same-second draws tied
// on the pre-fix ORDER BY timestamp alone and came back in rowid order, so the
// expected order below only matches when both tie-breakers are applied. The
// property also requires the order to be repeatable and every page window to
// partition that same total order.
func TestLotteryListOrderIsTotalAcrossSameSecondDraws(t *testing.T) {
	dir := t.TempDir()
	caseID := 0
	rapid.Check(t, func(t *rapid.T) {
		caseID++
		repo, err := NewLotteryRepository(filepath.Join(dir, fmt.Sprintf("case-%03d.db", caseID)))
		if err != nil {
			t.Fatalf("open lottery repository: %v", err)
		}
		defer func() { _ = repo.Close() }()

		n := rapid.IntRange(2, 30).Draw(t, "records")
		base := rapid.Int64Range(1_700_000_000, 1_700_000_010).Draw(t, "baseTimestamp")
		type draw struct {
			id        string
			timestamp int64
			height    int64
		}
		draws := make([]draw, n)
		for i := 0; i < n; i++ {
			draws[i] = draw{
				id:        fmt.Sprintf("draw-%04d-%03d", caseID, i),
				timestamp: base + rapid.Int64Range(0, 3).Draw(t, fmt.Sprintf("ts%d", i)),
				height:    rapid.Int64Range(0, 3).Draw(t, fmt.Sprintf("height%d", i)),
			}
		}

		indices := make([]int, n)
		for i := range indices {
			indices[i] = i
		}
		for _, idx := range rapid.Permutation(indices).Draw(t, "insertOrder") {
			record := sampleLotteryRecord(draws[idx].id, draws[idx].height)
			record.Timestamp = draws[idx].timestamp
			record.Seed = "same-second-" + draws[idx].id
			if err := repo.Save(record); err != nil {
				t.Fatalf("save draw %s: %v", draws[idx].id, err)
			}
		}

		// The documented total order: newest timestamp first, then the later
		// chain append, then the id as the final tie-breaker.
		expected := append([]draw(nil), draws...)
		sort.Slice(expected, func(i, j int) bool {
			if expected[i].timestamp != expected[j].timestamp {
				return expected[i].timestamp > expected[j].timestamp
			}
			if expected[i].height != expected[j].height {
				return expected[i].height > expected[j].height
			}
			return expected[i].id < expected[j].id
		})
		want := make([]string, n)
		for i := range expected {
			want[i] = expected[i].id
		}

		got, err := repo.List(0, 0)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		assertLotteryOrder(t, "List", lotteryOrderIDs(got), want)

		again, err := repo.List(0, 0)
		if err != nil {
			t.Fatalf("second List: %v", err)
		}
		assertLotteryOrder(t, "second List", lotteryOrderIDs(again), want)

		matched, err := repo.ListMatching("same-second", 0, 0)
		if err != nil {
			t.Fatalf("ListMatching: %v", err)
		}
		assertLotteryOrder(t, "ListMatching", lotteryOrderIDs(matched), want)

		matchedAgain, err := repo.ListMatching("same-second", 0, 0)
		if err != nil {
			t.Fatalf("second ListMatching: %v", err)
		}
		assertLotteryOrder(t, "second ListMatching", lotteryOrderIDs(matchedAgain), want)

		pageSize := rapid.IntRange(1, 5).Draw(t, "pageSize")
		var paged []string
		for offset := 0; ; offset += pageSize {
			page, err := repo.List(pageSize, offset)
			if err != nil {
				t.Fatalf("List(%d, %d): %v", pageSize, offset, err)
			}
			if len(page) == 0 {
				break
			}
			paged = append(paged, lotteryOrderIDs(page)...)
		}
		assertLotteryOrder(t, fmt.Sprintf("List paged by %d", pageSize), paged, want)

		var pagedMatching []string
		for offset := 0; ; offset += pageSize {
			page, err := repo.ListMatching("same-second", pageSize, offset)
			if err != nil {
				t.Fatalf("ListMatching(%d, %d): %v", pageSize, offset, err)
			}
			if len(page) == 0 {
				break
			}
			pagedMatching = append(pagedMatching, lotteryOrderIDs(page)...)
		}
		assertLotteryOrder(t, fmt.Sprintf("ListMatching paged by %d", pageSize), pagedMatching, want)
	})
}
