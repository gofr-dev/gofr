package gofr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"gofr.dev/pkg/gofr/service"
	"gofr.dev/pkg/gofr/testutil"
	"gofr.dev/pkg/gofr/traces/exporters"
)

func TestProbeTrace(t *testing.T) {
	const parent = "00-0123456789abcdef0123456789abcdef-0123456789abcdef-"

	testutil.NewServerConfigs(t)

	oldProvider, oldPropagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()

	t.Cleanup(func() {
		otel.SetTracerProvider(oldProvider)
		otel.SetTextMapPropagator(oldPropagator)
	})

	out := tracetest.NewInMemoryExporter()

	exporters.Register("probe-test", func(context.Context, *exporters.Config, exporters.Logger) (sdktrace.SpanExporter, error) {
		return out, nil
	})
	t.Setenv("TRACE_EXPORTER", "probe-test")
	t.Setenv("TRACER_RATIO", "1")

	app := New()
	defer app.container.Close()
	defer func() { require.NoError(t, app.shutdownTraces(context.Background())) }()

	app.AddHTTPService("test-service", downstream(t, false))
	app.httpServerSetup()

	public := app.httpServer.router
	metrics := newMetricsMux(app.container, time.Minute)
	request := func(h http.Handler, path, flags string, status int) tracetest.SpanStubs {
		t.Helper()
		out.Reset()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
		if flags != "" {
			req.Header.Set("Traceparent", parent+flags)
		}

		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		require.Equal(t, status, w.Code)
		require.NoError(t, otel.GetTracerProvider().(*sdktrace.TracerProvider).ForceFlush(t.Context()))

		spans := out.GetSpans()
		if flags == "" && len(spans) == 1 && h == public {
			assert.Equal(t, w.Header().Get("X-Correlation-ID"), spans[0].SpanContext.TraceID().String())
		}

		return spans
	}

	assert.Empty(t, request(public, service.AlivePath, "", http.StatusOK))
	assertProbeFailure(t, request(public, service.HealthPath, "", http.StatusOK), "DEGRADED")
	assertProbeFailure(t, request(metrics, metricsHealthPath, "", http.StatusOK), "DEGRADED")
	assertProbeFailure(t, request(metrics, metricsHealthPath, "", http.StatusOK), "DEGRADED")

	app.AddReadinessCheck(check(nil))
	assertProbeFailure(t, request(public, service.HealthPath, "", http.StatusServiceUnavailable), statusDown)
	assert.Empty(t, request(public, service.HealthPath, "00", http.StatusServiceUnavailable))

	sampled := request(public, service.HealthPath, "01", http.StatusServiceUnavailable)
	require.NotEmpty(t, sampled)

	for i := range sampled {
		assert.Equal(t, parent[3:35], sampled[i].SpanContext.TraceID().String())
	}
}

func assertProbeFailure(t *testing.T, spans tracetest.SpanStubs, verdict string) {
	t.Helper()
	require.Len(t, spans, 1)
	assert.False(t, spans[0].Parent.IsValid())
	assert.Equal(t, trace.SpanKindServer, spans[0].SpanKind)
	assert.Equal(t, codes.Error, spans[0].Status.Code)
	assert.Equal(t, verdict, spans[0].Status.Description)
	assert.True(t, spans[0].EndTime.After(spans[0].StartTime))
}

type zipkinProbeSpan struct {
	TraceID string            `json:"traceId"`
	Kind    string            `json:"kind"`
	Name    string            `json:"name"`
	Tags    map[string]string `json:"tags"`
}

// Exercise the actual Zipkin exporter, including batching and serialization.
// A Redis outage without a readiness callback is a 200 with a degraded verdict.
func TestRedisOutageZipkin(t *testing.T) {
	var (
		mu    sync.Mutex
		spans []zipkinProbeSpan
	)

	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch []zipkinProbeSpan

		assert.Equal(t, "/api/v2/spans", r.URL.Path)
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&batch))

		mu.Lock()

		spans = append(spans, batch...)

		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer receiver.Close()

	// Redis is created before New installs GoFr's sampler. An existing
	// provider may record everything, including internal health commands.
	oldProvider, oldPropagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	defer otel.SetTracerProvider(oldProvider)
	defer otel.SetTextMapPropagator(oldPropagator)

	previous := tracetest.NewInMemoryExporter()

	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(previous))
	defer func() { require.NoError(t, tp.Shutdown(context.Background())) }()

	otel.SetTracerProvider(tp)

	redis := miniredis.RunT(t)
	testutil.NewServerConfigs(t)
	t.Setenv("METRICS_PORT", "0")
	t.Setenv("REDIS_HOST", redis.Host())
	t.Setenv("REDIS_PORT", redis.Port())
	t.Setenv("TRACE_EXPORTER", "zipkin")
	t.Setenv("TRACER_URL", receiver.URL+"/api/v2/spans")
	t.Setenv("TRACER_RATIO", "1")
	t.Setenv("HEALTH_CACHE_TTL", "0")

	app := New()
	defer app.container.Close()

	app.httpServerSetup()

	probe := func(parent, verdict string) string {
		t.Helper()

		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, service.HealthPath, http.NoBody)
		if parent != "" {
			r.Header.Set("Traceparent", parent)
		}

		w := httptest.NewRecorder()
		app.httpServer.router.ServeHTTP(w, r)
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, w.Body.String(), verdict)

		return w.Header().Get("X-Correlation-ID")
	}

	probe("", "UP")
	redis.Close()

	id := probe("", "DEGRADED")
	probe("00-11111111111111111111111111111111-0123456789abcdef-00", "DEGRADED")
	probe("00-22222222222222222222222222222222-0123456789abcdef-01", "DEGRADED")
	require.NoError(t, app.shutdownTraces(t.Context()))

	assert.Empty(t, previous.GetSpans(), "Redis health commands reached the earlier provider")

	mu.Lock()
	defer mu.Unlock()

	assertZipkinProbes(t, spans, id)
}

func assertZipkinProbes(t *testing.T, spans []zipkinProbeSpan, id string) {
	t.Helper()

	// The sampled caller receives the middleware and router spans.
	require.Len(t, spans, 3)

	servers := make(map[string]string)

	for _, s := range spans {
		if s.Kind == "SERVER" {
			servers[s.TraceID] = s.Name
			assert.Equal(t, "DEGRADED", s.Tags["gofr.health.status"])
			assert.Equal(t, "ERROR", s.Tags["otel.status_code"])
			assert.Equal(t, "200", s.Tags["http.response.status_code"])
		}
	}

	assert.Equal(t, map[string]string{
		id:                                 "get /.well-known/health",
		"22222222222222222222222222222222": "gofr-router",
	}, servers)
}
