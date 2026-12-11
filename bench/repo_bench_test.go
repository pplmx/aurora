package bench

import (
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pplmx/aurora/internal/app/votingapp"
	"github.com/pplmx/aurora/internal/domain/lottery"
	"github.com/pplmx/aurora/internal/domain/nft"
	"github.com/pplmx/aurora/internal/domain/oracle"
	"github.com/pplmx/aurora/internal/domain/token"
	"github.com/pplmx/aurora/internal/domain/voting"
	"github.com/pplmx/aurora/internal/infra/blockchain"
	"github.com/pplmx/aurora/internal/infra/sqlite"

	_ "modernc.org/sqlite"
)

// --- setup helpers ---------------------------------------------------------

func newLotteryRepo(b *testing.B) *sqlite.LotteryRepository {
	b.Helper()
	repo, err := sqlite.NewLotteryRepository(filepath.Join(b.TempDir(), "lottery.db"))
	if err != nil {
		b.Fatalf("open lottery repository: %v", err)
	}
	b.Cleanup(func() { _ = repo.Close() })
	return repo
}

func newNFTRepo(b *testing.B) *sqlite.NFTRepository {
	b.Helper()
	repo, err := sqlite.NewNFTRepository(filepath.Join(b.TempDir(), "nft.db"))
	if err != nil {
		b.Fatalf("open nft repository: %v", err)
	}
	b.Cleanup(func() { _ = repo.Close() })
	return repo
}

func newTokenRepo(b *testing.B) *sqlite.TokenRepository {
	b.Helper()
	repo, err := sqlite.NewTokenRepository(filepath.Join(b.TempDir(), "token.db"))
	if err != nil {
		b.Fatalf("open token repository: %v", err)
	}
	b.Cleanup(func() { _ = repo.Close() })
	return repo
}

func newOracleRepo(b *testing.B) *sqlite.OracleRepository {
	b.Helper()
	repo, err := sqlite.NewOracleRepository(filepath.Join(b.TempDir(), "oracle.db"))
	if err != nil {
		b.Fatalf("open oracle repository: %v", err)
	}
	b.Cleanup(func() { _ = repo.Close() })
	return repo
}

func newVotingRepo(b *testing.B) (*sqlite.VotingRepository, *sql.DB) {
	b.Helper()
	path := filepath.Join(b.TempDir(), "voting.db")
	db, err := sql.Open("sqlite", sqlite.DSN(path))
	if err != nil {
		b.Fatalf("open voting db: %v", err)
	}
	b.Cleanup(func() { _ = db.Close() })
	repo, err := sqlite.NewVotingRepository(db)
	if err != nil {
		b.Fatalf("open voting repository: %v", err)
	}
	return repo, db
}

// seedLottery inserts n records with the raw insert the repository itself uses.
// Seeding through repo.Save would add b.N commit boundaries that are setup, not
// measurement.
func seedLottery(b *testing.B, db *sql.DB, n int) {
	b.Helper()
	participants, err := json.Marshal(benchParticipants(10))
	if err != nil {
		b.Fatalf("marshal participants: %v", err)
	}
	winners, err := json.Marshal([]string{"participant-000000"})
	if err != nil {
		b.Fatalf("marshal winners: %v", err)
	}
	addrs, err := json.Marshal([]string{lottery.NameToAddress("participant-000000")})
	if err != nil {
		b.Fatalf("marshal addresses: %v", err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	proof := strings.Repeat("ab", 96)
	output := strings.Repeat("cd", 32)

	tx, err := db.Begin()
	if err != nil {
		b.Fatalf("begin lottery seed: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`INSERT INTO lottery_records
		(id, block_height, seed, participants, winners, winner_addresses, vrf_proof, vrf_output, timestamp, verified)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1)`)
	if err != nil {
		b.Fatalf("prepare lottery seed: %v", err)
	}
	defer func() { _ = stmt.Close() }()
	for i := 0; i < n; i++ {
		if _, err := stmt.Exec(
			fmt.Sprintf("rec-%07d", i), int64(i+1), fmt.Sprintf("seed-%07d", i),
			string(participants), string(winners), string(addrs), proof, output, base+int64(i),
		); err != nil {
			b.Fatalf("seed lottery row %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit lottery seed: %v", err)
	}
}

func seedNFTs(b *testing.B, db *sql.DB, n int) {
	b.Helper()
	owner := base64.StdEncoding.EncodeToString(bytesOf(1, 32))
	creator := base64.StdEncoding.EncodeToString(bytesOf(2, 32))
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix()

	tx, err := db.Begin()
	if err != nil {
		b.Fatalf("begin nft seed: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`INSERT INTO nfts
		(id, name, description, image_url, token_uri, owner, creator, block_height, timestamp)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		b.Fatalf("prepare nft seed: %v", err)
	}
	defer func() { _ = stmt.Close() }()
	for i := 0; i < n; i++ {
		if _, err := stmt.Exec(
			fmt.Sprintf("nft-%07d", i), fmt.Sprintf("Asset %d", i),
			"a benchmark asset", "", "", owner, creator, int64(i+1), base+int64(i),
		); err != nil {
			b.Fatalf("seed nft row %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit nft seed: %v", err)
	}
}

func seedNFTOperations(b *testing.B, repo *sqlite.NFTRepository, nftID string, n int) {
	b.Helper()
	sig := base64.StdEncoding.EncodeToString(bytesOf(3, 64))
	from := base64.StdEncoding.EncodeToString(bytesOf(1, 32))
	to := base64.StdEncoding.EncodeToString(bytesOf(2, 32))
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix()

	tx, err := repo.GetDB().Begin()
	if err != nil {
		b.Fatalf("begin nft operation seed: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`INSERT INTO nft_operations
		(id, nft_id, type, from_addr, to_addr, signature, block_height, timestamp)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		b.Fatalf("prepare nft operation seed: %v", err)
	}
	defer func() { _ = stmt.Close() }()
	for i := 0; i < n; i++ {
		if _, err := stmt.Exec(
			fmt.Sprintf("op-%07d", i), nftID, "transfer", from, to, sig, int64(i+1), base+int64(i),
		); err != nil {
			b.Fatalf("seed nft operation %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit nft operation seed: %v", err)
	}
}

func seedTokenAccounts(b *testing.B, repo *sqlite.TokenRepository, n int) []token.PublicKey {
	b.Helper()
	const tokenID = token.TokenID("GLD")
	owners := make([]token.PublicKey, n)
	tx, err := repo.GetDB().Begin()
	if err != nil {
		b.Fatalf("begin account seed: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`INSERT INTO accounts (id, token_id, owner, balance, updated_at) VALUES (?, ?, ?, '1000', ?)`)
	if err != nil {
		b.Fatalf("prepare account seed: %v", err)
	}
	defer func() { _ = stmt.Close() }()
	now := time.Now().Unix()
	for i := 0; i < n; i++ {
		owner := make([]byte, 32)
		binary.BigEndian.PutUint64(owner[24:], uint64(i))
		owners[i] = owner
		ownerB64 := base64.StdEncoding.EncodeToString(owner)
		if _, err := stmt.Exec(fmt.Sprintf("%s-%s", tokenID, ownerB64), tokenID, ownerB64, now); err != nil {
			b.Fatalf("seed account %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit account seed: %v", err)
	}
	if err := repo.SaveToken(token.NewToken(tokenID, "Gold", "GLD", token.NewAmount(1_000_000_000), owners[0])); err != nil {
		b.Fatalf("save seed token: %v", err)
	}
	return owners
}

// votingSeed describes one seeded election used by the results benchmark.
type votingSeed struct {
	sessionID   string
	candidates  []string
	votesPer    int
	repo        *sqlite.VotingRepository
	db          *sql.DB
	resultsCase *votingapp.GetResultsUseCase
}

func seedVoting(b *testing.B, candidates, votesPer int) *votingSeed {
	b.Helper()
	repo, db := newVotingRepo(b)
	tx, err := db.Begin()
	if err != nil {
		b.Fatalf("begin vote seed: %v", err)
	}
	ids, sessionID := seedVotingRows(b, repo, tx, candidates, votesPer)
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit vote seed: %v", err)
	}
	return &votingSeed{
		sessionID:   sessionID,
		candidates:  ids,
		votesPer:    votesPer,
		repo:        repo,
		db:          db,
		resultsCase: votingapp.NewGetResultsUseCase(repo),
	}
}

// seedVotingRows writes one active election, its roster and its ballots through
// the repository inside tx, so the REST and repository benchmarks seed the same
// shape the production write path produces.
func seedVotingRows(b *testing.B, repo voting.TransactableRepository, tx *sql.Tx, candidates, votesPer int) ([]string, string) {
	b.Helper()
	txRepo := repo.WithTx(tx)
	ids := make([]string, candidates)
	for i := range ids {
		c := voting.NewCandidate(fmt.Sprintf("Candidate %d", i), "Independent", "benchmark")
		c.ID = fmt.Sprintf("cand-%04d", i)
		if err := txRepo.SaveCandidate(c); err != nil {
			b.Fatalf("save candidate %d: %v", i, err)
		}
		ids[i] = c.ID
	}
	now := time.Now().Unix()
	session := &voting.Session{
		ID:          "session-bench",
		Title:       "Benchmark election",
		Description: "seeded",
		StartTime:   now - 3600,
		EndTime:     now + 3600,
		Status:      voting.SessionStatusActive,
		Candidates:  ids,
		CreatedAt:   now,
	}
	if err := txRepo.SaveSession(session); err != nil {
		b.Fatalf("save session: %v", err)
	}
	for ci, cid := range ids {
		for vi := 0; vi < votesPer; vi++ {
			voterPK := fmt.Sprintf("voter-%04d-%04d", ci, vi)
			// A session ballot is only admitted for a registered voter; seed the
			// roster row in the same transaction the votes are written in.
			if err := txRepo.SaveVoter(&voting.Voter{PublicKey: voterPK, Name: voterPK, RegisteredAt: now}); err != nil {
				b.Fatalf("seed voter %s: %v", voterPK, err)
			}
			vote := voting.NewSessionVote(voterPK, cid, session.ID, "sig", "msg")
			if err := txRepo.SaveVote(vote); err != nil {
				b.Fatalf("seed vote candidate %d #%d: %v", ci, vi, err)
			}
		}
	}
	return ids, session.ID
}

func seedOracleReadings(b *testing.B, repo *sqlite.OracleRepository, n int) string {
	b.Helper()
	const sourceID = "src-benchmark"
	err := repo.SaveSource(&oracle.DataSource{
		ID: sourceID, Name: "Benchmark feed", URL: "https://example.invalid/feed",
		Type: "json", Method: "GET", Interval: 60, Enabled: true,
	})
	if err != nil {
		b.Fatalf("save oracle source: %v", err)
	}
	raw := strings.Repeat("x", 200)
	tx, err := repo.GetDB().Begin()
	if err != nil {
		b.Fatalf("begin oracle seed: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`INSERT INTO oracle_data (id, source_id, value, raw_response, timestamp, block_height) VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		b.Fatalf("prepare oracle seed: %v", err)
	}
	defer func() { _ = stmt.Close() }()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	for i := 0; i < n; i++ {
		if _, err := stmt.Exec(
			fmt.Sprintf("data-%08d", i), sourceID, fmt.Sprintf("%d", i), raw,
			base+int64(i), int64(i%1000+1),
		); err != nil {
			b.Fatalf("seed oracle reading %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit oracle seed: %v", err)
	}
	return sourceID
}

func bytesOf(v byte, n int) []byte {
	buf := make([]byte, n)
	for i := range buf {
		buf[i] = v
	}
	return buf
}

// --- repository read benchmarks -------------------------------------------

func BenchmarkLotteryRepository(b *testing.B) {
	b.Run("ListPage20_10000", func(b *testing.B) {
		repo := newLotteryRepo(b)
		seedLottery(b, repo.GetDB(), 10_000)
		b.ResetTimer()
		for range b.N {
			records, err := repo.List(20, 0)
			if err != nil || len(records) != 20 {
				b.Fatalf("list: %v (rows=%d)", err, len(records))
			}
		}
	})
	b.Run("ListMatching_10000", func(b *testing.B) {
		repo := newLotteryRepo(b)
		seedLottery(b, repo.GetDB(), 10_000)
		b.ResetTimer()
		for range b.N {
			// A term matching one seed exercises the LIKE path over the page.
			records, err := repo.ListMatching("0005000", 20, 0)
			if err != nil || len(records) != 1 {
				b.Fatalf("list matching: %v (rows=%d)", err, len(records))
			}
		}
	})
	b.Run("ListMatchingDense_10000", func(b *testing.B) {
		repo := newLotteryRepo(b)
		seedLottery(b, repo.GetDB(), 10_000)
		b.ResetTimer()
		for range b.N {
			// A term shared by every row exercises the index-to-page join and
			// the ordering step rather than the early-exit single match.
			records, err := repo.ListMatching("seed", 20, 0)
			if err != nil || len(records) != 20 {
				b.Fatalf("dense list matching: %v (rows=%d)", err, len(records))
			}
		}
	})
	b.Run("ListMatching_100000", func(b *testing.B) {
		repo := newLotteryRepo(b)
		seedLottery(b, repo.GetDB(), 100_000)
		b.ResetTimer()
		for range b.N {
			records, err := repo.ListMatching("0005000", 20, 0)
			if err != nil || len(records) != 1 {
				b.Fatalf("large list matching: %v (rows=%d)", err, len(records))
			}
		}
	})
	b.Run("Save", func(b *testing.B) {
		repo := newLotteryRepo(b)
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
		participants := benchParticipants(10)
		winners := participants[:3]
		b.ResetTimer()
		for i := range b.N {
			record := &lottery.LotteryRecord{
				ID:              fmt.Sprintf("bench-%09d", i),
				BlockHeight:     int64(i + 1),
				Seed:            fmt.Sprintf("seed-%09d", i),
				Participants:    participants,
				Winners:         winners,
				WinnerAddresses: []string{"0x1", "0x2", "0x3"},
				VRFProof:        strings.Repeat("ab", 96),
				VRFOutput:       strings.Repeat("cd", 32),
				Timestamp:       base + int64(i),
				Verified:        true,
			}
			if err := repo.Save(record); err != nil {
				b.Fatalf("save: %v", err)
			}
		}
	})
}

func BenchmarkNFTRepository(b *testing.B) {
	b.Run("ListPage20_10000", func(b *testing.B) {
		repo := newNFTRepo(b)
		seedNFTs(b, repo.GetDB(), 10_000)
		b.ResetTimer()
		for range b.N {
			nfts, err := repo.ListNFTs(20, 0)
			if err != nil || len(nfts) != 20 {
				b.Fatalf("list: %v (rows=%d)", err, len(nfts))
			}
		}
	})
	b.Run("OperationsPage20_10000", func(b *testing.B) {
		repo := newNFTRepo(b)
		const nftID = "nft-0000000"
		seedNFTOperations(b, repo, nftID, 10_000)
		b.ResetTimer()
		for range b.N {
			ops, err := repo.GetOperations(nftID, 20, 0)
			if err != nil || len(ops) != 20 {
				b.Fatalf("operations: %v (rows=%d)", err, len(ops))
			}
		}
	})
	b.Run("SaveNFT", func(b *testing.B) {
		repo := newNFTRepo(b)
		owner := bytesOf(1, 32)
		creator := bytesOf(2, 32)
		b.ResetTimer()
		for i := range b.N {
			asset := &nft.NFT{
				ID: fmt.Sprintf("bench-%09d", i), Name: "Asset",
				Owner: owner, Creator: creator, BlockHeight: int64(i + 1), Timestamp: int64(i + 1),
			}
			if err := repo.SaveNFT(asset); err != nil {
				b.Fatalf("save nft: %v", err)
			}
		}
	})
}

func BenchmarkTokenRepository(b *testing.B) {
	const n = 10_000
	repo := newTokenRepo(b)
	owners := seedTokenAccounts(b, repo, n)
	b.Run("GetBalance_10000", func(b *testing.B) {
		b.ResetTimer()
		for i := range b.N {
			amount, err := repo.GetAccountBalance("GLD", owners[i%n])
			if err != nil || amount.String() != "1000" {
				b.Fatalf("balance: %v (%s)", err, amount)
			}
		}
	})
	b.Run("TrySubtractBalance_10000", func(b *testing.B) {
		b.ResetTimer()
		for i := range b.N {
			if _, err := repo.TrySubtractBalance("GLD", owners[i%n], token.NewAmount(1)); err != nil {
				b.Fatalf("subtract: %v", err)
			}
		}
	})
}

func BenchmarkVotingRepository(b *testing.B) {
	n := 20_000
	seed := seedVoting(b, 100, n/100)
	b.Run("CountVotesBySession", func(b *testing.B) {
		b.ResetTimer()
		for i := range b.N {
			count, err := seed.repo.CountVotesBySession(seed.sessionID, seed.candidates[i%len(seed.candidates)])
			if err != nil || count != seed.votesPer {
				b.Fatalf("count: %v (%d)", err, count)
			}
		}
	})
	b.Run("GetResults_100_candidates", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			results, err := seed.resultsCase.Execute(seed.sessionID)
			if err != nil {
				b.Fatalf("results: %v", err)
			}
			if results.TotalVotes != len(seed.candidates)*seed.votesPer {
				b.Fatalf("total votes = %d, want %d", results.TotalVotes, len(seed.candidates)*seed.votesPer)
			}
		}
	})
}

func BenchmarkOracleRepository(b *testing.B) {
	const n = 100_000
	repo := newOracleRepo(b)
	sourceID := seedOracleReadings(b, repo, n)
	b.Run("Latest_100000", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			data, err := repo.GetLatestData(sourceID)
			if err != nil || data == nil {
				b.Fatalf("latest: %v", err)
			}
		}
	})
	b.Run("HistoryPage50_100000", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			data, err := repo.GetDataBySource(sourceID, 50)
			if err != nil || len(data) != 50 {
				b.Fatalf("history: %v (rows=%d)", err, len(data))
			}
		}
	})
}

// --- blockchain benchmarks -------------------------------------------------

func BenchmarkBlockchainAppendPersisted(b *testing.B) {
	db, err := sql.Open("sqlite", sqlite.DSN(filepath.Join(b.TempDir(), "chain.db")))
	if err != nil {
		b.Fatalf("open chain db: %v", err)
	}
	b.Cleanup(func() { _ = db.Close() })
	chain, err := blockchain.NewWithDB(db)
	if err != nil {
		b.Fatalf("bind chain: %v", err)
	}
	b.ResetTimer()
	for i := range b.N {
		if _, err := chain.AddBlock(fmt.Sprintf("benchmark payload %d", i)); err != nil {
			b.Fatalf("append block: %v", err)
		}
	}
}

// BenchmarkBlockchainLoad measures startup over an existing ledger: the same
// table read and integrity verification every CLI command and the API server
// pays before serving.
func BenchmarkBlockchainLoad(b *testing.B) {
	const blocks = 10_000
	db, err := sql.Open("sqlite", sqlite.DSN(filepath.Join(b.TempDir(), "chain-load.db")))
	if err != nil {
		b.Fatalf("open chain db: %v", err)
	}
	b.Cleanup(func() { _ = db.Close() })

	// Seed the table through an in-memory chain so every row is a valid,
	// linked, mined block; only the measurement below is timed.
	mem := blockchain.New()
	for i := 0; i < blocks; i++ {
		if _, err := mem.AddBlock(fmt.Sprintf("persisted payload %d", i)); err != nil {
			b.Fatalf("build in-memory chain: %v", err)
		}
	}
	if _, err := blockchain.NewWithDB(db); err != nil {
		b.Fatalf("create schema: %v", err)
	}
	tx, err := db.Begin()
	if err != nil {
		b.Fatalf("begin block seed: %v", err)
	}
	stmt, err := tx.Prepare(`INSERT INTO blocks (height, hash, previous_hash, data, nonce, timestamp, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		b.Fatalf("prepare block seed: %v", err)
	}
	defer func() { _ = stmt.Close() }()
	for _, blk := range mem.Blocks[1:] {
		if _, err := stmt.Exec(blk.Height, string(blk.Hash), string(blk.PrevHash), string(blk.Data), blk.Nonce, blk.Timestamp, blk.Timestamp); err != nil {
			b.Fatalf("seed block %d: %v", blk.Height, err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit block seed: %v", err)
	}

	b.ResetTimer()
	for range b.N {
		if _, err := blockchain.NewWithDB(db); err != nil {
			b.Fatalf("load chain: %v", err)
		}
	}
}
