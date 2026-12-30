package migration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/alicebob/miniredis/v2"
	goRedis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

var (
	errRandomDB      = errors.New("random db error")
	errGenericCommit = errors.New("commit error")
)

func TestMigration_InvalidKeys(t *testing.T) {
	logs := testutil.StderrOutputForFunc(func() {
		c, _ := container.NewMockContainer(t)

		Run(map[int64]Migrate{
			1: {UP: nil},
		}, c)
	})

	assert.Contains(t, logs, "migration run failed! UP not defined for the following keys: [1]")
}

func TestMigration_NoDatasource(t *testing.T) {
	logs := testutil.StderrOutputForFunc(func() {
		c := container.NewContainer(nil)
		c.Logger = logging.NewLogger(logging.DEBUG)

		Run(map[int64]Migrate{
			1: {UP: func(d Datasource) error {
				_, err := d.SQL.Exec("CREATE table customer(id int not null);")
				if err != nil {
					return err
				}

				return nil
			}},
		}, c)
	})

	assert.Contains(t, logs, "no migrations are running")
}

func Test_getMigratorDBInitialisation(t *testing.T) {
	cntnr, _ := container.NewMockContainer(t)

	datasource, _, isInitialized := getMigrator(cntnr)

	assert.NotNil(t, datasource.SQL, "TEST Failed \nSQL not initialized, but should have been initialized")
	assert.NotNil(t, datasource.Redis, "TEST Failed \nRedis not initialized, but should have been initialized")
	assert.True(t, isInitialized, "TEST Failed \nNo datastores are Initialized")
}

func TestMigrationRunClickhouseSuccess(t *testing.T) {
	logs := testutil.StdoutOutputForFunc(func() {
		migrationMap := map[int64]Migrate{
			1: {UP: func(d Datasource) error {
				err := d.Clickhouse.Exec(t.Context(), "SELECT * FROM users")
				if err != nil {
					return err
				}

				d.Logger.Infof("Clickhouse Migration Ran Successfully")

				return nil
			}},
		}

		mockClickHouse, mockContainer := initializeClickHouseRunMocks(t)

		// Pre-check
		mockClickHouse.EXPECT().Exec(gomock.Any(), CheckAndCreateChMigrationTable).Return(nil)
		mockClickHouse.EXPECT().Select(gomock.Any(), gomock.Any(), getChGoFrMigrationVersions).Return(nil).Times(2)

		mockClickHouse.EXPECT().Exec(gomock.Any(), "SELECT * FROM users").Return(nil)
		mockClickHouse.EXPECT().Exec(gomock.Any(), insertChGoFrMigrationRow, int64(1),
			"UP", gomock.Any(), gomock.Any()).Return(nil)

		Run(migrationMap, mockContainer)
	})

	assert.Contains(t, logs, "Migration 1 ran successfully")
	assert.Contains(t, logs, "Clickhouse Migration Ran Successfully")
}

func TestMigrationRunClickhouseMigrationFailure(t *testing.T) {
	logs := testutil.StderrOutputForFunc(func() {
		mockClickHouse, mockContainer := initializeClickHouseRunMocks(t)

		migrationMap := map[int64]Migrate{
			1: {UP: func(d Datasource) error {
				err := d.Clickhouse.Exec(t.Context(), "SELECT * FROM users")
				if err != nil {
					return err
				}

				return nil
			}},
		}

		// Pre-check
		mockClickHouse.EXPECT().Exec(gomock.Any(), CheckAndCreateChMigrationTable).Return(nil)
		mockClickHouse.EXPECT().Select(gomock.Any(), gomock.Any(), getChGoFrMigrationVersions).Return(nil).Times(2)

		mockClickHouse.EXPECT().Exec(gomock.Any(), "SELECT * FROM users").Return(sql.ErrConnDone)

		Run(migrationMap, mockContainer)

		assert.True(t, mockClickHouse.ctrl.Satisfied())
	})

	assert.Contains(t, logs, "failed to run migration : [1], err: sql: connection is already closed")
}

func TestMigrationRunClickhouseMigrationFailureWhileCheckingTable(t *testing.T) {
	mockClickHouse, mockContainer := initializeClickHouseRunMocks(t)

	testutil.StderrOutputForFunc(func() {
		migrationMap := map[int64]Migrate{
			1: {UP: func(d Datasource) error {
				err := d.Clickhouse.Exec(t.Context(), "SELECT * FROM users")
				if err != nil {
					return err
				}

				return nil
			}},
		}

		// checkAndCreateMigrationTable is called first
		mockClickHouse.EXPECT().Exec(gomock.Any(), CheckAndCreateChMigrationTable).Return(sql.ErrConnDone)

		Run(migrationMap, mockContainer)
	})

	assert.True(t, mockClickHouse.ctrl.Satisfied())
}

func TestMigrationRunClickhouseCurrentMigrationEqualLastMigration(t *testing.T) {
	logs := testutil.StdoutOutputForFunc(func() {
		migrationMap := map[int64]Migrate{
			0: {UP: func(d Datasource) error {
				err := d.Clickhouse.Exec(t.Context(), "SELECT * FROM users")
				if err != nil {
					return err
				}

				return nil
			}},
		}

		mockClickHouse, mockContainer := initializeClickHouseRunMocks(t)

		mockClickHouse.EXPECT().Exec(gomock.Any(), CheckAndCreateChMigrationTable).Return(nil)
		mockClickHouse.EXPECT().Select(gomock.Any(), gomock.Any(), getChGoFrMigrationVersions).Return(nil)

		Run(migrationMap, mockContainer)
	})

	assert.Contains(t, logs, "no new migrations to run")
}

func TestMigrationRunClickhouseCommitError(t *testing.T) {
	logs := testutil.StderrOutputForFunc(func() {
		migrationMap := map[int64]Migrate{
			1: {UP: func(d Datasource) error {
				err := d.Clickhouse.Exec(t.Context(), "SELECT * FROM users")
				if err != nil {
					return err
				}

				return nil
			}},
		}

		mockClickHouse, mockContainer := initializeClickHouseRunMocks(t)

		// Pre-check
		mockClickHouse.EXPECT().Exec(gomock.Any(), CheckAndCreateChMigrationTable).Return(nil)
		mockClickHouse.EXPECT().Select(gomock.Any(), gomock.Any(), getChGoFrMigrationVersions).Return(nil).Times(2)

		mockClickHouse.EXPECT().Exec(gomock.Any(), "SELECT * FROM users").Return(nil)
		mockClickHouse.EXPECT().Exec(gomock.Any(), insertChGoFrMigrationRow, int64(1),
			"UP", gomock.Any(), gomock.Any()).Return(sql.ErrConnDone)

		Run(migrationMap, mockContainer)
	})

	assert.Contains(t, logs, "failed to commit migration, err: sql: connection is already closed")
}

func initializeClickHouseRunMocks(t *testing.T) (*MockClickhouse, *container.Container) {
	t.Helper()

	mockClickHouse := NewMockClickhouse(gomock.NewController(t))

	mockContainer, _ := container.NewMockContainer(t)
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
	mockContainer.Oracle = nil
	mockContainer.Logger = logging.NewMockLogger(logging.DEBUG)
	mockContainer.Clickhouse = mockClickHouse

	return mockClickHouse, mockContainer
}

func TestMigration_SQLLockError(t *testing.T) {
	mockContainer, mocks := container.NewMockContainer(t)

	// Disable other datasources
	mockContainer.Redis = nil
	mockContainer.Cassandra = nil
	mockContainer.Clickhouse = nil
	mockContainer.Mongo = nil
	mockContainer.ArangoDB = nil
	mockContainer.Elasticsearch = nil
	mockContainer.Oracle = nil
	mockContainer.PubSub = nil
	mockContainer.DGraph = nil
	mockContainer.SurrealDB = nil
	mockContainer.OpenTSDB = nil
	mockContainer.ScyllaDB = nil

	ctrl := gomock.NewController(t)
	mockLogger := container.NewMockLogger(ctrl)
	mockContainer.Logger = mockLogger

	migrationMap := map[int64]Migrate{
		1: {UP: func(_ Datasource) error { return nil }},
	}

	createMigrations := `CREATE TABLE IF NOT EXISTS gofr_migrations (
    version BIGINT not null ,
    method VARCHAR(4) not null ,
    start_time TIMESTAMP not null ,
    duration BIGINT,
    constraint primary_key primary key (version, method)
);`
	createLocks := `CREATE TABLE IF NOT EXISTS gofr_migration_locks (
    lock_key VARCHAR(64) PRIMARY KEY,
    owner_id VARCHAR(64) NOT NULL,
    expires_at TIMESTAMP NOT NULL
);`

	// 1. checkAndCreateMigrationTable
	mocks.SQL.ExpectExec(createMigrations).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectExec(createLocks).WillReturnResult(sqlmock.NewResult(0, 0))

	// 2. getAppliedMigrations
	mocks.SQL.ExpectQuery(getSQLGoFrMigrationVersions).WillReturnRows(sqlmock.NewRows([]string{"version"}))

	// 3. lock fails with non-duplicate error
	mocks.SQL.ExpectExec("DELETE FROM gofr_migration_locks WHERE expires_at < ?").
		WithArgs(sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectExec("INSERT INTO gofr_migration_locks (lock_key, owner_id, expires_at) VALUES (?, ?, ?)").
		WithArgs("gofr_migrations_lock", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnError(errRandomDB)

	// 4. unlock in defer
	mocks.SQL.ExpectExec("DELETE FROM gofr_migration_locks WHERE lock_key = ? AND owner_id = ?").
		WithArgs("gofr_migrations_lock", sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 0))

	// Expectations for logger
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Infof(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Fatalf(gomock.Any(), gomock.Any()).Times(1)

	Run(migrationMap, mockContainer)
}

func TestMigration_CommitFailure(t *testing.T) {
	mockContainer, mocks := container.NewMockContainer(t)

	// Disable other datasources
	mockContainer.Redis = nil
	mockContainer.Cassandra = nil
	mockContainer.Clickhouse = nil
	mockContainer.Mongo = nil
	mockContainer.ArangoDB = nil
	mockContainer.Elasticsearch = nil
	mockContainer.Oracle = nil
	mockContainer.PubSub = nil
	mockContainer.DGraph = nil
	mockContainer.SurrealDB = nil
	mockContainer.OpenTSDB = nil
	mockContainer.ScyllaDB = nil

	ctrl := gomock.NewController(t)
	mockLogger := container.NewMockLogger(ctrl)
	mockContainer.Logger = mockLogger

	migrationMap := map[int64]Migrate{
		1: {UP: func(_ Datasource) error { return nil }},
	}

	createMigrations := `CREATE TABLE IF NOT EXISTS gofr_migrations (
    version BIGINT not null ,
    method VARCHAR(4) not null ,
    start_time TIMESTAMP not null ,
    duration BIGINT,
    constraint primary_key primary key (version, method)
);`
	createLocks := `CREATE TABLE IF NOT EXISTS gofr_migration_locks (
    lock_key VARCHAR(64) PRIMARY KEY,
    owner_id VARCHAR(64) NOT NULL,
    expires_at TIMESTAMP NOT NULL
);`

	// 1. checkAndCreateMigrationTable
	mocks.SQL.ExpectExec(createMigrations).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectExec(createLocks).WillReturnResult(sqlmock.NewResult(0, 0))

	// 2. getAppliedMigrations
	mocks.SQL.ExpectQuery(getSQLGoFrMigrationVersions).WillReturnRows(sqlmock.NewRows([]string{"version"}))

	// 3. lock
	mocks.SQL.ExpectExec("DELETE FROM gofr_migration_locks WHERE expires_at < ?").
		WithArgs(sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectExec("INSERT INTO gofr_migration_locks (lock_key, owner_id, expires_at) VALUES (?, ?, ?)").
		WithArgs("gofr_migrations_lock", sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(1, 1))

	// 4. re-fetch getAppliedMigrations under lock
	mocks.SQL.ExpectQuery(getSQLGoFrMigrationVersions).WillReturnRows(sqlmock.NewRows([]string{"version"}))

	// 5. beginTransaction
	mocks.SQL.ExpectBegin()

	// 6. commitMigration fails
	testErr := errGenericCommit

	mocks.SQL.ExpectDialect().WillReturnString("mysql")
	mocks.SQL.ExpectExec("INSERT INTO gofr_migrations (version, method, start_time,duration) VALUES (?, ?, ?, ?);").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mocks.SQL.ExpectCommit().WillReturnError(testErr)

	// 7. rollback in runMigrations
	mocks.SQL.ExpectRollback()

	// 8. unlock in defer
	mocks.SQL.ExpectExec("DELETE FROM gofr_migration_locks WHERE lock_key = ? AND owner_id = ?").
		WithArgs("gofr_migrations_lock", sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(1, 1))

	// Expectations for logger
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Infof(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Fatalf(gomock.Any(), gomock.Any()).AnyTimes()

	Run(migrationMap, mockContainer)
}

func TestMigration_RaceCondition_SkipUnderLock(t *testing.T) {
	mockContainer, mocks := container.NewMockContainer(t)

	// Disable other datasources
	mockContainer.Redis = nil
	mockContainer.Cassandra = nil
	mockContainer.Clickhouse = nil
	mockContainer.Mongo = nil
	mockContainer.ArangoDB = nil
	mockContainer.Elasticsearch = nil
	mockContainer.Oracle = nil
	mockContainer.PubSub = nil
	mockContainer.DGraph = nil
	mockContainer.SurrealDB = nil
	mockContainer.OpenTSDB = nil
	mockContainer.ScyllaDB = nil

	ctrl := gomock.NewController(t)
	mockLogger := container.NewMockLogger(ctrl)
	mockContainer.Logger = mockLogger

	migrationMap := map[int64]Migrate{
		1: {UP: func(_ Datasource) error { return nil }},
	}

	createMigrations := `CREATE TABLE IF NOT EXISTS gofr_migrations (
    version BIGINT not null ,
    method VARCHAR(4) not null ,
    start_time TIMESTAMP not null ,
    duration BIGINT,
    constraint primary_key primary key (version, method)
);`
	createLocks := `CREATE TABLE IF NOT EXISTS gofr_migration_locks (
    lock_key VARCHAR(64) PRIMARY KEY,
    owner_id VARCHAR(64) NOT NULL,
    expires_at TIMESTAMP NOT NULL
);`

	// 1. checkAndCreateMigrationTable
	mocks.SQL.ExpectExec(createMigrations).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectExec(createLocks).WillReturnResult(sqlmock.NewResult(0, 0))

	// 2. pre-check getAppliedMigrations returns 0 (migration pending)
	mocks.SQL.ExpectQuery(getSQLGoFrMigrationVersions).
		WillReturnRows(sqlmock.NewRows([]string{"version"}))

	// 3. lock succeeds
	mocks.SQL.ExpectExec("DELETE FROM gofr_migration_locks WHERE expires_at < ?").
		WithArgs(sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectExec("INSERT INTO gofr_migration_locks (lock_key, owner_id, expires_at) VALUES (?, ?, ?)").
		WithArgs("gofr_migrations_lock", sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(1, 1))

	// 4. re-fetch getAppliedMigrations under lock returns 1 (another pod already ran it)
	mocks.SQL.ExpectQuery(getSQLGoFrMigrationVersions).
		WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow(1))

	// 5. unlock in defer (no migration was executed)
	mocks.SQL.ExpectExec("DELETE FROM gofr_migration_locks WHERE lock_key = ? AND owner_id = ?").
		WithArgs("gofr_migrations_lock", sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(1, 1))

	// Expectations for logger
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Infof(gomock.Any(), gomock.Any()).AnyTimes()
	// This is the key assertion: "no new migrations to run (verified under lock)" should be logged
	mockLogger.EXPECT().Info("no new migrations to run (verified under lock)").Times(1)

	Run(migrationMap, mockContainer)
}

func Test_RunMigrations_SkipAlreadyRun(t *testing.T) {
	mockContainer, mocks := container.NewMockContainer(t)

	// Disable other datasources
	mockContainer.Redis = nil
	mockContainer.Cassandra = nil
	mockContainer.Clickhouse = nil
	mockContainer.Mongo = nil
	mockContainer.ArangoDB = nil
	mockContainer.Elasticsearch = nil
	mockContainer.Oracle = nil
	mockContainer.PubSub = nil
	mockContainer.DGraph = nil
	mockContainer.SurrealDB = nil
	mockContainer.OpenTSDB = nil
	mockContainer.ScyllaDB = nil

	ctrl := gomock.NewController(t)
	mockLogger := container.NewMockLogger(ctrl)
	mockContainer.Logger = mockLogger

	migrationMap := map[int64]Migrate{
		1: {UP: func(_ Datasource) error { return nil }},
	}

	createMigrations := `CREATE TABLE IF NOT EXISTS gofr_migrations (
    version BIGINT not null ,
    method VARCHAR(4) not null ,
    start_time TIMESTAMP not null ,
    duration BIGINT,
    constraint primary_key primary key (version, method)
);`
	createLocks := `CREATE TABLE IF NOT EXISTS gofr_migration_locks (
    lock_key VARCHAR(64) PRIMARY KEY,
    owner_id VARCHAR(64) NOT NULL,
    expires_at TIMESTAMP NOT NULL
);`

	// 1. checkAndCreateMigrationTable
	mocks.SQL.ExpectExec(createMigrations).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectExec(createLocks).WillReturnResult(sqlmock.NewResult(0, 0))

	// 2. getAppliedMigrations returns 1
	mocks.SQL.ExpectQuery(getSQLGoFrMigrationVersions).WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow(1))

	// Expectations for logger
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Infof(gomock.Any(), gomock.Any()).AnyTimes()

	Run(migrationMap, mockContainer)
}

// TestEndToEnd_OnlySQLUsed_RedisNotRecorded tests the full migration run flow
// where a migration only uses SQL — Redis should NOT get a migration record.
func TestEndToEnd_OnlySQLUsed_RedisNotRecorded(t *testing.T) {
	mockContainer, mocks := container.NewMockContainer(t)

	// Disable all datasources except SQL and Redis
	mockContainer.Cassandra = nil
	mockContainer.Clickhouse = nil
	mockContainer.Mongo = nil
	mockContainer.ArangoDB = nil
	mockContainer.Elasticsearch = nil
	mockContainer.Oracle = nil
	mockContainer.PubSub = nil
	mockContainer.DGraph = nil
	mockContainer.SurrealDB = nil
	mockContainer.OpenTSDB = nil
	mockContainer.ScyllaDB = nil

	// Use a real miniredis for Redis transactions (needed by redisMigrator)
	s, _ := miniredis.Run()
	defer s.Close()

	realRedisClient := goRedis.NewClient(&goRedis.Options{Addr: s.Addr()})

	// Mock Redis is used for container (has HealthCheck), but real client for transactions
	mocks.Redis.EXPECT().HGetAll(gomock.Any(), "gofr_migrations").
		Return(goRedis.NewMapStringStringResult(map[string]string{}, nil)).Times(2)
	mocks.Redis.EXPECT().TxPipeline().Return(realRedisClient.TxPipeline())

	// Redis lock/unlock expectations
	mocks.Redis.EXPECT().SetNX(gomock.Any(), lockKey, gomock.Any(), defaultLockTTL).
		Return(goRedis.NewBoolResult(true, nil))
	mocks.Redis.EXPECT().Eval(gomock.Any(), gomock.Any(), []string{lockKey}, gomock.Any(), int(defaultLockTTL.Seconds())).
		Return(goRedis.NewCmdResult(int64(1), nil)).AnyTimes()
	mocks.Redis.EXPECT().Eval(gomock.Any(), gomock.Any(), []string{lockKey}, gomock.Any()).
		Return(goRedis.NewCmdResult(int64(1), nil))

	mockContainer.Logger = logging.NewMockLogger(logging.DEBUG)

	migrationMap := map[int64]Migrate{
		1: {UP: func(d Datasource) error {
			// Only use SQL, NOT Redis
			_, err := d.SQL.Exec("CREATE TABLE test (id INT)")
			return err
		}},
	}

	// 1. checkAndCreateMigrationTable
	mocks.SQL.ExpectExec(createSQLGoFrMigrationsTable).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectExec(createSQLGoFrMigrationLocksTable).WillReturnResult(sqlmock.NewResult(0, 0))

	// 2. getAppliedMigrations (pre-check)
	mocks.SQL.ExpectQuery(getSQLGoFrMigrationVersions).WillReturnRows(sqlmock.NewRows([]string{"version"}))

	// 3. lock (SQL side)
	mocks.SQL.ExpectDialect().WillReturnString("mysql")
	mocks.SQL.ExpectExec("DELETE FROM gofr_migration_locks WHERE expires_at < ?").
		WithArgs(sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectExec("INSERT INTO gofr_migration_locks (lock_key, owner_id, expires_at) VALUES (?, ?, ?)").
		WithArgs("gofr_migrations_lock", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))

	// 4. getAppliedMigrations under lock
	mocks.SQL.ExpectQuery(getSQLGoFrMigrationVersions).WillReturnRows(sqlmock.NewRows([]string{"version"}))

	// 5. beginTransaction
	mocks.SQL.ExpectBegin()

	// 6. The migration UP function calls SQL.Exec
	mocks.SQL.ExpectExec("CREATE TABLE test (id INT)").WillReturnResult(sqlmock.NewResult(0, 0))

	// 7. commitMigration — SQL was used so INSERT into gofr_migrations should happen
	mocks.SQL.ExpectDialect().WillReturnString("mysql")
	mocks.SQL.ExpectExec("INSERT INTO gofr_migrations (version, method, start_time,duration) VALUES (?, ?, ?, ?);").
		WithArgs(int64(1), "UP", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mocks.SQL.ExpectCommit()

	// 8. unlock (SQL side)
	mocks.SQL.ExpectDialect().WillReturnString("mysql")
	mocks.SQL.ExpectExec("DELETE FROM gofr_migration_locks WHERE lock_key = ? AND owner_id = ?").
		WithArgs("gofr_migrations_lock", sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(1, 1))

	Run(migrationMap, mockContainer)

	// Verify: Redis should NOT have a migration record since the migration only used SQL
	val := s.HGet("gofr_migrations", "1")
	assert.Empty(t, val, "Redis should NOT have migration record when migration only used SQL")

	// Verify all SQL expectations were met
	err := mocks.SQL.ExpectationsWereMet()
	assert.NoError(t, err, "all SQL expectations should be met")
}

// TestEndToEnd_ClickhouseOnly_MigrationUsesClickhouse tests the flow with only Clickhouse
// connected, where the migration uses Clickhouse — only Clickhouse should get a record.
func TestEndToEnd_ClickhouseOnly_MigrationUsesClickhouse(t *testing.T) {
	mockClickHouse := NewMockClickhouse(gomock.NewController(t))

	mockContainer, _ := container.NewMockContainer(t)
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
	mockContainer.Oracle = nil
	mockContainer.Logger = logging.NewMockLogger(logging.DEBUG)
	mockContainer.Clickhouse = mockClickHouse

	migrationMap := map[int64]Migrate{
		1: {UP: func(d Datasource) error {
			return d.Clickhouse.Exec(t.Context(), "CREATE TABLE metrics (id UInt64) ENGINE = MergeTree()")
		}},
	}

	// Pre-check
	mockClickHouse.EXPECT().Exec(gomock.Any(), CheckAndCreateChMigrationTable).Return(nil)
	mockClickHouse.EXPECT().Select(gomock.Any(), gomock.Any(), getChGoFrMigrationVersions).Return(nil).Times(2)

	// Migration UP
	mockClickHouse.EXPECT().Exec(gomock.Any(), "CREATE TABLE metrics (id UInt64) ENGINE = MergeTree()").Return(nil)

	// commitMigration: Clickhouse was used, so INSERT should happen
	mockClickHouse.EXPECT().Exec(gomock.Any(), insertChGoFrMigrationRow, int64(1),
		"UP", gomock.Any(), gomock.Any()).Return(nil)

	Run(migrationMap, mockContainer)
}

// TestEndToEnd_ClickhouseOnly_MigrationDoesNotUseClickhouse verifies that
// when a migration does NOT use the connected Clickhouse, no record is written.
func TestEndToEnd_ClickhouseOnly_MigrationDoesNotUseClickhouse(t *testing.T) {
	mockClickHouse := NewMockClickhouse(gomock.NewController(t))

	mockContainer, _ := container.NewMockContainer(t)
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
	mockContainer.Oracle = nil
	mockContainer.Logger = logging.NewMockLogger(logging.DEBUG)
	mockContainer.Clickhouse = mockClickHouse

	migrationMap := map[int64]Migrate{
		1: {UP: func(_ Datasource) error {
			// Does NOT use any datasource
			return nil
		}},
	}

	// Pre-check
	mockClickHouse.EXPECT().Exec(gomock.Any(), CheckAndCreateChMigrationTable).Return(nil)
	mockClickHouse.EXPECT().Select(gomock.Any(), gomock.Any(), getChGoFrMigrationVersions).Return(nil).Times(2)

	// commitMigration: Clickhouse was NOT used, so INSERT should NOT happen

	Run(migrationMap, mockContainer)

	assert.True(t, mockClickHouse.ctrl.Satisfied(), "no unexpected Clickhouse calls should have been made")
}

// TestEndToEnd_MultiDB_OnlySQLUsed verifies that when SQL+Clickhouse are connected
// but only SQL is used, only SQL gets the migration record.
func TestEndToEnd_MultiDB_OnlySQLUsed(t *testing.T) {
	mockClickHouse := NewMockClickhouse(gomock.NewController(t))

	mockContainer, mocks := container.NewMockContainer(t)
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
	mockContainer.Oracle = nil
	mockContainer.Logger = logging.NewMockLogger(logging.DEBUG)
	mockContainer.Clickhouse = mockClickHouse

	migrationMap := map[int64]Migrate{
		1: {UP: func(d Datasource) error {
			_, err := d.SQL.Exec("CREATE TABLE users (id INT)")
			return err
		}},
	}

	// checkAndCreateMigrationTable (SQL + Clickhouse)
	mocks.SQL.ExpectExec(createSQLGoFrMigrationsTable).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectExec(createSQLGoFrMigrationLocksTable).WillReturnResult(sqlmock.NewResult(0, 0))
	mockClickHouse.EXPECT().Exec(gomock.Any(), CheckAndCreateChMigrationTable).Return(nil)

	// getAppliedMigrations (pre-check) — both DBs queried
	mocks.SQL.ExpectQuery(getSQLGoFrMigrationVersions).WillReturnRows(sqlmock.NewRows([]string{"version"}))
	mockClickHouse.EXPECT().Select(gomock.Any(), gomock.Any(), getChGoFrMigrationVersions).Return(nil)

	// lock (SQL only — Clickhouse delegates to base)
	mocks.SQL.ExpectDialect().WillReturnString("mysql")
	mocks.SQL.ExpectExec("DELETE FROM gofr_migration_locks WHERE expires_at < ?").
		WithArgs(sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectExec("INSERT INTO gofr_migration_locks (lock_key, owner_id, expires_at) VALUES (?, ?, ?)").
		WithArgs("gofr_migrations_lock", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))

	// getAppliedMigrations (under lock)
	mocks.SQL.ExpectQuery(getSQLGoFrMigrationVersions).WillReturnRows(sqlmock.NewRows([]string{"version"}))
	mockClickHouse.EXPECT().Select(gomock.Any(), gomock.Any(), getChGoFrMigrationVersions).Return(nil)

	// beginTransaction
	mocks.SQL.ExpectBegin()

	// Migration UP — uses SQL only
	mocks.SQL.ExpectExec("CREATE TABLE users (id INT)").WillReturnResult(sqlmock.NewResult(0, 0))

	// commitMigration — SQL was used so INSERT happens, Clickhouse was NOT used so no INSERT
	mocks.SQL.ExpectDialect().WillReturnString("mysql")
	mocks.SQL.ExpectExec("INSERT INTO gofr_migrations (version, method, start_time,duration) VALUES (?, ?, ?, ?);").
		WithArgs(int64(1), "UP", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mocks.SQL.ExpectCommit()

	// unlock
	mocks.SQL.ExpectDialect().WillReturnString("mysql")
	mocks.SQL.ExpectExec("DELETE FROM gofr_migration_locks WHERE lock_key = ? AND owner_id = ?").
		WithArgs("gofr_migrations_lock", sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(1, 1))

	Run(migrationMap, mockContainer)

	err := mocks.SQL.ExpectationsWereMet()
	require.NoError(t, err)
	assert.True(t, mockClickHouse.ctrl.Satisfied(), "Clickhouse should not have received INSERT for migration record")
}

func Test_skippedMigrations(t *testing.T) {
	testCases := []struct {
		name     string
		keys     []int64
		applied  map[int64]struct{}
		expected []int64
	}{
		{"nothing applied", []int64{1, 2}, map[int64]struct{}{}, nil},
		{"all below the last applied were applied", []int64{1, 2, 3, 4}, map[int64]struct{}{1: {}, 2: {}, 3: {}}, nil},
		{"key merged after a higher one ran", []int64{20260101, 20260102}, map[int64]struct{}{20260102: {}}, []int64{20260101}},
		{"several gaps, new key above", []int64{1, 2, 3, 4, 5}, map[int64]struct{}{1: {}, 4: {}}, []int64{2, 3}},
		{"applied key no longer in the map", []int64{1, 3}, map[int64]struct{}{2: {}}, []int64{1}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, skippedMigrations(tc.keys, tc.applied))
		})
	}
}

// TestRun_SkippedMigrations covers the pre-check path: no key is above the last applied version.
func TestRun_SkippedMigrations(t *testing.T) {
	testCases := []struct {
		name      string
		applied   []int64
		keys      []int64
		expErrLog string
	}{
		{
			name:    "key below the last applied version that never ran is reported",
			applied: []int64{20260102},
			keys:    []int64{20260101, 20260102},
			expErrLog: "migrations [20260101] are below the last applied version 20260102 and have never run; " +
				"they will not run. Give them a key above 20260102.",
		},
		{
			name:    "nothing is reported when every key was applied",
			applied: []int64{1, 2},
			keys:    []int64{1, 2},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			mockContainer, mocks := newSQLOnlyMockContainer(t)

			ran := map[int64]bool{}
			migrationMap := map[int64]Migrate{}

			for _, k := range tc.keys {
				migrationMap[k] = Migrate{UP: func(Datasource) error { ran[k] = true; return nil }}
			}

			rows := sqlmock.NewRows([]string{"version"})
			for _, v := range tc.applied {
				rows.AddRow(v)
			}

			mocks.SQL.ExpectExec(createSQLGoFrMigrationsTable).WillReturnResult(sqlmock.NewResult(0, 0))
			mocks.SQL.ExpectExec(createSQLGoFrMigrationLocksTable).WillReturnResult(sqlmock.NewResult(0, 0))
			mocks.SQL.ExpectQuery(getSQLGoFrMigrationVersions).WillReturnRows(rows)

			logs := testutil.StderrOutputForFunc(func() {
				mockContainer.Logger = logging.NewMockLogger(logging.DEBUG)

				Run(migrationMap, mockContainer)
			})

			if tc.expErrLog == "" {
				assert.NotContains(t, logs, "have never run")
			} else {
				assert.Equal(t, 1, strings.Count(logs, tc.expErrLog), "logs: %s", logs)
			}

			assert.Empty(t, ran, "no migration should run")
			require.NoError(t, mocks.SQL.ExpectationsWereMet())
		})
	}
}

// Test_acquireLockAndRun_SkippedMigrations covers the under-lock path: a key above the last applied
// version runs, and a skipped key below it is reported exactly once and does not run.
func Test_acquireLockAndRun_SkippedMigrations(t *testing.T) {
	testCases := []struct {
		name      string
		applied   map[int64]struct{}
		keys      []int64
		expRun    []int64
		expErrLog string
	}{
		{
			name:      "skipped key is reported, new key runs",
			applied:   map[int64]struct{}{1: {}, 3: {}},
			keys:      []int64{1, 2, 3, 4},
			expRun:    []int64{4},
			expErrLog: "migrations [2] are below the last applied version 3 and have never run",
		},
		{
			name:    "nothing is reported when every key below the last applied version ran",
			applied: map[int64]struct{}{1: {}, 2: {}, 3: {}},
			keys:    []int64{1, 2, 3, 4},
			expRun:  []int64{4},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockMigrator := NewMockmigrator(ctrl)
			mockContainer, _ := container.NewMockContainer(t)

			var ran []int64

			migrationMap := map[int64]Migrate{}

			for _, k := range tc.keys {
				migrationMap[k] = Migrate{UP: func(Datasource) error { ran = append(ran, k); return nil }}
			}

			mockMigrator.EXPECT().lock(gomock.Any(), gomock.Any(), mockContainer, gomock.Any()).Return(nil)
			mockMigrator.EXPECT().getAppliedMigrations(mockContainer).Return(tc.applied, nil)
			mockMigrator.EXPECT().beginTransaction(mockContainer).Return(transactionData{}, nil).Times(len(tc.expRun))
			mockMigrator.EXPECT().commitMigration(mockContainer, gomock.Any()).Return(nil).Times(len(tc.expRun))
			mockMigrator.EXPECT().unlock(mockContainer, gomock.Any()).Return(nil)

			logs := testutil.StderrOutputForFunc(func() {
				mockContainer.Logger = logging.NewMockLogger(logging.DEBUG)

				acquireLockAndRun(mockContainer, mockMigrator, &Datasource{}, migrationMap, tc.keys)
			})

			if tc.expErrLog == "" {
				assert.NotContains(t, logs, "have never run")
			} else {
				assert.Equal(t, 1, strings.Count(logs, tc.expErrLog), "logs: %s", logs)
			}

			assert.Equal(t, tc.expRun, ran)
		})
	}
}

// newSQLOnlyMockContainer returns a mock container whose only datasource is SQL.
func newSQLOnlyMockContainer(t *testing.T) (*container.Container, *container.Mocks) {
	t.Helper()

	mockContainer, mocks := container.NewMockContainer(t)

	mockContainer.Redis = nil
	mockContainer.Cassandra = nil
	mockContainer.Clickhouse = nil
	mockContainer.Mongo = nil
	mockContainer.ArangoDB = nil
	mockContainer.Elasticsearch = nil
	mockContainer.Oracle = nil
	mockContainer.PubSub = nil
	mockContainer.DGraph = nil
	mockContainer.SurrealDB = nil
	mockContainer.OpenTSDB = nil
	mockContainer.ScyllaDB = nil

	return mockContainer, mocks
}

func TestRun_GetAppliedMigrationsError(t *testing.T) {
	mockContainer, mocks := newSQLOnlyMockContainer(t)

	ran := false
	migrationMap := map[int64]Migrate{
		1: {UP: func(Datasource) error { ran = true; return nil }},
	}

	mocks.SQL.ExpectExec(createSQLGoFrMigrationsTable).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectExec(createSQLGoFrMigrationLocksTable).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectQuery(getSQLGoFrMigrationVersions).WillReturnError(errRandomDB)

	logs := testutil.StdoutOutputForFunc(func() {
		mockContainer.Logger = logging.NewMockLogger(logging.DEBUG)

		Run(migrationMap, mockContainer)
	})

	assert.Contains(t, logs, "migration failed: could not verify migration state from datasources, err: sql: "+errRandomDB.Error())
	assert.NotContains(t, logs, "could not acquire locks")
	assert.NotContains(t, logs, "running migration")
	assert.False(t, ran, "migration must not run")
	require.NoError(t, mocks.SQL.ExpectationsWereMet())
}

func Test_acquireLockAndRun_GetAppliedMigrationsErrorUnderLock(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockMigrator := NewMockmigrator(ctrl)
	mockContainer, _ := container.NewMockContainer(t)

	ran := false
	migrationMap := map[int64]Migrate{
		1: {UP: func(Datasource) error { ran = true; return nil }},
	}

	mockMigrator.EXPECT().lock(gomock.Any(), gomock.Any(), mockContainer, gomock.Any()).Return(nil)
	mockMigrator.EXPECT().getAppliedMigrations(mockContainer).Return(nil, errRandomDB)
	mockMigrator.EXPECT().unlock(mockContainer, gomock.Any()).Return(nil)

	logs := testutil.StdoutOutputForFunc(func() {
		mockContainer.Logger = logging.NewMockLogger(logging.DEBUG)

		acquireLockAndRun(mockContainer, mockMigrator, &Datasource{}, migrationMap, []int64{1})
	})

	assert.Contains(t, logs, "migration failed: could not verify migration state under lock, err: "+errRandomDB.Error())
	assert.False(t, ran, "migration must not run")
}

// Fatalf exits the process and skips deferred calls, so the locks must be released before it runs.
func Test_acquireLockAndRun_FailureReleasesLocksBeforeExit(t *testing.T) {
	noop := func(Datasource) error { return nil }

	tests := []struct {
		name string
		// setup returns the calls expected between taking and releasing the locks, in order.
		setup  func(m *Mockmigrator, cancelLock *context.CancelFunc) ([]any, MigrateFunc)
		expErr string
	}{
		{
			name: "applied migrations cannot be read",
			setup: func(m *Mockmigrator, _ *context.CancelFunc) ([]any, MigrateFunc) {
				return []any{m.EXPECT().getAppliedMigrations(gomock.Any()).Return(nil, errRandomDB)}, noop
			},
			expErr: "could not verify migration state under lock, err: " + errRandomDB.Error(),
		},
		{
			name: "transaction cannot be begun",
			setup: func(m *Mockmigrator, _ *context.CancelFunc) ([]any, MigrateFunc) {
				return []any{
					m.EXPECT().getAppliedMigrations(gomock.Any()).Return(map[int64]struct{}{}, nil),
					m.EXPECT().beginTransaction(gomock.Any()).Return(transactionData{}, errRandomDB),
				}, noop
			},
			expErr: "migration 1 aborted: could not begin transaction: " + errRandomDB.Error(),
		},
		{
			name: "migration returns an error",
			setup: func(m *Mockmigrator, _ *context.CancelFunc) ([]any, MigrateFunc) {
				return []any{
					m.EXPECT().getAppliedMigrations(gomock.Any()).Return(map[int64]struct{}{}, nil),
					m.EXPECT().beginTransaction(gomock.Any()).Return(transactionData{}, nil),
					m.EXPECT().rollback(gomock.Any(), gomock.Any()),
				}, func(Datasource) error { return errRandomDB }
			},
			expErr: "migration 1 failed and rolled back: " + errRandomDB.Error(),
		},
		{
			name: "commit fails",
			setup: func(m *Mockmigrator, _ *context.CancelFunc) ([]any, MigrateFunc) {
				return []any{
					m.EXPECT().getAppliedMigrations(gomock.Any()).Return(map[int64]struct{}{}, nil),
					m.EXPECT().beginTransaction(gomock.Any()).Return(transactionData{}, nil),
					m.EXPECT().commitMigration(gomock.Any(), gomock.Any()).Return(errGenericCommit),
					m.EXPECT().rollback(gomock.Any(), gomock.Any()),
				}, noop
			},
			expErr: "migration 1 failed and rolled back: " + errGenericCommit.Error(),
		},
		{
			name: "lock is lost during execution",
			setup: func(m *Mockmigrator, cancelLock *context.CancelFunc) ([]any, MigrateFunc) {
				return []any{
					m.EXPECT().getAppliedMigrations(gomock.Any()).Return(map[int64]struct{}{}, nil),
					m.EXPECT().beginTransaction(gomock.Any()).Return(transactionData{}, nil),
					m.EXPECT().rollback(gomock.Any(), gomock.Any()),
				}, func(Datasource) error { (*cancelLock)(); return nil }
			},
			expErr: "migration 1 aborted: lock refresh failed during execution",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockMigrator := NewMockmigrator(ctrl)
			mockLogger := container.NewMockLogger(ctrl)
			mockContainer, _ := container.NewMockContainer(t)
			mockContainer.Logger = mockLogger

			mockLogger.EXPECT().Infof(gomock.Any(), gomock.Any()).AnyTimes()
			mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()

			var (
				cancelLock context.CancelFunc
				fatal      string
			)

			calls, up := tc.setup(mockMigrator, &cancelLock)
			calls = expectLockAround(t, mockMigrator, &cancelLock, calls)
			calls = append(calls,
				mockLogger.EXPECT().Fatalf(gomock.Any(), gomock.Any()).
					Do(func(format string, args ...any) { fatal = fmt.Sprintf(format, args...) }),
			)

			gomock.InOrder(calls...)

			acquireLockAndRun(mockContainer, mockMigrator, &Datasource{}, map[int64]Migrate{1: {UP: up}}, []int64{1})

			assert.Contains(t, fatal, tc.expErr)
		})
	}
}

// expectLockAround puts a lock call before calls and an unlock call by the same owner after them.
func expectLockAround(t *testing.T, m *Mockmigrator, cancelLock *context.CancelFunc, calls []any) []any {
	t.Helper()

	var lockOwner string

	lock := m.EXPECT().lock(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, cancel context.CancelFunc, _ *container.Container, ownerID string) error {
			lockOwner, *cancelLock = ownerID, cancel

			return nil
		})
	unlock := m.EXPECT().unlock(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ *container.Container, ownerID string) error {
			assert.Equal(t, lockOwner, ownerID)

			return nil
		})

	return append(append([]any{lock}, calls...), unlock)
}

// A failed migration must free the lock of every configured datasource, not only the first one.
func Test_acquireLockAndRun_FailureReleasesEveryDatasourceLock(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockContainer, mocks := container.NewMockContainer(t)
	mockLogger := container.NewMockLogger(ctrl)
	mockOracle := container.NewMockOracleDB(ctrl)
	mockTx := container.NewMockOracleTx(ctrl)
	mockContainer.Logger = mockLogger

	mg := mongoMigrator{
		Mongo: mockContainer.Mongo,
		migrator: oracleMigrator{
			Oracle:   mockOracle,
			migrator: sqlMigrator{SQL: mockContainer.SQL, migrator: &Datasource{}},
		},
	}

	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Infof(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()

	// Taking the locks and reading the applied migrations.
	mocks.Mongo.EXPECT().InsertOne(gomock.Any(), mongoLockCollection, gomock.Any()).Return(nil, nil)
	mocks.Mongo.EXPECT().Find(gomock.Any(), mongoMigrationCollection, gomock.Any(), gomock.Any()).Return(nil)
	mockOracle.EXPECT().Exec(gomock.Any(), deleteExpiredOracleLocks, gomock.Any()).Return(nil)
	mockOracle.EXPECT().Exec(gomock.Any(), insertOracleLock, lockKey, gomock.Any(), gomock.Any()).Return(nil)
	mockOracle.EXPECT().Select(gomock.Any(), gomock.Any(), getOracleGoFrMigrationVersions).Return(nil)
	mockOracle.EXPECT().Begin().Return(mockTx, nil)
	mocks.SQL.ExpectExec("DELETE FROM gofr_migration_locks WHERE expires_at < ?").
		WithArgs(sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectExec("INSERT INTO gofr_migration_locks (lock_key, owner_id, expires_at) VALUES (?, ?, ?)").
		WithArgs(lockKey, sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(1, 1))
	mocks.SQL.ExpectQuery(getSQLGoFrMigrationVersions).WillReturnRows(sqlmock.NewRows([]string{"version"}))
	mocks.SQL.ExpectBegin()

	// sqlmock checks the order: the SQL transaction is rolled back before its lock is deleted.
	mocks.SQL.ExpectRollback()
	mocks.SQL.ExpectExec("DELETE FROM gofr_migration_locks WHERE lock_key = ? AND owner_id = ?").
		WithArgs(lockKey, sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(1, 1))

	gomock.InOrder(
		// Removes a stale lock before taking a new one.
		mocks.Mongo.EXPECT().DeleteOne(gomock.Any(), mongoLockCollection, gomock.Any()).Return(int64(0), nil),
		mockTx.EXPECT().Rollback().Return(nil),
		mocks.Mongo.EXPECT().DeleteOne(gomock.Any(), mongoLockCollection, gomock.Any()).Return(int64(1), nil),
		mockOracle.EXPECT().Exec(gomock.Any(), deleteOracleLock, lockKey, gomock.Any()).Return(nil),
		mockLogger.EXPECT().Fatalf(gomock.Any(), gomock.Any()).Do(func(string, ...any) {
			assert.NoError(t, mocks.SQL.ExpectationsWereMet(), "the SQL lock must be released before the process exits")
		}),
	)

	migrationMap := map[int64]Migrate{1: {UP: func(Datasource) error { return errRandomDB }}}

	acquireLockAndRun(mockContainer, mg, &Datasource{}, migrationMap, []int64{1})
}

// A panic inside a migration unwinds through the deferred unlock, so the lock is released.
func Test_acquireLockAndRun_PanicReleasesLock(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockMigrator := NewMockmigrator(ctrl)
	mockContainer, _ := container.NewMockContainer(t)
	mockContainer.Logger = logging.NewMockLogger(logging.DEBUG)

	migrationMap := map[int64]Migrate{
		1: {UP: func(Datasource) error { panic("boom") }},
	}

	mockMigrator.EXPECT().lock(gomock.Any(), gomock.Any(), mockContainer, gomock.Any()).Return(nil)
	mockMigrator.EXPECT().getAppliedMigrations(mockContainer).Return(map[int64]struct{}{}, nil)
	mockMigrator.EXPECT().beginTransaction(mockContainer).Return(transactionData{}, nil)
	mockMigrator.EXPECT().unlock(mockContainer, gomock.Any()).Return(nil).Times(1)

	assert.PanicsWithValue(t, "boom", func() {
		acquireLockAndRun(mockContainer, mockMigrator, &Datasource{}, migrationMap, []int64{1})
	})
}

func Test_runMigrations_LockRefreshFailure(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(m *Mockmigrator, cancel context.CancelFunc, ran *int) map[int64]Migrate
		expErr string
		expRan int
	}{
		{
			name: "lock lost before the transaction begins",
			setup: func(_ *Mockmigrator, cancel context.CancelFunc, ran *int) map[int64]Migrate {
				cancel()

				return map[int64]Migrate{1: {UP: func(Datasource) error { *ran++; return nil }}}
			},
			expErr: "migration 1 aborted: lock refresh failed",
		},
		{
			name: "lock lost after the transaction begins rolls back without running",
			setup: func(m *Mockmigrator, cancel context.CancelFunc, ran *int) map[int64]Migrate {
				m.EXPECT().beginTransaction(gomock.Any()).DoAndReturn(func(*container.Container) (transactionData, error) {
					cancel()

					return transactionData{}, nil
				})
				m.EXPECT().rollback(gomock.Any(), gomock.Any())

				return map[int64]Migrate{1: {UP: func(Datasource) error { *ran++; return nil }}}
			},
			expErr: "migration 1 aborted: lock refresh failed",
		},
		{
			name: "lock lost during execution rolls back and does not commit",
			setup: func(m *Mockmigrator, cancel context.CancelFunc, ran *int) map[int64]Migrate {
				m.EXPECT().beginTransaction(gomock.Any()).Return(transactionData{}, nil)
				m.EXPECT().rollback(gomock.Any(), gomock.Any())

				return map[int64]Migrate{1: {UP: func(Datasource) error { *ran++; cancel(); return nil }}}
			},
			expErr: "migration 1 aborted: lock refresh failed during execution",
			expRan: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockMigrator := NewMockmigrator(ctrl)
			mockContainer, _ := container.NewMockContainer(t)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			var ran int

			migrationMap := tc.setup(mockMigrator, cancel, &ran)

			err := runMigrations(ctx, mockContainer, mockMigrator, &Datasource{}, migrationMap, []int64{1}, 0)

			require.ErrorIs(t, err, errLockRefreshFailed)
			require.EqualError(t, err, tc.expErr)
			assert.Equal(t, tc.expRan, ran)
		})
	}
}

// runRecovering runs fn and returns the value it panicked with, if any, so a panic
// escaping Run shows up as a failed assertion instead of crashing the test binary.
func runRecovering(fn func()) (panicked any) {
	defer func() { panicked = recover() }()

	fn()

	return nil
}

func TestRun_SQLBeginError_DoesNotRunUP(t *testing.T) {
	mockContainer, mocks := container.NewMockContainer(t)

	mockContainer.Redis = nil
	mockContainer.Cassandra = nil
	mockContainer.Clickhouse = nil
	mockContainer.Mongo = nil
	mockContainer.ArangoDB = nil
	mockContainer.Elasticsearch = nil
	mockContainer.Oracle = nil
	mockContainer.PubSub = nil
	mockContainer.DGraph = nil
	mockContainer.SurrealDB = nil
	mockContainer.OpenTSDB = nil
	mockContainer.ScyllaDB = nil

	var ran int

	migrationMap := map[int64]Migrate{
		1: {UP: func(Datasource) error { ran++; return nil }},
	}

	createMigrations := `CREATE TABLE IF NOT EXISTS gofr_migrations (
    version BIGINT not null ,
    method VARCHAR(4) not null ,
    start_time TIMESTAMP not null ,
    duration BIGINT,
    constraint primary_key primary key (version, method)
);`
	createLocks := `CREATE TABLE IF NOT EXISTS gofr_migration_locks (
    lock_key VARCHAR(64) PRIMARY KEY,
    owner_id VARCHAR(64) NOT NULL,
    expires_at TIMESTAMP NOT NULL
);`

	mocks.SQL.ExpectExec(createMigrations).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectExec(createLocks).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectQuery(getSQLGoFrMigrationVersions).WillReturnRows(sqlmock.NewRows([]string{"version"}))
	mocks.SQL.ExpectExec("DELETE FROM gofr_migration_locks WHERE expires_at < ?").
		WithArgs(sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 0))
	mocks.SQL.ExpectExec("INSERT INTO gofr_migration_locks (lock_key, owner_id, expires_at) VALUES (?, ?, ?)").
		WithArgs("gofr_migrations_lock", sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(1, 1))
	mocks.SQL.ExpectQuery(getSQLGoFrMigrationVersions).WillReturnRows(sqlmock.NewRows([]string{"version"}))
	mocks.SQL.ExpectBegin().WillReturnError(errBeginTx)
	mocks.SQL.ExpectExec("DELETE FROM gofr_migration_locks WHERE lock_key = ? AND owner_id = ?").
		WithArgs("gofr_migrations_lock", sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(1, 1))

	var panicked any

	logs := testutil.StdoutOutputForFunc(func() {
		mockContainer.Logger = logging.NewMockLogger(logging.DEBUG)

		panicked = runRecovering(func() { Run(migrationMap, mockContainer) })
	})

	assert.Nil(t, panicked, "Run must not panic when the transaction cannot be begun")
	assert.Zero(t, ran, "UP must not run when the transaction cannot be begun")
	assert.Contains(t, logs, "migration 1 aborted: could not begin transaction")
	assert.Contains(t, logs, "failed to begin transaction")
	require.NoError(t, mocks.SQL.ExpectationsWereMet())
}

func Test_runMigrations_OracleWrapsSQL_SQLBeginErrorRollsBackOracle(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockOracle := container.NewMockOracleDB(ctrl)
	mockTx := container.NewMockOracleTx(ctrl)
	mockContainer, mocks := container.NewMockContainer(t)

	mocks.SQL.ExpectBegin().WillReturnError(errBeginTx)
	mockOracle.EXPECT().Begin().Return(mockTx, nil)
	mockTx.EXPECT().Rollback().Return(nil).Times(1)

	mg := oracleMigrator{
		Oracle:   mockOracle,
		migrator: sqlMigrator{SQL: mockContainer.SQL, migrator: &Datasource{}},
	}

	var ran int

	migrationMap := map[int64]Migrate{
		1: {UP: func(Datasource) error { ran++; return nil }},
	}

	err := runMigrations(t.Context(), mockContainer, mg, &Datasource{}, migrationMap, []int64{1}, 0)

	require.ErrorContains(t, err, "migration 1 aborted: could not begin transaction")
	assert.Zero(t, ran, "UP must not run when the transaction cannot be begun")
}

func Test_runMigrations_BeginError(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockMigrator := NewMockmigrator(ctrl)
	mockContainer, _ := container.NewMockContainer(t)

	mockMigrator.EXPECT().beginTransaction(gomock.Any()).Return(transactionData{}, errRandomDB)

	var ran int

	migrationMap := map[int64]Migrate{1: {UP: func(Datasource) error { ran++; return nil }}}

	err := runMigrations(t.Context(), mockContainer, mockMigrator, &Datasource{}, migrationMap, []int64{1}, 0)

	require.ErrorIs(t, err, errRandomDB)
	require.EqualError(t, err, "migration 1 aborted: could not begin transaction: "+errRandomDB.Error())
	assert.Zero(t, ran)
}

func Test_beginTransaction_PropagatesInnerError(t *testing.T) {
	tests := []struct {
		name string
		wrap func(m migrator) migrator
	}{
		{"arango", func(m migrator) migrator { return arangoMigrator{migrator: m} }},
		{"cassandra", func(m migrator) migrator { return cassandraMigrator{migrator: m} }},
		{"clickhouse", func(m migrator) migrator { return clickHouseMigrator{migrator: m} }},
		{"dgraph", func(m migrator) migrator { return dgraphMigrator{migrator: m} }},
		{"elasticsearch", func(m migrator) migrator { return elasticsearchMigrator{migrator: m} }},
		{"mongo", func(m migrator) migrator { return mongoMigrator{migrator: m} }},
		{"opentsdb", func(m migrator) migrator { return &openTSDBMigrator{migrator: m} }},
		{"pubsub", func(m migrator) migrator { return pubsubMigrator{migrator: m} }},
		{"redis", func(m migrator) migrator { return redisMigrator{migrator: m} }},
		{"scylla", func(m migrator) migrator { return scyllaMigrator{migrator: m} }},
		{"surreal", func(m migrator) migrator { return surrealMigrator{migrator: m} }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			inner := NewMockmigrator(ctrl)
			mockContainer, mocks := container.NewMockContainer(t)

			if tc.name == "redis" {
				mocks.Redis.EXPECT().TxPipeline().Return(nil).AnyTimes()
			}

			inner.EXPECT().beginTransaction(mockContainer).Return(transactionData{}, errRandomDB)

			data, err := tc.wrap(inner).beginTransaction(mockContainer)

			require.ErrorIs(t, err, errRandomDB)
			assert.Equal(t, transactionData{}, data)
		})
	}
}

func TestRunMigrations_WrapsTrackersOncePerMigration(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockMigrator := NewMockmigrator(ctrl)
	mockContainer, _ := container.NewMockContainer(t)

	mockMigrator.EXPECT().beginTransaction(gomock.Any()).Return(transactionData{}, nil).Times(3)
	mockMigrator.EXPECT().commitMigration(gomock.Any(), gomock.Any()).Return(nil).Times(3)

	var seen []Mongo

	record := func(d Datasource) error {
		seen = append(seen, d.Mongo)

		return nil
	}

	migrationMap := map[int64]Migrate{1: {UP: record}, 2: {UP: record}, 3: {UP: record}}
	ds := &Datasource{Mongo: NewMockMongo(ctrl)}

	require.NoError(t, runMigrations(t.Context(), mockContainer, mockMigrator, ds, migrationMap, []int64{1, 2, 3}, 0))

	require.Len(t, seen, 3)

	for i, m := range seen {
		tracked, ok := m.(*trackedMongo)
		require.Truef(t, ok, "migration %d should see a tracked Mongo", i+1)

		_, nested := tracked.inner.(*trackedMongo)
		assert.Falsef(t, nested, "migration %d Mongo is wrapped more than once", i+1)
	}
}

func Test_isNil(t *testing.T) {
	var (
		nilPtr   *int
		nilSlice []int
		nilMap   map[string]int
		nilFunc  func()
		nilChan  chan int
		value    = 5
	)

	tests := []struct {
		name string
		in   any
		exp  bool
	}{
		{"untyped nil", nil, true},
		{"nil pointer", nilPtr, true},
		{"nil slice", nilSlice, true},
		{"nil map", nilMap, true},
		{"nil func", nilFunc, true},
		{"nil chan", nilChan, true},
		{"non-nil pointer", &value, false},
		{"non-nil slice", []int{1}, false},
		{"non-nillable kind", value, false},
		{"struct value", struct{}{}, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.exp, isNil(tc.in))
		})
	}
}
