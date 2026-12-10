package nats

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"gofr.dev/pkg/gofr/datasource"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

const credentialedServer = "nats://app:s3cret@nats:4222"

func Test_redactServerURL(t *testing.T) {
	tests := []struct {
		desc string
		in   string
		want string
	}{
		{"user and password", "nats://app:s3cret@nats:4222", "nats://REDACTED@nats:4222"},
		{"token", "nats://tok3n@nats:4222", "nats://REDACTED@nats:4222"},
		{
			"server list", "nats://a:p1@n1:4222, nats://b:p2@n2:4222",
			"nats://REDACTED@n1:4222,nats://REDACTED@n2:4222",
		},
		{"schemeless", "app:s3cret@nats:4222", "REDACTED@nats:4222"},
		{"unparsable userinfo", "nats://a:p%zz@h:4222", "nats://REDACTED@h:4222"},
		{"query", "nats://nats:4222?token=s3cret", "nats://nats:4222?REDACTED"},
		{"no userinfo", "nats://localhost:4222", "nats://localhost:4222"},
		{"no userinfo list", "nats://n1:4222, nats://n2:4222", "nats://n1:4222, nats://n2:4222"},
		{"empty", "", ""},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			got := redactServerURL(tc.in)

			assert.Equal(t, tc.want, got)
			assert.NotContains(t, got, "s3cret")
			assert.NotContains(t, got, "p1@")
			assert.NotContains(t, got, "p2@")
		})
	}
}

func TestConnectionManager_Health_RedactsCredentials(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockConn := NewMockConnInterface(ctrl)
	cm := &ConnectionManager{conn: mockConn, config: &Config{Server: credentialedServer}}

	mockConn.EXPECT().Status().Return(nats.CONNECTED)
	assert.Equal(t, "nats://REDACTED@nats:4222", cm.Health().Details["server"])

	mockConn.EXPECT().Status().Return(nats.CLOSED)

	health := cm.Health()
	assert.Equal(t, datasource.StatusDown, health.Status)
	assert.Equal(t, "nats://REDACTED@nats:4222", health.Details["server"])
}

func TestConnectionManager_Connect_RedactsCredentials(t *testing.T) {
	tests := []struct {
		name      string
		connectOK bool
	}{
		{"connect fails", false},
		{"connect succeeds", true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			connector := NewMockNATSConnector(ctrl)
			creator := NewMockJetStreamCreator(ctrl)
			conn := NewMockConnInterface(ctrl)

			if tc.connectOK {
				connector.EXPECT().Connect(credentialedServer, gomock.Any()).Return(conn, nil)
				creator.EXPECT().New(conn).Return(NewMockJetStream(ctrl), nil)
			} else {
				connector.EXPECT().Connect(credentialedServer, gomock.Any()).Return(nil, errConnectionError)
			}

			var out string

			stderr := testutil.StderrOutputForFunc(func() {
				out = testutil.StdoutOutputForFunc(func() {
					cm := NewConnectionManager(&Config{Server: credentialedServer},
						logging.NewMockLogger(logging.DEBUG), connector, creator)

					_ = cm.Connect()
				})
			})

			assert.Contains(t, out+stderr, "nats://REDACTED@nats:4222")
			assert.NotContains(t, out+stderr, "s3cret")
		})
	}
}

func TestClient_Connect_RedactsCredentials(t *testing.T) {
	ctrl := gomock.NewController(t)
	connector := NewMockNATSConnector(ctrl)
	creator := NewMockJetStreamCreator(ctrl)
	conn := NewMockConnInterface(ctrl)
	done := make(chan struct{})

	gomock.InOrder(
		connector.EXPECT().Connect(credentialedServer, gomock.Any()).Return(nil, errConnectionError),
		connector.EXPECT().Connect(credentialedServer, gomock.Any()).Return(conn, nil),
		creator.EXPECT().New(conn).DoAndReturn(func(ConnInterface) (jetstream.JetStream, error) {
			close(done)

			return NewMockJetStream(ctrl), nil
		}),
	)

	var (
		err error
		out string
	)

	stderr := testutil.StderrOutputForFunc(func() {
		out = testutil.StdoutOutputForFunc(func() {
			client := &Client{
				Config: &Config{
					Server:   credentialedServer,
					Stream:   StreamConfig{Stream: "test-stream", Subjects: []string{"test-subject"}},
					Consumer: "test-consumer",
				},
				logger:           logging.NewMockLogger(logging.DEBUG),
				natsConnector:    connector,
				jetStreamCreator: creator,
			}

			err = client.Connect()

			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("background retry did not reconnect")
			}
		})
	})

	require.ErrorIs(t, err, errConnectionError)
	assert.Contains(t, stderr, "failed to connect to NATS server at nats://REDACTED@nats:4222")
	assert.NotContains(t, out+stderr, "s3cret")
}
