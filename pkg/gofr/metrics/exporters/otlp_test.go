package exporters

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	metricSdk "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

func Test_temporalitySelector(t *testing.T) {
	tests := []struct {
		pref     string
		kind     metricSdk.InstrumentKind
		expected metricdata.Temporality
	}{
		{"cumulative", metricSdk.InstrumentKindCounter, metricdata.CumulativeTemporality},
		{"", metricSdk.InstrumentKindCounter, metricdata.CumulativeTemporality},
		{"delta", metricSdk.InstrumentKindCounter, metricdata.DeltaTemporality},
		{"delta", metricSdk.InstrumentKindHistogram, metricdata.DeltaTemporality},
		{"delta", metricSdk.InstrumentKindObservableCounter, metricdata.DeltaTemporality},
		{"delta", metricSdk.InstrumentKindUpDownCounter, metricdata.CumulativeTemporality},
		{"delta", metricSdk.InstrumentKindObservableGauge, metricdata.CumulativeTemporality},
		{"lowmemory", metricSdk.InstrumentKindCounter, metricdata.DeltaTemporality},
		{"lowmemory", metricSdk.InstrumentKindHistogram, metricdata.DeltaTemporality},
		{"lowmemory", metricSdk.InstrumentKindObservableCounter, metricdata.CumulativeTemporality},
	}

	for _, tc := range tests {
		if got := temporalitySelector(tc.pref)(tc.kind); got != tc.expected {
			t.Errorf("temporalitySelector(%q)(%v) = %v, want %v", tc.pref, tc.kind, got, tc.expected)
		}
	}
}

func Test_buildOTLPReader_emptyEndpoint(t *testing.T) {
	cfg := Config{Endpoint: "", Protocol: "grpc"}

	r, err := buildOTLPReader(context.Background(), &cfg, noopLogger{})
	if r != nil {
		t.Errorf("expected nil reader for empty endpoint, got %v", r)
	}

	if !errors.Is(err, errEmptyOTLPEndpoint) {
		t.Errorf("expected errEmptyOTLPEndpoint, got %v", err)
	}
}

func Test_buildOTLPReader_pushReaderDegradesOnEmptyEndpoint(t *testing.T) {
	// End-to-end: pushReader (the general Build path) must surface the
	// empty-endpoint failure visibly and degrade to prometheus-only,
	// rather than building an otlp reader that silently fails every
	// export interval.
	cfg := Config{AppName: "app", Exporter: "otlp", Protocol: "grpc"}

	out := testutil.StderrOutputForFunc(func() {
		r := pushReader(context.Background(), &cfg, logging.NewMockLogger(logging.WARN))
		if r != nil {
			t.Errorf("expected nil reader when otlp endpoint is empty, got %v", r)
		}
	})

	if !strings.Contains(out, "METRICS_URL") {
		t.Errorf("expected the degrade error to mention METRICS_URL, got: %q", out)
	}
}

// recordingLogger keeps every formatted line, with its level, so a test can
// assert on what a builder would have written to the log.
type recordingLogger struct {
	mu    sync.Mutex
	lines []string
}

func (l *recordingLogger) recordf(level, format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.lines = append(l.lines, level+" "+fmt.Sprintf(format, args...))
}

func (*recordingLogger) Debug(...any)                { /* debug lines are not asserted on */ }
func (l *recordingLogger) Infof(f string, a ...any)  { l.recordf("INFO", f, a...) }
func (l *recordingLogger) Warnf(f string, a ...any)  { l.recordf("WARN", f, a...) }
func (l *recordingLogger) Errorf(f string, a ...any) { l.recordf("ERROR", f, a...) }

func (l *recordingLogger) joined() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return strings.Join(l.lines, "\n")
}

// Test_pushReader_builderErrorDoesNotLeakCredentials: pushReader logged a
// builder's error with %v (provider.go), so a third-party builder that quotes
// METRICS_URL back wrote the credential to the ERROR log.
func Test_pushReader_builderErrorDoesNotLeakCredentials(t *testing.T) {
	const (
		secret   = "s3cret"
		endpoint = "https://user:" + secret + "@collector.example.com:4318/v1/metrics?api-key=" + secret
	)

	Register("test-leaky-builder", func(_ context.Context, cfg *Config, _ Logger) (metricSdk.Reader, error) {
		return nil, fmt.Errorf("dial %q: connection refused", cfg.Endpoint) //nolint:err113 // test double.
	})

	logger := &recordingLogger{}
	cfg := Config{AppName: "app", Exporter: "test-leaky-builder", Endpoint: endpoint}

	require.Nil(t, pushReader(context.Background(), &cfg, logger))

	out := logger.joined()
	require.Contains(t, out, "failed to initialize")
	require.Contains(t, out, "REDACTED")
	require.NotContains(t, out, secret)
}
