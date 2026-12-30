package ai

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

var errCall = errors.New("call failed")

type capturedMetric struct {
	name   string
	value  float64
	labels []string
}

type fakeMetrics struct {
	counters   []capturedMetric
	histograms []capturedMetric
}

func (f *fakeMetrics) IncrementCounter(_ context.Context, name string, labels ...string) {
	f.counters = append(f.counters, capturedMetric{name: name, labels: labels})
}

func (f *fakeMetrics) RecordHistogram(_ context.Context, name string, value float64, labels ...string) {
	f.histograms = append(f.histograms, capturedMetric{name: name, value: value, labels: labels})
}

type fakeLogger struct {
	debug []any
	errs  []any
}

func (f *fakeLogger) Debug(args ...any) { f.debug = append(f.debug, args...) }
func (f *fakeLogger) Error(args ...any) { f.errs = append(f.errs, args...) }

func testDeps() (Deps, *fakeMetrics, *fakeLogger, *tracetest.SpanRecorder) {
	m := &fakeMetrics{}
	l := &fakeLogger{}
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))

	return Deps{Metrics: m, Logger: l, Tracer: tp.Tracer("test")}, m, l, sr
}

// traceIDFrom finds the trace ID GoFr's logger lifts to a top-level trace_id field: a map arg
// carrying the "__trace_id__" marker.
func traceIDFrom(args []any) (string, bool) {
	for _, a := range args {
		if m, ok := a.(map[string]any); ok {
			if tid, ok := m["__trace_id__"].(string); ok {
				return tid, true
			}
		}
	}

	return "", false
}

func labelValue(labels []string, key string) string {
	for i := 0; i+1 < len(labels); i += 2 {
		if labels[i] == key {
			return labels[i+1]
		}
	}

	return ""
}

func TestInstrument_Success(t *testing.T) {
	deps, m, l, sr := testDeps()
	info := &CallInfo{Deps: deps, Provider: "groq", Model: "llama-3.3-70b", Op: "chat"}

	resp, err := Instrument(t.Context(), info, func(context.Context) (*Response, error) {
		return &Response{Content: "hi", Usage: Usage{PromptTokens: 12, CompletionTokens: 7}}, nil
	})

	require.NoError(t, err)
	assert.Equal(t, "hi", resp.Content)

	require.Len(t, m.counters, 1)
	assert.Equal(t, metricRequestCount, m.counters[0].name)
	assert.Equal(t, statusSuccess, labelValue(m.counters[0].labels, "status"))

	require.Len(t, m.histograms, 2)
	assert.InDelta(t, 12, m.histograms[0].value, 0)
	assert.InDelta(t, 7, m.histograms[1].value, 0)
	assert.Equal(t, statusSuccess, labelValue(m.histograms[0].labels, "status"))

	assert.NotEmpty(t, l.debug)
	assert.Empty(t, l.errs)

	spans := sr.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, "llm.chat", spans[0].Name())
}

// A failed call that still reported usage records its tokens under status="error", so
// failed-but-billed spend (e.g. a 200-with-error-object or a stream that fails mid-drain) is not
// invisible. recordTokens still skips zeros, so an error reporting nothing adds no series.
func TestInstrument_RecordsTokensOnError(t *testing.T) {
	deps, m, _, _ := testDeps()
	info := &CallInfo{Deps: deps, Provider: "groq", Model: "m", Op: "generate"}

	_, err := Instrument(t.Context(), info, func(context.Context) (*Response, error) {
		return &Response{Usage: Usage{PromptTokens: 9}}, errCall
	})
	require.ErrorIs(t, err, errCall)

	require.Len(t, m.histograms, 1, "the reported prompt tokens are recorded even though the call failed")
	assert.Equal(t, metricTokensPerRequest, m.histograms[0].name)
	assert.InDelta(t, 9, m.histograms[0].value, 0)
	assert.Equal(t, tokenTypePrompt, labelValue(m.histograms[0].labels, "token_type"))
	assert.Equal(t, statusError, labelValue(m.histograms[0].labels, "status"))
}

// On error the instrumented call returns no response to the handler, even when the provider reported
// usage: that usage is recorded to metrics, but must not leak into the caller's HTTP body (which GoFr
// would otherwise serve as 206 Partial Content beside the error).
func TestInstrument_ReturnsNilResponseOnError(t *testing.T) {
	deps, m, _, _ := testDeps()
	info := &CallInfo{Deps: deps, Provider: "groq", Model: "m", Op: "generate"}

	resp, err := Instrument(t.Context(), info, func(context.Context) (*Response, error) {
		return &Response{Usage: Usage{PromptTokens: 9}}, errCall
	})
	require.ErrorIs(t, err, errCall)
	assert.Nil(t, resp, "no response leaks to the handler on error")
	require.Len(t, m.histograms, 1, "but the billed usage is still recorded to metrics")
}

// An error that reported no usage records no token series.
func TestInstrument_ErrorWithoutUsageRecordsNoTokens(t *testing.T) {
	deps, m, _, _ := testDeps()
	info := &CallInfo{Deps: deps, Provider: "groq", Model: "m", Op: "chat"}

	_, err := Instrument(t.Context(), info, func(context.Context) (*Response, error) {
		return nil, errCall
	})
	require.ErrorIs(t, err, errCall)
	assert.Empty(t, m.histograms)
}

// The LLM log line carries the trace ID of its call span, so it can be joined to the request,
// handler and trace it belongs to — like every other GoFr log path.
func TestInstrument_LogCarriesTraceID(t *testing.T) {
	deps, _, l, sr := testDeps()
	info := &CallInfo{Deps: deps, Provider: "groq", Model: "llama-3.3-70b", Op: "chat"}

	_, err := Instrument(t.Context(), info, func(context.Context) (*Response, error) {
		return &Response{Content: "hi"}, nil
	})
	require.NoError(t, err)

	spans := sr.Ended()
	require.Len(t, spans, 1)

	_, ok := l.debug[0].(Log)
	require.True(t, ok)
	tid, ok := traceIDFrom(l.debug)
	require.True(t, ok, "a __trace_id__ marker must be emitted so GoFr lifts it to a top-level trace_id")
	assert.Equal(t, spans[0].SpanContext().TraceID().String(), tid,
		"the log must carry its call span's trace ID under GoFr's trace marker")
}

// With no tracer configured, the span context is invalid, so no trace marker is emitted rather than
// an all-zero trace ID.
func TestInstrument_LogTraceIDOmittedWithoutTracer(t *testing.T) {
	l := &fakeLogger{}
	info := &CallInfo{Deps: Deps{Logger: l}, Provider: "groq", Model: "m", Op: "chat"}

	_, err := Instrument(t.Context(), info, func(context.Context) (*Response, error) {
		return &Response{}, nil
	})
	require.NoError(t, err)

	require.Len(t, l.debug, 1, "only the log entry, no trace marker")
	_, ok := l.debug[0].(Log)
	require.True(t, ok)

	_, hasTID := traceIDFrom(l.debug)
	assert.False(t, hasTID, "no __trace_id__ marker without a valid span")
}

// Cached and reasoning tokens are recorded as their own token_type series, in addition to prompt
// and completion, and surfaced on the span.
func TestInstrument_RecordsCachedAndReasoningTokens(t *testing.T) {
	deps, m, l, sr := testDeps()
	info := &CallInfo{Deps: deps, Provider: "deepseek", Model: "deepseek-chat", Op: "chat"}

	_, err := Instrument(t.Context(), info, func(context.Context) (*Response, error) {
		return &Response{Usage: Usage{
			PromptTokens: 2000, CompletionTokens: 300, TotalTokens: 2306,
			CachedTokens: 1920, ReasoningTokens: 128,
		}}, nil
	})
	require.NoError(t, err)

	byType := map[string]float64{}

	for _, h := range m.histograms {
		assert.Equal(t, metricTokensPerRequest, h.name)
		byType[labelValue(h.labels, "token_type")] = h.value
	}

	assert.InDelta(t, 2000, byType[tokenTypePrompt], 0)
	assert.InDelta(t, 300, byType[tokenTypeCompletion], 0)
	assert.InDelta(t, 1920, byType[tokenTypeCached], 0)
	assert.InDelta(t, 128, byType[tokenTypeReasoning], 0)

	assert.NotEmpty(t, l.debug)

	spans := sr.Ended()
	require.Len(t, spans, 1)

	attrs := map[string]int64{}
	for _, kv := range spans[0].Attributes() {
		attrs[string(kv.Key)] = kv.Value.AsInt64()
	}

	assert.Equal(t, int64(1920), attrs["llm.tokens.cached"])
	assert.Equal(t, int64(128), attrs["llm.tokens.reasoning"])
	assert.Equal(t, int64(2306), attrs["llm.tokens.total"])
}

// Token types the provider did not report produce no histogram sample (no zero-valued noise).
func TestInstrument_OmitsAbsentTokenTypes(t *testing.T) {
	deps, m, _, _ := testDeps()
	info := &CallInfo{Deps: deps, Provider: "groq", Model: "llama", Op: "chat"}

	_, err := Instrument(t.Context(), info, func(context.Context) (*Response, error) {
		return &Response{Usage: Usage{PromptTokens: 10, CompletionTokens: 5}}, nil
	})
	require.NoError(t, err)

	for _, h := range m.histograms {
		tt := labelValue(h.labels, "token_type")
		assert.NotEqual(t, tokenTypeCached, tt, "no cached sample when unreported")
		assert.NotEqual(t, tokenTypeReasoning, tt, "no reasoning sample when unreported")
	}

	assert.Len(t, m.histograms, 2)
}

func TestInstrument_Error(t *testing.T) {
	deps, m, l, sr := testDeps()
	info := &CallInfo{Deps: deps, Provider: "groq", Model: "llama", Op: "chat"}

	_, err := Instrument(t.Context(), info, func(context.Context) (*Response, error) {
		return nil, errCall
	})

	require.ErrorIs(t, err, errCall)

	require.Len(t, m.counters, 1)
	assert.Equal(t, statusError, labelValue(m.counters[0].labels, "status"))

	assert.Empty(t, m.histograms, "no token histogram when the call fails")
	assert.NotEmpty(t, l.errs)

	spans := sr.Ended()
	require.Len(t, spans, 1)
	assert.NotEmpty(t, spans[0].Events(), "error is recorded on the span")
}

// The context handed to fn must carry the llm span, so the provider's own spans nest under it.
func TestInstrument_ContextCarriesSpan(t *testing.T) {
	deps, _, _, sr := testDeps()

	var fnSpanID trace.SpanID

	_, err := Instrument(t.Context(), &CallInfo{Deps: deps, Op: "chat"}, func(ctx context.Context) (*Response, error) {
		fnSpanID = trace.SpanContextFromContext(ctx).SpanID()
		return &Response{}, nil
	})

	require.NoError(t, err)

	spans := sr.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, spans[0].SpanContext().SpanID(), fnSpanID, "fn must run inside the llm span")
}

func TestInstrument_CancelledContextPassedToCall(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	var seen error

	_, _ = Instrument(ctx, &CallInfo{Op: "chat"}, func(ctx context.Context) (*Response, error) {
		seen = ctx.Err()
		return &Response{}, nil
	})

	require.ErrorIs(t, seen, context.Canceled)
}

// Refusal is model output, so like Content it must not reach logs or spans.
func TestInstrument_RefusalNotRecorded(t *testing.T) {
	const refusal = "refusal-text-must-not-leak"

	deps, _, l, sr := testDeps()
	info := &CallInfo{Deps: deps, Provider: "openai", Model: "m", Op: "chat"}

	resp, err := Instrument(t.Context(), info, func(context.Context) (*Response, error) {
		return &Response{Refusal: refusal, FinishReason: "stop"}, nil
	})
	require.NoError(t, err)
	assert.Equal(t, refusal, resp.Refusal)

	require.NotEmpty(t, l.debug)
	assert.NotContains(t, fmt.Sprintf("%+v", l.debug), refusal)

	spans := sr.Ended()
	require.Len(t, spans, 1)
	require.NotEmpty(t, spans[0].Attributes())

	for _, attr := range spans[0].Attributes() {
		assert.NotContains(t, attr.Value.String(), refusal)
	}
}

func TestInstrument_NilDepsNoPanic(t *testing.T) {
	assert.NotPanics(t, func() {
		_, _ = Instrument(t.Context(), &CallInfo{Op: "chat"}, func(context.Context) (*Response, error) {
			return &Response{Usage: Usage{PromptTokens: 3}}, nil
		})
	})
}

func TestStartCall_Finish(t *testing.T) {
	deps, m, _, sr := testDeps()
	rec := StartCall(t.Context(), &CallInfo{Deps: deps, Provider: "groq", Model: "llama", Op: "stream"})

	require.NotNil(t, rec.Context())
	rec.Finish(Usage{PromptTokens: 4, CompletionTokens: 9}, nil)

	require.Len(t, m.counters, 1)
	require.Len(t, m.histograms, 2)
	assert.Len(t, sr.Ended(), 1)
}

func TestStartCall_FinishError(t *testing.T) {
	deps, m, _, sr := testDeps()
	rec := StartCall(t.Context(), &CallInfo{Deps: deps, Provider: "groq", Model: "llama", Op: "stream"})

	rec.Finish(Usage{PromptTokens: 4}, errCall)

	require.Len(t, m.counters, 1)
	assert.Equal(t, statusError, labelValue(m.counters[0].labels, "status"))

	// A stream that fails mid-drain still consumed billable tokens, so the usage it reported is
	// recorded under status="error" rather than dropped.
	require.Len(t, m.histograms, 1)
	assert.InDelta(t, 4, m.histograms[0].value, 0)
	assert.Equal(t, tokenTypePrompt, labelValue(m.histograms[0].labels, "token_type"))
	assert.Equal(t, statusError, labelValue(m.histograms[0].labels, "status"))

	spans := sr.Ended()
	require.Len(t, spans, 1)
	assert.NotEmpty(t, spans[0].Events(), "error recorded on the span")
}

func TestRegisterMetrics(t *testing.T) {
	r := &fakeRegistrar{}
	RegisterMetrics(r)

	assert.Contains(t, r.counters, metricRequestCount)
	assert.Contains(t, r.histograms, metricTokensPerRequest)
}

type fakeRegistrar struct {
	counters   []string
	histograms []string
}

func (f *fakeRegistrar) NewCounter(name, _ string) { f.counters = append(f.counters, name) }
func (f *fakeRegistrar) NewHistogram(name, _ string, _ ...float64) {
	f.histograms = append(f.histograms, name)
}
