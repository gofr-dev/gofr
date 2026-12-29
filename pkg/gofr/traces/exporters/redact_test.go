package exporters

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

func Test_redactExporterName(t *testing.T) {
	tests := []struct {
		name     string
		value    string
		expected string
	}{
		{name: "typo of a real exporter is echoed", value: "otpl", expected: "otpl"},
		{name: "mixed case and separators are echoed", value: "Open_Telemetry-x", expected: "Open_Telemetry-x"},
		{name: "empty is replaced", value: "", expected: "REDACTED"},
		{name: "longer than 16 is replaced", value: "abcdefghijklmnopq", expected: "REDACTED"},
		{name: "digits look like a pasted secret", value: "ab12cd34", expected: "REDACTED"},
		{name: "URL pasted into the wrong variable", value: "https://x", expected: "REDACTED"},
		{name: "control character is replaced", value: "otlp\n", expected: "REDACTED"},
		{name: "non-ASCII letter is replaced", value: "ötlp", expected: "REDACTED"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.expected, redactExporterName(tt.value))
		})
	}
}

func TestRedactWrappers(t *testing.T) {
	const endpoint = "https://user:s3cret@collector:4317"

	require.Equal(t, "https://REDACTED@collector:4317", RedactURL(endpoint))
	require.Equal(t, "dial https://REDACTED@collector:4317", RedactMessage("dial "+endpoint, endpoint))
	require.EqualError(t, redactEndpointInError(fmt.Errorf("dial %s: %w", endpoint, errWrapperProbe), endpoint),
		"dial https://REDACTED@collector:4317: refused")
}

var errWrapperProbe = errors.New("refused")

// Test_builders_doNotLogCredentials drives every built-in builder with a
// credential-bearing endpoint and asserts that neither the logs nor the returned
// error carry it. It covers the log lines that name an endpoint or the configured
// exporter name — the ones a resolved TRACER_URL flows into.
func Test_builders_doNotLogCredentials(t *testing.T) {
	const secret = "s3cret-value"

	tests := []struct {
		name      string
		cfg       *Config
		expected  string
		needsOTLP bool
	}{
		{name: "otlp userinfo", cfg: &Config{Exporter: "otlp", Endpoint: "https://user:" + secret + "@localhost:4317"},
			expected: "Exporting traces to otlp at https://REDACTED@localhost:4317", needsOTLP: true},
		{name: "jaeger logs the matched name, not the configured one",
			cfg:      &Config{Exporter: "  JaEgEr  ", Endpoint: "http://user:" + secret + "@localhost:4317"},
			expected: "Exporting traces to jaeger at http://REDACTED@localhost:4317", needsOTLP: true},
		{name: "ignored TRACER_INSECURE names the endpoint",
			cfg:      &Config{Exporter: "otlp", Endpoint: "http://user:" + secret + "@localhost:4317", Insecure: true, InsecureSet: true},
			expected: `TRACER_INSECURE is ignored for TRACER_URL="http://REDACTED@localhost:4317"`, needsOTLP: true},
		{name: "plaintext-with-headers warning names the endpoint",
			cfg: &Config{Exporter: "otlp", Endpoint: "localhost:4317/p?api-key=" + secret, Insecure: true,
				Headers: map[string]string{"Authorization": "Bearer " + secret}},
			expected: "traces are exported to localhost:4317/p?REDACTED over plaintext", needsOTLP: true},
		{name: "zipkin query key", cfg: &Config{Exporter: "zipkin", Endpoint: "http://localhost:2005/api/v2/spans?api-key=" + secret},
			expected: "Exporting traces to zipkin at http://localhost:2005/api/v2/spans?REDACTED"},
		{name: "zipkin schemeless query key", cfg: &Config{Exporter: "zipkin", Endpoint: "localhost:9411/api/v2/spans?api-key=" + secret},
			expected: "Exporting traces to zipkin at localhost:9411/api/v2/spans?REDACTED"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.needsOTLP && !otlpTraceLinked {
				t.Skip("built with -tags gofr_nootlp; the OTLP builder that emits this line is not linked")
			}

			build, ok := lookup(exporterName(tt.cfg.Exporter))
			require.True(t, ok, "no builder registered for %q", tt.cfg.Exporter)

			var err error

			out := testutil.StdoutOutputForFunc(func() {
				_, err = build(t.Context(), tt.cfg, logging.NewMockLogger(logging.DEBUG))
			})

			if err != nil {
				require.NotContains(t, err.Error(), secret)
			}

			require.Contains(t, out, tt.expected)
			require.NotContains(t, out, secret)
		})
	}
}

// Test_zipkin_errorDoesNotLeakCredentials pins the one builder whose constructor
// echoes the endpoint back inside its error: zipkin.New reports an unparsable
// collector URL as `invalid collector URL "<raw>"`.
func Test_zipkin_errorDoesNotLeakCredentials(t *testing.T) {
	const secret = "s3cret-value"

	cfg := &Config{Exporter: exporterZipkin, Endpoint: "http://user:" + secret + "@collector\n:4317/api/v2/spans"}

	var err error

	out := testutil.StdoutOutputForFunc(func() {
		_, err = buildZipkinExporter(t.Context(), cfg, logging.NewMockLogger(logging.DEBUG))
	})

	require.Error(t, err)
	require.NotContains(t, err.Error(), secret)
	require.Contains(t, err.Error(), "REDACTED")
	require.NotContains(t, out, secret)
}
