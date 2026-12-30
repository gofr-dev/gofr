package google

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	gcPubSub "cloud.google.com/go/pubsub" //nolint:staticcheck // the package under test is still on pubsub v1; the v2 migration is a separate change
	"cloud.google.com/go/pubsub/pstest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/mock/gomock"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	grpcstatus "google.golang.org/grpc/status"

	"gofr.dev/pkg/gofr/datasource/pubsub"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

var (
	errTopicExists        = errors.New("topic already exists")
	errTopicExistsWrapped = fmt.Errorf("Topic already exists: %w", errTopicExists)

	errTestSentinel = errors.New("test-error")
)

func getGoogleClient(t *testing.T) *gcPubSub.Client {
	t.Helper()

	srv := pstest.NewServer()

	conn, err := grpc.NewClient(srv.Addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Errorf("could not initialize a connection to dummy server")
	}

	client, err := gcPubSub.NewClient(t.Context(), "project", option.WithGRPCConn(conn))
	if err != nil {
		t.Errorf("could not initialize a test client")
	}

	return client
}

func TestGoogleClient_New_InvalidConfig(t *testing.T) {
	var g *googleClient

	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	out := testutil.StderrOutputForFunc(func() {
		logger := logging.NewMockLogger(logging.ERROR)

		g = New(Config{}, logger, NewMockMetrics(ctrl))
	})

	assert.Nil(t, g)

	assert.Contains(t, out, "could not configure google pubsub")
}

func TestGoogleClient_New_EmptyClient(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)

	logger := logging.NewMockLogger(logging.DEBUG)

	config := Config{ProjectID: "test", SubscriptionName: "test"}

	client := New(config, logger, mockMetrics)

	require.Nil(t, client.client, "TestGoogleClient_New_EmptyClient Failed!")

	require.Equal(t, config, client.Config, "TestGoogleClient_New_EmptyClient Failed!")
}

func TestGoogleClient_Publish_Success(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)

	topic := "test-topic"

	message := []byte("test message")

	out := testutil.StdoutOutputForFunc(func() {
		g := &googleClient{
			logger: logging.NewMockLogger(logging.DEBUG),
			client: client,
			Config: Config{
				ProjectID:        "test",
				SubscriptionName: "sub",
			},
			metrics: mockMetrics,
		}

		mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_publish_total_count", "topic", topic)

		mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_publish_success_count", "topic", topic)

		err := g.Publish(t.Context(), topic, message)

		require.NoError(t, err)
	})

	assert.Contains(t, out, "PUB")
	assert.Contains(t, out, "test message")
	assert.Contains(t, out, "test-topic")
	assert.Contains(t, out, "test")
	assert.Contains(t, out, "GCP")
}

func TestGoogleClient_PublishTopic_Error(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)

	g := &googleClient{client: getGoogleClient(t), Config: Config{
		ProjectID:        "test",
		SubscriptionName: "sub",
	}, metrics: mockMetrics, logger: logging.NewMockLogger(logging.DEBUG)}

	defer g.client.Close()

	ctx, cancel := context.WithCancel(t.Context())

	cancel()

	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_publish_total_count", "topic", "test-topic")

	err := g.Publish(ctx, "test-topic", []byte(""))

	require.ErrorContains(t, err, "context canceled")
}

func TestGoogleClient_getTopic_Success(t *testing.T) {
	g := &googleClient{client: getGoogleClient(t), Config: Config{
		ProjectID:        "test",
		SubscriptionName: "sub",
	}}

	defer g.client.Close()

	topic, err := g.getTopic(t.Context(), "test-topic")

	require.NoError(t, err)

	assert.Equal(t, "test-topic", topic.ID())
}

func TestGoogleClient_getTopic_Error(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())

	cancel()

	g := &googleClient{client: getGoogleClient(t), Config: Config{
		ProjectID:        "test",
		SubscriptionName: "sub",
	}}

	defer g.client.Close()

	topic, err := g.getTopic(ctx, "test-topic")

	assert.Nil(t, topic)

	require.ErrorContains(t, err, "context canceled")
}

func TestGoogleClient_getSubscription(t *testing.T) {
	g := &googleClient{client: getGoogleClient(t), Config: Config{
		ProjectID:        "test",
		SubscriptionName: "sub",
	}}

	defer g.client.Close()

	topic, _ := g.client.CreateTopic(t.Context(), "test-topic")

	sub, err := g.getSubscription(t.Context(), topic)

	require.NoError(t, err)

	assert.NotNil(t, sub)
}

func Test_validateConfigs(t *testing.T) {
	testCases := []struct {
		desc   string
		input  *Config
		expErr error
	}{
		{desc: "project id not provided", input: &Config{}, expErr: errProjectIDNotProvided},
		{desc: "subscription not provided", input: &Config{ProjectID: "test"}, expErr: errSubscriptionNotProvided},
		{desc: "success", input: &Config{ProjectID: "test", SubscriptionName: "subs"}, expErr: nil},
	}

	for _, tc := range testCases {
		err := validateConfigs(tc.input)
		require.ErrorIs(t, err, tc.expErr)
	}
}

func TestGoogleClient_CloseReturnsError(t *testing.T) {
	g := &googleClient{
		client:      getGoogleClient(t),
		receiveChan: make(map[string]chan *pubsub.Message),
	}

	err := g.Close()

	require.NoError(t, err)

	// client empty
	g = &googleClient{receiveChan: make(map[string]chan *pubsub.Message)}

	err = g.Close()

	require.NoError(t, err)
}

func TestGoogleClient_CreateTopic_Success(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockClient := NewMockClient(ctrl)

	g := &googleClient{client: mockClient, Config: Config{ProjectID: "test", SubscriptionName: "sub"}}

	tests := []struct {
		name         string
		topicName    string
		mockBehavior func()
		expectedErr  error
	}{
		{
			name:      "CreateTopic_Success",
			topicName: "test-topic",
			mockBehavior: func() {
				mockClient.EXPECT().CreateTopic(t.Context(), "test-topic").Return(&gcPubSub.Topic{}, nil)
			},
			expectedErr: nil,
		},
		{
			name:      "CreateTopic_AlreadyExists",
			topicName: "test-topic",
			mockBehavior: func() {
				mockClient.EXPECT().CreateTopic(t.Context(), "test-topic").Return(&gcPubSub.Topic{}, errTopicExists)
			},
			expectedErr: errTopicExists,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.mockBehavior()
			err := g.CreateTopic(t.Context(), tt.topicName)
			require.ErrorIs(t, err, tt.expectedErr, "expected no error, but got one")
		})
	}
}

func TestGoogleClient_CreateTopic_Error(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockClient := NewMockClient(ctrl)

	g := &googleClient{client: mockClient, Config: Config{ProjectID: "test", SubscriptionName: "sub"}}

	mockClient.EXPECT().CreateTopic(t.Context(), "test-topic").
		Return(&gcPubSub.Topic{}, errTestSentinel)

	err := g.CreateTopic(t.Context(), "test-topic")

	require.ErrorIs(t, err, errTestSentinel, "expected test-error but got different error")
}

func TestGoogleClient_CreateTopic_EmptyClient(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	g := &googleClient{client: nil, Config: Config{ProjectID: "test", SubscriptionName: "sub"}}

	err := g.CreateTopic(t.Context(), "test-topic")

	require.ErrorIs(t, err, errClientNotConnected, "expected client-error but got different error")
}

func TestGoogleClient_DeleteTopic(t *testing.T) {
	ctx := t.Context()

	client := getGoogleClient(t)

	defer client.Close()

	g := &googleClient{client: client, Config: Config{ProjectID: "test", SubscriptionName: "sub"}}

	// Test successful topic creation
	t.Run("DeleteTopic_Success", func(t *testing.T) {
		err := g.CreateTopic(ctx, "test-topic")
		require.NoError(t, err)

		err = g.DeleteTopic(ctx, "test-topic")
		require.NoError(t, err, "expected topic deletion to succeed, but got error")
	})

	// Test topic deletion with topic not found
	t.Run("DeleteTopic_NotFound", func(t *testing.T) {
		err := g.DeleteTopic(ctx, "test-topic")
		require.ErrorContains(t, err, "NotFound", "expected NotFound error for non existing topic deletion")
	})
}

func TestGoogleClient_DeleteTopic_EmptyClient(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	g := &googleClient{client: nil, Config: Config{ProjectID: "test", SubscriptionName: "sub"}}

	err := g.DeleteTopic(t.Context(), "test-topic")

	require.ErrorIs(t, err, errClientNotConnected, "expected client-error but got different error")
}

func TestGoogleClient_Query(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)

	logger := logging.NewMockLogger(logging.DEBUG)

	topic := "test-topic-query"

	message := []byte("test message")

	g := &googleClient{
		client:  client,
		logger:  logger,
		metrics: mockMetrics,
		Config: Config{
			ProjectID:        "test",
			SubscriptionName: "sub",
		},
	}

	topicObj, err := client.CreateTopic(t.Context(), topic)

	require.NoError(t, err)

	subName := "sub-query-" + topic

	_, err = client.CreateSubscription(t.Context(), subName, gcPubSub.SubscriptionConfig{
		Topic: topicObj,
	})

	require.NoError(t, err)

	result := topicObj.Publish(t.Context(), &gcPubSub.Message{Data: message})

	_, err = result.Get(t.Context())

	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 1*time.Second)

	defer cancel()

	queryResult, err := g.Query(ctx, topic)

	require.NoError(t, err)

	assert.Equal(t, message, queryResult)

	err = topicObj.Delete(t.Context())

	require.NoError(t, err)
}

func TestIsConnected_WhenClientNotNil(t *testing.T) {
	g := &googleClient{client: getGoogleClient(t)}
	require.True(t, g.isConnected())
}

func TestClose_ClientNil(t *testing.T) {
	g := &googleClient{
		receiveChan: map[string]chan *pubsub.Message{
			"test-topic": make(chan *pubsub.Message),
		},
	}

	err := g.Close()
	require.NoError(t, err)
}

func TestClose_MultipleReceiveChans_ClientNil(t *testing.T) {
	g := &googleClient{
		receiveChan: map[string]chan *pubsub.Message{
			"topic1": make(chan *pubsub.Message),
			"topic2": make(chan *pubsub.Message),
		},
		// client is nil
	}

	err := g.Close()
	require.NoError(t, err)
}

func TestClose_ClientNil_ClearsReceiveState(t *testing.T) {
	g := &googleClient{
		receiveChan: map[string]chan *pubsub.Message{
			"topic1": make(chan *pubsub.Message),
			"topic2": make(chan *pubsub.Message),
		},
		subStarted: map[string]struct{}{"topic1": {}, "topic2": {}},
	}

	require.NoError(t, g.Close())

	assert.Empty(t, g.receiveChan)
	assert.Empty(t, g.subStarted)
}

func newReceiveTestClient(t *testing.T, topic string) (*googleClient, *gcPubSub.Topic) {
	t.Helper()

	client := getGoogleClient(t)

	t.Cleanup(func() { client.Close() })

	ctrl := gomock.NewController(t)
	mockMetrics := NewMockMetrics(ctrl)

	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(),
		gomock.Any()).AnyTimes()

	g := &googleClient{
		client:      client,
		logger:      logging.NewMockLogger(logging.DEBUG),
		metrics:     mockMetrics,
		Config:      Config{ProjectID: "test", SubscriptionName: "sub"},
		receiveChan: make(map[string]chan *pubsub.Message),
		subStarted:  make(map[string]struct{}),
	}

	topicObj, err := client.CreateTopic(t.Context(), topic)
	require.NoError(t, err)

	return g, topicObj
}

func hasSubStarted(g *googleClient, topic string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()

	_, ok := g.subStarted[topic]

	return ok
}

func TestGoogleClient_Subscribe_RestartsReceiverAfterReceiveEnds(t *testing.T) {
	const topic = "restart-topic"

	g, topicObj := newReceiveTestClient(t, topic)

	// Receive runs on the context of the first Subscribe call, so it ends when this one expires.
	shortCtx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()

	msg, err := g.Subscribe(shortCtx, topic)
	require.NoError(t, err)
	require.Nil(t, msg)

	require.Eventually(t, func() bool { return !hasSubStarted(g, topic) }, 5*time.Second, 10*time.Millisecond,
		"the topic's receiver state must be cleared once Receive returns")

	_, err = topicObj.Publish(t.Context(), &gcPubSub.Message{Data: []byte("after restart")}).Get(t.Context())
	require.NoError(t, err)

	ctx, cancelSub := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelSub()

	msg, err = g.Subscribe(ctx, topic)
	require.NoError(t, err)
	require.NotNil(t, msg)
	assert.Equal(t, []byte("after restart"), msg.Value)
}

// A Subscribe already waiting on the receiver must resume on its own when the receiver stops, not return an error.
func TestGoogleClient_Subscribe_ResumesWhenReceiveStops(t *testing.T) {
	const topic = "stopped-receive-topic"

	g, topicObj := newReceiveTestClient(t, topic)

	// The first Subscribe starts the receiver on its own context, which expires soon.
	ctxA, cancelA := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancelA()

	go func() { _, _ = g.Subscribe(ctxA, topic) }()

	require.Eventually(t, func() bool { return hasSubStarted(g, topic) }, 5*time.Second, 10*time.Millisecond)

	currentChan := func() chan *pubsub.Message {
		g.mu.RLock()
		defer g.mu.RUnlock()

		return g.receiveChan[topic]
	}

	first := currentChan()

	// A second caller with a live context waits on the same receiver and must outlive its stop.
	ctxB, cancelB := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancelB()

	type result struct {
		msg *pubsub.Message
		err error
	}

	resCh := make(chan result, 1)

	go func() {
		m, subErr := g.Subscribe(ctxB, topic)
		resCh <- result{m, subErr}
	}()

	// Publish once the receiver has been restarted, which gives the topic a new channel.
	require.Eventually(t, func() bool {
		ch := currentChan()

		return ch != nil && ch != first
	}, 10*time.Second, 10*time.Millisecond)

	_, err := topicObj.Publish(t.Context(), &gcPubSub.Message{Data: []byte("resumed")}).Get(t.Context())
	require.NoError(t, err)

	res := <-resCh
	require.NoError(t, res.err)
	require.NotNil(t, res.msg)
	assert.Equal(t, []byte("resumed"), res.msg.Value)
}

// A subscription deleted at runtime must not be recreated: its settings (dead-letter, filter, ack deadline)
// would be lost. Subscribe keeps waiting and resumes once the subscription exists again.
func TestGoogleClient_Subscribe_DoesNotRecreateDeletedSubscription(t *testing.T) {
	const topic = "deleted-sub-topic"

	g, topicObj := newReceiveTestClient(t, topic)

	ctxA, cancelA := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancelA()

	go func() { _, _ = g.Subscribe(ctxA, topic) }()

	require.Eventually(t, func() bool { return hasSubStarted(g, topic) }, 5*time.Second, 10*time.Millisecond)

	subName := "sub-" + topic
	sub := g.client.Subscription(subName)

	require.NoError(t, sub.Delete(t.Context()))
	require.Eventually(t, func() bool { return !hasSubStarted(g, topic) }, 5*time.Second, 10*time.Millisecond)

	ctxB, cancelB := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancelB()

	type result struct {
		msg *pubsub.Message
		err error
	}

	resCh := make(chan result, 1)

	go func() {
		m, subErr := g.Subscribe(ctxB, topic)
		resCh <- result{m, subErr}
	}()

	// Past the first resume attempt, the subscription must still be absent.
	time.Sleep(resumeBackoffInitial + time.Second)

	exists, err := sub.Exists(t.Context())
	require.NoError(t, err)
	assert.False(t, exists, "a subscription deleted at runtime must not be recreated")
	assert.False(t, hasSubStarted(g, topic))

	_, err = g.client.CreateSubscription(t.Context(), subName, gcPubSub.SubscriptionConfig{Topic: topicObj})
	require.NoError(t, err)

	require.Eventually(t, func() bool { return hasSubStarted(g, topic) }, 15*time.Second, 50*time.Millisecond)

	_, err = topicObj.Publish(t.Context(), &gcPubSub.Message{Data: []byte("back")}).Get(t.Context())
	require.NoError(t, err)

	res := <-resCh
	require.NoError(t, res.err)
	require.NotNil(t, res.msg)
	assert.Equal(t, []byte("back"), res.msg.Value)
}

// Closed by Close (not stopped by the receiver): Subscribe ends quietly instead of resuming.
func TestGoogleClient_Subscribe_ClosedReceiveChannel(t *testing.T) {
	const topic = "closed-chan-topic"

	g, _ := newReceiveTestClient(t, topic)

	closed := make(chan *pubsub.Message)
	close(closed)

	g.receiveChan[topic] = closed
	g.subStarted[topic] = struct{}{}

	msg, err := g.Subscribe(t.Context(), topic)
	require.NoError(t, err)
	require.Nil(t, msg)
}

func TestResumeDelay_BacksOffAndCaps(t *testing.T) {
	assert.Zero(t, resumeDelay(0), "a receiver that ended with its context resumes at once")
	assert.Equal(t, resumeBackoffInitial, resumeDelay(1))
	assert.Equal(t, 2*resumeBackoffInitial, resumeDelay(2))
	assert.Equal(t, 4*resumeBackoffInitial, resumeDelay(3))
	assert.Equal(t, resumeBackoffMax, resumeDelay(50))
	assert.Equal(t, resumeBackoffMax, resumeDelay(1000))
}

// A caller that polls with a short context ends the receiver each time; that must not build up a backoff.
func TestGoogleClient_stopTopicReceiver_CountsOnlyErrors(t *testing.T) {
	const topic = "stop-topic"

	g := &googleClient{
		logger:      logging.NewMockLogger(logging.DEBUG),
		receiveChan: make(map[string]chan *pubsub.Message),
		subStarted:  make(map[string]struct{}),
	}

	stop := func(recErr error) {
		ch := make(chan *pubsub.Message)
		g.receiveChan[topic] = ch

		g.stopTopicReceiver(topic, ch, recErr)
		assert.True(t, g.isStopped(topic))
	}

	stop(nil)
	stop(nil)
	assert.Zero(t, g.failures(topic))

	stop(errSubscriptionMissing)
	assert.Equal(t, 1, g.failures(topic))
}

func TestReceiveState_LogDue_RateLimits(t *testing.T) {
	st := &receiveState{}
	now := time.Now()

	assert.True(t, st.logDue(now), "the first problem is always logged")
	assert.False(t, st.logDue(now.Add(resumeLogInterval/2)))
	assert.False(t, st.logDue(now.Add(resumeLogInterval-time.Second)))
	assert.True(t, st.logDue(now.Add(resumeLogInterval)))
}

// A permanent error (for example lost permission) must back off and log once, not on every attempt.
func TestGoogleClient_resumeReceiver_PermanentErrorLogsOnce(t *testing.T) {
	const topic = "permanent-error-topic"

	g, _ := newReceiveTestClient(t, topic)

	g.receiveStates = map[string]*receiveState{topic: {stopped: true, failures: 1}}

	// A closed client makes the existence check fail the way a revoked permission does.
	require.NoError(t, g.client.(*gcPubSub.Client).Close())

	ctx, cancel := context.WithTimeout(t.Context(), resumeDelay(1)+resumeDelay(2)+time.Second)
	defer cancel()

	var end time.Duration

	logger := &errorRecorder{Logger: g.logger}
	g.logger = logger

	ch, ok := g.resumeReceiver(ctx, topic, &end)

	assert.Nil(t, ch)
	assert.False(t, ok)

	errs := logger.lines()
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0], "unable to resume")
}

// errorRecorder keeps the formatted ERROR lines. Unlike capturing stderr, it does not touch os.Stderr, which
// goroutines left by other tests may be reading.
type errorRecorder struct {
	pubsub.Logger
	mu   sync.Mutex
	errs []string
}

func (e *errorRecorder) Errorf(format string, args ...any) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.errs = append(e.errs, fmt.Sprintf(format, args...))
}

func (e *errorRecorder) lines() []string {
	e.mu.Lock()
	defer e.mu.Unlock()

	return append([]string(nil), e.errs...)
}

func TestSubscribe_ClientNil(t *testing.T) {
	g := &googleClient{}

	msg, err := g.Subscribe(t.Context(), "test-topic")
	require.Nil(t, msg)
	require.NoError(t, err)
}

func TestGetTopic_ClientNil(t *testing.T) {
	g := &googleClient{}

	_, err := g.getTopic(t.Context(), "any-topic")
	require.Equal(t, errClientNotConnected, err)
}

func TestIsConnected_WhenClientNil(t *testing.T) {
	g := &googleClient{}
	require.False(t, g.isConnected())
}

func TestGoogleClient_getTopic_CreateFailure(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	// Delete the server to simulate failure in CreateTopic
	client.Close()

	g := &googleClient{client: client, Config: Config{
		ProjectID:        "test",
		SubscriptionName: "sub",
	}}

	_, err := g.getTopic(t.Context(), "test-topic")

	require.Error(t, err)
}

func TestGoogleClient_collectMessages_LimitReached(t *testing.T) {
	logger := logging.NewMockLogger(logging.DEBUG)

	g := &googleClient{
		logger: logger,
	}

	msgChan := make(chan []byte, 3)

	msgChan <- []byte("message1")

	msgChan <- []byte("message2")

	close(msgChan)

	ctx := t.Context()

	result := g.collectMessages(ctx, msgChan, 2)

	expected := []byte("message1\nmessage2")

	assert.Equal(t, expected, result)
}

func TestGoogleClient_getQuerySubscription_CreateFails(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	g := &googleClient{
		client: client,
		Config: Config{ProjectID: "test", SubscriptionName: "sub"},
	}

	topic, err := client.CreateTopic(t.Context(), "test-topic-bad")

	require.NoError(t, err)

	// simulate failure by closing client
	client.Close()

	sub, err := g.getQuerySubscription(t.Context(), topic)

	require.Error(t, err)

	assert.Nil(t, sub)
}

func TestGoogleClient_Health_Success(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	g := &googleClient{
		client: client,
		Config: Config{ProjectID: "test-project", SubscriptionName: "sub"},
		logger: logging.NewMockLogger(logging.DEBUG),
	}

	// Create some test topics and subscriptions
	_, err := client.CreateTopic(t.Context(), "test-topic-health")
	require.NoError(t, err)

	health := g.Health()

	assert.Equal(t, "UP", health.Status)
	assert.Equal(t, "test-project", health.Details["projectID"])
	assert.Equal(t, "GOOGLE", health.Details["backend"])
	assert.NotNil(t, health.Details["writers"])
	assert.NotNil(t, health.Details["readers"])
}

func TestGoogleClient_Health_WithError(t *testing.T) {
	client := getGoogleClient(t)

	g := &googleClient{
		client: client,
		Config: Config{ProjectID: "test-project", SubscriptionName: "sub"},
		logger: logging.NewMockLogger(logging.DEBUG),
	}

	// Close client to cause errors in health check
	client.Close()

	// This will cause getWriterDetails and getReaderDetails to fail
	health := g.Health()

	// Health should still return, but status might be DOWN
	assert.Equal(t, "DOWN", health.Status)
	assert.Equal(t, "test-project", health.Details["projectID"])
	assert.Equal(t, "GOOGLE", health.Details["backend"])
}

func TestGoogleClient_getWriterDetails(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	g := &googleClient{
		client: client,
		Config: Config{ProjectID: "test-project", SubscriptionName: "sub"},
	}

	// Create some test topics
	_, err := client.CreateTopic(t.Context(), "writer-test-topic1")
	require.NoError(t, err)

	_, err = client.CreateTopic(t.Context(), "writer-test-topic2")
	require.NoError(t, err)

	status, details := g.getWriterDetails()

	assert.Equal(t, "UP", status)
	assert.NotNil(t, details)
	assert.GreaterOrEqual(t, len(details), 2)
}

func TestGoogleClient_getReaderDetails(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	g := &googleClient{
		client: client,
		Config: Config{ProjectID: "test-project", SubscriptionName: "sub"},
	}

	// Create a topic and subscription
	topic, err := client.CreateTopic(t.Context(), "reader-test-topic")
	require.NoError(t, err)

	_, err = client.CreateSubscription(t.Context(), "test-subscription", gcPubSub.SubscriptionConfig{
		Topic: topic,
	})
	require.NoError(t, err)

	status, details := g.getReaderDetails()

	assert.Equal(t, "UP", status)
	assert.NotNil(t, details)
	assert.GreaterOrEqual(t, len(details), 1)
}

func TestGoogleClient_Subscribe_Success(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)

	topic := "test-subscribe-topic"

	message := []byte("subscribe test message")

	g := &googleClient{
		client:  client,
		logger:  logging.NewMockLogger(logging.DEBUG),
		metrics: mockMetrics,
		Config: Config{
			ProjectID:        "test",
			SubscriptionName: "sub",
		},
		receiveChan: make(map[string]chan *pubsub.Message),
		subStarted:  make(map[string]struct{}),
	}

	// Expect metrics calls
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count",
		"topic", topic, "subscription_name", g.Config.SubscriptionName).AnyTimes()
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_success_count",
		"topic", topic, "subscription_name", g.Config.SubscriptionName).AnyTimes()

	// Create topic and publish a message
	topicObj, err := client.CreateTopic(t.Context(), topic)
	require.NoError(t, err)

	result := topicObj.Publish(t.Context(), &gcPubSub.Message{Data: message})
	_, err = result.Get(t.Context())
	require.NoError(t, err)

	// Subscribe to the topic
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	// Start subscription in goroutine
	var msg *pubsub.Message

	go func() {
		msg, err = g.Subscribe(ctx, topic)
	}()

	// Give it time to set up subscription and receive
	time.Sleep(500 * time.Millisecond)

	// Publish another message
	result = topicObj.Publish(t.Context(), &gcPubSub.Message{Data: message})
	_, err = result.Get(t.Context())
	require.NoError(t, err)

	// Wait for message
	time.Sleep(1 * time.Second)

	require.NoError(t, err)
	require.NotNil(t, msg)
	assert.Equal(t, message, msg.Value)
	assert.Equal(t, topic, msg.Topic)
}

func TestGoogleClient_Subscribe_ContextCanceled(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)

	topic := "test-subscribe-timeout"

	g := &googleClient{
		client:  client,
		logger:  logging.NewMockLogger(logging.DEBUG),
		metrics: mockMetrics,
		Config: Config{
			ProjectID:        "test",
			SubscriptionName: "sub",
		},
		receiveChan: make(map[string]chan *pubsub.Message),
		subStarted:  make(map[string]struct{}),
	}

	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count",
		"topic", topic, "subscription_name", g.Config.SubscriptionName).AnyTimes()

	// Create topic to avoid errors
	_, err := client.CreateTopic(t.Context(), topic)
	require.NoError(t, err)

	// Create a context with very short timeout
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()

	// Wait for timeout
	time.Sleep(50 * time.Millisecond)

	msg, _ := g.Subscribe(ctx, topic)

	// Should return nil when context is done
	assert.Nil(t, msg)
	// Error may or may not be nil depending on when context was canceled
}

func TestGoogleClient_Subscribe_NotConnected(t *testing.T) {
	client := getGoogleClient(t)

	g := &googleClient{
		client: client,
		logger: logging.NewMockLogger(logging.DEBUG),
		Config: Config{
			ProjectID:        "test",
			SubscriptionName: "sub",
		},
	}

	// Close client to simulate not connected
	client.Close()

	msg, err := g.Subscribe(t.Context(), "test-topic")

	assert.Nil(t, msg)
	assert.ErrorIs(t, err, errClientNotConnected)
}

func TestGoogleClient_Query_EmptyTopic(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	g := &googleClient{
		client: client,
		Config: Config{ProjectID: "test", SubscriptionName: "sub"},
		logger: logging.NewMockLogger(logging.DEBUG),
	}

	_, err := g.Query(t.Context(), "")

	assert.ErrorIs(t, err, errTopicName)
}

func TestGoogleClient_Query_NotConnected(t *testing.T) {
	client := getGoogleClient(t)

	g := &googleClient{
		client: client,
		Config: Config{ProjectID: "test", SubscriptionName: "sub"},
		logger: logging.NewMockLogger(logging.DEBUG),
	}

	client.Close()

	_, err := g.Query(t.Context(), "test-topic")

	assert.ErrorIs(t, err, errClientNotConnected)
}

func TestGoogleClient_Query_WithLimit(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	g := &googleClient{
		client: client,
		logger: logging.NewMockLogger(logging.DEBUG),
		Config: Config{
			ProjectID:        "test",
			SubscriptionName: "sub",
		},
	}

	topic := "test-topic-query-limit"

	topicObj, err := client.CreateTopic(t.Context(), topic)
	require.NoError(t, err)

	// Publish multiple messages
	for i := 0; i < 5; i++ {
		result := topicObj.Publish(t.Context(), &gcPubSub.Message{Data: []byte("message")})
		_, err = result.Get(t.Context())
		require.NoError(t, err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	// Query with limit
	_, err = g.Query(ctx, topic, 30*time.Second, 3)

	require.NoError(t, err)
}

func TestGoogleClient_getSubscription_ExistsError(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	g := &googleClient{
		client: client,
		Config: Config{ProjectID: "test", SubscriptionName: "sub"},
		logger: logging.NewMockLogger(logging.DEBUG),
	}

	topic, err := client.CreateTopic(t.Context(), "test-topic-sub-err")
	require.NoError(t, err)

	// Close client to cause error
	client.Close()

	sub, err := g.getSubscription(t.Context(), topic)

	assert.Nil(t, sub)
	assert.Error(t, err)
}

func TestParseQueryArgs_WithLimit(t *testing.T) {
	timeout, limit := parseQueryArgs(30*time.Second, 5)

	assert.Equal(t, defaultQueryTimeout, timeout)
	assert.Equal(t, 5, limit)
}

func TestParseQueryArgs_NoArgs(t *testing.T) {
	timeout, limit := parseQueryArgs()

	assert.Equal(t, defaultQueryTimeout, timeout)
	assert.Equal(t, defaultMessageLimit, limit)
}

func TestParseQueryArgs_OnlyTimeout(t *testing.T) {
	timeout, limit := parseQueryArgs(45 * time.Second)

	assert.Equal(t, defaultQueryTimeout, timeout)
	assert.Equal(t, defaultMessageLimit, limit)
}

func TestGoogleClient_collectMessages_ContextDone(t *testing.T) {
	logger := logging.NewMockLogger(logging.DEBUG)

	g := &googleClient{
		logger: logger,
	}

	msgChan := make(chan []byte)

	ctx, cancel := context.WithCancel(t.Context())

	// Cancel immediately
	cancel()

	result := g.collectMessages(ctx, msgChan, 10)

	assert.Empty(t, result)
}

func TestGoogleClient_collectMessages_UnlimitedMessages(t *testing.T) {
	logger := logging.NewMockLogger(logging.DEBUG)

	g := &googleClient{
		logger: logger,
	}

	msgChan := make(chan []byte, 3)

	msgChan <- []byte("message1")

	msgChan <- []byte("message2")

	msgChan <- []byte("message3")

	close(msgChan)

	ctx := t.Context()

	// Test with limit <= 0 (unlimited)
	result := g.collectMessages(ctx, msgChan, 0)

	expected := []byte("message1\nmessage2\nmessage3")

	assert.Equal(t, expected, result)
}

func TestGoogleClient_getQuerySubscription_AlreadyExists(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	g := &googleClient{
		client: client,
		Config: Config{ProjectID: "test", SubscriptionName: "sub"},
	}

	topic, err := client.CreateTopic(t.Context(), "test-topic-exists")
	require.NoError(t, err)

	subName := g.SubscriptionName + "-query-" + topic.ID()

	// Create subscription first
	_, err = client.CreateSubscription(t.Context(), subName, gcPubSub.SubscriptionConfig{
		Topic: topic,
	})
	require.NoError(t, err)

	// Now get it - should return existing one
	sub, err := g.getQuerySubscription(t.Context(), topic)

	require.NoError(t, err)
	assert.NotNil(t, sub)
	assert.Equal(t, subName, sub.ID())
}

func TestGoogleClient_Subscribe_AlreadyStarted(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer func() { require.NoError(t, tp.Shutdown(t.Context())) }()
	defer otel.SetTracerProvider(otel.GetTracerProvider())
	defer otel.SetTextMapPropagator(otel.GetTextMapPropagator())

	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})

	client := getGoogleClient(t)

	defer client.Close()

	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)

	topic := "test-subscribe-already-started"

	g := &googleClient{
		client:  client,
		logger:  logging.NewMockLogger(logging.DEBUG),
		metrics: mockMetrics,
		Config: Config{
			ProjectID:        "test",
			SubscriptionName: "sub",
		},
		receiveChan: make(map[string]chan *pubsub.Message),
		subStarted:  make(map[string]struct{}),
	}

	// Create topic
	topicObj, err := client.CreateTopic(t.Context(), topic)
	require.NoError(t, err)

	// Mark subscription as already started
	g.subStarted[topic] = struct{}{}
	g.receiveChan[topic] = make(chan *pubsub.Message, 1)

	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count",
		"topic", topic, "subscription_name", g.Config.SubscriptionName).AnyTimes()
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_success_count",
		"topic", topic, "subscription_name", g.Config.SubscriptionName).AnyTimes()

	// Publish a message
	message := []byte("test message for already started")
	result := topicObj.Publish(t.Context(), &gcPubSub.Message{Data: message})
	_, err = result.Get(t.Context())
	require.NoError(t, err)

	// Manually put message in the channel
	m := pubsub.NewMessage(t.Context())
	m.Value = message
	m.MetaData = map[string]string{"traceparent": "00-1234567890abcdef1234567890abcdef-fedcba0987654321-01"}
	m.Topic = topic
	g.receiveChan[topic] <- m

	recorder.Reset()

	ctx, cancel := context.WithTimeout(t.Context(), 1*time.Second)
	defer cancel()

	msg, err := g.Subscribe(ctx, topic)

	require.NoError(t, err)
	require.NotNil(t, msg)
	assert.Equal(t, message, msg.Value)

	spans := recorder.Ended()
	require.NotEmpty(t, spans)
	receive := spans[len(spans)-1]
	require.Equal(t, "gcp-subscribe", receive.Name())
	require.Equal(t, "fedcba0987654321", receive.Parent().SpanID().String())
	require.Equal(t, receive.SpanContext(), trace.SpanContextFromContext(msg.Context()))
}

func TestGoogleClient_Query_ContextTimeout(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	g := &googleClient{
		client: client,
		logger: logging.NewMockLogger(logging.DEBUG),
		Config: Config{
			ProjectID:        "test",
			SubscriptionName: "sub",
		},
	}

	topic := "test-topic-query-timeout"

	_, err := client.CreateTopic(t.Context(), topic)
	require.NoError(t, err)

	// Very short timeout - messages won't arrive in time
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()

	time.Sleep(50 * time.Millisecond) // Wait for context to timeout

	result, err := g.Query(ctx, topic)

	// Should return empty result or error due to timeout
	assert.True(t, err != nil || result != nil, "expected either an error or a non-nil result due to timeout")
	assert.NotEqual(t, err == nil, result == nil, "expected error and result not to share the same nil state")
}

func TestGoogleClient_Query_GetTopicError(t *testing.T) {
	client := getGoogleClient(t)

	g := &googleClient{
		client: client,
		logger: logging.NewMockLogger(logging.DEBUG),
		Config: Config{
			ProjectID:        "test",
			SubscriptionName: "sub",
		},
	}

	// Close client to cause getTopic to fail
	client.Close()

	_, err := g.Query(t.Context(), "test-topic")

	assert.Error(t, err)
}

func TestGoogleClient_getSubscription_AlreadyExists(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	g := &googleClient{
		client: client,
		Config: Config{ProjectID: "test", SubscriptionName: "sub"},
		logger: logging.NewMockLogger(logging.DEBUG),
	}

	topic, err := client.CreateTopic(t.Context(), "test-topic-sub-exists")
	require.NoError(t, err)

	// Create subscription first
	subName := g.SubscriptionName + "-" + topic.ID()
	_, err = client.CreateSubscription(t.Context(), subName, gcPubSub.SubscriptionConfig{
		Topic: topic,
	})
	require.NoError(t, err)

	// Now call getSubscription - should return existing one
	sub, err := g.getSubscription(t.Context(), topic)

	require.NoError(t, err)
	assert.NotNil(t, sub)
	assert.Equal(t, subName, sub.ID())
}

func TestGoogleClient_DeleteTopic_AlreadyExists(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	g := &googleClient{client: client, Config: Config{ProjectID: "test", SubscriptionName: "sub"}}

	// Create and then delete
	err := g.CreateTopic(t.Context(), "test-delete-topic")
	require.NoError(t, err)

	err = g.DeleteTopic(t.Context(), "test-delete-topic")
	require.NoError(t, err)

	// Try deleting again - should handle "not found" gracefully
	err = g.DeleteTopic(t.Context(), "test-delete-topic")

	// Error should contain "NotFound" or be nil if implementation handles it
	assert.True(t, err == nil || strings.Contains(err.Error(), "NotFound"), "expected no error or NotFound error when deleting missing topic")
}

func TestGoogleClient_CreateTopic_AlreadyExists(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockClient := NewMockClient(ctrl)

	g := &googleClient{client: mockClient, Config: Config{ProjectID: "test", SubscriptionName: "sub"}}

	// Mock CreateTopic to return "already exists" error
	mockClient.EXPECT().CreateTopic(t.Context(), "existing-topic").
		Return(&gcPubSub.Topic{}, errTopicExistsWrapped)

	err := g.CreateTopic(t.Context(), "existing-topic")

	// Should not return error if topic already exists
	assert.NoError(t, err)
}

func TestGoogleClient_getQuerySubscription_ExistsCheck(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	g := &googleClient{
		client: client,
		Config: Config{ProjectID: "test", SubscriptionName: "sub"},
		logger: logging.NewMockLogger(logging.DEBUG),
	}

	topic, err := client.CreateTopic(t.Context(), "test-topic-query-exists")
	require.NoError(t, err)

	// First call - subscription doesn't exist, should create
	sub1, err := g.getQuerySubscription(t.Context(), topic)
	require.NoError(t, err)
	assert.NotNil(t, sub1)

	// Second call - subscription exists, should return existing
	sub2, err := g.getQuerySubscription(t.Context(), topic)
	require.NoError(t, err)
	assert.NotNil(t, sub2)
	assert.Equal(t, sub1.ID(), sub2.ID())
}

func TestGoogleClient_Subscribe_GetTopicError(t *testing.T) {
	client := getGoogleClient(t)

	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)

	g := &googleClient{
		client:  client,
		logger:  logging.NewMockLogger(logging.DEBUG),
		metrics: mockMetrics,
		Config: Config{
			ProjectID:        "test",
			SubscriptionName: "sub",
		},
		receiveChan: make(map[string]chan *pubsub.Message),
		subStarted:  make(map[string]struct{}),
	}

	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count",
		gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	// Close client to cause getTopic to fail
	client.Close()

	topic := "test-subscribe-error"

	msg, err := g.Subscribe(t.Context(), topic)

	assert.Nil(t, msg)
	assert.Error(t, err)
}

func TestGoogleClient_Subscribe_GetSubscriptionError(t *testing.T) {
	client := getGoogleClient(t)

	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)

	topic := "test-subscribe-sub-error"

	g := &googleClient{
		client:  client,
		logger:  logging.NewMockLogger(logging.DEBUG),
		metrics: mockMetrics,
		Config: Config{
			ProjectID:        "test",
			SubscriptionName: "sub",
		},
		receiveChan: make(map[string]chan *pubsub.Message),
		subStarted:  make(map[string]struct{}),
	}

	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count",
		"topic", topic, "subscription_name", g.Config.SubscriptionName).AnyTimes()

	// Create topic first
	_, err := client.CreateTopic(t.Context(), topic)
	require.NoError(t, err)

	// Close client after topic creation to cause getSubscription to fail
	client.Close()

	msg, err := g.Subscribe(t.Context(), topic)

	assert.Nil(t, msg)
	assert.Error(t, err)
}

func TestConnect_Success(t *testing.T) {
	// This test uses the real pstest server
	client := getGoogleClient(t)

	defer client.Close()

	// Verify connection was successful by checking we can list topics
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	it := client.Topics(ctx)
	_, err := it.Next()

	// Should either return a topic or iterator.Done (no topics)
	assert.True(t, err == nil || errors.Is(err, iterator.Done))
}

func TestConnect_NoTopics(t *testing.T) {
	config := Config{ProjectID: "test-project", SubscriptionName: "test-sub"}

	// Use a fresh pstest server with no topics
	srv := pstest.NewServer()
	defer srv.Close()

	conn, err := grpc.NewClient(srv.Addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)

	client, err := gcPubSub.NewClient(t.Context(), config.ProjectID, option.WithGRPCConn(conn))
	require.NoError(t, err)

	defer client.Close()

	// Verify the client works with no topics
	ctx, cancel := context.WithTimeout(t.Context(), 1*time.Second)
	defer cancel()

	it := client.Topics(ctx)
	_, err = it.Next()

	// Should return iterator.Done when there are no topics
	assert.True(t, errors.Is(err, iterator.Done) || err == nil)
}

func TestGetQuerySubscription_NewSubscription(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	g := &googleClient{
		client: client,
		Config: Config{ProjectID: "test", SubscriptionName: "sub"},
		logger: logging.NewMockLogger(logging.DEBUG),
	}

	topic, err := client.CreateTopic(t.Context(), "new-query-topic")
	require.NoError(t, err)

	// First time calling - should create new subscription
	sub, err := g.getQuerySubscription(t.Context(), topic)

	require.NoError(t, err)
	assert.NotNil(t, sub)
	assert.Contains(t, sub.ID(), "query")
}

func TestGetSubscription_CreateError(t *testing.T) {
	client := getGoogleClient(t)

	g := &googleClient{
		client: client,
		Config: Config{ProjectID: "test", SubscriptionName: "sub"},
		logger: logging.NewMockLogger(logging.DEBUG),
	}

	topic, err := client.CreateTopic(t.Context(), "test-sub-create-err")
	require.NoError(t, err)

	// Close client to cause creation to fail
	client.Close()

	sub, err := g.getSubscription(t.Context(), topic)

	assert.Nil(t, sub)
	assert.Error(t, err)
}

func TestDeleteTopic_WithNotFoundString(t *testing.T) {
	// Test with a real client
	realClient := getGoogleClient(t)
	defer realClient.Close()

	gReal := &googleClient{client: realClient, Config: Config{ProjectID: "test", SubscriptionName: "sub"}}

	// Try to delete a non-existent topic - should handle gracefully
	err := gReal.DeleteTopic(t.Context(), "definitely-does-not-exist")

	// Should either return nil (handled) or an error containing "not found"
	lowerErr := strings.ToLower(fmt.Sprint(err))

	assert.True(t, err == nil || strings.Contains(lowerErr, "not"),
		"expected no error or a not-found error when deleting missing topic")
}

func TestPublish_GetTopicError(t *testing.T) {
	client := getGoogleClient(t)

	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)

	g := &googleClient{
		client:  client,
		logger:  logging.NewMockLogger(logging.DEBUG),
		metrics: mockMetrics,
		Config: Config{
			ProjectID:        "test",
			SubscriptionName: "sub",
		},
	}

	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_publish_total_count",
		"topic", "test-pub-error").AnyTimes()

	// Close client to cause getTopic to fail
	client.Close()

	err := g.Publish(t.Context(), "test-pub-error", []byte("message"))

	assert.Error(t, err)
}

func TestQuery_GetSubscriptionError(t *testing.T) {
	client := getGoogleClient(t)

	g := &googleClient{
		client: client,
		logger: logging.NewMockLogger(logging.DEBUG),
		Config: Config{
			ProjectID:        "test",
			SubscriptionName: "sub",
		},
	}

	topic := "test-query-sub-err"

	// Create topic
	_, err := client.CreateTopic(t.Context(), topic)
	require.NoError(t, err)

	// Close client to cause getQuerySubscription to fail
	client.Close()

	_, err = g.Query(t.Context(), topic)

	assert.Error(t, err)
}

func TestNew_WithRetryConnect(t *testing.T) {
	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)

	logger := logging.NewMockLogger(logging.DEBUG)

	// Use invalid config to trigger retry logic
	config := Config{ProjectID: "invalid-project-for-retry", SubscriptionName: "test"}

	client := New(config, logger, mockMetrics)

	// Should return a client even if connection fails
	assert.NotNil(t, client)
	assert.Nil(t, client.client) // Client should be nil initially

	// Clean up
	_ = client.Close()
}

func TestCollectMessages_SingleMessage(t *testing.T) {
	logger := logging.NewMockLogger(logging.DEBUG)

	g := &googleClient{
		logger: logger,
	}

	msgChan := make(chan []byte, 1)
	msgChan <- []byte("single")

	close(msgChan)

	result := g.collectMessages(t.Context(), msgChan, 10)

	assert.Equal(t, []byte("single"), result)
}

func TestGoogleClient_Subscribe_ConcurrentTopics(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	ctrl := gomock.NewController(t)

	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)

	g := &googleClient{
		client:  client,
		logger:  logging.NewMockLogger(logging.DEBUG),
		metrics: mockMetrics,
		Config: Config{
			ProjectID:        "test",
			SubscriptionName: "sub",
		},
		receiveChan: make(map[string]chan *pubsub.Message),
		subStarted:  make(map[string]struct{}),
	}

	topics := []string{"race-topic-a", "race-topic-b", "race-topic-c", "race-topic-d", "race-topic-e"}

	for _, topic := range topics {
		_, err := client.CreateTopic(t.Context(), topic)
		require.NoError(t, err)

		mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count",
			"topic", topic, "subscription_name", g.Config.SubscriptionName).Times(1)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	var wg sync.WaitGroup

	for _, topic := range topics {
		wg.Add(1)

		go func() {
			defer wg.Done()

			_, _ = g.Subscribe(ctx, topic)
		}()
	}

	wg.Wait()

	g.mu.RLock()
	defer g.mu.RUnlock()

	assert.Len(t, g.subStarted, len(topics))
	assert.Len(t, g.receiveChan, len(topics))
}

// newTestServer starts an in-process pstest server with the given reactor options.
func newTestServer(t *testing.T, opts ...pstest.ServerReactorOption) *pstest.Server {
	t.Helper()

	srv := pstest.NewServer(opts...)

	t.Cleanup(func() { _ = srv.Close() })

	return srv
}

// newClientForServer returns a pubsub client connected to the given pstest server.
func newClientForServer(t *testing.T, srv *pstest.Server) *gcPubSub.Client {
	t.Helper()

	conn, err := grpc.NewClient(srv.Addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)

	client, err := gcPubSub.NewClient(t.Context(), "test-project", option.WithGRPCConn(conn))
	require.NoError(t, err)

	t.Cleanup(func() { _ = client.Close() })

	return client
}

func TestConnect(t *testing.T) {
	tests := []struct {
		desc      string
		opts      []pstest.ServerReactorOption
		topics    []string
		expCode   codes.Code
		expClient bool
		expLog    string
	}{
		{
			desc:      "no topics present",
			expCode:   codes.OK,
			expClient: true,
			expLog:    "no topics found in Google PubSub",
		},
		{
			desc:      "topics present",
			topics:    []string{"existing-topic"},
			expCode:   codes.OK,
			expClient: true,
			expLog:    "connected to google pubsub client, projectID: test-project",
		},
		{
			desc:    "listing topics fails",
			opts:    []pstest.ServerReactorOption{pstest.WithErrorInjection("ListTopics", codes.PermissionDenied, "denied")},
			expCode: codes.PermissionDenied,
			expLog:  "google pubsub connection validation failed",
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			srv := newTestServer(t, tc.opts...)
			t.Setenv("PUBSUB_EMULATOR_HOST", srv.Addr)

			setupClient := newClientForServer(t, srv)

			for _, topic := range tc.topics {
				_, err := setupClient.CreateTopic(t.Context(), topic)
				require.NoError(t, err)
			}

			var (
				client *gcPubSub.Client
				err    error
			)

			var stdout string

			stderr := testutil.StderrOutputForFunc(func() {
				stdout = testutil.StdoutOutputForFunc(func() {
					client, err = connect(Config{ProjectID: "test-project", SubscriptionName: "sub"},
						logging.NewMockLogger(logging.DEBUG))
				})
			})

			t.Cleanup(func() { closeClient(client) })

			assert.Equal(t, tc.expCode, grpcstatus.Code(err))
			assert.Equal(t, tc.expClient, client != nil)
			assert.Contains(t, stdout+stderr, tc.expLog)
		})
	}
}

// closeClient closes a pubsub client created by the code under test, if any.
func closeClient(client *gcPubSub.Client) {
	if client != nil {
		_ = client.Close()
	}
}

func TestGoogleClient_New_Connected(t *testing.T) {
	srv := newTestServer(t)
	t.Setenv("PUBSUB_EMULATOR_HOST", srv.Addr)

	ctrl := gomock.NewController(t)

	config := Config{ProjectID: "test-project", SubscriptionName: "sub"}

	g := New(config, logging.NewMockLogger(logging.DEBUG), NewMockMetrics(ctrl))

	require.NotNil(t, g)
	assert.NotNil(t, g.client)
	assert.Equal(t, config, g.Config)

	require.NoError(t, g.Close())
}

func TestRetryConnect_Success(t *testing.T) {
	srv := newTestServer(t)
	t.Setenv("PUBSUB_EMULATOR_HOST", srv.Addr)

	config := Config{ProjectID: "test-project", SubscriptionName: "sub"}
	g := &googleClient{Config: config}

	out := testutil.StdoutOutputForFunc(func() {
		retryConnect(config, logging.NewMockLogger(logging.DEBUG), g)
	})

	require.NotNil(t, g.client)
	assert.Contains(t, out, "connected to google pubsub client, projectID: test-project")

	require.NoError(t, g.Close())
}

func TestGoogleClient_getSubscription_ClientNil(t *testing.T) {
	client := newClientForServer(t, newTestServer(t))

	g := &googleClient{Config: Config{ProjectID: "test", SubscriptionName: "sub"}}

	sub, err := g.getSubscription(t.Context(), client.Topic("some-topic"))

	assert.Nil(t, sub)
	require.ErrorIs(t, err, errClientNotConnected)
}

func TestGoogleClient_InjectedServerErrors(t *testing.T) {
	const topic = "injected-topic"

	tests := []struct {
		desc       string
		opt        pstest.ServerReactorOption
		setupMocks func(m *MockMetrics)
		call       func(ctx context.Context, g *googleClient) error
		expCode    codes.Code
	}{
		{
			desc: "publish result returns error",
			opt:  pstest.WithErrorInjection("Publish", codes.PermissionDenied, "publish denied"),
			setupMocks: func(m *MockMetrics) {
				m.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_publish_total_count", "topic", topic)
			},
			call: func(ctx context.Context, g *googleClient) error {
				return g.Publish(ctx, topic, []byte("hello"))
			},
			expCode: codes.PermissionDenied,
		},
		{
			desc: "subscribe fails checking subscription existence",
			opt:  pstest.WithErrorInjection("GetSubscription", codes.PermissionDenied, "get denied"),
			setupMocks: func(m *MockMetrics) {
				m.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count",
					"topic", topic, "subscription_name", "sub")
			},
			call: func(ctx context.Context, g *googleClient) error {
				_, err := g.Subscribe(ctx, topic)
				return err
			},
			expCode: codes.PermissionDenied,
		},
		{
			desc: "subscribe fails creating subscription",
			opt:  pstest.WithErrorInjection("CreateSubscription", codes.PermissionDenied, "create denied"),
			setupMocks: func(m *MockMetrics) {
				m.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count",
					"topic", topic, "subscription_name", "sub")
			},
			call: func(ctx context.Context, g *googleClient) error {
				_, err := g.Subscribe(ctx, topic)
				return err
			},
			expCode: codes.PermissionDenied,
		},
		{
			desc:       "query fails getting subscription",
			opt:        pstest.WithErrorInjection("GetSubscription", codes.PermissionDenied, "get denied"),
			setupMocks: func(*MockMetrics) {},
			call: func(ctx context.Context, g *googleClient) error {
				_, err := g.Query(ctx, topic)
				return err
			},
			expCode: codes.PermissionDenied,
		},
		{
			desc:       "delete topic not found is ignored",
			opt:        pstest.WithErrorInjection("DeleteTopic", codes.NotFound, "Topic not found"),
			setupMocks: func(*MockMetrics) {},
			call: func(ctx context.Context, g *googleClient) error {
				return g.DeleteTopic(ctx, topic)
			},
			expCode: codes.OK,
		},
		{
			desc:       "delete topic other error is returned",
			opt:        pstest.WithErrorInjection("DeleteTopic", codes.PermissionDenied, "delete denied"),
			setupMocks: func(*MockMetrics) {},
			call: func(ctx context.Context, g *googleClient) error {
				return g.DeleteTopic(ctx, topic)
			},
			expCode: codes.PermissionDenied,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockMetrics := NewMockMetrics(ctrl)

			tc.setupMocks(mockMetrics)

			g := &googleClient{
				client:      newClientForServer(t, newTestServer(t, tc.opt)),
				logger:      logging.NewMockLogger(logging.DEBUG),
				metrics:     mockMetrics,
				Config:      Config{ProjectID: "test-project", SubscriptionName: "sub"},
				receiveChan: make(map[string]chan *pubsub.Message),
				subStarted:  make(map[string]struct{}),
			}

			err := tc.call(t.Context(), g)

			assert.Equal(t, tc.expCode, grpcstatus.Code(err))
		})
	}
}

func TestGoogleClient_applyReceiveSettings(t *testing.T) {
	tests := []struct {
		name     string
		cfg      Config
		expMsgs  int
		expBytes int
		expGoros int
	}{
		{
			name:     "overrides every field when set",
			cfg:      Config{MaxOutstandingMessages: 250, MaxOutstandingBytes: 5000, NumGoroutines: 3},
			expMsgs:  250,
			expBytes: 5000,
			expGoros: 3,
		},
		{
			name:     "falls back to GoFr defaults when unset",
			cfg:      Config{},
			expMsgs:  DefaultMaxOutstandingMessages,
			expBytes: DefaultMaxOutstandingBytes,
			expGoros: DefaultNumGoroutines,
		},
		{
			name:     "overrides only the fields that are set",
			cfg:      Config{MaxOutstandingMessages: 50},
			expMsgs:  50,
			expBytes: DefaultMaxOutstandingBytes,
			expGoros: DefaultNumGoroutines,
		},
		{
			// Negative values are passed straight through to the SDK (only zero maps to a default),
			// where -1 means unlimited for messages/bytes and NumGoroutines below 1 falls back to 10.
			name:     "passes negative values through unchanged",
			cfg:      Config{MaxOutstandingMessages: -1, MaxOutstandingBytes: -1, NumGoroutines: -1},
			expMsgs:  -1,
			expBytes: -1,
			expGoros: -1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := &googleClient{Config: tc.cfg}
			sub := &gcPubSub.Subscription{ReceiveSettings: gcPubSub.DefaultReceiveSettings}

			g.applyReceiveSettings(sub)

			assert.Equal(t, tc.expMsgs, sub.ReceiveSettings.MaxOutstandingMessages)
			assert.Equal(t, tc.expBytes, sub.ReceiveSettings.MaxOutstandingBytes)
			assert.Equal(t, tc.expGoros, sub.ReceiveSettings.NumGoroutines)
		})
	}
}

func TestGoogleClient_defaultsMatchSDK(t *testing.T) {
	assert.Equal(t, DefaultMaxOutstandingMessages, gcPubSub.DefaultReceiveSettings.MaxOutstandingMessages)
	assert.Equal(t, DefaultMaxOutstandingBytes, gcPubSub.DefaultReceiveSettings.MaxOutstandingBytes)
	assert.Equal(t, DefaultNumGoroutines, gcPubSub.DefaultReceiveSettings.NumGoroutines)
}

func TestGoogleClient_getSubscription_AppliesReceiveSettings(t *testing.T) {
	client := getGoogleClient(t)

	defer client.Close()

	g := &googleClient{
		client: client,
		logger: logging.NewMockLogger(logging.DEBUG),
		Config: Config{
			ProjectID:              "test",
			SubscriptionName:       "sub",
			MaxOutstandingMessages: 250,
			MaxOutstandingBytes:    5000,
			NumGoroutines:          3,
		},
	}

	topic, err := client.CreateTopic(t.Context(), "flow-control-topic")
	require.NoError(t, err)

	sub, err := g.getSubscription(t.Context(), topic)
	require.NoError(t, err)

	assert.Equal(t, 250, sub.ReceiveSettings.MaxOutstandingMessages)
	assert.Equal(t, 5000, sub.ReceiveSettings.MaxOutstandingBytes)
	assert.Equal(t, 3, sub.ReceiveSettings.NumGoroutines)
}
