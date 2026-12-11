-- Aurora v2.0: trigram search index for token and NFT collections
-- Version: 000011
--
-- Token and NFT search was lower(col) LIKE '%term%' over the whole table. A
-- 10k-row search was measured as a full scan; the same query through an FTS5
-- trigram index reads only the matching rowids. Each index stores the same
-- lower(col) text the LIKE query folds, and the triggers keep it in step with
-- every insert, update and delete.
--
-- Every statement is idempotent: a self-bootstrapped database may already have
-- the tables and triggers before migrations run (repositories create them on
-- open), and the backfill only fills missing rowids.
CREATE VIRTUAL TABLE IF NOT EXISTS tokens_fts USING fts5(
    id, name, symbol,
    tokenize = 'trigram case_sensitive 1 remove_diacritics 0'
);

CREATE TRIGGER IF NOT EXISTS tokens_fts_ai AFTER INSERT ON tokens BEGIN
    INSERT INTO tokens_fts (rowid, id, name, symbol)
    VALUES (new.rowid, lower(new.id), lower(new.name), lower(new.symbol));
END;

CREATE TRIGGER IF NOT EXISTS tokens_fts_ad AFTER DELETE ON tokens BEGIN
    DELETE FROM tokens_fts WHERE rowid = old.rowid;
END;

CREATE TRIGGER IF NOT EXISTS tokens_fts_au AFTER UPDATE ON tokens BEGIN
    DELETE FROM tokens_fts WHERE rowid = old.rowid;
    INSERT INTO tokens_fts (rowid, id, name, symbol)
    VALUES (new.rowid, lower(new.id), lower(new.name), lower(new.symbol));
END;

INSERT INTO tokens_fts (rowid, id, name, symbol)
SELECT rowid, lower(id), lower(name), lower(symbol)
FROM tokens
WHERE rowid NOT IN (SELECT rowid FROM tokens_fts);

CREATE VIRTUAL TABLE IF NOT EXISTS nfts_fts USING fts5(
    id, name,
    tokenize = 'trigram case_sensitive 1 remove_diacritics 0'
);

CREATE TRIGGER IF NOT EXISTS nfts_fts_ai AFTER INSERT ON nfts BEGIN
    INSERT INTO nfts_fts (rowid, id, name)
    VALUES (new.rowid, lower(new.id), lower(new.name));
END;

CREATE TRIGGER IF NOT EXISTS nfts_fts_ad AFTER DELETE ON nfts BEGIN
    DELETE FROM nfts_fts WHERE rowid = old.rowid;
END;

CREATE TRIGGER IF NOT EXISTS nfts_fts_au AFTER UPDATE ON nfts BEGIN
    DELETE FROM nfts_fts WHERE rowid = old.rowid;
    INSERT INTO nfts_fts (rowid, id, name)
    VALUES (new.rowid, lower(new.id), lower(new.name));
END;

INSERT INTO nfts_fts (rowid, id, name)
SELECT rowid, lower(id), lower(name)
FROM nfts
WHERE rowid NOT IN (SELECT rowid FROM nfts_fts);
