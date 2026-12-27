package exporters

import (
	"context"
	"errors"
	"strings"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.17.0"
	"go.opentelemetry.io/otel/trace"

	"gofr.dev/pkg/gofr/internal/untraced"
	"gofr.dev/pkg/gofr/version"
)

// ErrMissingEndpoint is returned by a builder that has no default target of its
// own when TRACER_URL (and the deprecated TRACER_HOST/TRACER_PORT) are unset.
// Exporters that resolve their own endpoint — gofr, gcp — never return it, which
// is why the check belongs to the builder rather than to config validation.
var ErrMissingEndpoint = errors.New(
	"missing TRACER_URL config, should be provided with TRACE_EXPORTER to enable tracing")

// ShutdownFunc flushes pending spans and shuts down the underlying
// TracerProvider. It is safe to call more than once (later calls are no-ops).
type ShutdownFunc func(ctx context.Context) error

// Build assembles the application TracerProvider from the span exporter selected
// by cfg.Exporter, and returns a ShutdownFunc so the caller can flush and shut it
// down on exit.
//
// The concrete *TracerProvider stays encapsulated here: the caller holds an
// opaque ShutdownFunc and a trace.TracerProvider interface. The closure flushes
// the BatchSpanProcessor's pending batch — without it the final spans of a
// process are simply dropped, which is routine for a container scaling to zero
// and makes a working exporter look broken.
//
// Build never returns a nil provider or a nil ShutdownFunc. Every failure —
// unknown exporter name, a builder that errors — degrades to the NeverSample
// provider described in neverSampleProvider rather than crashing app start. A
// nil logger is substituted with noopLogger, so a caller that does not want the
// diagnostics does not have to supply one.
func Build(ctx context.Context, cfg *Config, logger Logger) (ShutdownFunc, trace.TracerProvider) {
	if logger == nil {
		logger = noopLogger{}
	}

	name := exporterName(cfg.Exporter)
	if name == "" {
		return neverSampleProvider(cfg.Ratio)
	}

	// Resolve the resource first and publish it on cfg: the builder runs after
	// this, and needs to see the resource its backend will actually receive.
	cfg.Resource = buildResource(ctx, cfg, logger)

	exporter := spanExporter(ctx, name, cfg, logger)
	if exporter == nil {
		return neverSampleProvider(cfg.Ratio)
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithResource(cfg.Resource),
		sdktrace.WithSampler(sdktrace.ParentBased(rootSampler(cfg.Ratio))),
		sdktrace.WithSpanProcessor(sqlResetFilter{sdktrace.NewBatchSpanProcessor(exporter)}),
	)

	return shutdownFunc(tp), tp
}

// Filter at span end, before queueing. otelsql's OmitConnResetSession also hides
// failed resets, and a sampler cannot know the outcome at span start.
type sqlResetFilter struct{ sdktrace.SpanProcessor }

func (p sqlResetFilter) OnEnd(s sdktrace.ReadOnlySpan) {
	if s.Name() == "sql.conn.reset_session" && s.InstrumentationScope().Name == "github.com/XSAM/otelsql" &&
		s.Status().Code != codes.Error && len(s.Events()) == 0 {
		return
	}

	p.SpanProcessor.OnEnd(s)
}

// rootSampler decides on a trace that starts in this app.
func rootSampler(ratio float64) sdktrace.Sampler {
	return healthCheckSampler{sdktrace.TraceIDRatioBased(ratio)}
}

// healthCheckSampler drops the root span of a request to GoFr's own health endpoints, and of a
// check GoFr marked with untraced.Skip. Kubernetes probes send no trace headers, so each one would
// otherwise start a trace that nobody reads.
//
// It wraps only the root sampler: under ParentBased the spans below a dropped root (one per
// registered HTTP service on the health endpoint) are dropped with it, and a request that arrives
// with a trace context keeps following its caller. The dropped span still has a valid trace ID, so
// X-Correlation-ID and the trace_id log field are unaffected.
type healthCheckSampler struct {
	sdktrace.Sampler
}

//nolint:gocritic // the SDK's Sampler interface passes SamplingParameters by value.
func (s healthCheckSampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	if untraced.Skipped(p.ParentContext) {
		return sdktrace.SamplingResult{Decision: sdktrace.Drop}
	}

	for i := range p.Attributes {
		if p.Attributes[i].Key == "http.route" && untraced.HealthRoute(p.Attributes[i].Value.AsString()) {
			return sdktrace.SamplingResult{Decision: sdktrace.Drop}
		}
	}

	return s.Sampler.ShouldSample(p)
}

// neverSampleProvider is the degrade path and the no-exporter default: a minimal
// SDK provider with NeverSample. Spans get a valid TraceID/SpanID so
// X-Correlation-ID and the trace_id log field stay unique per request, but the
// SDK short-circuits at the sampler: no attributes/events stored, no batch
// processor, no exporter. A previous attempt to install a pure noop provider
// here zeroed out correlation IDs across every request on the default
// (no-exporter) deployment.
//
// The sampler records nothing, as sdktrace.NeverSample does, but it keeps the decision a tracing app
// would have made for the services this one calls; see the untraced package.
func neverSampleProvider(ratio float64) (ShutdownFunc, trace.TracerProvider) {
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(untraced.Sampler(rootSampler(ratio))))

	return shutdownFunc(tp), tp
}

// shutdownFunc wraps TracerProvider.Shutdown so it is safe to call twice:
// App.Shutdown is public, so a manual call plus the signal handler can both
// reach it.
func shutdownFunc(tp *sdktrace.TracerProvider) ShutdownFunc {
	var once sync.Once

	return func(ctx context.Context) error {
		var err error

		once.Do(func() {
			err = tp.Shutdown(ctx)
		})

		return err
	}
}

// exporterName normalizes a configured TRACE_EXPORTER into the key the registry
// is looked up by. Every log line that names an exporter uses this form rather
// than the raw config value: a name that matches a registered key is known to be
// safe to echo, while the raw value is operator input of any shape.
func exporterName(configured string) string {
	return strings.ToLower(strings.TrimSpace(configured))
}

// spanExporter looks up and constructs the configured exporter, returning nil
// (having logged why) when it cannot be built.
//
// name is the normalized, registry-matched form; cfg.Exporter is the raw config
// value and reaches a log only through redactExporterName.
func spanExporter(ctx context.Context, name string, cfg *Config, logger Logger) sdktrace.SpanExporter {
	build, ok := lookup(name)
	if !ok {
		if importPath, known := knownExternalExporters[name]; known {
			logger.Errorf("TRACE_EXPORTER=%q is not registered: add a blank import to enable it "+
				"(import _ %q); tracing is disabled until then", name, importPath)
		} else {
			logger.Errorf("unsupported TRACE_EXPORTER: %s; tracing is disabled", redactExporterName(cfg.Exporter))
		}

		return nil
	}

	exporter, err := build(ctx, cfg, logger)
	if err != nil {
		logger.Errorf("failed to initialize %q trace exporter: %v; tracing is disabled", name, err)
		return nil
	}

	return exporter
}

// warnIfEnvServiceNameIgnored logs the one attribute OTEL_RESOURCE_ATTRIBUTES and
// OTEL_SERVICE_NAME cannot set: service.name, which GoFr always takes from APP_NAME.
// Every other key from the environment reaches the resource untouched, so an
// operator who sets the one exception has no way to tell it was dropped —
// service.name is read off the backend's service list, not off a log line.
//
// It reads env, the resource the SDK's environment detector resolved, rather than
// os.Getenv, so the warning also covers the service.name form embedded in
// OTEL_RESOURCE_ATTRIBUTES.
func warnIfEnvServiceNameIgnored(env *resource.Resource, appName string, logger Logger) {
	for _, kv := range env.Attributes() {
		if kv.Key != semconv.ServiceNameKey || kv.Value.AsString() == appName {
			continue
		}

		logger.Warnf("traces: service.name=%q from the environment is ignored; "+
			"GoFr sets it from APP_NAME (%q). Set APP_NAME to rename the service.",
			kv.Value.AsString(), appName)

		return
	}
}

// buildResource assembles the resource attached to every exported span.
//
// Unlike the metrics equivalent it does not call resource.WithHostID: no trace
// backend documents a requirement for host.id, and detecting it costs ~10ms on
// darwin (the SDK shells out to ioreg) at every application start.
func buildResource(ctx context.Context, cfg *Config, logger Logger) *resource.Resource {
	attrs := []attribute.KeyValue{
		semconv.ServiceNameKey.String(cfg.AppName),
		attribute.String("framework_version", version.Framework),
	}

	// Run the environment detector once and reuse its result for the warning and
	// the resource. resource.Environment() would parse the variables a second time
	// and hand a malformed OTEL_RESOURCE_ATTRIBUTES to otel.Handle on top of the
	// warning below. The SDK still reports it on its own re-reads (resource.Default,
	// sdktrace.WithResource); GoFr cannot stop those.
	env, err := resource.New(ctx, resource.WithFromEnv())
	if err != nil {
		logger.Warnf("traces: resource detection was incomplete: %v", err)
	}

	warnIfEnvServiceNameIgnored(env, cfg.AppName, logger)

	opts := []resource.Option{
		// OTEL_RESOURCE_ATTRIBUTES carries attributes a backend needs but the
		// framework cannot know — the Cloud Run revision a span belongs to, the
		// deployment environment. Before this, the trace resource carried
		// service.name and nothing else, so the variable was silently ignored.
		//
		// The order here is load-bearing, not incidental: resource.New merges each
		// later option as the winner, so attrs after the environment's attributes is
		// what makes APP_NAME outrank OTEL_SERVICE_NAME. That is deliberate — the
		// already-shipped metrics resource resolves service.name the same way, and
		// a traces-only flip would report one service.name to the trace backend and
		// a different one to the metric backend, breaking the join between them.
		// warnIfEnvServiceNameIgnored above makes the discarded value visible;
		// Test_buildResource pins the outcome so a reshuffle of this slice fails.
		resource.WithAttributes(env.Attributes()...),
		resource.WithAttributes(attrs...),
	}

	if d, ok := lookupDetector(exporterName(cfg.Exporter)); ok {
		opts = append(opts, resource.WithDetectors(d))
	}

	// resource.New returns a usable resource alongside a non-nil error for
	// partial failures (a detector that cannot reach a metadata server off-GCP,
	// say). Degrade loudly but keep whatever was resolved rather than dropping
	// the service name with it.
	res, err := resource.New(ctx, opts...)

	switch {
	case err == nil:
	// A vendor detector pinning an older semconv than the SDK's own is the normal
	// case, not a fault. Merge keeps every attribute and only drops the schema
	// URL, so warning here would fire on every healthy boot on Google Cloud — the
	// one environment that detector targets.
	case errors.Is(err, resource.ErrSchemaURLConflict):
		logger.Debug("traces: resource schema URLs differ between detectors; " +
			"attributes are unaffected, schema URL omitted")
	default:
		logger.Warnf("traces: resource detection was incomplete: %v", err)
	}

	if res == nil {
		return resource.NewWithAttributes(semconv.SchemaURL, attrs...)
	}

	return res
}
