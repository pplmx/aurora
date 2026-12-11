package cmd

// R17 CLI coverage: `aurora token create` runs through the same production
// token wiring as the API server, so the new token.create event must be
// committed with the token and owner balance, with nothing parked in the
// outbox. The command's own output is unchanged, and `token history` keeps
// showing transfers only.

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCLITokenCreateCapturesAuditInOperationTransaction(t *testing.T) {
	withTempDir(t, func(t *testing.T) {
		tokenID, pub, _ := tokenFixture(t, "CLI Create Audit", "CCA", "1000")

		db := openCLIRawDB(t)
		require.Equal(t, 1, countCLIRows(t, db,
			`SELECT COUNT(*) FROM events WHERE event_type = 'token.create' AND agg_id = ?`, tokenID))
		require.Zero(t, countCLIRows(t, db, `SELECT COUNT(*) FROM pending_events`),
			"a captured create event must not leave an outbox row")

		var (
			module  string
			payload []byte
		)
		require.NoError(t, db.QueryRow(
			`SELECT module, payload FROM events WHERE event_type = 'token.create' AND agg_id = ?`, tokenID).
			Scan(&module, &payload))
		require.Equal(t, "token", module)

		var fields map[string]any
		require.NoError(t, json.Unmarshal(payload, &fields))
		require.Equal(t, "CLI Create Audit", fields["name"])
		require.Equal(t, "CCA", fields["symbol"])
		require.Equal(t, "1000", fields["total_supply"])
		require.Equal(t, pub, fields["owner"])
		require.Equal(t, float64(8), fields["decimals"])
		_, hasBlockHeight := fields["block_height"]
		require.False(t, hasBlockHeight, "a create appends no chain block")

		// token history remains the transfer-only reader, so a freshly created
		// token with no transfers reports an empty stream.
		out, err := runCmd(t, "token", "history", "--token", tokenID, "--limit", "10", "--json")
		require.NoError(t, err)
		require.JSONEq(t, "[]", out, "the create event must not appear in transfer history")

		// A duplicate create is rejected and writes no second event.
		_, err = runCmd(t, "token", "create", "--name", "Duplicate", "--symbol", tokenID, "--supply", "5000")
		require.Error(t, err)
		require.Equal(t, 1, countCLIRows(t, db,
			`SELECT COUNT(*) FROM events WHERE event_type = 'token.create' AND agg_id = ?`, tokenID),
			"a rejected duplicate create must not write a phantom event")
		require.Zero(t, countCLIRows(t, db, `SELECT COUNT(*) FROM pending_events`))
	})
}
