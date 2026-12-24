package opentsdb

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/mock/gomock"
)

func TestClean(t *testing.T) {
	query := "  select   *\n from\tmetrics  "

	tests := []struct {
		desc  string
		query *string
		exp   string
	}{
		{desc: "nil query", query: nil, exp: ""},
		{desc: "collapses whitespace", query: &query, exp: "select * from metrics"},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			assert.Equal(t, tc.exp, clean(tc.query))
		})
	}
}

func TestQueryLog_PrettyPrint(t *testing.T) {
	status := statusSuccess
	message := "query   done"

	tests := []struct {
		desc        string
		log         QueryLog
		expContains []string
	}{
		{
			desc:        "with status and message",
			log:         QueryLog{Operation: "Query", Duration: 42, Status: &status, Message: &message},
			expContains: []string{"Query", "OPENTSDB", "42", statusSuccess, "query done"},
		},
		{
			desc:        "without status and message",
			log:         QueryLog{Operation: "HealthCheck", Duration: 7},
			expContains: []string{"HealthCheck", "OPENTSDB", "7"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			var buf bytes.Buffer

			tc.log.PrettyPrint(&buf)

			for _, s := range tc.expContains {
				assert.Contains(t, buf.String(), s)
			}
		})
	}
}

func TestAddTracer_NilTracerReturnsNilSpan(t *testing.T) {
	var tracer trace.Tracer

	ctx, span := addTracer(t.Context(), tracer, "Query", "QueryResponse")

	assert.Nil(t, span)
	assert.Equal(t, t.Context(), ctx)
}

// recSpan is a span that records the status and errors set on it and carries a fixed span context.
type recSpan struct {
	noop.Span

	sc     trace.SpanContext
	parent trace.SpanContext
	code   codes.Code
	errs   []error
	ended  bool
}

func (s *recSpan) SpanContext() trace.SpanContext { return s.sc }

// RecordError and SetStatus do nothing on an ended span, as in the OpenTelemetry SDK.
func (s *recSpan) RecordError(err error, _ ...trace.EventOption) {
	if !s.ended {
		s.errs = append(s.errs, err)
	}
}

func (s *recSpan) SetStatus(code codes.Code, _ string) {
	if !s.ended {
		s.code = code
	}
}

func (s *recSpan) End(...trace.SpanEndOption) { s.ended = true }

// recTracer hands out one recSpan per Start and puts it in the returned context.
type recTracer struct {
	noop.Tracer

	spans []*recSpan
	next  byte
}

func (r *recTracer) Start(ctx context.Context, _ string, _ ...trace.SpanStartOption) (context.Context, trace.Span) {
	r.next++

	sp := &recSpan{parent: trace.SpanContextFromContext(ctx), sc: trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{1},
		SpanID:     trace.SpanID{r.next},
		TraceFlags: trace.FlagsSampled,
	})}

	r.spans = append(r.spans, sp)

	return trace.ContextWithSpan(ctx, sp), sp
}

func TestOpenTSDB_FailedCallMarksSpanError(t *testing.T) {
	tests := []struct {
		desc    string
		call    func(t *testing.T, c *Client, mockHTTP *MockhttpClient) error
		wantErr error
	}{
		{
			desc: "QueryDataPoints request failure",
			call: func(t *testing.T, c *Client, mockHTTP *MockhttpClient) error {
				t.Helper()

				mockHTTP.EXPECT().Do(gomock.Any()).Return(nil, errRequestFailed).Times(1)

				param := &QueryParam{Start: 1700000000, Queries: []SubQuery{{Aggregator: "sum", Metric: "cpu"}}}

				return c.QueryDataPoints(t.Context(), param, &QueryResponse{})
			},
			wantErr: errRequestFailed,
		},
		{
			desc: "HealthCheck dial failure",
			call: func(t *testing.T, c *Client, _ *MockhttpClient) error {
				t.Helper()

				orig := dialContext

				t.Cleanup(func() { dialContext = orig })

				dialContext = func(context.Context, string, string) (net.Conn, error) { return nil, errConnection }

				_, err := c.HealthCheck(t.Context())

				return err
			},
			wantErr: errConnection,
		},
		{
			desc: "PostAnnotation request failure",
			call: func(t *testing.T, c *Client, mockHTTP *MockhttpClient) error {
				t.Helper()

				mockHTTP.EXPECT().Do(gomock.Any()).Return(nil, errRequestFailed).Times(1)

				return c.PostAnnotation(t.Context(), &Annotation{StartTime: 1700000000, Description: "d"}, &AnnotationResponse{})
			},
			wantErr: errRequestFailed,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			client, mockHTTP := setOpenTSDBTest(t)
			rec := &recTracer{}
			client.tracer = rec

			err := tc.call(t, client, mockHTTP)

			require.ErrorIs(t, err, tc.wantErr)
			require.NotEmpty(t, rec.spans)

			sp := rec.spans[0]
			assert.True(t, sp.ended)
			assert.Equal(t, codes.Error, sp.code)
			require.Len(t, sp.errs, 1)
			require.ErrorIs(t, sp.errs[0], tc.wantErr)
		})
	}
}

func TestOpenTSDB_ConnectSpan(t *testing.T) {
	tests := []struct {
		desc     string
		status   int
		wantCode codes.Code
		wantErrs int
	}{
		{desc: "server answers", status: http.StatusOK, wantCode: codes.Unset, wantErrs: 0},
		{desc: "server fails", status: http.StatusInternalServerError, wantCode: codes.Error, wantErrs: 1},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"version":"2.4.0"}`)
			}))
			defer server.Close()

			logger := NewMockLogger(gomock.NewController(t))
			logger.EXPECT().Debug(gomock.Any()).AnyTimes()
			logger.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()
			logger.EXPECT().Logf(gomock.Any(), gomock.Any()).AnyTimes()
			logger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()

			rec := &recTracer{}

			client := New(Config{Host: server.Listener.Addr().String()})
			client.UseLogger(logger)
			client.UseTracer(rec)
			client.Connect()

			require.Len(t, rec.spans, 2, "Connect and Version")

			sp := rec.spans[0]
			assert.True(t, sp.ended)
			assert.Equal(t, tc.wantCode, sp.code)
			assert.Len(t, sp.errs, tc.wantErrs)
			assert.Equal(t, sp.sc, rec.spans[1].parent, "Version is a child of Connect")
		})
	}
}

func TestOpenTSDB_SuccessLeavesSpanStatusUnset(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)
	rec := &recTracer{}
	client.tracer = rec

	mockHTTP.EXPECT().Do(gomock.Any()).Return(&http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(`["sum"]`)),
	}, nil).Times(1)

	require.NoError(t, client.GetAggregators(t.Context(), &AggregatorsResponse{}))

	require.Len(t, rec.spans, 1)
	assert.Equal(t, codes.Unset, rec.spans[0].code)
	assert.Empty(t, rec.spans[0].errs)
}

func TestOpenTSDB_HTTPRequestCarriesOperationSpan(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)
	rec := &recTracer{}
	client.tracer = rec

	var got trace.SpanContext

	mockHTTP.EXPECT().Do(gomock.Any()).DoAndReturn(func(req *http.Request) (*http.Response, error) {
		got = trace.SpanContextFromContext(req.Context())

		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`["sum"]`))}, nil
	}).Times(1)

	require.NoError(t, client.GetAggregators(t.Context(), &AggregatorsResponse{}))

	require.Len(t, rec.spans, 1)
	assert.True(t, got.IsValid(), "the HTTP request must carry the operation span")
	assert.Equal(t, rec.spans[0].sc, got)
}
