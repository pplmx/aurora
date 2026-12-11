-- Aurora v2.0: trigram search index for oracle sources and voting registries
-- Version: 000012
--
-- Oracle source search and the three voting searches were lower(col) LIKE
-- '%term%' over the whole table. The same query through an FTS5 trigram index
-- reads only the matching rowids. Each index stores the same lower(col) text
-- the LIKE query folds, and the triggers keep it in step with every insert,
-- update and delete.
--
-- Every statement is idempotent: a self-bootstrapped database may already have
-- the tables and triggers before migrations run (repositories create them on
-- open), and the backfill only fills missing rowids.
CREATE VIRTUAL TABLE IF NOT EXISTS data_sources_fts USING fts5(
    id, name, type, url,
    tokenize = 'trigram case_sensitive 1 remove_diacritics 0'
);

CREATE TRIGGER IF NOT EXISTS data_sources_fts_ai AFTER INSERT ON data_sources BEGIN
    INSERT INTO data_sources_fts (rowid, id, name, type, url)
    VALUES (new.rowid, lower(new.id), lower(new.name), lower(new.type), lower(new.url));
END;

CREATE TRIGGER IF NOT EXISTS data_sources_fts_ad AFTER DELETE ON data_sources BEGIN
    DELETE FROM data_sources_fts WHERE rowid = old.rowid;
END;

CREATE TRIGGER IF NOT EXISTS data_sources_fts_au AFTER UPDATE ON data_sources BEGIN
    DELETE FROM data_sources_fts WHERE rowid = old.rowid;
    INSERT INTO data_sources_fts (rowid, id, name, type, url)
    VALUES (new.rowid, lower(new.id), lower(new.name), lower(new.type), lower(new.url));
END;

INSERT INTO data_sources_fts (rowid, id, name, type, url)
SELECT rowid, lower(id), lower(name), lower(type), lower(url)
FROM data_sources
WHERE rowid NOT IN (SELECT rowid FROM data_sources_fts);

CREATE VIRTUAL TABLE IF NOT EXISTS voting_sessions_fts USING fts5(
    id, title, status,
    tokenize = 'trigram case_sensitive 1 remove_diacritics 0'
);

CREATE TRIGGER IF NOT EXISTS voting_sessions_fts_ai AFTER INSERT ON voting_sessions BEGIN
    INSERT INTO voting_sessions_fts (rowid, id, title, status)
    VALUES (new.rowid, lower(new.id), lower(new.title), lower(new.status));
END;

CREATE TRIGGER IF NOT EXISTS voting_sessions_fts_ad AFTER DELETE ON voting_sessions BEGIN
    DELETE FROM voting_sessions_fts WHERE rowid = old.rowid;
END;

CREATE TRIGGER IF NOT EXISTS voting_sessions_fts_au AFTER UPDATE ON voting_sessions BEGIN
    DELETE FROM voting_sessions_fts WHERE rowid = old.rowid;
    INSERT INTO voting_sessions_fts (rowid, id, title, status)
    VALUES (new.rowid, lower(new.id), lower(new.title), lower(new.status));
END;

INSERT INTO voting_sessions_fts (rowid, id, title, status)
SELECT rowid, lower(id), lower(title), lower(status)
FROM voting_sessions
WHERE rowid NOT IN (SELECT rowid FROM voting_sessions_fts);

CREATE VIRTUAL TABLE IF NOT EXISTS candidates_fts USING fts5(
    id, name, party, program,
    tokenize = 'trigram case_sensitive 1 remove_diacritics 0'
);

CREATE TRIGGER IF NOT EXISTS candidates_fts_ai AFTER INSERT ON candidates BEGIN
    INSERT INTO candidates_fts (rowid, id, name, party, program)
    VALUES (new.rowid, lower(new.id), lower(new.name), lower(new.party), lower(new.program));
END;

CREATE TRIGGER IF NOT EXISTS candidates_fts_ad AFTER DELETE ON candidates BEGIN
    DELETE FROM candidates_fts WHERE rowid = old.rowid;
END;

CREATE TRIGGER IF NOT EXISTS candidates_fts_au AFTER UPDATE ON candidates BEGIN
    DELETE FROM candidates_fts WHERE rowid = old.rowid;
    INSERT INTO candidates_fts (rowid, id, name, party, program)
    VALUES (new.rowid, lower(new.id), lower(new.name), lower(new.party), lower(new.program));
END;

INSERT INTO candidates_fts (rowid, id, name, party, program)
SELECT rowid, lower(id), lower(name), lower(party), lower(program)
FROM candidates
WHERE rowid NOT IN (SELECT rowid FROM candidates_fts);

CREATE VIRTUAL TABLE IF NOT EXISTS voters_fts USING fts5(
    name, public_key,
    tokenize = 'trigram case_sensitive 1 remove_diacritics 0'
);

CREATE TRIGGER IF NOT EXISTS voters_fts_ai AFTER INSERT ON voters BEGIN
    INSERT INTO voters_fts (rowid, name, public_key)
    VALUES (new.rowid, lower(new.name), lower(new.public_key));
END;

CREATE TRIGGER IF NOT EXISTS voters_fts_ad AFTER DELETE ON voters BEGIN
    DELETE FROM voters_fts WHERE rowid = old.rowid;
END;

CREATE TRIGGER IF NOT EXISTS voters_fts_au AFTER UPDATE ON voters BEGIN
    DELETE FROM voters_fts WHERE rowid = old.rowid;
    INSERT INTO voters_fts (rowid, name, public_key)
    VALUES (new.rowid, lower(new.name), lower(new.public_key));
END;

INSERT INTO voters_fts (rowid, name, public_key)
SELECT rowid, lower(name), lower(public_key)
FROM voters
WHERE rowid NOT IN (SELECT rowid FROM voters_fts);
