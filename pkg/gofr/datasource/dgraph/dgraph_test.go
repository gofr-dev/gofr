package dgraph

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/dgraph-io/dgo/v210/protos/api"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/embedded"
	"go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
)

var (
	errQueryFailed    = errors.New("query failed")
	errAlterFailed    = errors.New("alter failed")
	errMutationFailed = errors.New("mutation failed")
)

func setupDB(t *testing.T) (*Client, *MockDgraphClient, *MockLogger, *MockMetrics) {
	t.Helper()

	ctrl := gomock.NewController(t)

	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)

	config := Config{Host: "localhost", Port: "9080"}
	client := New(config)
	client.UseLogger(mockLogger)
	client.UseMetrics(mockMetrics)
	client.UseTracer(otel.GetTracerProvider().Tracer("gofr-dgraph"))

	mockDgraphClient := NewMockDgraphClient(ctrl)
	client.client = mockDgraphClient

	return client, mockDgraphClient, mockLogger, mockMetrics
}

func TestClient_Connect_Failure(t *testing.T) {
	client, _, mockLogger, mockMetrics := setupDB(t)

	mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any())

	mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).Times(2)

	// Mock Metric behavior
	mockMetrics.EXPECT().NewHistogram(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	// Perform the connect operation
	client.Connect()

	require.True(t, mockLogger.ctrl.Satisfied())
	require.True(t, mockMetrics.ctrl.Satisfied())
}

func Test_Query_Success(t *testing.T) {
	client, mockDgraphClient, mockLogger, mockMetrics := setupDB(t)

	mockTxn := NewMockTxn(mockDgraphClient.ctrl)
	mockDgraphClient.EXPECT().NewTxn().Return(mockTxn)

	mockTxn.EXPECT().Query(gomock.Any(), "my query").Return(&api.Response{Json: []byte(`{"result": "success"}`)}, nil)

	mockLogger.EXPECT().Debug(gomock.Any())

	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "dgraph_query_duration", gomock.Any())

	resp, err := client.Query(context.Background(), "my query")

	require.NoError(t, err, "Test_Query_Success Failed!")
	require.NotNil(t, resp, "Test_Query_Success Failed!")
	require.Equal(t, &api.Response{Json: []byte(`{"result": "success"}`)}, resp, "Test_Query_Success Failed!")
}

func Test_Query_Error(t *testing.T) {
	client, mockDgraphClient, mockLogger, mockMetrics := setupDB(t)

	client.tracer = otel.GetTracerProvider().Tracer("gofr-dgraph")

	mockTxn := NewMockTxn(mockDgraphClient.ctrl)
	mockDgraphClient.EXPECT().NewTxn().Return(mockTxn)

	mockTxn.EXPECT().Query(gomock.Any(), "my query").Return(nil, errQueryFailed)
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "dgraph_query_duration", gomock.Any())

	mockLogger.EXPECT().Debug(gomock.Any())
	mockLogger.EXPECT().Error("dgraph query failed: ", errQueryFailed)

	resp, err := client.Query(context.Background(), "my query")

	require.EqualError(t, err, errQueryFailed.Error(), "Test_Query_Error Failed!")
	require.Nil(t, resp, "Test_Query_Error Failed!")
}

func Test_QueryWithVars_Success(t *testing.T) {
	client, mockDgraphClient, mockLogger, mockMetrics := setupDB(t)

	mockTxn := NewMockTxn(mockDgraphClient.ctrl)
	mockDgraphClient.EXPECT().NewTxn().Return(mockTxn)

	query := "my query with vars"
	vars := map[string]string{"$var": "value"}

	mockTxn.EXPECT().QueryWithVars(gomock.Any(), query, vars).Return(&api.Response{Json: []byte(`{"result": "success"}`)}, nil)

	mockLogger.EXPECT().Debug(gomock.Any())

	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "dgraph_query_with_vars_duration", gomock.Any())

	// Call the QueryWithVars method
	resp, err := client.QueryWithVars(context.Background(), query, vars)

	require.NoError(t, err, "Test_QueryWithVars_Success Failed!")
	require.NotNil(t, resp, "Test_QueryWithVars_Success Failed!")
	require.Equal(t, &api.Response{Json: []byte(`{"result": "success"}`)}, resp, "Test_QueryWithVars_Success Failed!")
}

func Test_QueryWithVars_Error(t *testing.T) {
	client, mockDgraphClient, mockLogger, mockMetrics := setupDB(t)

	mockTxn := NewMockTxn(mockDgraphClient.ctrl)
	mockDgraphClient.EXPECT().NewTxn().Return(mockTxn)

	query := "my query with vars"
	vars := map[string]string{"$var": "value"}

	mockTxn.EXPECT().QueryWithVars(gomock.Any(), query, vars).Return(nil, errQueryFailed)
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "dgraph_query_with_vars_duration", gomock.Any())

	mockLogger.EXPECT().Debug(gomock.Any())
	mockLogger.EXPECT().Error("dgraph queryWithVars failed: ", errQueryFailed)

	// Call the QueryWithVars method
	resp, err := client.QueryWithVars(context.Background(), query, vars)

	require.ErrorIs(t, err, errQueryFailed, "Test_QueryWithVars_Error Failed!")
	require.Nil(t, resp, "Test_QueryWithVars_Error Failed!")
}

func Test_Mutate_Success(t *testing.T) {
	client, mockDgraphClient, mockLogger, mockMetrics := setupDB(t)

	mockTxn := NewMockTxn(mockDgraphClient.ctrl)
	mockDgraphClient.EXPECT().NewTxn().Return(mockTxn)

	mutation := &api.Mutation{CommitNow: true}

	mockTxn.EXPECT().Mutate(gomock.Any(), mutation).Return(&api.Response{Json: []byte(`{"result": "mutation success"}`)}, nil)
	mockTxn.EXPECT().Discard(gomock.Any()).Return(nil)

	mockLogger.EXPECT().Debug(gomock.Any())

	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "dgraph_mutate_duration", gomock.Any())

	// Call the Mutate method
	resp, err := client.Mutate(context.Background(), mutation)

	require.NoError(t, err, "Test_Mutate_Success Failed!")
	require.NotNil(t, resp, "Test_Mutate_Success Failed!")
	require.Equal(t, &api.Response{Json: []byte(`{"result": "mutation success"}`)}, resp, "Test_Mutate_Success Failed!")
}

func Test_Mutate_InvalidMutation(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)

	config := Config{Host: "localhost", Port: "9080"}
	client := New(config)
	client.UseLogger(mockLogger)
	client.UseMetrics(mockMetrics)

	mockDgraphClient := NewMockDgraphClient(ctrl)
	client.client = mockDgraphClient

	// Call the Mutate method with an invalid type
	resp, err := client.Mutate(context.Background(), "invalid mutation")

	require.EqualError(t, err, errInvalidMutation.Error(), "Test_Mutate_InvalidMutation Failed!")
	require.Nil(t, resp, "Test_Mutate_InvalidMutation Failed!")
}

func Test_Mutate_Error(t *testing.T) {
	client, mockDgraphClient, mockLogger, mockMetrics := setupDB(t)

	mockTxn := NewMockTxn(mockDgraphClient.ctrl)
	mockDgraphClient.EXPECT().NewTxn().Return(mockTxn)

	mutation := &api.Mutation{CommitNow: true}

	mockTxn.EXPECT().Mutate(gomock.Any(), mutation).Return(nil, errMutationFailed)
	mockTxn.EXPECT().Discard(gomock.Any()).Return(nil)
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "dgraph_mutate_duration", gomock.Any())

	mockLogger.EXPECT().Debug(gomock.Any())
	mockLogger.EXPECT().Error("dgraph mutation failed: ", errMutationFailed)

	// Call the Mutate method
	resp, err := client.Mutate(context.Background(), mutation)

	require.EqualError(t, err, "mutation failed", "Test_Mutate_Error Failed!")
	require.Nil(t, resp, "Test_Mutate_Error Failed!")
}

func Test_Alter_Success(t *testing.T) {
	client, mockDgraphClient, mockLogger, mockMetrics := setupDB(t)

	op := &api.Operation{}
	mockDgraphClient.EXPECT().Alter(gomock.Any(), op).Return(nil)

	mockLogger.EXPECT().Debug(gomock.Any())
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "dgraph_alter_duration", gomock.Any())

	err := client.Alter(context.Background(), op)

	require.NoError(t, err, "Test_Alter_Success Failed!")
}

func Test_Alter_Error(t *testing.T) {
	client, mockDgraphClient, mockLogger, mockMetrics := setupDB(t)

	op := &api.Operation{}
	mockDgraphClient.EXPECT().Alter(gomock.Any(), op).Return(errAlterFailed)
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "dgraph_alter_duration", gomock.Any())

	mockLogger.EXPECT().Debug(gomock.Any())
	mockLogger.EXPECT().Error("dgraph alter failed: ", errAlterFailed)

	err := client.Alter(context.Background(), op)

	require.ErrorIs(t, err, errAlterFailed, "Test_Alter_Error Failed!")
}

func Test_Alter_InvalidOperation(t *testing.T) {
	client, _, mockLogger, _ := setupDB(t)

	op := "invalid operation"

	mockLogger.EXPECT().Error("invalid operation type provided to alter")

	err := client.Alter(context.Background(), op)

	require.EqualError(t, err, errInvalidOperation.Error(), "Test_Alter_InvalidOperation Failed!")
}

func Test_NewTxn(t *testing.T) {
	client, mockDgraphClient, _, _ := setupDB(t)

	mockTxn := NewMockTxn(mockDgraphClient.ctrl)
	mockDgraphClient.EXPECT().NewTxn().Return(mockTxn)

	txn := client.NewTxn()

	require.NotNil(t, txn, "Test_NewTxn Failed!")
}

func Test_NewReadOnlyTxn(t *testing.T) {
	client, mockDgraphClient, _, _ := setupDB(t)

	mockReadOnlyTxn := NewMockTxn(mockDgraphClient.ctrl)
	mockDgraphClient.EXPECT().NewReadOnlyTxn().Return(mockReadOnlyTxn)

	txn := client.NewReadOnlyTxn()

	require.NotNil(t, txn, "Test_NewReadOnlyTxn Failed!")
}

func Test_ApplySchema_Success(t *testing.T) {
	client, mockDgraphClient, mockLogger, mockMetrics := setupDB(t)

	schema := "name: string @index(exact) ."
	expectedOp := &api.Operation{Schema: schema}

	mockDgraphClient.EXPECT().Alter(gomock.Any(), expectedOp).Return(nil)

	mockLogger.EXPECT().Debug(gomock.Any())
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "dgraph_alter_duration", gomock.Any())

	err := client.ApplySchema(context.Background(), schema)

	require.NoError(t, err, "Test_ApplySchema_Success Failed!")
}

func Test_ApplySchema_EmptySchema(t *testing.T) {
	config := Config{Host: "localhost", Port: "9080"}
	client := New(config)

	err := client.ApplySchema(context.Background(), "")

	require.Equal(t, err, errEmptySchema, "Test_ApplySchema_EmptySchema Failed!")
}

func Test_AddOrUpdateField_Success(t *testing.T) {
	client, mockDgraphClient, mockLogger, mockMetrics := setupDB(t)

	fieldName := "email"
	fieldType := "string"
	directives := "@index(hash)"
	expectedSchema := "email: string @index(hash)."
	expectedOp := &api.Operation{Schema: expectedSchema}

	mockDgraphClient.EXPECT().Alter(gomock.Any(), expectedOp).Return(nil)

	mockLogger.EXPECT().Debug(gomock.Any())
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "dgraph_alter_duration", gomock.Any())

	err := client.AddOrUpdateField(context.Background(), fieldName, fieldType, directives)

	require.NoError(t, err, "Test_AddOrUpdateField_Success Failed!")
}

func Test_AddOrUpdateField_EmptyFieldName(t *testing.T) {
	config := Config{Host: "localhost", Port: "9080"}
	client := New(config)

	err := client.AddOrUpdateField(context.Background(), "", "string", "@index(hash)")

	require.Equal(t, err, errEmptyField, "Test_AddOrUpdateField_EmptyFieldName Failed!")
}

func Test_DropField_Success(t *testing.T) {
	client, mockDgraphClient, mockLogger, mockMetrics := setupDB(t)

	fieldName := "email"
	expectedOp := &api.Operation{DropAttr: fieldName}

	mockDgraphClient.EXPECT().Alter(gomock.Any(), expectedOp).Return(nil)

	mockLogger.EXPECT().Debug(gomock.Any())
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "dgraph_alter_duration", gomock.Any())

	err := client.DropField(context.Background(), fieldName)

	require.NoError(t, err, "Test_DropField_Success Failed!")
}

func Test_DropField_Error(t *testing.T) {
	client, mockDgraphClient, mockLogger, mockMetrics := setupDB(t)

	fieldName := "email"
	expectedOp := &api.Operation{DropAttr: fieldName}

	mockDgraphClient.EXPECT().Alter(gomock.Any(), expectedOp).Return(errAlterFailed)
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "dgraph_alter_duration", gomock.Any())

	mockLogger.EXPECT().Debug(gomock.Any())
	mockLogger.EXPECT().Error("dgraph alter failed: ", errAlterFailed)

	err := client.DropField(context.Background(), fieldName)

	require.ErrorIs(t, err, errAlterFailed, "Test_DropField_Error Failed!")
}

// fakeDgraphServer is an in-process Dgraph gRPC server whose Query answers the
// connection health check.
type fakeDgraphServer struct {
	api.UnimplementedDgraphServer
}

func (*fakeDgraphServer) Query(context.Context, *api.Request) (*api.Response, error) {
	return &api.Response{Json: []byte(`{"health":[]}`)}, nil
}

// startFakeDgraphServer serves fakeDgraphServer on a loopback listener and returns
// its host and port.
func startFakeDgraphServer(t *testing.T) (host, port string) {
	t.Helper()

	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	srv := grpc.NewServer()
	api.RegisterDgraphServer(srv, &fakeDgraphServer{})

	go func() { _ = srv.Serve(lis) }()

	t.Cleanup(srv.Stop)

	host, port, err = net.SplitHostPort(lis.Addr().String())
	require.NoError(t, err)

	return host, port
}

func TestClient_Connect(t *testing.T) {
	host, port := startFakeDgraphServer(t)

	tests := []struct {
		desc       string
		config     Config
		setupMocks func(l *MockLogger, m *MockMetrics)
		expClient  bool
	}{
		{
			desc:   "invalid address fails client creation",
			config: Config{Host: "bad\x00host", Port: "9080"},
			setupMocks: func(l *MockLogger, _ *MockMetrics) {
				l.EXPECT().Debugf("connecting to Dgraph at %v", "bad\x00host:9080")
				l.EXPECT().Errorf("error while connecting to Dgraph, err: %v", gomock.Any())
			},
			expClient: false,
		},
		{
			desc:   "healthy server connects",
			config: Config{Host: host, Port: port},
			setupMocks: func(l *MockLogger, m *MockMetrics) {
				l.EXPECT().Debugf("connecting to Dgraph at %v", host+":"+port)
				m.EXPECT().NewHistogram(gomock.Any(), gomock.Any(), gomock.Any()).Times(4)
				l.EXPECT().Logf("connected to Dgraph server at %v:%v", host, port)
			},
			expClient: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockLogger := NewMockLogger(ctrl)
			mockMetrics := NewMockMetrics(ctrl)

			tc.setupMocks(mockLogger, mockMetrics)

			client := New(tc.config)
			client.UseLogger(mockLogger)
			client.UseMetrics(mockMetrics)

			client.Connect()

			require.Equal(t, tc.expClient, client.client != nil)
		})
	}
}

func TestClient_HealthCheck(t *testing.T) {
	tests := []struct {
		desc        string
		resp        *api.Response
		queryErr    error
		expLogErr   error
		expLogs     int
		expStatus   any
		expErr      error
		expErrCause error
	}{
		{
			desc: "healthy", resp: &api.Response{Json: []byte(`{"health":[]}`)}, queryErr: nil,
			expLogErr: nil, expLogs: 0, expStatus: "UP", expErr: nil, expErrCause: nil,
		},
		{
			desc: "query error", resp: nil, queryErr: errQueryFailed,
			expLogErr: errQueryFailed, expLogs: 1, expStatus: "DOWN",
			expErr: errHealthCheckFailed, expErrCause: errQueryFailed,
		},
		{
			desc: "empty response", resp: &api.Response{}, queryErr: nil,
			expLogErr: errEmptyHealthResponse, expLogs: 1, expStatus: "DOWN",
			expErr: errHealthCheckFailed, expErrCause: errEmptyHealthResponse,
		},
		{
			desc: "nil response without error", resp: nil, queryErr: nil,
			expLogErr: errEmptyHealthResponse, expLogs: 1, expStatus: "DOWN",
			expErr: errHealthCheckFailed, expErrCause: errEmptyHealthResponse,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockLogger := NewMockLogger(ctrl)
			mockDgraphClient := NewMockDgraphClient(ctrl)
			mockTxn := NewMockTxn(ctrl)

			client := New(Config{Host: "localhost", Port: "9080"})
			client.UseLogger(mockLogger)
			client.client = mockDgraphClient

			mockDgraphClient.EXPECT().NewTxn().Return(mockTxn)
			mockTxn.EXPECT().Query(gomock.Any(), gomock.Any()).Return(tc.resp, tc.queryErr)
			mockLogger.EXPECT().Errorf("dgraph health check failed: %v", tc.expLogErr).Times(tc.expLogs)

			status, err := client.HealthCheck(t.Context())

			requireHealthCheckErr(t, err, tc.expErr, tc.expErrCause)
			require.Equal(t, tc.expStatus, status)
		})
	}
}

// requireHealthCheckErr asserts the error returned by HealthCheck, using require.NoError
// for the healthy case instead of require.ErrorIs(t, nil, nil).
func requireHealthCheckErr(t *testing.T, err, expErr, expErrCause error) {
	t.Helper()

	if expErr == nil {
		require.NoError(t, err)

		return
	}

	require.ErrorIs(t, err, expErr)
	require.ErrorIs(t, err, expErrCause)
}

func Test_mutationToString(t *testing.T) {
	tests := []struct {
		desc     string
		mutation *api.Mutation
		expected string
	}{
		{desc: "valid json is compacted", mutation: &api.Mutation{SetJson: []byte("{\n  \"name\": \"gofr\"\n}")}, expected: `{"name":"gofr"}`},
		{desc: "invalid json", mutation: &api.Mutation{SetJson: []byte("{bad")}, expected: ""},
		{desc: "no set json", mutation: &api.Mutation{}, expected: ""},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			require.Equal(t, tc.expected, mutationToString(tc.mutation))
		})
	}
}

func Test_mutationSummary(t *testing.T) {
	tests := []struct {
		desc     string
		mutation *api.Mutation
		expected string
	}{
		{desc: "set json body is not included", mutation: &api.Mutation{SetJson: []byte(`{"name":"gofr"}`)},
			expected: "mutation set_json_bytes=15 set_nquads_bytes=0 delete_json_bytes=0 del_nquads_bytes=0"},
		{desc: "nquads and delete bodies are counted", mutation: &api.Mutation{
			SetNquads: []byte("<_:a> <name> \"gofr\" ."), DeleteJson: []byte(`{"uid":"0x1"}`),
			DelNquads: []byte("<0x1> <name> * .")},
			expected: "mutation set_json_bytes=0 set_nquads_bytes=21 delete_json_bytes=13 del_nquads_bytes=16"},
		{desc: "empty mutation", mutation: &api.Mutation{},
			expected: "mutation set_json_bytes=0 set_nquads_bytes=0 delete_json_bytes=0 del_nquads_bytes=0"},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			require.Equal(t, tc.expected, mutationSummary(tc.mutation))
		})
	}
}

func Test_varNames(t *testing.T) {
	require.Equal(t, []string{"$a", "$b"}, varNames(map[string]string{"$b": "secret", "$a": "value"}))
	require.Empty(t, varNames(nil))
}

// recordingTracer is a trace.Tracer that remembers every span it starts.
type recordingTracer struct {
	embedded.Tracer

	spans []*recordingSpan
}

func (r *recordingTracer) Start(ctx context.Context, name string, _ ...trace.SpanStartOption) (context.Context, trace.Span) {
	s := &recordingSpan{Span: noop.Span{}, name: name}
	r.spans = append(r.spans, s)

	return trace.ContextWithSpan(ctx, s), s
}

// recordingSpan counts End calls and captures the recorded error and status.
type recordingSpan struct {
	trace.Span

	name   string
	ended  int
	errs   []error
	status codes.Code
	attrs  []string
}

func (s *recordingSpan) SetAttributes(kv ...attribute.KeyValue) {
	for _, a := range kv {
		s.attrs = append(s.attrs, string(a.Key)+"="+a.Value.String())
	}
}

func (s *recordingSpan) End(...trace.SpanEndOption) { s.ended++ }

func (s *recordingSpan) RecordError(err error, _ ...trace.EventOption) { s.errs = append(s.errs, err) }

func (s *recordingSpan) SetStatus(code codes.Code, _ string) { s.status = code }

type spanEndCase struct {
	desc      string
	setup     func(dg *MockDgraphClient, txn *MockTxn)
	call      func(ctx context.Context, c *Client) error
	expSpan   string
	expMetric string
	expHistos int
	expErr    error
	expErrs   []error
	expStatus codes.Code
}

func spanEndCases() []spanEndCase {
	mutation := &api.Mutation{CommitNow: true}
	op := &api.Operation{Schema: "name: string ."}
	vars := map[string]string{"$a": "x"}
	okResp := &api.Response{Json: []byte(`{"q":[]}`)}

	query := func(ctx context.Context, c *Client) error { _, err := c.Query(ctx, "q"); return err }
	queryWithVars := func(ctx context.Context, c *Client) error { _, err := c.QueryWithVars(ctx, "q", vars); return err }
	mutate := func(ctx context.Context, c *Client) error { _, err := c.Mutate(ctx, mutation); return err }
	alter := func(ctx context.Context, c *Client) error { return c.Alter(ctx, op) }

	return []spanEndCase{
		{
			desc: "query success",
			setup: func(dg *MockDgraphClient, txn *MockTxn) {
				dg.EXPECT().NewTxn().Return(txn)
				txn.EXPECT().Query(gomock.Any(), "q").Return(okResp, nil)
			},
			call:    query,
			expSpan: "dgraph-query", expMetric: "dgraph_query_duration", expHistos: 1, expStatus: codes.Unset,
		},
		{
			desc: "query error",
			setup: func(dg *MockDgraphClient, txn *MockTxn) {
				dg.EXPECT().NewTxn().Return(txn)
				txn.EXPECT().Query(gomock.Any(), "q").Return(nil, errQueryFailed)
			},
			call:    query,
			expSpan: "dgraph-query", expMetric: "dgraph_query_duration", expHistos: 1,
			expErr: errQueryFailed, expErrs: []error{errQueryFailed}, expStatus: codes.Error,
		},
		{
			desc: "query with vars success",
			setup: func(dg *MockDgraphClient, txn *MockTxn) {
				dg.EXPECT().NewTxn().Return(txn)
				txn.EXPECT().QueryWithVars(gomock.Any(), "q", vars).Return(okResp, nil)
			},
			call:    queryWithVars,
			expSpan: "dgraph-query-with-vars", expMetric: "dgraph_query_with_vars_duration", expHistos: 1, expStatus: codes.Unset,
		},
		{
			desc: "query with vars error",
			setup: func(dg *MockDgraphClient, txn *MockTxn) {
				dg.EXPECT().NewTxn().Return(txn)
				txn.EXPECT().QueryWithVars(gomock.Any(), "q", vars).Return(nil, errQueryFailed)
			},
			call:    queryWithVars,
			expSpan: "dgraph-query-with-vars", expMetric: "dgraph_query_with_vars_duration", expHistos: 1,
			expErr: errQueryFailed, expErrs: []error{errQueryFailed}, expStatus: codes.Error,
		},
		{
			desc: "mutate success",
			setup: func(dg *MockDgraphClient, txn *MockTxn) {
				dg.EXPECT().NewTxn().Return(txn)
				txn.EXPECT().Mutate(gomock.Any(), mutation).Return(okResp, nil)
				txn.EXPECT().Discard(gomock.Any()).Return(nil)
			},
			call:    mutate,
			expSpan: "dgraph-mutate", expMetric: "dgraph_mutate_duration", expHistos: 1, expStatus: codes.Unset,
		},
		{
			desc: "mutate error",
			setup: func(dg *MockDgraphClient, txn *MockTxn) {
				dg.EXPECT().NewTxn().Return(txn)
				txn.EXPECT().Mutate(gomock.Any(), mutation).Return(nil, errMutationFailed)
				txn.EXPECT().Discard(gomock.Any()).Return(nil)
			},
			call:    mutate,
			expSpan: "dgraph-mutate", expMetric: "dgraph_mutate_duration", expHistos: 1,
			expErr: errMutationFailed, expErrs: []error{errMutationFailed}, expStatus: codes.Error,
		},
		{
			desc:    "mutate invalid type",
			setup:   func(*MockDgraphClient, *MockTxn) {},
			call:    func(ctx context.Context, c *Client) error { _, err := c.Mutate(ctx, "bad"); return err },
			expSpan: "dgraph-mutate", expErr: errInvalidMutation, expErrs: []error{errInvalidMutation}, expStatus: codes.Error,
		},
		{
			desc: "alter success",
			setup: func(dg *MockDgraphClient, _ *MockTxn) {
				dg.EXPECT().Alter(gomock.Any(), op).Return(nil)
			},
			call:    alter,
			expSpan: "dgraph-alter", expMetric: "dgraph_alter_duration", expHistos: 1, expStatus: codes.Unset,
		},
		{
			desc: "alter error",
			setup: func(dg *MockDgraphClient, _ *MockTxn) {
				dg.EXPECT().Alter(gomock.Any(), op).Return(errAlterFailed)
			},
			call:    alter,
			expSpan: "dgraph-alter", expMetric: "dgraph_alter_duration", expHistos: 1,
			expErr: errAlterFailed, expErrs: []error{errAlterFailed}, expStatus: codes.Error,
		},
		{
			desc:    "alter invalid type",
			setup:   func(*MockDgraphClient, *MockTxn) {},
			call:    func(ctx context.Context, c *Client) error { return c.Alter(ctx, "bad") },
			expSpan: "dgraph-alter", expErr: errInvalidOperation, expErrs: []error{errInvalidOperation}, expStatus: codes.Error,
		},
	}
}

func TestClient_SpanEndedOnEveryPath(t *testing.T) {
	for _, tc := range spanEndCases() {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockLogger := NewMockLogger(ctrl)
			mockMetrics := NewMockMetrics(ctrl)
			mockDgraph := NewMockDgraphClient(ctrl)
			tracer := &recordingTracer{}

			client := New(Config{})
			client.UseLogger(mockLogger)
			client.UseMetrics(mockMetrics)
			client.UseTracer(tracer)
			client.client = mockDgraph

			mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
			mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()
			mockMetrics.EXPECT().RecordHistogram(gomock.Any(), tc.expMetric, gomock.Any()).Times(tc.expHistos)
			tc.setup(mockDgraph, NewMockTxn(ctrl))

			err := tc.call(t.Context(), client)

			require.ErrorIs(t, err, tc.expErr)
			require.Len(t, tracer.spans, 1)
			require.Equal(t, tc.expSpan, tracer.spans[0].name)
			require.Equal(t, 1, tracer.spans[0].ended, "span must be ended exactly once")
			require.Equal(t, tc.expErrs, tracer.spans[0].errs)
			require.Equal(t, tc.expStatus, tracer.spans[0].status)
		})
	}
}

// Variable values and mutation bodies must not reach span attributes. The
// DEBUG log lines keep them, like the other clients, for local debugging.
func TestClient_PayloadNotInSpan(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	mockDgraph := NewMockDgraphClient(ctrl)
	tracer := &recordingTracer{}

	client := New(Config{})
	client.UseLogger(mockLogger)
	client.UseMetrics(mockMetrics)
	client.UseTracer(tracer)
	client.client = mockDgraph

	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	vars := map[string]string{"$email": "jane@example.com"}
	mockTxn := NewMockTxn(ctrl)
	mockDgraph.EXPECT().NewTxn().Return(mockTxn).Times(2)
	mockTxn.EXPECT().QueryWithVars(gomock.Any(), "q", vars).Return(&api.Response{}, nil)

	mutation := &api.Mutation{CommitNow: true, SetJson: []byte(`{"email":"jane@example.com"}`)}
	mockTxn.EXPECT().Mutate(gomock.Any(), mutation).Return(&api.Response{}, nil)
	mockTxn.EXPECT().Discard(gomock.Any()).Return(nil)

	_, err := client.QueryWithVars(context.Background(), "q", vars)
	require.NoError(t, err)

	_, err = client.Mutate(context.Background(), mutation)
	require.NoError(t, err)

	require.Len(t, tracer.spans, 2)

	for _, span := range tracer.spans {
		for _, attr := range span.attrs {
			require.NotContains(t, attr, "jane@example.com")
		}
	}
}
