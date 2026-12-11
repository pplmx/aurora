package oracleapp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/domain/oracle"
	"github.com/pplmx/aurora/internal/infra/blockchain"
	"github.com/pplmx/aurora/internal/infra/sqlite"
)

// B046 ("oracle scheduler 抓取的数据未上链记录"): the continuously running
// scheduler built its fetch use case without a chain, so every observation it
// persisted carried block_height=0 and no audit block existed. The property
// generates the source set, intervals and per-source readings, drives the real
// Runtime.Start (the production wiring), and asserts the scheduler's fetch is
// recorded on-chain:
//
//   - every scheduler-persisted oracle_data row has block_height > 0;
//   - the ledger holds exactly one block per fetched source, and each block's
//     stamped block_height equals the height it was stored at;
//   - each block payload names the same source and value that the scheduler
//     stored for it, so a wiring that records only some sources or mixes up
//     payloads fails.
//
// A nil-chain wiring (the pre-fix state) leaves block_height at 0 and writes no
// block, failing the first assertion for every generated case.

type propertyOracleFetcher struct {
	mu     sync.Mutex
	values map[string]oracle.OracleData
	calls  map[string]int
}

func (f *propertyOracleFetcher) FetchData(source *oracle.DataSource) (*oracle.OracleData, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[source.ID]++
	data := f.values[source.ID]
	return &data, nil
}

func (f *propertyOracleFetcher) callsFor(sourceID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[sourceID]
}

// propertyAwaitSchedulerPass waits until the runtime's scheduler has completed
// a successful fetch for every source. The scheduler runs its first pass in a
// background goroutine, so the property synchronizes on its published stats
// instead of sleeping for a fixed duration.
func propertyAwaitSchedulerPass(t *rapid.T, runtime *Runtime, expected int, sourceIDs []string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		stats := runtime.Stats()
		if len(stats) == expected {
			done := true
			for _, stat := range stats {
				if stat.Successes != 1 || stat.Failures != 0 {
					done = false
					break
				}
			}
			if done {
				return
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("scheduler did not complete one successful fetch per source %v within the deadline (stats %+v)",
		sourceIDs, runtime.Stats())
}

func TestSchedulerFetchRecordsEveryObservationOnChain(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tmp, err := os.MkdirTemp("", "aurora-oracle-chain-*")
		if err != nil {
			t.Fatalf("mkdtemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmp) })

		sourceCount := rapid.IntRange(1, 4).Draw(t, "sourceCount")
		type generatedSource struct {
			id       string
			name     string
			interval int
			value    string
		}
		sources := make([]generatedSource, 0, sourceCount)
		values := make(map[string]oracle.OracleData, sourceCount)
		fetcher := &propertyOracleFetcher{
			values: values,
			calls:  make(map[string]int, sourceCount),
		}
		for i := 0; i < sourceCount; i++ {
			source := generatedSource{
				id:       fmt.Sprintf("source-%d-%s", i, rapid.StringMatching(`[a-z]{1,6}`).Draw(t, "sourceID")),
				name:     fmt.Sprintf("feed-%d", i),
				interval: rapid.IntRange(1, 3600).Draw(t, "interval"),
				value:    fmt.Sprintf("value-%d-%s", i, rapid.StringMatching(`[0-9]{1,6}`).Draw(t, "value")),
			}
			sources = append(sources, source)
			values[source.id] = oracle.OracleData{
				ID:        fmt.Sprintf("data-%d", i),
				SourceID:  source.id,
				Value:     source.value,
				Timestamp: time.Now().Unix(),
			}
		}

		repo, err := sqlite.NewOracleRepository(filepath.Join(tmp, "aurora.db"))
		if err != nil {
			t.Fatalf("create oracle repository: %v", err)
		}
		t.Cleanup(func() { _ = repo.Close() })

		chain, err := blockchain.NewWithDB(repo.GetDB())
		if err != nil {
			t.Fatalf("create blockchain: %v", err)
		}

		for _, source := range sources {
			if err := repo.SaveSource(&oracle.DataSource{
				ID:       source.id,
				Name:     source.name,
				Type:     "http",
				Method:   "GET",
				Interval: source.interval,
				Enabled:  true,
			}); err != nil {
				t.Fatalf("save source %s: %v", source.id, err)
			}
		}

		runtime := NewRuntime(repo, fetcher, chain)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		stop := runtime.Start(ctx, time.Hour)
		t.Cleanup(stop)

		sourceIDs := make([]string, 0, sourceCount)
		for _, source := range sources {
			sourceIDs = append(sourceIDs, source.id)
		}
		propertyAwaitSchedulerPass(t, runtime, sourceCount, sourceIDs)
		stop()

		for _, source := range sources {
			if got := fetcher.callsFor(source.id); got != 1 {
				t.Fatalf("source %s fetched %d time(s) in the initial pass, want exactly 1", source.id, got)
			}
		}

		rows, err := repo.GetDB().Query(
			`SELECT id, source_id, value, block_height FROM oracle_data ORDER BY source_id`)
		if err != nil {
			t.Fatalf("read oracle_data: %v", err)
		}
		defer func() { _ = rows.Close() }()
		stored := make(map[string]oracle.OracleData, sourceCount)
		for rows.Next() {
			var data oracle.OracleData
			if err := rows.Scan(&data.ID, &data.SourceID, &data.Value, &data.BlockHeight); err != nil {
				t.Fatalf("scan oracle_data: %v", err)
			}
			stored[data.SourceID] = data
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate oracle_data: %v", err)
		}
		if len(stored) != sourceCount {
			t.Fatalf("stored oracle rows = %d, want %d (one per fetched source)", len(stored), sourceCount)
		}
		for _, source := range sources {
			data, ok := stored[source.id]
			if !ok {
				t.Fatalf("no oracle_data row for fetched source %s", source.id)
			}
			if data.Value != source.value {
				t.Fatalf("stored value for source %s = %q, want %q", source.id, data.Value, source.value)
			}
			if data.BlockHeight <= 0 {
				t.Fatalf("scheduler row for source %s has block_height=%d; scheduler observations must be recorded on-chain",
					source.id, data.BlockHeight)
			}
		}

		entries := chain.BlockEntries(0)
		if len(entries) != sourceCount {
			t.Fatalf("on-chain entries = %d, want %d; every scheduler observation must produce one audit block",
				len(entries), sourceCount)
		}
		seen := make(map[string]bool, sourceCount)
		for _, entry := range entries {
			var payload struct {
				SourceID    string `json:"source_id"`
				Value       string `json:"value"`
				BlockHeight int64  `json:"block_height"`
			}
			if err := json.Unmarshal([]byte(entry.Data), &payload); err != nil {
				t.Fatalf("block at height %d is not a JSON oracle record: %v", entry.Height, err)
			}
			if payload.BlockHeight != entry.Height {
				t.Fatalf("block at height %d stamps block_height=%d; the immutable payload must name its own block",
					entry.Height, payload.BlockHeight)
			}
			data, ok := stored[payload.SourceID]
			if !ok {
				t.Fatalf("block at height %d names source %q, which the scheduler never stored", entry.Height, payload.SourceID)
			}
			if data.BlockHeight != entry.Height {
				t.Fatalf("row for source %s points at block %d but its payload is at height %d",
					payload.SourceID, data.BlockHeight, entry.Height)
			}
			if payload.Value != data.Value {
				t.Fatalf("block at height %d carries value %q, stored row carries %q",
					entry.Height, payload.Value, data.Value)
			}
			seen[payload.SourceID] = true
		}
		for _, source := range sources {
			if !seen[source.id] {
				t.Fatalf("source %s was fetched and stored but has no on-chain record", source.id)
			}
		}
	})
}
