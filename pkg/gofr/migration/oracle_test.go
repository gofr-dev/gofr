package migration

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

var (
	errOracleDuplicateKey = errors.New("unique constraint violated")
	errOracleSystemError  = errors.New("ORA-01017: invalid username/password")
	errOracleLockLost     = errors.New("ORA-20001: lock refresh failed: no rows updated")
	errOracleLockStolen   = errors.New("ORA-20002: lock release failed: lock was already released or stolen")
)

func oracleSetup(t *testing.T) (migrator, *container.MockOracleDB, *container.Container) {
	t.Helper()

	mockContainer, mocks := container.NewMockContainer(t)

	mockOracle := mocks.Oracle

	ds := Datasource{Oracle: mockOracle}

	oracleDB := oracleDS{Oracle: mockOracle}
	migrationWithOracle := oracleDB.apply(&ds)

	mockContainer.Oracle = mockOracle

	return migrationWithOracle, mockOracle, mockContainer
}

func Test_OracleCheckAndCreateMigrationTable(t *testing.T) {
	testCases := []struct {
		desc         string
		migTableErr  error
		lockTableErr error
		expectedErr  error
	}{
		{"no error", nil, nil, nil},
		{"migration table creation failed", sql.ErrConnDone, nil, sql.ErrConnDone},
		{"lock table creation failed", nil, sql.ErrConnDone, sql.ErrConnDone},
	}

	for i, tc := range testCases {
		mg, mockOracle, mockContainer := oracleSetup(t)

		mockOracle.EXPECT().Exec(gomock.Any(), checkAndCreateOracleMigrationTable).Return(tc.migTableErr)

		if tc.migTableErr == nil {
			mockOracle.EXPECT().Exec(gomock.Any(), checkAndCreateOracleMigrationLocksTable).Return(tc.lockTableErr)
		}

		err := mg.checkAndCreateMigrationTable(mockContainer)
		assert.Equal(t, tc.expectedErr, err, "TEST[%d]: %s failed", i, tc.desc)
	}
}

func Test_Oracle_getAppliedMigrations(t *testing.T) {
	testCases := []struct {
		desc         string
		rows         []map[string]any
		selectErr    error
		callInner    bool
		innerApplied map[int64]struct{}
		innerErr     error
		expected     map[int64]struct{}
		expErr       error
	}{
		{"unions oracle versions with inner versions",
			[]map[string]any{{"VERSION": int64(1)}, {"VERSION": float64(3)}, {"VERSION": "4"}}, nil, true,
			map[int64]struct{}{2: {}}, nil, map[int64]struct{}{1: {}, 2: {}, 3: {}, 4: {}}, nil},
		{"empty table returns only the inner set", nil, nil, true,
			map[int64]struct{}{5: {}}, nil, map[int64]struct{}{5: {}}, nil},
		{"connection failed", nil, sql.ErrConnDone, false, nil, nil, nil, sql.ErrConnDone},
		{"inner migrator error", []map[string]any{{"VERSION": int64(1)}}, nil, true, nil, errOracleSystemError,
			nil, errOracleSystemError},
	}

	for i, tc := range testCases {
		ctrl := gomock.NewController(t)
		mockContainer, mocks := container.NewMockContainer(t)
		mockMigrator := NewMockmigrator(ctrl)

		mockContainer.Oracle = mocks.Oracle

		mg := oracleMigrator{Oracle: mocks.Oracle, migrator: mockMigrator}

		mocks.Oracle.EXPECT().Select(gomock.Any(), gomock.Any(), getOracleGoFrMigrationVersions).
			DoAndReturn(func(_ context.Context, dest any, _ string, _ ...any) error {
				*dest.(*[]map[string]any) = tc.rows

				return tc.selectErr
			})

		if tc.callInner {
			mockMigrator.EXPECT().getAppliedMigrations(mockContainer).Return(tc.innerApplied, tc.innerErr)
		}

		resp, err := mg.getAppliedMigrations(mockContainer)

		if tc.expErr != nil {
			require.ErrorIs(t, err, tc.expErr, "TEST[%d]: %s failed", i, tc.desc)
			assert.Nil(t, resp, "TEST[%d]: %s failed", i, tc.desc)

			continue
		}

		require.NoError(t, err, "TEST[%d]: %s failed", i, tc.desc)
		assert.Equal(t, tc.expected, resp, "TEST[%d]: %s failed", i, tc.desc)
	}
}

func Test_OracleCommitMigration(t *testing.T) {
	mg, _, mockContainer := oracleSetup(t)
	ctrl := gomock.NewController(t)
	timeNow := time.Now()

	// Success case
	mockTxSuccess := container.NewMockOracleTx(ctrl)
	tdSuccess := transactionData{
		StartTime:       timeNow,
		MigrationNumber: 10,
		OracleTx:        mockTxSuccess,
		UsedDatasources: map[string]bool{dsOracle: true},
	}

	mockTxSuccess.EXPECT().
		ExecContext(gomock.Any(), insertOracleGoFrMigrationRow,
			tdSuccess.MigrationNumber, "UP", tdSuccess.StartTime, gomock.Any()).
		Return(nil)

	mockTxSuccess.EXPECT().Commit().Return(nil)

	err := mg.commitMigration(mockContainer, &tdSuccess)
	require.NoError(t, err, "Success case failed")

	// Error case
	mockTxError := container.NewMockOracleTx(ctrl)
	tdError := transactionData{
		StartTime:       timeNow,
		MigrationNumber: 10,
		OracleTx:        mockTxError,
		UsedDatasources: map[string]bool{dsOracle: true},
	}

	mockTxError.EXPECT().
		ExecContext(gomock.Any(), insertOracleGoFrMigrationRow,
			tdError.MigrationNumber, "UP", tdError.StartTime, gomock.Any()).
		Return(sql.ErrConnDone)

	mockTxError.EXPECT().Rollback().Return(nil).AnyTimes()

	err = mg.commitMigration(mockContainer, &tdError)
	assert.Equal(t, sql.ErrConnDone, err, "Error case failed")
}

func TestOracleMigration_RunMigrationSuccess(t *testing.T) {
	mockOracle, mockContainer := initializeOracleRunMocks(t)
	ctrl := gomock.NewController(t)

	mockTx := container.NewMockOracleTx(ctrl)

	migrationMap := map[int64]Migrate{
		1: {UP: func(d Datasource) error {
			return d.Oracle.Exec(context.Background(), "CREATE TABLE test (id INT)")
		}},
	}

	// 1. Create migration table
	mockOracle.EXPECT().Exec(gomock.Any(), checkAndCreateOracleMigrationTable).Return(nil)
	// 2. Create migration lock table
	mockOracle.EXPECT().Exec(gomock.Any(), checkAndCreateOracleMigrationLocksTable).Return(nil)

	// 3. Optimistic pre-check + re-fetch under lock: get applied migrations
	mockOracle.EXPECT().Select(gomock.Any(), gomock.Any(), getOracleGoFrMigrationVersions).
		DoAndReturn(func(_ context.Context, dest any, _ string, _ ...any) error {
			results := dest.(*[]map[string]any)
			*results = []map[string]any{}

			return nil
		}).Times(2)

	// 4. Acquire lock: clean up expired rows
	mockOracle.EXPECT().Exec(gomock.Any(), deleteExpiredOracleLocks, gomock.Any()).Return(nil)
	// 5. Acquire lock: insert lock row
	mockOracle.EXPECT().Exec(gomock.Any(), insertOracleLock, lockKey, gomock.Any(), gomock.Any()).Return(nil)

	// 6. Begin transaction
	mockOracle.EXPECT().Begin().Return(mockTx, nil)

	// 7. Execute migration via transaction wrapper
	mockTx.EXPECT().ExecContext(gomock.Any(), "CREATE TABLE test (id INT)").Return(nil)

	// 8. Insert migration record
	mockTx.EXPECT().ExecContext(gomock.Any(), insertOracleGoFrMigrationRow,
		int64(1), "UP", gomock.Any(), gomock.Any()).Return(nil)

	// 9. Commit transaction
	mockTx.EXPECT().Commit().Return(nil)

	// 10. Unlock: delete lock row
	mockOracle.EXPECT().Exec(gomock.Any(), deleteOracleLock, lockKey, gomock.Any()).Return(nil)

	Run(migrationMap, mockContainer)
}

func TestOracleMigration_FailCreateMigrationTable(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockContainer, mocks := container.NewMockContainer(t)
	mockOracle := mocks.Oracle
	mockContainer.Oracle = mockOracle

	ds := Datasource{Oracle: mockOracle}
	od := oracleDS{Oracle: mockOracle}
	mg := od.apply(&ds)

	mockOracle.EXPECT().Exec(gomock.Any(), checkAndCreateOracleMigrationTable).Return(sql.ErrConnDone)

	err := mg.checkAndCreateMigrationTable(mockContainer)
	assert.Equal(t, sql.ErrConnDone, err)
}

func TestOracleMigrator_Lock(t *testing.T) {
	t.Run("LockSuccess", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		t.Cleanup(ctrl.Finish)

		mockContainer, mocks := container.NewMockContainer(t)
		mockMigrator := NewMockmigrator(ctrl)
		m := oracleMigrator{Oracle: mocks.Oracle, migrator: mockMigrator}
		mockContainer.Oracle = mocks.Oracle

		ctx, cancel := context.WithCancel(t.Context())

		// Cleanup expired locks
		mocks.Oracle.EXPECT().Exec(gomock.Any(), deleteExpiredOracleLocks, gomock.Any()).Return(nil)
		// Insert lock succeeds
		mocks.Oracle.EXPECT().Exec(gomock.Any(), insertOracleLock, lockKey, "owner-1", gomock.Any()).Return(nil)
		// Chain to inner migrator
		mockMigrator.EXPECT().lock(ctx, gomock.Any(), mockContainer, "owner-1").Return(nil)

		err := m.lock(ctx, cancel, mockContainer, "owner-1")
		require.NoError(t, err)
	})

	t.Run("LockRetryThenSuccess", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		t.Cleanup(ctrl.Finish)

		mockContainer, mocks := container.NewMockContainer(t)
		mockMigrator := NewMockmigrator(ctrl)
		m := oracleMigrator{Oracle: mocks.Oracle, migrator: mockMigrator}
		mockContainer.Oracle = mocks.Oracle

		ctx, cancel := context.WithCancel(t.Context())

		// First attempt: cleanup OK, insert fails with duplicate key
		mocks.Oracle.EXPECT().Exec(gomock.Any(), deleteExpiredOracleLocks, gomock.Any()).Return(nil)
		mocks.Oracle.EXPECT().Exec(gomock.Any(), insertOracleLock, lockKey, "owner-1", gomock.Any()).
			Return(errOracleDuplicateKey)

		// Second attempt: cleanup OK, insert succeeds
		mocks.Oracle.EXPECT().Exec(gomock.Any(), deleteExpiredOracleLocks, gomock.Any()).Return(nil)
		mocks.Oracle.EXPECT().Exec(gomock.Any(), insertOracleLock, lockKey, "owner-1", gomock.Any()).Return(nil)
		mockMigrator.EXPECT().lock(ctx, gomock.Any(), mockContainer, "owner-1").Return(nil)

		err := m.lock(ctx, cancel, mockContainer, "owner-1")
		require.NoError(t, err)
	})

	t.Run("LockAcquireSystemError", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		t.Cleanup(ctrl.Finish)

		mockContainer, mocks := container.NewMockContainer(t)
		mockMigrator := NewMockmigrator(ctrl)
		m := oracleMigrator{Oracle: mocks.Oracle, migrator: mockMigrator}
		mockContainer.Oracle = mocks.Oracle

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		mocks.Oracle.EXPECT().Exec(gomock.Any(), deleteExpiredOracleLocks, gomock.Any()).Return(nil)
		mocks.Oracle.EXPECT().Exec(gomock.Any(), insertOracleLock, lockKey, "owner-1", gomock.Any()).
			Return(errOracleSystemError)

		err := m.lock(ctx, cancel, mockContainer, "owner-1")
		assert.Equal(t, errLockAcquisitionFailed, err)
	})

	t.Run("LockContextCancelledWhileRetrying", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		t.Cleanup(ctrl.Finish)

		mockContainer, mocks := container.NewMockContainer(t)
		mockMigrator := NewMockmigrator(ctrl)
		m := oracleMigrator{Oracle: mocks.Oracle, migrator: mockMigrator}
		mockContainer.Oracle = mocks.Oracle

		ctx, cancel := context.WithCancel(t.Context())

		// Lock is held; insert fails with duplicate key
		mocks.Oracle.EXPECT().Exec(gomock.Any(), deleteExpiredOracleLocks, gomock.Any()).Return(nil)
		mocks.Oracle.EXPECT().Exec(gomock.Any(), insertOracleLock, lockKey, "owner-1", gomock.Any()).
			Return(errOracleDuplicateKey)

		// Cancel the context while the lock is retrying
		go func() {
			time.Sleep(100 * time.Millisecond)
			cancel()
		}()

		err := m.lock(ctx, cancel, mockContainer, "owner-1")
		require.ErrorIs(t, err, context.Canceled)
	})
}

func TestOracleMigrator_Unlock(t *testing.T) {
	t.Run("UnlockSuccess", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		t.Cleanup(ctrl.Finish)

		mockContainer, mocks := container.NewMockContainer(t)
		mockMigrator := NewMockmigrator(ctrl)
		m := oracleMigrator{Oracle: mocks.Oracle, migrator: mockMigrator}
		mockContainer.Oracle = mocks.Oracle

		mocks.Oracle.EXPECT().Exec(gomock.Any(), deleteOracleLock, lockKey, "owner-1").Return(nil)
		mockMigrator.EXPECT().unlock(mockContainer, "owner-1").Return(nil)

		err := m.unlock(mockContainer, "owner-1")
		require.NoError(t, err)
	})

	t.Run("UnlockError", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		t.Cleanup(ctrl.Finish)

		mockContainer, mocks := container.NewMockContainer(t)
		mockMigrator := NewMockmigrator(ctrl)
		m := oracleMigrator{Oracle: mocks.Oracle, migrator: mockMigrator}
		mockContainer.Oracle = mocks.Oracle

		mocks.Oracle.EXPECT().Exec(gomock.Any(), deleteOracleLock, lockKey, "owner-1").
			Return(sql.ErrConnDone)
		// The old early return skipped this call, so the next datasource's lock was left to expire.
		mockMigrator.EXPECT().unlock(mockContainer, "owner-1").Return(nil).Times(1)

		err := m.unlock(mockContainer, "owner-1")
		assert.Equal(t, errLockReleaseFailed, err)
	})

	t.Run("UnlockLockStolen", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		t.Cleanup(ctrl.Finish)

		mockContainer, mocks := container.NewMockContainer(t)
		mockMigrator := NewMockmigrator(ctrl)
		m := oracleMigrator{Oracle: mocks.Oracle, migrator: mockMigrator}
		mockContainer.Oracle = mocks.Oracle

		// PL/SQL raises error when 0 rows deleted (lock was stolen)
		mocks.Oracle.EXPECT().Exec(gomock.Any(), deleteOracleLock, lockKey, "owner-1").
			Return(errOracleLockStolen)
		mockMigrator.EXPECT().unlock(mockContainer, "owner-1").Return(nil)

		err := m.unlock(mockContainer, "owner-1")
		assert.Equal(t, errLockReleaseFailed, err)
	})
}

func TestOracleMigrator_StartRefresh(t *testing.T) {
	t.Run("RefreshSuccess", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		t.Cleanup(ctrl.Finish)

		mockContainer, mocks := container.NewMockContainer(t)
		mockMigrator := NewMockmigrator(ctrl)
		m := oracleMigrator{Oracle: mocks.Oracle, migrator: mockMigrator}
		mockContainer.Oracle = mocks.Oracle

		ctx, cancel := context.WithCancel(t.Context())

		// Expect at least one refresh tick within the test window
		mocks.Oracle.EXPECT().
			Exec(gomock.Any(), updateOracleLock, gomock.Any(), lockKey, "owner-1").
			Return(nil).MinTimes(1)

		go m.startRefresh(ctx, cancel, mockContainer, "owner-1")

		time.Sleep(defaultRefresh + 100*time.Millisecond)
		cancel()

		// Allow the goroutine to exit
		time.Sleep(50 * time.Millisecond)

		select {
		case <-ctx.Done():
			require.ErrorIs(t, ctx.Err(), context.Canceled)
		default:
			t.Error("expected context to be done after cancel")
		}
	})

	t.Run("RefreshError", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		t.Cleanup(ctrl.Finish)

		mockContainer, mocks := container.NewMockContainer(t)
		mockMigrator := NewMockmigrator(ctrl)
		m := oracleMigrator{Oracle: mocks.Oracle, migrator: mockMigrator}
		mockContainer.Oracle = mocks.Oracle

		ctx, cancel := context.WithCancel(t.Context())

		mocks.Oracle.EXPECT().
			Exec(gomock.Any(), updateOracleLock, gomock.Any(), lockKey, "owner-1").
			Return(sql.ErrConnDone).Times(1)

		go m.startRefresh(ctx, cancel, mockContainer, "owner-1")

		select {
		case <-ctx.Done():
			require.Error(t, ctx.Err())
		case <-time.After(defaultRefresh * 2):
			t.Error("expected context to be canceled after refresh error, but timed out")
		}
	})

	t.Run("RefreshLockLost", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		t.Cleanup(ctrl.Finish)

		mockContainer, mocks := container.NewMockContainer(t)
		mockMigrator := NewMockmigrator(ctrl)
		m := oracleMigrator{Oracle: mocks.Oracle, migrator: mockMigrator}
		mockContainer.Oracle = mocks.Oracle

		ctx, cancel := context.WithCancel(t.Context())

		// PL/SQL raises error when 0 rows updated (lock was stolen)
		mocks.Oracle.EXPECT().
			Exec(gomock.Any(), updateOracleLock, gomock.Any(), lockKey, "owner-1").
			Return(errOracleLockLost).Times(1)

		go m.startRefresh(ctx, cancel, mockContainer, "owner-1")

		select {
		case <-ctx.Done():
			require.Error(t, ctx.Err())
		case <-time.After(defaultRefresh * 2):
			t.Error("expected context to be canceled after lock loss, but timed out")
		}
	})
}

func TestOracleMigrator_Name(t *testing.T) {
	m := oracleMigrator{}
	assert.Equal(t, "Oracle", m.name())
}

func TestOracleMigrator_LockWithCleanupError(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	mockContainer, mocks := container.NewMockContainer(t)
	mockMigrator := NewMockmigrator(ctrl)
	m := oracleMigrator{Oracle: mocks.Oracle, migrator: mockMigrator}
	mockContainer.Oracle = mocks.Oracle

	ctx, cancel := context.WithCancel(t.Context())

	// Cleanup fails but should not block lock acquisition
	mocks.Oracle.EXPECT().Exec(gomock.Any(), deleteExpiredOracleLocks, gomock.Any()).Return(sql.ErrConnDone)
	// Insert succeeds
	mocks.Oracle.EXPECT().Exec(gomock.Any(), insertOracleLock, lockKey, "owner-1", gomock.Any()).Return(nil)
	mockMigrator.EXPECT().lock(ctx, gomock.Any(), mockContainer, "owner-1").Return(nil)

	err := m.lock(ctx, cancel, mockContainer, "owner-1")
	require.NoError(t, err)
}

func TestOracleMigrator_Rollback(t *testing.T) {
	t.Run("NilTransaction", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		t.Cleanup(ctrl.Finish)

		mockContainer, _ := container.NewMockContainer(t)
		mockMigrator := NewMockmigrator(ctrl)
		m := oracleMigrator{migrator: mockMigrator}

		data := transactionData{MigrationNumber: 1}

		mockMigrator.EXPECT().rollback(mockContainer, &data)

		m.rollback(mockContainer, &data)
	})

	t.Run("RollbackSuccessReleasesLock", func(t *testing.T) {
		tests := []struct {
			desc    string
			execErr error
		}{
			{desc: "lock owned by this process is released"},
			{desc: "release error does not stop the exit", execErr: errDB},
		}

		for _, tc := range tests {
			t.Run(tc.desc, func(t *testing.T) {
				ctrl := gomock.NewController(t)
				t.Cleanup(ctrl.Finish)

				mockContainer, mocks := container.NewMockContainer(t)
				mockLogger := container.NewMockLogger(ctrl)
				mockContainer.Logger = mockLogger
				mockMigrator := NewMockmigrator(ctrl)
				mockTx := container.NewMockOracleTx(ctrl)
				m := oracleMigrator{Oracle: mocks.Oracle, migrator: mockMigrator}
				mockContainer.Oracle = mocks.Oracle

				data := transactionData{MigrationNumber: 1, OracleTx: mockTx, OwnerID: "owner-1"}

				mockTx.EXPECT().Rollback().Return(nil)
				exec := mocks.Oracle.EXPECT().Exec(gomock.Any(), deleteOracleLock, lockKey, "owner-1")
				if tc.execErr != nil {
					exec.Return(tc.execErr)
					mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()
				} else {
					exec.Return(nil)
				}

				// Fatalf exits the process and skips defers, so the lock must be released before it runs.
				gomock.InOrder(
					exec,
					mockMigrator.EXPECT().rollback(mockContainer, &data),
					mockLogger.EXPECT().Fatalf(gomock.Any()),
				)
				mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()

				assert.NotPanics(t, func() {
					m.rollback(mockContainer, &data)
				})
			})
		}
	})

	t.Run("RollbackErrorReleasesLock", func(t *testing.T) {
		tests := []struct {
			desc    string
			execErr error
		}{
			{desc: "lock owned by this process is released"},
			{desc: "release error does not stop the exit", execErr: errDB},
		}

		for _, tc := range tests {
			t.Run(tc.desc, func(t *testing.T) {
				ctrl := gomock.NewController(t)
				t.Cleanup(ctrl.Finish)

				mockContainer, mocks := container.NewMockContainer(t)
				mockLogger := container.NewMockLogger(ctrl)
				mockContainer.Logger = mockLogger
				mockMigrator := NewMockmigrator(ctrl)
				mockTx := container.NewMockOracleTx(ctrl)
				m := oracleMigrator{Oracle: mocks.Oracle, migrator: mockMigrator}
				mockContainer.Oracle = mocks.Oracle

				data := transactionData{MigrationNumber: 1, OracleTx: mockTx, OwnerID: "owner-1"}

				mockTx.EXPECT().Rollback().Return(sql.ErrConnDone)
				exec := mocks.Oracle.EXPECT().Exec(gomock.Any(), deleteOracleLock, lockKey, "owner-1")
				if tc.execErr != nil {
					exec.Return(tc.execErr)
					mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()
				} else {
					exec.Return(nil)
				}

				// Fatalf exits the process and skips defers, so the lock must be released before it runs.
				gomock.InOrder(
					exec,
					mockMigrator.EXPECT().rollback(mockContainer, &data),
					mockLogger.EXPECT().Fatalf(gomock.Any(), gomock.Any()),
				)
				mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()

				assert.NotPanics(t, func() {
					m.rollback(mockContainer, &data)
				})
			})
		}
	})
}

func TestOracleMigrator_ConvertToInt64(t *testing.T) {
	m := oracleMigrator{}

	tests := []struct {
		desc     string
		value    any
		expected int64
	}{
		{"float64", float64(42.7), 42},
		{"int64", int64(99), 99},
		{"int", int(7), 7},
		{"parseable string", "123", 123},
		{"negative string", "-5", -5},
		{"unparsable string", "not-a-number", 0},
		{"empty string", "", 0},
		{"nil (becomes <nil>)", nil, 0},
	}

	for i, tc := range tests {
		result := m.convertToInt64(tc.value)
		assert.Equal(t, tc.expected, result, "TEST[%d]: %s", i, tc.desc)
	}
}

func TestOracleMigrator_ParseStringValue(t *testing.T) {
	m := oracleMigrator{}

	tests := []struct {
		desc     string
		value    any
		expected int64
	}{
		{"valid integer string", "42", 42},
		{"empty string", "", 0},
		{"nil-representation", "<nil>", 0},
		{"nil value", nil, 0},
		{"invalid string", "not-a-number", 0},
		{"negative string", "-10", -10},
	}

	for i, tc := range tests {
		result := m.parseStringValue(tc.value)
		assert.Equal(t, tc.expected, result, "TEST[%d]: %s", i, tc.desc)
	}
}

func TestOracleTransactionWrapper_Select(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	mockTx := container.NewMockOracleTx(ctrl)
	wrapper := &oracleTransactionWrapper{tx: mockTx}

	t.Run("SelectSuccess", func(t *testing.T) {
		var dest []map[string]any

		mockTx.EXPECT().SelectContext(gomock.Any(), &dest, "SELECT 1", gomock.Any()).Return(nil)

		err := wrapper.Select(t.Context(), &dest, "SELECT 1")
		require.NoError(t, err)
	})

	t.Run("SelectError", func(t *testing.T) {
		var dest []map[string]any

		mockTx.EXPECT().SelectContext(gomock.Any(), &dest, "SELECT 1", gomock.Any()).Return(sql.ErrConnDone)

		err := wrapper.Select(t.Context(), &dest, "SELECT 1")
		assert.Equal(t, sql.ErrConnDone, err)
	})
}

func TestOracleTransactionWrapper_Begin(t *testing.T) {
	wrapper := &oracleTransactionWrapper{}

	tx, err := wrapper.Begin()
	assert.Nil(t, tx)
	assert.Equal(t, errNestedTransactionNotSupported, err)
}

func initializeOracleRunMocks(t *testing.T) (*container.MockOracleDB, *container.Container) {
	t.Helper()

	mockContainer, mocks := container.NewMockContainer(t)
	mockOracle := mocks.Oracle

	// Disable all other datasources by setting to nil.
	mockContainer.SQL = nil
	mockContainer.Redis = nil
	mockContainer.Mongo = nil
	mockContainer.Cassandra = nil
	mockContainer.PubSub = nil
	mockContainer.ArangoDB = nil
	mockContainer.SurrealDB = nil
	mockContainer.DGraph = nil
	mockContainer.Elasticsearch = nil
	mockContainer.OpenTSDB = nil
	mockContainer.ScyllaDB = nil
	mockContainer.Clickhouse = nil

	// Initialize Oracle mock and Logger.
	mockContainer.Oracle = mockOracle
	mockContainer.Logger = logging.NewMockLogger(logging.DEBUG)

	return mockOracle, mockContainer
}

func TestOracleMigrator_CommitMigration_SkipsWhenNotUsed(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	mockContainer, _ := container.NewMockContainer(t)
	mockMigrator := NewMockmigrator(ctrl)
	mockOracle := container.NewMockOracleDB(ctrl)

	m := oracleMigrator{Oracle: mockOracle, migrator: mockMigrator}

	mockTx := container.NewMockOracleTx(ctrl)

	data := transactionData{
		MigrationNumber: 1,
		StartTime:       time.Now().UTC(),
		OracleTx:        mockTx,
		UsedDatasources: map[string]bool{},
	}

	// Should NOT expect ExecContext for INSERT.
	// Should expect Commit (empty transaction).
	mockTx.EXPECT().Commit().Return(nil)
	mockMigrator.EXPECT().commitMigration(mockContainer, &data).Return(nil)

	err := m.commitMigration(mockContainer, &data)
	assert.NoError(t, err)
}

func TestOracleMigrator_CommitMigration_Failures(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(ctrl *gomock.Controller, lg *container.MockLogger) container.OracleTx
		expErr error
	}{
		{
			name: "nil transaction is rejected",
			setup: func(_ *gomock.Controller, lg *container.MockLogger) container.OracleTx {
				lg.EXPECT().Error("invalid Oracle transaction")

				return nil
			},
			expErr: errInvalidOracleTransaction,
		},
		{
			name: "commit failure is returned without recording the migration",
			setup: func(ctrl *gomock.Controller, lg *container.MockLogger) container.OracleTx {
				tx := container.NewMockOracleTx(ctrl)
				tx.EXPECT().Commit().Return(sql.ErrConnDone)
				lg.EXPECT().Errorf("failed to commit Oracle transaction: %v", sql.ErrConnDone)

				return tx
			},
			expErr: sql.ErrConnDone,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockContainer, _ := container.NewMockContainer(t)
			mockLogger := container.NewMockLogger(ctrl)
			mockContainer.Logger = mockLogger
			m := oracleMigrator{migrator: NewMockmigrator(ctrl)}

			data := transactionData{
				MigrationNumber: 1,
				StartTime:       time.Now().UTC(),
				OracleTx:        tc.setup(ctrl, mockLogger),
				UsedDatasources: map[string]bool{},
			}

			err := m.commitMigration(mockContainer, &data)

			require.ErrorIs(t, err, tc.expErr)
		})
	}
}

func TestOracleMigration_BeginError_DoesNotRunUP(t *testing.T) {
	mockOracle, mockContainer := initializeOracleRunMocks(t)

	var ran int

	migrationMap := map[int64]Migrate{
		1: {UP: func(Datasource) error { ran++; return nil }},
	}

	mockOracle.EXPECT().Exec(gomock.Any(), checkAndCreateOracleMigrationTable).Return(nil)
	mockOracle.EXPECT().Exec(gomock.Any(), checkAndCreateOracleMigrationLocksTable).Return(nil)
	mockOracle.EXPECT().Select(gomock.Any(), gomock.Any(), getOracleGoFrMigrationVersions).
		DoAndReturn(func(_ context.Context, dest any, _ string, _ ...any) error {
			results := dest.(*[]map[string]any)
			*results = []map[string]any{}

			return nil
		}).Times(2)
	mockOracle.EXPECT().Exec(gomock.Any(), deleteExpiredOracleLocks, gomock.Any()).Return(nil)
	mockOracle.EXPECT().Exec(gomock.Any(), insertOracleLock, lockKey, gomock.Any(), gomock.Any()).Return(nil)
	mockOracle.EXPECT().Begin().Return(nil, errOracleSystemError)
	mockOracle.EXPECT().Exec(gomock.Any(), deleteOracleLock, lockKey, gomock.Any()).Return(nil)

	var panicked any

	logs := testutil.StdoutOutputForFunc(func() {
		mockContainer.Logger = logging.NewMockLogger(logging.DEBUG)

		panicked = runRecovering(func() { Run(migrationMap, mockContainer) })
	})

	assert.Nil(t, panicked)
	assert.Zero(t, ran, "UP must not run when the transaction cannot be begun")
	assert.Contains(t, logs, "aborted: could not begin transaction")
}

func TestOracleMigrator_BeginTransaction_Error(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockContainer, _ := container.NewMockContainer(t)
	mockLogger := container.NewMockLogger(ctrl)
	mockContainer.Logger = mockLogger
	mockOracle := container.NewMockOracleDB(ctrl)
	mockMigrator := NewMockmigrator(ctrl)
	m := oracleMigrator{Oracle: mockOracle, migrator: mockMigrator}

	mockOracle.EXPECT().Begin().Return(nil, errOracleSystemError)

	td, err := m.beginTransaction(mockContainer)

	require.ErrorIs(t, err, errOracleSystemError)
	assert.Equal(t, transactionData{}, td)
}

func TestOracleMigrator_BeginTransaction_InnerErrorRollsBackOracleTx(t *testing.T) {
	errInner := errInnerBegin

	tests := []struct {
		name        string
		rollbackErr error
	}{
		{name: "rollback succeeds"},
		{name: "rollback fails, original error is still returned", rollbackErr: errOracleSystemError},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockContainer, _ := container.NewMockContainer(t)
			mockLogger := container.NewMockLogger(ctrl)
			mockContainer.Logger = mockLogger
			mockOracle := container.NewMockOracleDB(ctrl)
			mockTx := container.NewMockOracleTx(ctrl)
			mockMigrator := NewMockmigrator(ctrl)
			m := oracleMigrator{Oracle: mockOracle, migrator: mockMigrator}

			mockOracle.EXPECT().Begin().Return(mockTx, nil)
			mockMigrator.EXPECT().beginTransaction(mockContainer).Return(transactionData{}, errInner)
			mockTx.EXPECT().Rollback().Return(tc.rollbackErr)

			if tc.rollbackErr != nil {
				mockLogger.EXPECT().Errorf("unable to rollback Oracle transaction: %v", tc.rollbackErr)
			}

			td, err := m.beginTransaction(mockContainer)

			require.ErrorIs(t, err, errInner)
			assert.Equal(t, transactionData{}, td)
		})
	}
}
