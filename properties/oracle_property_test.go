package properties

import (
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/oracle"
	"github.com/pplmx/aurora/internal/netguard"
)

// TestBlockedIPCoversPrivateAndTranslationRanges holds the SSRF policy to its
// own categories: every generated address inside a private/reserved/translation
// range is blocked, and generated addresses in known public ranges are not.
func TestBlockedIPCoversPrivateAndTranslationRanges(t *testing.T) {
	type ipRange struct {
		prefix  string
		bits    int
		blocked bool
		ipv6    bool
	}
	ranges := []ipRange{
		{"0.0.0.0", 8, true, false},
		{"10.0.0.0", 8, true, false},
		{"100.64.0.0", 10, true, false},
		{"127.0.0.0", 8, true, false},
		{"169.254.0.0", 16, true, false},
		{"172.16.0.0", 12, true, false},
		{"192.168.0.0", 16, true, false},
		{"224.0.0.0", 4, true, false},
		{"240.0.0.0", 4, true, false},
		{"8.8.0.0", 16, false, false},
		{"1.1.0.0", 16, false, false},
		{"93.184.0.0", 16, false, false},
		{"2606:4700::", 32, false, true},
		{"::1", 128, true, true},
		{"fc00::", 7, true, true},
		{"fe80::", 10, true, true},
		{"ff00::", 8, true, true},
		{"64:ff9b::", 96, true, true},
		{"2002::", 16, true, true},
		{"2001:db8::", 32, true, true},
	}
	for _, r := range ranges {
		_, network, err := net.ParseCIDR(fmt.Sprintf("%s/%d", r.prefix, r.bits))
		if err != nil {
			t.Fatalf("parse range %s/%d: %v", r.prefix, r.bits, err)
		}
		r := r
		t.Run(r.prefix, func(t *testing.T) {
			rapid.Check(t, func(t *rapid.T) {
				base := network.IP
				hostBits := 32
				if r.ipv6 {
					hostBits = 128
				}
				addr := make(net.IP, len(base))
				copy(addr, base)
				// Randomize the host bits while keeping the prefix fixed.
				ones, _ := network.Mask.Size()
				freeBits := hostBits - ones
				for bit := 0; bit < freeBits; bit++ {
					if rapid.Bool().Draw(t, fmt.Sprintf("bit%d", bit)) {
						byteIdx := len(addr) - 1 - bit/8
						addr[byteIdx] |= 1 << (bit % 8)
					}
				}
				if got := netguard.IsBlockedIP(addr); got != r.blocked {
					t.Fatalf("IsBlockedIP(%s) = %v, want %v", addr, got, r.blocked)
				}
				if err := netguard.ValidateDialAddress(net.JoinHostPort(addr.String(), "443")); (err != nil) != r.blocked {
					t.Fatalf("ValidateDialAddress(%s) error = %v, blocked = %v", addr, err, r.blocked)
				}
			})
		})
	}
}

// TestIsBlockedIPRejectsUnparseableInput pins the fail-closed direction: an
// address the policy cannot parse is blocked, not treated as public.
func TestIsBlockedIPRejectsUnparseableInput(t *testing.T) {
	if !netguard.IsBlockedIP(nil) {
		t.Fatal("nil IP must be blocked")
	}
	if !netguard.IsBlockedIP(net.IP{1, 2, 3}) {
		t.Fatal("a 3-byte IP must be blocked")
	}
	if err := netguard.ValidateDialAddress("not-an-address"); !errors.Is(err, netguard.ErrBlockedDestination) {
		t.Fatalf("invalid dial address error = %v, want ErrBlockedDestination", err)
	}
}

// TestOracleReadingsKeepNewestFirstOrder covers the read ordering the latest
// value and history pages depend on: newest timestamp first, and same-second
// rows in insertion order.
func TestOracleReadingsKeepNewestFirstOrder(t *testing.T) {
	h := newHarness(t)
	var seq atomic.Uint64
	repo := h.OracleRepository()

	rapid.Check(t, func(t *rapid.T) {
		sourceID := fmt.Sprintf("src-%d", seq.Add(1))
		n := rapid.IntRange(1, 30).Draw(t, "readings")
		type row struct {
			id        string
			timestamp int64
		}
		rows := make([]row, 0, n)
		for i := 0; i < n; i++ {
			// A narrow timestamp range forces ties, which is where the rowid
			// tie-breaker matters.
			ts := rapid.Int64Range(100, 103).Draw(t, fmt.Sprintf("ts%d", i))
			id := fmt.Sprintf("%s-%03d", sourceID, i)
			if err := repo.SaveData(&oracle.OracleData{
				ID: id, SourceID: sourceID, Value: fmt.Sprintf("%d", i), Timestamp: ts,
			}); err != nil {
				t.Fatalf("save reading: %v", err)
			}
			rows = append(rows, row{id: id, timestamp: ts})
		}

		latest, err := repo.GetLatestData(sourceID)
		if err != nil {
			t.Fatalf("latest: %v", err)
		}
		// Expected latest: highest timestamp; among equal timestamps the
		// earliest-inserted row.
		wantLatest := rows[0]
		for _, r := range rows[1:] {
			if r.timestamp > wantLatest.timestamp {
				wantLatest = r
			}
		}
		if latest == nil || latest.ID != wantLatest.id {
			t.Fatalf("latest = %+v, want id %s", latest, wantLatest.id)
		}

		history, err := repo.GetDataBySource(sourceID, 0)
		if err != nil {
			t.Fatalf("history: %v", err)
		}
		if len(history) != len(rows) {
			t.Fatalf("history returned %d rows, want %d", len(history), len(rows))
		}
		// Verify the full order by selection: each position must be the
		// earliest-inserted row among those with the maximum remaining timestamp.
		remaining := append([]row(nil), rows...)
		for pos, got := range history {
			bestIdx := 0
			for i, r := range remaining {
				if r.timestamp > remaining[bestIdx].timestamp {
					bestIdx = i
				}
			}
			if got.ID != remaining[bestIdx].id {
				t.Fatalf("history position %d = %s, want %s", pos, got.ID, remaining[bestIdx].id)
			}
			remaining = append(remaining[:bestIdx], remaining[bestIdx+1:]...)
		}
	})
}
