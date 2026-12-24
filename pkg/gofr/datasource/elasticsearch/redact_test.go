package elasticsearch

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func Test_redactAddresses(t *testing.T) {
	in := []string{
		"http://elastic:s3cret@es1:9200",
		"https://es2:9200?api_key=s3cret",
		"http://localhost:9200",
		"://a:s3cret@bad",
		"http://app:pa/ss@es3:9200",
		"http://app:pa%zz@es4:9200",
		"http://app:pa#ss@es5:9200",
		"http://app:12#ss@es6:9200",
		"http://app:pa@ss@es7:9200",
		"http://tok3n@es8:9200",
	}

	got := redactAddresses(in)

	assert.Equal(t, []string{
		"http://elastic:REDACTED@es1:9200",
		"https://es2:9200?REDACTED",
		"http://localhost:9200",
		"://a:REDACTED@bad",
		"http://app:REDACTED@es3:9200",
		"http://app:REDACTED@es4:9200",
		"http://app:REDACTED@es5:9200",
		"http://app:REDACTED@es6:9200",
		"http://app:REDACTED@es7:9200",
		"http://REDACTED@es8:9200",
	}, got)

	for _, secret := range []string{"s3cret", "pa/ss", "pa%zz", "pa#ss", "pa@ss", "12#", "tok3n"} {
		assert.NotContains(t, strings.Join(got, " "), secret)
	}

	assert.Equal(t, "http://elastic:s3cret@es1:9200", in[0], "input must not be modified")
	assert.Nil(t, redactAddresses(nil))
}

func newRedactionTestServer(t *testing.T) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		_, _ = w.Write([]byte(`{"cluster_name": "test-cluster", "version": {"number": "8.0.0"}}`))
	}))

	t.Cleanup(server.Close)

	return server
}

func TestClient_HealthCheck_RedactsAddresses(t *testing.T) {
	server := newRedactionTestServer(t)
	addr := "http://elastic:s3cret@" + strings.TrimPrefix(server.URL, "http://")

	ctrl := gomock.NewController(t)
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)

	mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Logf(gomock.Any(), gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().NewHistogram(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	client := New(Config{Addresses: []string{addr}, Username: "elastic", Password: "s3cret"})
	client.UseLogger(mockLogger)
	client.UseMetrics(mockMetrics)
	client.Connect()

	require.NotNil(t, client.client)

	res, err := client.HealthCheck(t.Context())
	require.NoError(t, err)

	h := res.(*Health)
	assert.Equal(t, []string{"http://elastic:REDACTED@" + strings.TrimPrefix(server.URL, "http://")}, h.Details["addresses"])
	assert.Equal(t, "elastic", h.Details["username"])
}

func TestClient_Connect_RedactsAddresses(t *testing.T) {
	server := newRedactionTestServer(t)
	addr := "http://elastic:s3cret@" + strings.TrimPrefix(server.URL, "http://")

	ctrl := gomock.NewController(t)
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)

	var logged []string

	record := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }

	mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any()).Do(record).AnyTimes()
	mockLogger.EXPECT().Logf(gomock.Any(), gomock.Any()).Do(record).AnyTimes()
	mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).Do(record).AnyTimes()
	mockMetrics.EXPECT().NewHistogram(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	client := New(Config{Addresses: []string{addr}, Username: "elastic", Password: "s3cret"})
	client.UseLogger(mockLogger)
	client.UseMetrics(mockMetrics)

	client.Connect()

	require.NotEmpty(t, logged)

	for _, line := range logged {
		assert.NotContains(t, line, "s3cret")
	}
}

// es.NewClient wraps url.Parse's error, which quotes the raw address; the old code logged it verbatim.
func TestClient_Connect_RedactsAddressesInParseError(t *testing.T) {
	tests := []struct {
		desc  string
		addr  string
		leaks []string
	}{
		{"slash", "http://app:pa/ss@es:9200", []string{"pa/ss", ":pa\""}},
		{"percent", "http://app:pa%zz@es:9200", []string{"pa%zz", "%zz"}},
		{"hash", "http://app:pa#ss@es:9200", []string{"pa#ss", ":pa\""}},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockLogger := NewMockLogger(ctrl)
			mockMetrics := NewMockMetrics(ctrl)

			var logged []string

			record := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }

			mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any()).Do(record).AnyTimes()
			mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).Do(record).AnyTimes()
			mockMetrics.EXPECT().NewHistogram(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

			client := New(Config{Addresses: []string{tc.addr}})
			client.UseLogger(mockLogger)
			client.UseMetrics(mockMetrics)

			client.Connect()

			require.NotEmpty(t, logged)

			joined := strings.Join(logged, "\n")
			assert.Contains(t, joined, "app:REDACTED")

			for _, leak := range tc.leaks {
				assert.NotContains(t, joined, leak)
			}
		})
	}
}
