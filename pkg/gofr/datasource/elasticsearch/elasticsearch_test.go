package elasticsearch

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/elastic/go-elasticsearch/v8"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/mock/gomock"
)

var (
	errTestFailed = errors.New("test operation failed")
)

// mockTransport implements the elasticsearch.Transport interface for testing.
type mockTransport struct {
	response *http.Response
	err      error
}

func (t *mockTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return t.response, t.err
}

func (t *mockTransport) Perform(*http.Request) (*http.Response, error) {
	return t.response, t.err
}

func createMockResponse(statusCode int, body string) *http.Response {
	return &http.Response{
		StatusCode: statusCode,
		Body:       io.NopCloser(bytes.NewBufferString(body)),
		Header: http.Header{"Content-Type": []string{"application/json"},
			"X-Elastic-Product": []string{"Elasticsearch"}},
	}
}

// setupTest creates a client with mocked components for testing.
func setupTest(t *testing.T) (*Client, *mockTransport) {
	t.Helper()

	ctrl := gomock.NewController(t)

	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	mockTransport := &mockTransport{}

	// Create a client with a custom transport
	es, err := elasticsearch.NewClient(elasticsearch.Config{
		Transport:               mockTransport,
		DiscoverNodesOnStart:    false,
		EnableMetrics:           false,
		EnableCompatibilityMode: true,
	})
	require.NoError(t, err)

	config := Config{
		Addresses: []string{"http://localhost:9200"},
		Username:  "elastic",
		Password:  "changeme",
	}

	client := New(config)
	client.client = es // Replace the client with our mocked version
	client.UseLogger(mockLogger)
	client.UseMetrics(mockMetrics)
	client.UseTracer(otel.GetTracerProvider().Tracer("gofr-elasticsearch"))

	// Setup common expectations for metrics and logging
	mockMetrics.EXPECT().NewHistogram("es_request_duration_ms", gomock.Any(), gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "es_request_duration_ms", gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Logf(gomock.Any(), gomock.Any()).AnyTimes()

	return client, mockTransport
}

func TestClient_CreateIndex_Success(t *testing.T) {
	client, transport := setupTest(t)

	transport.response = createMockResponse(200, `{"acknowledged": true}`)
	defer transport.response.Body.Close()

	transport.err = nil

	settings := map[string]any{
		"settings": map[string]any{
			"number_of_shards": 1,
		},
	}

	err := client.CreateIndex(t.Context(), "test-index", settings)
	require.NoError(t, err)
}

func TestClient_CreateIndex_Errors(t *testing.T) {
	resp := createMockResponse(400, `{"error": "index already exists"}`)
	defer resp.Body.Close()

	tests := []struct {
		name       string
		index      string
		settings   map[string]any
		resp       *http.Response
		httpErr    error
		errMessage string
	}{
		{
			name:       "empty index name",
			index:      "",
			settings:   map[string]any{},
			errMessage: "index name cannot be empty",
		},
		{
			name:       "unmarshalable settings",
			index:      "test-index",
			settings:   map[string]any{"invalid": make(chan int)},
			errMessage: "error marshaling data: settings",
		},
		{
			name:       "elasticsearch operation error",
			index:      "test-index",
			settings:   map[string]any{},
			httpErr:    errTestFailed,
			errMessage: "elasticsearch operation error",
		},
		{
			name:       "elasticsearch response error",
			index:      "test-index",
			settings:   map[string]any{},
			resp:       resp,
			errMessage: "invalid elasticsearch response",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, transport := setupTest(t)
			transport.response = tt.resp
			transport.err = tt.httpErr

			err := client.CreateIndex(t.Context(), tt.index, tt.settings)

			require.Error(t, err)
			require.Contains(t, err.Error(), tt.errMessage)
		})
	}
}

func TestClient_DeleteIndex_Success(t *testing.T) {
	client, transport := setupTest(t)

	transport.response = createMockResponse(200, `{"acknowledged": true}`)
	transport.err = nil

	defer transport.response.Body.Close()

	err := client.DeleteIndex(t.Context(), "test-index")
	require.NoError(t, err)
}

func TestClient_DeleteIndex_Errors(t *testing.T) {
	resp := createMockResponse(404, `{"error": "index not found"}`)
	defer resp.Body.Close()

	tests := []struct {
		name       string
		index      string
		resp       *http.Response
		httpErr    error
		errMessage string
	}{
		{
			name:       "empty index name",
			index:      "",
			errMessage: "index name cannot be empty",
		},
		{
			name:       "elasticsearch operation error",
			index:      "test-index",
			httpErr:    errTestFailed,
			errMessage: "elasticsearch operation error",
		},
		{
			name:       "elasticsearch response error",
			index:      "test-index",
			resp:       resp,
			errMessage: "invalid elasticsearch response",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, transport := setupTest(t)
			transport.response = tt.resp
			transport.err = tt.httpErr

			err := client.DeleteIndex(t.Context(), tt.index)

			require.Error(t, err)
			require.Contains(t, err.Error(), tt.errMessage)
		})
	}
}

func TestClient_IndexDocument_Success(t *testing.T) {
	client, transport := setupTest(t)

	transport.response = createMockResponse(201, `{"result":"created"}`)
	transport.err = nil

	defer transport.response.Body.Close()

	document := map[string]any{
		"title": "Test Document",
	}

	err := client.IndexDocument(t.Context(), "test-index", "123", document)
	require.NoError(t, err)
}

func TestClient_IndexDocument_Errors(t *testing.T) {
	resp := createMockResponse(400, `{"error":"bad request"}`)
	defer resp.Body.Close()

	tests := []struct {
		name       string
		index      string
		id         string
		document   any
		resp       *http.Response
		httpErr    error
		errMessage string
	}{
		{
			name:       "empty index",
			index:      "",
			id:         "123",
			document:   map[string]any{},
			errMessage: "index name cannot be empty",
		},
		{
			name:       "empty document ID",
			index:      "test-index",
			id:         "",
			document:   map[string]any{},
			errMessage: "document ID cannot be empty",
		},
		{
			name:       "json `marshaling` error",
			index:      "test-index",
			id:         "123",
			document:   make(chan int),
			errMessage: "error marshaling data",
		},
		{
			name:       "elasticsearch operation error",
			index:      "test-index",
			id:         "123",
			document:   map[string]any{},
			httpErr:    errTestFailed,
			errMessage: "elasticsearch operation error",
		},
		{
			name:       "elasticsearch response error",
			index:      "test-index",
			id:         "123",
			document:   map[string]any{},
			resp:       resp,
			errMessage: "invalid elasticsearch response",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, transport := setupTest(t)
			transport.response = tt.resp
			transport.err = tt.httpErr

			err := client.IndexDocument(t.Context(), tt.index, tt.id, tt.document)

			require.Error(t, err)
			require.Contains(t, err.Error(), tt.errMessage)
		})
	}
}

func TestClient_GetDocument_Success(t *testing.T) {
	client, transport := setupTest(t)

	responseBody := `{"_id":"123", "_source": {"title": "Test Document"}}`
	transport.response = createMockResponse(200, responseBody)
	transport.err = nil

	defer transport.response.Body.Close()

	result, err := client.GetDocument(t.Context(), "test-index", "123")
	require.NoError(t, err)
	require.Equal(t, "123", result["_id"])
	require.Equal(t, map[string]any{"title": "Test Document"}, result["_source"])
}

func TestClient_GetDocument_Errors(t *testing.T) {
	invalidJSONResp := createMockResponse(200, `{"_source":`)
	defer invalidJSONResp.Body.Close()

	notFoundResp := createMockResponse(404, `{"error":"not found"}`)
	defer notFoundResp.Body.Close()

	tests := []struct {
		name       string
		index      string
		id         string
		resp       *http.Response
		httpErr    error
		errMessage string
	}{
		{
			name:       "empty index",
			index:      "",
			id:         "123",
			errMessage: "index name cannot be empty",
		},
		{
			name:       "empty document ID",
			index:      "test-index",
			id:         "",
			errMessage: "document ID cannot be empty",
		},
		{
			name:       "elasticsearch operation error",
			index:      "test-index",
			id:         "123",
			httpErr:    errTestFailed,
			errMessage: "elasticsearch operation error",
		},
		{
			name:       "elasticsearch response error",
			index:      "test-index",
			id:         "123",
			resp:       createMockResponse(404, `{"error":"not found"}`),
			errMessage: "invalid elasticsearch response",
		},
		{
			name:       "json decoding error",
			index:      "test-index",
			id:         "123",
			resp:       invalidJSONResp,
			errMessage: "error parsing response",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, transport := setupTest(t)
			transport.response = tt.resp
			transport.err = tt.httpErr

			_, err := client.GetDocument(t.Context(), tt.index, tt.id)

			require.Error(t, err)
			require.Contains(t, err.Error(), tt.errMessage)
		})
	}
}

func TestClient_UpdateDocument_Success(t *testing.T) {
	client, transport := setupTest(t)

	transport.response = createMockResponse(200, `{"result":"updated"}`)
	transport.err = nil

	defer transport.response.Body.Close()

	err := client.UpdateDocument(t.Context(), "test-index", "123", map[string]any{
		"name": "updated name",
	})
	require.NoError(t, err)
}

func TestClient_UpdateDocument_Errors(t *testing.T) {
	errResp := createMockResponse(500, `{"error":"internal error"}`)
	defer errResp.Body.Close()

	tests := []struct {
		name        string
		index       string
		id          string
		update      map[string]any
		response    *http.Response
		err         error
		expectedMsg string
	}{
		{
			name:        "empty index",
			index:       "",
			id:          "123",
			update:      map[string]any{"field": "value"},
			expectedMsg: "index name cannot be empty",
		},
		{
			name:        "empty document ID",
			index:       "test-index",
			id:          "",
			update:      map[string]any{"field": "value"},
			expectedMsg: "document ID cannot be empty",
		},
		{
			name:        "empty update map",
			index:       "test-index",
			id:          "123",
			update:      map[string]any{},
			expectedMsg: "query cannot be empty",
		},
		{
			name:        "json marshal error",
			index:       "test-index",
			id:          "123",
			update:      map[string]any{"field": make(chan int)},
			expectedMsg: "error marshaling data: update: json: unsupported type: chan int",
		},
		{
			name:        "elasticsearch transport error",
			index:       "test-index",
			id:          "123",
			update:      map[string]any{"field": "value"},
			err:         errOperation,
			expectedMsg: "elasticsearch operation error: updating document",
		},
		{
			name:        "elasticsearch error response",
			index:       "test-index",
			id:          "123",
			update:      map[string]any{"field": "value"},
			response:    errResp,
			expectedMsg: "invalid elasticsearch response: [500 Internal Server Error]",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, transport := setupTest(t)

			transport.response = tt.response
			transport.err = tt.err

			err := client.UpdateDocument(t.Context(), tt.index, tt.id, tt.update)

			require.Error(t, err)
			require.Contains(t, err.Error(), tt.expectedMsg)
		})
	}
}

func TestClient_DeleteDocument_Success(t *testing.T) {
	client, transport := setupTest(t)

	transport.response = createMockResponse(200, `{"result":"deleted"}`)
	transport.err = nil

	defer transport.response.Body.Close()

	err := client.DeleteDocument(t.Context(), "test-index", "123")
	require.NoError(t, err)
}

func TestClient_DeleteDocument_Errors(t *testing.T) {
	notFoundResp := createMockResponse(500, `{"error":"not found"}`)
	defer notFoundResp.Body.Close()

	tests := []struct {
		name        string
		index       string
		id          string
		response    *http.Response
		err         error
		expectedMsg string
	}{
		{
			name:        "empty index",
			index:       "",
			id:          "123",
			expectedMsg: "index name cannot be empty",
		},
		{
			name:        "empty document ID",
			index:       "test-index",
			id:          "",
			expectedMsg: "document ID cannot be empty",
		},
		{
			name:        "elasticsearch transport error",
			index:       "test-index",
			id:          "123",
			err:         errOperation,
			expectedMsg: "elasticsearch operation error: deleting document",
		},
		{
			name:        "elasticsearch error response",
			index:       "test-index",
			id:          "123",
			response:    createMockResponse(500, `{"error":"not found"}`),
			expectedMsg: "invalid elasticsearch response: [500 Internal Server Error]",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, transport := setupTest(t)

			transport.response = tt.response
			transport.err = tt.err

			err := client.DeleteDocument(t.Context(), tt.index, tt.id)

			require.Error(t, err)
			require.Contains(t, err.Error(), tt.expectedMsg)
		})
	}
}

func TestClient_Search_Success(t *testing.T) {
	client, transport := setupTest(t)

	responseBody := `{
		"took": 15,
		"hits": {
			"total": {"value": 1},
			"hits": [{"_id": "1", "_source": {"title": "Test"}}]
		}
	}`
	transport.response = createMockResponse(200, responseBody)
	transport.err = nil

	defer transport.response.Body.Close()

	query := map[string]any{
		"query": map[string]any{
			"match_all": map[string]any{},
		},
	}

	result, err := client.Search(t.Context(), []string{"test-index"}, query)

	require.NoError(t, err)
	require.InDelta(t, 1.0, result["hits"].(map[string]any)["total"].(map[string]any)["value"], 0.0001)
}

func TestClient_Search_Errors(t *testing.T) {
	internalServerErrorResp := createMockResponse(500, `{"error": "internal server error"}`)
	defer internalServerErrorResp.Body.Close()

	invalidJSONResp := createMockResponse(200, `{"invalid": json`)
	defer invalidJSONResp.Body.Close()

	tests := []struct {
		name        string
		indices     []string
		query       map[string]any
		response    *http.Response
		err         error
		expectedMsg string
	}{
		{
			name:        "empty indices",
			indices:     []string{},
			query:       map[string]any{"query": map[string]any{}},
			expectedMsg: "index name cannot be empty",
		},
		{
			name:        "nil query",
			indices:     []string{"test-index"},
			query:       nil,
			expectedMsg: "query cannot be empty",
		},
		{
			name:        "elasticsearch transport error",
			indices:     []string{"test-index"},
			query:       map[string]any{"query": map[string]any{}},
			err:         errOperation,
			expectedMsg: "elasticsearch operation error: executing search",
		},
		{
			name:        "elasticsearch error response",
			indices:     []string{"test-index"},
			query:       map[string]any{"query": map[string]any{}},
			response:    internalServerErrorResp,
			expectedMsg: "invalid elasticsearch response",
		},
		{
			name:        "invalid json response",
			indices:     []string{"test-index"},
			query:       map[string]any{"query": map[string]any{}},
			response:    invalidJSONResp,
			expectedMsg: "error parsing response",
		},
		{
			name:        "unmarshalable query",
			indices:     []string{"test-index"},
			query:       map[string]any{"invalid": make(chan int)},
			expectedMsg: "error marshaling data: query",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, transport := setupTest(t)

			transport.response = tt.response
			transport.err = tt.err

			_, err := client.Search(t.Context(), tt.indices, tt.query)

			require.Error(t, err)
			require.Contains(t, err.Error(), tt.expectedMsg)
		})
	}
}

func TestClient_Bulk_Success(t *testing.T) {
	client, transport := setupTest(t)

	responseBody := `{
		"took": 30,
		"errors": false,
		"items": [
			{"index": {"status": 201}},
			{"index": {"status": 201}}
		]
	}`
	transport.response = createMockResponse(200, responseBody)
	transport.err = nil

	defer transport.response.Body.Close()

	operations := []map[string]any{
		{"index": map[string]any{"_index": "test-index", "_id": "1"}},
		{"title": "Document 1"},
		{"index": map[string]any{"_index": "test-index", "_id": "2"}},
		{"title": "Document 2"},
	}

	result, err := client.Bulk(t.Context(), operations)

	require.NoError(t, err)
	require.False(t, result["errors"].(bool))
	require.Len(t, result["items"].([]any), 2)
}

func TestClient_Bulk_Errors(t *testing.T) {
	invalidJSONResp := createMockResponse(200, `{"invalid": json`)
	defer invalidJSONResp.Body.Close()

	badRequestResp := createMockResponse(400, `{"error": "bad request"}`)
	defer badRequestResp.Body.Close()

	tests := []struct {
		name        string
		operations  []map[string]any
		response    *http.Response
		err         error
		expectedMsg string
	}{
		{
			name:        "empty operations",
			operations:  []map[string]any{},
			expectedMsg: "operations cannot be empty",
		},
		{
			name:        "json marshal error",
			operations:  []map[string]any{{"invalid": make(chan int)}},
			expectedMsg: "error encoding operation",
		},
		{
			name:        "elasticsearch transport error",
			operations:  []map[string]any{{"index": map[string]any{"_index": "test-index"}}},
			err:         errOperation,
			expectedMsg: "elasticsearch operation error: executing bulk",
		},
		{
			name:        "elasticsearch error response",
			operations:  []map[string]any{{"index": map[string]any{"_index": "test-index"}}},
			response:    badRequestResp,
			expectedMsg: "invalid elasticsearch response",
		},
		{
			name:        "invalid json response",
			operations:  []map[string]any{{"index": map[string]any{"_index": "test-index"}}},
			response:    invalidJSONResp,
			expectedMsg: "error parsing response",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, transport := setupTest(t)

			transport.response = tt.response
			transport.err = tt.err

			_, err := client.Bulk(t.Context(), tt.operations)

			require.Error(t, err)
			require.Contains(t, err.Error(), tt.expectedMsg)
		})
	}
}

func TestClient_Connect_Success(t *testing.T) {
	ctrl := gomock.NewController(t)

	client, _ := setupTest(t)
	mockLogger := NewMockLogger(ctrl)

	client.UseLogger(mockLogger)

	mux := http.NewServeMux()

	// Handle ping endpoint
	mux.HandleFunc("/_ping", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		w.WriteHeader(http.StatusOK)

		_, err := w.Write([]byte(`{}`))
		if err != nil {
			t.Error("failed to write response: ", err)
		}
	})

	// Handle info endpoint
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		w.WriteHeader(http.StatusOK)

		_, err := w.Write([]byte(`{
   "name": "test-node",
   "cluster_name": "test-cluster",
   "version": {
    "number": "8.0.0"
   }
  }`))
		if err != nil {
			t.Error("failed to write response: ", err)
		}
	})

	mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Errorf("Elasticsearch health check failed: %v", gomock.Any())

	server := httptest.NewServer(mux)
	defer server.Close()

	client.Connect()

	require.NotNil(t, client.client, "Elasticsearch client should be initialized")
}

func TestClient_HealthCheck_HonorsContext(t *testing.T) {
	// release unblocks the info handler if the client never cancels the request, so a failing
	// run ends instead of hanging on server.Close.
	release := make(chan struct{})

	var releaseOnce sync.Once

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Elastic-Product", "Elasticsearch")

		if r.Method == http.MethodGet {
			// Cluster info: answer only once the request is canceled.
			select {
			case <-r.Context().Done():
			case <-release:
			}

			return
		}

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	es, err := elasticsearch.NewClient(elasticsearch.Config{Addresses: []string{server.URL}})
	require.NoError(t, err)

	client := New(Config{Addresses: []string{server.URL}})
	client.client = es

	canceled, cancel := context.WithCancel(t.Context())
	cancel()

	tests := []struct {
		name    string
		ctx     func(t *testing.T) context.Context
		wantErr error
	}{
		{
			name:    "canceled context fails the ping",
			ctx:     func(*testing.T) context.Context { return canceled },
			wantErr: errHealthCheckFailed,
		},
		{
			name: "deadline during cluster info returns promptly",
			ctx: func(t *testing.T) context.Context {
				t.Helper()

				ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
				t.Cleanup(cancel)

				return ctx
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			type result struct {
				health any
				err    error
			}

			done := make(chan result, 1)
			ctx := tc.ctx(t)

			go func() {
				h, err := client.HealthCheck(ctx)
				done <- result{health: h, err: err}
			}()

			var res result

			select {
			case res = <-done:
			case <-time.After(2 * time.Second):
				releaseOnce.Do(func() { close(release) })
				t.Fatal("HealthCheck did not return after its context was done")
			}

			require.ErrorIs(t, res.err, tc.wantErr)

			h, ok := res.health.(*Health)
			require.True(t, ok)
			require.NotContains(t, h.Details, "cluster_name")
		})
	}
}

func TestClient_Connect(t *testing.T) {
	tests := []struct {
		name         string
		pingStatus   int
		addresses    func(serverURL string) []string
		setupMocks   func(l *MockLogger)
		expClientSet bool
	}{
		{
			name:       "invalid address fails client creation",
			pingStatus: http.StatusOK,
			addresses:  func(string) []string { return []string{"://invalid-address"} },
			setupMocks: func(l *MockLogger) {
				l.EXPECT().Errorf("error creating Elasticsearch client: %v", gomock.Any())
			},
			expClientSet: false,
		},
		{
			name:       "health check failure is logged",
			pingStatus: http.StatusInternalServerError,
			addresses:  func(serverURL string) []string { return []string{serverURL} },
			setupMocks: func(l *MockLogger) {
				l.EXPECT().Errorf("Elasticsearch health check failed: %v", errHealthCheckFailed)
			},
			expClientSet: true,
		},
		{
			name:       "successful connection",
			pingStatus: http.StatusOK,
			addresses:  func(serverURL string) []string { return []string{serverURL} },
			setupMocks: func(l *MockLogger) {
				l.EXPECT().Logf("connected to Elasticsearch successfully at : %v", gomock.Any())
			},
			expClientSet: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockLogger := NewMockLogger(ctrl)
			mockMetrics := NewMockMetrics(ctrl)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Elastic-Product", "Elasticsearch")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.pingStatus)

				_, _ = w.Write([]byte(`{"cluster_name": "test-cluster", "version": {"number": "8.0.0"}}`))
			}))
			defer server.Close()

			mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()
			mockMetrics.EXPECT().NewHistogram("es_request_duration_ms", gomock.Any(), gomock.Any()).AnyTimes()
			tt.setupMocks(mockLogger)

			client := New(Config{Addresses: tt.addresses(server.URL), Username: "elastic", Password: "changeme"})
			client.UseLogger(mockLogger)
			client.UseMetrics(mockMetrics)

			client.Connect()

			require.Equal(t, tt.expClientSet, client.client != nil)
		})
	}
}

func TestClient_HealthCheck(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		body       string
		httpErr    error
		expErr     error
		expStatus  string
		expDetails map[string]any
	}{
		{
			name:       "ping transport error",
			statusCode: http.StatusOK,
			httpErr:    errTestFailed,
			expErr:     errHealthCheckFailed,
			expStatus:  statusDown,
			expDetails: map[string]any{"error": errTestFailed.Error()},
		},
		{
			name:       "ping error response",
			statusCode: http.StatusInternalServerError,
			body:       `{}`,
			expErr:     errHealthCheckFailed,
			expStatus:  statusDown,
			expDetails: map[string]any{"error": "[500 Internal Server Error] {}"},
		},
		{
			name:       "healthy cluster with info",
			statusCode: http.StatusOK,
			body:       `{"cluster_name": "test-cluster", "version": {"number": "8.0.0"}}`,
			expStatus:  statusUp,
			expDetails: map[string]any{"cluster_name": "test-cluster", "version": "8.0.0"},
		},
		{
			name:       "healthy cluster with undecodable info",
			statusCode: http.StatusOK,
			body:       `{"cluster_name": `,
			expStatus:  statusUp,
			expDetails: map[string]any{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, transport := setupTest(t)

			transport.response = createMockResponse(tt.statusCode, tt.body)
			defer transport.response.Body.Close()

			transport.err = tt.httpErr

			res, err := client.HealthCheck(t.Context())

			require.ErrorIs(t, err, tt.expErr)

			h, ok := res.(*Health)
			require.True(t, ok)
			require.Equal(t, tt.expStatus, h.Status)
			require.Equal(t, client.config.Addresses, h.Details["addresses"])
			require.Equal(t, client.config.Username, h.Details["username"])

			for k, v := range tt.expDetails {
				require.Equal(t, v, h.Details[k], k)
			}
		})
	}
}

func TestClient_OperationsWithoutTracer(t *testing.T) {
	tests := []struct {
		name string
		op   func(ctx context.Context, c *Client) error
	}{
		{
			name: "delete index",
			op:   func(ctx context.Context, c *Client) error { return c.DeleteIndex(ctx, "test-index") },
		},
		{
			name: "create index",
			op:   func(ctx context.Context, c *Client) error { return c.CreateIndex(ctx, "test-index", map[string]any{}) },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, transport := setupTest(t)
			client.tracer = nil

			transport.response = createMockResponse(200, `{"acknowledged": true}`)
			defer transport.response.Body.Close()

			require.NoError(t, tt.op(t.Context(), client))
		})
	}
}

// spanRecorder is a tracer that counts the spans it starts and ends, and the ones marked as failed.
type spanRecorder struct {
	noop.Tracer

	started, ended, failed int
}

func (r *spanRecorder) Start(ctx context.Context, _ string, _ ...trace.SpanStartOption) (context.Context, trace.Span) {
	r.started++

	span := &recordedSpan{recorder: r}

	return trace.ContextWithSpan(ctx, span), span
}

type recordedSpan struct {
	noop.Span

	recorder *spanRecorder
}

func (s *recordedSpan) End(...trace.SpanEndOption) { s.recorder.ended++ }

func (s *recordedSpan) SetStatus(code codes.Code, _ string) {
	if code == codes.Error {
		s.recorder.failed++
	}
}

func TestClient_OperationsRecordEveryCall(t *testing.T) {
	operations := []struct {
		name string
		op   func(ctx context.Context, c *Client) error
	}{
		{"create index", func(ctx context.Context, c *Client) error { return c.CreateIndex(ctx, "idx", map[string]any{}) }},
		{"delete index", func(ctx context.Context, c *Client) error { return c.DeleteIndex(ctx, "idx") }},
		{"index document", func(ctx context.Context, c *Client) error { return c.IndexDocument(ctx, "idx", "1", map[string]any{}) }},
		{"get document", func(ctx context.Context, c *Client) error { _, err := c.GetDocument(ctx, "idx", "1"); return err }},
		{"update document", func(ctx context.Context, c *Client) error {
			return c.UpdateDocument(ctx, "idx", "1", map[string]any{"a": 1})
		}},
		{"delete document", func(ctx context.Context, c *Client) error { return c.DeleteDocument(ctx, "idx", "1") }},
		{"search", func(ctx context.Context, c *Client) error {
			_, err := c.Search(ctx, []string{"idx"}, map[string]any{"query": map[string]any{}})
			return err
		}},
		{"bulk", func(ctx context.Context, c *Client) error {
			_, err := c.Bulk(ctx, []map[string]any{{"index": map[string]any{"_index": "idx"}}})
			return err
		}},
	}

	outcomes := []struct {
		name      string
		status    int
		err       error
		expFailed int
	}{
		{name: "success", status: http.StatusOK},
		{name: "error response", status: http.StatusNotFound, expFailed: 1},
		{name: "transport error", err: errTestFailed, expFailed: 1},
	}

	for _, op := range operations {
		for _, outcome := range outcomes {
			t.Run(op.name+" "+outcome.name, func(t *testing.T) {
				client, transport, recorder := setupRecordingTest(t)

				transport.response = createMockResponse(outcome.status, `{"acknowledged":true}`)
				defer transport.response.Body.Close()

				transport.err = outcome.err

				err := op.op(t.Context(), client)

				require.Equal(t, outcome.expFailed == 1, err != nil, "unexpected result: %v", err)
				require.Equal(t, 1, recorder.started)
				require.Equal(t, 1, recorder.ended, "every span that is started must be ended")
				require.Equal(t, outcome.expFailed, recorder.failed)
			})
		}

		t.Run(op.name+" panic", func(t *testing.T) {
			client, _, recorder := setupRecordingTest(t)

			// a client that could not be created at startup is nil, so the call panics.
			client.client = nil

			var recovered any

			func() {
				defer func() { recovered = recover() }()

				_ = op.op(t.Context(), client)
			}()

			require.NotNil(t, recovered, "the panic must propagate to the caller")
			require.Implements(t, (*runtime.Error)(nil), recovered, "the original panic value must be re-raised")
			require.Equal(t, 1, recorder.started)
			require.Equal(t, 1, recorder.ended, "a panicking operation must still end its span")
			require.Equal(t, 1, recorder.failed, "a panicking operation must not be reported as a success")
		})
	}
}

// setupRecordingTest creates a client whose tracer counts spans, and whose metrics expect exactly one duration
// sample.
func setupRecordingTest(t *testing.T) (*Client, *mockTransport, *spanRecorder) {
	t.Helper()

	ctrl := gomock.NewController(t)
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	transport := &mockTransport{}

	es, err := elasticsearch.NewClient(elasticsearch.Config{
		Transport:               transport,
		EnableCompatibilityMode: true,
		DisableRetry:            true,
	})
	require.NoError(t, err)

	recorder := &spanRecorder{}

	client := New(Config{Addresses: []string{"http://localhost:9200"}})
	client.client = es
	client.UseLogger(mockLogger)
	client.UseMetrics(mockMetrics)
	client.UseTracer(recorder)

	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "es_request_duration_ms", gomock.Any()).Times(1)
	mockLogger.EXPECT().Debug(gomock.Any()).Times(1)

	return client, transport, recorder
}

type payloadLogger struct{}

func (payloadLogger) Debug(...any)                 {}
func (payloadLogger) Debugf(string, ...any)        {}
func (payloadLogger) Log(...any)                   {}
func (payloadLogger) Logf(string, ...any)          {}
func (payloadLogger) Error(...any)                 {}
func (payloadLogger) Errorf(string, ...any)        {}

type payloadMetrics struct{}

func (payloadMetrics) NewHistogram(string, string, ...float64)                     {}
func (payloadMetrics) RecordHistogram(context.Context, string, float64, ...string) {}

type payloadTracer struct {
	noop.Tracer

	spans []*payloadSpan
}

func (r *payloadTracer) Start(ctx context.Context, _ string, _ ...trace.SpanStartOption) (context.Context, trace.Span) {
	s := &payloadSpan{Span: noop.Span{}}
	r.spans = append(r.spans, s)

	return trace.ContextWithSpan(ctx, s), s
}

type payloadSpan struct {
	trace.Span

	attrs []string
}

func (s *payloadSpan) SetAttributes(kv ...attribute.KeyValue) {
	for _, a := range kv {
		s.attrs = append(s.attrs, string(a.Key)+"="+a.Value.String())
	}
}

func (s *payloadSpan) End(...trace.SpanEndOption) {}

// Document bodies, update payloads, bulk operations and search queries must
// not reach span attributes. The DEBUG log keeps the request payload, like
// the other clients, for local debugging.
func TestClient_PayloadNotInSpan(t *testing.T) {
	transport := &mockTransport{}

	es, err := elasticsearch.NewClient(elasticsearch.Config{
		Transport:               transport,
		DiscoverNodesOnStart:    false,
		EnableMetrics:           false,
		EnableCompatibilityMode: true,
	})
	require.NoError(t, err)

	tracer := &payloadTracer{}

	client := New(Config{})
	client.client = es
	client.UseLogger(payloadLogger{})
	client.UseMetrics(payloadMetrics{})
	client.UseTracer(tracer)

	secret := "jane@example.com"

	transport.response = createMockResponse(200, `{"result":"created"}`)
	require.NoError(t, client.IndexDocument(t.Context(), "users", "1", map[string]any{"email": secret}))

	transport.response = createMockResponse(200, `{"result":"updated"}`)
	require.NoError(t, client.UpdateDocument(t.Context(), "users", "1", map[string]any{"email": secret}))

	transport.response = createMockResponse(200, `{"errors":false,"items":[]}`)
	_, err = client.Bulk(t.Context(), []map[string]any{{"index": map[string]any{"_index": "users"}}, {"email": secret}})
	require.NoError(t, err)

	transport.response = createMockResponse(200, `{"hits":{"hits":[]}}`)
	_, err = client.Search(t.Context(), []string{"users"}, map[string]any{"query": map[string]any{"match": map[string]any{"email": secret}}})
	require.NoError(t, err)

	require.Len(t, tracer.spans, 4)

	for _, span := range tracer.spans {
		for _, attr := range span.attrs {
			require.NotContains(t, attr, secret)
		}
	}

}
