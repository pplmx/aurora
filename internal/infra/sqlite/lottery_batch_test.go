package sqlite

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pplmx/aurora/internal/domain/lottery"
)

// TestSaveBatchStoresAllRecords: one call persists every row, including the
// vrf-key upsert and the keyless delete branch, so a caller can count the whole
// accepted set as imported.
func TestSaveBatchStoresAllRecords(t *testing.T) {
	repo, cleanup := setupLotteryTestDB(t)
	defer cleanup()

	keyed := sampleLotteryRecord("batch-keyed", 1)
	keyless := sampleLotteryRecord("batch-keyless", 2)
	keyless.VRFPublicKey = ""

	require.NoError(t, repo.SaveBatch([]*lottery.LotteryRecord{keyed, keyless}))

	for _, want := range []*lottery.LotteryRecord{keyed, keyless} {
		stored, err := repo.GetByID(want.ID)
		require.NoError(t, err, "record %s must be stored", want.ID)
		assert.Equal(t, want.Seed, stored.Seed)
		assert.Equal(t, want.Winners, stored.Winners)
		assert.Equal(t, want.Timestamp, stored.Timestamp)
		assert.Equal(t, want.Verified, stored.Verified)
		assert.Equal(t, want.VRFPublicKey, stored.VRFPublicKey)
	}

	count, err := repo.Count()
	require.NoError(t, err)
	assert.Equal(t, 2, count)
}

// TestSaveBatchRollsBackOnWriteError: a failure inside the batch must leave no
// row behind, because the import path relies on the all-or-nothing contract to
// replay the document on the per-record path.
func TestSaveBatchRollsBackOnWriteError(t *testing.T) {
	repo, cleanup := setupLotteryTestDB(t)
	defer cleanup()

	_, err := repo.GetDB().Exec(`CREATE TRIGGER refuse_batch_boom
		BEFORE INSERT ON lottery_records
		WHEN NEW.id = 'batch-boom'
		BEGIN SELECT RAISE(ABORT, 'batch write refused'); END`)
	require.NoError(t, err)

	err = repo.SaveBatch([]*lottery.LotteryRecord{
		sampleLotteryRecord("batch-before-boom", 1),
		sampleLotteryRecord("batch-boom", 2),
	})
	require.Error(t, err)

	_, getErr := repo.GetByID("batch-before-boom")
	require.ErrorIs(t, getErr, lottery.ErrNotFound, "a failed batch must commit nothing")
	count, countErr := repo.Count()
	require.NoError(t, countErr)
	assert.Zero(t, count)
}

// TestSaveBatchUsesCallerTransaction: a repository scoped with WithTx writes
// through the caller's transaction instead of opening its own, so an import can
// join a larger transaction whose owner decides whether it commits.
func TestSaveBatchUsesCallerTransaction(t *testing.T) {
	repo, cleanup := setupLotteryTestDB(t)
	defer cleanup()

	committed := sampleLotteryRecord("batch-caller-committed", 1)
	require.NoError(t, repo.WithTransaction(func(tx *sql.Tx) error {
		return repo.WithTx(tx).(*LotteryRepository).SaveBatch([]*lottery.LotteryRecord{committed})
	}))
	stored, err := repo.GetByID(committed.ID)
	require.NoError(t, err)
	assert.Equal(t, committed.Seed, stored.Seed)

	rolledBack := sampleLotteryRecord("batch-caller-rolled-back", 2)
	errRollback := errors.New("caller rolled back")
	err = repo.WithTransaction(func(tx *sql.Tx) error {
		if saveErr := repo.WithTx(tx).(*LotteryRepository).SaveBatch([]*lottery.LotteryRecord{rolledBack}); saveErr != nil {
			return saveErr
		}
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
	_, getErr := repo.GetByID(rolledBack.ID)
	require.ErrorIs(t, getErr, lottery.ErrNotFound, "the caller's rollback must undo the batch")
}
