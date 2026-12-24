package exporters

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/datasource"
	"gofr.dev/pkg/gofr/datasource/redis"
	"gofr.dev/pkg/gofr/datasource/sql"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/service"
)

type noMetrics struct{}

func (noMetrics) RecordHistogram(context.Context, string, float64, ...string)    {}
func (noMetrics) IncrementCounter(context.Context, string, ...string)            {}
func (noMetrics) DeltaUpDownCounter(context.Context, string, float64, ...string) {}
func (noMetrics) SetGauge(string, float64, ...string)                            {}
func (noMetrics) NewCounter(string, string)                                      {}
func (noMetrics) NewGauge(string, string)                                        {}

// recordSpans makes the app's sampler the global one and returns what it records.
func recordSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()

	recorder := tracetest.NewSpanRecorder()
	previous := otel.GetTracerProvider()

	otel.SetTracerProvider(sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.ParentBased(rootSampler(1))),
		sdktrace.WithSpanProcessor(recorder)))
	t.Cleanup(func() { otel.SetTracerProvider(previous) })

	return recorder
}

func spanNames(recorder *tracetest.SpanRecorder) []string {
	ended := recorder.Ended()
	names := make([]string, 0, len(ended))

	for _, span := range ended {
		names = append(names, span.Name())
	}

	return names
}

func TestRedisHealthCheckStartsNoTrace(t *testing.T) {
	recorder := recordSpans(t)

	server := miniredis.RunT(t)
	client := redis.NewClient(config.NewMockConfig(map[string]string{
		"REDIS_HOST": server.Host(), "REDIS_PORT": server.Port(),
	}), logging.NewMockLogger(logging.ERROR), noMetrics{})

	t.Cleanup(func() { _ = client.Close() })

	require.NoError(t, client.Set(t.Context(), "key", "value", 0).Err())
	require.NotEmpty(t, spanNames(recorder), "the app's own commands must still be traced")
	recorder.Reset()

	client.HealthCheck()

	assert.Empty(t, spanNames(recorder))
}

func TestSQLHealthCheckStartsNoTrace(t *testing.T) {
	recorder := recordSpans(t)

	db := sql.NewSQL(config.NewMockConfig(map[string]string{
		"DB_DIALECT": "sqlite", "DB_NAME": filepath.Join(t.TempDir(), "health.db"),
	}), logging.NewMockLogger(logging.ERROR), noMetrics{})
	require.NotNil(t, db)
	t.Cleanup(func() { _ = db.Close() })

	recorder.Reset()

	// The second check takes the connection out of the pool again, which resets its session.
	for range 2 {
		require.Equal(t, datasource.StatusUp, db.HealthCheck().Status)
	}

	assert.Empty(t, spanNames(recorder))
}

func TestCircuitRecoveryProbeStartsNoTrace(t *testing.T) {
	recorder := recordSpans(t)

	var probes atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/alive" {
			probes.Add(1)
		}

		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)

	svc := service.NewHTTPService(server.URL, logging.NewMockLogger(logging.ERROR), noMetrics{},
		&service.CircuitBreakerConfig{Threshold: 1, Interval: 20 * time.Millisecond})

	// Open the circuit with real calls, which are traced.
	for range 3 {
		resp, err := svc.Get(t.Context(), "items", nil)
		if err == nil {
			require.NoError(t, resp.Body.Close())
		}
	}

	require.NotEmpty(t, spanNames(recorder), "the app's own calls must still be traced")

	// Probes now run in the background for as long as the circuit stays open.
	seen := probes.Load()

	require.Eventually(t, func() bool { return probes.Load() > seen }, time.Second, 5*time.Millisecond)
	recorder.Reset()

	seen = probes.Load()

	require.Eventually(t, func() bool { return probes.Load() > seen+2 }, time.Second, 5*time.Millisecond)

	assert.Empty(t, spanNames(recorder))
}

func TestRedisPubSubHealthStartsNoTrace(t *testing.T) {
	recorder := recordSpans(t)

	server := miniredis.RunT(t)
	client := redis.NewPubSub(config.NewMockConfig(map[string]string{
		"REDIS_HOST": server.Host(), "REDIS_PORT": server.Port(), "PUBSUB_BACKEND": "REDIS",
	}), logging.NewMockLogger(logging.ERROR), noMetrics{})
	require.NotNil(t, client)

	ps, ok := client.(*redis.PubSub)
	require.True(t, ok)
	t.Cleanup(func() { _ = ps.Close() })

	recorder.Reset()

	require.Equal(t, datasource.StatusUp, ps.Health().Status)

	assert.Empty(t, spanNames(recorder))
}

// Publish pings Redis first, as the connection monitor does. The ping must not start a trace of
// its own, while the publish itself is still traced.
func TestRedisPubSubConnectionCheckStartsNoTrace(t *testing.T) {
	recorder := recordSpans(t)

	server := miniredis.RunT(t)
	client := redis.NewPubSub(config.NewMockConfig(map[string]string{
		"REDIS_HOST": server.Host(), "REDIS_PORT": server.Port(), "PUBSUB_BACKEND": "REDIS",
	}), logging.NewMockLogger(logging.ERROR), noMetrics{})
	require.NotNil(t, client)

	ps, ok := client.(*redis.PubSub)
	require.True(t, ok)
	t.Cleanup(func() { _ = ps.Close() })

	recorder.Reset()

	require.NoError(t, ps.Publish(t.Context(), "topic", []byte("message")))

	require.NotEmpty(t, spanNames(recorder))
	assert.NotContains(t, spanNames(recorder), "ping")
}
