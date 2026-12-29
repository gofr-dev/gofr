package elasticsearch

import (
	"context"
	"fmt"
	"testing"

	"github.com/elastic/go-elasticsearch/v8"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/embedded"
	"go.opentelemetry.io/otel/trace/noop"
)

type payloadLogger struct {
	lines []string
}

func (l *payloadLogger) Debug(args ...any)                 { l.lines = append(l.lines, fmt.Sprint(args...)) }
func (l *payloadLogger) Debugf(pattern string, args ...any) { l.lines = append(l.lines, fmt.Sprintf(pattern, args...)) }
func (l *payloadLogger) Log(args ...any)                   { l.lines = append(l.lines, fmt.Sprint(args...)) }
func (l *payloadLogger) Logf(pattern string, args ...any)   { l.lines = append(l.lines, fmt.Sprintf(pattern, args...)) }
func (l *payloadLogger) Error(args ...any)                 { l.lines = append(l.lines, fmt.Sprint(args...)) }
func (l *payloadLogger) Errorf(pattern string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(pattern, args...))
}

type payloadMetrics struct{}

func (payloadMetrics) NewHistogram(string, string, ...float64)                     {}
func (payloadMetrics) RecordHistogram(context.Context, string, float64, ...string) {}

type payloadTracer struct {
	embedded.Tracer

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
		s.attrs = append(s.attrs, a.Key+"="+a.Value.Emit())
	}
}

func (s *payloadSpan) End(...trace.SpanEndOption) {}

// Document bodies, update payloads, bulk operations and search queries must
// not reach span attributes or debug logs.
func TestClient_PayloadNotInSpanOrLog(t *testing.T) {
	transport := &mockTransport{}

	es, err := elasticsearch.NewClient(elasticsearch.Config{
		Transport:               transport,
		DiscoverNodesOnStart:    false,
		EnableMetrics:           false,
		EnableCompatibilityMode: true,
	})
	require.NoError(t, err)

	logger := &payloadLogger{}
	tracer := &payloadTracer{}

	client := New(Config{})
	client.client = es
	client.UseLogger(logger)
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

	for _, line := range logger.lines {
		require.NotContains(t, line, secret)
	}
}
