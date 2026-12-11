package sqlite

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/lottery"
)

// TestLotteryBulkSaveBatchMatchesLikeOracle is the bulk-path counterpart of
// TestLotterySearchMatchesLikeOracle: generated chunks of at least
// ftsBulkMinRecords records go through one SaveBatch, so the trigger-lifted
// writer produces the index, and every generated search term must still return
// exactly the LIKE oracle's ids and order. Rewrites of already stored ids are
// generated too, which exercises the stale-index cleanup with arbitrary text;
// the index and base row counts must stay equal throughout.
func TestLotteryBulkSaveBatchMatchesLikeOracle(t *testing.T) {
	repo, err := NewLotteryRepository(filepath.Join(t.TempDir(), "bulk-oracle.db"))
	if err != nil {
		t.Fatalf("open repository: %v", err)
	}
	defer func() { _ = repo.Close() }()
	if !repo.ftsAvailable {
		t.Fatal("the lottery repository did not build its search index; the oracle would only re-test LIKE")
	}

	var seq atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(ftsBulkMinRecords, ftsBulkMinRecords+8).Draw(t, "records")
		fields := make([]string, 0, 5*n)
		records := make([]*lottery.LotteryRecord, n)
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("%s-%d", generatedText(t, fmt.Sprintf("id%d", i), 12), seq.Add(1))
			seed := generatedText(t, fmt.Sprintf("seed%d", i), 16)
			participants := []string{
				generatedText(t, fmt.Sprintf("participantA%d", i), 12),
				generatedText(t, fmt.Sprintf("participantB%d", i), 12),
			}
			winners := []string{generatedText(t, fmt.Sprintf("winner%d", i), 12)}
			record := &lottery.LotteryRecord{
				ID:              id,
				BlockHeight:     int64(seq.Load()),
				Seed:            seed,
				Participants:    participants,
				Winners:         winners,
				WinnerAddresses: []string{lottery.NameToAddress("alice")},
				VRFProof:        strings.Repeat("ab", 96),
				VRFOutput:       strings.Repeat("cd", 32),
				VRFPublicKey:    "public-key",
				Timestamp:       int64(seq.Load()),
			}
			if rapid.Bool().Draw(t, fmt.Sprintf("keyless%d", i)) {
				record.VRFPublicKey = ""
			}
			records[i] = record
			fields = append(fields, id, seed)
			fields = append(fields, participants...)
			fields = append(fields, winners...)
		}

		if err := repo.SaveBatch(records); err != nil {
			t.Fatalf("bulk save %d generated records: %v", n, err)
		}

		// Rewrite a unique subset of the stored ids through another bulk chunk
		// (the count stays at or above the threshold, so the stale-index
		// cleanup runs). Replacing an id moves its base row to a new rowid;
		// the old index row must not survive, or the index grows with every
		// rewrite.
		if rapid.Bool().Draw(t, "rewrite") {
			order := rapid.Permutation(indicesOf(n)).Draw(t, "rewriteOrder")
			rewrites := rapid.IntRange(ftsBulkMinRecords, n).Draw(t, "rewrites")
			replacement := make([]*lottery.LotteryRecord, rewrites)
			for j := range replacement {
				updated := *records[order[j]]
				updated.Seed = generatedText(t, fmt.Sprintf("rewriteSeed%d", j), 16)
				updated.Participants = []string{generatedText(t, fmt.Sprintf("rewriteParticipant%d", j), 12)}
				updated.Winners = []string{generatedText(t, fmt.Sprintf("rewriteWinner%d", j), 12)}
				replacement[j] = &updated
				fields = append(fields, updated.Seed)
				fields = append(fields, updated.Participants...)
				fields = append(fields, updated.Winners...)
			}
			if err := repo.SaveBatch(replacement); err != nil {
				t.Fatalf("rewrite %d generated ids through the bulk path: %v", rewrites, err)
			}
		}

		var base, indexed int
		if err := repo.GetDB().QueryRow(
			`SELECT (SELECT COUNT(*) FROM lottery_records), (SELECT COUNT(*) FROM lottery_records_fts)`,
		).Scan(&base, &indexed); err != nil {
			t.Fatalf("read row counts: %v", err)
		}
		if base != indexed {
			t.Fatalf("base has %d rows but the index has %d; the bulk path diverged", base, indexed)
		}
		var triggers int
		if err := repo.GetDB().QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND name LIKE 'lottery_records_fts_%'`,
		).Scan(&triggers); err != nil {
			t.Fatalf("read trigger count: %v", err)
		}
		if triggers != 3 {
			t.Fatalf("bulk commit left %d lottery FTS triggers, want 3", triggers)
		}

		// Half the terms are substrings of real fields (so the FTS candidate
		// path has matches), the rest are arbitrary generated text. Both short
		// and long terms are covered because the index falls back to LIKE for
		// the former.
		for q := 0; q < 3; q++ {
			var term string
			if rapid.Bool().Draw(t, fmt.Sprintf("fromField%d", q)) {
				field := rapid.SampledFrom(fields).Draw(t, fmt.Sprintf("field%d", q))
				runes := []rune(field)
				if len(runes) > 0 {
					start := rapid.IntRange(0, len(runes)-1).Draw(t, fmt.Sprintf("start%d", q))
					end := rapid.IntRange(start+1, len(runes)).Draw(t, fmt.Sprintf("end%d", q))
					term = string(runes[start:end])
					if rapid.Bool().Draw(t, fmt.Sprintf("caseFlip%d", q)) {
						term = strings.ToUpper(term)
					}
				}
			} else {
				term = generatedText(t, fmt.Sprintf("term%d", q), 10)
			}
			limit := rapid.IntRange(0, 10).Draw(t, fmt.Sprintf("limit%d", q))
			offset := rapid.IntRange(0, 5).Draw(t, fmt.Sprintf("offset%d", q))
			want := referenceLotterySearch(t, repo, term, limit, offset)
			found, err := repo.ListMatching(term, limit, offset)
			if err != nil {
				t.Fatalf("ListMatching(%q, %d, %d): %v", term, limit, offset, err)
			}
			got := make([]string, len(found))
			for i, record := range found {
				got[i] = record.ID
			}
			if !equalIDList(got, want) {
				t.Fatalf("term %q limit %d offset %d: got %v, want LIKE oracle %v", term, limit, offset, got, want)
			}
		}
	})
}

// indicesOf returns 0..n-1 for rapid.Permutation.
func indicesOf(n int) []int {
	indices := make([]int, n)
	for i := range indices {
		indices[i] = i
	}
	return indices
}
