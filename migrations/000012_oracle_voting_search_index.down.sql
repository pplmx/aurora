-- Aurora v2.0: trigram search index for oracle sources and voting registries - Rollback
-- Version: 000012
--
-- The data_sources, voting_sessions, candidates and voters rows are untouched;
-- only the derived indexes and their maintenance triggers disappear. The
-- reverted binary falls back to the LIKE scan.
DROP TRIGGER IF EXISTS voters_fts_ai;
DROP TRIGGER IF EXISTS voters_fts_ad;
DROP TRIGGER IF EXISTS voters_fts_au;
DROP TABLE IF EXISTS voters_fts;

DROP TRIGGER IF EXISTS candidates_fts_ai;
DROP TRIGGER IF EXISTS candidates_fts_ad;
DROP TRIGGER IF EXISTS candidates_fts_au;
DROP TABLE IF EXISTS candidates_fts;

DROP TRIGGER IF EXISTS voting_sessions_fts_ai;
DROP TRIGGER IF EXISTS voting_sessions_fts_ad;
DROP TRIGGER IF EXISTS voting_sessions_fts_au;
DROP TABLE IF EXISTS voting_sessions_fts;

DROP TRIGGER IF EXISTS data_sources_fts_ai;
DROP TRIGGER IF EXISTS data_sources_fts_ad;
DROP TRIGGER IF EXISTS data_sources_fts_au;
DROP TABLE IF EXISTS data_sources_fts;
