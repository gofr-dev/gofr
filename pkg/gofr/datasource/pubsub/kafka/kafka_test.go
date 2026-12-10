package kafka

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/datasource/pubsub"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

func TestValidateConfigs_ValidCases(t *testing.T) {
	testCases := []struct {
		name     string
		config   Config
		expected error
	}{
		{
			name: "Valid Config",
			config: Config{
				Brokers:          []string{"kafkabroker"},
				BatchSize:        1,
				BatchBytes:       1,
				BatchTimeout:     1,
				SASLMechanism:    "PLAIN",
				SASLUser:         "user",
				SASLPassword:     "password",
				SecurityProtocol: "SASL_PLAINTEXT",
			},
			expected: nil,
		},
		{
			name: "Valid PLAINTEXT Protocol",
			config: Config{
				Brokers:          []string{"kafkabroker"},
				BatchSize:        1,
				BatchBytes:       1,
				BatchTimeout:     1,
				SecurityProtocol: protocolPlainText,
			},
			expected: nil,
		},
		{
			name: "Valid SSL Protocol with TLS Configs",
			config: Config{
				Brokers:          []string{"kafkabroker"},
				BatchSize:        1,
				BatchBytes:       1,
				BatchTimeout:     1,
				SecurityProtocol: "SSL",
				TLS: TLSConfig{
					CACertFile: "ca.pem",
					CertFile:   "cert.pem",
					KeyFile:    "key.pem",
				},
			},
			expected: nil,
		},
		{
			name: "Valid SASL_SSL Protocol with TLS and SASL Configs",
			config: Config{
				Brokers:          []string{"kafkabroker"},
				BatchSize:        1,
				BatchBytes:       1,
				BatchTimeout:     1,
				SecurityProtocol: "SASL_SSL",
				SASLMechanism:    "PLAIN",
				SASLUser:         "user",
				SASLPassword:     "password",
				TLS: TLSConfig{
					CACertFile: "ca.pem",
					CertFile:   "cert.pem",
					KeyFile:    "key.pem",
				},
			},
			expected: nil,
		},
		{
			name: "Valid SSL Protocol with InsecureSkipVerify",
			config: Config{
				Brokers:          []string{"kafkabroker"},
				BatchSize:        1,
				BatchBytes:       1,
				BatchTimeout:     1,
				SecurityProtocol: "SSL",
				TLS: TLSConfig{
					InsecureSkipVerify: true,
				},
			},
			expected: nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateConfigs(&tc.config)
			if !errors.Is(err, tc.expected) {
				t.Errorf("Expected error %v, but got %v", tc.expected, err)
			}
		})
	}
}

func TestValidateConfigs_InvalidCases(t *testing.T) {
	testCases := []struct {
		name     string
		config   Config
		expected error
	}{
		{
			name: "Empty Broker",
			config: Config{
				BatchSize:    1,
				BatchBytes:   1,
				BatchTimeout: 1,
			},
			expected: errBrokerNotProvided,
		},
		{
			name: "Zero BatchSize",
			config: Config{
				Brokers:      []string{"kafkabroker"},
				BatchSize:    0,
				BatchBytes:   1,
				BatchTimeout: 1,
			},
			expected: errBatchSize,
		},
		{
			name: "Zero BatchBytes",
			config: Config{
				Brokers:      []string{"kafkabroker"},
				BatchSize:    1,
				BatchBytes:   0,
				BatchTimeout: 1,
			},
			expected: errBatchBytes,
		},
		{
			name: "Zero BatchTimeout",
			config: Config{
				Brokers:      []string{"kafkabroker"},
				BatchSize:    1,
				BatchBytes:   1,
				BatchTimeout: 0,
			},
			expected: errBatchTimeout,
		},
		{
			name: "SASL_PLAINTEXT with Missing SASLMechanism",
			config: Config{
				Brokers:          []string{"kafkabroker"},
				BatchSize:        1,
				BatchBytes:       1,
				BatchTimeout:     1,
				SecurityProtocol: "SASL_PLAINTEXT",
				SASLUser:         "user",
				SASLPassword:     "password",
			},
			expected: errSASLCredentialsMissing,
		},
		{
			name: "Unsupported Security Protocol",
			config: Config{
				Brokers:          []string{"kafkabroker"},
				BatchSize:        1,
				BatchBytes:       1,
				BatchTimeout:     1,
				SecurityProtocol: "Invalid",
			},
			expected: errUnsupportedSecurityProtocol,
		},
		{
			name: "SSL without TLS configuration",
			config: Config{
				Brokers:          []string{"kafkabroker"},
				BatchSize:        1,
				BatchBytes:       1,
				BatchTimeout:     1,
				SecurityProtocol: "SSL",
			},
			expected: errUnsupportedSecurityProtocol,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateConfigs(&tc.config)
			if !errors.Is(err, tc.expected) {
				t.Errorf("Expected error %v, but got %v", tc.expected, err)
			}
		})
	}
}

func TestKafkaClient_PublishError(t *testing.T) {
	var (
		err        error
		errPublish = testutil.CustomError{ErrorMessage: "publishing error"}
	)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWriter := NewMockWriter(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	k := &kafkaClient{writer: mockWriter, metrics: mockMetrics}
	ctx := t.Context()

	testCases := []struct {
		desc      string
		client    *kafkaClient
		mockCalls *gomock.Call
		topic     string
		msg       []byte
		expErr    error
		expLog    string
	}{
		{
			desc:   "error writer is nil",
			client: &kafkaClient{metrics: mockMetrics},
			topic:  "test",
			expErr: errPublisherNotConfigured,
		},
		{
			desc:   "error topic is not provided",
			client: k,
			expErr: errPublisherNotConfigured,
		},
		{
			desc:      "error while publishing message",
			client:    k,
			topic:     "test",
			mockCalls: mockWriter.EXPECT().WriteMessages(gomock.Any(), gomock.Any()).Return(errPublish),
			expErr:    errPublish,
			expLog:    "failed to publish message to kafka broker",
		},
	}

	for _, tc := range testCases {
		testFunc := func() {
			logger := logging.NewMockLogger(logging.DEBUG)
			k.logger = logger

			mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_publish_total_count", "topic", tc.topic)

			err = tc.client.Publish(ctx, tc.topic, tc.msg)
		}

		logs := testutil.StderrOutputForFunc(testFunc)

		assert.Equal(t, tc.expErr, err)
		assert.Contains(t, logs, tc.expLog)
	}
}

func TestKafkaClient_Publish(t *testing.T) {
	var err error

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWriter := NewMockWriter(ctrl)
	mockMetrics := NewMockMetrics(ctrl)

	logs := testutil.StdoutOutputForFunc(func() {
		ctx := t.Context()
		logger := logging.NewMockLogger(logging.DEBUG)
		k := &kafkaClient{
			writer:  mockWriter,
			logger:  logger,
			metrics: mockMetrics,
			config: Config{
				Brokers: []string{"localhost:9092"}, // Make sure Broker is not empty
			},
		}

		mockWriter.EXPECT().WriteMessages(gomock.Any(), gomock.Any()).Return(nil)
		mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_publish_total_count", "topic", "test")
		mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_publish_success_count", "topic", "test")

		err = k.Publish(ctx, "test", []byte(`hello`))
	})

	require.NoError(t, err)
	assert.Contains(t, logs, "KAFKA")
	assert.Contains(t, logs, "PUB")
	assert.Contains(t, logs, "hello")
	assert.Contains(t, logs, "test")
}

func TestKafkaClient_SubscribeSuccess(t *testing.T) {
	var (
		msg *pubsub.Message
		err error
	)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	ctx := t.Context()
	mockReader := NewMockReader(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	mockConnection := NewMockConnection(ctrl)

	k := &kafkaClient{
		dialer: &kafka.Dialer{},
		writer: nil,
		reader: map[string]Reader{
			"test": mockReader,
		},
		conn: &multiConn{
			conns: []Connection{
				mockConnection,
			},
		},
		logger: nil,
		config: Config{
			ConsumerGroupID: "consumer",
			Brokers:         []string{"kafkabroker"},
			OffSet:          -1,
		},
		metrics: mockMetrics,
	}

	expMessage := pubsub.Message{
		Value: []byte(`hello`),
		Topic: "test",
	}

	mockConnection.EXPECT().Controller().Return(kafka.Broker{}, nil)
	mockReader.EXPECT().FetchMessage(gomock.Any()).
		Return(kafka.Message{Value: []byte(`hello`), Topic: "test"}, nil)
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count", "topic", "test",
		"consumer_group", gomock.Any())
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_success_count", "topic", "test",
		"consumer_group", gomock.Any())

	logs := testutil.StdoutOutputForFunc(func() {
		logger := logging.NewMockLogger(logging.DEBUG)
		k.logger = logger

		msg, err = k.Subscribe(ctx, "test")
	})

	require.NoError(t, err)
	assert.NotNil(t, msg.Context())
	assert.Equal(t, expMessage.Value, msg.Value)
	assert.Equal(t, expMessage.Topic, msg.Topic)
	assert.Contains(t, logs, "KAFKA")
	assert.Contains(t, logs, "hello")
	assert.Contains(t, logs, "kafkabroker")
	assert.Contains(t, logs, "test")
}

func TestKafkaClient_Subscribe_ErrConsumerGroupID(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConnection := NewMockConnection(ctrl)

	m := &multiConn{
		conns: []Connection{
			mockConnection,
		},
	}

	k := &kafkaClient{
		dialer: &kafka.Dialer{},
		config: Config{
			Brokers: []string{"kafkabroker"},
			OffSet:  -1,
		},
		conn:   m,
		logger: logging.NewMockLogger(logging.INFO),
	}

	mockConnection.EXPECT().Controller().Return(kafka.Broker{}, nil)

	msg, err := k.Subscribe(t.Context(), "test")
	assert.NotNil(t, msg)
	assert.Equal(t, ErrConsumerGroupNotProvided, err)
}

func TestKafkaClient_SubscribeError(t *testing.T) {
	var (
		msg    *pubsub.Message
		err    error
		errSub = testutil.CustomError{ErrorMessage: "error while subscribing"}
	)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	ctx := t.Context()
	mockReader := NewMockReader(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	mockConnection := NewMockConnection(ctrl)

	m := &multiConn{
		conns: []Connection{
			mockConnection,
		},
	}

	k := &kafkaClient{
		dialer: &kafka.Dialer{},
		writer: nil,
		reader: map[string]Reader{
			"test": mockReader,
		},
		conn:   m,
		logger: logging.NewMockLogger(logging.INFO),
		config: Config{
			ConsumerGroupID: "consumer",
			Brokers:         []string{"kafkabroker"},
			OffSet:          -1,
		},
		metrics: mockMetrics,
	}

	mockConnection.EXPECT().Controller().Return(kafka.Broker{}, nil)
	mockReader.EXPECT().FetchMessage(gomock.Any()).
		Return(kafka.Message{}, errSub)
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count",
		"topic", "test", "consumer_group", k.config.ConsumerGroupID)

	logs := testutil.StderrOutputForFunc(func() {
		logger := logging.NewMockLogger(logging.DEBUG)
		k.logger = logger

		msg, err = k.Subscribe(ctx, "test")
	})

	require.Error(t, err)
	assert.Equal(t, errSub, err)
	assert.Nil(t, msg)
	assert.Contains(t, logs, "failed to read message from kafka topic test: error while subscribing")
}

func TestKafkaClient_Close(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWriter := NewMockWriter(ctrl)
	mockReader := NewMockReader(ctrl)
	mockConn := NewMockConnection(ctrl)

	k := kafkaClient{reader: map[string]Reader{"test-topic": mockReader}, writer: mockWriter, conn: &multiConn{
		conns: []Connection{
			mockConn,
		},
	}}

	mockWriter.EXPECT().Close().Return(nil)
	mockReader.EXPECT().Close().Return(nil)
	mockConn.EXPECT().Close().Return(nil)

	err := k.Close()

	require.NoError(t, err)
}

func TestKafkaClient_CloseError(t *testing.T) {
	var (
		err      error
		errClose = testutil.CustomError{ErrorMessage: "close error"}
	)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWriter := NewMockWriter(ctrl)
	k := kafkaClient{writer: mockWriter}

	mockWriter.EXPECT().Close().Return(errClose)

	logger := logging.NewMockLogger(logging.ERROR)
	k.logger = logger

	err = k.Close()

	require.Error(t, err)
	assert.ErrorIs(t, err, errClose)
}

func TestKafkaClient_getNewReader(t *testing.T) {
	k := &kafkaClient{
		dialer: &kafka.Dialer{},
		config: Config{
			Brokers:         []string{"kafka-broker"},
			ConsumerGroupID: "consumer",
			OffSet:          -1,
		},
	}

	reader := k.getNewReader("test")

	gr, ok := reader.(*groupReader)
	require.True(t, ok, "a subscriber reader must count its group joins")

	t.Cleanup(func() { _ = gr.Close() })

	// the balancers kafka-go uses by default, in the same order, so the group protocol is unchanged
	balancers := gr.Config().GroupBalancers
	require.Len(t, balancers, 2)
	assert.Equal(t, kafka.RangeGroupBalancer{}.ProtocolName(), balancers[0].ProtocolName())
	assert.Equal(t, kafka.RoundRobinGroupBalancer{}.ProtocolName(), balancers[1].ProtocolName())

	_, err := balancers[0].UserData()
	require.NoError(t, err)
	assert.Equal(t, int64(1), joinCount(reader), "each group join must be counted")
}

func TestNewKafkaClient(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	testCases := []struct {
		desc      string
		config    Config
		expectNil bool
	}{
		{
			desc: "validation of configs fail (Empty Broker)",
			config: Config{
				Brokers: []string{""},
			},
			expectNil: true,
		},
		{
			desc: "validation of configs fail (Zero Batch Bytes)",
			config: Config{
				Brokers:    []string{"kafka-broker"},
				BatchBytes: 0,
			},
			expectNil: true,
		},
		{
			desc: "validation of configs fail (Zero Batch Size)",
			config: Config{
				Brokers:    []string{"kafka-broker"},
				BatchBytes: 1,
				BatchSize:  0,
			},
			expectNil: true,
		},
		{
			desc: "validation of configs fail (Zero Batch Timeout)",
			config: Config{
				Brokers:      []string{"kafka-broker"},
				BatchBytes:   1,
				BatchSize:    1,
				BatchTimeout: 0,
			},
			expectNil: true,
		},
		{
			desc: "successful initialization",
			config: Config{
				Brokers:          []string{"kafka-broker"},
				ConsumerGroupID:  "consumer",
				BatchBytes:       1,
				BatchSize:        1,
				BatchTimeout:     1,
				SecurityProtocol: "SASL_PLAINTEXT",
				SASLMechanism:    "PLAIN",
				SASLUser:         "user",
				SASLPassword:     "password",
			},
			expectNil: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			k := New(&tc.config, logging.NewMockLogger(logging.ERROR), NewMockMetrics(ctrl))
			if tc.expectNil {
				assert.Nil(t, k)

				return
			}

			assert.NotNil(t, k)

			// These configs point at brokers that do not resolve, so New
			// leaves a retryConnect goroutine behind. Close stops it; without
			// that it outlives the test and races the connectToBrokers stub
			// that reconnect_success_test.go restores in its own cleanup.
			t.Cleanup(func() { _ = k.Close() })
		})
	}
}

func TestKafkaClient_Controller(t *testing.T) {
	ctrl := gomock.NewController(t)

	mockClient := NewMockConnection(ctrl)

	client := kafkaClient{
		conn: &multiConn{
			conns: []Connection{
				mockClient,
			},
		},
	}

	mockClient.EXPECT().Controller().Return(kafka.Broker{}, nil)

	broker, err := client.Controller()

	assert.NotNil(t, broker)
	require.NoError(t, err)
}

func TestKafkaClient_DeleteTopic(t *testing.T) {
	ctrl := gomock.NewController(t)

	mockClient := NewMockConnection(ctrl)

	client := kafkaClient{
		conn: &multiConn{
			conns: []Connection{
				mockClient,
			},
			dialer: &kafka.Dialer{}, // Needed if fallback dialing is triggered
		},
	}

	mockClient.EXPECT().Controller().Return(kafka.Broker{
		Host: "localhost",
		Port: 9092,
	}, nil).AnyTimes()

	mockClient.EXPECT().RemoteAddr().Return(&net.TCPAddr{
		IP:   net.ParseIP("127.0.0.1"),
		Port: 9092,
	}).AnyTimes()

	mockClient.EXPECT().DeleteTopics("test").Return(nil)

	err := client.DeleteTopic(t.Context(), "test")

	require.NoError(t, err)
}

func TestKafkaClient_CreateTopic(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConn := NewMockConnection(ctrl)

	// IP: 127.0.0.1 Port: 9092 -> controller's resolved address
	controllerHost := "localhost"
	controllerPort := 9092

	client := kafkaClient{
		conn: &multiConn{
			conns: []Connection{
				mockConn,
			},
			dialer: &kafka.Dialer{}, // Only used if fallback occurs
		},
	}

	t.Run("successfully creates topic", func(t *testing.T) {
		mockConn.EXPECT().Controller().Return(kafka.Broker{
			Host: controllerHost,
			Port: controllerPort,
		}, nil)

		// RemoteAddr should return IP resolved version of controller
		mockConn.EXPECT().RemoteAddr().Return(&net.TCPAddr{
			IP:   net.ParseIP("127.0.0.1"),
			Port: 9092,
		})

		mockConn.EXPECT().CreateTopics([]kafka.TopicConfig{
			{
				Topic:             "test",
				NumPartitions:     1,
				ReplicationFactor: 1,
			},
		}).Return(nil)

		err := client.CreateTopic(t.Context(), "test")
		require.NoError(t, err)
	})

	t.Run("controller returns error", func(t *testing.T) {
		mockConn.EXPECT().Controller().Return(kafka.Broker{}, errNoActiveConnections)

		err := client.CreateTopic(t.Context(), "test")
		require.EqualError(t, err, errNoActiveConnections.Error())
	})
}

func TestKafkaClient_Subscribe_NotConnected(t *testing.T) {
	var (
		msg *pubsub.Message
		err error
	)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	ctx := t.Context()
	mockConnection := NewMockConnection(ctrl)

	k := &kafkaClient{
		dialer: &kafka.Dialer{},
		conn: &multiConn{
			conns: []Connection{
				mockConnection,
			},
		},
		logger: logging.NewMockLogger(logging.DEBUG),
	}

	// ensureConnected probes Controller in the unlocked fast path and
	// again under the write lock before attempting to reconnect.
	mockConnection.EXPECT().Controller().Return(kafka.Broker{}, errClientNotConnected).AnyTimes()

	msg, err = k.Subscribe(ctx, "test")

	require.Error(t, err)
	assert.Nil(t, msg)
	assert.Equal(t, errClientNotConnected, err)
}

// TestEnsureConnected_ReconnectsAfterStaleAdminConn pins the runtime recovery
// path: when the admin conn goes stale (broker idle timeout),
// ensureConnected must replace k.conn instead of staying not-connected
// forever. The brokers list uses the RFC 6761 reserved TLD ".invalid", which
// is guaranteed unresolvable — so the re-dial fails deterministically. The
// test asserts that the attempt is made and the failure surfaces.
func TestEnsureConnected_ReconnectsAfterStaleAdminConn(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	staleConn := NewMockConnection(ctrl)
	staleConn.EXPECT().Controller().Return(kafka.Broker{}, errClientNotConnected).AnyTimes()

	k := &kafkaClient{
		dialer: &kafka.Dialer{Timeout: time.Millisecond},
		config: Config{Brokers: []string{"broker.invalid:0"}},
		conn: &multiConn{
			conns: []Connection{staleConn},
		},
		logger: logging.NewMockLogger(logging.DEBUG),
	}

	// Stale conn is detected, reconnect is attempted, but the unresolvable
	// broker makes connectToBrokers fail — ensureConnected returns false.
	assert.False(t, k.ensureConnected(t.Context()))

	// reconnectAdminLocked itself surfaces the dial error; the caller must
	// hold connMu for writing.
	k.connMu.Lock()
	err := k.reconnectAdminLocked(t.Context())
	k.connMu.Unlock()
	require.Error(t, err)
}

func TestKafkaClient_Query_Failures(t *testing.T) {
	testCases := []struct {
		name        string
		setupClient func() *kafkaClient
		topic       string
		args        []any
		expectedErr string
	}{
		{
			name: "Client not connected",
			setupClient: func() *kafkaClient {
				ctrl := gomock.NewController(t)
				mockConnection := NewMockConnection(ctrl)
				mockConnection.EXPECT().Controller().Return(kafka.Broker{}, errClientNotConnected).AnyTimes()

				return &kafkaClient{
					conn: &multiConn{
						conns: []Connection{mockConnection},
					},
					logger: logging.NewMockLogger(logging.DEBUG),
				}
			},
			topic:       "test-topic",
			expectedErr: errClientNotConnected.Error(),
		},
		{
			name: "Empty topic name",
			setupClient: func() *kafkaClient {
				ctrl := gomock.NewController(t)
				mockConnection := NewMockConnection(ctrl)
				// Query short-circuits on the empty-topic check before
				// ever touching ensureConnected, so Controller() must
				// not be called. Allow zero or more calls so the test
				// stays robust if the order is revisited.
				mockConnection.EXPECT().Controller().Return(kafka.Broker{}, nil).AnyTimes()

				return &kafkaClient{
					conn: &multiConn{
						conns: []Connection{mockConnection},
					},
				}
			},
			topic:       "",
			expectedErr: "topic name cannot be empty",
		},
		{
			name: "ReadMessage fails with non-EOF error",
			setupClient: func() *kafkaClient {
				ctrl := gomock.NewController(t)
				mockConnection := NewMockConnection(ctrl)
				mockConnection.EXPECT().Controller().Return(kafka.Broker{}, nil)

				return &kafkaClient{
					conn: &multiConn{
						conns: []Connection{mockConnection},
					},
					config: Config{
						Brokers:   []string{"localhost:9092"},
						Partition: 0,
					},
				}
			},
			topic:       "test-topic",
			expectedErr: "failed to read message",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			client := tc.setupClient()

			result, err := client.Query(t.Context(), tc.topic, tc.args...)

			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.expectedErr)
			assert.Nil(t, result)
		})
	}
}

func TestKafkaClient_Query_ArgumentParsing(t *testing.T) {
	testCases := []struct {
		name           string
		args           []any
		expectedOffset int64
		expectedLimit  int
	}{
		{
			name:           "No arguments - defaults",
			args:           []any{},
			expectedOffset: 0,
			expectedLimit:  10,
		},
		{
			name:           "Only offset provided",
			args:           []any{int64(100)},
			expectedOffset: 100,
			expectedLimit:  10,
		},
		{
			name:           "Offset and limit provided",
			args:           []any{int64(50), 5},
			expectedOffset: 50,
			expectedLimit:  5,
		},
		{
			name:           "Invalid offset type - ignored",
			args:           []any{"invalid", 5},
			expectedOffset: 0,
			expectedLimit:  5,
		},
		{
			name:           "Invalid limit type - ignored",
			args:           []any{int64(25), "invalid"},
			expectedOffset: 25,
			expectedLimit:  10,
		},
		{
			name:           "Both invalid types - defaults",
			args:           []any{"invalid1", "invalid2"},
			expectedOffset: 0,
			expectedLimit:  10,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockConnection := NewMockConnection(ctrl)

			k := &kafkaClient{
				conn: &multiConn{
					conns: []Connection{mockConnection},
				},
				config: Config{
					Brokers:   []string{"localhost:9092"},
					Partition: 0,
				},
			}

			mockConnection.EXPECT().Controller().Return(kafka.Broker{}, nil)

			_, err := k.Query(t.Context(), "test-topic", tc.args...)

			assert.Error(t, err)
		})
	}
}

func TestKafkaClient_Query_ContextHandling(t *testing.T) {
	testCases := []struct {
		name        string
		setupCtx    func(t *testing.T) (context.Context, context.CancelFunc)
		description string
	}{
		{
			name: "Context with existing deadline",
			setupCtx: func(t *testing.T) (context.Context, context.CancelFunc) {
				t.Helper()
				return context.WithTimeout(t.Context(), 3*time.Second)
			},
			description: "Should use existing context deadline",
		},
		{
			name: "Context without deadline",
			setupCtx: func(t *testing.T) (context.Context, context.CancelFunc) {
				t.Helper()
				return context.WithCancel(t.Context())
			},
			description: "Should add 30 second timeout",
		},
		{
			name: "Canceled context",
			setupCtx: func(t *testing.T) (context.Context, context.CancelFunc) {
				t.Helper()
				ctx, cancel := context.WithCancel(t.Context())
				cancel()

				return ctx, func() {}
			},
			description: "Should handle canceled context",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockConnection := NewMockConnection(ctrl)

			k := &kafkaClient{
				conn: &multiConn{
					conns: []Connection{mockConnection},
				},
				config: Config{
					Brokers:   []string{"localhost:9092"},
					Partition: 0,
				},
			}

			mockConnection.EXPECT().Controller().Return(kafka.Broker{}, nil)

			ctx, cancel := tc.setupCtx(t)
			defer cancel()

			_, err := k.Query(ctx, "test-topic")

			assert.Error(t, err)
		})
	}
}

func TestKafkaClient_Subscribe_RaceDetector(t *testing.T) {
	// This test is specifically designed to trigger race conditions
	// Run with: go test -race
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConn := NewMockConnection(ctrl)
	mockMetrics := NewMockMetrics(ctrl)

	mockConn.EXPECT().Controller().Return(kafka.Broker{}, nil).AnyTimes()
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	client := &kafkaClient{
		conn: &multiConn{
			conns: []Connection{mockConn},
		},
		config:  Config{ConsumerGroupID: "test-group", Brokers: []string{"localhost:9092"}},
		logger:  logging.NewMockLogger(logging.DEBUG),
		metrics: mockMetrics,
		reader:  make(map[string]Reader),
	}

	// Create mock reader
	mockReader := NewMockReader(ctrl)
	mockReader.EXPECT().FetchMessage(gomock.Any()).DoAndReturn(
		func(_ context.Context) (kafka.Message, error) {
			// Add small delay to increase chance of race
			time.Sleep(time.Microsecond)

			return kafka.Message{
				Topic: "race-test-topic",
				Value: []byte("test"),
			}, nil
		},
	).AnyTimes()

	client.reader["race-test-topic"] = mockReader

	ctx := context.Background()
	numGoroutines := 100

	var wg sync.WaitGroup
	wg.Add(numGoroutines)

	// Rapid concurrent access
	for i := 0; i < numGoroutines; i++ {
		go func() {
			defer wg.Done()

			_, _ = client.Subscribe(ctx, "race-test-topic")
		}()
	}

	wg.Wait()

	// If we reach here without race detector complaints, the fix works
}

func TestKafkaClient_GetReadContext(t *testing.T) {
	k := &kafkaClient{}

	t.Run("no deadline: bounded, and cancel releases it before the timeout", func(t *testing.T) {
		readCtx, cancel := k.getReadContext(t.Context())

		deadline, ok := readCtx.Deadline()
		require.True(t, ok, "a read without a caller deadline must be bounded")
		assert.WithinDuration(t, time.Now().Add(defaultReadTimeout), deadline, time.Second)
		require.NoError(t, readCtx.Err())

		cancel()

		assert.ErrorIs(t, readCtx.Err(), context.Canceled)
	})

	t.Run("caller deadline: context is reused and cancel leaves it alone", func(t *testing.T) {
		parent, parentCancel := context.WithTimeout(t.Context(), time.Minute)
		defer parentCancel()

		readCtx, cancel := k.getReadContext(parent)
		require.Equal(t, parent, readCtx)

		cancel()

		assert.NoError(t, parent.Err(), "cancel must not cancel the caller's context")
	})
}

func TestKafkaClient_holdForRetry(t *testing.T) {
	tests := []struct {
		desc  string
		retry map[string]heldMessage
		held  []heldMessage
		exp   map[string]heldMessage
	}{
		{
			desc: "a client built without New keeps the message",
			held: []heldMessage{{msg: &kafka.Message{Topic: "orders", Offset: 3}, joins: 2}},
			exp:  map[string]heldMessage{"orders": {msg: &kafka.Message{Topic: "orders", Offset: 3}, joins: 2}},
		},
		{
			desc:  "each topic keeps its own message",
			retry: map[string]heldMessage{"users": {msg: &kafka.Message{Topic: "users", Offset: 1}, joins: 1}},
			held:  []heldMessage{{msg: &kafka.Message{Topic: "orders", Offset: 3}, joins: 2}},
			exp: map[string]heldMessage{
				"users":  {msg: &kafka.Message{Topic: "users", Offset: 1}, joins: 1},
				"orders": {msg: &kafka.Message{Topic: "orders", Offset: 3}, joins: 2},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			k := &kafkaClient{retry: tc.retry}

			for _, held := range tc.held {
				k.holdForRetry(held.msg.Topic, held)
			}

			assert.Equal(t, tc.exp, k.retry)
		})
	}
}

func TestKafkaClient_Subscribe_RedeliverReturnsTheMessageAgain(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockReader := NewMockReader(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	mockConnection := NewMockConnection(ctrl)

	k := &kafkaClient{
		dialer:  &kafka.Dialer{},
		reader:  map[string]Reader{"orders": mockReader},
		conn:    &multiConn{conns: []Connection{mockConnection}},
		logger:  logging.NewMockLogger(logging.ERROR),
		config:  Config{ConsumerGroupID: "consumer", Brokers: []string{"kafkabroker"}, OffSet: -1},
		metrics: mockMetrics,
	}

	failed := kafka.Message{Topic: "orders", Partition: 0, Offset: 7, Value: []byte("m1")}
	next := kafka.Message{Topic: "orders", Partition: 0, Offset: 8, Value: []byte("m2")}

	mockConnection.EXPECT().Controller().Return(kafka.Broker{}, nil).AnyTimes()
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	// The reader is never closed: closing it would make the consumer leave the group and rebalance it.
	gomock.InOrder(
		mockReader.EXPECT().FetchMessage(gomock.Any()).Return(failed, nil),
		mockReader.EXPECT().CommitMessages(gomock.Any(), kafka.Message{Topic: "orders", Partition: 0, Offset: 6}).Return(nil),
		mockReader.EXPECT().CommitMessages(gomock.Any(), failed).Return(nil),
		mockReader.EXPECT().FetchMessage(gomock.Any()).Return(next, nil),
	)

	first, err := k.Subscribe(t.Context(), "orders")
	require.NoError(t, err)

	redeliverer, ok := first.Committer.(interface{ Redeliver() })
	require.True(t, ok, "a kafka message must support Redeliver")

	redeliverer.Redeliver()

	again, err := k.Subscribe(t.Context(), "orders")
	require.NoError(t, err)
	assert.Equal(t, []byte("m1"), again.Value, "the failed message must be returned again without a fetch")
	assert.Equal(t, mockReader, k.reader["orders"], "the reader must stay in place")

	again.Commit()

	after, err := k.Subscribe(t.Context(), "orders")
	require.NoError(t, err)
	assert.Equal(t, []byte("m2"), after.Value, "once committed, the message is not returned again")
}

// Two readers in one consumer group. A's handler fails on z1 from partition 1, then B joins and the group moves
// partition 1 to B. A must drop its held copy and read its own partition, and B must read z1 from the rewound offset.
func TestKafkaClient_Subscribe_HeldMessageLeftToNewOwnerAfterRebalance(t *testing.T) {
	group := &fakeGroup{
		log: map[int][]kafka.Message{
			0: {{Topic: "orders", Partition: 0, Offset: 0, Value: []byte("a0")}},
			1: {{Topic: "orders", Partition: 1, Offset: 0, Value: []byte("z1")}},
		},
		committed: map[int]int64{},
	}

	readerA := group.newReader()
	readerA.assign(1, 0)

	a := newGroupTestClient(t, readerA)

	first, err := a.Subscribe(t.Context(), "orders")
	require.NoError(t, err)
	require.Equal(t, []byte("z1"), first.Value)

	first.Committer.(interface{ Redeliver() }).Redeliver()

	again, err := a.Subscribe(t.Context(), "orders")
	require.NoError(t, err)
	require.Equal(t, []byte("z1"), again.Value, "without a rebalance the held message is retried")

	again.Committer.(interface{ Redeliver() }).Redeliver()

	// B joins: both members join the group again, and partition 1 moves to B.
	readerB := group.newReader()

	readerA.assign(0)
	readerB.assign(1)

	b := newGroupTestClient(t, readerB)

	fromA, err := a.Subscribe(t.Context(), "orders")
	require.NoError(t, err)
	assert.Equal(t, []byte("a0"), fromA.Value, "A must leave z1 to the partition's new owner and read its own partition")

	fromB, err := b.Subscribe(t.Context(), "orders")
	require.NoError(t, err)
	assert.Equal(t, []byte("z1"), fromB.Value, "B must read z1 from the offset Redeliver committed")
}

// After a rebalance that keeps the partition on the same reader, the held message is dropped, and the reader reads
// it again from the rewound offset, so it is still retried, once.
func TestKafkaClient_Subscribe_HeldMessageRereadAfterRebalanceKeepsPartition(t *testing.T) {
	group := &fakeGroup{
		log: map[int][]kafka.Message{
			0: {{Topic: "orders", Partition: 0, Offset: 0, Value: []byte("z0")}, {Topic: "orders", Partition: 0, Offset: 1, Value: []byte("n0")}},
		},
		committed: map[int]int64{},
	}

	reader := group.newReader()
	reader.assign(0)

	k := newGroupTestClient(t, reader)

	first, err := k.Subscribe(t.Context(), "orders")
	require.NoError(t, err)
	require.Equal(t, []byte("z0"), first.Value)

	first.Committer.(interface{ Redeliver() }).Redeliver()

	reader.assign(0)

	again, err := k.Subscribe(t.Context(), "orders")
	require.NoError(t, err)
	assert.Equal(t, []byte("z0"), again.Value)

	again.Commit()

	next, err := k.Subscribe(t.Context(), "orders")
	require.NoError(t, err)
	assert.Equal(t, []byte("n0"), next.Value, "the message must not be handed out twice")
}

// The group rebalances while Subscribe waits in FetchMessage, and the fetch then returns a message of the new
// assignment. Its handler fails, so it must be retried: the rebalance happened before it was fetched, so it is no
// reason to drop it, and with no further rebalance nothing else would read it again.
func TestKafkaClient_Subscribe_RebalanceDuringFetchKeepsTheFailedMessage(t *testing.T) {
	group := &fakeGroup{
		log: map[int][]kafka.Message{
			0: {{Topic: "orders", Partition: 0, Offset: 0, Value: []byte("z0")}, {Topic: "orders", Partition: 0, Offset: 1, Value: []byte("n0")}},
		},
		committed: map[int]int64{},
	}

	reader := group.newReader()
	reader.assign(0)
	reader.onFetch = func() { reader.assign(0) }

	k := newGroupTestClient(t, reader)

	first, err := k.Subscribe(t.Context(), "orders")
	require.NoError(t, err)
	require.Equal(t, []byte("z0"), first.Value)

	first.Committer.(interface{ Redeliver() }).Redeliver()

	again, err := k.Subscribe(t.Context(), "orders")
	require.NoError(t, err)
	assert.Equal(t, []byte("z0"), again.Value, "a message fetched after the rebalance must be retried, not dropped")
}

// fakeGroup is the committed offsets and partition logs of a consumer group, shared by its fake readers.
type fakeGroup struct {
	mu        sync.Mutex
	log       map[int][]kafka.Message
	committed map[int]int64 // next offset to read, per partition
}

func (g *fakeGroup) newReader() *fakeGroupReader {
	return &fakeGroupReader{group: g, joins: new(atomic.Int64)}
}

// fakeGroupReader is a group reader over a fakeGroup. Like a kafka-go reader, it reads its partitions on from
// where it fetched, and starts them again from the committed offsets when the group assigns them.
type fakeGroupReader struct {
	Reader

	group *fakeGroup
	joins *atomic.Int64
	queue []kafka.Message
	// onFetch, when set, runs once at the start of the next FetchMessage, as a rebalance would while it waits.
	onFetch func()
}

func (r *fakeGroupReader) joinCount() int64 { return r.joins.Load() }

// assign joins the group again, which calls UserData on the balancer as kafka-go does, and restarts the reader on
// partitions from the committed offsets.
func (r *fakeGroupReader) assign(partitions ...int) {
	_, _ = joinCounter{GroupBalancer: kafka.RangeGroupBalancer{}, joins: r.joins}.UserData()

	r.group.mu.Lock()
	defer r.group.mu.Unlock()

	r.queue = nil

	for _, p := range partitions {
		r.queue = append(r.queue, r.group.log[p][r.group.committed[p]:]...)
	}
}

func (r *fakeGroupReader) FetchMessage(context.Context) (kafka.Message, error) {
	if onFetch := r.onFetch; onFetch != nil {
		r.onFetch = nil
		onFetch()
	}

	if len(r.queue) == 0 {
		return kafka.Message{}, io.EOF
	}

	msg := r.queue[0]
	r.queue = r.queue[1:]

	return msg, nil
}

func (r *fakeGroupReader) CommitMessages(_ context.Context, msgs ...kafka.Message) error {
	r.group.mu.Lock()
	defer r.group.mu.Unlock()

	for i := range msgs {
		r.group.committed[msgs[i].Partition] = msgs[i].Offset + 1
	}

	return nil
}

func newGroupTestClient(t *testing.T, reader Reader) *kafkaClient {
	t.Helper()

	ctrl := gomock.NewController(t)
	mockMetrics := NewMockMetrics(ctrl)
	mockConnection := NewMockConnection(ctrl)

	mockConnection.EXPECT().Controller().Return(kafka.Broker{}, nil).AnyTimes()
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	return &kafkaClient{
		dialer:  &kafka.Dialer{},
		reader:  map[string]Reader{"orders": reader},
		conn:    &multiConn{conns: []Connection{mockConnection}},
		logger:  logging.NewMockLogger(logging.ERROR),
		config:  Config{ConsumerGroupID: "consumer", Brokers: []string{"kafkabroker"}, OffSet: -1},
		metrics: mockMetrics,
	}
}

func BenchmarkKafkaClient_Subscribe(b *testing.B) {
	ctrl := gomock.NewController(b)
	mockMetrics := NewMockMetrics(ctrl)
	mockConnection := NewMockConnection(ctrl)

	mockConnection.EXPECT().Controller().Return(kafka.Broker{}, nil).AnyTimes()
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	reader := &repeatReader{msg: kafka.Message{Topic: "orders", Value: []byte(`{"id":1}`)}}

	k := &kafkaClient{
		dialer:  &kafka.Dialer{},
		reader:  map[string]Reader{"orders": reader},
		conn:    &multiConn{conns: []Connection{mockConnection}},
		logger:  logging.NewMockLogger(logging.ERROR),
		config:  Config{ConsumerGroupID: "consumer", Brokers: []string{"kafkabroker"}, OffSet: -1},
		metrics: mockMetrics,
	}

	b.ReportAllocs()

	for b.Loop() {
		if _, err := k.Subscribe(b.Context(), "orders"); err != nil {
			b.Fatal(err)
		}
	}
}

// repeatReader returns the same message on every fetch.
type repeatReader struct {
	Reader

	msg kafka.Message
}

func (r *repeatReader) FetchMessage(context.Context) (kafka.Message, error) { return r.msg, nil }
