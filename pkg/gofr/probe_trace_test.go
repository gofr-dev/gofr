package gofr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
