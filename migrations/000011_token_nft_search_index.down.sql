-- Aurora v2.0: trigram search index for token and NFT collections - Rollback
-- Version: 000011
--
-- The token and NFT rows are untouched; only the derived indexes and their
-- maintenance triggers disappear. The reverted binary falls back to the LIKE
-- scan.
DROP TRIGGER IF EXISTS nfts_fts_ai;
DROP TRIGGER IF EXISTS nfts_fts_ad;
DROP TRIGGER IF EXISTS nfts_fts_au;
DROP TABLE IF EXISTS nfts_fts;

DROP TRIGGER IF EXISTS tokens_fts_ai;
DROP TRIGGER IF EXISTS tokens_fts_ad;
DROP TRIGGER IF EXISTS tokens_fts_au;
DROP TABLE IF EXISTS tokens_fts;
