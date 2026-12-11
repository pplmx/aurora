package sqlite

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// openListMatchingDB opens a throwaway database for the routing test. Only the
// index probe needs a real connection; the empty-term and scan-fallback cases
// deliberately pass nil so an accidental query would panic instead of passing.
func openListMatchingDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", DSN(filepath.Join(t.TempDir(), "list_matching.db")))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// helperRow stands in for a repository row so the helper's generic parameter
// is inferred the same way the six real call sites infer it.
type helperRow struct{ id string }

// TestListMatchingRoutes pins the four branches of the helper the six
// ListMatching reads now share. The repositories' end-to-end tests cover each
// collection's results, but they cannot see the routing: a term the index
// proves absent and a term the scan finds nothing both return an empty page, so
// only calling the helper directly can show that the no-query branch stayed a
// no-query branch. Losing it would keep every search correct and quietly start
// scanning the table for absent terms.
func TestListMatchingRoutes(t *testing.T) {
	// A term with columns: the LIKE fallback repeats the pattern once per column.
	search := searchTable{
		index:   ftsTable{base: "probe", columns: []string{"id", "name"}},
		filter:  `lower(id) LIKE ? ESCAPE '\' OR lower(name) LIKE ? ESCAPE '\'`,
		rowid:   "rowid",
		columns: 2,
	}

	t.Run("blank term pages the plain read", func(t *testing.T) {
		calls := 0
		list := func(where string, args []any, limit, offset int) ([]*helperRow, error) {
			calls++
			assert.Empty(t, where, "the plain read has no WHERE clause")
			assert.Nil(t, args)
			assert.Equal(t, 7, limit)
			assert.Equal(t, 3, offset)
			return []*helperRow{{id: "row"}}, nil
		}

		got, err := listMatching(nil, true, "  \t ", search, list, 7, 3)
		require.NoError(t, err)
		assert.Equal(t, []*helperRow{{id: "row"}}, got)
		assert.Equal(t, 1, calls)
	})

	t.Run("index-proven miss skips the read", func(t *testing.T) {
		db := openListMatchingDB(t)
		_, err := db.Exec(`CREATE VIRTUAL TABLE probe_fts USING fts5(
			id, name,
			tokenize = 'trigram case_sensitive 1 remove_diacritics 0'
		)`)
		require.NoError(t, err)

		calls := 0
		list := func(string, []any, int, int) ([]*helperRow, error) {
			calls++
			return []*helperRow{{id: "unexpected"}}, nil
		}

		got, err := listMatching(db, true, "needle", search, list, 0, 0)
		require.NoError(t, err)
		assert.Nil(t, got)
		assert.Zero(t, calls, "an index-proven miss must not run the paged read")
	})

	t.Run("index failure surfaces", func(t *testing.T) {
		db := openListMatchingDB(t) // no probe_fts table, so the probe fails

		calls := 0
		list := func(string, []any, int, int) ([]*helperRow, error) {
			calls++
			return []*helperRow{{id: "unexpected"}}, nil
		}

		got, err := listMatching(db, true, "needle", search, list, 0, 0)
		require.Error(t, err)
		assert.Nil(t, got)
		assert.Zero(t, calls, "a probe error must not fall back to the scan")
	})

	t.Run("scan fallback passes the predicate and paging", func(t *testing.T) {
		var gotWhere string
		var gotArgs []any
		var gotLimit, gotOffset int
		readErr := errors.New("paged read failed")
		list := func(where string, args []any, limit, offset int) ([]*helperRow, error) {
			gotWhere, gotArgs, gotLimit, gotOffset = where, args, limit, offset
			return nil, readErr
		}

		// nil with ftsEnabled=true proves the short term never reaches the index:
		// ftsQueryTerm falls back to the LIKE scan before the database is used.
		got, err := listMatching(nil, true, " Go ", search, list, 5, 2)
		require.ErrorIs(t, err, readErr)
		assert.Nil(t, got)
		assert.Equal(t, `WHERE lower(id) LIKE ? ESCAPE '\' OR lower(name) LIKE ? ESCAPE '\'`, gotWhere)
		assert.Equal(t, []any{"%go%", "%go%"}, gotArgs)
		assert.Equal(t, 5, gotLimit)
		assert.Equal(t, 2, gotOffset)
	})
}
