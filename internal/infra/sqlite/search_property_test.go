package sqlite

import (
	"database/sql"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/lottery"
)

// searchRunes is the alphabet the property generates searchable text from. It
// deliberately includes the LIKE wildcards, the escape character, quotes,
// spaces and non-ASCII runes: the escaping and the ASCII-only SQL lower() are
// exactly where a "clever" search index tends to diverge from LIKE.
var searchRunes = []rune("abAB09 %_\\'\"-中éü\x00")

func generatedText(t *rapid.T, label string, max int) string {
	runes := rapid.SliceOfN(rapid.SampledFrom(searchRunes), 0, max).Draw(t, label)
	return string(runes)
}

// referenceLotterySearch runs the original LIKE query directly and returns the
// ids in the documented order. It is the oracle the repository must keep
// matching after any search index is added.
func referenceLotterySearch(t *rapid.T, repo *LotteryRepository, term string, limit, offset int) []string {
	if limit <= 0 {
		limit = -1
	}
	if offset < 0 {
		offset = 0
	}
	like, ok := likeContains(term)
	var rows *sql.Rows
	var err error
	if !ok {
		rows, err = repo.GetDB().Query(`
			SELECT id FROM lottery_records
			ORDER BY timestamp DESC, block_height DESC, id
			LIMIT ? OFFSET ?`, limit, offset)
	} else {
		rows, err = repo.GetDB().Query(`
			SELECT id FROM lottery_records
			WHERE lower(id) LIKE ? ESCAPE '\' OR lower(seed) LIKE ? ESCAPE '\'
			   OR lower(participants) LIKE ? ESCAPE '\' OR lower(winners) LIKE ? ESCAPE '\'
			ORDER BY timestamp DESC, block_height DESC, id
			LIMIT ? OFFSET ?`, like, like, like, like, limit, offset)
	}
	if err != nil {
		t.Fatalf("reference search: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan id: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate ids: %v", err)
	}
	return ids
}

// TestLotterySearchMatchesLikeOracle pins the search result set and order to
// the existing LIKE query for generated records and terms, including short
// terms, wildcards, escapes and non-ASCII text. The FTS index added later must
// satisfy this oracle, not merely "find something".
func TestLotterySearchMatchesLikeOracle(t *testing.T) {
	repo, err := NewLotteryRepository(t.TempDir() + "/search.db")
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	defer func() { _ = repo.Close() }()
	if !repo.ftsAvailable {
		t.Fatal("the lottery repository did not build its search index; the oracle would only re-test LIKE")
	}

	var seq atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		// Add a couple of records per case with generated searchable fields.
		fields := make([]string, 0, 6)
		for i := 0; i < 2; i++ {
			id := generatedText(t, fmt.Sprintf("id%d", i), 12)
			if id == "" {
				id = "r"
			}
			id = fmt.Sprintf("%s-%d", id, seq.Add(1))
			seed := generatedText(t, fmt.Sprintf("seed%d", i), 16)
			participants := []string{generatedText(t, fmt.Sprintf("p%d", i), 12), generatedText(t, fmt.Sprintf("q%d", i), 12)}
			winners := []string{generatedText(t, fmt.Sprintf("w%d", i), 12)}
			if err := repo.Save(&lottery.LotteryRecord{
				ID:              id,
				BlockHeight:     int64(seq.Load()),
				Seed:            seed,
				Participants:    participants,
				Winners:         winners,
				WinnerAddresses: []string{lottery.NameToAddress(winners[0])},
				VRFProof:        strings.Repeat("ab", 96),
				VRFOutput:       strings.Repeat("cd", 32),
				Timestamp:       int64(seq.Load()),
			}); err != nil {
				t.Fatalf("save record: %v", err)
			}
			fields = append(fields, id, seed)
			fields = append(fields, participants...)
			fields = append(fields, winners...)
		}

		// Half the generated terms are substrings of real fields (so matches
		// exist), the rest are arbitrary generated text (so misses and
		// special-character paths are exercised too).
		var term string
		if rapid.Bool().Draw(t, "fromField") {
			field := rapid.SampledFrom(fields).Draw(t, "field")
			runes := []rune(field)
			if len(runes) > 0 {
				start := rapid.IntRange(0, len(runes)-1).Draw(t, "start")
				end := rapid.IntRange(start+1, len(runes)).Draw(t, "end")
				term = string(runes[start:end])
				if rapid.Bool().Draw(t, "caseFlip") {
					term = strings.ToUpper(term)
				}
			}
		} else {
			term = generatedText(t, "term", 10)
		}

		limit := rapid.IntRange(0, 10).Draw(t, "limit")
		offset := rapid.IntRange(0, 5).Draw(t, "offset")
		want := referenceLotterySearch(t, repo, term, limit, offset)
		records, err := repo.ListMatching(term, limit, offset)
		if err != nil {
			t.Fatalf("ListMatching(%q, %d, %d): %v", term, limit, offset, err)
		}
		got := make([]string, len(records))
		for i, record := range records {
			got[i] = record.ID
		}
		if !equalIDList(got, want) {
			t.Fatalf("term %q limit %d offset %d: got %v, want LIKE oracle %v", term, limit, offset, got, want)
		}
	})
}

func equalIDList(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
