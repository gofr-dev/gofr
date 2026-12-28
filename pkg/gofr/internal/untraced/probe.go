package untraced

import (
	"context"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"gofr.dev/pkg/gofr/version"
)

// HealthRoute identifies the public GoFr probes. An application's own /health
// route must keep its normal tracing policy.
func HealthRoute(route string) bool {
	return route == "/.well-known/alive" || route == "/.well-known/health"
}

type probeKey struct{}

// TrackProbe lets the handler signal a degraded result even when the HTTP
// response succeeds. The response body may contain private dependency details.
func TrackProbe(ctx context.Context, route string) (context.Context, *atomic.Bool) {
	// Liveness has no dependency verdict. Its HTTP status is sufficient.
	if route == "/.well-known/alive" {
		return ctx, nil
	}

	degraded := new(atomic.Bool)

	return context.WithValue(ctx, probeKey{}, degraded), degraded
}

// Degraded reports the aggregate verdict without copying the response or error.
func Degraded(ctx context.Context) {
	if flag, ok := ctx.Value(probeKey{}).(*atomic.Bool); ok {
		flag.Store(true)

		// For a sampled caller the handler runs inside the router's SERVER
		// span. HTTP 200 alone would leave that span looking successful.
		if span := trace.SpanFromContext(ctx); span.IsRecording() {
			MarkFailure(span, true)
		}
	}
}

// MarkFailure records the aggregate verdict without exposing dependency details.
func MarkFailure(span trace.Span, degraded bool) {
	verdict := "DOWN"
	if degraded {
		verdict = "DEGRADED"
	}

	span.SetAttributes(attribute.String("gofr.health.status", verdict))
	span.SetStatus(codes.Error, verdict)
}

// CheckFailed records the duration of an independent background check. Use a
// fixed operation name and leave raw connection strings and errors out.
func CheckFailed(name string, start time.Time) {
	_, span := otel.Tracer("gofr-"+version.Framework).Start(context.Background(), name, trace.WithTimestamp(start))
	span.SetStatus(codes.Error, "DOWN")
	span.End()
}
