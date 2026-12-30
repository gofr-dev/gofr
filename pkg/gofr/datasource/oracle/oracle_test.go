package oracle

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/mock/gomock"
)

var (
	errExecTest      = errors.New("exec err")
	errSelectTest    = errors.New("select err")
	errPingTest      = errors.New("ping error")
	errTableNotExist = errors.New("ORA-00942: table or view does not exist")
	errSomeTest      = errors.New("some error")
	errQueryTest     = errors.New("query error")
	errBeginTest     = errors.New("begin error")
	errRowTest       = errors.New("row error")
	errCommitTest    = errors.New("commit error")
	errRollbackTest  = errors.New("rollback error")
)

func getOracleTestConnection(t *testing.T) (*MockConnection, *MockLogger, Client) {
	t.Helper()

	ctrl := gomock.NewController(t)

	mockConn := NewMockConnection(ctrl)
	mockMetric := NewMockMetrics(ctrl)
	mockLogger := NewMockLogger(ctrl)

	mockMetric.EXPECT().RecordHistogram(gomock.Any(), "app_oracle_stats", gomock.Any(), gomock.Any()).AnyTimes()

	c := Client{conn: mockConn, config: Config{
		Host:     "localhost",
		Port:     1521,
		Username: "system",
		Password: "password",
		Service:  "FREEPDB1",
	}, logger: mockLogger, metrics: mockMetric}

	return mockConn, mockLogger, c
}

func Test_Oracle_HealthUP(t *testing.T) {
	mockConn, _, c := getOracleTestConnection(t)

	mockConn.EXPECT().Ping(gomock.Any()).Return(nil)

	resp, _ := c.HealthCheck(t.Context())

	health, ok := resp.(*Health)

	require.True(t, ok)

	assert.Equal(t, "UP", health.Status)
}

func Test_Oracle_HealthDOWN(t *testing.T) {
	mockConn, _, c := getOracleTestConnection(t)

	mockConn.EXPECT().Ping(gomock.Any()).Return(sql.ErrConnDone)

	resp, err := c.HealthCheck(t.Context())

	require.ErrorIs(t, err, errStatusDown)

	health, ok := resp.(*Health)

	require.True(t, ok)

	assert.Equal(t, "DOWN", health.Status)
}

func Test_Oracle_Exec(t *testing.T) {
	mockConn, mockLogger, c := getOracleTestConnection(t)

	ctx := t.Context()

	mockConn.EXPECT().Exec(ctx, "INSERT INTO users (id, name) VALUES (?, ?)", 1, "user").Return(nil)

	mockLogger.EXPECT().Debug(gomock.Any())

	err := c.Exec(ctx, "INSERT INTO users (id, name) VALUES (?, ?)", 1, "user")

	require.NoError(t, err)
}

func Test_Oracle_Select(t *testing.T) {
	mockConn, mockLogger, c := getOracleTestConnection(t)

	type User struct {
		ID   int
		Name string
	}

	ctx := t.Context()

	var users []User

	mockConn.EXPECT().Select(ctx, &users, "SELECT * FROM users").Return(nil)

	mockLogger.EXPECT().Debug(gomock.Any())

	err := c.Select(ctx, &users, "SELECT * FROM users")

	require.NoError(t, err)
}

func Test_New_ReturnsClient(t *testing.T) {
	cfg := Config{Host: "h", Port: 1, Username: "u", Password: "p", Service: "s"}

	c := New(&cfg)

	require.NotNil(t, c)

	assert.Equal(t, cfg, c.config)
}

func Test_UseLogger_SetsLoggerWhenCorrectType(t *testing.T) {
	c := New(&Config{})

	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockLog := NewMockLogger(ctrl)

	c.UseLogger(mockLog)

	assert.Equal(t, mockLog, c.logger)

	c.UseLogger("not a logger")
	// logger should remain unchanged.
	assert.Equal(t, mockLog, c.logger)
}

func Test_UseMetrics_SetsMetricsWhenCorrectType(t *testing.T) {
	c := New(&Config{})

	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)

	c.UseMetrics(mockMetrics)

	assert.Equal(t, mockMetrics, c.metrics)

	c.UseMetrics(123) // ignored.

	assert.Equal(t, mockMetrics, c.metrics)
}

func Test_UseTracer_SetsTracerWhenCorrectType(t *testing.T) {
	c := New(&Config{})

	tracerMock := noop.NewTracerProvider().Tracer("test") // or custom mock.

	c.UseTracer(tracerMock)

	assert.Equal(t, tracerMock, c.tracer)

	c.UseTracer("wrong")
	// Should ignore, tracer remains tracerMock.
	assert.Equal(t, tracerMock, c.tracer)
}

func Test_Connect_SuccessAndFailure(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	c := New(&Config{Host: "h", Port: 1, Username: "u", Password: "p", Service: "s"})

	mockLogger := NewMockLogger(ctrl)

	c.UseLogger(mockLogger)

	// --- Fail sql.Open ---
	c.config.Username = "baduser"

	mockLogger.EXPECT().Debugf(gomock.Any())

	mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()

	// --- Success ---
	c.config.Username = "system"

	mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	mockLogger.EXPECT().Logf(gomock.Any()).AnyTimes()

	mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()

	c.Connect()

	require.NotNil(t, c.conn)
}

func Test_Exec_ErrorPropagation(t *testing.T) {
	mockConn, mockLogger, c := getOracleTestConnection(t)

	ctx := t.Context()

	mockLogger.EXPECT().Debug(gomock.Any())

	mockConn.EXPECT().Exec(ctx, "QUERY", gomock.Any()).Return(errExecTest)

	err := c.Exec(ctx, "QUERY", 123)

	require.Error(t, err)

	assert.Contains(t, err.Error(), errExecTest.Error())
}

func Test_Select_InvalidDestType(t *testing.T) {
	mockConn, _, c := getOracleTestConnection(t)

	mockConn.EXPECT().Select(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

	err := c.Select(t.Context(), "invalid-type", "SELECT 1")

	require.Equal(t, errInvalidDestType, err)
}

func Test_Select_ErrorPropagation(t *testing.T) {
	mockConn, mockLogger, c := getOracleTestConnection(t)

	ctx := t.Context()

	mockLogger.EXPECT().Debug(gomock.Any())

	mockConn.EXPECT().Select(ctx, gomock.Any(), "QUERY", gomock.Any()).Return(errSelectTest)

	var result []map[string]any

	err := c.Select(ctx, &result, "QUERY", 123)

	require.Error(t, err)

	assert.Contains(t, err.Error(), errSelectTest.Error())
}

func Test_addTrace_WithAndWithoutTracer(t *testing.T) {
	c := New(&Config{})

	ctx := t.Context()

	ctx2, span := c.addTrace(ctx, "method", "query")

	assert.Nil(t, span)

	assert.Equal(t, ctx, ctx2)

	tracerMock := noop.NewTracerProvider().Tracer("test")

	c.UseTracer(tracerMock)

	ctx3, span2 := c.addTrace(ctx, "method", "query")

	require.NotNil(t, span2)

	span2.End() // manually end.

	assert.NotEqual(t, ctx, ctx3) // ctx with span.
}

func Test_sendOperationStats_WithAndWithoutSpan(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockLogger := NewMockLogger(ctrl)

	mockMetrics := NewMockMetrics(ctrl)

	c := New(&Config{})

	c.UseLogger(mockLogger)

	c.UseMetrics(mockMetrics)

	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "app_oracle_stats", gomock.Any(), gomock.Any()).AnyTimes()

	mockLogger.EXPECT().Debug(gomock.Any())

	// span == nil case; no call to span.End().
	c.sendOperationStats(time.Now(), "Exec", "SELECT 1", "exec", nil)

	// With mock span.
	tracer := noop.NewTracerProvider().Tracer("test")

	c.UseTracer(tracer)

	_, span := c.addTrace(t.Context(), "exec", "SELECT 1")

	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()

	c.sendOperationStats(time.Now(), "Exec", "SELECT 1", "exec", span)
}

func Test_Ping_ReturnsErrorOrNil(t *testing.T) {
	mockConn, _, c := getOracleTestConnection(t)

	ctx := t.Context()

	mockConn.EXPECT().Ping(ctx).Return(nil)

	err := c.conn.Ping(ctx)

	require.NoError(t, err)

	mockConn.EXPECT().Ping(ctx).Return(errPingTest)

	err = c.conn.Ping(ctx)

	require.Error(t, err)
}

func Test_LoggingWithDebugf_Errorf_Logf(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockLogger := NewMockLogger(ctrl)

	mockLogger.EXPECT().Debugf("debug pattern %s", gomock.Any())
	mockLogger.EXPECT().Errorf("error pattern %s", gomock.Any())
	mockLogger.EXPECT().Logf("log pattern %s", gomock.Any())

	mockLogger.Debugf("debug pattern %s", "arg")
	mockLogger.Errorf("error pattern %s", "arg")
	mockLogger.Logf("log pattern %s", "arg")
}

func Test_MetricsCalls(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)

	ctx := t.Context()

	mockMetrics.EXPECT().NewHistogram("name", "desc", gomock.Any()).Times(1)
	mockMetrics.EXPECT().NewGauge("gauge", "desc").Times(1)
	mockMetrics.EXPECT().RecordHistogram(ctx, "hist", float64(123), "label").Times(1)
	mockMetrics.EXPECT().SetGauge("gauge", float64(456), "label").Times(1)

	mockMetrics.NewHistogram("name", "desc", 0.1, 1.0)
	mockMetrics.NewGauge("gauge", "desc")
	mockMetrics.RecordHistogram(ctx, "hist", 123, "label")
	mockMetrics.SetGauge("gauge", 456, "label")
}

func Test_sqlConn_Exec(t *testing.T) {
	db, mock, err := sqlmock.New()

	require.NoError(t, err)

	defer db.Close()

	s := &sqlConn{db: db}

	mock.ExpectExec("INSERT INTO users").WithArgs(1, "gofr").
		WillReturnResult(sqlmock.NewResult(1, 1))

	err = s.Exec(t.Context(), "INSERT INTO users (id, name) VALUES (?, ?)", 1, "gofr")

	require.NoError(t, err)

	assert.NoError(t, mock.ExpectationsWereMet())
}

func Test_sqlConn_Select(t *testing.T) {
	db, mock, err := sqlmock.New()

	require.NoError(t, err)

	defer db.Close()

	s := &sqlConn{db: db}

	rows := sqlmock.NewRows([]string{"id", "name"}).
		AddRow(1, "gofr").
		AddRow(2, "dev")

	mock.ExpectQuery("SELECT id, name FROM users").WillReturnRows(rows)

	var result []map[string]any

	err = s.Select(t.Context(), &result, "SELECT id, name FROM users")

	require.NoError(t, err)

	assert.Len(t, result, 2)
	assert.Equal(t, "gofr", result[0]["name"])
	assert.Equal(t, int64(1), result[0]["id"])
	assert.Equal(t, "dev", result[1]["name"])
	assert.Equal(t, int64(2), result[1]["id"])

	assert.NoError(t, mock.ExpectationsWereMet())
}

func Test_Oracle_InvalidHostName(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	c := New(&Config{
		Host:     "invalid.hostname",
		Port:     1521,
		Username: "system",
		Password: "password",
		Service:  "FREEPDB1",
	})

	mockLogger := NewMockLogger(ctrl)

	c.UseLogger(mockLogger)

	mockLogger.EXPECT().Debugf(gomock.Any())
	mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()

	c.Connect()
}

func Test_sqlConn_InvalidInsertQuery(t *testing.T) {
	db, mock, err := sqlmock.New()

	require.NoError(t, err)

	defer db.Close()

	s := &sqlConn{db: db}

	mock.ExpectExec("INSERT INTO bad_table").WillReturnError(errTableNotExist)

	err = s.Exec(t.Context(), "INSERT INTO bad_table (id) VALUES (?)", 1)

	require.Error(t, err)

	assert.Contains(t, err.Error(), "table or view does not exist")

	assert.NoError(t, mock.ExpectationsWereMet())
}

func Test_Oracle_ConnectionTimeout(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	c := New(&Config{
		Host:     "10.255.255.1",
		Port:     1521,
		Username: "system",
		Password: "password",
		Service:  "FREEPDB1",
	})

	mockLogger := NewMockLogger(ctrl)

	c.UseLogger(mockLogger)

	mockLogger.EXPECT().Debugf(gomock.Any())
	mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()

	c.Connect()
}

func Test_Oracle_ConnectionError(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	c := New(&Config{
		Host:     "localhost",
		Port:     1521,
		Username: "wrong_user",
		Password: "wrong_pass",
		Service:  "FREEPDB1",
	})

	mockLogger := NewMockLogger(ctrl)

	c.UseLogger(mockLogger)

	mockLogger.EXPECT().Debugf(gomock.Any())
	mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()

	c.Connect()
}

func Test_Connect_InvalidHost(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	c := New(&Config{Host: "", Port: 1521, Username: "u", Password: "p", Service: "s"})

	mockLogger := NewMockLogger(ctrl)

	c.UseLogger(mockLogger)

	mockLogger.EXPECT().Errorf("invalid OracleDB host: host is empty")

	c.Connect()
}

func Test_Connect_InvalidPort(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	c := New(&Config{Host: "h", Port: 0, Username: "u", Password: "p", Service: "s"})

	mockLogger := NewMockLogger(ctrl)

	c.UseLogger(mockLogger)

	mockLogger.EXPECT().Errorf("invalid OracleDB port: %v", 0)

	c.Connect()
}

func Test_sqlConn_Exec_Errors(t *testing.T) {
	db, mock, _ := sqlmock.New()

	defer db.Close()

	s := &sqlConn{db: db}

	mock.ExpectExec("BAD QUERY").WillReturnError(errSomeTest)

	err := s.Exec(t.Context(), "BAD QUERY")

	require.Error(t, err)
}

func Test_sqlConn_Select_ColumnsError(t *testing.T) {
	db, mock, _ := sqlmock.New()

	defer db.Close()

	s := &sqlConn{db: db}

	mock.ExpectQuery("SELECT").WillReturnError(errQueryTest)

	var dest []map[string]any

	err := s.Select(t.Context(), &dest, "SELECT * FROM dual")

	require.Error(t, err)
}

func Test_sqlConn_Ping(t *testing.T) {
	db, _, _ := sqlmock.New()

	defer db.Close()

	s := &sqlConn{db: db}

	err := s.Ping(t.Context())

	require.NoError(t, err)
}

func Test_Oracle_Begin_Success(t *testing.T) {
	// Create a mock DB with sqlmock
	db, mock, err := sqlmock.New()
	require.NoError(t, err)

	defer db.Close()

	// Create client with mocked connection
	ctrl := gomock.NewController(t)
	mockLogger := NewMockLogger(ctrl)

	c := Client{
		conn:   &sqlConn{db: db},
		logger: mockLogger,
	}

	// Expect Begin to be called and debug log to be recorded
	mock.ExpectBegin()
	mockLogger.EXPECT().Debug(gomock.Any())

	// Call Begin
	tx, err := c.Begin()
	require.NoError(t, err)
	require.NotNil(t, tx)

	// Verify expectations
	assert.NoError(t, mock.ExpectationsWereMet())
}

func Test_Oracle_Begin_NoConnection(t *testing.T) {
	c := Client{conn: nil}

	tx, err := c.Begin()
	require.Error(t, err)
	require.Nil(t, tx)
	assert.ErrorIs(t, err, errNoConnection)
}

// func Test_Oracle_Begin_InvalidConnType(t *testing.T) {
// 	c := Client{
// 		conn: &struct{}{}, // Not a sqlConn
// 	}
//
// 	tx, err := c.Begin()
// 	require.Error(t, err)
// 	require.Nil(t, tx)
// 	assert.ErrorIs(t, err, errInvalidConnType)
// }

func Test_OracleTx_ExecContext(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)

	defer db.Close()

	// Begin a transaction
	mock.ExpectBegin()

	sqlTx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)

	// Create mock logger
	ctrl := gomock.NewController(t)
	mockLogger := NewMockLogger(ctrl)
	mockLogger.EXPECT().Debug(gomock.Any())

	// Create oracle transaction
	tx := &oracleTx{tx: sqlTx, logger: mockLogger}

	// Set up expectations for the exec
	mock.ExpectExec("INSERT INTO users").WithArgs(1, "test").
		WillReturnResult(sqlmock.NewResult(1, 1))

	// Execute the query
	err = tx.ExecContext(context.Background(), "INSERT INTO users (id, name) VALUES (?, ?)", 1, "test")
	require.NoError(t, err)

	// Verify expectations
	assert.NoError(t, mock.ExpectationsWereMet())
}

func Test_OracleTx_SelectContext(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)

	defer db.Close()

	// Begin a transaction
	mock.ExpectBegin()

	sqlTx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)

	// Create mock logger
	ctrl := gomock.NewController(t)
	mockLogger := NewMockLogger(ctrl)
	mockLogger.EXPECT().Debug(gomock.Any())

	// Create oracle transaction
	tx := &oracleTx{tx: sqlTx, logger: mockLogger}

	// Set up expectations for the query
	columns := []string{"id", "name"}
	rows := sqlmock.NewRows(columns).
		AddRow(1, "gofr").
		AddRow(2, "dev")

	mock.ExpectQuery("SELECT id, name FROM users").WillReturnRows(rows)

	// Execute the query
	var result []map[string]any

	err = tx.SelectContext(context.Background(), &result, "SELECT id, name FROM users")
	require.NoError(t, err)

	// Verify results
	require.Len(t, result, 2)
	assert.Equal(t, "gofr", result[0]["name"])
	assert.Equal(t, int64(1), result[0]["id"])

	// Verify expectations
	assert.NoError(t, mock.ExpectationsWereMet())
}

func Test_OracleTx_Commit(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)

	defer db.Close()

	mock.ExpectBegin()

	sqlTx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)

	ctrl := gomock.NewController(t)
	mockLogger := NewMockLogger(ctrl)
	mockLogger.EXPECT().Debug(gomock.Any())

	tx := &oracleTx{tx: sqlTx, logger: mockLogger}

	mock.ExpectCommit()

	err = tx.Commit()
	require.NoError(t, err)

	assert.NoError(t, mock.ExpectationsWereMet())
}

func Test_OracleTx_Rollback(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)

	defer db.Close()

	mock.ExpectBegin()

	sqlTx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)

	ctrl := gomock.NewController(t)
	mockLogger := NewMockLogger(ctrl)
	mockLogger.EXPECT().Debug(gomock.Any())

	tx := &oracleTx{tx: sqlTx, logger: mockLogger}

	mock.ExpectRollback()

	err = tx.Rollback()
	require.NoError(t, err)

	assert.NoError(t, mock.ExpectationsWereMet())
}

// oracleSlowCall is how long the fake driver takes. Every recorded duration must cover it.
const oracleSlowCall = 50 * time.Millisecond

// Test_Oracle_OperationDurationCoversTheDriverCall pins the same defect fixed in clickhouse: the
// deferred sendOperationStats sat AFTER the driver call, and `defer f(time.Now())` evaluates its
// arguments where the defer statement is, not where it runs. The start instant was therefore taken
// once the work had already finished, and every oracle.*.duration attribute and Log.Duration read as
// ~0 regardless of how long the query took.
//
// Asserting a floor of the fake driver's own sleep is what makes this a test of the ordering rather
// than of the clock: it cannot pass unless the timestamp is taken before the call.
func Test_Oracle_OperationDurationCoversTheDriverCall(t *testing.T) {
	const query = "SELECT id FROM users WHERE id = :1"

	var dest []struct{}

	tests := []struct {
		desc      string
		method    string
		driverErr error
		expect    func(conn *MockConnection, driverErr error)
		call      func(ctx context.Context, c *Client) error
	}{
		{desc: "exec", method: "exec", expect: expectSlowOracleExec, call: func(ctx context.Context, c *Client) error {
			return c.Exec(ctx, query, 1)
		}},
		{desc: "exec error", method: "exec", driverErr: errExecTest, expect: expectSlowOracleExec,
			call: func(ctx context.Context, c *Client) error { return c.Exec(ctx, query, 1) }},
		{desc: "select", method: "select", expect: expectSlowOracleSelect(&dest), call: func(ctx context.Context, c *Client) error {
			return c.Select(ctx, &dest, query, 1)
		}},
		{desc: "select error", method: "select", driverErr: errSelectTest, expect: expectSlowOracleSelect(&dest),
			call: func(ctx context.Context, c *Client) error { return c.Select(ctx, &dest, query, 1) }},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			mockConn, mockLogger, c := getOracleTestConnection(t)

			span := &oracleRecordingSpan{attrs: map[attribute.Key]attribute.Value{}}
			c.tracer = &oracleRecordingTracer{span: span}

			tc.expect(mockConn, tc.driverErr)

			var logged *Log

			mockLogger.EXPECT().Debug(gomock.Any()).Do(func(args ...any) { logged, _ = args[0].(*Log) })

			err := tc.call(t.Context(), &c)

			if tc.driverErr != nil {
				require.ErrorIs(t, err, tc.driverErr)
			} else {
				require.NoError(t, err)
			}

			floor := oracleSlowCall.Microseconds()

			require.NotNil(t, logged, "the debug log carrying the duration must have been emitted")
			assert.GreaterOrEqual(t, logged.Duration, floor, "Log.Duration must cover the driver call (µs)")

			attr, ok := span.attrs[attribute.Key("oracle."+tc.method+".duration")]
			require.True(t, ok, "the span must carry an oracle.%s.duration attribute", tc.method)
			assert.GreaterOrEqual(t, attr.AsInt64(), floor, "span duration must cover the driver call (µs)")
			assert.Equal(t, 1, span.ends, "the span must be ended exactly once")
		})
	}
}

func expectSlowOracleExec(conn *MockConnection, driverErr error) {
	conn.EXPECT().Exec(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(context.Context, string, ...any) error {
			time.Sleep(oracleSlowCall)
			return driverErr
		})
}

func expectSlowOracleSelect(dest any) func(conn *MockConnection, driverErr error) {
	return func(conn *MockConnection, driverErr error) {
		conn.EXPECT().Select(gomock.Any(), dest, gomock.Any(), gomock.Any()).
			DoAndReturn(func(context.Context, any, string, ...any) error {
				time.Sleep(oracleSlowCall)
				return driverErr
			})
	}
}

// oracleRecordingSpan keeps the attributes set on it and counts End calls.
type oracleRecordingSpan struct {
	noop.Span

	attrs map[attribute.Key]attribute.Value
	ends  int
}

func (s *oracleRecordingSpan) SetAttributes(kv ...attribute.KeyValue) {
	for _, a := range kv {
		s.attrs[a.Key] = a.Value
	}
}

func (s *oracleRecordingSpan) End(...trace.SpanEndOption) { s.ends++ }

type oracleRecordingTracer struct {
	noop.Tracer

	span *oracleRecordingSpan
}

func (t *oracleRecordingTracer) Start(ctx context.Context, _ string,
	_ ...trace.SpanStartOption) (context.Context, trace.Span) {
	return ctx, t.span
}

func newTestOracleTx(t *testing.T) (*oracleTx, sqlmock.Sqlmock, *MockLogger) {
	t.Helper()

	db, mock, err := sqlmock.New()
	require.NoError(t, err)

	t.Cleanup(func() { db.Close() })

	mock.ExpectBegin()

	sqlTx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)

	mockLogger := NewMockLogger(gomock.NewController(t))

	return &oracleTx{tx: sqlTx, logger: mockLogger}, mock, mockLogger
}

func Test_Oracle_Begin_Errors(t *testing.T) {
	tests := []struct {
		desc       string
		conn       func(t *testing.T, mock sqlmock.Sqlmock, db *sql.DB) Connection
		setupMocks func(mock sqlmock.Sqlmock, logger *MockLogger)
		expErr     error
	}{
		{
			desc: "connection is not a sql connection",
			conn: func(t *testing.T, _ sqlmock.Sqlmock, _ *sql.DB) Connection {
				t.Helper()
				return NewMockConnection(gomock.NewController(t))
			},
			setupMocks: func(sqlmock.Sqlmock, *MockLogger) {},
			expErr:     errInvalidConnType,
		},
		{
			desc: "begin transaction fails",
			conn: func(_ *testing.T, _ sqlmock.Sqlmock, db *sql.DB) Connection {
				return &sqlConn{db: db}
			},
			setupMocks: func(mock sqlmock.Sqlmock, logger *MockLogger) {
				mock.ExpectBegin().WillReturnError(errBeginTest)
				logger.EXPECT().Errorf("failed to begin transaction: %v", errBeginTest)
			},
			expErr: errBeginTest,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)

			defer db.Close()

			mockLogger := NewMockLogger(gomock.NewController(t))
			tc.setupMocks(mock, mockLogger)

			c := Client{conn: tc.conn(t, mock, db), logger: mockLogger}

			tx, err := c.Begin()

			require.ErrorIs(t, err, tc.expErr)
			assert.Nil(t, tx)
			assert.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func Test_OracleTx_SelectContext_Errors(t *testing.T) {
	tests := []struct {
		desc      string
		dest      any
		setupMock func(mock sqlmock.Sqlmock)
		expErr    error
	}{
		{
			desc:      "destination is not a pointer to slice",
			dest:      []map[string]any{},
			setupMock: func(sqlmock.Sqlmock) {},
			expErr:    errInvalidDestType,
		},
		{
			desc: "query fails",
			dest: &[]map[string]any{},
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectQuery("SELECT id FROM users").WillReturnError(errQueryTest)
			},
			expErr: errQueryTest,
		},
		{
			desc: "row iteration fails",
			dest: &[]map[string]any{},
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectQuery("SELECT id FROM users").
					WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1).RowError(0, errRowTest))
			},
			expErr: errRowTest,
		},
		{
			desc: "destination slice has wrong element type",
			dest: &[]int{},
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectQuery("SELECT id FROM users").
					WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
			},
			expErr: errInvalidDestType,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			tx, mock, _ := newTestOracleTx(t)
			tc.setupMock(mock)

			err := tx.SelectContext(t.Context(), tc.dest, "SELECT id FROM users")

			require.ErrorIs(t, err, tc.expErr)
			assert.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func Test_OracleTx_CommitRollback_Errors(t *testing.T) {
	tests := []struct {
		desc       string
		setupMocks func(mock sqlmock.Sqlmock, logger *MockLogger)
		op         func(tx *oracleTx) error
		expErr     error
	}{
		{
			desc: "commit fails",
			setupMocks: func(mock sqlmock.Sqlmock, logger *MockLogger) {
				mock.ExpectCommit().WillReturnError(errCommitTest)
				logger.EXPECT().Debug(gomock.Any())
				logger.EXPECT().Errorf("transaction commit failed: %v", errCommitTest)
			},
			op:     func(tx *oracleTx) error { return tx.Commit() },
			expErr: errCommitTest,
		},
		{
			desc: "rollback fails",
			setupMocks: func(mock sqlmock.Sqlmock, logger *MockLogger) {
				mock.ExpectRollback().WillReturnError(errRollbackTest)
				logger.EXPECT().Debug(gomock.Any())
				logger.EXPECT().Errorf("transaction rollback failed: %v", errRollbackTest)
			},
			op:     func(tx *oracleTx) error { return tx.Rollback() },
			expErr: errRollbackTest,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			tx, mock, mockLogger := newTestOracleTx(t)
			tc.setupMocks(mock, mockLogger)

			err := tc.op(tx)

			require.ErrorIs(t, err, tc.expErr)
			assert.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func Test_sqlConn_Select_Errors(t *testing.T) {
	tests := []struct {
		desc      string
		dest      any
		setupMock func(mock sqlmock.Sqlmock)
		expErr    error
	}{
		{
			desc: "row iteration fails",
			dest: &[]map[string]any{},
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectQuery("SELECT id FROM dual").
					WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1).RowError(0, errRowTest))
			},
			expErr: errRowTest,
		},
		{
			desc: "destination slice has wrong element type",
			dest: &[]int{},
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectQuery("SELECT id FROM dual").
					WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
			},
			expErr: errInvalidDestType,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)

			defer db.Close()

			tc.setupMock(mock)

			s := &sqlConn{db: db}

			err = s.Select(t.Context(), tc.dest, "SELECT id FROM dual")

			require.ErrorIs(t, err, tc.expErr)
			assert.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// Test_Oracle_HealthCheck_PingUsesCallerContext verifies that HealthCheck correctly
// propagates the caller's context down to the underlying connection's Ping method.
func Test_Oracle_HealthCheck_PingUsesCallerContext(t *testing.T) {
	mockConn, _, c := getOracleTestConnection(t)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	// Expect Ping to receive the exact context passed into HealthCheck.
	mockConn.EXPECT().Ping(ctx).Return(context.Canceled)

	resp, err := c.HealthCheck(ctx)

	require.ErrorIs(t, err, errStatusDown)

	health, ok := resp.(*Health)
	require.True(t, ok)
	assert.Equal(t, StatusDown, health.Status)
}

// Test_Select_InvalidDestType_Cases tests that Select validates destination pointer types
// (rejecting non-slice pointers like &map or &struct) prior to invoking the database driver.
func Test_Select_InvalidDestType_Cases(t *testing.T) {
	tests := []struct {
		desc string
		dest any
	}{
		{desc: "pointer to map", dest: &map[string]any{}},
		{desc: "pointer to struct", dest: &Health{}},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			mockConn, _, c := getOracleTestConnection(t)

			// Select should fail fast on type validation without making any call to the connection.
			mockConn.EXPECT().Select(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

			err := c.Select(t.Context(), tc.dest, "SELECT 1 FROM dual")

			require.ErrorIs(t, err, errInvalidDestType)
		})
	}
}

func newUnconnectedClient(t *testing.T) *Client {
	t.Helper()

	ctrl := gomock.NewController(t)
	mockLogger := NewMockLogger(ctrl)

	c := New(&Config{Host: ""})
	c.UseLogger(mockLogger)

	mockLogger.EXPECT().Errorf("invalid OracleDB host: host is empty")

	c.Connect()

	return c
}

func TestClient_Connect_RegistersHistogram(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)

	c := New(&Config{Host: ""})
	c.UseLogger(mockLogger)
	c.UseMetrics(mockMetrics)

	mockLogger.EXPECT().Errorf("invalid OracleDB host: host is empty")
	mockMetrics.EXPECT().NewHistogram("app_oracle_stats", gomock.Any(), gomock.Any()).Times(1)

	c.Connect()
}

func TestClient_Exec_RecordsHistogram(t *testing.T) {
	mockConn, mockLogger, c := getOracleTestConnection(t)
	mockMetrics := NewMockMetrics(gomock.NewController(t))
	c.metrics = mockMetrics

	const insertQuery = "\n\tinsert INTO users (id) VALUES (1)"

	mockConn.EXPECT().Exec(gomock.Any(), insertQuery).Return(nil)
	mockLogger.EXPECT().Debug(gomock.Any())
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "app_oracle_stats", gomock.Any(),
		"hostname", "localhost", "database", "FREEPDB1", "type", "INSERT")

	require.NoError(t, c.Exec(t.Context(), insertQuery))
}

func TestGetOperationType(t *testing.T) {
	assert.Equal(t, "SELECT", getOperationType("select 1 FROM dual"))
	assert.Equal(t, "MERGE", getOperationType("\n\tMerge\nINTO users"))
	assert.Empty(t, getOperationType(" \n"))
}

func TestClient_Select_RecordsHistogram(t *testing.T) {
	mockConn, mockLogger, c := getOracleTestConnection(t)
	mockMetrics := NewMockMetrics(gomock.NewController(t))
	c.metrics = mockMetrics

	dest := &[]map[string]any{}

	mockConn.EXPECT().Select(gomock.Any(), dest, "SELECT 1").Return(nil)
	mockLogger.EXPECT().Debug(gomock.Any())
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "app_oracle_stats", gomock.Any(),
		"hostname", "localhost", "database", "FREEPDB1", "type", "SELECT")

	require.NoError(t, c.Select(t.Context(), dest, "SELECT 1"))
}

func TestClient_Exec_NoConnection(t *testing.T) {
	c := newUnconnectedClient(t)

	var err error

	require.NotPanics(t, func() { err = c.Exec(t.Context(), "SELECT 1") })
	require.ErrorIs(t, err, errNoConnection)
}

func TestClient_Select_NoConnection(t *testing.T) {
	c := newUnconnectedClient(t)

	var err error

	require.NotPanics(t, func() { err = c.Select(t.Context(), &[]map[string]any{}, "SELECT 1") })
	require.ErrorIs(t, err, errNoConnection)
}

func TestClient_HealthCheck_NoConnection(t *testing.T) {
	c := newUnconnectedClient(t)

	var (
		res any
		err error
	)

	require.NotPanics(t, func() { res, err = c.HealthCheck(t.Context()) })
	require.ErrorIs(t, err, errNoConnection)

	h, ok := res.(*Health)
	require.True(t, ok)
	assert.Equal(t, StatusDown, h.Status)
}
