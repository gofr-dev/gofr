package sql

import (
	"context"
	"testing"
	"time"

	"github.com/XSAM/otelsql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"gofr.dev/pkg/gofr/internal/untraced"
	"gofr.dev/pkg/gofr/logging"
)

// skipMarked records every trace except one that starts in a context marked with untraced.Skip.
type skipMarked struct{ sdktrace.Sampler }

//nolint:gocritic // the SDK's Sampler interface passes SamplingParameters by value.
func (s skipMarked) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	if untraced.Skipped(p.ParentContext) {
		return sdktrace.SamplingResult{Decision: sdktrace.Drop}
	}

	return s.Sampler.ShouldSample(p)
}

const (
	waitForMonitor   = time.Second
	tickForMonitor   = 5 * time.Millisecond
	settleForMonitor = 100 * time.Millisecond
)

func TestConnectionMonitorStartsNoTrace(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	previous := otel.GetTracerProvider()

	otel.SetTracerProvider(sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.ParentBased(skipMarked{sdktrace.AlwaysSample()})),
		sdktrace.WithSpanProcessor(recorder)))
	t.Cleanup(func() { otel.SetTracerProvider(previous) })

	db, err := otelsql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	require.NoError(t, db.PingContext(t.Context()))
	recorder.Reset()

	// Stopped before it starts its wait, the monitor runs exactly one round.
	database := &DB{DB: db, logger: logging.NewMockLogger(logging.ERROR), stopSignal: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		retryConnection(ctx, database)
	}()

	require.Eventually(t, func() bool { return db.Stats().InUse == 0 }, waitForMonitor, tickForMonitor)
	time.Sleep(settleForMonitor)
	cancel()
	close(database.stopSignal)
	<-done

	assert.Empty(t, recorder.Ended())
}
