package service

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

func TestHTTPService_HealthCheck(t *testing.T) {
	service, server, metrics := initializeTest(t, "alive", http.StatusOK)
	defer server.Close()

	metrics.EXPECT().RecordHistogram(gomock.Any(), "app_http_service_response", gomock.Any(), "path", server.URL,
		"method", http.MethodGet, "status", fmt.Sprintf("%v", http.StatusOK)).Times(1)

	// when params value is of type []string then last value is sent in request
	resp := service.HealthCheck(t.Context())

	assert.Equal(t, &Health{Status: serviceUp, Details: map[string]any{"host": server.URL[7:]}},
		resp, "TEST[%d], Failed.\n%s")
}

func TestHTTPService_HealthCheckCustomURL(t *testing.T) {
	service, server, metrics := initializeTest(t, "ready", http.StatusOK)
	defer server.Close()

	metrics.EXPECT().RecordHistogram(gomock.Any(), "app_http_service_response", gomock.Any(), "path", server.URL,
		"method", http.MethodGet, "status", fmt.Sprintf("%v", http.StatusOK)).Times(1)

	// when params value is of type []string then last value is sent in request
	resp := service.HealthCheck(t.Context())

	assert.Equal(t, &Health{Status: serviceUp, Details: map[string]any{"host": server.URL[7:]}},
		resp, "TEST[%d], Failed.\n%s")
}

func TestHTTPService_HealthCheckErrorResponse(t *testing.T) {
	ctrl := gomock.NewController(t)
	metrics := NewMockMetrics(ctrl)

	metrics.EXPECT().RecordHistogram(gomock.Any(), "app_http_service_response", gomock.Any(), "path", gomock.Any(),
		"method", http.MethodGet, "status", fmt.Sprintf("%v", http.StatusServiceUnavailable))

	service := NewHTTPService("http://test", logging.NewMockLogger(logging.INFO), metrics)

	// when params value is of type []string then last value is sent in request
	resp := service.HealthCheck(t.Context())

	body, _ := json.Marshal(&resp)

	assert.Contains(t, string(body), `{"status":"DOWN","details":{"error":"Get \"http://test/.well-known/alive\"`)
}

func TestHTTPService_HealthCheckDifferentStatusCode(t *testing.T) {
	service, server, metrics := initializeTest(t, "bad-request", http.StatusBadRequest)
	defer server.Close()

	metrics.EXPECT().RecordHistogram(gomock.Any(), "app_http_service_response", gomock.Any(), "path", server.URL,
		"method", http.MethodGet, "status", fmt.Sprintf("%v", http.StatusBadRequest)).AnyTimes()

	// when params value is of type []string then last value is sent in request
	resp := service.HealthCheck(t.Context())

	assert.Equal(t, &Health{Status: serviceDown,
		Details: map[string]any{"host": server.URL[7:], "error": serviceDownReason}},
		resp, "TEST[%d], Failed.\n%s")
}

func TestHTTPService_HealthCheckTimeout(t *testing.T) {
	ctrl := gomock.NewController(t)
	metrics := NewMockMetrics(ctrl)

	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/.well-known/alive", r.URL.Path)

		// Never answer: block until the client gives up at its 1s health timeout and
		// drops the connection. A fixed time.Sleep(1 * time.Second) raced that same
		// deadline, and a 200 sometimes won (flaky in CI).
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	defer server.Close()

	metrics.EXPECT().RecordHistogram(gomock.Any(), "app_http_service_response", gomock.Any(), "path", server.URL,
		"method", http.MethodGet, "status", fmt.Sprintf("%v", http.StatusServiceUnavailable)).AnyTimes()

	log := testutil.StdoutOutputForFunc(func() {
		service := NewHTTPService(server.URL, logging.NewMockLogger(logging.INFO), metrics,
			&HealthConfig{HealthEndpoint: ".well-known/alive", Timeout: 1})

		resp := service.HealthCheck(t.Context())

		assert.Equal(t, &Health{Status: serviceDown,
			Details: map[string]any{"error": "Get \"" + server.URL + "/.well-known/alive\": context deadline exceeded"}},
			resp, "TEST[%d], Failed.\n%s")
	})

	assert.Contains(t, log, "context deadline exceeded")
}

func initializeTest(t *testing.T, urlSuffix string, statusCode int) (HTTP, *httptest.Server, *MockMetrics) {
	t.Helper()

	ctrl := gomock.NewController(t)
	metrics := NewMockMetrics(ctrl)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/.well-known/"+urlSuffix, r.URL.Path)

		if statusCode == http.StatusOK {
			_, _ = w.Write([]byte(`{"data":"UP"}`))
		}

		w.WriteHeader(statusCode)
	}))

	service := NewHTTPService(server.URL, logging.NewMockLogger(logging.INFO), metrics,
		&HealthConfig{HealthEndpoint: ".well-known/" + urlSuffix})

	return service, server, metrics
}
