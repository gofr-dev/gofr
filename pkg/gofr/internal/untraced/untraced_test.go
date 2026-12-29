package untraced

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const (
	sampledParent   = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	unsampledParent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00"
)

func w3c() propagation.TextMapPropagator {
	return propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{})
}

func install(t *testing.T, p propagation.TextMapPropagator) {
	t.Helper()

	prev := otel.GetTextMapPropagator()

	t.Cleanup(func() { otel.SetTextMapPropagator(prev) })
	otel.SetTextMapPropagator(p)
}

func newProvider(root sdktrace.Sampler) *sdktrace.TracerProvider {
	return sdktrace.NewTracerProvider(sdktrace.WithSampler(Sampler(root)))
}

// hop is one service: it reads the incoming headers, starts a span and returns the headers it sends.
func hop(ctx context.Context, tp trace.TracerProvider, in propagation.MapCarrier) propagation.MapCarrier {
	ctx = otel.GetTextMapPropagator().Extract(ctx, in)
	ctx, span := tp.Tracer("test").Start(ctx, "request")

	defer span.End()

	out := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, out)

	return out
}

func flags(h propagation.MapCarrier) string {
	return h["traceparent"][strings.LastIndex(h["traceparent"], "-")+1:]
}

func TestDecisionIsPassedOn(t *testing.T) {
	install(t, Propagator{w3c()})

	tests := []struct {
		desc      string
		root      sdktrace.Sampler
		in        propagation.MapCarrier
		wantFlags string
		wantState string
	}{
		{"root, sampled", sdktrace.AlwaysSample(), nil, "01", ""},
		{"root, not sampled", sdktrace.NeverSample(), nil, "00", ""},
		{"caller sampled", sdktrace.NeverSample(), propagation.MapCarrier{"traceparent": sampledParent}, "01", ""},
		{"caller did not sample", sdktrace.AlwaysSample(), propagation.MapCarrier{"traceparent": unsampledParent}, "00", ""},
		{"trace state of the caller is kept", sdktrace.NeverSample(),
			propagation.MapCarrier{"traceparent": sampledParent, "tracestate": "a=1,b=2"}, "01", "a=1,b=2"},
		{"a note from outside is not trusted", sdktrace.AlwaysSample(),
			propagation.MapCarrier{"traceparent": unsampledParent, "tracestate": "gofr=sampled,b=2"}, "00", "b=2"},
	}

	for i, tc := range tests {
		tp := newProvider(tc.root)

		// Two untraced services in a row must send what one sends.
		out := hop(t.Context(), tp, tc.in)
		next := hop(t.Context(), tp, out)

		for _, h := range []propagation.MapCarrier{out, next} {
			assert.Equal(t, tc.wantFlags, flags(h), "TEST[%d], Failed.\n%s", i, tc.desc)
			assert.Equal(t, tc.wantState, h["tracestate"], "TEST[%d], Failed.\n%s", i, tc.desc)
		}
	}
}

// A goroutine that outlives the request often keeps only the span context.
func TestDecisionSurvivesADetachedContext(t *testing.T) {
	install(t, Propagator{w3c()})

	tp := newProvider(sdktrace.AlwaysSample())
	_, span := tp.Tracer("test").Start(t.Context(), "request")

	member, err := baggage.NewMember("tenant", "acme")
	require.NoError(t, err)

	bag, err := baggage.New(member)
	require.NoError(t, err)

	ctx := baggage.ContextWithBaggage(context.Background(), bag)
	ctx = trace.ContextWithSpanContext(ctx, span.SpanContext())
	ctx, child := tp.Tracer("test").Start(ctx, "later")

	out := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, out)

	assert.Equal(t, "01", flags(out))
	assert.Equal(t, "tenant=acme", out["baggage"])
	assert.Equal(t, span.SpanContext().TraceID(), child.SpanContext().TraceID())
	assert.False(t, child.SpanContext().IsSampled(), "inside the app the span is what it is: not recorded")
}

// What the application installs itself must work as if this package were not there.
func TestApplicationsOwnSetup(t *testing.T) {
	t.Run("own propagator", func(t *testing.T) {
		install(t, w3c())

		out := hop(t.Context(), newProvider(sdktrace.AlwaysSample()), nil)

		assert.Equal(t, "00", flags(out))
		assert.NotContains(t, out, "tracestate", "the note must not leave the app")
	})

	t.Run("own provider", func(t *testing.T) {
		install(t, Propagator{w3c()})

		assert.Equal(t, "00", flags(hop(t.Context(), sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample())), nil)))
		assert.Equal(t, "01", flags(hop(t.Context(), sdktrace.NewTracerProvider(), nil)))
	})

	t.Run("no span", func(t *testing.T) {
		out := propagation.MapCarrier{}
		Propagator{w3c()}.Inject(t.Context(), out)

		assert.Empty(t, out)
	})
}
