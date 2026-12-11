-- Aurora v2.0: trigram search index for lottery records
-- Version: 000010
--
-- lottery history search was lower(col) LIKE '%term%' over the whole table.
-- A 10k-row search measured 21.3ms; the same query through an FTS5 trigram
-- index reads only the matching rowids. The index stores the same lower(col)
-- text the LIKE query folds, and triggers keep it in step with every
-- insert/update/delete (INSERT OR REPLACE included).
--
-- Every statement is idempotent: a self-bootstrapped database may already have
-- the table and triggers before migrations run, and the backfill only fills
-- missing rowids.
CREATE VIRTUAL TABLE IF NOT EXISTS lottery_records_fts USING fts5(
    id, seed, participants, winners,
    tokenize = 'trigram case_sensitive 1 remove_diacritics 0'
);

CREATE TRIGGER IF NOT EXISTS lottery_records_fts_ai AFTER INSERT ON lottery_records BEGIN
    INSERT INTO lottery_records_fts (rowid, id, seed, participants, winners)
    VALUES (new.rowid, lower(new.id), lower(new.seed), lower(new.participants), lower(new.winners));
END;

CREATE TRIGGER IF NOT EXISTS lottery_records_fts_ad AFTER DELETE ON lottery_records BEGIN
    DELETE FROM lottery_records_fts WHERE rowid = old.rowid;
END;

CREATE TRIGGER IF NOT EXISTS lottery_records_fts_au AFTER UPDATE ON lottery_records BEGIN
    DELETE FROM lottery_records_fts WHERE rowid = old.rowid;
    INSERT INTO lottery_records_fts (rowid, id, seed, participants, winners)
    VALUES (new.rowid, lower(new.id), lower(new.seed), lower(new.participants), lower(new.winners));
END;

INSERT INTO lottery_records_fts (rowid, id, seed, participants, winners)
SELECT rowid, lower(id), lower(seed), lower(participants), lower(winners)
FROM lottery_records
WHERE rowid NOT IN (SELECT rowid FROM lottery_records_fts);
