package kafka

import (
	"context"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/datasource/pubsub"
	"gofr.dev/pkg/gofr/logging"
)

func TestKafkaClient_retryConnect_ContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	k := &kafkaClient{config: Config{Brokers: []string{"localhost:9092"}}}

	// A canceled context makes retryConnect return before its first retry tick.
	k.retryConnect(ctx)

	assert.Nil(t, k.conn)
}

func TestSetupDialer(t *testing.T) {
	missingCA := filepath.Join(t.TempDir(), "missing-ca.pem")

	tests := []struct {
		desc    string
		config  Config
		expErr  error
		expSASL bool
		expTLS  bool
	}{
		{
			desc:   "plaintext dialer",
			config: Config{SecurityProtocol: protocolPlainText},
		},
		{
			desc:    "SASL plaintext with plain mechanism",
			config:  Config{SecurityProtocol: protocolSASL, SASLMechanism: "PLAIN", SASLUser: "u", SASLPassword: "p"},
			expSASL: true,
		},
		{
			desc:   "SASL with unsupported mechanism",
			config: Config{SecurityProtocol: protocolSASL, SASLMechanism: "UNKNOWN"},
			expErr: errUnsupportedSASLMechanism,
		},
		{
			desc:   "SSL with insecure skip verify",
			config: Config{SecurityProtocol: protocolSSL, TLS: TLSConfig{InsecureSkipVerify: true}},
			expTLS: true,
		},
		{
			desc: "SASL SSL with plain mechanism",
			config: Config{SecurityProtocol: protocolSASLSSL, SASLMechanism: "PLAIN", SASLUser: "u", SASLPassword: "p",
				TLS: TLSConfig{InsecureSkipVerify: true}},
			expSASL: true,
			expTLS:  true,
		},
		{
			desc:    "lowercase sasl_plaintext",
			config:  Config{SecurityProtocol: "sasl_plaintext", SASLMechanism: "PLAIN", SASLUser: "u", SASLPassword: "p"},
			expSASL: true,
		},
		{
			desc:   "lowercase ssl",
			config: Config{SecurityProtocol: "ssl", TLS: TLSConfig{InsecureSkipVerify: true}},
			expTLS: true,
		},
		{
			desc: "lowercase sasl_ssl",
			config: Config{SecurityProtocol: "sasl_ssl", SASLMechanism: "PLAIN", SASLUser: "u", SASLPassword: "p",
				TLS: TLSConfig{InsecureSkipVerify: true}},
			expSASL: true,
			expTLS:  true,
		},
		{
			desc: "mixed-case Sasl_Ssl",
			config: Config{SecurityProtocol: "Sasl_Ssl", SASLMechanism: "PLAIN", SASLUser: "u", SASLPassword: "p",
				TLS: TLSConfig{InsecureSkipVerify: true}},
			expSASL: true,
			expTLS:  true,
		},
		{
			desc:   "lowercase sasl_plaintext with unsupported mechanism",
			config: Config{SecurityProtocol: "sasl_plaintext", SASLMechanism: "UNKNOWN"},
			expErr: errUnsupportedSASLMechanism,
		},
		{
			desc:   "lowercase plaintext",
			config: Config{SecurityProtocol: "plaintext"},
		},
		{
			desc:   "SSL with unreadable CA file",
			config: Config{SecurityProtocol: protocolSSL, TLS: TLSConfig{CACertFile: missingCA}},
			expErr: errCACertFileRead,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			dialer, err := setupDialer(&tc.config)

			require.ErrorIs(t, err, tc.expErr)
			assert.Equal(t, tc.expErr == nil, dialer != nil)
			assert.Equal(t, tc.expSASL, dialer != nil && dialer.SASLMechanism != nil)
			assert.Equal(t, tc.expTLS, dialer != nil && dialer.TLS != nil)
		})
	}
}

// Anything validateConfigs accepts must be applied by setupDialer, whatever the casing of the protocol.
func TestValidateConfigs_LowercaseProtocolAppliesSASLAndTLS(t *testing.T) {
	tests := []struct {
		protocol string
		expSASL  bool
		expTLS   bool
	}{
		{protocol: "sasl_plaintext", expSASL: true},
		{protocol: "ssl", expTLS: true},
		{protocol: "sasl_ssl", expSASL: true, expTLS: true},
	}

	for _, tc := range tests {
		t.Run(tc.protocol, func(t *testing.T) {
			conf := Config{
				Brokers:          []string{"localhost:9092"},
				BatchSize:        1,
				BatchBytes:       1,
				BatchTimeout:     1,
				SecurityProtocol: tc.protocol,
				SASLMechanism:    "PLAIN",
				SASLUser:         "u",
				SASLPassword:     "p",
				TLS:              TLSConfig{InsecureSkipVerify: true},
			}

			require.NoError(t, validateConfigs(&conf))

			dialer, err := setupDialer(&conf)

			require.NoError(t, err)
			assert.Equal(t, tc.expSASL, dialer.SASLMechanism != nil)
			assert.Equal(t, tc.expTLS, dialer.TLS != nil)
		})
	}
}

func TestKafkaClient_reconnectAdminLocked_DialerSetupError(t *testing.T) {
	existing := &multiConn{}

	k := &kafkaClient{
		config: Config{Brokers: []string{"localhost:9092"}, SecurityProtocol: protocolSASL, SASLMechanism: "UNKNOWN"},
		conn:   existing,
		logger: logging.NewMockLogger(logging.DEBUG),
	}

	err := k.reconnectAdminLocked(t.Context())

	require.ErrorIs(t, err, errUnsupportedSASLMechanism)
	assert.Same(t, existing, k.conn)
	assert.Nil(t, k.dialer)
}

func TestConnectToBrokers(t *testing.T) {
	reachable := newClosingListener(t).String()
	unreachable := net.JoinHostPort("127.0.0.1", "0")

	tests := []struct {
		desc     string
		brokers  []string
		expErr   error
		expConns int
	}{
		{desc: "no brokers", expErr: errBrokerNotProvided},
		{desc: "all brokers unreachable", brokers: []string{unreachable}, expErr: errFailedToConnectBrokers},
		{desc: "one of two brokers reachable", brokers: []string{unreachable, reachable}, expConns: 1},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			conns, err := connectToBrokers(t.Context(), tc.brokers, &kafka.Dialer{Timeout: 5 * time.Second},
				logging.NewMockLogger(logging.DEBUG))

			t.Cleanup(func() { _ = (&multiConn{conns: conns}).Close() })

			require.ErrorIs(t, err, tc.expErr)
			assert.Len(t, conns, tc.expConns)
		})
	}
}

func TestKafkaClient_readMessages_NoMessages(t *testing.T) {
	expired, cancelExpired := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancelExpired()

	tests := []struct {
		desc      string
		ctx       context.Context
		limit     int
		expResult []byte
	}{
		{desc: "zero limit reads nothing", ctx: t.Context(), limit: 0},
		{desc: "deadline exceeded is treated as end of messages", ctx: expired, limit: 5},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			reader := kafka.NewReader(kafka.ReaderConfig{
				Brokers: []string{net.JoinHostPort("127.0.0.1", "0")},
				Topic:   "test-topic",
			})

			t.Cleanup(func() { _ = reader.Close() })

			k := &kafkaClient{}

			result, err := k.readMessages(tc.ctx, reader, tc.limit)

			require.NoError(t, err)
			assert.Equal(t, tc.expResult, result)
		})
	}
}

// warnRecorder is a logger with Warnf that keeps the formatted WARN lines.
type warnRecorder struct {
	logging.Logger
	warns []string
}

func (w *warnRecorder) Warnf(format string, args ...any) {
	w.warns = append(w.warns, fmt.Sprintf(format, args...))
}

// errorRecorder has only the pubsub.Logger methods, so no Warnf, and keeps the formatted ERROR lines.
type errorRecorder struct {
	pubsub.Logger
	errs []string
}

func (e *errorRecorder) Errorf(format string, args ...any) {
	e.errs = append(e.errs, fmt.Sprintf(format, args...))
}

// deadlineConn is a connection that, like *kafka.Conn, has SetDeadline.
type deadlineConn struct {
	*MockConnection
	deadlines []time.Time
}

func (d *deadlineConn) SetDeadline(t time.Time) error {
	d.deadlines = append(d.deadlines, t)

	return nil
}

func isSecure(d *kafka.Dialer) bool {
	return d.TLS != nil || d.SASLMechanism != nil
}

// stubDialByProtocol replaces connectToBrokers: a dial with TLS or SASL returns secure, a plain one
// returns plain, and a nil connection makes that dial fail. It returns the dialers used, in order.
func stubDialByProtocol(t *testing.T, secure, plain Connection) *[]*kafka.Dialer {
	t.Helper()

	original := connectToBrokers

	t.Cleanup(func() { connectToBrokers = original })

	dialers := &[]*kafka.Dialer{}

	connectToBrokers = func(_ context.Context, _ []string, d *kafka.Dialer, _ pubsub.Logger) ([]Connection, error) {
		*dialers = append(*dialers, d)

		conn := plain
		if isSecure(d) {
			conn = secure
		}

		if conn == nil {
			return nil, errFailedToConnectBrokers
		}

		return []Connection{conn}, nil
	}

	return dialers
}

// answeringConn is a connection to a broker that answers requests.
func answeringConn(ctrl *gomock.Controller) *MockConnection {
	conn := NewMockConnection(ctrl)
	conn.EXPECT().Controller().Return(kafka.Broker{Host: "broker", Port: 9092}, nil).AnyTimes()
	conn.EXPECT().Close().Return(nil).AnyTimes()

	return conn
}

func secureConfig(protocol string) Config {
	return Config{
		Brokers:          []string{"localhost:9092"},
		ConsumerGroupID:  "consumer",
		BatchSize:        1,
		BatchBytes:       1,
		BatchTimeout:     1,
		SecurityProtocol: protocol,
		SASLMechanism:    "PLAIN",
		SASLUser:         "u",
		SASLPassword:     "p",
		TLS:              TLSConfig{InsecureSkipVerify: true},
	}
}

func TestKafkaClient_initialize_FallsBackToPlaintext(t *testing.T) {
	unreadableCA := secureConfig("ssl")
	unreadableCA.TLS.CACertFile = filepath.Join(t.TempDir(), "missing-ca.pem")

	unknownMechanism := secureConfig("sasl_plaintext")
	unknownMechanism.SASLMechanism = "UNKNOWN"

	tests := []struct {
		desc     string
		config   Config
		expDials int
		expWarn  string
	}{
		{desc: "ssl", config: secureConfig("ssl"), expDials: 2, expWarn: "'ssl' could not connect with SSL ("},
		{desc: "sasl_plaintext", config: secureConfig("sasl_plaintext"), expDials: 2,
			expWarn: "'sasl_plaintext' could not connect with SASL_PLAINTEXT ("},
		{desc: "sasl_ssl", config: secureConfig("sasl_ssl"), expDials: 2, expWarn: "'sasl_ssl' could not connect with SASL_SSL ("},
		{desc: "Sasl_Ssl", config: secureConfig("Sasl_Ssl"), expDials: 2, expWarn: "'Sasl_Ssl' could not connect with SASL_SSL ("},
		// These settings were never read for a lowercase protocol, so they must not stop the client either.
		{desc: "unreadable CA file", config: unreadableCA, expDials: 1, expWarn: errCACertFileRead.Error()},
		{desc: "unknown SASL mechanism", config: unknownMechanism, expDials: 1, expWarn: errUnsupportedSASLMechanism.Error()},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			dialers := stubDialByProtocol(t, nil, answeringConn(gomock.NewController(t)))
			logger := &warnRecorder{Logger: logging.NewMockLogger(logging.DEBUG)}
			k := &kafkaClient{config: tc.config, logger: logger}

			require.NoError(t, k.initialize(t.Context()))

			t.Cleanup(func() { _ = k.Close() })

			assert.Len(t, *dialers, tc.expDials)
			assert.False(t, isSecure(k.dialer))
			require.Len(t, logger.warns, 1)
			assert.Contains(t, logger.warns[0], tc.expWarn)
			assert.Contains(t, logger.warns[0], "falling back to plaintext")
		})
	}
}

// After a fallback every connection must be plaintext, or publish, subscribe and Query would still fail.
func TestKafkaClient_initialize_FallbackDialerIsUsedEverywhere(t *testing.T) {
	stubDialByProtocol(t, nil, answeringConn(gomock.NewController(t)))

	k := &kafkaClient{config: secureConfig("sasl_ssl"), logger: logging.NewMockLogger(logging.DEBUG)}

	require.NoError(t, k.initialize(t.Context()))

	t.Cleanup(func() { _ = k.Close() })

	writer, ok := k.writer.(*kafka.Writer)
	require.True(t, ok)

	transport, ok := writer.Transport.(*kafka.Transport)
	require.True(t, ok)
	assert.Nil(t, transport.TLS)
	assert.Nil(t, transport.SASL)

	groupReader, ok := k.getNewReader("orders").(*kafka.Reader)
	require.True(t, ok)

	t.Cleanup(func() { _ = groupReader.Close() })

	queryReader, err := k.createReader("orders", 0)
	require.NoError(t, err)

	t.Cleanup(func() { _ = queryReader.Close() })

	assert.False(t, isSecure(k.dialer))
	assert.Same(t, k.dialer, k.conn.dialer)
	assert.Same(t, k.dialer, groupReader.Config().Dialer)
	assert.Same(t, k.dialer, queryReader.Config().Dialer)
}

func TestKafkaClient_initialize_NoFallback(t *testing.T) {
	tests := []struct {
		desc       string
		protocol   string
		secureDial bool
		expErr     error
		expSecure  bool
	}{
		{desc: "uppercase SSL fails", protocol: protocolSSL, expErr: errFailedToConnectBrokers, expSecure: true},
		{desc: "uppercase SASL_PLAINTEXT fails", protocol: protocolSASL, expErr: errFailedToConnectBrokers, expSecure: true},
		{desc: "uppercase SASL_SSL fails", protocol: protocolSASLSSL, expErr: errFailedToConnectBrokers, expSecure: true},
		{desc: "lowercase ssl connects", protocol: "ssl", secureDial: true, expSecure: true},
		{desc: "lowercase sasl_ssl connects", protocol: "sasl_ssl", secureDial: true, expSecure: true},
		{desc: "lowercase plaintext connects", protocol: "plaintext"},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			var secure Connection
			if tc.secureDial {
				secure = answeringConn(ctrl)
			}

			// The plain dial would succeed, so a wrong fallback shows up as a second dial.
			dialers := stubDialByProtocol(t, secure, answeringConn(ctrl))
			logger := &warnRecorder{Logger: logging.NewMockLogger(logging.DEBUG)}
			k := &kafkaClient{config: secureConfig(tc.protocol), logger: logger}

			err := k.initialize(t.Context())

			t.Cleanup(func() { _ = k.Close() })

			require.ErrorIs(t, err, tc.expErr)
			require.Len(t, *dialers, 1)
			assert.Equal(t, tc.expSecure, isSecure((*dialers)[0]))
			assert.Empty(t, logger.warns)
		})
	}
}

// A plaintext dial to a TLS listener opens a TCP connection, so it must not count as connected.
func TestKafkaClient_initialize_PlaintextNotAnswered(t *testing.T) {
	missingCA := secureConfig("ssl")
	missingCA.TLS.CACertFile = filepath.Join(t.TempDir(), "missing-ca.pem")

	tests := []struct {
		desc   string
		config Config
		expErr error
	}{
		{desc: "secure dial fails", config: secureConfig("ssl"), expErr: errFailedToConnectBrokers},
		{desc: "dialer setup fails", config: missingCA, expErr: errCACertFileRead},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			conn := NewMockConnection(gomock.NewController(t))
			conn.EXPECT().Controller().Return(kafka.Broker{}, io.EOF)
			conn.EXPECT().Close().Return(nil)

			stubDialByProtocol(t, nil, conn)

			logger := &warnRecorder{Logger: logging.NewMockLogger(logging.DEBUG)}
			k := &kafkaClient{config: tc.config, logger: logger}

			require.ErrorIs(t, k.initialize(t.Context()), tc.expErr)
			assert.Nil(t, k.conn)
			assert.Nil(t, k.dialer)
			assert.Nil(t, k.writer)
			assert.Empty(t, logger.warns)
		})
	}
}

func TestKafkaClient_dialPlaintext_BoundsTheCheck(t *testing.T) {
	conn := &deadlineConn{MockConnection: answeringConn(gomock.NewController(t))}

	stubDialByProtocol(t, nil, conn)

	k := &kafkaClient{config: secureConfig("ssl"), logger: logging.NewMockLogger(logging.DEBUG)}

	_, err := k.dialPlaintext(t.Context())

	require.NoError(t, err)
	require.Len(t, conn.deadlines, 2)
	assert.WithinDuration(t, time.Now().Add(defaultRetryTimeout), conn.deadlines[0], defaultRetryTimeout/2)
	assert.True(t, conn.deadlines[1].IsZero(), "the deadline must not outlive the check")
}

func TestKafkaClient_dial_WarnsOnce(t *testing.T) {
	stubDialByProtocol(t, nil, answeringConn(gomock.NewController(t)))

	// Without Warnf the message must still be visible, so it goes to Errorf.
	logger := &errorRecorder{Logger: logging.NewMockLogger(logging.DEBUG)}
	k := &kafkaClient{config: secureConfig("ssl"), logger: logger}

	for range 2 {
		_, err := k.dial(t.Context())
		require.NoError(t, err)
	}

	require.Len(t, logger.errs, 1)
	assert.Contains(t, logger.errs[0], "falling back to plaintext")
}

// levelRecorder keeps the formatted lines per level.
type levelRecorder struct {
	pubsub.Logger
	errs, warns, debugs []string
}

func (l *levelRecorder) Errorf(format string, args ...any) {
	l.errs = append(l.errs, fmt.Sprintf(format, args...))
}

func (l *levelRecorder) Warnf(format string, args ...any) {
	l.warns = append(l.warns, fmt.Sprintf(format, args...))
}

func (l *levelRecorder) Debugf(format string, args ...any) {
	l.debugs = append(l.debugs, fmt.Sprintf(format, args...))
}

// Each dial logs one broker failure through the logger it is given, as the real connectToBrokers does.
func TestKafkaClient_dial_LogLevels(t *testing.T) {
	const (
		secureLine = "failed to connect to broker localhost:9092: secure"
		plainLine  = "failed to connect to broker localhost:9092: plain"
	)

	tests := []struct {
		desc      string
		protocol  string
		secureOK  bool
		plainOK   bool
		expErrs   []string
		expDebugs []string
		expWarns  int
	}{
		{desc: "fallback connects", protocol: "ssl", plainOK: true, expDebugs: []string{plainLine, secureLine}, expWarns: 1},
		{desc: "nothing connects", protocol: "ssl", expErrs: []string{secureLine},
			expDebugs: []string{plainLine, "kafka plaintext fallback not used: " + errFailedToConnectBrokers.Error()}},
		{desc: "secure connects to some brokers", protocol: "ssl", secureOK: true, expErrs: []string{secureLine}},
		{desc: "uppercase value fails", protocol: protocolSSL, expErrs: []string{secureLine}},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			original := connectToBrokers

			t.Cleanup(func() { connectToBrokers = original })

			conn := answeringConn(gomock.NewController(t))

			connectToBrokers = func(_ context.Context, _ []string, d *kafka.Dialer, logger pubsub.Logger) ([]Connection, error) {
				line, ok := plainLine, tc.plainOK
				if isSecure(d) {
					line, ok = secureLine, tc.secureOK
				}

				logger.Errorf("%s", line)

				if !ok {
					return nil, errFailedToConnectBrokers
				}

				return []Connection{conn}, nil
			}

			logger := &levelRecorder{Logger: logging.NewMockLogger(logging.DEBUG)}
			k := &kafkaClient{config: secureConfig(tc.protocol), logger: logger}

			_, _ = k.dial(t.Context())

			assert.Equal(t, tc.expErrs, logger.errs)
			assert.Equal(t, tc.expDebugs, logger.debugs)
			assert.Len(t, logger.warns, tc.expWarns)
		})
	}
}

func TestKafkaClient_reconnectAdminLocked_Fallback(t *testing.T) {
	secureDialer, err := setupDialer(&Config{SecurityProtocol: protocolSSL, TLS: TLSConfig{InsecureSkipVerify: true}})
	require.NoError(t, err)

	tests := []struct {
		desc     string
		dialer   *kafka.Dialer
		expErr   error
		expDials int
		expWarns int
	}{
		{desc: "never connected falls back", expDials: 2, expWarns: 1},
		{desc: "connected securely before does not", dialer: secureDialer, expErr: errFailedToConnectBrokers, expDials: 1},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			dialers := stubDialByProtocol(t, nil, answeringConn(gomock.NewController(t)))
			logger := &warnRecorder{Logger: logging.NewMockLogger(logging.DEBUG)}
			k := &kafkaClient{config: secureConfig("ssl"), dialer: tc.dialer, logger: logger}

			err := k.reconnectAdminLocked(t.Context())

			require.ErrorIs(t, err, tc.expErr)
			assert.Len(t, *dialers, tc.expDials)
			assert.Len(t, logger.warns, tc.expWarns)
			assert.Equal(t, tc.dialer != nil, isSecure(k.dialer))
		})
	}
}

// newSilentListener accepts connections and never answers on them.
func newSilentListener(t *testing.T) string {
	t.Helper()

	lc := net.ListenConfig{}

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			t.Cleanup(func() { _ = conn.Close() })
		}
	}()

	return ln.Addr().String()
}

// kafka-go waits for SASL answers without a limit, so a lowercase value would hang the app at startup.
func TestKafkaClient_dialWith_SilentBrokerDoesNotBlock(t *testing.T) {
	conf := secureConfig("sasl_plaintext")
	conf.Brokers = []string{newSilentListener(t)}

	dialer, err := setupDialer(&conf)
	require.NoError(t, err)

	dialer.Timeout = 100 * time.Millisecond

	k := &kafkaClient{config: conf, logger: logging.NewMockLogger(logging.DEBUG)}
	done := make(chan error, 1)

	go func() {
		_, err := k.dialWith(t.Context(), dialer, k.logger)
		done <- err
	}()

	select {
	case err := <-done:
		require.ErrorIs(t, err, errFailedToConnectBrokers)
	case <-time.After(10 * time.Second):
		t.Fatal("dialWith is still waiting for a broker that never answers")
	}
}

func TestBoundSASL_StopKeepsTheConnection(t *testing.T) {
	const timeout = 50 * time.Millisecond

	dialer := &kafka.Dialer{Timeout: timeout}
	bounded, stop := boundSASL(dialer)

	conn, err := bounded.DialFunc(t.Context(), "tcp", newSilentListener(t))
	require.NoError(t, err)

	t.Cleanup(func() { _ = conn.Close() })

	stop()
	time.Sleep(4 * timeout)

	_, err = conn.Write([]byte("x"))

	require.NoError(t, err, "the connection must stay open after stop")
	assert.Nil(t, dialer.DialFunc, "the client's own dialer must not change")
}

// Subscribe can connect before the retry goroutine runs initialize, which must then keep that dialer.
func TestKafkaClient_initialize_KeepsTheConnectedDialer(t *testing.T) {
	dialers := stubDialByProtocol(t, nil, answeringConn(gomock.NewController(t)))
	logger := &warnRecorder{Logger: logging.NewMockLogger(logging.DEBUG)}

	conf := secureConfig("ssl")
	secureDialer, err := setupDialer(&conf)
	require.NoError(t, err)

	k := &kafkaClient{config: conf, dialer: secureDialer, logger: logger}

	require.ErrorIs(t, k.initialize(t.Context()), errFailedToConnectBrokers)
	assert.Len(t, *dialers, 1)
	assert.Same(t, secureDialer, k.dialer)
	assert.Empty(t, logger.warns)
}
