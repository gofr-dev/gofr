package gofr

import (
	"context"
	"database/sql/driver"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/datasource/file"
	gofrSql "gofr.dev/pkg/gofr/datasource/sql"
	"gofr.dev/pkg/gofr/testutil"
)

var errNoTestConn = errors.New("test: connection not available")

// fakeSQLConnector is a test SQLConnector that returns preset values from Connect.
type fakeSQLConnector struct {
	connector driver.Connector
	cleanup   func() error
	err       error
}

func (f fakeSQLConnector) Connect() (driver.Connector, func() error, error) {
	return f.connector, f.cleanup, f.err
}

// failingConnector is a driver.Connector whose connections always fail, so AddSQLDB
// wraps it through NewSQLFromConnector (logging a failed ping) without needing a
// live database — enough to assert the wiring.
type failingConnector struct{}

func (failingConnector) Connect(context.Context) (driver.Conn, error) { return nil, errNoTestConn }
func (failingConnector) Driver() driver.Driver                        { return failingDriver{} }

type failingDriver struct{}

func (failingDriver) Open(string) (driver.Conn, error) { return nil, errNoTestConn }

func Test_tracerName(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	tests := []struct {
		name     string
		ds       any
		expected string
	}{
		{"Mongo", container.NewMockMongo(ctrl), "gofr-mongo"},
		{"ArangoDB", container.NewMockArangoDB(ctrl), "gofr-arangodb"},
		{"Clickhouse", container.NewMockClickhouse(ctrl), "gofr-clickhouse"},
		{"Oracle", container.NewMockOracleDB(ctrl), "gofr-oracle"},
		{"Cassandra", container.NewMockCassandraWithContext(ctrl), "gofr-cassandra"},
		{"KVStore", container.NewMockKVStore(ctrl), "gofr-kvstore"},
		{"Solr", container.NewMockSolr(ctrl), "gofr-solr"},
		{"ScyllaDB", container.NewMockScyllaDB(ctrl), "gofr-scylladb"},
		{"SurrealDB", container.NewMockSurrealDB(ctrl), "gofr-surrealdb"},
		{"Elasticsearch", container.NewMockElasticsearch(ctrl), "gofr-elasticsearch"},
		{"Couchbase", container.NewMockCouchbase(ctrl), "gofr-couchbase"},
		{"InfluxDB", container.NewMockInfluxDB(ctrl), "gofr-influxdb"},
		{"DBResolver", &fakeDBResolverProvider{}, "gofr-dbresolver"},
		{"Unknown", "not-a-datasource", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, tracerName(tt.ds))
		})
	}
}

func Test_instrumentDatasource(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	// MockMongoProvider implements UseLogger/UseMetrics/UseTracer/Connect via provider interface
	mock := container.NewMockMongoProvider(ctrl)
	mock.EXPECT().UseLogger(app.Logger())
	mock.EXPECT().UseMetrics(app.Metrics())
	mock.EXPECT().UseTracer(otel.GetTracerProvider().Tracer("gofr-mongo"))
	mock.EXPECT().Connect()

	app.instrumentDatasource(mock)
}

func Test_instrumentDatasource_PartialImplementation(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	// FileSystemProvider has UseLogger/UseMetrics/Connect but no UseTracer
	mock := file.NewMockFileSystemProvider(ctrl)
	mock.EXPECT().UseLogger(app.Logger())
	mock.EXPECT().UseMetrics(app.Metrics())
	mock.EXPECT().Connect()

	// Should not panic — UseTracer is simply skipped
	app.instrumentDatasource(mock)
}

func TestApp_AddSQLDB(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	// A pluggable SQL provider (here a fake connector, as Cloud SQL supplies) must be
	// opened through the standard SQL wrapper and installed as the container's SQL.
	app.AddSQLDB(fakeSQLConnector{connector: failingConnector{}})
	t.Cleanup(func() { _ = app.container.SQL.Close() })

	require.NotNil(t, app.container.SQL)

	_, ok := app.container.SQL.(*gofrSql.DB)
	assert.True(t, ok, "AddSQLDB must wrap the connector in the standard SQL datasource")
}

// TestApp_AddSQLDB_ClosesExisting verifies AddSQLDB closes the env-configured SQL
// connection that container.Create opens eagerly, before swapping in the connector —
// otherwise its pool and background retry/metrics goroutines leak.
func TestApp_AddSQLDB_ClosesExisting(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	existing := container.NewMockDB(ctrl)
	existing.EXPECT().Close().Return(nil)
	app.container.SQL = existing

	app.AddSQLDB(fakeSQLConnector{connector: failingConnector{}})
	t.Cleanup(func() { _ = app.container.SQL.Close() })

	require.NotNil(t, app.container.SQL)
	assert.NotEqual(t, existing, app.container.SQL)
}

// TestApp_AddSQLDB_NilExisting verifies AddSQLDB is safe when the container holds a
// typed-nil SQL datasource (container.Create leaves one when DB_DIALECT is unset) —
// it must not attempt to Close it.
func TestApp_AddSQLDB_NilExisting(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	var nilDB *gofrSql.DB

	app.container.SQL = nilDB // typed-nil interface value

	assert.NotPanics(t, func() { app.AddSQLDB(fakeSQLConnector{connector: failingConnector{}}) })
	t.Cleanup(func() { _ = app.container.SQL.Close() })

	require.NotNil(t, app.container.SQL)
}

// TestApp_AddSQLDB_DefersWhenNoConnector verifies that when the provider returns a
// nil connector (e.g. IAM auth not requested), AddSQLDB leaves the standard
// env-configured SQL connection in place rather than tearing it down.
func TestApp_AddSQLDB_DefersWhenNoConnector(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	// No Close expectation: deferring must not close the existing connection.
	existing := container.NewMockDB(ctrl)
	app.container.SQL = existing

	app.AddSQLDB(fakeSQLConnector{}) // nil connector, nil error

	assert.Equal(t, existing, app.container.SQL, "a nil connector must keep the env SQL connection")
}

// loggingSQLConnector records the logger AddSQLDB hands it and whether it arrived
// before Connect, so a provider can log while it decides how to connect.
type loggingSQLConnector struct {
	logger              any
	loggerBeforeConnect bool
}

func (l *loggingSQLConnector) UseLogger(logger any) { l.logger = logger }

func (l *loggingSQLConnector) Connect() (driver.Connector, func() error, error) {
	l.loggerBeforeConnect = l.logger != nil

	return nil, nil, nil
}

// TestApp_AddSQLDB_GivesLoggerBeforeConnect verifies that a connector implementing
// UseLogger(any) gets the app's logger before Connect runs, as the other datasources do.
func TestApp_AddSQLDB_GivesLoggerBeforeConnect(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()
	c := &loggingSQLConnector{}

	app.AddSQLDB(c)

	assert.Equal(t, app.Logger(), c.logger, "AddSQLDB must pass the app's logger")
	assert.True(t, c.loggerBeforeConnect, "the logger must be set before Connect")
}

// TestApp_AddSQLDB_LogsWhenNoConnectionAtAll verifies that when the provider returns a
// nil connector and the container opened no connection from the DB_* config, AddSQLDB
// logs an error instead of leaving ctx.SQL nil in silence. This is the cloudsql case
// with DB_AUTH=iam: the container skips the env connection, and a cloudsql version
// that reads only DB_IAM_AUTH defers.
func TestApp_AddSQLDB_LogsWhenNoConnectionAtAll(t *testing.T) {
	var app *App

	logs := testutil.StderrOutputForFunc(func() {
		testutil.NewServerConfigs(t)
		t.Setenv("DB_DIALECT", "postgres")
		t.Setenv("DB_AUTH", "iam")

		app = New()

		app.AddSQLDB(fakeSQLConnector{}) // nil connector, nil error
	})

	assert.True(t, isNilDatasource(app.container.SQL), "no connection was opened")
	assert.Contains(t, logs, "the SQL connector supplied no connection and none was opened from the DB_* config")
	assert.Contains(t, logs, "set DB_AUTH=iam, and update the module")
}

// TestApp_AddSQLDB_LogLevels verifies the level of AddSQLDB's line when no connection is supplied.
// A DB_AUTH typo is one ERROR line, the container's, so "supplied no connection" is then a warning,
// which goes to stdout. Without DB_DIALECT the container does not check DB_AUTH, and with
// DB_IAM_AUTH=true the connector should have connected, so there it stays an error. A connector
// error is always an error.
func TestApp_AddSQLDB_LogLevels(t *testing.T) {
	testCases := []struct {
		desc          string
		dialect       string
		auth          string
		legacyIAM     string
		connector     fakeSQLConnector
		containerErrs int
		connectorErrs int
	}{
		{"typo, connector defers", "postgres", "ima", "", fakeSQLConnector{}, 1, 0},
		{"typo, connector fails", "postgres", "ima", "", fakeSQLConnector{err: errNoTestConn}, 1, 1},
		{"typo with legacy IAM, connector defers", "postgres", "ima", "true", fakeSQLConnector{}, 1, 1},
		{"typo with legacy IAM, connector fails", "postgres", "ima", "true", fakeSQLConnector{err: errNoTestConn}, 1, 1},
		{"typo without dialect, connector defers", "", "ima", "", fakeSQLConnector{}, 0, 1},
		{"conflict, connector defers", "postgres", "password", "true", fakeSQLConnector{}, 0, 1},
		{"iam, connector fails", "postgres", " IAM ", "", fakeSQLConnector{err: errNoTestConn}, 0, 1},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			logs := testutil.StderrOutputForFunc(func() {
				testutil.NewServerConfigs(t)
				t.Setenv("DB_DIALECT", tc.dialect)
				t.Setenv("DB_AUTH", tc.auth)
				t.Setenv("DB_IAM_AUTH", tc.legacyIAM)

				New().AddSQLDB(tc.connector)
			})

			assert.Equal(t, tc.containerErrs, strings.Count(logs, "unsupported DB_AUTH"), logs)
			assert.Equal(t, tc.connectorErrs, strings.Count(logs, "SQL connector"), logs)
		})
	}
}

// TestApp_AddSQLDB_DefersQuietlyWithEnvConnection verifies that the error above is not
// logged when the env-configured connection exists: deferring to it is the normal
// password path.
func TestApp_AddSQLDB_DefersQuietlyWithEnvConnection(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	logs := testutil.StderrOutputForFunc(func() {
		testutil.NewServerConfigs(t)

		app := New()
		app.container.SQL = container.NewMockDB(ctrl)

		app.AddSQLDB(fakeSQLConnector{})
	})

	assert.NotContains(t, logs, "the SQL connector supplied no connection")
}

// TestApp_AddSQLDB_ClosesExistingOnError verifies that a connector setup error tears
// down the env-configured SQL (which on the IAM path is dialing the wrong host and
// would retry forever) and leaves SQL unset, so health reports down instead of using
// a broken connection.
func TestApp_AddSQLDB_ClosesExistingOnError(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	existing := container.NewMockDB(ctrl)
	existing.EXPECT().Close().Return(nil)
	app.container.SQL = existing

	app.AddSQLDB(fakeSQLConnector{err: errNoTestConn})

	assert.Nil(t, app.container.SQL)
}

func TestApp_AddMongo(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mock := container.NewMockMongoProvider(ctrl)
	mock.EXPECT().UseLogger(app.Logger())
	mock.EXPECT().UseMetrics(app.Metrics())
	mock.EXPECT().UseTracer(gomock.Any())
	mock.EXPECT().Connect()

	app.AddMongo(mock)

	assert.Equal(t, mock, app.container.Mongo)
}

func TestApp_AddArangoDB(t *testing.T) {
	port := testutil.GetFreePort(t)
	t.Setenv("METRICS_PORT", strconv.Itoa(port))

	app := New()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mock := container.NewMockArangoDBProvider(ctrl)
	mock.EXPECT().UseLogger(app.Logger())
	mock.EXPECT().UseMetrics(app.Metrics())
	mock.EXPECT().UseTracer(otel.GetTracerProvider().Tracer("gofr-arangodb"))
	mock.EXPECT().Connect()

	app.AddArangoDB(mock)

	assert.Equal(t, mock, app.container.ArangoDB)
}

func TestApp_AddClickhouse(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mock := container.NewMockClickhouseProvider(ctrl)
	mock.EXPECT().UseLogger(app.Logger())
	mock.EXPECT().UseMetrics(app.Metrics())
	mock.EXPECT().UseTracer(otel.GetTracerProvider().Tracer("gofr-clickhouse"))
	mock.EXPECT().Connect()

	app.AddClickhouse(mock)

	assert.Equal(t, mock, app.container.Clickhouse)
}

func TestApp_AddCassandra(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mock := container.NewMockCassandraProvider(ctrl)
	mock.EXPECT().UseLogger(app.Logger())
	mock.EXPECT().UseMetrics(app.Metrics())
	mock.EXPECT().UseTracer(otel.GetTracerProvider().Tracer("gofr-cassandra"))
	mock.EXPECT().Connect()

	app.AddCassandra(mock)

	assert.Equal(t, mock, app.container.Cassandra)
}

func TestApp_AddOracle(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mock := container.NewMockOracleProvider(ctrl)
	mock.EXPECT().UseLogger(app.Logger())
	mock.EXPECT().UseMetrics(app.Metrics())
	mock.EXPECT().UseTracer(otel.GetTracerProvider().Tracer("gofr-oracle"))
	mock.EXPECT().Connect()

	app.AddOracle(mock)

	assert.Equal(t, mock, app.container.Oracle)
}

func TestApp_AddKVStore(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mock := container.NewMockKVStoreProvider(ctrl)
	mock.EXPECT().UseLogger(app.Logger())
	mock.EXPECT().UseMetrics(app.Metrics())
	mock.EXPECT().UseTracer(otel.GetTracerProvider().Tracer("gofr-kvstore"))
	mock.EXPECT().Connect()

	app.AddKVStore(mock)

	assert.Equal(t, mock, app.container.KVStore)
}

func TestApp_AddSolr(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mock := container.NewMockSolrProvider(ctrl)
	mock.EXPECT().UseLogger(app.Logger())
	mock.EXPECT().UseMetrics(app.Metrics())
	mock.EXPECT().UseTracer(gomock.Any())
	mock.EXPECT().Connect()

	app.AddSolr(mock)

	assert.Equal(t, mock, app.container.Solr)
}

func TestApp_AddFTP(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mock := file.NewMockFileSystemProvider(ctrl)
	mock.EXPECT().UseLogger(app.Logger())
	mock.EXPECT().UseMetrics(app.Metrics())
	mock.EXPECT().Connect()

	app.AddFTP(mock)

	assert.Equal(t, mock, app.container.File)
}

func TestApp_AddFileStore(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mock := file.NewMockFileSystemProvider(ctrl)
	mock.EXPECT().UseLogger(app.Logger())
	mock.EXPECT().UseMetrics(app.Metrics())
	mock.EXPECT().Connect()

	app.AddFileStore(mock)

	assert.Equal(t, mock, app.container.File)
}

// fakeDBResolverProvider satisfies container.DBResolverProvider without importing
// the dbresolver package (which would create an import cycle through pkg/gofr).
type fakeDBResolverProvider struct {
	logger     any
	metrics    any
	tracer     any
	connected  bool
	resolverDB container.DB
}

func (f *fakeDBResolverProvider) UseLogger(l any)           { f.logger = l }
func (f *fakeDBResolverProvider) UseMetrics(m any)          { f.metrics = m }
func (f *fakeDBResolverProvider) UseTracer(t any)           { f.tracer = t }
func (f *fakeDBResolverProvider) Connect()                  { f.connected = true }
func (f *fakeDBResolverProvider) GetResolver() container.DB { return f.resolverDB }

func TestApp_AddDBResolver_WiresTracing(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	db, _, _ := gofrSql.NewSQLMocksWithConfig(t, &gofrSql.DBConfig{Dialect: "mysql"})
	defer db.Close()

	app.container.SQL = db

	resolved := &fakeDBResolverProvider{resolverDB: db}

	app.AddDBResolver(resolved)

	assert.Equal(t, app.Logger(), resolved.logger)
	assert.Equal(t, app.Metrics(), resolved.metrics)
	assert.Equal(t, otel.GetTracerProvider().Tracer("gofr-dbresolver"), resolved.tracer)
	assert.True(t, resolved.connected)
	assert.Equal(t, container.DB(db), app.container.SQL)
}

func TestApp_AddOpenTSDB(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mock := container.NewMockOpenTSDBProvider(ctrl)
	mock.EXPECT().UseLogger(app.Logger())
	mock.EXPECT().UseMetrics(app.Metrics())
	mock.EXPECT().UseTracer(gomock.Any())
	mock.EXPECT().Connect()

	app.AddOpenTSDB(mock)

	assert.Equal(t, mock, app.container.OpenTSDB)
}

func TestApp_AddScyllaDB(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mock := container.NewMockScyllaDBProvider(ctrl)
	mock.EXPECT().UseLogger(app.Logger())
	mock.EXPECT().UseMetrics(app.Metrics())
	mock.EXPECT().UseTracer(gomock.Any())
	mock.EXPECT().Connect()

	app.AddScyllaDB(mock)

	assert.Equal(t, mock, app.container.ScyllaDB)
}

var errCloseExisting = errors.New("test: close failed")

// providerDatasourceCase registers a provider mock on the app and reads back the container field it sets.
type providerDatasourceCase struct {
	desc  string
	setup func(ctrl *gomock.Controller, a *App) any
	get   func(a *App) any
}

func providerDatasourceCases() []providerDatasourceCase {
	return []providerDatasourceCase{
		{
			desc: "dgraph",
			setup: func(ctrl *gomock.Controller, a *App) any {
				m := container.NewMockDgraphProvider(ctrl)
				m.EXPECT().UseLogger(a.Logger())
				m.EXPECT().UseMetrics(a.Metrics())
				m.EXPECT().UseTracer(gomock.Any())
				m.EXPECT().Connect()
				a.AddDgraph(m)

				return m
			},
			get: func(a *App) any { return a.container.DGraph },
		},
		{
			desc: "surrealdb",
			setup: func(ctrl *gomock.Controller, a *App) any {
				m := container.NewMockSurrealBDProvider(ctrl)
				m.EXPECT().UseLogger(a.Logger())
				m.EXPECT().UseMetrics(a.Metrics())
				m.EXPECT().UseTracer(gomock.Any())
				m.EXPECT().Connect()
				a.AddSurrealDB(m)

				return m
			},
			get: func(a *App) any { return a.container.SurrealDB },
		},
		{
			desc: "elasticsearch",
			setup: func(ctrl *gomock.Controller, a *App) any {
				m := container.NewMockElasticsearchProvider(ctrl)
				m.EXPECT().UseLogger(a.Logger())
				m.EXPECT().UseMetrics(a.Metrics())
				m.EXPECT().UseTracer(gomock.Any())
				m.EXPECT().Connect()
				a.AddElasticsearch(m)

				return m
			},
			get: func(a *App) any { return a.container.Elasticsearch },
		},
		{
			desc: "couchbase",
			setup: func(ctrl *gomock.Controller, a *App) any {
				m := container.NewMockCouchbaseProvider(ctrl)
				m.EXPECT().UseLogger(a.Logger())
				m.EXPECT().UseMetrics(a.Metrics())
				m.EXPECT().UseTracer(gomock.Any())
				m.EXPECT().Connect()
				a.AddCouchbase(m)

				return m
			},
			get: func(a *App) any { return a.container.Couchbase },
		},
		{
			desc: "influxdb",
			setup: func(ctrl *gomock.Controller, a *App) any {
				m := container.NewMockInfluxDBProvider(ctrl)
				m.EXPECT().UseLogger(a.Logger())
				m.EXPECT().UseMetrics(a.Metrics())
				m.EXPECT().UseTracer(gomock.Any())
				m.EXPECT().Connect()
				a.AddInfluxDB(m)

				return m
			},
			get: func(a *App) any { return a.container.InfluxDB },
		},
		{
			desc: "pubsub",
			setup: func(ctrl *gomock.Controller, a *App) any {
				m := container.NewMockPubSubProvider(ctrl)
				m.EXPECT().UseLogger(a.Logger())
				m.EXPECT().UseMetrics(a.Metrics())
				m.EXPECT().UseTracer(gomock.Any()).AnyTimes()
				m.EXPECT().Connect()
				a.AddPubSub(m)

				return m
			},
			get: func(a *App) any { return a.container.PubSub },
		},
		{
			desc: "deprecated UseMongo sets the datasource without instrumenting it",
			setup: func(ctrl *gomock.Controller, a *App) any {
				// No expectations: UseMongo must not call UseLogger/UseMetrics/UseTracer/Connect.
				m := container.NewMockMongoProvider(ctrl)
				a.UseMongo(m)

				return m
			},
			get: func(a *App) any { return a.container.Mongo },
		},
	}
}

func TestApp_AddProviderDatasources(t *testing.T) {
	for _, tc := range providerDatasourceCases() {
		t.Run(tc.desc, func(t *testing.T) {
			testutil.NewServerConfigs(t)

			app := New()
			ctrl := gomock.NewController(t)

			want := tc.setup(ctrl, app)

			assert.Equal(t, want, tc.get(app))
		})
	}
}

func TestApp_AddDBResolver_WithoutPrimarySQL(t *testing.T) {
	testCases := []struct {
		desc         string
		newContainer func() *container.Container
	}{
		{
			desc:         "empty container",
			newContainer: func() *container.Container { return &container.Container{} },
		},
		{
			// NewSQL returns nil without DB_DIALECT; the container must not store it as a typed nil.
			desc: "DB_HOST set without DB_DIALECT",
			newContainer: func() *container.Container {
				return container.NewContainer(config.NewMockConfig(map[string]string{"DB_HOST": "localhost"}))
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			logger := container.NewMockLogger(ctrl)
			logger.EXPECT().Fatal("Primary SQL connection must be configured before adding DBResolver")

			// GetResolver/Connect have no expectations: the resolver must not be wired.
			resolver := container.NewMockDBResolverProvider(ctrl)

			c := tc.newContainer()
			c.Logger = logger

			a := &App{container: c}

			a.AddDBResolver(resolver)

			if a.container.SQL != nil {
				t.Errorf("expected untyped nil SQL, got %T", a.container.SQL)
			}
		})
	}
}

func TestApp_closeExistingSQL(t *testing.T) {
	tests := []struct {
		desc       string
		setupMocks func(db *container.MockDB, l *container.MockLogger)
	}{
		{
			desc: "close succeeds silently",
			setupMocks: func(db *container.MockDB, _ *container.MockLogger) {
				db.EXPECT().Close().Return(nil)
			},
		},
		{
			desc: "close error is logged",
			setupMocks: func(db *container.MockDB, l *container.MockLogger) {
				db.EXPECT().Close().Return(errCloseExisting)
				l.EXPECT().Errorf("failed to close the existing SQL datasource: %v", errCloseExisting)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			db := container.NewMockDB(ctrl)
			logger := container.NewMockLogger(ctrl)
			tc.setupMocks(db, logger)

			a := &App{container: &container.Container{Logger: logger, SQL: db}}

			// The gomock controller verifies Close (and the error log, when expected) was called.
			a.closeExistingSQL()
		})
	}
}

func TestIsNilDatasource(t *testing.T) {
	var typedNil *gofrSql.DB

	tests := []struct {
		desc  string
		input any
		exp   bool
	}{
		{desc: "untyped nil", input: nil, exp: true},
		{desc: "typed nil pointer", input: typedNil, exp: true},
		{desc: "non-nil pointer", input: &gofrSql.DB{}, exp: false},
		{desc: "non-pointer value", input: "value", exp: false},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			assert.Equal(t, tc.exp, isNilDatasource(tc.input))
		})
	}
}
