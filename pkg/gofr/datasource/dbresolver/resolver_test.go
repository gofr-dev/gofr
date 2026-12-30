package dbresolver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/mock/gomock"
	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/datasource"
	gofrSQL "gofr.dev/pkg/gofr/datasource/sql"
)

var (
	errTestReplicaFailed = errors.New("replica connection failed")
	errTestConnRefused   = errors.New("connection refused")
)

const (
	healthStatusUP   = "UP"
	healthStatusDOWN = "DOWN"
)

// Mocks contains all the dependencies needed for testing.
type Mocks struct {
	Ctrl         *gomock.Controller
	Primary      *MockDB
	Replicas     []container.DB
	MockReplicas []*MockDB
	Strategy     *MockStrategy
	Logger       MockLogger
	Metrics      Metrics
	Resolver     *Resolver
}

// setupMocks creates and returns common mocks used in tests.
func setupMocks(t *testing.T) *Mocks {
	t.Helper()

	// Create controller and mocks.
	ctrl := gomock.NewController(t)
	mockPrimary := NewMockDB(ctrl)
	mockReplica1 := NewMockDB(ctrl)
	mockReplica2 := NewMockDB(ctrl)

	// Create both typed and interface versions of replicas.
	typedMockReplicas := []*MockDB{mockReplica1, mockReplica2}

	mockReplicas := make([]container.DB, len(typedMockReplicas))
	for i, r := range typedMockReplicas {
		mockReplicas[i] = r
	}

	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	mockStrategy := NewMockStrategy(ctrl)

	mockMetrics.EXPECT().NewHistogram("dbresolver_query_duration",
		"Response time of DB resolver operations in microseconds",
		gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().NewGauge(gomock.Any(), gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().SetGauge(gomock.Any(), gomock.Any()).AnyTimes()

	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), gomock.Any(), gomock.Any(),
		gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	mockLogger.EXPECT().Logf(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()

	mocks := &Mocks{
		Ctrl:         ctrl,
		Primary:      mockPrimary,
		Replicas:     mockReplicas,
		MockReplicas: typedMockReplicas,
		Strategy:     mockStrategy,
		Logger:       *mockLogger,
		Metrics:      mockMetrics,
	}

	replicaWrappers := make([]*replicaWrapper, len(mockReplicas))
	for i, r := range mockReplicas {
		replicaWrappers[i] = &replicaWrapper{
			db:      r,
			breaker: newCircuitBreaker(5, 30*time.Second),
		}
	}

	mocks.Resolver = &Resolver{
		primary:      mockPrimary,
		replicas:     replicaWrappers,
		strategy:     mockStrategy,
		readFallback: true,
		tracer:       otel.GetTracerProvider().Tracer("gofr-dbresolver"),
		logger:       mockLogger,
		metrics:      mockMetrics,
		stats:        &statistics{},
		stopChan:     make(chan struct{}),
		once:         sync.Once{},
	}

	return mocks
}

// MockResult is a mock of sql.Result interface.
type MockResult struct {
	ctrl     *gomock.Controller
	recorder *MockResultMockRecorder
}

// MockResultMockRecorder is the mock recorder for MockResult.
type MockResultMockRecorder struct {
	mock *MockResult
}

// NewMockResult creates a new mock instance.
func NewMockResult(ctrl *gomock.Controller) *MockResult {
	mock := &MockResult{ctrl: ctrl}
	mock.recorder = &MockResultMockRecorder{mock}

	return mock
}

// EXPECT returns an object that allows the caller to indicate expected use.
func (m *MockResult) EXPECT() *MockResultMockRecorder {
	return m.recorder
}

// LastInsertId mocks base method.
func (m *MockResult) LastInsertId() (int64, error) {
	ret := m.ctrl.Call(m, "LastInsertId")

	ret0, _ := ret[0].(int64)
	ret1, _ := ret[1].(error)

	return ret0, ret1
}

// LastInsertId indicates an expected call of LastInsertId.
func (mr *MockResultMockRecorder) LastInsertId() *gomock.Call {
	return mr.mock.ctrl.RecordCallWithMethodType(mr.mock, "LastInsertId", reflect.TypeOf((*MockResult)(nil).LastInsertId))
}

// RowsAffected mocks base method.
func (m *MockResult) RowsAffected() (int64, error) {
	ret := m.ctrl.Call(m, "RowsAffected")
	ret0, _ := ret[0].(int64)
	ret1, _ := ret[1].(error)

	return ret0, ret1
}

// RowsAffected indicates an expected call of RowsAffected.
func (mr *MockResultMockRecorder) RowsAffected() *gomock.Call {
	return mr.mock.ctrl.RecordCallWithMethodType(mr.mock, "RowsAffected", reflect.TypeOf((*MockResult)(nil).RowsAffected))
}

func TestResolver_Query_ReadGoesToReplica(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	expectedRows := &sql.Rows{}
	readQuery := "SELECT * FROM users"

	ctx := WithHTTPMethod(t.Context(), "GET")

	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().QueryContext(gomock.Any(), readQuery).Return(expectedRows, nil)

	rows, err := mocks.Resolver.QueryContext(ctx, readQuery)

	require.NoError(t, err)
	assert.NoError(t, rows.Err())
	assert.Equal(t, expectedRows, rows)
}

func TestResolver_Query_WriteGoesToPrimary(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	expectedRows := &sql.Rows{}
	writeQuery := "INSERT INTO users (name) VALUES (?)"
	args := []any{"test_user"}

	mocks.Primary.EXPECT().QueryContext(gomock.Any(), writeQuery, args[0]).Return(expectedRows, nil)

	rows, err := mocks.Resolver.Query(writeQuery, args[0])

	require.NoError(t, err)
	assert.NoError(t, rows.Err())
	assert.Equal(t, expectedRows, rows)
}

func TestResolver_QueryContext_ReadGoesToReplica(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	expectedRows := &sql.Rows{}
	readQuery := "SELECT * FROM users WHERE id = ?"
	args := []any{1}

	ctx := WithHTTPMethod(t.Context(), "GET")

	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().QueryContext(gomock.Any(), readQuery, args[0]).Return(expectedRows, nil)

	rows, err := mocks.Resolver.QueryContext(ctx, readQuery, args[0])

	require.NoError(t, err)
	require.NoError(t, rows.Err())
	assert.NotNil(t, rows)
	assert.Equal(t, expectedRows, rows)
}

func TestResolver_QueryContext_WriteGoesToPrimary(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	expectedRows := &sql.Rows{}
	writeQuery := "INSERT INTO users (name) VALUES (?)"
	args := []any{"test_user"}

	mocks.Primary.EXPECT().QueryContext(gomock.Any(), writeQuery, args[0]).Return(expectedRows, nil)

	rows, err := mocks.Resolver.QueryContext(t.Context(), writeQuery, args[0])

	require.NoError(t, err)
	assert.NoError(t, rows.Err())
	assert.Equal(t, expectedRows, rows)
}

func TestQueryRowTraceLifetime(t *testing.T) {
	for _, target := range []string{"primary", "replica"} {
		t.Run(target, func(t *testing.T) {
			mocks := setupMocks(t)
			recorder := tracetest.NewSpanRecorder()

			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			defer func() { require.NoError(t, tp.Shutdown(t.Context())) }()

			withTracer(tp.Tracer("resolver"))(mocks.Resolver)

			ctx, caller := tp.Tracer("test").Start(t.Context(), "caller")
			defer caller.End()

			db := mocks.Primary

			if target == "replica" {
				ctx = WithHTTPMethod(ctx, "GET")

				mocks.Strategy.EXPECT().Next(2).Return(0)
				db = mocks.MockReplicas[0]
			}

			db.EXPECT().QueryRowContext(gomock.Any(), "SELECT 1").DoAndReturn(
				func(queryCtx context.Context, _ string, _ ...any) *sql.Row {
					require.True(t, trace.SpanFromContext(queryCtx).IsRecording())
					_, query := tp.Tracer("driver").Start(queryCtx, "sql.conn.query")
					query.End()

					return &sql.Row{}
				})

			mocks.Resolver.QueryRowContext(ctx, "SELECT 1")

			spans := recorder.Ended()
			require.Len(t, spans, 2)
			assert.Equal(t, "dbresolver-query-row", spans[1].Name())
			assert.Equal(t, caller.SpanContext(), spans[1].Parent())
			assert.Equal(t, spans[1].SpanContext(), spans[0].Parent())

			for _, attr := range spans[1].Attributes() {
				assert.NotEqual(t, "dbresolver.query", string(attr.Key))
			}
		})
	}
}

func TestResolver_QueryRow_ReadGoesToReplica(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	expectedRow := &sql.Row{}
	readQuery := "SELECT * FROM users WHERE id = ?"
	args := []any{1}

	ctx := WithHTTPMethod(t.Context(), "GET")

	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().QueryRowContext(gomock.Any(), readQuery, args[0]).Return(expectedRow)

	row := mocks.Resolver.QueryRowContext(ctx, readQuery, args[0])

	assert.NotNil(t, row)
	assert.NoError(t, row.Err())
}
func TestResolver_QueryRow_WriteGoesToPrimary(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	expectedRow := &sql.Row{}
	writeQuery := "INSERT INTO users (name) VALUES (?) RETURNING id"
	args := []any{"test_user"}

	mocks.Primary.EXPECT().QueryRowContext(gomock.Any(), writeQuery, args[0]).Return(expectedRow)

	row := mocks.Resolver.QueryRow(writeQuery, args[0])

	assert.NotNil(t, row)
	assert.NoError(t, row.Err())
}

func TestResolver_QueryRowContext_ReadGoesToReplica(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	expectedRow := &sql.Row{}
	readQuery := "SELECT * FROM users WHERE id = ?"
	args := []any{1}

	ctx := WithHTTPMethod(t.Context(), "GET")

	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().QueryRowContext(gomock.Any(), readQuery, args[0]).Return(expectedRow)

	row := mocks.Resolver.QueryRowContext(ctx, readQuery, args[0])

	assert.NotNil(t, row)
	assert.NoError(t, row.Err())
}

func TestResolver_QueryRowContext_WriteGoesToPrimary(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	expectedRow := &sql.Row{}
	writeQuery := "INSERT INTO users (name) VALUES (?) RETURNING id"
	args := []any{"test_user"}

	mocks.Primary.EXPECT().QueryRowContext(gomock.Any(), writeQuery, args[0]).Return(expectedRow)

	row := mocks.Resolver.QueryRowContext(t.Context(), writeQuery, args[0])

	assert.NotNil(t, row)
	assert.NoError(t, row.Err())
}

func TestResolver_ExecContext_GoesToPrimary(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	expectedResult := NewMockResult(mocks.Ctrl)
	writeQuery := "UPDATE users SET name = ? WHERE id = ?"
	args := []any{"new_name", 1}

	mocks.Primary.EXPECT().ExecContext(gomock.Any(), writeQuery, args[0], args[1]).Return(expectedResult, nil)

	result, err := mocks.Resolver.ExecContext(t.Context(), writeQuery, args[0], args[1])

	require.NoError(t, err)
	assert.Equal(t, expectedResult, result)
}

func TestResolver_Exec_GoesToPrimary(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	expectedResult := NewMockResult(mocks.Ctrl)
	writeQuery := "UPDATE users SET name = ? WHERE id = ?"
	args := []any{"new_name", 1}

	mocks.Primary.EXPECT().ExecContext(gomock.Any(), writeQuery, args[0], args[1]).Return(expectedResult, nil)

	result, err := mocks.Resolver.Exec(writeQuery, args[0], args[1])

	require.NoError(t, err)
	assert.Equal(t, expectedResult, result)
}

func TestResolver_Select_ReadGoesToReplica(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	data := &struct{ Name string }{}
	readQuery := "SELECT name FROM users WHERE id = ?"
	args := []any{1}

	ctx := WithHTTPMethod(t.Context(), "GET")

	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().Select(gomock.Any(), data, readQuery, args[0])

	mocks.Resolver.Select(ctx, data, readQuery, args[0])
}

func TestResolver_Select_WriteGoesToPrimary(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	data := &struct{ ID int64 }{}
	writeQuery := "INSERT INTO users (name) VALUES (?) RETURNING id"
	args := []any{"test_user"}

	mocks.Primary.EXPECT().Select(gomock.Any(), data, writeQuery, args[0])

	mocks.Resolver.Select(t.Context(), data, writeQuery, args[0])
}

func TestResolver_Prepare_GoesToPrimary(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	expectedStmt := &sql.Stmt{}
	query := "SELECT * FROM users WHERE id = ?"

	mocks.Primary.EXPECT().Prepare(query).Return(expectedStmt, nil)

	stmt, err := mocks.Resolver.Prepare(query)

	require.NoError(t, err)
	assert.Equal(t, expectedStmt, stmt)
}

func TestResolver_Begin_GoesToPrimary(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	expectedTx := &gofrSQL.Tx{}

	mocks.Primary.EXPECT().Begin().Return(expectedTx, nil)

	tx, err := mocks.Resolver.Begin()

	require.NoError(t, err)
	assert.Equal(t, expectedTx, tx)
}

type txCtxKey struct{}

// beginTxContextDB is a primary that, like *gofrSQL.DB from gofr.dev v1.65.0, has BeginTxContext.
// The generated MockDB lacks the method because container.DB does not declare it yet.
type beginTxContextDB struct {
	*MockDB

	calls   int
	gotCtx  context.Context
	gotOpts *sql.TxOptions
	tx      *gofrSQL.Tx
}

func (d *beginTxContextDB) BeginTxContext(ctx context.Context, opts *sql.TxOptions) (*gofrSQL.Tx, error) {
	d.calls++
	d.gotCtx = ctx
	d.gotOpts = opts

	// database/sql refuses to begin on a canceled context; mirror that.
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return d.tx, nil
}

func TestResolver_BeginTxContext_GoesToPrimary(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	primary := &beginTxContextDB{MockDB: mocks.Primary, tx: &gofrSQL.Tx{}}
	mocks.Resolver.primary = primary

	// A GET request would send plain reads to a replica; a transaction must still go to the primary.
	ctx := context.WithValue(WithHTTPMethod(t.Context(), "GET"), txCtxKey{}, "request")
	opts := &sql.TxOptions{ReadOnly: true}

	tx, err := mocks.Resolver.BeginTxContext(ctx, opts)

	require.NoError(t, err)
	assert.Same(t, primary.tx, tx)
	assert.Equal(t, 1, primary.calls)
	assert.Equal(t, "request", primary.gotCtx.Value(txCtxKey{}), "primary must receive the caller's context")
	assert.Same(t, opts, primary.gotOpts)
	assert.Equal(t, uint64(1), mocks.Resolver.stats.totalQueries.Load())
}

func TestResolver_BeginTxContext_CanceledContextReachesPrimary(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	primary := &beginTxContextDB{MockDB: mocks.Primary, tx: &gofrSQL.Tx{}}
	mocks.Resolver.primary = primary

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	tx, err := mocks.Resolver.BeginTxContext(ctx, nil)

	require.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, tx)
	assert.Equal(t, 1, primary.calls)
	require.ErrorIs(t, primary.gotCtx.Err(), context.Canceled)
}

func TestResolver_BeginTxContext_PrimaryWithoutMethod(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	// mocks.Primary is a plain container.DB without BeginTxContext, like *gofrSQL.DB before v1.65.0.
	tx, err := mocks.Resolver.BeginTxContext(t.Context(), nil)

	require.ErrorIs(t, err, errBeginTxContextUnsupported)
	assert.Nil(t, tx)
	assert.Equal(t, uint64(0), mocks.Resolver.stats.totalQueries.Load())
}

func TestResolver_Dialect(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	expectedDialect := "mysql"
	mocks.Primary.EXPECT().Dialect().Return(expectedDialect)

	dialect := mocks.Resolver.Dialect()
	assert.Equal(t, expectedDialect, dialect)
}

func TestResolver_Close(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	// Test primary close
	mocks.Primary.EXPECT().Close().Return(nil)

	// Test replicas close
	for _, replica := range mocks.MockReplicas {
		replica.EXPECT().Close().Return(nil)
	}

	err := mocks.Resolver.Close()
	assert.NoError(t, err)
}

func TestResolver_Close_WithError(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	// Primary returns error
	mocks.Primary.EXPECT().Close().Return(errTestReplicaFailed)

	// Replicas don't error
	for _, replica := range mocks.MockReplicas {
		replica.EXPECT().Close().Return(nil)
	}

	err := mocks.Resolver.Close()
	assert.Equal(t, errTestReplicaFailed, err)
}

func TestResolver_QueryContext_WithFallback(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	expectedRows := &sql.Rows{}
	readQuery := "SELECT * FROM users"

	ctx := WithHTTPMethod(t.Context(), "GET")

	// First replica attempt fails
	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().QueryContext(gomock.Any(), readQuery).Return(nil, errTestReplicaFailed)

	mocks.Logger.EXPECT().Warn("Falling back to primary for read operation")

	// Fallback to primary succeeds
	mocks.Primary.EXPECT().QueryContext(gomock.Any(), readQuery).Return(expectedRows, nil)

	rows, err := mocks.Resolver.QueryContext(ctx, readQuery)

	require.NoError(t, rows.Err())
	require.NoError(t, err)
	assert.NotNil(t, rows)
}

func TestResolver_HealthCheck(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	primaryHealth := &datasource.Health{
		Status: healthStatusUP,
		Details: map[string]any{
			"connections": 5,
		},
	}

	replica1Health := &datasource.Health{
		Status: healthStatusUP,
		Details: map[string]any{
			"connections": 3,
		},
	}

	replica2Health := &datasource.Health{
		Status: healthStatusDOWN,
		Details: map[string]any{
			"error": "connection refused",
		},
	}

	mocks.Primary.EXPECT().HealthCheck().Return(primaryHealth)
	mocks.MockReplicas[0].EXPECT().HealthCheck().Return(replica1Health)
	mocks.MockReplicas[1].EXPECT().HealthCheck().Return(replica2Health)

	health := mocks.Resolver.HealthCheck()

	assert.Equal(t, healthStatusUP, health.Status)
	assert.Equal(t, primaryHealth, health.Details["primary"])

	replicas := health.Details["replicas"].([]any)
	assert.Len(t, replicas, 2)

	stats := health.Details["stats"].(map[string]any)
	assert.Contains(t, stats, "primaryReads")
	assert.Contains(t, stats, "replicaReads")
	assert.Contains(t, stats, "totalQueries")
}

func TestResolver_AddTrace(t *testing.T) {
	mocks := setupMocks(t)
	defer mocks.Ctrl.Finish()

	method := "query"

	_, span := mocks.Resolver.addTrace(t.Context(), method)

	assert.NotNil(t, span)
}

// setupNewResolverTest creates a test setup for NewResolver tests.
func setupNewResolverTest(t *testing.T, replicaCount int, expectLogger bool) (*gomock.Controller, *MockDB,
	[]container.DB, *MockLogger, *MockMetrics) {
	t.Helper()

	ctrl := gomock.NewController(t)
	mockPrimary := NewMockDB(ctrl)
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)

	// Create replicas
	replicas := make([]container.DB, replicaCount)
	for i := 0; i < replicaCount; i++ {
		replicas[i] = NewMockDB(ctrl)
	}

	// Set up common expectations
	mockMetrics.EXPECT().NewHistogram(gomock.Any(), gomock.Any(), gomock.Any()).Times(1)
	mockMetrics.EXPECT().NewGauge(gomock.Any(), gomock.Any()).Times(5)

	if expectLogger {
		mockLogger.EXPECT().Logf(gomock.Any(), gomock.Any()).Times(1)
	}

	return ctrl, mockPrimary, replicas, mockLogger, mockMetrics
}

func TestNewResolver_WithOptions(t *testing.T) {
	ctrl, mockPrimary, replicas, mockLogger, mockMetrics := setupNewResolverTest(t, 1, true)
	defer ctrl.Finish()

	customStrategy := NewMockStrategy(ctrl)
	resolver := NewResolver(mockPrimary, replicas, mockLogger, mockMetrics,
		WithStrategy(customStrategy),
		WithFallback(false),
	)

	dbResolver, ok := resolver.(*Resolver)
	require.True(t, ok)

	assert.Equal(t, customStrategy, dbResolver.strategy)
	assert.False(t, dbResolver.readFallback)
	assert.Len(t, dbResolver.replicas, 1)
}

func TestNewResolver_WithPrimaryRoutes(t *testing.T) {
	ctrl, mockPrimary, replicas, mockLogger, mockMetrics := setupNewResolverTest(t, 1, true)
	defer ctrl.Finish()

	routes := map[string]bool{
		"/api/v1/admin":  true,
		"/api/v2/write*": true,
		"/health":        true,
	}

	resolver := NewResolver(mockPrimary, replicas, mockLogger, mockMetrics,
		WithPrimaryRoutes(routes),
	)

	dbResolver, ok := resolver.(*Resolver)
	require.True(t, ok)

	assert.Len(t, dbResolver.primaryRoutes, 3)
	assert.Len(t, dbResolver.primaryPrefixes, 1)
	assert.Contains(t, dbResolver.primaryPrefixes, "/api/v2/write")
}

func TestNewResolver_NoReplicas(t *testing.T) {
	ctrl, mockPrimary, _, mockLogger, mockMetrics := setupNewResolverTest(t, 0, true)
	defer ctrl.Finish()

	resolver := NewResolver(mockPrimary, nil, mockLogger, mockMetrics)

	dbResolver, ok := resolver.(*Resolver)
	require.True(t, ok)

	assert.Empty(t, dbResolver.replicas)
	assert.Nil(t, dbResolver.strategy)
}

func TestNewResolver_NoLogger(t *testing.T) {
	ctrl, mockPrimary, replicas, _, mockMetrics := setupNewResolverTest(t, 1, false)
	defer ctrl.Finish()

	resolver := NewResolver(mockPrimary, replicas, nil, mockMetrics)

	dbResolver, ok := resolver.(*Resolver)
	require.True(t, ok)

	assert.Nil(t, dbResolver.logger)
}

func TestNewResolver_NoMetrics(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockPrimary := NewMockDB(ctrl)
	mockReplica := NewMockDB(ctrl)
	mockLogger := NewMockLogger(ctrl)

	mockLogger.EXPECT().Logf(gomock.Any(), gomock.Any()).Times(1)

	resolver := NewResolver(mockPrimary, []container.DB{mockReplica}, mockLogger, nil)

	dbResolver, ok := resolver.(*Resolver)
	require.True(t, ok)

	assert.Nil(t, dbResolver.metrics)
}

func TestResolver_QueryContext_NoReplicasConfigured(t *testing.T) {
	ctrl, mockPrimary, _, mockLogger, mockMetrics := setupNewResolverTest(t, 0, true)
	defer ctrl.Finish()

	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "dbresolver_query_duration", gomock.Any(), gomock.Any()).Times(1)

	resolver := NewResolver(mockPrimary, nil, mockLogger, mockMetrics)

	expectedRows := &sql.Rows{}
	readQuery := "SELECT * FROM users"
	ctx := WithHTTPMethod(t.Context(), "GET")

	mockPrimary.EXPECT().QueryContext(gomock.Any(), readQuery).Return(expectedRows, nil)

	rows, err := resolver.QueryContext(ctx, readQuery)

	require.NoError(t, rows.Err())
	require.NoError(t, err)
	assert.Equal(t, expectedRows, rows)
}

func TestResolver_ShouldUseReplica_WithRequestPath(t *testing.T) {
	ctrl, mockPrimary, replicas, mockLogger, mockMetrics := setupNewResolverTest(t, 1, true)
	defer ctrl.Finish()

	routes := map[string]bool{"/admin": true}

	resolver := NewResolver(mockPrimary, replicas, mockLogger, mockMetrics,
		WithPrimaryRoutes(routes),
	)

	dbResolver, ok := resolver.(*Resolver)
	require.True(t, ok)

	ctx := WithHTTPMethod(t.Context(), "GET")
	ctx = WithRequestPath(ctx, "/admin")

	useReplica := dbResolver.shouldUseReplica(ctx)
	assert.False(t, useReplica)
}

func TestResolver_ShouldUseReplica_WithPrefixMatch(t *testing.T) {
	ctrl, mockPrimary, replicas, mockLogger, mockMetrics := setupNewResolverTest(t, 1, true)
	defer ctrl.Finish()

	routes := map[string]bool{"/api/admin/*": true}

	resolver := NewResolver(mockPrimary, replicas, mockLogger, mockMetrics,
		WithPrimaryRoutes(routes),
	)

	dbResolver, ok := resolver.(*Resolver)
	require.True(t, ok)

	ctx := WithHTTPMethod(t.Context(), "GET")
	ctx = WithRequestPath(ctx, "/api/admin/users")

	useReplica := dbResolver.shouldUseReplica(ctx)
	assert.False(t, useReplica)
}

func TestResolver_ShouldUseReplica_NoPathMatch(t *testing.T) {
	ctrl, mockPrimary, replicas, mockLogger, mockMetrics := setupNewResolverTest(t, 1, true)
	defer ctrl.Finish()

	routes := map[string]bool{"/admin": true}

	resolver := NewResolver(mockPrimary, replicas, mockLogger, mockMetrics,
		WithPrimaryRoutes(routes),
	)

	dbResolver, ok := resolver.(*Resolver)
	require.True(t, ok)

	ctx := WithHTTPMethod(t.Context(), "GET")
	ctx = WithRequestPath(ctx, "/api/users")

	useReplica := dbResolver.shouldUseReplica(ctx)
	assert.True(t, useReplica)
}

func TestResolver_ShouldUseReplica_NoMethod(t *testing.T) {
	ctrl, mockPrimary, replicas, mockLogger, mockMetrics := setupNewResolverTest(t, 1, true)
	defer ctrl.Finish()

	resolver := NewResolver(mockPrimary, replicas, mockLogger, mockMetrics)

	dbResolver, ok := resolver.(*Resolver)
	require.True(t, ok)

	useReplica := dbResolver.shouldUseReplica(t.Context())
	assert.False(t, useReplica)
}

func TestResolver_IsPrimaryRoute_ExactMatch(t *testing.T) {
	ctrl, mockPrimary, replicas, mockLogger, mockMetrics := setupNewResolverTest(t, 1, true)
	defer ctrl.Finish()

	routes := map[string]bool{"/exact/path": true}

	resolver := NewResolver(mockPrimary, replicas, mockLogger, mockMetrics,
		WithPrimaryRoutes(routes),
	)

	dbResolver, ok := resolver.(*Resolver)
	require.True(t, ok)

	isPrimary := dbResolver.isPrimaryRoute("/exact/path")
	assert.True(t, isPrimary)
}

func TestResolver_IsPrimaryRoute_NoMatch(t *testing.T) {
	ctrl, mockPrimary, replicas, mockLogger, mockMetrics := setupNewResolverTest(t, 1, true)
	defer ctrl.Finish()

	routes := map[string]bool{"/admin": true}

	resolver := NewResolver(mockPrimary, replicas, mockLogger, mockMetrics,
		WithPrimaryRoutes(routes),
	)

	dbResolver, ok := resolver.(*Resolver)
	require.True(t, ok)

	isPrimary := dbResolver.isPrimaryRoute("/api/users")
	assert.False(t, isPrimary)
}

func TestResolver_UpdateMetrics_NoMetrics(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockPrimary := NewMockDB(ctrl)
	mockReplica := NewMockDB(ctrl)
	mockLogger := NewMockLogger(ctrl)

	mockLogger.EXPECT().Logf(gomock.Any(), gomock.Any()).Times(1)

	resolver := NewResolver(mockPrimary, []container.DB{mockReplica}, mockLogger, nil)

	dbResolver, ok := resolver.(*Resolver)
	require.True(t, ok)

	dbResolver.updateMetrics()

	assert.Nil(t, dbResolver.metrics)
}

func TestQueryLog_PrettyPrint(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := NewMockLogger(ctrl)

	tests := []struct {
		name  string
		log   *QueryLog
		check func(string)
	}{
		{
			name: "basic formatting",
			log: &QueryLog{
				Type:     "SQL",
				Query:    "SELECT * FROM users WHERE id = 1",
				Duration: 1500,
				Target:   "replica-1",
				IsRead:   true,
			},
			check: func(output string) {
				assert.Contains(t, output, "DBRESOLVER")
				assert.Contains(t, output, "1500")
				assert.Contains(t, output, "replica-1")
			},
		},
		{
			name: "multiple whitespace cleanup",
			log: &QueryLog{
				Type:     "SQL",
				Query:    "SELECT  *   FROM   users   WHERE  id = 1",
				Duration: 2000,
				Target:   "primary",
				IsRead:   false,
			},
			check: func(output string) {
				assert.Contains(t, output, "SELECT * FROM users WHERE id = 1")
				assert.NotContains(t, output, "SELECT  *")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(*testing.T) {
			var capturedLog string

			mockLogger.EXPECT().Debug(gomock.Any()).Do(func(args ...any) {
				capturedLog = fmt.Sprint(args...)
			}).Times(1)

			tt.log.PrettyPrint(mockLogger)

			tt.check(capturedLog)
		})
	}
}

func TestClean(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"multiple spaces", "SELECT  *   FROM   users", "SELECT * FROM users"},
		{"leading/trailing whitespace", "  SELECT * FROM users  ", "SELECT * FROM users"},
		{"tabs", "SELECT\t*\tFROM\tusers", "SELECT * FROM users"},
		{"newlines", "SELECT *\nFROM users\nWHERE id = 1", "SELECT * FROM users WHERE id = 1"},
		{"mixed whitespace", "  SELECT  \t*\n  FROM   users\t\n", "SELECT * FROM users"},
		{"empty string", "", ""},
		{"only whitespace", "   \t\n  ", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := clean(tt.input)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// A replica whose breaker opened is selected again once the timeout has passed (#4726).
func TestResolver_SelectHealthyReplica_RetriesTrippedReplicaAfterTimeout(t *testing.T) {
	m := setupMocks(t)

	tripped := m.Resolver.replicas[0]
	for range defaultMaxFailures {
		tripped.breaker.recordFailure()
	}

	require.Equal(t, circuitStateOpen, tripped.breaker.currentState())

	// While the breaker is open, only the other replica is offered to the strategy.
	m.Strategy.EXPECT().Next(1).Return(0)
	assert.Same(t, m.Resolver.replicas[1], m.Resolver.selectHealthyReplica())

	past := time.Now().Add(-2 * time.Duration(defaultTimeoutSec) * time.Second)
	tripped.breaker.lastFailure.Store(past.UnixNano())

	// After the timeout, both replicas are offered again and the tripped one can be picked.
	m.Strategy.EXPECT().Next(2).Return(0)
	assert.Same(t, tripped, m.Resolver.selectHealthyReplica())
	assert.Equal(t, circuitStateHalfOpen, tripped.breaker.currentState())
}

// openAllBreakers marks every replica circuit breaker as open with a recent failure,
// so no replica is considered healthy.
func openAllBreakers(r *Resolver) {
	for _, w := range r.replicas {
		w.breaker.state.Store(int32(circuitStateOpen))
		w.breaker.lastFailure.Store(time.Now().UnixNano())
	}
}

func TestResolver_UpdateMetrics(t *testing.T) {
	tests := []struct {
		desc      string
		setStats  func(s *statistics)
		expGauges map[string]float64
	}{
		{
			desc: "gauges reflect current statistics",
			setStats: func(s *statistics) {
				s.primaryReads.Store(1)
				s.primaryWrites.Store(2)
				s.replicaReads.Store(3)
				s.primaryFallbacks.Store(4)
				s.replicaFailures.Store(5)
			},
			expGauges: map[string]float64{
				"dbresolver_primary_reads":  1,
				"dbresolver_primary_writes": 2,
				"dbresolver_replica_reads":  3,
				"dbresolver_fallbacks":      4,
				"dbresolver_failures":       5,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockMetrics := NewMockMetrics(ctrl)

			for name, val := range tc.expGauges {
				mockMetrics.EXPECT().SetGauge(name, val)
			}

			r := &Resolver{metrics: mockMetrics, stats: &statistics{}}
			tc.setStats(r.stats)

			r.updateMetrics()
		})
	}
}

func TestResolver_SelectHealthyReplica(t *testing.T) {
	tests := []struct {
		desc       string
		setup      func(m *Mocks)
		expReplica func(m *Mocks) *replicaWrapper
	}{
		{
			desc:       "no replicas configured",
			setup:      func(m *Mocks) { m.Resolver.replicas = nil },
			expReplica: func(*Mocks) *replicaWrapper { return nil },
		},
		{
			desc: "all circuit breakers open logs warning",
			setup: func(m *Mocks) {
				openAllBreakers(m.Resolver)
				m.Logger.EXPECT().Warn("All replicas are unavailable (circuit breakers open), falling back to primary")
			},
			expReplica: func(*Mocks) *replicaWrapper { return nil },
		},
		{
			desc: "all circuit breakers open without logger",
			setup: func(m *Mocks) {
				openAllBreakers(m.Resolver)
				m.Resolver.logger = nil
			},
			expReplica: func(*Mocks) *replicaWrapper { return nil },
		},
		{
			desc:       "strategy returns out of range index",
			setup:      func(m *Mocks) { m.Strategy.EXPECT().Next(2).Return(5) },
			expReplica: func(*Mocks) *replicaWrapper { return nil },
		},
		{
			desc:       "strategy returns negative index",
			setup:      func(m *Mocks) { m.Strategy.EXPECT().Next(2).Return(-1) },
			expReplica: func(*Mocks) *replicaWrapper { return nil },
		},
		{
			desc:       "healthy replica selected by strategy",
			setup:      func(m *Mocks) { m.Strategy.EXPECT().Next(2).Return(1) },
			expReplica: func(m *Mocks) *replicaWrapper { return m.Resolver.replicas[1] },
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			mocks := setupMocks(t)
			tc.setup(mocks)

			assert.Equal(t, tc.expReplica(mocks), mocks.Resolver.selectHealthyReplica())
		})
	}
}

func TestResolver_ReadsWithNoHealthyReplica(t *testing.T) {
	const readQuery = "SELECT * FROM users"

	expectedRows := &sql.Rows{}

	tests := []struct {
		desc            string
		readFallback    bool
		setupMocks      func(m *Mocks)
		operation       func(ctx context.Context, r *Resolver) error
		expErr          error
		expFailures     uint64
		expFallbacks    uint64
		expPrimaryReads uint64
	}{
		{
			desc:         "query falls back to primary",
			readFallback: true,
			setupMocks: func(m *Mocks) {
				m.Logger.EXPECT().Warn("All replicas are unavailable (circuit breakers open), falling back to primary")
				m.Logger.EXPECT().Warn("No healthy replica available, falling back to primary")
				m.Primary.EXPECT().QueryContext(gomock.Any(), readQuery).Return(expectedRows, nil)
			},
			operation: func(ctx context.Context, r *Resolver) error {
				rows, err := r.QueryContext(ctx, readQuery)
				if err != nil {
					return err
				}

				return rows.Err()
			},
			expFallbacks:    1,
			expPrimaryReads: 1,
		},
		{
			desc: "query fails when fallback disabled",
			setupMocks: func(m *Mocks) {
				m.Logger.EXPECT().Warn("All replicas are unavailable (circuit breakers open), falling back to primary")
			},
			operation: func(ctx context.Context, r *Resolver) error {
				rows, err := r.QueryContext(ctx, readQuery)
				if err != nil {
					return err
				}

				return rows.Err()
			},
			expErr: errReplicaFailedNoFallback,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			mocks := setupMocks(t)
			mocks.Resolver.readFallback = tc.readFallback
			openAllBreakers(mocks.Resolver)
			tc.setupMocks(mocks)

			err := tc.operation(WithHTTPMethod(t.Context(), "GET"), mocks.Resolver)

			require.ErrorIs(t, err, tc.expErr)
			assert.Equal(t, tc.expFailures, mocks.Resolver.stats.replicaFailures.Load())
			assert.Equal(t, tc.expFallbacks, mocks.Resolver.stats.primaryFallbacks.Load())
			assert.Equal(t, tc.expPrimaryReads, mocks.Resolver.stats.primaryReads.Load())
		})
	}
}

// TestResolver_RowReadsWithNoHealthyReplica asserts only routing: with every replica breaker open,
// QueryRow and Select must be served by the primary.
func TestResolver_RowReadsWithNoHealthyReplica(t *testing.T) {
	const readQuery = "SELECT * FROM users"

	tests := []struct {
		desc       string
		setupMocks func(m *Mocks)
		operation  func(ctx context.Context, r *Resolver)
	}{
		{
			desc: "query row goes to primary",
			setupMocks: func(m *Mocks) {
				m.Logger.EXPECT().Warn("All replicas are unavailable (circuit breakers open), falling back to primary")
				m.Primary.EXPECT().QueryRowContext(gomock.Any(), readQuery).Return(&sql.Row{})
			},
			operation: func(ctx context.Context, r *Resolver) {
				_ = r.QueryRowContext(ctx, readQuery)
			},
		},
		{
			desc: "select goes to primary",
			setupMocks: func(m *Mocks) {
				m.Logger.EXPECT().Warn("All replicas are unavailable (circuit breakers open), falling back to primary")
				m.Primary.EXPECT().Select(gomock.Any(), gomock.Any(), readQuery)
			},
			operation: func(ctx context.Context, r *Resolver) {
				var users []string

				r.Select(ctx, &users, readQuery)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			mocks := setupMocks(t)
			mocks.Resolver.readFallback = true
			openAllBreakers(mocks.Resolver)
			tc.setupMocks(mocks)

			tc.operation(WithHTTPMethod(t.Context(), "GET"), mocks.Resolver)
		})
	}
}

func TestResolver_HealthCheck_CircuitStates(t *testing.T) {
	tests := []struct {
		desc      string
		states    []circuitBreakerState
		expStates []string
	}{
		{
			desc:      "open and half-open replicas",
			states:    []circuitBreakerState{circuitStateOpen, circuitStateHalfOpen},
			expStates: []string{"OPEN", "HALF_OPEN"},
		},
		{
			desc:      "closed replicas",
			states:    []circuitBreakerState{circuitStateClosed, circuitStateClosed},
			expStates: []string{"CLOSED", "CLOSED"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			mocks := setupMocks(t)

			mocks.Primary.EXPECT().HealthCheck().Return(&datasource.Health{Status: healthStatusUP})

			for i, replica := range mocks.MockReplicas {
				mocks.Resolver.replicas[i].breaker.state.Store(int32(tc.states[i]))

				replica.EXPECT().HealthCheck().Return(&datasource.Health{Status: healthStatusUP})
			}

			health := mocks.Resolver.HealthCheck()

			replicas := health.Details["replicas"].([]any)
			require.Len(t, replicas, len(tc.expStates))

			for i, exp := range tc.expStates {
				assert.Equal(t, exp, replicas[i].(map[string]any)["circuit_state"])
			}
		})
	}
}

func TestResolver_Close_ReplicaError(t *testing.T) {
	tests := []struct {
		desc       string
		primaryErr error
		replicaErr []error
		expErr     error
	}{
		{
			desc:       "replica close error is returned",
			replicaErr: []error{nil, errTestReplicaFailed},
			expErr:     errTestReplicaFailed,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			mocks := setupMocks(t)

			mocks.Primary.EXPECT().Close().Return(tc.primaryErr)

			for i, replica := range mocks.MockReplicas {
				replica.EXPECT().Close().Return(tc.replicaErr[i])
			}

			err := mocks.Resolver.Close()

			require.ErrorIs(t, err, tc.expErr)
		})
	}
}

// sqlmockRow returns the *sql.Row of a query on a go-sqlmock database, the only way to build a row that carries an error.
func sqlmockRow(ctx context.Context, t *testing.T, expect func(sqlmock.Sqlmock)) *sql.Row {
	t.Helper()

	db, mock, err := sqlmock.New()
	require.NoError(t, err)

	t.Cleanup(func() { _ = db.Close() })

	expect(mock)

	return db.QueryRowContext(ctx, "SELECT name FROM users")
}

// failuresToBrink records one failure less than the default threshold of 5.
func failuresToBrink(cb *circuitBreaker) {
	for range 4 {
		cb.recordFailure()
	}
}

func TestResolver_QueryRowContext_ReplicaFailureCountsAndFallsBackToPrimary(t *testing.T) {
	mocks := setupMocks(t)
	ctx := WithHTTPMethod(t.Context(), "GET")

	failedRow := sqlmockRow(ctx, t, func(m sqlmock.Sqlmock) { m.ExpectQuery("SELECT").WillReturnError(errTestConnRefused) })
	primaryRow := sqlmockRow(ctx, t, func(m sqlmock.Sqlmock) {
		m.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows([]string{"name"}).AddRow("alice"))
	})

	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().QueryRowContext(gomock.Any(), gomock.Any()).Return(failedRow)
	mocks.Primary.EXPECT().QueryRowContext(gomock.Any(), gomock.Any()).Return(primaryRow)
	mocks.Logger.EXPECT().Warn("Falling back to primary for read operation")

	cb := mocks.Resolver.replicas[0].breaker
	failuresToBrink(cb)

	row := mocks.Resolver.QueryRowContext(ctx, "SELECT name FROM users")

	var name string

	require.NoError(t, row.Scan(&name))
	assert.Equal(t, "alice", name)
	assert.Equal(t, int32(5), cb.failures.Load())
	assert.Equal(t, circuitStateOpen, cb.currentState())
}

func TestResolver_QueryRowContext_ReplicaFailureWithoutFallbackReturnsTheError(t *testing.T) {
	mocks := setupMocks(t)
	mocks.Resolver.readFallback = false

	ctx := WithHTTPMethod(t.Context(), "GET")
	failedRow := sqlmockRow(ctx, t, func(m sqlmock.Sqlmock) { m.ExpectQuery("SELECT").WillReturnError(errTestConnRefused) })

	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().QueryRowContext(gomock.Any(), gomock.Any()).Return(failedRow)

	cb := mocks.Resolver.replicas[0].breaker
	failuresToBrink(cb)

	row := mocks.Resolver.QueryRowContext(ctx, "SELECT name FROM users")

	require.ErrorIs(t, row.Err(), errTestConnRefused)
	assert.Equal(t, int32(5), cb.failures.Load())
	assert.Equal(t, circuitStateOpen, cb.currentState())
}

func TestResolver_QueryRowContext_EmptyResultIsNotAReplicaFailure(t *testing.T) {
	mocks := setupMocks(t)
	ctx := WithHTTPMethod(t.Context(), "GET")

	emptyRow := sqlmockRow(ctx, t, func(m sqlmock.Sqlmock) {
		m.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows([]string{"name"}))
	})

	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().QueryRowContext(gomock.Any(), gomock.Any()).Return(emptyRow)

	cb := mocks.Resolver.replicas[0].breaker
	failuresToBrink(cb)

	row := mocks.Resolver.QueryRowContext(ctx, "SELECT name FROM users")

	var name string

	require.NoError(t, row.Err())
	require.ErrorIs(t, row.Scan(&name), sql.ErrNoRows)
	assert.Equal(t, int32(0), cb.failures.Load())
	assert.Equal(t, circuitStateClosed, cb.currentState())
}

func TestResolver_Select_DoesNotResetTheReplicaBreaker(t *testing.T) {
	mocks := setupMocks(t)
	ctx := WithHTTPMethod(t.Context(), "GET")

	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().Select(gomock.Any(), gomock.Any(), gomock.Any())

	cb := mocks.Resolver.replicas[0].breaker
	failuresToBrink(cb)

	var names []string

	mocks.Resolver.Select(ctx, &names, "SELECT name FROM users")

	assert.Equal(t, int32(4), cb.failures.Load())
}

func TestResolver_QueryRowContext_CanceledRequestIsNotAReplicaFailure(t *testing.T) {
	mocks := setupMocks(t)
	ctx := WithHTTPMethod(t.Context(), "GET")

	canceledRow := sqlmockRow(ctx, t, func(m sqlmock.Sqlmock) { m.ExpectQuery("SELECT").WillReturnError(context.Canceled) })

	// No call is expected on the primary, so a retry there fails the test.
	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().QueryRowContext(gomock.Any(), gomock.Any()).Return(canceledRow)

	cb := mocks.Resolver.replicas[0].breaker
	failuresToBrink(cb)

	row := mocks.Resolver.QueryRowContext(ctx, "SELECT name FROM users")

	require.ErrorIs(t, row.Err(), context.Canceled)
	assert.Equal(t, int32(4), cb.failures.Load())
	assert.Equal(t, circuitStateClosed, cb.currentState())
	assert.Zero(t, mocks.Resolver.stats.replicaFailures.Load())
}

func TestResolver_QueryRowContext_DeadlineIsAReplicaFailure(t *testing.T) {
	mocks := setupMocks(t)
	mocks.Resolver.readFallback = false

	ctx := WithHTTPMethod(t.Context(), "GET")
	lateRow := sqlmockRow(ctx, t, func(m sqlmock.Sqlmock) { m.ExpectQuery("SELECT").WillReturnError(context.DeadlineExceeded) })

	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().QueryRowContext(gomock.Any(), gomock.Any()).Return(lateRow)

	cb := mocks.Resolver.replicas[0].breaker
	failuresToBrink(cb)

	row := mocks.Resolver.QueryRowContext(ctx, "SELECT name FROM users")

	require.ErrorIs(t, row.Err(), context.DeadlineExceeded)
	assert.Equal(t, circuitStateOpen, cb.currentState())
}

func TestResolver_QueryContext_CanceledRequestIsNotAReplicaFailure(t *testing.T) {
	mocks := setupMocks(t)
	ctx := WithHTTPMethod(t.Context(), "GET")

	// No call is expected on the primary, so a retry there fails the test.
	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().QueryContext(gomock.Any(), gomock.Any()).Return(nil, context.Canceled)

	cb := mocks.Resolver.replicas[0].breaker
	failuresToBrink(cb)

	rows, err := mocks.Resolver.QueryContext(ctx, "SELECT name FROM users") //nolint:rowserrcheck // rows is nil here

	require.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, rows)
	assert.Equal(t, int32(4), cb.failures.Load())
	assert.Equal(t, circuitStateClosed, cb.currentState())
	assert.Zero(t, mocks.Resolver.stats.replicaFailures.Load())
}

func TestResolver_QueryContext_DeadlineIsAReplicaFailure(t *testing.T) {
	mocks := setupMocks(t)
	ctx := WithHTTPMethod(t.Context(), "GET")

	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().QueryContext(gomock.Any(), gomock.Any()).Return(nil, context.DeadlineExceeded)
	mocks.Primary.EXPECT().QueryContext(gomock.Any(), gomock.Any()).Return(nil, errTestConnRefused)
	mocks.Logger.EXPECT().Warn("Falling back to primary for read operation")

	cb := mocks.Resolver.replicas[0].breaker
	failuresToBrink(cb)

	rows, err := mocks.Resolver.QueryContext(ctx, "SELECT name FROM users") //nolint:rowserrcheck // rows is nil here

	// The error is the primary's, so the read was retried there.
	require.ErrorIs(t, err, errTestConnRefused)
	assert.Nil(t, rows)
	assert.Equal(t, circuitStateOpen, cb.currentState())
	assert.Equal(t, uint64(1), mocks.Resolver.stats.replicaFailures.Load())
}
