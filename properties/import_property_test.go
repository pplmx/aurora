package properties

import (
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/app/lotteryapp"
	"github.com/pplmx/aurora/internal/domain/lottery"
)

// genuineGeneratedRecord produces a draw with a real VRF proof, so an import
// gets past Validate and VerifyRecord and reaches the duplicate/exists path
// this property is about.
func genuineGeneratedRecord(t *rapid.T, seed string, blockHeight int64) lottery.LotteryRecord {
	t.Helper()
	n := rapid.IntRange(2, 6).Draw(t, "participants")
	participants := participantNames(n)
	winners := rapid.IntRange(1, n).Draw(t, "winners")
	names, addresses, output, proof, publicKey, err := lottery.NewService().DrawWinners(participants, seed, winners)
	if err != nil {
		t.Fatalf("draw winners for %q: %v", seed, err)
	}
	record := lottery.CreateLotteryRecord(seed, participants, names, addresses, output, proof, publicKey, blockHeight)
	record.Timestamp = rapid.Int64Range(1_700_000_000, 1_700_000_100).Draw(t, "timestamp")
	return *record
}

// TestLotteryImportIsIdempotentAcrossReimports pins B062: importing a valid
// document twice must store each draw once and never rewrite what is already
// stored. The stored Verified flag and the audit public key are tampered with
// between the two imports; the pre-fix INSERT OR REPLACE path replaced both
// with the values from the file.
func TestLotteryImportIsIdempotentAcrossReimports(t *testing.T) {
	h := newHarness(t)
	repo := h.LotteryRepository()
	var seq atomic.Uint64

	rapid.Check(t, func(t *rapid.T) {
		count := rapid.IntRange(1, 4).Draw(t, "records")
		records := make([]lottery.LotteryRecord, 0, count)
		for i := 0; i < count; i++ {
			seed := fmt.Sprintf("reimport-%d-%d", seq.Add(1), i)
			records = append(records, genuineGeneratedRecord(t, seed, int64(i+1)))
		}
		document, err := json.Marshal(records)
		if err != nil {
			t.Fatalf("marshal import document: %v", err)
		}

		first, err := lotteryapp.ImportRecords(repo, document)
		if err != nil {
			t.Fatalf("first import: %v", err)
		}
		if first.Total != count || first.Imported != count || len(first.Rejected) != 0 {
			t.Fatalf("first import = %+v, want %d/%d imported", first, count, count)
		}

		// Corrupt the stored copy in the two places a re-import would
		// otherwise silently repair: the derived Verified bit and the audit
		// public key row.
		for _, record := range records {
			stored, err := repo.GetByID(record.ID)
			if err != nil {
				t.Fatalf("read imported record: %v", err)
			}
			if !stored.Verified {
				t.Fatalf("first import must derive Verified from the stored proof")
			}
			stored.Verified = false
			stored.VRFPublicKey = ""
			if err := repo.Save(stored); err != nil {
				t.Fatalf("tamper stored record: %v", err)
			}
		}

		second, err := lotteryapp.ImportRecords(repo, document)
		if err != nil {
			t.Fatalf("second import: %v", err)
		}
		if second.Total != count {
			t.Fatalf("second import Total = %d, want %d", second.Total, count)
		}
		if second.Imported != 0 {
			t.Fatalf("re-import stored %d record(s), want 0", second.Imported)
		}
		if len(second.Rejections) != count {
			t.Fatalf("re-import reported %d rejection(s), want %d: %+v", len(second.Rejections), count, second.Rejections)
		}
		for i, rejection := range second.Rejections {
			if rejection.Index != i || rejection.Reason != lotteryapp.ImportRejectExists {
				t.Fatalf("rejection %d = %+v, want index %d and reason %q", i, rejection, i, lotteryapp.ImportRejectExists)
			}
		}

		for _, record := range records {
			stored, err := repo.GetByID(record.ID)
			if err != nil {
				t.Fatalf("read record after re-import: %v", err)
			}
			if stored.Verified {
				t.Fatal("re-import rewrote the stored Verified flag")
			}
			if stored.VRFPublicKey != "" {
				t.Fatalf("re-import restored the tampered audit key %q", stored.VRFPublicKey)
			}
			if stored.Seed != record.Seed || len(stored.Winners) != len(record.Winners) {
				t.Fatalf("re-import changed stored draw: %+v, want %+v", stored, record)
			}
		}
	})
}
