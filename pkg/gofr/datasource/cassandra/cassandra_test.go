package cassandra

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gocql/gocql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/mock/gomock"
)

const mockBatchName = "mockBatch"

var (
	errConnFail = errors.New("connection failure")
	errMock     = errors.New("test error")
)

type mockDependencies struct {
	mockSession *Mocksession
	mockQuery   *Mockquery
	mockBatch   *Mockbatch
	mockIter    *Mockiterator
	ctrl        *gomock.Controller
}

func initTest(t *testing.T) (*Client, *mockDependencies) {
	t.Helper()

	ctrl := gomock.NewController(t)

	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	mockSession := NewMocksession(ctrl)
	mockQuery := NewMockquery(ctrl)
	mockBatch := NewMockbatch(ctrl)

	mockQuery.EXPECT().withContext(gomock.Any()).Return(mockQuery).AnyTimes()
	mockBatch.EXPECT().withContext(gomock.Any()).Return(mockBatch).AnyTimes()
	mockIter := NewMockiterator(ctrl)

	config := Config{
		Hosts:    "host1",
		Port:     9042,
		Keyspace: "test_keyspace",
	}

	client := New(config)
	client.UseLogger(mockLogger)
	client.UseMetrics(mockMetrics)
	client.UseTracer(otel.GetTracerProvider().Tracer("gofr-cassandra"))

	client.cassandra.session = mockSession
	client.cassandra.batches = map[string]batch{mockBatchName: mockBatch}

	mockMetrics.EXPECT().RecordHistogram(gomock.AssignableToTypeOf(context.Background()), "app_cassandra_stats",
		gomock.AssignableToTypeOf(float64(0)), "hostname", client.config.Hosts, "keyspace", client.config.Keyspace).AnyTimes()

	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error("we did not get a pointer. data is not settable.").AnyTimes()
	mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()

	return client, &mockDependencies{mockSession: mockSession, mockQuery: mockQuery, mockBatch: mockBatch,
		mockIter: mockIter, ctrl: ctrl}
}

func Test_Connect(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	mockClusterConfig := NewMockclusterConfig(ctrl)

	config := Config{
		Hosts:    "host1",
		Port:     9042,
		Keyspace: "test_keyspace",
	}

	cassandraBuckets := []float64{
		50, 75, 100, 125, 150, 200, 300, 500, 750, 1000, 2000, 3000, 5000, 7500, 10000, // 50µs-10ms
		25000, 50000, 100000, 250000, 500000, 1000000, 5000000, 10000000, 30000000, 60000000, 120000000, 180000000, // 25ms-3min
	}

	mockLogger.EXPECT().Debugf("connecting to Cassandra at %v on port %v to keyspace %v", "host1", 9042, "test_keyspace")

	testCases := []struct {
		desc       string
		mockCall   func()
		expSession session
	}{
		{"successful connection", func() {
			mockClusterConfig.EXPECT().createSession().Return(&cassandraSession{}, nil).Times(1)
			mockMetrics.EXPECT().NewHistogram("app_cassandra_stats", "Response time of CASSANDRA queries in microseconds.",
				cassandraBuckets).Times(1)
			mockLogger.EXPECT().Debugf("connecting to Cassandra at %v on port %v to keyspace %v", "host1", 9042, "test_keyspace")
			mockLogger.EXPECT().Logf("connected to '%s' keyspace at host '%s' and port '%d'", "test_keyspace", "host1", 9042)
		}, &cassandraSession{}},
		{"connection failure", func() {
			mockClusterConfig.EXPECT().createSession().Return(nil, errConnFail).Times(1)
			mockLogger.EXPECT().Error("error connecting to Cassandra: ")
		}, nil},
	}

	for i, tc := range testCases {
		tc.mockCall()

		client := New(config)
		client.UseLogger(mockLogger)
		client.UseMetrics(mockMetrics)

		client.cassandra.clusterConfig = mockClusterConfig

		client.Connect()

		assert.Equal(t, tc.expSession, client.cassandra.session, "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

func Test_Query(t *testing.T) {
	const query = "SELECT id, name FROM users"

	type users struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}

	mockStructSlice := make([]users, 0)
	mockIntSlice := make([]int, 0)
	mockStruct := users{}
	mockInt := 0
	mockErrSlice := make([]int, 0)
	mockErrSliceAfterScan := make([]int, 0)

	client, mockDeps := initTest(t)

	testCases := []struct {
		desc     string
		dest     any
		mockCall func()
		expRes   any
		expErr   error
	}{
		{"success case: struct slice", &mockStructSlice, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().iter().Return(mockDeps.mockIter).Times(1)
			mockDeps.mockIter.EXPECT().numRows().Return(1).Times(1)
			mockDeps.mockIter.EXPECT().columns().Return([]gocql.ColumnInfo{{Name: "id"}, {Name: "name"}}).Times(1)
			mockDeps.mockIter.EXPECT().scan(gomock.Any()).Times(1)
			mockDeps.mockIter.EXPECT().close().Return(nil).Times(1)
		}, &mockStructSlice, nil},
		{"success case: int slice", &mockIntSlice, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().iter().Return(mockDeps.mockIter).Times(1)
			mockDeps.mockIter.EXPECT().numRows().Return(1).Times(1)
			mockDeps.mockIter.EXPECT().scan(gomock.Any()).Times(1)
			mockDeps.mockIter.EXPECT().close().Return(nil).Times(1)
		}, &mockIntSlice, nil},
		{"success case: struct", &mockStruct, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().iter().Return(mockDeps.mockIter).Times(1)
			mockDeps.mockIter.EXPECT().columns().Return([]gocql.ColumnInfo{{Name: "id"}, {Name: "name"}}).Times(1)
			mockDeps.mockIter.EXPECT().scan(gomock.Any()).Times(1)
			mockDeps.mockIter.EXPECT().close().Return(nil).Times(1)
		}, &mockStruct, nil},
		{"failure case: dest is not pointer", mockStructSlice, func() {}, mockStructSlice,
			errDestinationIsNotPointer},
		{"failure case: dest is int", &mockInt, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().iter().Return(mockDeps.mockIter).Times(1)
			mockDeps.mockIter.EXPECT().close().Return(nil).Times(1)
		}, &mockInt, errUnexpectedPointer{target: "int"}},
		{"failure case: query fails before any row is read", &mockErrSlice, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().iter().Return(mockDeps.mockIter).Times(1)
			mockDeps.mockIter.EXPECT().numRows().Return(0).Times(1)
			mockDeps.mockIter.EXPECT().close().Return(errMock).Times(1)
		}, &mockErrSlice, errMock},
		{"failure case: query fails after a row is read", &mockErrSliceAfterScan, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().iter().Return(mockDeps.mockIter).Times(1)
			mockDeps.mockIter.EXPECT().numRows().Return(1).Times(1)
			mockDeps.mockIter.EXPECT().scan(gomock.Any()).Times(1)
			mockDeps.mockIter.EXPECT().close().Return(errMock).Times(1)
		}, &mockErrSliceAfterScan, errMock},
	}

	for i, tc := range testCases {
		tc.mockCall()

		err := client.Query(tc.dest, query)

		assert.Equalf(t, tc.expRes, tc.dest, "TEST[%d], Failed.\n%s", i, tc.desc)
		assert.Equalf(t, tc.expErr, err, "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

func TestDriverCallsOutliveCaller(t *testing.T) {
	traceID := trace.TraceID{1}
	parent := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: trace.SpanID{1}})

	ctx, cancel := context.WithTimeout(trace.ContextWithSpanContext(t.Context(), parent), time.Minute)
	cancel()

	// The driver gets the caller's trace, but not its cancellation or deadline.
	detached := gomock.Cond(func(driverCtx context.Context) bool {
		_, hasDeadline := driverCtx.Deadline()

		return driverCtx.Err() == nil && !hasDeadline && trace.SpanContextFromContext(driverCtx).TraceID() == traceID
	})

	var (
		rows []int
		id   int
	)

	tests := []struct {
		name string
		call func(c *Client, m *mockDependencies, q *Mockquery, b *Mockbatch) error
	}{
		{"exec", func(c *Client, _ *mockDependencies, q *Mockquery, _ *Mockbatch) error {
			q.EXPECT().execWithCtx(detached).Return(nil)

			return c.ExecWithCtx(ctx, "stmt")
		}},
		{"query", func(c *Client, m *mockDependencies, q *Mockquery, _ *Mockbatch) error {
			q.EXPECT().withContext(detached).Return(m.mockQuery)
			m.mockQuery.EXPECT().iter().Return(m.mockIter)
			m.mockIter.EXPECT().numRows().Return(0)
			m.mockIter.EXPECT().close().Return(nil)

			return c.QueryWithCtx(ctx, &rows, "stmt")
		}},
		{"exec CAS", func(c *Client, m *mockDependencies, q *Mockquery, _ *Mockbatch) error {
			q.EXPECT().withContext(detached).Return(m.mockQuery)
			m.mockQuery.EXPECT().scanCAS(&id).Return(true, nil)

			_, err := c.ExecCASWithCtx(ctx, &id, "stmt")

			return err
		}},
		{"batch", func(c *Client, m *mockDependencies, _ *Mockquery, b *Mockbatch) error {
			b.EXPECT().withContext(detached).Return(m.mockBatch)
			m.mockSession.EXPECT().executeBatch(m.mockBatch).Return(nil)

			return c.ExecuteBatchWithCtx(ctx, mockBatchName)
		}},
		{"batch CAS", func(c *Client, m *mockDependencies, _ *Mockquery, b *Mockbatch) error {
			b.EXPECT().withContext(detached).Return(m.mockBatch)
			m.mockSession.EXPECT().executeBatchCAS(m.mockBatch, &id).Return(true, nil)

			_, err := c.ExecuteBatchCASWithCtx(ctx, mockBatchName, &id)

			return err
		}},
	}

	for _, tc := range tests {
		for name, tracer := range map[string]trace.Tracer{"traced": noop.NewTracerProvider().Tracer(""), "no tracer": nil} {
			t.Run(tc.name+" "+name, func(t *testing.T) {
				client, mocks := initTest(t)
				client.tracer = tracer

				q := NewMockquery(mocks.ctrl)
				b := NewMockbatch(mocks.ctrl)
				client.cassandra.batches[mockBatchName] = b

				mocks.mockSession.EXPECT().query("stmt").Return(q).MaxTimes(1)

				require.NoError(t, tc.call(client, mocks, q, b))
			})
		}
	}
}

func TestQueryAndBatchContexts(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	q := &cassandraQuery{query: &gocql.Query{}}
	b := &cassandraBatch{batch: &gocql.Batch{}}
	boundQuery := q.withContext(ctx).(*cassandraQuery)
	boundBatch := b.withContext(ctx)

	require.Same(t, ctx, boundQuery.query.Context())
	require.Same(t, ctx, boundBatch.getBatch().Context())
	cancel()
	require.NoError(t, q.query.Context().Err())
	require.NoError(t, b.getBatch().Context().Err())
}

func Test_Exec(t *testing.T) {
	const query = "INSERT INTO users (id, name) VALUES(1, 'Test')"

	client, mockDeps := initTest(t)

	testCases := []struct {
		desc     string
		mockCall func()
		expErr   error
	}{
		{"success case", func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().execWithCtx(gomock.Any()).Return(nil).Times(1)
		}, nil},
		{"failure case", func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().execWithCtx(gomock.Any()).Return(errMock).Times(1)
		}, errMock},
	}

	for i, tc := range testCases {
		tc.mockCall()

		err := client.Exec(query)

		assert.Equalf(t, tc.expErr, err, "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

func Test_ExecCAS(t *testing.T) {
	const query = "INSERT INTO users (id, name) VALUES(1, 'Test') IF NOT EXISTS"

	type users struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}

	mockStruct := users{}
	mockInt := 0

	client, mockDeps := initTest(t)

	testCases := []struct {
		desc       string
		dest       any
		mockCall   func()
		expApplied bool
		expErr     error
	}{
		{"success case: struct dest, applied true", &mockStruct, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().mapScanCAS(gomock.AssignableToTypeOf(map[string]any{})).Return(true, nil).Times(1)
		}, true, nil},
		{"success case: int dest, applied true", &mockInt, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().scanCAS(&mockInt).Return(true, nil).Times(1)
		}, true, nil},
		{"failure case: struct dest, error", &mockStruct, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().mapScanCAS(gomock.AssignableToTypeOf(map[string]any{})).Return(false, errMock).Times(1)
		}, false, errMock},
		{"failure case: int dest, error", &mockInt, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().scanCAS(&mockInt).Return(false, errMock).Times(1)
		}, false, errMock},
		{"failure case: dest is not pointer", mockInt, func() {}, false, errDestinationIsNotPointer},
		{"failure case: dest is slice", &[]int{}, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
		}, false, errUnexpectedSlice{target: "[]*[]int"}},
		{"failure case: dest is map", &map[string]any{}, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
		}, false, errUnexpectedMap},
	}

	for i, tc := range testCases {
		tc.mockCall()

		applied, err := client.ExecCAS(tc.dest, query)

		assert.Equalf(t, tc.expApplied, applied, "TEST[%d], Failed.\n%s", i, tc.desc)
		assert.Equalf(t, tc.expErr, err, "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

func Test_ExecForwardsBindValues(t *testing.T) {
	const stmt = "INSERT INTO users (id, name) VALUES (?, ?)"

	testCases := []struct {
		desc   string
		values []any
	}{
		{desc: "no values", values: nil},
		{desc: "two values", values: []any{1, "a"}},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			client, mockDeps := initTest(t)

			mockDeps.mockSession.EXPECT().query(stmt, tc.values...).Return(mockDeps.mockQuery)
			mockDeps.mockQuery.EXPECT().execWithCtx(gomock.Any()).Return(nil)

			require.NoError(t, client.Exec(stmt, tc.values...))
		})
	}
}

func Test_ExecCASForwardsValuesAndDest(t *testing.T) {
	const stmt = "UPDATE users SET name = ? WHERE id = ? IF name = ?"

	values := []any{"b", 1, "a"}

	testCases := []struct {
		desc       string
		scanErr    error
		expApplied bool
		expErr     error
		expName    string
	}{
		{desc: "applied", expApplied: true, expName: ""},
		{desc: "not applied, existing value scanned", expApplied: false, expName: "current"},
		{desc: "error", scanErr: errMock, expApplied: false, expErr: errMock},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			client, mockDeps := initTest(t)

			var name string

			mockDeps.mockSession.EXPECT().query(stmt, values...).Return(mockDeps.mockQuery)
			mockDeps.mockQuery.EXPECT().scanCAS(&name).DoAndReturn(func(dest ...any) (bool, error) {
				*(dest[0].(*string)) = tc.expName

				return tc.expApplied, tc.scanErr
			})

			applied, err := client.ExecCAS(&name, stmt, values...)

			require.ErrorIs(t, err, tc.expErr)
			assert.Equal(t, tc.expApplied, applied)
			assert.Equal(t, tc.expName, name)
		})
	}
}

func Test_NewBatch(t *testing.T) {
	const batchName = "testBatch"

	client, mockDeps := initTest(t)

	testCases := []struct {
		desc      string
		batchType int
		mockCall  func()
		expErr    error
	}{
		{"valid log type", LoggedBatch, func() {
			mockDeps.mockSession.EXPECT().newBatch(gocql.BatchType(LoggedBatch)).Return(&cassandraBatch{}).Times(1)
		}, nil},
		{"valid log type, empty batches", LoggedBatch, func() {
			client.cassandra.batches = nil

			mockDeps.mockSession.EXPECT().newBatch(gocql.BatchType(LoggedBatch)).Return(&cassandraBatch{}).Times(1)
		}, nil},
		{"invalid log type", -1, func() {}, errUnsupportedBatchType},
	}

	for i, tc := range testCases {
		tc.mockCall()

		err := client.NewBatch(batchName, tc.batchType)

		assert.Equalf(t, tc.expErr, err, "TEST[%d], Failed.\n%s", i, tc.desc)

		if tc.expErr != nil {
			_, ok := client.cassandra.batches[batchName]

			assert.Truef(t, ok, "TEST[%d], Failed.\n%s", i, tc.desc)
		}
	}
}

func Test_HealthCheck(t *testing.T) {
	const query = "SELECT now() FROM system.local"

	client, mockDeps := initTest(t)

	testCases := []struct {
		desc      string
		mockCall  func()
		expHealth *Health
		err       error
	}{
		{"success case", func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().execWithCtx(gomock.Any()).Return(nil).Times(1)
		}, &Health{
			Status:  "UP",
			Details: map[string]any{"host": client.config.Hosts, "keyspace": client.config.Keyspace},
		}, nil},
		{"failure case: exec error", func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().execWithCtx(gomock.Any()).Return(errMock).Times(1)
		}, &Health{
			Status: "DOWN",
			Details: map[string]any{"host": client.config.Hosts, "keyspace": client.config.Keyspace,
				"message": errMock.Error()},
		}, errStatusDown},
		{"failure case: cassandra not initializes", func() {
			client.cassandra.session = nil
		}, &Health{
			Status: "DOWN",
			Details: map[string]any{"host": client.config.Hosts, "keyspace": client.config.Keyspace,
				"message": "cassandra not connected"},
		}, errStatusDown},
	}

	for i, tc := range testCases {
		tc.mockCall()

		health, err := client.HealthCheck(context.Background())

		assert.Equal(t, tc.err, err)
		assert.Equalf(t, tc.expHealth, health, "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

func Test_CreateSession_Error(t *testing.T) {
	c := newClusterConfig(&Config{})

	sess, err := c.createSession()

	assert.Nil(t, sess, "Test Failed: should return error without creating session")
	require.Error(t, err, "Test Failed: should return error without creating session")
}

func Test_cassandraSession_Query(t *testing.T) {
	c := &cassandraSession{session: &gocql.Session{}}

	q := c.query("sample query")

	assert.NotNil(t, q, "Test Failed")
	assert.IsType(t, &cassandraQuery{}, q, "Test Failed")
}

// Test_HealthCheck_PropagatesContext asserts the context passed to HealthCheck is
// forwarded to the health-check query, so a caller's deadline/cancellation applies.
func Test_HealthCheck_PropagatesContext(t *testing.T) {
	client, mockDeps := initTest(t)

	type ctxKey string

	const key ctxKey = "health-check"

	ctx := context.WithValue(t.Context(), key, "yes")

	mockDeps.mockSession.EXPECT().query("SELECT now() FROM system.local").Return(mockDeps.mockQuery).Times(1)
	mockDeps.mockQuery.EXPECT().
		execWithCtx(gomock.Cond(func(x any) bool {
			c, ok := x.(context.Context)
			return ok && c.Value(key) == "yes"
		})).
		Return(nil).Times(1)

	_, err := client.HealthCheck(ctx)

	require.NoError(t, err)
	require.True(t, mockDeps.ctrl.Satisfied(), "health-check query was not executed")
}
