package exporters

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gofr.dev/pkg/gofr/version"
)

// runInline runs the launched function synchronously, so tests need no sleeps.
func runInline(f func()) { f() }

// The tests below never call SendFrameworkStartupTelemetry, the only path to defaultTelemetryEndpoint,
// so no test sends anything to gofr.dev.

// newTelemetryServer returns a server that forwards every decoded payload to the returned buffered channel.
func newTelemetryServer(t *testing.T) (server *httptest.Server, payloads chan TelemetryData) {
	t.Helper()

	ch := make(chan TelemetryData, 4)

	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data TelemetryData

		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&data))

		ch <- data

		w.WriteHeader(http.StatusOK)
	}))

	t.Cleanup(server.Close)

	payloads = ch

	return server, payloads
}

func TestSendStartupTelemetry_Disabled(t *testing.T) {
	t.Setenv("GOFR_TELEMETRY", "false")

	server, ch := newTelemetryServer(t)

	sendStartupTelemetry("test-app", "1.0.0", server.URL, runInline)

	assert.Empty(t, ch, "Expected no telemetry when disabled")
}

func TestSendStartupTelemetry_Enabled(t *testing.T) {
	t.Setenv("GOFR_TELEMETRY", "true")

	server, ch := newTelemetryServer(t)

	sendStartupTelemetry("test-app", "1.0.0", server.URL, runInline)

	require.Len(t, ch, 1)

	got := <-ch

	assert.Equal(t, "test-app", got.ServiceName)
	assert.Equal(t, "1.0.0", got.ServiceVersion)
	assert.Equal(t, telemetrySource, got.Source)
	assert.Equal(t, version.Framework, got.FrameworkVersion)
	assert.Equal(t, runtime.Version(), got.GoVersion)
	assert.Equal(t, runtime.GOOS, got.OS)
	assert.Equal(t, runtime.GOARCH, got.Architecture)

	_, err := uuid.Parse(got.EventID)
	require.NoError(t, err)

	_, err = time.Parse(time.RFC3339, got.Timestamp)
	require.NoError(t, err)
}

func TestSendTelemetryData_DefaultValues(t *testing.T) {
	server, ch := newTelemetryServer(t)

	// Empty values must fall back to the defaults.
	sendTelemetryData("", "", server.URL)

	require.Len(t, ch, 1)

	got := <-ch

	assert.Equal(t, defaultAppName, got.ServiceName)
	assert.Equal(t, "unknown", got.ServiceVersion)
	assert.Equal(t, telemetrySource, got.Source)
	assert.Equal(t, 0, got.RawDataSize)
}

func TestSendToEndpoint(t *testing.T) {
	var received []TelemetryData

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data TelemetryData

		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&data))

		received = append(received, data)

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	closedServer := httptest.NewServer(http.NotFoundHandler())
	closedURL := closedServer.URL
	closedServer.Close()

	data := TelemetryData{EventID: "event-1", Source: "gofr-framework", ServiceName: "app"}

	tests := []struct {
		desc        string
		endpoint    string
		expReceived []TelemetryData
	}{
		{desc: "payload delivered", endpoint: server.URL, expReceived: []TelemetryData{data}},
		{desc: "malformed endpoint is ignored", endpoint: "://bad-endpoint", expReceived: nil},
		{desc: "unreachable endpoint is ignored", endpoint: closedURL, expReceived: nil},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			received = nil

			sendToEndpoint(&data, tc.endpoint)

			assert.Equal(t, tc.expReceived, received)
		})
	}
}
