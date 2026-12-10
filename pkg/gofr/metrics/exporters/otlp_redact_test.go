//go:build !gofr_nootlp

package exporters

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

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
