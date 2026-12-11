package exporters

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	metricSdk "go.opentelemetry.io/otel/sdk/metric"
)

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
