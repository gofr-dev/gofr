package exporters

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/datasource"
	"gofr.dev/pkg/gofr/datasource/redis"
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

func TestRedisHealthReconnect(t *testing.T) {
	recorder := recordSpans(t)
	server := miniredis.RunT(t)
	client := redis.NewClient(config.NewMockConfig(map[string]string{
		"REDIS_HOST": server.Host(), "REDIS_PORT": server.Port(),
	}), logging.NewMockLogger(logging.ERROR), noMetrics{})

	t.Cleanup(func() { _ = client.Close() })

	// A warm pool doesn't exercise the background dialer.
	server.Close()
	require.NoError(t, server.Restart())
	recorder.Reset()

	require.Equal(t, datasource.StatusUp, client.HealthCheck().Status)
	assert.Empty(t, spanNames(recorder))

	require.NoError(t, client.Ping(t.Context()).Err())
	require.NoError(t, client.Info(t.Context(), "Stats").Err())
	assert.Equal(t, []string{"ping", "info"}, spanNames(recorder))

	server.Close()
	recorder.Reset()

	require.Error(t, client.Get(t.Context(), "key").Err())
	require.Equal(t, []string{"get"}, spanNames(recorder))
	assert.Equal(t, codes.Error, recorder.Ended()[0].Status().Code)
}

type tracedBackend struct {
	container.Mongo
	err error
}

func (d *tracedBackend) HealthCheck(ctx context.Context) (any, error) {
	_, span := otel.Tracer("test-backend").Start(ctx, "backend.check")
	span.End()

	return nil, d.err
}

func TestHealthRoundFollowsCaller(t *testing.T) {
	recorder := recordSpans(t)
	db := &tracedBackend{}
	c := &container.Container{Mongo: db}

	c.Health(t.Context())
	assert.Empty(t, spanNames(recorder))

	ctx, parent := otel.Tracer("test").Start(t.Context(), "application")
	c.Health(ctx)
	parent.End()

	require.Equal(t, []string{"backend.check", "application"}, spanNames(recorder))
	assert.Equal(t, parent.SpanContext().SpanID(), recorder.Ended()[0].Parent().SpanID())
	recorder.Reset()

	db.err = context.DeadlineExceeded

	c.Health(t.Context())
	require.Equal(t, []string{"gofr.health"}, spanNames(recorder))
	assert.Equal(t, codes.Error, recorder.Ended()[0].Status().Code)
}

func TestCircuitRecoveryProbeRecordsOnlyFailures(t *testing.T) {
	recorder := recordSpans(t)

	var probes atomic.Int32

	var recovered atomic.Bool

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/alive" {
			probes.Add(1)

			if recovered.Load() {
				w.WriteHeader(http.StatusOK)
				return
			}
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

	spans := recorder.Ended()
	require.NotEmpty(t, spans)

	for _, span := range spans {
		assert.Equal(t, "http.circuit.recovery", span.Name())
		assert.Equal(t, codes.Error, span.Status().Code)
	}

	seen = probes.Load()

	recovered.Store(true)
	require.Eventually(t, func() bool { return probes.Load() > seen }, time.Second, 5*time.Millisecond)
	recorder.Reset()
	require.Never(t, func() bool { return len(recorder.Ended()) > 0 }, 80*time.Millisecond, 5*time.Millisecond)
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

	server.Close()
	recorder.Reset()

	require.Error(t, ps.Publish(t.Context(), "topic", []byte("message")))
	require.Equal(t, []string{"redis-publish"}, spanNames(recorder))
	assert.Equal(t, codes.Error, recorder.Ended()[0].Status().Code)
}
