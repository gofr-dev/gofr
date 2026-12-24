// Package untraced lets an app without a trace exporter pass on the sampling decision of a trace it
// does not record itself, so that a traced service behind it records its part.
//
// The SDK clears the sampled flag of every span it does not record, so such an app would send
// traceparent ...-00 even for a trace its own caller asked for. Sampler notes the decision in the
// trace state of the span, the one part of a span context a sampler can set, and Propagator turns it
// into the sampled flag when the context leaves the app. The note itself never leaves it.
//
// It is internal so none of this becomes public API.
package untraced

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// The trace state member that marks a trace the app would have sampled.
const (
	stateKey     = "gofr"
	stateSampled = "sampled"
)

//nolint:gochecknoglobals // immutable, the state of every trace that starts in the app.
var sampledState, _ = trace.TraceState{}.Insert(stateKey, stateSampled)

type sampler struct {
	root sdktrace.Sampler
}

// Sampler returns a sampler that records nothing, like sdktrace.NeverSample, and notes what
// sdktrace.ParentBased(root) would have decided.
func Sampler(root sdktrace.Sampler) sdktrace.Sampler { return sampler{root: root} }

func (sampler) Description() string { return "GoFrUntraced" }

//nolint:gocritic // the SDK's Sampler interface passes SamplingParameters by value.
func (s sampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	parent := trace.SpanContextFromContext(p.ParentContext)
	state := parent.TraceState()
	noted := state.Get(stateKey) != ""

	// A span below another one of this app: the decision is already in the state.
	if noted && !parent.IsRemote() {
		return sdktrace.SamplingResult{Decision: sdktrace.Drop, Tracestate: state}
	}

	sampled := parent.IsSampled()
	if !parent.TraceID().IsValid() {
		sampled = s.root.ShouldSample(p).Decision == sdktrace.RecordAndSample
	}

	// Only Propagator takes the note out again, so an app that uses its own propagator gets none.
	if _, ok := otel.GetTextMapPropagator().(Propagator); !ok {
		sampled = false
	}

	switch {
	case sampled && state.Len() == 0:
		state = sampledState
	case sampled:
		// Fails only for an invalid key or value, and these are constants.
		state, _ = state.Insert(stateKey, stateSampled)
	case noted:
		state = state.Delete(stateKey)
	}

	return sdktrace.SamplingResult{Decision: sdktrace.Drop, Tracestate: state}
}

// Propagator is a propagator that sends the decision Sampler noted as the sampled flag.
type Propagator struct {
	propagation.TextMapPropagator
}

// Inject writes the context into the carrier.
func (p Propagator) Inject(ctx context.Context, carrier propagation.TextMapCarrier) {
	sc := trace.SpanContextFromContext(ctx)

	if state := sc.TraceState(); state.Get(stateKey) != "" {
		sc = sc.WithTraceState(state.Delete(stateKey)).WithTraceFlags(sc.TraceFlags() | trace.FlagsSampled)
		ctx = trace.ContextWithSpanContext(ctx, sc)
	}

	p.TextMapPropagator.Inject(ctx, carrier)
}

type skipKey struct{}

// Skip marks ctx so that a trace which would start below it is not recorded. It is for the calls
// GoFr makes to check health, which have no request to belong to and would otherwise each start a
// trace of their own.
func Skip(ctx context.Context) context.Context { return context.WithValue(ctx, skipKey{}, true) }

// Skipped reports whether ctx was marked by Skip.
func Skipped(ctx context.Context) bool { return ctx != nil && ctx.Value(skipKey{}) != nil }
