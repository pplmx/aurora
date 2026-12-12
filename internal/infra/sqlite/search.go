package sqlite

import (
	"database/sql"
	"fmt"
	"strings"
	"unicode/utf8"
)

// likeContains turns a reader's search term into a LIKE pattern that matches the
// term anywhere in a column, literally.
//
// It exists because seven repositories had written the same three-step
// expression by hand — trim, lower-case, escape — and the escaping is the part
// that matters: LIKE treats % and _ as wildcards, so a symbol containing one
// would match rows it has nothing to do with. Each copy being correct today is
// not the same as the next one being correct, and a repository that forgot the
// escape would fail only for terms containing those two characters.
//
// The second return value reports whether the term was empty after trimming, so
// a caller can fall back to the plain list instead of building a WHERE clause
// that matches everything.
func likeContains(term string) (pattern string, ok bool) {
	term = strings.TrimSpace(term)
	if term == "" {
		return "", false
	}
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(term))
	return "%" + escaped + "%", true
}

// ftsTable names one base table and the columns a trigram search index covers.
// The index is a sibling virtual table (<base>_fts) over the SQL LOWER of every
// column, so a trigram query sees exactly the text its LIKE fallback folds.
type ftsTable struct {
	base    string
	columns []string
}

// name is the virtual table (and trigger prefix) the index uses.
func (t ftsTable) name() string { return t.base + "_fts" }

// searchTable is the metadata of one searchable collection: its FTS index, the
// LIKE predicate that defines a match, the rowid expression that predicate is
// written against, and how many LIKE placeholders it takes.
type searchTable struct {
	index   ftsTable
	filter  string
	rowid   string
	columns int
}

// where builds the WHERE clause for one paged collection search. When the term
// is selective, the clause constrains the rowid to the index's candidates and
// re-checks them against the LIKE predicate; otherwise it is the plain LIKE
// scan. The re-check is not optional: FTS5's trigram tokenizer skips NUL bytes
// while LIKE stops at them, so an index-only query returns rows the scan would
// not. The third return reports whether any row can match (false means the
// index proved the result empty, and the caller can skip the query).
func (t searchTable) where(database *sql.DB, ftsEnabled bool, term, like string) (string, []any, bool, error) {
	if ftsEnabled {
		if match, searchable := ftsQueryTerm(term); searchable {
			rowids, broad, err := ftsCandidates(database, t.index, match, maxFTSPageMatches)
			if err != nil {
				return "", nil, false, err
			}
			if !broad {
				if len(rowids) == 0 {
					return "", nil, false, nil
				}
				placeholders := strings.TrimSuffix(strings.Repeat("?,", len(rowids)), ",")
				args := make([]any, 0, len(rowids)+t.columns)
				for _, rowid := range rowids {
					args = append(args, rowid)
				}
				for range t.columns {
					args = append(args, like)
				}
				return "WHERE " + t.rowid + " IN (" + placeholders + ") AND (" + t.filter + ")",
					args, true, nil
			}
		}
	}
	args := make([]any, t.columns)
	for i := range args {
		args[i] = like
	}
	return "WHERE " + t.filter, args, true, nil
}

// listMatching is the flow every collection's ListMatching read shares: a blank
// term pages the whole collection, a selective term the index proves has no
// candidates answers an empty page without a query, and any other term pages
// the read filtered by the collection's LIKE predicate (re-checked against the
// index candidates when the index is enabled). list is the repository's own
// parameterized page read, so each collection keeps its SELECT, order and
// decoding in one place while the routing lives here.
func listMatching[T any](database *sql.DB, ftsEnabled bool, term string, search searchTable, list func(string, []any, int, int) ([]*T, error), limit, offset int) ([]*T, error) {
	like, ok := likeContains(term)
	if !ok {
		return list("", nil, limit, offset)
	}
	where, args, matched, err := search.where(database, ftsEnabled, term, like)
	if err != nil {
		return nil, err
	}
	if !matched {
		return nil, nil
	}
	return list(where, args, limit, offset)
}

// ensureFTSTable creates the trigram index, its three maintenance triggers and
// backfills rows written before the index existed. Every statement is
// idempotent, so both the self-bootstrap path (a fresh API/desktop database
// never runs migrations) and the matching migration can call it on an existing
// database without rebuilding anything.
//
// The backfill is deliberately one atomic INSERT rather than a series of
// autocommit chunks. Phase 16 measured both on the 72k/207k legacy shapes: the
// chunked variant cut one statement's write-lock hold to a p95 of 0.1-0.2 s,
// but made the backfill 8-83% slower end to end, and a concurrent writer still
// waited seconds between chunks because SQLite's busy handler backs off past
// the sub-millisecond inter-chunk gaps. The measurements and the rejected
// designs are in docs/quality/phase16-fts-maintenance.md.
func ensureFTSTable(db *sql.DB, t ftsTable) error {
	columns := strings.Join(t.columns, ", ")
	newValues := make([]string, len(t.columns))
	selectValues := make([]string, len(t.columns))
	for i, column := range t.columns {
		newValues[i] = "lower(new." + column + ")"
		selectValues[i] = "lower(" + column + ")"
	}
	statements := []string{
		fmt.Sprintf(`CREATE VIRTUAL TABLE IF NOT EXISTS %s USING fts5(
			%s,
			tokenize = 'trigram case_sensitive 1 remove_diacritics 0'
		)`, t.name(), columns),
		fmt.Sprintf(`CREATE TRIGGER IF NOT EXISTS %s_ai AFTER INSERT ON %s BEGIN
			INSERT INTO %s (rowid, %s)
			VALUES (new.rowid, %s);
		END`, t.name(), t.base, t.name(), columns, strings.Join(newValues, ", ")),
		fmt.Sprintf(`CREATE TRIGGER IF NOT EXISTS %s_ad AFTER DELETE ON %s BEGIN
			DELETE FROM %s WHERE rowid = old.rowid;
		END`, t.name(), t.base, t.name()),
		fmt.Sprintf(`CREATE TRIGGER IF NOT EXISTS %s_au AFTER UPDATE ON %s BEGIN
			DELETE FROM %s WHERE rowid = old.rowid;
			INSERT INTO %s (rowid, %s)
			VALUES (new.rowid, %s);
		END`, t.name(), t.base, t.name(), t.name(), columns, strings.Join(newValues, ", ")),
		fmt.Sprintf(`INSERT INTO %s (rowid, %s)
			SELECT rowid, %s FROM %s
			WHERE rowid NOT IN (SELECT rowid FROM %s)`, t.name(), columns,
			strings.Join(selectValues, ", "), t.base, t.name()),
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			return fmt.Errorf("create %s search index: %w", t.base, err)
		}
	}
	return nil
}

// maxFTSPageMatches bounds how many matches the index may return before the
// search falls back to the LIKE scan. Below it, reading and sorting the match
// list is cheaper than scanning the table; above it, the sort dominates and the
// original scan is the better path.
const maxFTSPageMatches = 32

// ftsCandidates reads at most max+1 matching rowids from one search index. It
// returns the full list when the term is selective enough (broad=false), so the
// page query does not have to scan the index a second time; it returns
// broad=true as soon as the term exceeds max, and the caller falls back to LIKE.
func ftsCandidates(db *sql.DB, t ftsTable, match string, max int) ([]int64, bool, error) {
	rows, err := db.Query(
		`SELECT rowid FROM `+t.name()+` WHERE `+t.name()+` MATCH ? LIMIT ?`,
		match, max+1,
	)
	if err != nil {
		return nil, false, fmt.Errorf("probe %s search index: %w", t.base, err)
	}
	defer func() { _ = rows.Close() }()
	rowids := make([]int64, 0, max+1)
	for rows.Next() {
		var rowid int64
		if err := rows.Scan(&rowid); err != nil {
			return nil, false, fmt.Errorf("scan %s search index: %w", t.base, err)
		}
		rowids = append(rowids, rowid)
		if len(rowids) > max {
			return nil, true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("probe %s search index: %w", t.base, err)
	}
	return rowids, false, nil
}

// ftsQueryTerm reports whether term can use a trigram index and returns the
// FTS5 phrase to match. Terms shorter than three runes, invalid UTF-8, NULs and
// the empty term fall back to LIKE: trigram cannot index a shorter substring,
// and the fallback keeps those edge cases byte-for-byte identical.
func ftsQueryTerm(term string) (string, bool) {
	term = strings.TrimSpace(term)
	if term == "" || !utf8.ValidString(term) || strings.ContainsRune(term, 0) {
		return "", false
	}
	if utf8.RuneCountInString(term) < 3 {
		return "", false
	}
	term = strings.ToLower(term)
	return `"` + strings.ReplaceAll(term, `"`, `""`) + `"`, true
}
