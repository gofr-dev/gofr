package nats

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/mock/gomock"
	"gofr.dev/pkg/gofr/datasource/pubsub"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

func TestNATSClient_Publish(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := logging.NewMockLogger(logging.DEBUG)
	mockMetrics := NewMockMetrics(ctrl)
	mockConnManager := NewMockConnectionManagerInterface(ctrl)

	conf := &Config{
		Server: NATSServer,
		Stream: StreamConfig{
			Stream:   "test-stream",
			Subjects: []string{"test-subject"},
		},
		Consumer: "test-consumer",
	}

	client := &Client{
		connManager: mockConnManager,
		Config:      conf,
		logger:      mockLogger,
		metrics:     mockMetrics,
	}

	ctx := t.Context()
	subject := "test-subject"
	message := []byte("test-message")

	// Set up expected calls
	gomock.InOrder(
		mockConnManager.EXPECT().IsConnected().Return(true),
		mockConnManager.EXPECT().Publish(ctx, subject, message, mockMetrics).Return(nil),
	)

	// Call Publish
	err := client.Publish(ctx, subject, message)
	require.NoError(t, err)
}

func TestNATSClient_PublishError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)
	mockConnManager := NewMockConnectionManagerInterface(ctrl)

	ctx := t.Context()
	subject := "test"
	message := []byte("test-message")

	config := &Config{
		Server: NATSServer,
		Stream: StreamConfig{
			Stream:   "test-stream",
			Subjects: []string{"test-subject"},
		},
		Consumer: "test-consumer",
	}

	client := &Client{
		connManager: mockConnManager,
		metrics:     mockMetrics,
		Config:      config,
		logger:      logging.NewMockLogger(logging.DEBUG),
	}

	tests := []struct {
		name     string
		client   *Client
		mockCall func(mockConn *MockConnectionManagerInterface)
		expErr   error
	}{
		{name: "nil client", client: nil, mockCall: func(_ *MockConnectionManagerInterface) {}, expErr: errClientNotConnected},
		{name: "nil connManager", client: &Client{connManager: nil}, mockCall: func(_ *MockConnectionManagerInterface) {},
			expErr: errClientNotConnected},
		{name: "not connected to NATS server", client: &Client{connManager: mockConnManager},
			mockCall: func(mockConn *MockConnectionManagerInterface) {
				mockConn.EXPECT().IsConnected().Return(false)
			}, expErr: errClientNotConnected},
		{name: "err in publishing", client: client, mockCall: func(mockConn *MockConnectionManagerInterface) {
			mockConn.EXPECT().IsConnected().Return(true)
			mockConn.EXPECT().Publish(gomock.Any(), subject, message, mockMetrics).Return(errPublishError)
		}, expErr: errPublishError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.mockCall(mockConnManager)

			err := tt.client.Publish(ctx, subject, message)

			require.Error(t, err)
			assert.Equal(t, tt.expErr, err)
		})
	}
}

func TestNATSClient_SubscribeSuccess(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockSubManager := NewMockSubscriptionManagerInterface(ctrl)
	mockConnManager := NewMockConnectionManagerInterface(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	mockJetStream := NewMockJetStream(ctrl)

	client := &Client{
		connManager: mockConnManager,
		subManager:  mockSubManager,
		Config: &Config{
			Stream: StreamConfig{
				Stream:   "test-stream",
				Subjects: []string{"test-subject"},
			},
			Consumer: "test-consumer",
			MaxWait:  time.Second,
		},
		metrics: mockMetrics,
		logger:  logging.NewMockLogger(logging.DEBUG),
	}

	ctx := t.Context()
	expectedMsg := &pubsub.Message{
		Topic: "test-subject",
		Value: []byte("test message"),
	}

	mockConnManager.EXPECT().IsConnected().Return(true)
	mockConnManager.EXPECT().JetStream().Return(mockJetStream, nil).AnyTimes()

	mockSubManager.EXPECT().
		Subscribe(ctx, "test-subject", mockJetStream, gomock.Any(), gomock.Any(), gomock.Any()).
		Return(expectedMsg, nil)

	msg, err := client.Subscribe(ctx, "test-subject")

	require.NoError(t, err)
	assert.Equal(t, expectedMsg, msg)
}

func TestNATSClient_SubscribeError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockSubManager := NewMockSubscriptionManagerInterface(ctrl)
	mockConnManager := NewMockConnectionManagerInterface(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	mockJetStream := NewMockJetStream(ctrl)

	client := &Client{
		connManager: mockConnManager,
		subManager:  mockSubManager,
		Config: &Config{
			Stream: StreamConfig{
				Stream:   "test-stream",
				Subjects: []string{"test-subject"},
			},
			Consumer: "test-consumer",
		},
		metrics: mockMetrics,
		logger:  logging.NewMockLogger(logging.DEBUG),
	}

	ctx := t.Context()
	expectedErr := errSubscriptionError

	mockConnManager.EXPECT().IsConnected().Return(true)
	mockConnManager.EXPECT().JetStream().Return(mockJetStream, nil).AnyTimes()

	mockSubManager.EXPECT().
		Subscribe(ctx, "test-subject", mockJetStream, gomock.Any(), gomock.Any(), gomock.Any()).
		Return(nil, expectedErr)

	msg, err := client.Subscribe(ctx, "test-subject")

	require.Error(t, err)
	assert.Nil(t, msg)
	assert.Equal(t, expectedErr, err)
}

func TestNATSClient_Close(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockSubManager := NewMockSubscriptionManagerInterface(ctrl)
	mockConnManager := NewMockConnectionManagerInterface(ctrl)

	client := &Client{
		connManager: mockConnManager,
		subManager:  mockSubManager,
		logger:      logging.NewMockLogger(logging.DEBUG),
		Config: &Config{
			Stream: StreamConfig{
				Stream: "test-stream",
			},
		},
	}

	ctx := t.Context()

	mockSubManager.EXPECT().Close()
	mockConnManager.EXPECT().Close(ctx)

	err := client.Close(ctx)
	require.NoError(t, err)
}

func TestNew(t *testing.T) {
	config := &Config{
		Server: NATSServer,
		Stream: StreamConfig{
			Stream:   "test-stream",
			Subjects: []string{"test-subject"},
		},
		Consumer: "test-consumer",
		MaxWait:  5 * time.Second,
	}

	mockLogger := logging.NewMockLogger(logging.DEBUG)

	natsClient := New(config, mockLogger)
	assert.NotNil(t, natsClient)

	// Check PubSubWrapper struct
	assert.NotNil(t, natsClient)
	assert.NotNil(t, natsClient.Client)

	// Check Client struct
	assert.Equal(t, config, natsClient.Client.Config)
	assert.NotNil(t, natsClient.Client.subManager)

	// Check methods
	assert.NotNil(t, natsClient.DeleteTopic)
	assert.NotNil(t, natsClient.CreateTopic)
	assert.NotNil(t, natsClient.Subscribe)
	assert.NotNil(t, natsClient.Publish)
	assert.NotNil(t, natsClient.Close)

	// Check new methods
	assert.NotNil(t, natsClient.UseLogger)
	assert.NotNil(t, natsClient.UseMetrics)
	assert.NotNil(t, natsClient.UseTracer)
	assert.NotNil(t, natsClient.Connect)

	// Check that Connect hasn't been called yet
	assert.Nil(t, natsClient.Client.connManager)
}

func TestNATSClient_DeleteTopic(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStreamManager := NewMockStreamManagerInterface(ctrl)
	mockConnManager := NewMockConnectionManagerInterface(ctrl)

	client := &Client{
		streamManager: mockStreamManager,
		connManager:   mockConnManager,
		logger:        logging.NewMockLogger(logging.DEBUG),
		Config:        &Config{},
	}

	ctx := t.Context()
	gomock.InOrder(
		mockConnManager.EXPECT().IsConnected().Return(true),
		mockStreamManager.EXPECT().DeleteStream(ctx, "test-topic").Return(nil),
	)

	err := client.DeleteTopic(ctx, "test-topic")
	require.NoError(t, err)
}

func TestNATSClient_DeleteTopic_Error(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStreamManager := NewMockStreamManagerInterface(ctrl)
	mockConnManager := NewMockConnectionManagerInterface(ctrl)
	client := &Client{
		streamManager: mockStreamManager,
		connManager:   mockConnManager,
		logger:        logging.NewMockLogger(logging.DEBUG),
		Config:        &Config{},
	}

	ctx := t.Context()

	expectedErr := errFailedToDeleteStream

	gomock.InOrder(
		mockConnManager.EXPECT().IsConnected().Return(true),
		mockStreamManager.EXPECT().DeleteStream(ctx, "test-topic").Return(expectedErr),
	)

	err := client.DeleteTopic(ctx, "test-topic")
	require.Error(t, err)
	assert.Equal(t, expectedErr, err)
}

func TestNATSClient_CreateTopic(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStreamManager := NewMockStreamManagerInterface(ctrl)
	mockConnManager := NewMockConnectionManagerInterface(ctrl)
	client := &Client{
		streamManager: mockStreamManager,
		connManager:   mockConnManager,
		logger:        logging.NewMockLogger(logging.DEBUG),
		Config:        &Config{},
	}

	ctx := t.Context()

	mockConnManager.EXPECT().IsConnected().Return(true)
	mockStreamManager.EXPECT().
		CreateStream(ctx, &StreamConfig{
			Stream:   "test-topic",
			Subjects: []string{"test-topic"},
		}).Return(nil)

	err := client.CreateTopic(ctx, "test-topic")
	require.NoError(t, err)
}

func TestClient_Connect(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	// Create mocks
	mockLogger := logging.NewMockLogger(logging.DEBUG)
	mockNATSConnector := NewMockNATSConnector(ctrl)
	mockJSCreator := NewMockJetStreamCreator(ctrl)
	mockConn := NewMockConnInterface(ctrl)
	mockJS := NewMockJetStream(ctrl)

	// Set up client with mocks
	client := &Client{
		Config: &Config{
			Server: "nats://localhost:4222",
			Stream: StreamConfig{
				Stream:   "test-stream",
				Subjects: []string{"test-subject"},
			},
			Consumer: "test-consumer",
		},
		logger:           mockLogger,
		natsConnector:    mockNATSConnector,
		jetStreamCreator: mockJSCreator,
	}

	// Set expectations
	mockNATSConnector.EXPECT().Connect("nats://localhost:4222", gomock.Any()).
		Return(mockConn, nil).Times(2)

	mockJSCreator.EXPECT().New(mockConn).Return(mockJS, nil).Times(2)

	_ = client.Connect()

	time.Sleep(100 * time.Millisecond)

	// Assert that the connection manager was set
	assert.NotNil(t, client.connManager)

	// Check for log output
	out := testutil.StdoutOutputForFunc(func() {
		client.logger = logging.NewMockLogger(logging.DEBUG)
		_ = client.Connect()

		time.Sleep(100 * time.Millisecond)
	})

	// Assert that the expected log message is produced
	assert.Contains(t, out, "connecting to NATS server at nats://localhost:4222\n"+
		"Successfully connected to NATS server at nats://localhost:4222\n")
}

func TestClient_ValidateAndPrepare(t *testing.T) {
	client := &Client{
		Config: &Config{},
		logger: logging.NewMockLogger(logging.DEBUG),
	}

	err := validateAndPrepare(client.Config, client.logger)
	require.Error(t, err)

	client.Config = &Config{
		Server: "nats://localhost:4222",
		Stream: StreamConfig{
			Stream:   "test-stream",
			Subjects: []string{"test-subject"},
		},
		Consumer: "test-consumer",
	}

	err = validateAndPrepare(client.Config, client.logger)
	assert.NoError(t, err)
}

func TestClient_ValidateAndPrepareError(t *testing.T) {
	client := &Client{
		Config: &Config{},
		logger: logging.NewMockLogger(logging.DEBUG),
	}

	err := validateAndPrepare(client.Config, client.logger)
	require.Error(t, err)

	client.Config = &Config{
		Server: "",
		Stream: StreamConfig{
			Stream:   "test-stream",
			Subjects: []string{"test-subject"},
		},
		Consumer: "test-consumer",
	}

	err = validateAndPrepare(client.Config, client.logger)
	assert.Error(t, err)
}

func TestClient_UseLogger(t *testing.T) {
	client := &Client{}
	mockLogger := logging.NewMockLogger(logging.DEBUG)

	client.UseLogger(mockLogger)
	assert.Equal(t, mockLogger, client.logger)

	client.UseLogger("not a logger")
	assert.Equal(t, mockLogger, client.logger) // Should not change
}

func TestClient_UseTracer(t *testing.T) {
	client := &Client{}
	mockTracer := noop.NewTracerProvider().Tracer("test")

	client.UseTracer(mockTracer)
	assert.Equal(t, mockTracer, client.tracer)

	client.UseTracer("not a tracer")
	assert.Equal(t, mockTracer, client.tracer) // Should not change
}

func TestClient_UseMetrics(t *testing.T) {
	client := &Client{}
	mockMetrics := NewMockMetrics(gomock.NewController(t))

	client.UseMetrics(mockMetrics)
	assert.Equal(t, mockMetrics, client.metrics)

	client.UseMetrics("not metrics")
	assert.Equal(t, mockMetrics, client.metrics) // Should not change
}

func TestClient_SubscribeWithHandler(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	client, mocks := setupClientAndMocks(t, ctrl)

	var wg sync.WaitGroup

	wg.Add(2) // Two handlers

	t.Run("First_Subscription", func(t *testing.T) {
		testFirstSubscription(t, client, mocks, &wg)
	})

	t.Run("Second_Subscription", func(t *testing.T) {
		testSecondSubscription(t, client, mocks, &wg)
	})

	waitForHandlersToComplete(t, &wg)

	err := client.Close(t.Context())
	require.NoError(t, err)
}

func setupClientAndMocks(t *testing.T, ctrl *gomock.Controller) (*Client, *testMocks) {
	t.Helper()

	mocks := &testMocks{
		connManager:   NewMockConnectionManagerInterface(ctrl),
		jetStream:     NewMockJetStream(ctrl),
		consumer1:     NewMockConsumer(ctrl),
		messageBatch1: NewMockMessageBatch(ctrl),
		msg1:          NewMockMsg(ctrl),
		consumer2:     NewMockConsumer(ctrl),
		messageBatch2: NewMockMessageBatch(ctrl),
		msg2:          NewMockMsg(ctrl),
		subManager:    NewMockSubscriptionManagerInterface(ctrl),
		messageChan1:  make(chan jetstream.Msg, 1),
		messageChan2:  make(chan jetstream.Msg, 1),
		drained1:      make(chan struct{}),
		drained2:      make(chan struct{}),
	}

	// Build the client through New so the happy-path tests also cover its zero-value fields.
	client := New(createTestConfig(), logging.NewMockLogger(logging.DEBUG)).Client
	client.connManager = mocks.connManager
	client.subManager = mocks.subManager

	setupCommonExpectations(mocks)

	return client, mocks
}

func createTestConfig() *Config {
	return &Config{
		Consumer: "test-consumer",
		Stream: StreamConfig{
			Stream:     "test-stream",
			MaxDeliver: 3,
		},
		MaxWait: time.Second,
	}
}

func setupCommonExpectations(mocks *testMocks) {
	mocks.connManager.EXPECT().JetStream().Return(mocks.jetStream, nil).AnyTimes()
	mocks.subManager.EXPECT().Close().Times(1)
	mocks.connManager.EXPECT().Close(gomock.Any()).AnyTimes()
}

func testFirstSubscription(t *testing.T, client *Client, mocks *testMocks, wg *sync.WaitGroup) {
	t.Helper()

	setupFirstSubscriptionExpectations(mocks)

	firstHandlerCalled := make(chan bool, 1)
	firstHandler := createFirstHandler(t, firstHandlerCalled, wg)

	err := client.SubscribeWithHandler(t.Context(), "test-subject", firstHandler)
	require.NoError(t, err)

	mocks.messageChan1 <- mocks.msg1

	close(mocks.messageChan1)

	assertHandlerCalled(t, firstHandlerCalled, "First handler")
	assertDrained(t, mocks.drained1, "First subscription")
}

func testSecondSubscription(t *testing.T, client *Client, mocks *testMocks, wg *sync.WaitGroup) {
	t.Helper()

	setupSecondSubscriptionExpectations(mocks)

	errorHandlerCalled := make(chan bool, 1)
	errorHandler := createErrorHandler(t, errorHandlerCalled, wg)

	err := client.SubscribeWithHandler(t.Context(), "test-subject", errorHandler)
	require.NoError(t, err)

	mocks.messageChan2 <- mocks.msg2

	close(mocks.messageChan2)

	assertHandlerCalled(t, errorHandlerCalled, "Error handler")
	assertDrained(t, mocks.drained2, "Second subscription")
}

func setupFirstSubscriptionExpectations(mocks *testMocks) {
	mocks.jetStream.EXPECT().
		CreateOrUpdateConsumer(gomock.Any(), gomock.Any(), gomock.Any()).
		Return(mocks.consumer1, nil).
		Times(1)

	mocks.consumer1.EXPECT().
		Fetch(gomock.Any(), gomock.Any()).
		Return(mocks.messageBatch1, nil).
		Times(2)

	gomock.InOrder(
		mocks.messageBatch1.EXPECT().
			Messages().
			Return(mocks.messageChan1).
			Times(1),

		mocks.messageBatch1.EXPECT().
			Messages().
			DoAndReturn(func() <-chan jetstream.Msg {
				close(mocks.drained1)

				return nil
			}).
			Times(1),
	)

	mocks.messageBatch1.EXPECT().
		Error().
		Return(nil).
		Times(1)

	mocks.msg1.EXPECT().
		Ack().
		Return(nil).
		Times(1)
}

func setupSecondSubscriptionExpectations(mocks *testMocks) {
	mocks.jetStream.EXPECT().
		CreateOrUpdateConsumer(gomock.Any(), gomock.Any(), gomock.Any()).
		Return(mocks.consumer2, nil).
		Times(1)

	mocks.consumer2.EXPECT().
		Fetch(gomock.Any(), gomock.Any()).
		Return(mocks.messageBatch2, nil).
		Times(2)

	gomock.InOrder(
		mocks.messageBatch2.EXPECT().
			Messages().
			Return(mocks.messageChan2).
			Times(1),

		mocks.messageBatch2.EXPECT().
			Messages().
			DoAndReturn(func() <-chan jetstream.Msg {
				close(mocks.drained2)

				return nil
			}).
			Times(1),
	)

	mocks.messageBatch2.EXPECT().
		Error().
		Return(nil).
		Times(1)

	mocks.msg2.EXPECT().
		Nak().
		Return(nil).
		Times(1)
}

func createFirstHandler(t *testing.T, handlerCalled chan<- bool, wg *sync.WaitGroup) func(context.Context, jetstream.Msg) error {
	t.Helper()

	return func(context.Context, jetstream.Msg) error {
		t.Log("First handler called")

		handlerCalled <- true

		wg.Done()

		return nil
	}
}

func createErrorHandler(t *testing.T, handlerCalled chan<- bool, wg *sync.WaitGroup) func(context.Context, jetstream.Msg) error {
	t.Helper()

	return func(context.Context, jetstream.Msg) error {
		t.Log("Error handler called")

		handlerCalled <- true

		t.Logf("Error handling message: %v", errHandlerError)
		t.Logf("Error processing message: %v", errHandlerError)

		wg.Done()

		return errHandlerError
	}
}

func assertHandlerCalled(t *testing.T, handlerCalled <-chan bool, handlerName string) {
	t.Helper()

	select {
	case <-handlerCalled:
		t.Logf("%s was called successfully", handlerName)
	case <-time.After(time.Second * 5):
		t.Fatalf("%s was not called within the expected time", handlerName)
	}
}

// assertDrained waits for the subscription goroutine to finish its work after the handler returns (ack or nak,
// then the next fetch), which the handler's own completion signal does not cover.
func assertDrained(t *testing.T, drained <-chan struct{}, name string) {
	t.Helper()

	select {
	case <-drained:
	case <-time.After(time.Second * 5):
		t.Fatalf("%s did not fetch its next batch within the expected time", name)
	}
}

func waitForHandlersToComplete(t *testing.T, wg *sync.WaitGroup) {
	t.Helper()

	done := make(chan struct{})

	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		// All handlers completed
	case <-time.After(5 * time.Second):
		t.Fatal("Handlers did not complete within the expected time")
	}
}

type testMocks struct {
	connManager   *MockConnectionManagerInterface
	jetStream     *MockJetStream
	consumer1     *MockConsumer
	messageBatch1 *MockMessageBatch
	messageChan1  chan jetstream.Msg
	msg1          *MockMsg
	consumer2     *MockConsumer
	messageBatch2 *MockMessageBatch
	messageChan2  chan jetstream.Msg
	msg2          *MockMsg
	subManager    *MockSubscriptionManagerInterface
	// drained1 and drained2 are closed once a subscription loop has handled its message and gone back for
	// the next batch, so a test can wait for the loop's trailing mock calls before the controller verifies.
	drained1 chan struct{}
	drained2 chan struct{}
}

func TestClient_CreateStream(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStreamManager := NewMockStreamManagerInterface(ctrl)
	mockConnManager := NewMockConnectionManagerInterface(ctrl)
	client := &Client{
		connManager:   mockConnManager,
		streamManager: mockStreamManager,
	}

	cfg := StreamConfig{
		Stream:   "test-stream",
		Subjects: []string{"test-subject"},
	}

	mockConnManager.EXPECT().IsConnected().Return(true)
	mockStreamManager.EXPECT().CreateStream(gomock.Any(), &cfg).Return(nil)

	err := client.CreateStream(t.Context(), &cfg)
	require.NoError(t, err)
}

func TestClient_DeleteStream(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStreamManager := NewMockStreamManagerInterface(ctrl)
	mockConnManager := NewMockConnectionManagerInterface(ctrl)
	client := &Client{
		connManager:   mockConnManager,
		streamManager: mockStreamManager,
	}

	mockConnManager.EXPECT().IsConnected().Return(true)
	mockStreamManager.EXPECT().DeleteStream(gomock.Any(), "test-stream").Return(nil)

	err := client.DeleteStream(t.Context(), "test-stream")
	require.NoError(t, err)
}

func TestClient_CreateOrUpdateStream(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStreamManager := NewMockStreamManagerInterface(ctrl)
	mockConnManager := NewMockConnectionManagerInterface(ctrl)
	mockStream := NewMockStream(ctrl)
	client := &Client{
		connManager:   mockConnManager,
		streamManager: mockStreamManager,
	}

	cfg := jetstream.StreamConfig{
		Name:     "test-stream",
		Subjects: []string{"test-subject"},
	}

	mockConnManager.EXPECT().IsConnected().Return(true)
	mockStreamManager.EXPECT().CreateOrUpdateStream(gomock.Any(), &cfg).Return(mockStream, nil)

	stream, err := client.CreateOrUpdateStream(t.Context(), &cfg)
	require.NoError(t, err)
	assert.Equal(t, mockStream, stream)
}

func Test_checkClient(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConn := NewMockConnectionManagerInterface(ctrl)

	tests := []struct {
		name     string
		client   *Client
		mockCall *gomock.Call
		expErr   error
	}{
		{name: "nil client", client: nil, expErr: errClientNotConnected},
		{name: "nil connManager", client: &Client{connManager: nil}, expErr: errClientNotConnected},
		{name: "not connected to NATS server", client: &Client{connManager: mockConn},
			mockCall: mockConn.EXPECT().IsConnected().Return(false), expErr: errClientNotConnected},
		{name: "valid client", client: &Client{connManager: mockConn},
			mockCall: mockConn.EXPECT().IsConnected().Return(true), expErr: nil},
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkClient(tt.client)

			assert.Equalf(t, tt.expErr, err, "Test[%d] failed - %s", i, tt.name)
		})
	}
}

func TestClient_retryConnect(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockNATSConnector := NewMockNATSConnector(ctrl)
	mockJSCreator := NewMockJetStreamCreator(ctrl)
	mockConn := NewMockConnInterface(ctrl)
	mockJS := NewMockJetStream(ctrl)
	logger := logging.NewMockLogger(logging.DEBUG)
	subs := make(map[string]context.CancelFunc)
	cfg := Config{Server: "nats://localhost:4222",
		Stream:   StreamConfig{Stream: "test_stream", Subjects: []string{"test_subject"}},
		Consumer: "test_consumer",
	}

	tests := []struct {
		name        string
		setupMocks  func(*Client, *MockNATSConnector, *MockJetStreamCreator, *MockConnInterface, *MockJetStream)
		connSuccess bool
	}{
		{
			name: "successful connection on first attempt",
			setupMocks: func(client *Client, mockNATSConnector *MockNATSConnector, mockJSCreator *MockJetStreamCreator,
				mockConn *MockConnInterface, mockJS *MockJetStream) {
				gomock.InOrder(
					mockNATSConnector.EXPECT().Connect(client.Config.Server, gomock.Any()).
						Return(mockConn, nil).MaxTimes(1),
					mockJSCreator.EXPECT().New(mockConn).Return(mockJS, nil).MaxTimes(1),
				)
			},
			connSuccess: true,
		},
		{
			name: "successful connection after retries",
			setupMocks: func(client *Client, mockNATSConnector *MockNATSConnector, mockJSCreator *MockJetStreamCreator,
				mockConn *MockConnInterface, mockJS *MockJetStream) {
				gomock.InOrder(
					// First attempt fails
					mockNATSConnector.EXPECT().Connect(client.Config.Server, gomock.Any()).
						Return(nil, errConnectionError).MaxTimes(1),
					// Second attempt succeeds
					mockNATSConnector.EXPECT().Connect(client.Config.Server, gomock.Any()).
						Return(mockConn, nil).MaxTimes(1),
					mockJSCreator.EXPECT().New(mockConn).
						Return(mockJS, nil),
				)
			},
		},
		{
			name: "JetStream creation fails after successful connection",
			setupMocks: func(client *Client, mockNATSConnector *MockNATSConnector, mockJSCreator *MockJetStreamCreator,
				mockConn *MockConnInterface, mockJS *MockJetStream) {
				gomock.InOrder(
					// Connection succeeds but JetStream creation fails
					mockNATSConnector.EXPECT().Connect(client.Config.Server, gomock.Any()).Return(mockConn, nil),
					mockJSCreator.EXPECT().New(mockConn).Return(nil, errConnectionError),
					mockConn.EXPECT().Close(),
					// Retry succeeds
					mockNATSConnector.EXPECT().Connect(client.Config.Server, gomock.Any()).Return(mockConn, nil),
					mockJSCreator.EXPECT().New(mockConn).Return(mockJS, nil),
				)
			},
		},
	}

	for _, tt := range tests {
		client := &Client{
			Config:           &cfg,
			logger:           logger,
			natsConnector:    mockNATSConnector,
			jetStreamCreator: mockJSCreator,
			subscriptions:    subs,
		}

		tt.setupMocks(client, mockNATSConnector, mockJSCreator, mockConn, mockJS)
		client.retryConnect()
		time.Sleep(500 * time.Millisecond)

		if tt.connSuccess {
			assert.NotNil(t, client.connManager)
			assert.NotNil(t, client.streamManager)
			assert.NotNil(t, client.subManager)
		}
	}
}

func TestClient_GetJetStreamStatus(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	jStream := NewMockJetStream(ctrl)

	tests := []struct {
		name     string
		mockCall *gomock.Call
		want     string
		wantErr  error
	}{
		{name: "status OK", want: jetStreamStatusOK,
			mockCall: jStream.EXPECT().AccountInfo(gomock.Any()).Return(nil, nil)},
		{name: "error in jetstream", want: jetStreamStatusError, wantErr: errJetStream,
			mockCall: jStream.EXPECT().AccountInfo(gomock.Any()).Return(nil, errJetStream)},
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()

			got, err := GetJetStreamStatus(ctx, jStream)

			assert.Equalf(t, tt.wantErr, err, "Test[%d] failed- %s", i, tt.name)
			assert.Equalf(t, tt.want, got, "Test[%d] failed- %s", i, tt.name)
		})
	}
}

func TestClient_establishConnection(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockNATSConnector := NewMockNATSConnector(ctrl)
	mockJSCreator := NewMockJetStreamCreator(ctrl)
	mockConn := NewMockConnInterface(ctrl)
	mockJS := NewMockJetStream(ctrl)
	logger := logging.NewMockLogger(logging.DEBUG)
	cfg := Config{
		Server: "nats://localhost:4222",
		Stream: StreamConfig{
			Stream:   "test_stream",
			Subjects: []string{"test_subject"},
		},
		Consumer: "test_consumer",
	}

	tests := []struct {
		name       string
		client     *Client
		setupMocks func(*Client, *MockNATSConnector, *MockJetStreamCreator, *MockConnInterface, *MockJetStream)
		wantErr    error
	}{
		{
			name: "successful connection",
			setupMocks: func(client *Client, mockNATSConnector *MockNATSConnector, _ *MockJetStreamCreator,
				_ *MockConnInterface, mockJS *MockJetStream) {
				gomock.InOrder(
					mockNATSConnector.EXPECT().Connect(client.Config.Server, gomock.Any()).
						Return(mockConn, nil),
					mockJSCreator.EXPECT().New(mockConn).Return(mockJS, nil),
				)
			},
			wantErr: nil,
		},
		{
			name: "connection failure",
			setupMocks: func(client *Client, mockNATSConnector *MockNATSConnector, _ *MockJetStreamCreator,
				_ *MockConnInterface, _ *MockJetStream) {
				mockNATSConnector.EXPECT().Connect(client.Config.Server, gomock.Any()).
					Return(nil, errConnectionError)
			},
			wantErr: errConnectionError,
		},
		{
			name: "connected without a jetstream context",
			setupMocks: func(client *Client, mockNATSConnector *MockNATSConnector, mockJSCreator *MockJetStreamCreator,
				mockConn *MockConnInterface, _ *MockJetStream) {
				gomock.InOrder(
					mockNATSConnector.EXPECT().Connect(client.Config.Server, gomock.Any()).
						Return(mockConn, nil),
					mockJSCreator.EXPECT().New(mockConn).Return(nil, nil),
				)
			},
			wantErr: errJetStreamNotConfigured,
		},
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &Client{
				Config:           &cfg,
				logger:           logger,
				natsConnector:    mockNATSConnector,
				jetStreamCreator: mockJSCreator,
			}

			tt.setupMocks(client, mockNATSConnector, mockJSCreator, mockConn, mockJS)

			err := client.establishConnection()

			assert.Equalf(t, tt.wantErr, err, "Test[%d] failed - %s", i, tt.name)
		})
	}
}

func TestClient_Query_Success(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConnManager := NewMockConnectionManagerInterface(ctrl)
	mockJetStream := NewMockJetStream(ctrl)
	mockConsumer := NewMockConsumer(ctrl)
	mockMessageBatch := NewMockMessageBatch(ctrl)
	mockLogger := logging.NewMockLogger(logging.DEBUG)

	client := &Client{
		connManager: mockConnManager,
		logger:      mockLogger,
		Config: &Config{
			Stream: StreamConfig{
				Stream: "test-stream",
			},
			MaxWait: 5 * time.Second,
		},
	}

	query := "test-subject"
	expectedMessages := []byte("message1\nmessage2")

	// Mock expectations
	mockConnManager.EXPECT().IsConnected().Return(true)
	mockConnManager.EXPECT().JetStream().Return(mockJetStream, nil)
	mockJetStream.EXPECT().CreateOrUpdateConsumer(gomock.Any(),
		"test-stream", gomock.Any()).Return(mockConsumer, nil)
	mockConsumer.EXPECT().CachedInfo().AnyTimes().Return(&jetstream.ConsumerInfo{
		Config: jetstream.ConsumerConfig{FilterSubject: "test-subject"}})
	mockConsumer.EXPECT().Info(gomock.Any()).Return(&jetstream.ConsumerInfo{Name: "test-stream"}, nil)
	mockJetStream.EXPECT().DeleteConsumer(gomock.Any(), "test-stream", gomock.Any()).Return(nil)
	mockConsumer.EXPECT().Fetch(2, gomock.Any()).Return(mockMessageBatch, nil).Times(1)

	// Mock message channel
	messageChannel := make(chan jetstream.Msg, 2)
	messageChannel <- newMockMessage("message1")

	messageChannel <- newMockMessage("message2")

	close(messageChannel)

	mockMessageBatch.EXPECT().Messages().Return(messageChannel)

	// Call the Query method
	result, err := client.Query(t.Context(), query, 2*time.Second, 2)

	// Assertions
	require.NoError(t, err)
	require.Equal(t, expectedMessages, result)
}

// Helper function to create a mock message.
func newMockMessage(data string) jetstream.Msg {
	ctrl := gomock.NewController(nil)
	mockMsg := NewMockMsg(ctrl)
	mockMsg.EXPECT().Data().Return([]byte(data)).AnyTimes()
	mockMsg.EXPECT().Ack().Return(nil).AnyTimes()

	return mockMsg
}

func TestClient_Query_EmptyQuery(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConnManager := NewMockConnectionManagerInterface(ctrl)
	mockConnManager.EXPECT().IsConnected().Return(true).AnyTimes()

	client := &Client{
		connManager: mockConnManager,
		logger:      logging.NewMockLogger(logging.DEBUG),
	}

	query := ""

	result, err := client.Query(t.Context(), query)

	require.Error(t, err)
	require.Nil(t, result)
	require.Equal(t, errEmptySubject, err)
}

func TestClient_Query_ClientNotConnected(t *testing.T) {
	client := &Client{
		logger: logging.NewMockLogger(logging.DEBUG),
	}

	query := "test-subject"

	result, err := client.Query(t.Context(), query)

	require.Error(t, err)
	require.Nil(t, result)
	require.Equal(t, errClientNotConnected, err)
}

func TestClient_Query_JetStreamError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConnManager := NewMockConnectionManagerInterface(ctrl)
	mockLogger := logging.NewMockLogger(logging.DEBUG)

	client := &Client{
		connManager: mockConnManager,
		logger:      mockLogger,
	}

	query := "test-subject"

	mockConnManager.EXPECT().IsConnected().Return(true)
	mockConnManager.EXPECT().JetStream().Return(nil, errJetStream)

	result, err := client.Query(t.Context(), query)

	require.Error(t, err)
	require.Nil(t, result)
	require.Contains(t, err.Error(), errJetStream.Error())
}

func TestClient_Query_ConsumerCreationError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConnManager := NewMockConnectionManagerInterface(ctrl)
	mockJetStream := NewMockJetStream(ctrl)
	mockLogger := logging.NewMockLogger(logging.DEBUG)

	client := &Client{
		connManager: mockConnManager,
		logger:      mockLogger,
		Config: &Config{
			Stream: StreamConfig{
				Stream: "test-stream",
			},
		},
	}

	query := "test-subject"

	mockConnManager.EXPECT().IsConnected().Return(true)
	mockConnManager.EXPECT().JetStream().Return(mockJetStream, nil)
	mockJetStream.EXPECT().CreateOrUpdateConsumer(gomock.Any(), "test-stream", gomock.Any()).
		Return(nil, errConsumerCreationError)

	result, err := client.Query(t.Context(), query)

	require.Error(t, err)
	require.Nil(t, result)
	require.Contains(t, err.Error(), errConsumerCreationError.Error())
}

func TestClient_Query_MessageFetchError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConnManager := NewMockConnectionManagerInterface(ctrl)
	mockJetStream := NewMockJetStream(ctrl)
	mockConsumer := NewMockConsumer(ctrl)
	mockMessageBatch := NewMockMessageBatch(ctrl)
	mockLogger := logging.NewMockLogger(logging.DEBUG)

	client := &Client{
		connManager: mockConnManager,
		logger:      mockLogger,
		Config: &Config{
			Stream: StreamConfig{
				Stream: "test-stream",
			},
			MaxWait: 5 * time.Second,
		},
	}

	query := "test-subject"

	// Mock expectations
	mockConnManager.EXPECT().IsConnected().Return(true)
	mockConnManager.EXPECT().JetStream().Return(mockJetStream, nil)
	mockJetStream.EXPECT().CreateOrUpdateConsumer(gomock.Any(),
		"test-stream", gomock.Any()).Return(mockConsumer, nil)
	mockConsumer.EXPECT().Fetch(gomock.Any(), gomock.Any()).Return(mockMessageBatch, errHandlerError)
	mockJetStream.EXPECT().DeleteConsumer(gomock.Any(), "test-stream", gomock.Any()).Return(nil)
	mockConsumer.EXPECT().Info(gomock.Any()).Return(&jetstream.ConsumerInfo{Name: "test-stream"}, nil)

	// Call the Query method
	result, err := client.Query(t.Context(), query)

	// Assertions
	require.Error(t, err)
	require.Nil(t, result)
	require.Contains(t, err.Error(), errHandlerError.Error())
}

func TestClient_Connect_Failures(t *testing.T) {
	validConfig := Config{
		Server:   NATSServer,
		Stream:   StreamConfig{Stream: "test-stream", Subjects: []string{"test-subject"}},
		Consumer: "test-consumer",
	}

	tests := []struct {
		name string
		cfg  Config
		// setupMocks returns a channel that is closed once any background retry has done its work.
		setupMocks func(connector *MockNATSConnector, creator *MockJetStreamCreator, conn *MockConnInterface,
			js *MockJetStream) <-chan struct{}
		expErr    error
		expStderr string
	}{
		{
			name: "invalid configuration is rejected before dialing",
			cfg:  Config{},
			setupMocks: func(*MockNATSConnector, *MockJetStreamCreator, *MockConnInterface, *MockJetStream) <-chan struct{} {
				done := make(chan struct{})
				close(done)

				return done
			},
			expErr:    errServerNotProvided,
			expStderr: "could not initialize NATS jStream",
		},
		{
			name: "failed connection is reported and retried in the background",
			cfg:  validConfig,
			setupMocks: func(connector *MockNATSConnector, creator *MockJetStreamCreator, conn *MockConnInterface,
				js *MockJetStream) <-chan struct{} {
				done := make(chan struct{})

				gomock.InOrder(
					connector.EXPECT().Connect(NATSServer, gomock.Any()).Return(nil, errConnectionError),
					connector.EXPECT().Connect(NATSServer, gomock.Any()).Return(conn, nil),
					creator.EXPECT().New(conn).DoAndReturn(func(ConnInterface) (jetstream.JetStream, error) {
						close(done)

						return js, nil
					}),
				)

				return done
			},
			expErr:    errConnectionError,
			expStderr: "failed to connect to NATS server at " + NATSServer,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			connector := NewMockNATSConnector(ctrl)
			creator := NewMockJetStreamCreator(ctrl)

			done := tt.setupMocks(connector, creator, NewMockConnInterface(ctrl), NewMockJetStream(ctrl))

			var err error

			stderr := testutil.StderrOutputForFunc(func() {
				cfg := tt.cfg
				client := &Client{
					Config:           &cfg,
					logger:           logging.NewMockLogger(logging.DEBUG),
					natsConnector:    connector,
					jetStreamCreator: creator,
				}

				err = client.Connect()
			})

			require.ErrorIs(t, err, tt.expErr)
			assert.Contains(t, stderr, tt.expStderr)

			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("background retry did not reconnect")
			}
		})
	}
}

// TestClient_Subscribe_WaitsForConnection covers both waits in Subscribe. Each costs one
// defaultRetryTimeout of wall clock, because the production loop sleeps between attempts.
func TestClient_Subscribe_WaitsForConnection(t *testing.T) {
	msg := pubsub.NewMessage(t.Context())

	tests := []struct {
		name       string
		setupMocks func(connManager *MockConnectionManagerInterface, subManager *MockSubscriptionManagerInterface,
			js *MockJetStream)
		expMsg *pubsub.Message
		expErr error
	}{
		{
			name: "not connected gives up after one wait",
			setupMocks: func(connManager *MockConnectionManagerInterface, _ *MockSubscriptionManagerInterface, _ *MockJetStream) {
				connManager.EXPECT().IsConnected().Return(false)
			},
			expMsg: nil,
			expErr: errClientNotConnected,
		},
		{
			name: "missing jetstream is retried until available",
			setupMocks: func(connManager *MockConnectionManagerInterface, subManager *MockSubscriptionManagerInterface,
				js *MockJetStream) {
				connManager.EXPECT().IsConnected().Return(true).Times(2)
				gomock.InOrder(
					connManager.EXPECT().JetStream().Return(nil, errJetStreamNotConfigured),
					connManager.EXPECT().JetStream().Return(js, nil),
				)
				subManager.EXPECT().Subscribe(gomock.Any(), "test-subject", js, gomock.Any(), gomock.Any(), gomock.Any()).
					Return(msg, nil)
			},
			expMsg: msg,
			expErr: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			connManager := NewMockConnectionManagerInterface(ctrl)
			subManager := NewMockSubscriptionManagerInterface(ctrl)

			tt.setupMocks(connManager, subManager, NewMockJetStream(ctrl))

			client := &Client{
				connManager: connManager,
				subManager:  subManager,
				Config:      &Config{},
				logger:      logging.NewMockLogger(logging.DEBUG),
			}

			got, err := client.Subscribe(t.Context(), "test-subject")

			require.ErrorIs(t, err, tt.expErr)
			assert.Equal(t, tt.expMsg, got)
		})
	}
}

func TestClient_SubscribeWithHandler_Errors(t *testing.T) {
	tests := []struct {
		name       string
		setupMocks func(connManager *MockConnectionManagerInterface, js *MockJetStream)
		expErr     error
	}{
		{
			name: "jetstream unavailable",
			setupMocks: func(connManager *MockConnectionManagerInterface, _ *MockJetStream) {
				connManager.EXPECT().JetStream().Return(nil, errJetStreamNotConfigured)
			},
			expErr: errJetStreamNotConfigured,
		},
		{
			name: "consumer creation fails",
			setupMocks: func(connManager *MockConnectionManagerInterface, js *MockJetStream) {
				connManager.EXPECT().JetStream().Return(js, nil)
				js.EXPECT().CreateOrUpdateConsumer(gomock.Any(), "test-stream", jetstream.ConsumerConfig{
					Durable:       "test-consumer_orders_created",
					AckPolicy:     jetstream.AckExplicitPolicy,
					FilterSubject: "orders.created",
					DeliverPolicy: jetstream.DeliverNewPolicy,
				}).Return(nil, errConsumerCreationError)
			},
			expErr: errConsumerCreationError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			connManager := NewMockConnectionManagerInterface(ctrl)
			tt.setupMocks(connManager, NewMockJetStream(ctrl))

			// A stale subscription for the subject must be canceled even when resubscribing fails.
			staleCtx, staleCancel := context.WithCancel(t.Context())
			defer staleCancel()

			client := &Client{
				connManager:   connManager,
				subscriptions: map[string]context.CancelFunc{"orders.created": staleCancel},
				Config:        &Config{Consumer: "test-consumer", Stream: StreamConfig{Stream: "test-stream"}},
				logger:        logging.NewMockLogger(logging.DEBUG),
			}

			err := client.SubscribeWithHandler(t.Context(), "orders.created",
				func(context.Context, jetstream.Msg) error { return nil })

			require.ErrorIs(t, err, tt.expErr)
			require.ErrorIs(t, staleCtx.Err(), context.Canceled)
			assert.NotContains(t, client.subscriptions, "orders.created")
		})
	}
}

func TestClient_SubscribeWithHandler_ClientFromNew(t *testing.T) {
	ctrl := gomock.NewController(t)

	connManager := NewMockConnectionManagerInterface(ctrl)
	js := NewMockJetStream(ctrl)
	cons := NewMockConsumer(ctrl)

	fetched := make(chan struct{})
	release := make(chan struct{})

	connManager.EXPECT().JetStream().Return(js, nil)
	js.EXPECT().CreateOrUpdateConsumer(gomock.Any(), "test-stream", gomock.Any()).Return(cons, nil)
	cons.EXPECT().Fetch(1, gomock.Any()).DoAndReturn(
		func(int, ...jetstream.FetchOpt) (jetstream.MessageBatch, error) {
			close(fetched)
			<-release

			return nil, context.DeadlineExceeded
		}).Times(1)

	w := New(&Config{Consumer: "test-consumer", Stream: StreamConfig{Stream: "test-stream"}, MaxWait: time.Second},
		logging.NewMockLogger(logging.DEBUG))
	w.Client.connManager = connManager

	ctx, cancel := context.WithCancel(t.Context())

	// Panics with "assignment to entry in nil map" on the old code: New leaves subscriptions nil
	// and SubscribeWithHandler writes to it (client.go, c.subscriptions[subject] = cancel).
	err := w.Client.SubscribeWithHandler(ctx, "orders.created",
		func(context.Context, jetstream.Msg) error { return nil })

	require.NoError(t, err)
	assert.Contains(t, w.Client.subscriptions, "orders.created")

	<-fetched
	cancel()
	close(release)
}

func TestNATSClient_Close_CancelsHandlerSubscriptions(t *testing.T) {
	ctrl := gomock.NewController(t)

	connManager := NewMockConnectionManagerInterface(ctrl)
	subManager := NewMockSubscriptionManagerInterface(ctrl)

	connManager.EXPECT().Close(gomock.Any())
	subManager.EXPECT().Close()

	w := New(createTestConfig(), logging.NewMockLogger(logging.DEBUG))
	w.Client.connManager = connManager
	w.Client.subManager = subManager

	subCtx, cancel := context.WithCancel(t.Context())
	defer cancel()

	w.Client.subscriptions = map[string]context.CancelFunc{"orders.created": cancel}

	require.NoError(t, w.Client.Close(t.Context()))

	// Fails on the old code: Close never touches subscriptions, so subCtx.Err() is nil.
	require.ErrorIs(t, subCtx.Err(), context.Canceled)
	assert.Empty(t, w.Client.subscriptions)
}

func TestClient_StreamOperations_NotConnected(t *testing.T) {
	tests := []struct {
		name string
		call func(c *Client) error
	}{
		{name: "CreateTopic", call: func(c *Client) error { return c.CreateTopic(t.Context(), "topic") }},
		{name: "DeleteTopic", call: func(c *Client) error { return c.DeleteTopic(t.Context(), "topic") }},
		{name: "CreateStream", call: func(c *Client) error { return c.CreateStream(t.Context(), &StreamConfig{Stream: "s"}) }},
		{name: "DeleteStream", call: func(c *Client) error { return c.DeleteStream(t.Context(), "s") }},
		{name: "CreateOrUpdateStream", call: func(c *Client) error {
			_, err := c.CreateOrUpdateStream(t.Context(), &jetstream.StreamConfig{Name: "s"})
			return err
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			connManager := NewMockConnectionManagerInterface(ctrl)
			connManager.EXPECT().IsConnected().Return(false)

			// A strict stream-manager mock: any call reaching it fails the test.
			client := &Client{connManager: connManager, streamManager: NewMockStreamManagerInterface(ctrl)}

			require.ErrorIs(t, tt.call(client), errClientNotConnected)
		})
	}
}

func TestNATSClient_CreateTopic_Migrations(t *testing.T) {
	ctrl := gomock.NewController(t)

	connManager := NewMockConnectionManagerInterface(ctrl)
	streamManager := NewMockStreamManagerInterface(ctrl)

	connManager.EXPECT().IsConnected().Return(true)
	streamManager.EXPECT().CreateStream(gomock.Any(), &StreamConfig{
		Stream:    goFrNatsStreamName,
		Subjects:  []string{goFrNatsStreamName},
		MaxBytes:  defaultMaxBytes,
		Storage:   "file",
		Retention: "limits",
		MaxAge:    365 * 24 * time.Hour,
	}).Return(nil)

	client := &Client{connManager: connManager, streamManager: streamManager}

	require.NoError(t, client.CreateTopic(t.Context(), goFrNatsStreamName))
}

// TestClient_Query_WithoutMaxWait_ReturnsMessages runs the real nats.go fetch against an embedded JetStream
// server, because a mocked Consumer never runs the FetchMaxWait option that rejects a zero duration.
func TestClient_Query_WithoutMaxWait_ReturnsMessages(t *testing.T) {
	ns, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: t.TempDir()})
	require.NoError(t, err)

	go ns.Start()

	require.True(t, ns.ReadyForConnections(10*time.Second), "NATS server not ready")

	defer func() { ns.Shutdown(); ns.WaitForShutdown() }()

	metrics := NewMockMetrics(gomock.NewController(t))
	metrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	client := New(&Config{
		Server:   ns.ClientURL(),
		Stream:   StreamConfig{Stream: "orders", Subjects: []string{"orders"}},
		Consumer: "c1",
	}, logging.NewMockLogger(logging.FATAL))
	client.UseMetrics(metrics)

	require.NoError(t, client.Client.Connect())

	defer client.Client.Close(t.Context())

	require.NoError(t, client.Client.CreateStream(t.Context(), &StreamConfig{Stream: "orders", Subjects: []string{"orders"}}))
	require.NoError(t, client.Publish(t.Context(), "orders", []byte("x")))

	got, err := client.Query(t.Context(), "orders", 2*time.Second, 1)

	require.NoError(t, err)
	assert.Contains(t, string(got), "x")
}

// reconnectClient builds a Client whose subManager was created before the (re)connect,
// the way New does, and whose connector succeeds.
func reconnectClient(t *testing.T, existing SubscriptionManagerInterface) *Client {
	t.Helper()

	ctrl := gomock.NewController(t)

	connector := NewMockNATSConnector(ctrl)
	jsCreator := NewMockJetStreamCreator(ctrl)
	conn := NewMockConnInterface(ctrl)
	js := NewMockJetStream(ctrl)

	connector.EXPECT().Connect(gomock.Any(), gomock.Any()).Return(conn, nil).AnyTimes()
	jsCreator.EXPECT().New(conn).Return(js, nil).AnyTimes()
	conn.EXPECT().Status().Return(nats.CONNECTED).AnyTimes()
	conn.EXPECT().Close().AnyTimes()

	// Readers racing the connect may reach JetStream once the managers are published.
	js.EXPECT().AccountInfo(gomock.Any()).Return(&jetstream.AccountInfo{}, nil).AnyTimes()
	js.EXPECT().CreateStream(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()

	return &Client{
		Config:           createTestConfig(),
		logger:           logging.NewMockLogger(logging.DEBUG),
		natsConnector:    connector,
		jetStreamCreator: jsCreator,
		subManager:       existing,
	}
}

func TestClient_establishConnection_KeepsSubManager(t *testing.T) {
	existing := NewMockSubscriptionManagerInterface(gomock.NewController(t))
	client := reconnectClient(t, existing)

	require.NoError(t, client.establishConnection())

	// Fails on the old code: establishConnection replaced subManager with a new one
	// (client_helper.go:28), so a Subscribe that ran before the connect was orphaned.
	assert.Same(t, existing, client.subManager)
	assert.NotNil(t, client.connManager)
	assert.NotNil(t, client.streamManager)
}

func TestClient_Close_ClosesSubManagerUsedBeforeReconnect(t *testing.T) {
	existing := NewMockSubscriptionManagerInterface(gomock.NewController(t))
	client := reconnectClient(t, existing)

	// Fails on the old code: Close reached the replacement subManager, so the
	// original never got its Close call and gomock reports the missing call.
	existing.EXPECT().Close().Times(1)

	require.NoError(t, client.establishConnection())
	require.NoError(t, client.Close(t.Context()))
}

// TestClient_ReconnectRace only detects the race when the suite runs with -race.
func TestClient_ReconnectRace(t *testing.T) {
	client := reconnectClient(t, NewMockSubscriptionManagerInterface(gomock.NewController(t)))

	const readers = 8

	start := make(chan struct{})

	var wg sync.WaitGroup

	wg.Add(1)

	go func() {
		defer wg.Done()

		<-start

		assert.NoError(t, client.establishConnection())
	}()

	for range readers {
		wg.Add(1)

		go func() {
			defer wg.Done()

			<-start

			_ = client.Health()
			_, _ = client.Query(t.Context(), "")
			_ = client.CreateStream(t.Context(), &StreamConfig{Stream: "s"})
		}()
	}

	close(start)
	wg.Wait()
}
