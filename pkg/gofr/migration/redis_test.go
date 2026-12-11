package migration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	goRedis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/container"
)

var (
	errRefreshFailed = errors.New("refresh failed")
	errRedis         = errors.New("redis error")
	errEval          = errors.New("eval error")
)

func TestRedis_Get(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	mockCmd := NewMockRedis(ctrl)
	mockCmd.EXPECT().Get(t.Context(), "test_key").Return(&goRedis.StringCmd{})

	r := redisDS{mockCmd}
	_, err := r.Get(t.Context(), "test_key").Result()

	require.NoError(t, err, "TEST Failed.\n")
}

func TestRedis_Set(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	mockCmd := NewMockRedis(ctrl)
	mockCmd.EXPECT().Set(t.Context(), "test_key", "test_value", time.Duration(0)).Return(&goRedis.StatusCmd{})

	r := redisDS{mockCmd}
	_, err := r.Set(t.Context(), "test_key", "test_value", 0).Result()

	require.NoError(t, err, "TEST Failed.\n")
}

func TestRedis_Del(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	mockCmd := NewMockRedis(ctrl)
	mockCmd.EXPECT().Del(t.Context(), "test_key").Return(&goRedis.IntCmd{})

	r := redisDS{mockCmd}
	_, err := r.Del(t.Context(), "test_key").Result()

	require.NoError(t, err, "TEST Failed.\n")
}

func TestRedis_Rename(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	mockCmd := NewMockRedis(ctrl)
	mockCmd.EXPECT().Rename(t.Context(), "test_key", "test_new_key").Return(&goRedis.StatusCmd{})

	r := redisDS{mockCmd}
	_, err := r.Rename(t.Context(), "test_key", "test_new_key").Result()

	require.NoError(t, err, "TEST Failed.\n")
}

func TestRedisMigrator_getAppliedMigrations(t *testing.T) {
	const rec = `{"method":"UP","startTime":"2024-01-01T00:00:00Z","duration":1000}`

	tests := []struct {
		desc         string
		mockedData   map[string]string
		redisErr     error
		callInner    bool
		innerApplied map[int64]struct{}
		innerErr     error
		expected     map[int64]struct{}
		expectErr    bool
		expectedErr  error
	}{
		{
			desc:         "unions redis versions with inner migrator versions",
			mockedData:   map[string]string{"1": rec, "3": rec, "4": rec},
			callInner:    true,
			innerApplied: map[int64]struct{}{2: {}},
			expected:     map[int64]struct{}{1: {}, 2: {}, 3: {}, 4: {}},
		},
		{
			desc:         "empty table returns only the inner set",
			mockedData:   map[string]string{},
			callInner:    true,
			innerApplied: map[int64]struct{}{5: {}},
			expected:     map[int64]struct{}{5: {}},
		},
		{
			desc:        "error from HGetAll",
			redisErr:    goRedis.ErrClosed,
			expectErr:   true,
			expectedErr: goRedis.ErrClosed,
		},
		{
			desc:       "unmarshal error",
			mockedData: map[string]string{"1": rec, "2": "invalid JSON data"},
			expectErr:  true,
		},
		{
			desc:        "inner migrator error",
			mockedData:  map[string]string{"1": rec},
			callInner:   true,
			innerErr:    errRedis,
			expectErr:   true,
			expectedErr: errRedis,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			c, mocks := container.NewMockContainer(t)
			mockMigrator := NewMockmigrator(ctrl)

			m := redisMigrator{Redis: mocks.Redis, migrator: mockMigrator}

			mocks.Redis.EXPECT().HGetAll(gomock.Any(), "gofr_migrations").Return(
				goRedis.NewMapStringStringResult(tc.mockedData, tc.redisErr))

			if tc.callInner {
				mockMigrator.EXPECT().getAppliedMigrations(gomock.Any()).Return(tc.innerApplied, tc.innerErr)
			}

			applied, err := m.getAppliedMigrations(c)

			if tc.expectErr {
				require.Error(t, err)
				assert.Nil(t, applied)

				if tc.expectedErr != nil {
					require.ErrorIs(t, err, tc.expectedErr)
				}

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tc.expected, applied)
		})
	}
}

func TestRedisMigrator_beginTransaction(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	c, mocks := container.NewMockContainer(t)
	mockMigrator := NewMockmigrator(ctrl)

	s, _ := miniredis.Run()
	defer s.Close()

	client := goRedis.NewClient(&goRedis.Options{Addr: s.Addr()})
	pipeliner := client.TxPipeline()

	m := redisMigrator{
		Redis:    client,
		migrator: mockMigrator,
	}

	mocks.Redis.EXPECT().TxPipeline().Return(pipeliner)
	mockMigrator.EXPECT().beginTransaction(gomock.Any()).Return(transactionData{}, nil)

	data, err := m.beginTransaction(c)
	require.NoError(t, err)

	assert.NotNil(t, data.RedisTx)
}

func TestRedisMigrator_StartRefreshSuccess(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	c, mocks := container.NewMockContainer(t)
	mockMigrator := NewMockmigrator(ctrl)
	m := redisMigrator{Redis: mocks.Redis, migrator: mockMigrator}

	ctx, cancel := context.WithCancel(t.Context())

	// The refresh happens every defaultRefresh interval (5 seconds)
	// We expect at least one call within our test window
	mocks.Redis.EXPECT().Eval(gomock.Any(), gomock.Any(), []string{lockKey}, "1", int(defaultLockTTL.Seconds())).
		Return(goRedis.NewCmdResult(int64(1), nil)).MinTimes(1).MaxTimes(2)

	go m.startRefresh(ctx, cancel, c, "1")

	// Wait enough time for at least one refresh cycle
	time.Sleep(defaultRefresh + 100*time.Millisecond)
	cancel()

	// Give goroutine time to exit gracefully
	time.Sleep(50 * time.Millisecond)

	select {
	case <-ctx.Done():
		// Check if it was canceled by us (success) or something else
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Errorf("Unexpected context error: %v", ctx.Err())
		}
	default:
		t.Error("Expected context to be done")
	}
}

func TestRedisMigrator_StartRefreshError(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	c, mocks := container.NewMockContainer(t)
	mockMigrator := NewMockmigrator(ctrl)
	m := redisMigrator{Redis: mocks.Redis, migrator: mockMigrator}

	ctx, cancel := context.WithCancel(t.Context())

	mocks.Redis.EXPECT().Eval(gomock.Any(), gomock.Any(), []string{lockKey}, "1", int(defaultLockTTL.Seconds())).
		Return(goRedis.NewCmdResult(int64(0), errRefreshFailed)).Times(1)

	go m.startRefresh(ctx, cancel, c, "1")

	select {
	case <-ctx.Done():
		// In this version, cancel() doesn't pass the error, but it does cancel the context.
		require.Error(t, ctx.Err())
	case <-time.After(defaultRefresh * 2):
		t.Error("Expected context to be canceled, but timed out")
	}
}

func TestRedisMigrator_StartRefreshLockLost(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	c, mocks := container.NewMockContainer(t)
	mockMigrator := NewMockmigrator(ctrl)
	m := redisMigrator{Redis: mocks.Redis, migrator: mockMigrator}

	ctx, cancel := context.WithCancel(t.Context())

	// Lock returns 0, indicating lock was lost
	mocks.Redis.EXPECT().Eval(gomock.Any(), gomock.Any(), []string{lockKey}, "1", int(defaultLockTTL.Seconds())).
		Return(goRedis.NewCmdResult(int64(0), nil)).Times(1)

	go m.startRefresh(ctx, cancel, c, "1")

	select {
	case <-ctx.Done():
		require.Error(t, ctx.Err())
	case <-time.After(defaultRefresh * 2):
		t.Error("Expected context to be canceled, but timed out")
	}
}

func TestRedisMigrator_Lock(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	c, mocks := container.NewMockContainer(t)
	mockMigrator := NewMockmigrator(ctrl)
	m := redisMigrator{Redis: mocks.Redis, migrator: mockMigrator}

	ctx, cancel := context.WithCancel(t.Context())

	// Test Success
	mocks.Redis.EXPECT().SetNX(gomock.Any(), lockKey, "owner-1", defaultLockTTL).Return(goRedis.NewBoolResult(true, nil))
	mockMigrator.EXPECT().lock(ctx, gomock.Any(), gomock.Any(), "owner-1").Return(nil)

	err := m.lock(ctx, cancel, c, "owner-1")

	require.NoError(t, err)

	// Test Error
	mocks.Redis.EXPECT().SetNX(gomock.Any(), lockKey, "owner-1", defaultLockTTL).Return(goRedis.NewBoolResult(false, errRedis))

	err = m.lock(ctx, cancel, c, "owner-1")
	assert.Equal(t, errLockAcquisitionFailed, err)
}

func TestRedisMigrator_Unlock(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	c, mocks := container.NewMockContainer(t)
	mockMigrator := NewMockmigrator(ctrl)
	m := redisMigrator{Redis: mocks.Redis, migrator: mockMigrator}

	mocks.Redis.EXPECT().Eval(gomock.Any(), gomock.Any(), []string{lockKey}, "owner-1").Return(goRedis.NewCmdResult(int64(1), nil))
	mockMigrator.EXPECT().unlock(gomock.Any(), "owner-1").Return(nil)

	err := m.unlock(c, "owner-1")
	assert.NoError(t, err)
}

// newRedisContainer returns a container whose Redis client points at the given miniredis.
func newRedisContainer(t *testing.T, s *miniredis.Miniredis) *container.Container {
	t.Helper()

	c := container.NewContainer(config.NewMockConfig(map[string]string{
		"REDIS_HOST": s.Host(),
		"REDIS_PORT": s.Port(),
	}))

	t.Cleanup(func() { _ = c.Close() })

	return c
}

func TestRedisMigrator_CommitMigration(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	s := miniredis.RunT(t)
	c := newRedisContainer(t, s)
	mockMigrator := NewMockmigrator(ctrl)

	m := redisMigrator{Redis: c.Redis, migrator: mockMigrator}

	data := transactionData{
		MigrationNumber: 1,
		StartTime:       time.Now().Add(-1 * time.Second),
		RedisTx:         c.Redis.TxPipeline(),
		UsedDatasources: map[string]bool{dsRedis: true},
	}

	mockMigrator.EXPECT().commitMigration(c, &data).Return(nil)

	err := m.commitMigration(c, &data)
	require.NoError(t, err)

	// Verify data was written to miniredis
	val := s.HGet("gofr_migrations", "1")
	assert.NotEmpty(t, val)
}

func TestRedisMigrator_CommitMigration_CommandFailsInsideExec_NotRecorded(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	s := miniredis.RunT(t)
	require.NoError(t, s.Set("counter", "abc"))

	c := newRedisContainer(t, s)
	mockLogger := container.NewMockLogger(ctrl)
	c.Logger = mockLogger

	// the inner migrator must not be asked to commit a migration that failed
	m := redisMigrator{Redis: c.Redis, migrator: NewMockmigrator(ctrl)}

	data := transactionData{
		MigrationNumber: 1,
		StartTime:       time.Now(),
		RedisTx:         c.Redis.TxPipeline(),
		UsedDatasources: map[string]bool{dsRedis: true},
	}

	data.RedisTx.Set(t.Context(), "feature:flag", "on", 0)
	data.RedisTx.Incr(t.Context(), "counter")

	mockLogger.EXPECT().Errorf("migration %v for Redis failed with err: %v", "1", gomock.Any())

	err := m.commitMigration(c, &data)

	require.ErrorContains(t, err, "not an integer")
	assert.Empty(t, s.HGet("gofr_migrations", "1"), "a failed migration must not be recorded")

	// control: Redis does not roll back, the command before the failing one was applied
	got, getErr := s.Get("feature:flag")
	require.NoError(t, getErr)
	assert.Equal(t, "on", got)

	// the failed migration is not skipped on the next start
	base := NewMockmigrator(ctrl)
	base.EXPECT().getAppliedMigrations(c).Return(map[int64]struct{}{}, nil)
	mockLogger.EXPECT().Debugf("Redis applied migrations fetched: %v", gomock.Any())

	applied, err := redisMigrator{Redis: c.Redis, migrator: base}.getAppliedMigrations(c)
	require.NoError(t, err)
	assert.NotContains(t, applied, int64(1))
}

func TestRedisMigrator_CommitMigration_ExecError(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	c, _ := container.NewMockContainer(t)
	mockMigrator := NewMockmigrator(ctrl)
	mockLogger := container.NewMockLogger(ctrl)
	c.Logger = mockLogger

	s, _ := miniredis.Run()
	defer s.Close()

	client := goRedis.NewClient(&goRedis.Options{Addr: s.Addr()})
	m := redisMigrator{Redis: client, migrator: mockMigrator}

	data := transactionData{
		MigrationNumber: 1,
		StartTime:       time.Now(),
		RedisTx:         client.TxPipeline(),
		UsedDatasources: map[string]bool{dsRedis: true},
	}

	// Queue one of the migration's own commands: an empty pipeline never reaches the server,
	// so EXEC must have work to do for the closed miniredis below to make it fail.
	data.RedisTx.Set(context.Background(), "key", "value", 0)

	// We close the miniredis to simulate an execution error
	s.Close()
	mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	err := m.commitMigration(c, &data)
	assert.Error(t, err)
}

func TestRedisMigrator_Rollback(t *testing.T) {
	tests := []struct {
		desc   string
		result *goRedis.Cmd
	}{
		{desc: "lock owned by this process is released", result: goRedis.NewCmdResult(int64(1), nil)},
		{desc: "lock held by another process is left alone", result: goRedis.NewCmdResult(int64(0), nil)},
		{desc: "release error does not stop the exit", result: goRedis.NewCmdResult(nil, errEval)},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			c, mocks := container.NewMockContainer(t)
			mockMigrator := NewMockmigrator(ctrl)
			mockLogger := container.NewMockLogger(ctrl)
			c.Logger = mockLogger

			s, _ := miniredis.Run()
			defer s.Close()

			client := goRedis.NewClient(&goRedis.Options{Addr: s.Addr()})
			m := redisMigrator{Redis: client, migrator: mockMigrator}

			data := transactionData{
				MigrationNumber: 1,
				OwnerID:         "owner-1",
				RedisTx:         client.TxPipeline(),
			}

			// The lock is released before Fatalf, because Fatalf exits the process and skips any defer.
			gomock.InOrder(
				mocks.Redis.EXPECT().Eval(gomock.Any(), gomock.Any(), []string{lockKey}, "owner-1").Return(tc.result),
				mockMigrator.EXPECT().rollback(c, &data),
				mockLogger.EXPECT().Fatalf(gomock.Any(), gomock.Any()),
			)
			mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
			mockLogger.EXPECT().Errorf(gomock.Any()).AnyTimes()
			mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()

			m.rollback(c, &data)
		})
	}
}

func TestRedisMigrator_UnlockError(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	c, mocks := container.NewMockContainer(t)
	mockMigrator := NewMockmigrator(ctrl)
	mockLogger := container.NewMockLogger(ctrl)
	c.Logger = mockLogger

	m := redisMigrator{Redis: mocks.Redis, migrator: mockMigrator}

	testErr := errEval
	mocks.Redis.EXPECT().Eval(gomock.Any(), gomock.Any(), []string{lockKey}, "owner-1").Return(goRedis.NewCmdResult(nil, testErr))
	mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()
	mockMigrator.EXPECT().unlock(c, "owner-1").Return(nil).Times(1)

	err := m.unlock(c, "owner-1")
	assert.Equal(t, errLockReleaseFailed, err)
}

func TestRedisMigrator_Unlock_FailureStillReleasesNext(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	c, mocks := container.NewMockContainer(t)
	mockMigrator := NewMockmigrator(ctrl)
	m := redisMigrator{Redis: mocks.Redis, migrator: mockMigrator}

	mocks.Redis.EXPECT().Eval(gomock.Any(), gomock.Any(), []string{lockKey}, "owner-1").Return(goRedis.NewCmdResult(nil, errEval))
	// The old early return skipped this call, so the next datasource's lock was left to expire.
	mockMigrator.EXPECT().unlock(c, "owner-1").Return(nil).Times(1)

	err := m.unlock(c, "owner-1")

	require.ErrorIs(t, err, errLockReleaseFailed)
}

func TestRedisMigrator_Name(t *testing.T) {
	m := redisMigrator{}
	assert.Equal(t, "Redis", m.name())
}

func TestRedisMigrator_CommitMigration_SkipsWhenNotUsed(t *testing.T) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	c, _ := container.NewMockContainer(t)
	mockMigrator := NewMockmigrator(ctrl)

	s, _ := miniredis.Run()
	defer s.Close()

	client := goRedis.NewClient(&goRedis.Options{Addr: s.Addr()})
	m := redisMigrator{Redis: client, migrator: mockMigrator}

	pipeliner := client.TxPipeline()

	data := transactionData{
		MigrationNumber: 1,
		StartTime:       time.Now(),
		RedisTx:         pipeliner,
		UsedDatasources: map[string]bool{},
	}

	mockMigrator.EXPECT().commitMigration(c, &data).Return(nil)

	err := m.commitMigration(c, &data)
	require.NoError(t, err)

	val := s.HGet("gofr_migrations", "1")
	assert.Empty(t, val, "no migration record should be written when Redis was not used")
}

func TestRedisMigrator_Lock_ContextCanceledWhileRetrying(t *testing.T) {
	ctrl := gomock.NewController(t)

	c, mocks := container.NewMockContainer(t)
	mockLogger := container.NewMockLogger(ctrl)
	c.Logger = mockLogger
	m := redisMigrator{Redis: mocks.Redis, migrator: NewMockmigrator(ctrl)}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	mocks.Redis.EXPECT().SetNX(gomock.Any(), lockKey, "owner-1", defaultLockTTL).Return(goRedis.NewBoolResult(false, nil))
	// Cancel the context while the lock is being retried so the retry wait exits via ctx.Done.
	mockLogger.EXPECT().Debugf("Redis lock already held, retrying in %v... (attempt %d)", defaultRetry, 1).
		Do(func(string, ...any) { cancel() })

	err := m.lock(ctx, cancel, c, "owner-1")

	require.ErrorIs(t, err, context.Canceled)
}

func TestRedisMigrator_Unlock_NotOwned(t *testing.T) {
	tests := []struct {
		desc   string
		result any
	}{
		{desc: "lock already released", result: int64(0)},
		{desc: "unexpected result type", result: "OK"},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			c, mocks := container.NewMockContainer(t)
			mockLogger := container.NewMockLogger(ctrl)
			c.Logger = mockLogger
			mockMigrator := NewMockmigrator(ctrl)
			m := redisMigrator{Redis: mocks.Redis, migrator: mockMigrator}

			mocks.Redis.EXPECT().Eval(gomock.Any(), gomock.Any(), []string{lockKey}, "owner-1").
				Return(goRedis.NewCmdResult(tc.result, nil))
			mockLogger.EXPECT().Errorf("failed to release Redis lock: lock was already released or stolen")
			mockMigrator.EXPECT().unlock(c, "owner-1").Return(nil)

			err := m.unlock(c, "owner-1")

			assert.Equal(t, errLockReleaseFailed, err)
		})
	}
}

func TestRedisMigrator_CommitMigration_RecordErrors(t *testing.T) {
	tests := []struct {
		name      string
		startTime time.Time
		setup     func(s *miniredis.Miniredis)
		expErr    string
	}{
		{
			name:      "record that cannot be marshaled",
			startTime: time.Date(10000, time.January, 1, 0, 0, 0, 0, time.UTC),
			setup:     func(*miniredis.Miniredis) {},
			expErr:    "year outside of range",
		},
		{
			name:      "hset failure",
			startTime: time.Now(),
			// a string at the hash key makes HSET fail with WRONGTYPE
			setup:  func(s *miniredis.Miniredis) { _ = s.Set("gofr_migrations", "x") },
			expErr: "WRONGTYPE",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			s := miniredis.RunT(t)
			tc.setup(s)

			c := newRedisContainer(t, s)
			mockLogger := container.NewMockLogger(ctrl)
			c.Logger = mockLogger

			m := redisMigrator{Redis: c.Redis, migrator: NewMockmigrator(ctrl)}

			data := transactionData{
				MigrationNumber: 1,
				StartTime:       tc.startTime,
				RedisTx:         c.Redis.TxPipeline(),
				UsedDatasources: map[string]bool{dsRedis: true},
			}

			mockLogger.EXPECT().Errorf("migration %v for Redis failed with err: %v", "1", gomock.Any())

			err := m.commitMigration(c, &data)

			require.ErrorContains(t, err, tc.expErr)
			assert.Empty(t, s.HGet("gofr_migrations", "1"))
		})
	}
}
