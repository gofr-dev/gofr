package nats

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func Test_redactServerURL(t *testing.T) {
	tests := []struct {
		desc string
		in   string
		want string
	}{
		{"user and password", "nats://app:s3cret@nats:4222", "nats://app:REDACTED@nats:4222"},
		{"password with slash", "nats://app:pa/ss@nats:4222", "nats://app:REDACTED@nats:4222"},
		{"password with percent", "nats://app:pa%zz@nats:4222", "nats://app:REDACTED@nats:4222"},
		{"password with hash", "nats://app:pa#ss@nats:4222", "nats://app:REDACTED@nats:4222"},
		{"password with hash and numeric start", "nats://app:12#ss@nats:4222", "nats://app:REDACTED@nats:4222"},
		{"password with at sign", "nats://app:pa@ss@nats:4222", "nats://app:REDACTED@nats:4222"},
		{"schemeless password with slash", "app:pa/ss@nats:4222", "app:REDACTED@nats:4222"},
		{
			"server list with unparsable password", "nats://ok:4222, nats://a:pa/ss@n1:4222, nats://b:pa#ss@n2:4222",
			"nats://ok:4222,nats://a:REDACTED@n1:4222,nats://b:REDACTED@n2:4222",
		},
		{"token", "nats://tok3n@nats:4222", "nats://REDACTED@nats:4222"},
		{
			"server list", "nats://a:p1@n1:4222, nats://b:p2@n2:4222",
			"nats://a:REDACTED@n1:4222,nats://b:REDACTED@n2:4222",
		},
		{"schemeless", "app:s3cret@nats:4222", "app:REDACTED@nats:4222"},
		{"schemeless token", "tok3n@nats:4222", "REDACTED@nats:4222"},
		{"unparsable userinfo", "nats://a:p%zz@h:4222", "nats://a:REDACTED@h:4222"},
		{"password with query", "nats://app:s3cret@nats:4222?x=s3cret", "nats://app:REDACTED@nats:4222?REDACTED"},
		{"query", "nats://nats:4222?token=s3cret", "nats://nats:4222?REDACTED"},
		{"no userinfo", "nats://localhost:4222", "nats://localhost:4222"},
		{"no userinfo list", "nats://n1:4222, nats://n2:4222", "nats://n1:4222, nats://n2:4222"},
		{"empty", "", ""},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			got := redactServerURL(tc.in)

			assert.Equal(t, tc.want, got)

			for _, secret := range []string{"s3cret", "p1@", "p2@", "pa/ss", "pa%zz", "pa#ss", "pa@ss", "12#", "tok3n"} {
				assert.NotContains(t, got, secret)
			}
		})
	}
}

func Test_ClientHealthCheck_RedactsCredentials(t *testing.T) {
	const server = "nats://app:s3cret@nats:4222"

	tests := []struct {
		desc    string
		infoErr error
	}{
		{"up", nil},
		{"down", errConnectionFailed},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockJS := NewMockJts(ctrl)
			mockLogger := NewMockLogger(ctrl)

			if tc.infoErr != nil {
				mockJS.EXPECT().AccountInfo().Return(nil, tc.infoErr)
			} else {
				mockJS.EXPECT().AccountInfo().Return(&nats.AccountInfo{}, nil)
			}

			mockLogger.EXPECT().Debug(gomock.Any()).Do(func(log *Log) {
				assert.NotContains(t, log.Value, "s3cret")
				assert.Contains(t, log.Value, "nats://app:REDACTED@nats:4222")
			}).Times(1)

			cl := Client{js: mockJS, logger: mockLogger, configs: &Configs{Server: server, Bucket: "b"}}

			val, _ := cl.HealthCheck(context.Background())

			assert.Equal(t, "nats://app:REDACTED@nats:4222", val.(*Health).Details["url"])
		})
	}
}

func Test_ClientConnect_RedactsCredentials(t *testing.T) {
	servers := map[string]func(t *testing.T) string{
		"connection fails":     closedServerAddress,
		"bucket creation fail": startFakeNATSServer,
	}

	for desc, server := range servers {
		t.Run(desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockLogger := NewMockLogger(ctrl)
			mockMetrics := NewMockMetrics(ctrl)

			var logged []string

			record := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }

			mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any(), gomock.Any()).Do(record).AnyTimes()
			mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
			mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).Do(record).AnyTimes()
			mockMetrics.EXPECT().NewHistogram(gomock.Any(), gomock.Any(), gomock.Any())

			// "invalid bucket!" makes bucket creation fail on the fake server, after the connect log line.
			addr := server(t)
			withCreds := "nats://app:s3cret@" + addr[len("nats://"):]

			cl := New(Configs{Server: withCreds, Bucket: "invalid bucket!"})
			cl.UseLogger(mockLogger)
			cl.UseMetrics(mockMetrics)

			cl.Connect()

			if cl.conn != nil {
				t.Cleanup(cl.conn.Close)
			}

			require.NotEmpty(t, logged)

			for _, line := range logged {
				assert.NotContains(t, line, "s3cret")
			}
		})
	}
}

// nats.Connect returns url.Parse's error, which quotes the raw URL; the old code logged it verbatim.
func Test_ClientConnect_RedactsCredentialsInParseError(t *testing.T) {
	tests := []struct {
		desc   string
		server string
		leaks  []string
	}{
		{"slash", "nats://app:pa/ss@nats:4222", []string{"pa/ss", ":pa\""}},
		{"percent", "nats://app:pa%zz@nats:4222", []string{"pa%zz", "%zz"}},
		{"hash", "nats://app:pa#ss@nats:4222", []string{"pa#ss", ":pa\""}},
		{"list", "nats://ok:4222, nats://app:pa/ss@nats:4222", []string{"pa/ss", ":pa\""}},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockLogger := NewMockLogger(ctrl)
			mockMetrics := NewMockMetrics(ctrl)

			var logged []string

			record := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }

			mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any(), gomock.Any()).Do(record).AnyTimes()
			mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).Do(record).AnyTimes()
			mockMetrics.EXPECT().NewHistogram(gomock.Any(), gomock.Any(), gomock.Any())

			cl := New(Configs{Server: tc.server, Bucket: "b"})
			cl.UseLogger(mockLogger)
			cl.UseMetrics(mockMetrics)

			cl.Connect()

			require.NotEmpty(t, logged)

			joined := strings.Join(logged, "\n")
			assert.Contains(t, joined, "app:REDACTED")

			for _, leak := range tc.leaks {
				assert.NotContains(t, joined, leak)
			}
		})
	}
}
