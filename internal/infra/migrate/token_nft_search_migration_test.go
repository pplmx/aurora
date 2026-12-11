package migrate

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/pplmx/aurora/internal/domain/nft"
	"github.com/pplmx/aurora/internal/domain/token"
	"github.com/pplmx/aurora/internal/infra/sqlite"
	"github.com/stretchr/testify/require"
)

// TestRealMigrations_TokenNFTSearchIndexUpgradeAndRollback covers migration
// 000011 in both directions: the triggers keep tokens and NFTs written after
// the index exists in the index, rollback drops only the derived indexes, and
// re-applying backfills the rows that were written while they were gone.
func TestRealMigrations_TokenNFTSearchIndexUpgradeAndRollback(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "aurora.db")
	m, err := New(dbPath, realMigrationsDir())
	require.NoError(t, err)
	defer func() { _ = m.Close() }()

	version, err := m.Up(0)
	require.NoError(t, err)
	require.Equal(t, uint(11), version)

	db, err := sql.Open("sqlite", sqlite.DSN(dbPath))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	_, err = db.Exec(`
		INSERT INTO tokens
			(id, name, symbol, total_supply, decimals, owner, is_mintable, is_burnable, created_at)
			VALUES ('t1', 'Search Marker', 'SMK', '100', 8, 'owner', 1, 1, 1);
		INSERT INTO nfts
			(id, name, description, image_url, token_uri, owner, creator, block_height, timestamp)
			VALUES ('n1', 'Historic Marker', '', '', '', 'owner', 'creator', 1, 1);
	`)
	require.NoError(t, err)

	var tokenIndexed, nftIndexed int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM tokens_fts`).Scan(&tokenIndexed))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM nfts_fts`).Scan(&nftIndexed))
	require.Equal(t, 1, tokenIndexed, "the insert trigger must index new tokens")
	require.Equal(t, 1, nftIndexed, "the insert trigger must index new NFTs")

	version, err = m.Down(1)
	require.NoError(t, err)
	require.Equal(t, uint(10), version)
	var ftsTables int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master
		 WHERE name IN ('tokens_fts', 'nfts_fts', 'tokens_fts_ai', 'nfts_fts_ai')`,
	).Scan(&ftsTables))
	require.Zero(t, ftsTables, "000011 rollback must drop the derived indexes and triggers")
	var tokens, nfts int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM tokens`).Scan(&tokens))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM nfts`).Scan(&nfts))
	require.Equal(t, 1, tokens, "rollback must keep the token rows")
	require.Equal(t, 1, nfts, "rollback must keep the NFT rows")

	version, err = m.Up(0)
	require.NoError(t, err)
	require.Equal(t, uint(11), version)
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM tokens_fts`).Scan(&tokenIndexed))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM nfts_fts`).Scan(&nftIndexed))
	require.Equal(t, 1, tokenIndexed, "re-applying 000011 must backfill existing tokens")
	require.Equal(t, 1, nftIndexed, "re-applying 000011 must backfill existing NFTs")
	var tokenID, nftID string
	require.NoError(t, db.QueryRow(`SELECT id FROM tokens_fts WHERE tokens_fts MATCH '"marker"'`).Scan(&tokenID))
	require.Equal(t, "t1", tokenID)
	require.NoError(t, db.QueryRow(`SELECT id FROM nfts_fts WHERE nfts_fts MATCH '"marker"'`).Scan(&nftID))
	require.Equal(t, "n1", nftID)
}

// TestRealMigrations_AcceptsBootstrappedTokenNFTSearchIndexes proves the
// migration does not fight the self-bootstrap path: a database opened by the
// repositories already has the index tables, triggers and backfilled rows (a
// fresh API/desktop database never runs migrations), and applying 000011 over
// it must be a no-op that keeps those rows searchable.
func TestRealMigrations_AcceptsBootstrappedTokenNFTSearchIndexes(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "aurora.db")

	tokenRepo, err := sqlite.NewTokenRepository(dbPath)
	require.NoError(t, err)
	require.NoError(t, tokenRepo.SaveToken(token.NewToken(
		token.TokenID("bootstrapped-token"), "Bootstrapped Token", "BST",
		token.NewAmount(100), token.PublicKey(make([]byte, 32)),
	)))
	require.NoError(t, tokenRepo.Close())

	nftRepo, err := sqlite.NewNFTRepository(dbPath)
	require.NoError(t, err)
	require.NoError(t, nftRepo.SaveNFT(&nft.NFT{
		ID: "bootstrapped-nft", Name: "Bootstrapped NFT",
		Owner: make([]byte, 32), Creator: make([]byte, 32),
		BlockHeight: 1, Timestamp: 1,
	}))
	require.NoError(t, nftRepo.Close())

	m, err := New(dbPath, realMigrationsDir())
	require.NoError(t, err)
	defer func() { _ = m.Close() }()
	version, err := m.Up(0)
	require.NoError(t, err, "migration must accept an already-bootstrapped search index")
	require.Equal(t, uint(11), version)

	tokenRepo, err = sqlite.NewTokenRepository(dbPath)
	require.NoError(t, err)
	defer func() { _ = tokenRepo.Close() }()
	tokens, err := tokenRepo.ListMatchingTokens("bootstrapped", 10, 0)
	require.NoError(t, err)
	require.Len(t, tokens, 1)
	require.Equal(t, token.TokenID("bootstrapped-token"), tokens[0].ID())

	nftRepo, err = sqlite.NewNFTRepository(dbPath)
	require.NoError(t, err)
	defer func() { _ = nftRepo.Close() }()
	nfts, err := nftRepo.ListMatchingNFTs("bootstrapped", 10, 0)
	require.NoError(t, err)
	require.Len(t, nfts, 1)
	require.Equal(t, "bootstrapped-nft", nfts[0].ID)
}
