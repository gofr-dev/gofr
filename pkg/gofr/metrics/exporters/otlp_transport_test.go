//go:build !gofr_nootlp

package exporters

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

// Tests for the OTLP wire transports, which exist only in a build without
// -tags gofr_nootlp. Moved out of otlp_test.go alongside the code they cover.

func Test_buildOTLPExporter(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
	}{
		{"grpc default", Config{Endpoint: "localhost:4317", Protocol: "grpc", Insecure: true}},
		{"grpc with headers", Config{Endpoint: "localhost:4317", Protocol: "grpc", Insecure: true, Headers: map[string]string{"x": "y"}}},
		{"grpc secure with delta", Config{Endpoint: "otlp.nr-data.net:4317", Protocol: "grpc", Temporality: "delta"}},
		{"http host:port", Config{Endpoint: "localhost:4318", Protocol: "http", Insecure: true}},
		{"http full url", Config{Endpoint: "https://collector.example.com/v1/metrics", Protocol: "http"}},
		{"grpc https scheme ignores insecure override", Config{
			Endpoint: "https://collector.example.com:4317", Protocol: "grpc", Insecure: true,
		}},
		{"http https scheme ignores insecure override", Config{
			Endpoint: "https://collector.example.com/v1/metrics", Protocol: "http", Insecure: true,
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			exp, err := buildOTLPExporter(context.Background(), &tc.cfg)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if exp == nil {
				t.Fatal("expected non-nil exporter")
			}

			_ = exp.Shutdown(context.Background())
		})
	}
}

func Test_buildOTLPReader_warnsOnUnrecognizedProtocolAndTemporality(t *testing.T) {
	tests := []struct {
		name    string
		cfg     Config
		wantLog string
	}{
		{"unrecognized protocol", Config{Endpoint: "localhost:4317", Protocol: "carrier-pigeon"}, "METRICS_PROTOCOL"},
		{"unrecognized temporality", Config{Endpoint: "localhost:4317", Temporality: "quantum"}, "METRICS_TEMPORALITY"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				_, err := buildOTLPReader(context.Background(), &tc.cfg, logging.NewMockLogger(logging.WARN))
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			})

			if !strings.Contains(out, tc.wantLog) {
				t.Errorf("expected warning to mention %q, got: %q", tc.wantLog, out)
			}
		})
	}
}

// Test_buildOTLPReader_doesNotLogCredentials: buildOTLPReader logged cfg.Endpoint
// verbatim at INFO (otlp.go), so a credential in METRICS_URL reached the log.
func Test_buildOTLPReader_doesNotLogCredentials(t *testing.T) {
	const secret = "s3cret"

	tests := []struct {
		name         string
		endpoint     string
		protocol     string
		wantRedacted bool
	}{
		{"http userinfo", "https://user:" + secret + "@collector.example.com:4318", "http", true},
		{"http query", "https://collector.example.com:4318?api-key=" + secret, "http", true},
		{"grpc userinfo", "https://user:" + secret + "@collector.example.com:4317", "grpc", true},
		{"grpc query", "https://collector.example.com:4317?api-key=" + secret, "grpc", true},
		{"schemeless userinfo", "user:" + secret + "@collector:4317", "grpc", false},
		{"schemeless http userinfo", "user:" + secret + "@collector:4318", "http", false},
		{"schemeless http query", "collector:4318?api-key=" + secret, "http", false},
		{"schemeless http fragment", "collector:4318#" + secret, "http", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logger := &recordingLogger{}
			cfg := Config{Endpoint: tc.endpoint, Protocol: tc.protocol, Interval: time.Minute}

			reader, err := buildOTLPReader(context.Background(), &cfg, logger)
			if err != nil {
				require.NotContains(t, err.Error(), secret)
			}

			if reader != nil {
				t.Cleanup(func() { _ = reader.Shutdown(context.Background()) })
			}

			out := logger.joined()
			require.NotContains(t, out, secret)

			if tc.wantRedacted {
				require.NoError(t, err)
				require.Contains(t, out, "REDACTED")
			}
		})
	}
}

// Test_buildOTLPReader_rejectsSchemelessHTTPEndpointWithURLParts: otlpmetrichttp
// host-escapes a schemeless value ('@' -> %40) before quoting it in its parse
// error, so the secret cannot be redacted afterwards; the old code returned that
// error and pushReader logged the secret.
func Test_buildOTLPReader_rejectsSchemelessHTTPEndpointWithURLParts(t *testing.T) {
	for _, endpoint := range []string{"user:s3cret@collector:4318", "collector:4318?api-key=s3cret", "collector:4318#s3cret"} {
		reader, err := buildOTLPReader(context.Background(),
			&Config{Endpoint: endpoint, Protocol: "http", Interval: time.Minute}, &recordingLogger{})

		require.Nil(t, reader)
		require.ErrorIs(t, err, errHTTPEndpointShape)
		require.NotContains(t, err.Error(), "s3cret")
	}
}

// Test_buildOTLPReader_warnsThatURLCredentialsAreIgnored: the OTLP exporter keeps
// only the host and path of METRICS_URL, so credentials in it authenticate
// nothing; before the warning nothing told the operator so.
func Test_buildOTLPReader_warnsThatURLCredentialsAreIgnored(t *testing.T) {
	const secret = "s3cret"

	tests := []struct {
		name     string
		endpoint string
		wantWarn bool
	}{
		{"userinfo", "https://user:" + secret + "@collector.example.com:4318", true},
		{"query", "https://collector.example.com:4318?api-key=" + secret, true},
		{"plain url", "https://collector.example.com:4318", false},
		{"schemeless host:port", "collector:4317", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logger := &recordingLogger{}
			cfg := Config{Endpoint: tc.endpoint, Protocol: "http", Interval: time.Minute}

			reader, err := buildOTLPReader(context.Background(), &cfg, logger)
			require.NoError(t, err)

			t.Cleanup(func() { _ = reader.Shutdown(context.Background()) })

			out := logger.joined()
			require.NotContains(t, out, secret)

			if tc.wantWarn {
				require.Contains(t, out, "WARN METRICS_URL has userinfo or a query")
				require.Contains(t, out, "METRICS_HEADERS")
			} else {
				require.NotContains(t, out, "WARN")
			}
		})
	}
}
