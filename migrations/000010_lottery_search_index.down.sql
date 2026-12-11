-- Aurora v2.0: trigram search index for lottery records - Rollback
-- Version: 000010
--
-- The records are untouched; only the derived index and its maintenance
-- triggers disappear. The reverted binary falls back to the LIKE scan.
DROP TRIGGER IF EXISTS lottery_records_fts_ai;
DROP TRIGGER IF EXISTS lottery_records_fts_ad;
DROP TRIGGER IF EXISTS lottery_records_fts_au;
DROP TABLE IF EXISTS lottery_records_fts;
