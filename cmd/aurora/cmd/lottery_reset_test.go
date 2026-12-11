package cmd

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLotteryResetThenCreateKeepsTheChainHandleUsable is the B048 regression:
// reset used to close the process-wide blockchain handle without resetting the
// sync.Once, so the next Init in the same process returned a closed *sql.DB.
// A real process runs one command and exits, but a composable flow (or a test)
// can reset and then create; that path must keep working.
func TestLotteryResetThenCreateKeepsTheChainHandleUsable(t *testing.T) {
	withTempDir(t, func(t *testing.T) {
		setTestLocale(t, "en")

		_, err := runCmd(t, "lottery", "create",
			"--participants", "Alice,Bob,Charlie", "--seed", "reset-seed", "--count", "2")
		require.NoError(t, err, "initial draw must work")

		_, err = runCmd(t, "lottery", "reset", "--confirm")
		require.NoError(t, err, "reset must succeed")

		// If reset closed the singleton, InitWithError now hands back a closed
		// handle and this create fails with "database is closed".
		_, err = runCmd(t, "lottery", "create",
			"--participants", "Alice,Bob,Charlie", "--seed", "after-reset", "--count", "2")
		require.NoError(t, err, "a create after reset must reuse a usable chain handle")

		out, err := runCmd(t, "blockchain", "verify", "--json")
		require.NoError(t, err, "the post-reset chain must verify")
		assert.Contains(t, out, `"valid": true`)
	})
}
