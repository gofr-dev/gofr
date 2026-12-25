package cassandra

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/gocql/gocql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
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
	mockStructSliceNull := make([]users, 0)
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
		{"success case: struct slice reads every row", &mockStructSlice, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().iter().Return(mockDeps.mockIter).Times(1)
			mockDeps.mockIter.EXPECT().columns().Return([]gocql.ColumnInfo{{Name: "id"}, {Name: "name"}}).Times(1)
			mockDeps.mockIter.EXPECT().scan(gomock.Any(), gomock.Any()).
				DoAndReturn(scanRows([]any{1, "a"}, []any{2, "b"}, []any{3, "c"})).Times(4)
			mockDeps.mockIter.EXPECT().close().Return(nil).Times(1)
		}, &[]users{{ID: 1, Name: "a"}, {ID: 2, Name: "b"}, {ID: 3, Name: "c"}}, nil},
		{"success case: a row does not keep the previous row's values", &mockStructSliceNull, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().iter().Return(mockDeps.mockIter).Times(1)
			mockDeps.mockIter.EXPECT().columns().Return([]gocql.ColumnInfo{{Name: "id"}, {Name: "name"}}).Times(1)
			mockDeps.mockIter.EXPECT().scan(gomock.Any(), gomock.Any()).
				DoAndReturn(scanRows([]any{1, "a"}, []any{2, nil})).Times(3)
			mockDeps.mockIter.EXPECT().close().Return(nil).Times(1)
		}, &[]users{{ID: 1, Name: "a"}, {ID: 2}}, nil},
		{"success case: int slice reads every row", &mockIntSlice, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().iter().Return(mockDeps.mockIter).Times(1)
			mockDeps.mockIter.EXPECT().scan(gomock.Any()).DoAndReturn(scanRows([]any{4}, []any{5})).Times(3)
			mockDeps.mockIter.EXPECT().close().Return(nil).Times(1)
		}, &[]int{4, 5}, nil},
		{"success case: struct", &mockStruct, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().iter().Return(mockDeps.mockIter).Times(1)
			mockDeps.mockIter.EXPECT().columns().Return([]gocql.ColumnInfo{{Name: "id"}, {Name: "name"}}).Times(1)
			mockDeps.mockIter.EXPECT().scan(gomock.Any(), gomock.Any()).DoAndReturn(scanRows([]any{1, "a"})).Times(1)
			mockDeps.mockIter.EXPECT().close().Return(nil).Times(1)
		}, &users{ID: 1, Name: "a"}, nil},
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
			mockDeps.mockIter.EXPECT().scan(gomock.Any()).Return(false).Times(1)
			mockDeps.mockIter.EXPECT().close().Return(errMock).Times(1)
		}, &[]int{}, errMock},
		{"failure case: query fails after a row is read", &mockErrSliceAfterScan, func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().iter().Return(mockDeps.mockIter).Times(1)
			mockDeps.mockIter.EXPECT().scan(gomock.Any()).DoAndReturn(scanRows([]any{6})).Times(2)
			mockDeps.mockIter.EXPECT().close().Return(errMock).Times(1)
		}, &[]int{6}, errMock},
	}

	for i, tc := range testCases {
		tc.mockCall()

		err := client.Query(tc.dest, query)

		assert.Equalf(t, tc.expRes, tc.dest, "TEST[%d], Failed.\n%s", i, tc.desc)
		assert.Equalf(t, tc.expErr, err, "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

// scanRows returns a scan function that fills dest from the next of rows, and reports false once they run out,
// as a gocql iterator does at the end of the result.
func scanRows(rows ...[]any) func(dest ...any) bool {
	next := 0

	return func(dest ...any) bool {
		if next == len(rows) {
			return false
		}

		for i, v := range rows[next] {
			// nil leaves the destination untouched, as a scan into a type that ignores NULL does
			if v != nil {
				reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(v))
			}
		}

		next++

		return true
	}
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
			mockDeps.mockQuery.EXPECT().exec().Return(nil).Times(1)
		}, nil},
		{"failure case", func() {
			mockDeps.mockSession.EXPECT().query(query).Return(mockDeps.mockQuery).Times(1)
			mockDeps.mockQuery.EXPECT().exec().Return(errMock).Times(1)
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
			mockDeps.mockQuery.EXPECT().exec().Return(nil)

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

// benchIter is an in-memory iterator, so the benchmark measures the scan loop rather than gomock.
type benchIter struct {
	cols []gocql.ColumnInfo
	rows [][]any
	next int
}

func (it *benchIter) columns() []gocql.ColumnInfo { return it.cols }

func (it *benchIter) scan(dest ...any) bool {
	if it.next == len(it.rows) {
		return false
	}

	*dest[0].(*int) = it.rows[it.next][0].(int)
	*dest[1].(*string) = it.rows[it.next][1].(string)
	it.next++

	return true
}

func (*benchIter) close() error { return nil }

type benchQuery struct {
	query

	it *benchIter
}

func (q benchQuery) iter() iterator {
	q.it.next = 0

	return q.it
}

type benchSession struct {
	session

	q benchQuery
}

func (s benchSession) query(string, ...any) query { return s.q }

func Benchmark_QueryStructSlice(b *testing.B) {
	type user struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}

	for _, n := range []int{1, 100} {
		b.Run(fmt.Sprintf("rows=%d", n), func(b *testing.B) {
			ctrl := gomock.NewController(b)
			logger := NewMockLogger(ctrl)
			logger.EXPECT().Debug(gomock.Any()).AnyTimes()
			logger.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()

			metrics := NewMockMetrics(ctrl)
			metrics.EXPECT().RecordHistogram(gomock.Any(), "app_cassandra_stats", gomock.Any(), gomock.Any(), gomock.Any(),
				gomock.Any(), gomock.Any()).AnyTimes()

			rows := make([][]any, n)
			for i := range rows {
				rows[i] = []any{i, "name"}
			}

			client := New(Config{Hosts: "host1", Port: 9042, Keyspace: "ks"})
			client.UseLogger(logger)
			client.UseMetrics(metrics)
			client.cassandra.session = benchSession{q: benchQuery{it: &benchIter{
				cols: []gocql.ColumnInfo{{Name: "id"}, {Name: "name"}},
				rows: rows,
			}}}

			b.ReportAllocs()

			for b.Loop() {
				var users []user
				if err := client.Query(&users, "SELECT id, name FROM users"); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
