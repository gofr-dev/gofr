package exporters

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"gofr.dev/pkg/gofr/internal/untraced"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
	"gofr.dev/pkg/gofr/version"
)

// Whether a provider records spans is the observable difference between the
// NeverSample fallback and a provider that actually exports.
func Test_Build_degradesToNeverSample(t *testing.T) {
	Register("test-build-ok", stubBuilder)
	Register("test-build-fails", failingBuilder)

	tests := []struct {
		name          string
		cfg           Config
		wantRecording bool
		wantLog       string
	}{
		{
			name:          "no exporter configured",
			cfg:           Config{AppName: "app", Ratio: 1},
			wantRecording: false,
		},
		{
			name:          "unknown exporter name",
			cfg:           Config{AppName: "app", Exporter: "carrier-pigeon", Ratio: 1},
			wantRecording: false,
			wantLog:       "unsupported TRACE_EXPORTER",
		},
		{
			name:          "known external exporter without its blank import",
			cfg:           Config{AppName: "app", Exporter: "gcp", Ratio: 1},
			wantRecording: false,
			wantLog:       "gofr.dev/pkg/gofr/traces/exporters/gcp",
		},
		{
			name:          "builder returns an error",
			cfg:           Config{AppName: "app", Exporter: "test-build-fails", Ratio: 1},
			wantRecording: false,
			wantLog:       "builder failed",
		},
		{
			name:          "registered exporter builds a sampling provider",
			cfg:           Config{AppName: "app", Exporter: "test-build-ok", Ratio: 1},
			wantRecording: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var recording bool

			// Every degrade path logs at error level, which the framework logger
			// writes to stderr.
			out := testutil.StderrOutputForFunc(func() {
				shutdown, tp := Build(t.Context(), &tt.cfg, logging.NewMockLogger(logging.DEBUG))

				_, span := tp.Tracer("test").Start(t.Context(), "span")
				recording = span.IsRecording()

				span.End()

				if err := shutdown(t.Context()); err != nil {
					t.Errorf("shutdown returned an error: %v", err)
				}

				// Shutdown is public API and reachable twice (manual call plus the
				// signal handler), so it must stay a no-op after the first call.
				if err := shutdown(t.Context()); err != nil {
					t.Errorf("second shutdown returned an error: %v", err)
				}
			})

			if recording != tt.wantRecording {
				t.Errorf("span recording = %v, want %v", recording, tt.wantRecording)
			}

			if tt.wantLog != "" && !strings.Contains(out, tt.wantLog) {
				t.Errorf("expected log to mention %q, got: %q", tt.wantLog, out)
			}
		})
	}
}

func Test_buildResource(t *testing.T) {
	// Blank OTEL_SERVICE_NAME so rows that set neither variable do not pick up
	// whatever the caller's shell exports; OTEL_RESOURCE_ATTRIBUTES is set below.
	t.Setenv("OTEL_SERVICE_NAME", "")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "deployment.environment=staging")

	Register("test-resource", stubBuilder)
	RegisterResourceDetector("test-resource", stubDetector{
		attrs: []attribute.KeyValue{attribute.String("vendor.attr", "detected")},
	})

	tests := []struct {
		name       string
		cfg        Config
		env        map[string]string
		wantAttrs  map[string]string
		absentKeys []string
		wantLog    string
	}{
		{
			name: "resource carries service name, framework version and OTEL_RESOURCE_ATTRIBUTES",
			cfg:  Config{AppName: "app", Exporter: "test-resource"},
			wantAttrs: map[string]string{
				"service.name":           "app",
				"deployment.environment": "staging",
				"vendor.attr":            "detected",
			},
		},
		{
			name:       "detector does not run for a different exporter",
			cfg:        Config{AppName: "app", Exporter: "test-build-ok"},
			wantAttrs:  map[string]string{"service.name": "app"},
			absentKeys: []string{"vendor.attr"},
		},
		// service.name is the one key the environment cannot set, and the case above
		// cannot see that: deployment.environment does not collide with anything GoFr
		// supplies. These two pin the precedence itself — reordering the resource.Option
		// slice fails them — and pin that the discarded value is at least logged.
		{
			name:      "OTEL_SERVICE_NAME loses to APP_NAME and is reported",
			cfg:       Config{AppName: "app", Exporter: "test-build-ok"},
			env:       map[string]string{"OTEL_SERVICE_NAME": "from-env"},
			wantAttrs: map[string]string{"service.name": "app"},
			wantLog:   `service.name="from-env" from the environment is ignored`,
		},
		{
			name: "service.name in OTEL_RESOURCE_ATTRIBUTES loses, its siblings do not",
			cfg:  Config{AppName: "app", Exporter: "test-build-ok"},
			env: map[string]string{
				"OTEL_RESOURCE_ATTRIBUTES": "service.name=from-env,deployment.environment=prod",
			},
			wantAttrs: map[string]string{"service.name": "app", "deployment.environment": "prod"},
			wantLog:   `service.name="from-env" from the environment is ignored`,
		},
		{
			name:      "no warning when the environment agrees with APP_NAME",
			cfg:       Config{AppName: "app", Exporter: "test-build-ok"},
			env:       map[string]string{"OTEL_SERVICE_NAME": "app"},
			wantAttrs: map[string]string{"service.name": "app"},
		},
		{
			name:      "framework_version is not overridable from the environment",
			cfg:       Config{AppName: "app", Exporter: "test-build-ok"},
			env:       map[string]string{"OTEL_RESOURCE_ATTRIBUTES": "framework_version=hacked"},
			wantAttrs: map[string]string{"framework_version": version.Framework},
		},
		{
			name:      "malformed OTEL_RESOURCE_ATTRIBUTES keeps its valid entries and is reported",
			cfg:       Config{AppName: "app", Exporter: "test-build-ok"},
			env:       map[string]string{"OTEL_RESOURCE_ATTRIBUTES": "broken,deployment.environment=prod"},
			wantAttrs: map[string]string{"deployment.environment": "prod"},
			wantLog:   "resource detection was incomplete",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			Register("test-build-ok", stubBuilder)

			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			handled := countOtelErrors(t)

			var res *resource.Resource

			// Warnf goes to stdout: the framework logger reserves stderr for ERROR
			// and above.
			out := testutil.StdoutOutputForFunc(func() {
				res = buildResource(t.Context(), &tt.cfg, logging.NewMockLogger(logging.WARN))
			})

			assertServiceNameWarning(t, out, tt.wantLog)
			assertResourceAttrs(t, res, tt.wantAttrs, tt.absentKeys)

			// buildResource reports a malformed environment through the logger above;
			// it must not also hand it to otel.Handle, which the SDK already does on
			// its own re-reads of the environment.
			if n := handled.Load(); n != 0 {
				t.Errorf("buildResource called otel.Handle %d time(s), want 0", n)
			}
		})
	}
}

// countOtelErrors swaps the global OTel error handler for one that counts calls,
// restoring the previous handler when the test ends.
func countOtelErrors(t *testing.T) *atomic.Int32 {
	t.Helper()

	var n atomic.Int32

	prev := otel.GetErrorHandler()

	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) { n.Add(1) }))
	t.Cleanup(func() { otel.SetErrorHandler(prev) })

	return &n
}

func assertServiceNameWarning(t *testing.T, out, wantLog string) {
	t.Helper()

	if wantLog != "" && !strings.Contains(out, wantLog) {
		t.Errorf("expected log to mention %q, got: %q", wantLog, out)
	}

	if wantLog == "" && strings.Contains(out, "from the environment is ignored") {
		t.Errorf("unexpected service.name warning: %q", out)
	}
}

func assertResourceAttrs(t *testing.T, res *resource.Resource, wantAttrs map[string]string, absentKeys []string) {
	t.Helper()

	got := map[string]string{}
	for _, kv := range res.Attributes() {
		got[string(kv.Key)] = kv.Value.AsString()
	}

	for k, v := range wantAttrs {
		if got[k] != v {
			t.Errorf("resource attribute %q = %q, want %q", k, got[k], v)
		}
	}

	for _, k := range absentKeys {
		if _, ok := got[k]; ok {
			t.Errorf("resource attribute %q should not be present", k)
		}
	}

	if _, ok := got["framework_version"]; !ok {
		t.Error("expected framework_version on the resource")
	}
}

func Test_Build_usesTheConfiguredSampler(t *testing.T) {
	Register("test-sampler", stubBuilder)

	cfg := Config{AppName: "app", Exporter: "test-sampler", Ratio: 0}

	shutdown, tp := Build(t.Context(), &cfg, logging.NewMockLogger(logging.ERROR))
	defer func() { _ = shutdown(t.Context()) }()

	_, span := tp.Tracer("test").Start(t.Context(), "span")
	defer span.End()

	if span.IsRecording() {
		t.Error("TRACER_RATIO=0 must not sample spans")
	}

	if !span.SpanContext().SpanID().IsValid() {
		t.Error("an unsampled span must still carry a valid SpanID for correlation IDs")
	}
}

// A health check with no incoming trace is dropped along with the spans below it; every other
// request, and a health check that carries a trace, is sampled as before (gofr#4904).
func Test_Build_dropsHealthCheckTraces(t *testing.T) {
	Register("test-health-check", stubBuilder)

	sampled := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{1}, SpanID: trace.SpanID{1}, TraceFlags: trace.FlagsSampled, Remote: true,
	})

	tests := []struct {
		name        string
		route       string
		parent      trace.SpanContext
		wantSampled bool
	}{
		{name: "alive", route: "/.well-known/alive"},
		{name: "health", route: "/.well-known/health"},
		{name: "health with a sampled incoming trace", route: "/.well-known/health", parent: sampled, wantSampled: true},
		{name: "health with an unsampled incoming trace", route: "/.well-known/health", parent: sampled.WithTraceFlags(0)},
		{name: "application route", route: "/users/{id}", wantSampled: true},
		{name: "other well-known route", route: "/.well-known/swagger", wantSampled: true},
	}

	cfg := Config{AppName: "app", Exporter: "test-health-check", Ratio: 1}

	shutdown, tp := Build(t.Context(), &cfg, logging.NewMockLogger(logging.ERROR))
	defer func() { _ = shutdown(t.Context()) }()

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := trace.ContextWithRemoteSpanContext(t.Context(), tt.parent)

			ctx, server := tp.Tracer("test").Start(ctx, "GET "+tt.route,
				trace.WithAttributes(attribute.String("http.route", tt.route)))
			defer server.End()

			_, child := tp.Tracer("test").Start(ctx, "downstream check")
			defer child.End()

			if got := server.SpanContext().IsSampled(); got != tt.wantSampled {
				t.Errorf("server span sampled = %v, want %v", got, tt.wantSampled)
			}

			if got := child.SpanContext().IsSampled(); got != tt.wantSampled {
				t.Errorf("child span sampled = %v, want %v", got, tt.wantSampled)
			}

			if !server.SpanContext().IsValid() {
				t.Error("a dropped health check must keep a valid trace ID for X-Correlation-ID")
			}
		})
	}
}

// An app without an exporter records nothing, but the headers it sends must carry the decision a
// traced app would make. Otherwise a traced service behind it records nothing, even for a trace its
// own caller asked for.
func Test_Build_untracedAppKeepsTheSamplingDecision(t *testing.T) {
	prev := otel.GetTextMapPropagator()

	t.Cleanup(func() { otel.SetTextMapPropagator(prev) })
	otel.SetTextMapPropagator(untraced.Propagator{TextMapPropagator: propagation.TraceContext{}})

	remote := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{1}, SpanID: trace.SpanID{1}, TraceFlags: trace.FlagsSampled, Remote: true,
	})

	tests := []struct {
		name      string
		ratio     float64
		route     string
		parent    trace.SpanContext
		wantFlags string
	}{
		{name: "no incoming trace", ratio: 1, route: "/hello", wantFlags: "-01"},
		{name: "no incoming trace, ratio 0", ratio: 0, route: "/hello", wantFlags: "-00"},
		{name: "sampled incoming trace, ratio 0", ratio: 0, route: "/hello", parent: remote, wantFlags: "-01"},
		{name: "unsampled incoming trace", ratio: 1, route: "/hello", parent: remote.WithTraceFlags(0), wantFlags: "-00"},
		{name: "health check", ratio: 1, route: "/.well-known/health", wantFlags: "-00"},
		{name: "health check with a sampled incoming trace", ratio: 1, route: "/.well-known/health", parent: remote, wantFlags: "-01"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, tp := Build(t.Context(), &Config{AppName: "app", Ratio: tt.ratio}, nil)

			assert.IsType(t, &sdktrace.TracerProvider{}, tp, "apps convert the global provider to the SDK's type")

			ctx := trace.ContextWithRemoteSpanContext(t.Context(), tt.parent)
			ctx, server := tp.Tracer("test").Start(ctx, "request", trace.WithAttributes(attribute.String("http.route", tt.route)))
			ctx, child := tp.Tracer("test").Start(ctx, "downstream call")

			assert.False(t, server.IsRecording() || child.IsRecording(), "an app without an exporter must not record spans")

			header := propagation.MapCarrier{}
			otel.GetTextMapPropagator().Inject(ctx, header)

			want := "00-" + server.SpanContext().TraceID().String() + "-" + child.SpanContext().SpanID().String() + tt.wantFlags
			assert.Equal(t, propagation.MapCarrier{"traceparent": want}, header)
		})
	}
}

func Test_Build_publishesTheResourceBeforeTheBuilderRuns(t *testing.T) {
	var seen *Config

	Register("test-resource-seen", func(ctx context.Context, cfg *Config, _ Logger) (sdktrace.SpanExporter, error) {
		seen = cfg
		return stubBuilder(ctx, cfg, nil)
	})

	cfg := Config{AppName: "app", Exporter: "test-resource-seen", Ratio: 1}

	shutdown, _ := Build(t.Context(), &cfg, logging.NewMockLogger(logging.ERROR))
	defer func() { _ = shutdown(t.Context()) }()

	if seen == nil || seen.Resource == nil {
		t.Fatal("expected Build to publish cfg.Resource before invoking the builder")
	}
}

// Build is exported, so a caller outside the framework can reach it without a
// logger. noopLogger is documented as the fallback for exactly that caller; this
// pins that it is actually substituted rather than dereferenced.
func Test_Build_substitutesNoopLoggerForANilLogger(t *testing.T) {
	Register("test-nil-logger", stubBuilder)

	tests := []struct {
		name     string
		exporter string
	}{
		{name: "tracing disabled", exporter: ""},
		{name: "unknown exporter takes the degrade path", exporter: "no-such-exporter"},
		{name: "builder runs", exporter: "test-nil-logger"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{AppName: "app", Exporter: tt.exporter, Ratio: 1}

			shutdown, tp := Build(t.Context(), &cfg, nil)
			if shutdown == nil || tp == nil {
				t.Fatal("Build must never return a nil ShutdownFunc or provider")
			}

			_ = shutdown(t.Context())
		})
	}
}
