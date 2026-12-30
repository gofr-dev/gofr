package mqtt

import (
	"context"
	"errors"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/datasource"
	"gofr.dev/pkg/gofr/datasource/pubsub"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

var (
	errToken = errors.New("connection error with MQTT")
	errTest  = errors.New("test error")
)

var (
	//nolint:gochecknoglobals //used for testing purposes only
	mockConfigs = &Config{
		Protocol:         "tcp",
		Hostname:         "localhost",
		Port:             1883,
		Username:         "admin",
		Password:         "admin",
		ClientID:         "abc2222",
		QoS:              1,
		Order:            false,
		RetrieveRetained: false,
		KeepAlive:        0,
	}
	//nolint:gochecknoglobals //used for testing purposes only
	msg = []byte(`hello world`)
)

func TestMQTT_New(t *testing.T) {
	var client *MQTT

	conf := Config{
		Protocol:         "tcp",
		Hostname:         "localhost",
		Port:             1883,
		QoS:              0,
		Order:            false,
		RetrieveRetained: true,
	}

	var errOut string

	out := testutil.StdoutOutputForFunc(func() {
		errOut = testutil.StderrOutputForFunc(func() {
			mockLogger := logging.NewMockLogger(logging.WARN)
			client = New(&conf, mockLogger, nil)
		})
	})

	assert.NotNil(t, client.Client)
	assert.Contains(t, errOut, "could not connect to MQTT")
	assert.Contains(t, out, "MQTT_RETRIEVE_RETAINED (Config.RetrieveRetained) is deprecated",
		"New must log the deprecation warning for the deprecated key")
}

// TestMQTT_EmptyConfigs test the scenario where configs are not provided and
// a client tries to connect to the public broker.
func TestMQTT_EmptyConfigs(t *testing.T) {
	var client *MQTT

	out := testutil.StdoutOutputForFunc(func() {
		mockLogger := logging.NewMockLogger(logging.DEBUG)
		client = New(&Config{Username: "gofr-mqtt-test"}, mockLogger, nil)
	})

	assert.NotNil(t, client)
	assert.Contains(t, out, "connected to MQTT")
}

func TestMQTT_getMQTTClientOptions(t *testing.T) {
	conf := Config{
		Protocol: "tcp",
		Hostname: "localhost",
		Port:     1883,
		QoS:      0,
		Username: "user",
		Password: "pass",
		ClientID: "test",
		Order:    false,
	}

	expectedURL, _ := url.Parse("tcp://localhost:1883")
	options := getMQTTClientOptions(&conf)

	assert.Contains(t, options.ClientID, conf.ClientID)
	assert.ElementsMatch(t, options.Servers, []*url.URL{expectedURL})
	assert.Equal(t, conf.Username, options.Username)
	assert.Equal(t, conf.Password, options.Password)
	assert.Equal(t, conf.Order, options.Order)
}

func TestMQTT_getMQTTClientOptions_PersistentSession(t *testing.T) {
	options := getMQTTClientOptions(&Config{
		Protocol: "tcp", Hostname: "localhost", Port: 1883,
		PersistentSession: true, FixedClientID: "orders-1", ClientID: "ignored",
	})

	assert.True(t, options.AutoAckDisabled)
	assert.False(t, options.CleanSession)
	assert.Equal(t, "orders-1", options.ClientID)
}

func TestMQTT_getMQTTClientOptions_DefaultsUnchanged(t *testing.T) {
	options := getMQTTClientOptions(&Config{Protocol: "tcp", Hostname: "localhost", Port: 1883, ClientID: "test"})

	assert.False(t, options.AutoAckDisabled)
	assert.True(t, options.CleanSession)
	assert.Regexp(t, `^[0-9a-f-]{36}-test$`, options.ClientID)
}

func TestMQTT_getMQTTClientOptions_PersistentWithoutClientID(t *testing.T) {
	options := getMQTTClientOptions(&Config{Protocol: "tcp", Hostname: "localhost", Port: 1883, PersistentSession: true})

	assert.False(t, options.AutoAckDisabled)
	assert.True(t, options.CleanSession)
}

func TestMQTT_New_PersistentWithoutClientIDLogsError(t *testing.T) {
	out := testutil.StderrOutputForFunc(func() {
		New(&Config{Protocol: "tcp", Hostname: "localhost", Port: 1, PersistentSession: true, KeepAlive: time.Second},
			logging.NewMockLogger(logging.ERROR), nil)
	})

	assert.Contains(t, out, "a persistent MQTT session needs a fixed client ID")
}

func TestMQTT_New_PersistentWithQoS0LogsWarning(t *testing.T) {
	// The mock logger writes WARN to stdout; only ERROR and above go to stderr.
	out := testutil.StdoutOutputForFunc(func() {
		New(&Config{Protocol: "tcp", Hostname: "localhost", Port: 1, PersistentSession: true, FixedClientID: "orders-1",
			KeepAlive: time.Second}, logging.NewMockLogger(logging.WARN), nil)
	})

	assert.Contains(t, out, "a persistent MQTT session has no effect with QoS 0")
}

// A persistent session receives queued messages right after the connect, before Subscribe adds a route,
// so the client needs a default handler from the start. On the old code none was set (mqtt.go New) and
// paho dropped such a message without acking it.
func TestMQTT_New_PersistentSetsDefaultPublishHandler(t *testing.T) {
	m := New(&Config{Protocol: "tcp", Hostname: "localhost", Port: 1, PersistentSession: true, FixedClientID: "orders-1",
		QoS: 1, KeepAlive: time.Second}, logging.NewMockLogger(logging.FATAL), nil)

	require.NotNil(t, m.pending)
}

func TestMQTT_New_CleanSessionHasNoPendingStore(t *testing.T) {
	m := New(&Config{Protocol: "tcp", Hostname: "localhost", Port: 1, KeepAlive: time.Second},
		logging.NewMockLogger(logging.FATAL), nil)

	assert.Nil(t, m.pending)
}

func TestMQTT_SubscribeReturnsMessageDeliveredBeforeSubscribe(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockClient := NewMockClient(ctrl)
	mockToken := NewMockToken(ctrl)
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)

	pending := newPendingMessages(mockLogger.Warnf)
	acks := 0

	// the broker resends the unacked message before any route exists
	pending.handler(nil, ackCountingMessage{mockMessage: mockMessage{topic: "orders/new", payload: "M", qos: 1}, acks: &acks})
	pending.handler(nil, mockMessage{topic: "other", payload: "x", qos: 1})

	mockClient.EXPECT().IsConnected().Return(true)
	mockClient.EXPECT().Subscribe("orders/#", byte(1), gomock.Any()).Return(mockToken)
	mockToken.EXPECT().Wait().Return(true)
	mockToken.EXPECT().Error().Return(nil).AnyTimes()
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()

	m := &MQTT{Client: mockClient, config: &Config{QoS: 1}, logger: mockLogger, metrics: mockMetrics,
		subscriptions: make(map[string]subscription), mu: new(sync.RWMutex), pending: pending}

	msg, err := m.Subscribe(t.Context(), "orders/#")

	require.NoError(t, err)
	require.NotNil(t, msg)
	assert.Equal(t, "M", string(msg.Value))
	assert.Equal(t, 0, acks, "the message is acked by Commit, not by Subscribe")
	assert.Len(t, pending.msgs, 1, "a message for another topic stays held")
}

func TestTopicMatches(t *testing.T) {
	tests := []struct {
		filter, topic string
		want          bool
	}{
		{"a/b", "a/b", true},
		{"a/b", "a/c", false},
		{"a/+", "a/b", true},
		{"a/+", "a/b/c", false},
		{"a/#", "a/b/c", true},
		{"#", "a/b", true},
		{"a/b/c", "a/b", false},
		{"a/#", "a", true},
		{"#", "$SYS/x", false},
		{"+/x", "$SYS/x", false},
		{"$SYS/#", "$SYS/x", true},
		{"$SYS/+", "$SYS/x", true},
	}

	for _, tc := range tests {
		assert.Equal(t, tc.want, topicMatches(tc.filter, tc.topic), "%s vs %s", tc.filter, tc.topic)
	}
}

func TestPendingMessages_TakeStripsSharedSubscriptionPrefix(t *testing.T) {
	p := newPendingMessages(func(string, ...any) {})

	p.handler(nil, mockMessage{topic: "orders/new"})
	p.handler(nil, mockMessage{topic: "orders/old"})
	p.handler(nil, mockMessage{topic: "other"})

	held := p.take("$share/workers/orders/+")

	assert.Len(t, held, 2)
	assert.Len(t, p.msgs, 1)
}

func TestStripSharePrefix(t *testing.T) {
	tests := []struct {
		filter string
		want   string
	}{
		{"orders/+", "orders/+"},
		{"$share/workers/orders/+", "orders/+"},
		{"$share/workers", "$share/workers"}, // no topic filter after the group: left as it is
	}

	for _, tc := range tests {
		assert.Equal(t, tc.want, stripSharePrefix(tc.filter), tc.filter)
	}
}

func TestMQTT_DisconnectKeepsSubscriptionsOfPersistentSession(t *testing.T) {
	ctrl, client, mockClient, _, _ := getMockMQTT(t, mockConfigs)
	defer ctrl.Finish()

	client.pending = newPendingMessages(func(string, ...any) {})
	client.subscriptions = map[string]subscription{"test/topic": {done: make(chan struct{})}}

	// no Unsubscribe is expected: the broker keeps queuing for the session while the app is down
	mockClient.EXPECT().Disconnect(uint(1))

	require.NoError(t, client.Disconnect(1))

	assert.Contains(t, client.subscriptions, "test/topic")
}

func TestMQTT_UnsubscribeStillUnsubscribesPersistentSession(t *testing.T) {
	ctrl, client, mockClient, _, mockToken := getMockMQTT(t, mockConfigs)
	defer ctrl.Finish()

	client.pending = newPendingMessages(func(string, ...any) {})
	client.subscriptions = map[string]subscription{"test/topic": {done: make(chan struct{})}}

	mockClient.EXPECT().Unsubscribe("test/topic").Return(mockToken)
	mockToken.EXPECT().Wait().Return(true)
	mockToken.EXPECT().Error().Return(nil)

	require.NoError(t, client.Unsubscribe("test/topic"))

	assert.NotContains(t, client.subscriptions, "test/topic")
}

func TestUnackedTracker_WarnsWhenFailedMessagesPileUp(t *testing.T) {
	var warned int

	now := time.Now()
	u := newUnackedTracker(func(string, ...any) { warned++ })
	u.now = func() time.Time { return now }

	for range unackedWarnThreshold - 1 {
		u.handedOut()
	}

	assert.Zero(t, warned, "below the threshold")

	u.handedOut()
	assert.Equal(t, 1, warned)

	u.handedOut()
	assert.Equal(t, 1, warned, "throttled")

	now = now.Add(unackedWarnInterval)

	u.handedOut()
	assert.Equal(t, 2, warned)
}

func TestUnackedTracker_CommittedMessagesDoNotCount(t *testing.T) {
	warned := 0
	u := newUnackedTracker(func(string, ...any) { warned++ })

	// a slow handler holds one message at a time and commits it: never a warning
	for range 5 * unackedWarnThreshold {
		u.committed(u.handedOut())
	}

	assert.Zero(t, warned)
	assert.Zero(t, u.count)
}

func TestUnackedTracker_ResetForgetsMessagesTheBrokerRedelivers(t *testing.T) {
	u := newUnackedTracker(func(string, ...any) {})
	gen := u.handedOut()

	u.reset()
	u.committed(gen) // a commit of a message from before the reconnect must not undercount

	assert.Zero(t, u.count)

	u.handedOut()
	u.committed(gen)

	assert.Equal(t, 1, u.count)
}

func TestMessage_CommitReleasesTrackerOnce(t *testing.T) {
	acks := 0
	u := newUnackedTracker(func(string, ...any) {})
	m := &message{msg: newAckCountingMessage(&acks)}

	m.track(u)
	assert.Equal(t, 1, u.count)

	m.Commit()
	m.Commit()

	assert.Zero(t, u.count)
}

func TestMQTT_SubscribeTracksMessageUntilCommit(t *testing.T) {
	ctrl, client, mockClient, mockMetrics, mockToken := getMockMQTT(t, mockConfigs)
	defer ctrl.Finish()

	client.unacked = newUnackedTracker(func(string, ...any) {})
	acks := 0

	mockClient.EXPECT().IsConnected().Return(true)
	mockClient.EXPECT().Subscribe("t", mockConfigs.QoS, gomock.Any()).DoAndReturn(
		func(_ string, _ byte, h mqtt.MessageHandler) mqtt.Token {
			h(nil, newAckCountingMessage(&acks))

			return mockToken
		})
	mockToken.EXPECT().Wait().Return(true)
	mockToken.EXPECT().Error().Return(nil).AnyTimes()
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	got, err := client.Subscribe(t.Context(), "t")

	require.NoError(t, err)
	assert.Equal(t, 1, client.unacked.count, "handed to the app, not committed")

	got.Committer.Commit()

	assert.Zero(t, client.unacked.count)
	assert.Equal(t, 1, acks)
}

func TestPendingMessages_CapsHeldMessages(t *testing.T) {
	warned := 0
	p := newPendingMessages(func(string, ...any) { warned++ })

	for range maxPendingMessages + 1 {
		p.handler(nil, mockMessage{topic: "t"})
	}

	assert.Len(t, p.msgs, maxPendingMessages)
	assert.Equal(t, 1, warned)
}

func TestMQTT_createQueryMessageHandler_Acks(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mq := &MQTT{logger: NewMockLogger(ctrl)}
	acks := 0

	mq.createQueryMessageHandler(t.Context(), make(chan *pubsub.Message, 1), "t")(nil, newAckCountingMessage(&acks))

	assert.Equal(t, 1, acks)
}

func Test_getHandler_AcksOnlyOnSuccess(t *testing.T) {
	tests := []struct {
		desc string
		err  error
		acks int
	}{
		{"handler succeeds", nil, 1},
		{"handler fails", errTest, 0},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			acks := 0

			getHandler(func(*pubsub.Message) error { return tc.err })(nil, newAckCountingMessage(&acks))

			assert.Equal(t, tc.acks, acks)
		})
	}
}

func TestMQTT_Ping(t *testing.T) {
	ctrl, mq, mockClient, _, _ := getMockMQTT(t, nil)
	defer ctrl.Finish()

	mockClient.EXPECT().IsConnected().Return(true)
	// Success Case
	err := mq.Ping()
	require.NoError(t, err)

	mockClient.EXPECT().Disconnect(uint(1))

	// Disconnect the client
	_ = mq.Disconnect(1)

	mockClient.EXPECT().IsConnected().Return(false)
	// Failure Case
	err = mq.Ping()
	require.Error(t, err)
	assert.Equal(t, errClientNotConnected, err)
}

func TestMQTT_Disconnect(t *testing.T) {
	ctrl, client, mockClient, mockMetrics, mockToken := getMockMQTT(t, mockConfigs)
	defer ctrl.Finish()

	ctx := t.Context()

	mockMetrics.EXPECT().
		IncrementCounter(gomock.Any(), "app_pubsub_publish_total_count", "topic", "test")

	mockClient.EXPECT().Disconnect(uint(1))

	mockClient.EXPECT().Publish("test", mockConfigs.QoS, mockConfigs.RetrieveRetained, msg).Return(mockToken)

	mockToken.EXPECT().Wait().Return(true)
	mockToken.EXPECT().Error().Return(errToken).Times(3)

	// Disconnect the broker and then try to publish
	_ = client.Disconnect(1)

	err := client.Publish(ctx, "test", msg)
	require.Error(t, err)
	require.ErrorIs(t, err, errToken)
}

func TestMQTT_DisconnectWithSubscriptions(t *testing.T) {
	subs := make(map[string]subscription)
	subs["test/topic"] = subscription{
		msgs:    make(chan *pubsub.Message),
		done:    make(chan struct{}),
		handler: func(_ mqtt.Client, _ mqtt.Message) {},
	}

	ctrl, client, mockClient, _, mockToken := getMockMQTT(t, mockConfigs)
	defer ctrl.Finish()

	client.subscriptions = subs

	mockClient.EXPECT().Disconnect(uint(1))
	mockClient.EXPECT().Unsubscribe("test/topic").Return(mockToken)
	mockToken.EXPECT().Wait().Return(true)
	mockToken.EXPECT().Error().Return(nil)

	_ = client.Disconnect(1)

	// we assert that on unsubscribing the subscription gets deleted
	_, ok := client.subscriptions["test/topic"]
	assert.False(t, ok)
}

func TestMQTT_PublishSuccess(t *testing.T) {
	out := testutil.StdoutOutputForFunc(func() {
		ctrl, client, mockClient, mockMetrics, mockToken := getMockMQTT(t, mockConfigs)
		defer ctrl.Finish()

		ctx := t.Context()

		mockMetrics.EXPECT().
			IncrementCounter(gomock.Any(), "app_pubsub_publish_total_count", "topic", "test/topic")
		mockMetrics.EXPECT().
			IncrementCounter(gomock.Any(), "app_pubsub_publish_success_count", "topic", "test/topic")

		mockClient.EXPECT().Publish("test/topic", mockConfigs.QoS, mockConfigs.RetrieveRetained, msg).
			Return(mockToken)

		mockToken.EXPECT().Wait().Return(true)
		mockToken.EXPECT().Error().Return(nil)

		err := client.Publish(ctx, "test/topic", msg)

		require.NoError(t, err)
	})

	assert.Contains(t, out, "PUB")
	assert.Contains(t, out, "MQTT")
	assert.Contains(t, out, "hello world")
	assert.Contains(t, out, "test/topic")
}

func TestMQTT_PublishFailure(t *testing.T) {
	ctrl, client, mockClient, mockMetrics, mockToken := getMockMQTT(t, mockConfigs)
	defer ctrl.Finish()

	ctx := t.Context()
	// case where the client has been disconnected, resulting in a Publishing failure
	mockMetrics.EXPECT().
		IncrementCounter(gomock.Any(), "app_pubsub_publish_total_count", "topic", "test/topic")

	mockClient.EXPECT().Disconnect(uint(1))
	// Disconnect the client
	_ = client.Disconnect(1)

	mockClient.EXPECT().Publish("test/topic", mockConfigs.QoS, mockConfigs.RetrieveRetained, msg).Return(mockToken)
	mockToken.EXPECT().Wait().Return(true)
	mockToken.EXPECT().Error().Return(errToken).Times(3)

	err := client.Publish(ctx, "test/topic", []byte(`hello world`))

	require.Error(t, err)
	require.ErrorIs(t, err, errToken)
}

func TestMQTT_SubscribeSuccess(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer func() { require.NoError(t, tp.Shutdown(t.Context())) }()
	defer otel.SetTracerProvider(otel.GetTracerProvider())

	otel.SetTracerProvider(tp)

	ctrl, client, mockClient, mockMetrics, mockToken := getMockMQTT(t, mockConfigs)
	defer ctrl.Finish()

	ctx := t.Context()

	mockMetrics.EXPECT().
		IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count", "topic", "test/topic")
	mockMetrics.EXPECT().
		IncrementCounter(gomock.Any(), "app_pubsub_subscribe_success_count", "topic", "test/topic")
	mockClient.EXPECT().IsConnected().Return(true)
	mockClient.EXPECT().Subscribe("test/topic", mockConfigs.QoS, gomock.Any()).Return(mockToken)

	mockToken.EXPECT().Wait().Return(true)
	mockToken.EXPECT().Error().Return(nil)

	// Publish only once Subscribe has registered the topic: reading the map before that
	// yields a zero subscription whose nil channel would block the send forever.
	go func() {
		for {
			client.mu.RLock()
			sub, ok := client.subscriptions["test/topic"]
			client.mu.RUnlock()

			if ok {
				sub.msgs <- &pubsub.Message{
					Topic:     "test/topic",
					Value:     msg,
					MetaData:  nil,
					Committer: &message{msg: mockMessage{}},
				}

				return
			}

			runtime.Gosched()
		}
	}()

	m, err := client.Subscribe(ctx, "test/topic")

	require.NoError(t, err)
	require.NotNil(t, m)
	assert.Equal(t, msg, m.Value)
	require.Len(t, recorder.Ended(), 1)
	require.Equal(t, recorder.Ended()[0].SpanContext(), trace.SpanContextFromContext(m.Context()))
}

func TestMQTT_SubscribeFailure(t *testing.T) {
	ctrl, client, mockClient, _, mockToken := getMockMQTT(t, mockConfigs)
	defer ctrl.Finish()

	ctx := t.Context()

	mockClient.EXPECT().IsConnected().Return(true)
	mockClient.EXPECT().Subscribe("test/topic", mockConfigs.QoS, gomock.Any()).Return(mockToken)

	mockToken.EXPECT().Wait().Return(true)
	mockToken.EXPECT().Error().Return(errToken).Times(3)

	m, err := client.Subscribe(ctx, "test/topic")

	assert.Nil(t, m)
	require.Error(t, err)
	require.ErrorIs(t, err, errToken)
}

func TestMQTT_SubscribeUnsubscribedWhileWaiting(t *testing.T) {
	ctrl, client, mockClient, mockMetrics, mockToken := getMockMQTT(t, mockConfigs)
	defer ctrl.Finish()

	// If Unsubscribe does not end the wait, Subscribe returns on this deadline instead of hanging.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	subscribing := make(chan struct{})

	mockMetrics.EXPECT().
		IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count", "topic", "test/topic")
	mockClient.EXPECT().IsConnected().Return(true)
	mockClient.EXPECT().Subscribe("test/topic", mockConfigs.QoS, gomock.Any()).
		DoAndReturn(func(string, byte, mqtt.MessageHandler) mqtt.Token {
			close(subscribing)

			return mockToken
		})
	mockClient.EXPECT().Unsubscribe("test/topic").Return(mockToken)

	mockToken.EXPECT().Wait().Return(true).Times(2)
	mockToken.EXPECT().Error().Return(nil).Times(2)

	unsubscribed := make(chan error, 1)

	// Subscribe holds the lock until the topic is registered, so this Unsubscribe always finds it.
	go func() {
		<-subscribing

		unsubscribed <- client.Unsubscribe("test/topic")
	}()

	m, err := client.Subscribe(ctx, "test/topic")

	require.NoError(t, err)
	assert.Nil(t, m)
	require.NoError(t, ctx.Err(), "Subscribe returned on the context deadline, not on Unsubscribe")
	require.NoError(t, <-unsubscribed)
}

func TestMQTT_UnsubscribeReleasesBlockedHandler(t *testing.T) {
	ctrl, client, mockClient, mockMetrics, mockToken := getMockMQTT(t, mockConfigs)
	defer ctrl.Finish()

	var handler mqtt.MessageHandler

	mockMetrics.EXPECT().
		IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count", "topic", "test/topic")
	mockClient.EXPECT().IsConnected().Return(true)
	mockClient.EXPECT().Subscribe("test/topic", mockConfigs.QoS, gomock.Any()).
		DoAndReturn(func(_ string, _ byte, h mqtt.MessageHandler) mqtt.Token {
			handler = h

			return mockToken
		})
	mockClient.EXPECT().Unsubscribe("test/topic").Return(mockToken)

	mockToken.EXPECT().Wait().Return(true).Times(2)
	mockToken.EXPECT().Error().Return(nil).Times(2)

	// With the context already canceled, Subscribe registers the topic and returns without waiting.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := client.Subscribe(ctx, "test/topic")
	require.NoError(t, err)

	// Fill the buffer, so the next message blocks in the handler as it does when nothing reads the topic.
	for range messageBuffer {
		handler(nil, mockMessage{topic: "test/topic", payload: "hello world"})
	}

	released := make(chan struct{})

	go func() {
		defer close(released)

		handler(nil, mockMessage{topic: "test/topic", payload: "hello world"})
	}()

	require.NoError(t, client.Unsubscribe("test/topic"))

	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("message handler still blocked after Unsubscribe")
	}
}

func TestMQTT_UnsubscribeConcurrent(t *testing.T) {
	ctrl, client, mockClient, mockMetrics, mockToken := getMockMQTT(t, mockConfigs)
	defer ctrl.Finish()

	mockMetrics.EXPECT().
		IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count", "topic", "test/topic")
	mockClient.EXPECT().IsConnected().Return(true)
	mockClient.EXPECT().Subscribe("test/topic", mockConfigs.QoS, gomock.Any()).Return(mockToken)
	mockClient.EXPECT().Unsubscribe("test/topic").Return(mockToken).Times(2)

	mockToken.EXPECT().Wait().Return(true).Times(3)
	mockToken.EXPECT().Error().Return(nil).Times(3)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := client.Subscribe(ctx, "test/topic")
	require.NoError(t, err)

	// Two calls for the same topic must not race on the map or close the subscription twice (run with -race).
	var wg sync.WaitGroup

	for range 2 {
		wg.Go(func() {
			assert.NoError(t, client.Unsubscribe("test/topic"))
		})
	}

	wg.Wait()

	assert.Empty(t, client.subscriptions)
}

func TestMQTT_SubscribeWithFunc(t *testing.T) {
	ctrl, client, mockClient, _, mockToken := getMockMQTT(t, mockConfigs)
	defer ctrl.Finish()

	subscriptionFunc := func(msg *pubsub.Message) error {
		assert.Equal(t, "test/topic", msg.Topic)

		return nil
	}

	subscriptionFuncErr := func(*pubsub.Message) error {
		return errTest
	}

	// Success case
	mockClient.EXPECT().Subscribe("test/topic", mockConfigs.QoS, gomock.Any()).Return(mockToken)
	mockToken.EXPECT().Wait().Return(true)
	mockToken.EXPECT().Error().Return(nil)

	err := client.SubscribeWithFunction("test/topic", subscriptionFunc)
	require.NoError(t, err)

	// Error case where error is returned from subscription function
	mockClient.EXPECT().Subscribe("test/topic", mockConfigs.QoS, gomock.Any()).Return(mockToken)
	mockToken.EXPECT().Wait().Return(true)
	mockToken.EXPECT().Error().Return(nil)

	err = client.SubscribeWithFunction("test/topic", subscriptionFuncErr)
	require.NoError(t, err)

	// Unsubscribe from the topic
	mockClient.EXPECT().Unsubscribe("test/topic").Return(mockToken)
	mockToken.EXPECT().Wait().Return(true)
	mockToken.EXPECT().Error().Return(nil)

	_ = client.Unsubscribe("test/topic")

	// Error case where the client cannot connect
	mockClient.EXPECT().Disconnect(uint(1))
	_ = client.Disconnect(1)

	mockClient.EXPECT().Subscribe("test/topic", mockConfigs.QoS, gomock.Any()).Return(mockToken)
	mockToken.EXPECT().Wait().Return(true)
	mockToken.EXPECT().Error().Return(errToken).Times(2)

	err = client.SubscribeWithFunction("test/topic", subscriptionFunc)
	require.Error(t, err)
	require.ErrorIs(t, err, errToken)
}

func Test_getHandler(t *testing.T) {
	subscriptionFunc := func(msg *pubsub.Message) error {
		assert.Equal(t, []byte("hello from sub func"), msg.Value)
		assert.Equal(t, map[string]string{"qos": string(byte(1)), "retained": "false", "messageID": "123"}, msg.MetaData)
		assert.Equal(t, "test/topic", msg.Topic)

		return nil
	}

	h := getHandler(subscriptionFunc)

	h(nil, mockMessage{
		duplicate: false,
		qos:       1,
		retained:  false,
		topic:     "test/topic",
		messageID: 123,
		payload:   "hello from sub func",
	})
}

func TestMQTT_Unsubscribe(t *testing.T) {
	out := testutil.StderrOutputForFunc(func() {
		ctrl, client, mockClient, _, mockToken := getMockMQTT(t, mockConfigs)
		defer ctrl.Finish()

		// Success case
		mockClient.EXPECT().Unsubscribe("test/topic").Return(mockToken)
		mockToken.EXPECT().Wait().Return(true)
		mockToken.EXPECT().Error().Return(nil)

		err := client.Unsubscribe("test/topic")
		require.NoError(t, err)

		// Failure case
		mockClient.EXPECT().Disconnect(uint(1))
		_ = client.Disconnect(1)

		mockClient.EXPECT().Unsubscribe("test/topic").Return(mockToken)
		mockToken.EXPECT().Wait().Return(true)
		mockToken.EXPECT().Error().Return(errToken).Times(3)

		err = client.Unsubscribe("test/topic")
		require.Error(t, err)
	})

	assert.Contains(t, out, "error while unsubscribing from topic 'test/topic'")
}

func TestMQTT_CreateTopic(t *testing.T) {
	out := testutil.StderrOutputForFunc(func() {
		ctrl, client, mockClient, _, mockToken := getMockMQTT(t, mockConfigs)
		defer ctrl.Finish()

		// Success case
		mockClient.EXPECT().
			Publish("test/topic", mockConfigs.QoS, mockConfigs.RetrieveRetained, []byte("topic creation")).
			Return(mockToken)
		mockToken.EXPECT().Wait().Return(true)
		mockToken.EXPECT().Error().Return(nil)

		err := client.CreateTopic(t.Context(), "test/topic")
		require.NoError(t, err)

		// Failure case
		mockClient.EXPECT().Disconnect(uint(1))
		client.Client.Disconnect(1)

		mockClient.EXPECT().
			Publish("test/topic", mockConfigs.QoS, mockConfigs.RetrieveRetained, []byte("topic creation")).
			Return(mockToken)
		mockToken.EXPECT().Wait().Return(true)
		mockToken.EXPECT().Error().Return(errToken).Times(3)

		err = client.CreateTopic(t.Context(), "test/topic")
		require.Error(t, err)
	})

	assert.Contains(t, out, "unable to create topic 'test/topic'")
}

func TestMQTT_Health(t *testing.T) {
	// The Client is not configured(nil)
	out := testutil.StderrOutputForFunc(func() {
		m := &MQTT{config: &Config{}, logger: logging.NewMockLogger(logging.ERROR)}
		res := m.Health()
		assert.Equal(t, datasource.Health{
			Status:  "DOWN",
			Details: map[string]any{"backend": "MQTT", "host": ""},
		}, res)
	})

	assert.Contains(t, out, "datasource not initialized")

	// The client ping fails
	out = testutil.StderrOutputForFunc(func() {
		ctrl, client, mockClient, _, _ := getMockMQTT(t, mockConfigs)
		defer ctrl.Finish()

		mockClient.EXPECT().IsConnected().Return(false)

		res := client.Health()
		assert.Equal(t, datasource.Health{
			Status:  "DOWN",
			Details: map[string]any{"backend": "MQTT", "host": "localhost"},
		}, res)
	})

	assert.Contains(t, out, "health check failed")

	// Success Case - Status UP
	_ = testutil.StderrOutputForFunc(func() {
		ctrl, client, mockClient, _, _ := getMockMQTT(t, mockConfigs)
		defer ctrl.Finish()

		mockClient.EXPECT().IsConnected().Return(true)

		res := client.Health()
		assert.Equal(t, datasource.Health{
			Status:  "UP",
			Details: map[string]any{"backend": "MQTT", "host": "localhost"},
		}, res)
	})
}

func TestMQTT_DeleteTopic(t *testing.T) {
	m := &MQTT{}

	err := m.DeleteTopic(t.Context(), "test/topic")
	require.NoError(t, err)
}

func TestReconnectingHandler(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := NewMockLogger(ctrl)
	mockLogger.EXPECT().Infof("reconnecting to MQTT at '%v:%v' with clientID '%v'", "any", 1234, "gopher")

	handler := createReconnectingHandler(mockLogger, &Config{
		Hostname: "any",
		Port:     1234,
		ClientID: "gopher",
	})
	assert.NotNil(t, handler)

	handler(NewMockClient(ctrl), &mqtt.ClientOptions{})
}

func TestConnectionLostHandler(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := NewMockLogger(ctrl)
	mockLogger.EXPECT().Errorf("mqtt connection lost, error: %v", gomock.Any()).
		DoAndReturn(func(_ string, args ...any) {
			assert.Len(t, args, 1)
			require.Error(t, mqtt.ErrNotConnected, args[0])
		})

	connectionLostHandler := createConnectionLostHandler(mockLogger)
	connectionLostHandler(NewMockClient(ctrl), mqtt.ErrNotConnected)
}

func TestReconnectHandler(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	qos := byte(1)

	clientMock := NewMockClient(ctrl)
	tokenMock := NewMockToken(ctrl)

	clientMock.EXPECT().Subscribe("topic1", qos, gomock.Any()).Return(tokenMock)

	tokenMock.EXPECT().Wait().Return(true)
	tokenMock.EXPECT().Error().Return(nil)

	mockLogger := NewMockLogger(ctrl)

	mockLogger.EXPECT().Debugf("resubscribed to topic %s successfully", "topic1")

	msgsChan := make(chan *pubsub.Message)

	defer close(msgsChan)

	subs := map[string]subscription{
		"topic1": {
			msgs:    msgsChan,
			handler: func(_ mqtt.Client, _ mqtt.Message) {},
		},
	}

	reconnectHandler := createReconnectHandler(&sync.RWMutex{}, &Config{
		Hostname: "any",
		Port:     1234,
		ClientID: "gopher",
		QoS:      qos,
	}, subs, mockLogger)

	assert.NotNil(t, reconnectHandler)

	reconnectHandler(clientMock)
}

func TestMQTT_createMqttHandler(t *testing.T) {
	// The handler now only converts an incoming MQTT message into a pubsub.Message and pushes it
	// onto the channel. The span, the metrics and the "SUB" log moved to Subscribe — the point the
	// message is handed to a caller, and so the point that belongs in the caller's trace — and are
	// covered by TestMQTT_SubscribeSuccess and the tracing tests.
	msgs := make(chan *pubsub.Message, 1)

	// createMqttHandler no longer reads any client state, so a bare *MQTT is enough here.
	handler := (&MQTT{}).createMqttHandler(msgs, make(chan struct{}))

	handler(nil, mockMessage{false, 1, false, "test/topic", 123, "hello world"})

	m := <-msgs

	require.NotNil(t, m)
	assert.Equal(t, "test/topic", m.Topic)
	assert.Equal(t, msg, m.Value)
	assert.NotNil(t, m.Committer)

	meta, ok := m.MetaData.(map[string]string)
	require.True(t, ok, "MetaData should be a map[string]string")
	assert.Equal(t, "123", meta["messageID"])
	assert.Equal(t, "false", meta["retained"])
}

func getMockMQTT(t *testing.T, conf *Config) (*gomock.Controller, *MQTT, *MockClient, *MockMetrics, *MockToken) {
	t.Helper()

	ctrl := gomock.NewController(t)
	mockClient := NewMockClient(ctrl)
	mockToken := NewMockToken(ctrl)
	mockLogger := logging.NewMockLogger(logging.DEBUG)
	mockMetrics := NewMockMetrics(ctrl)

	mq := &MQTT{mockClient, mockLogger, mockMetrics, conf, make(map[string]subscription), &sync.RWMutex{}, nil, nil}

	return ctrl, mq, mockClient, mockMetrics, mockToken
}

func TestMQTT_Close(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	ctrl, client, mockMQTT, _, _ := getMockMQTT(t, mockConfigs)
	defer ctrl.Finish()

	mockMQTT.EXPECT().Disconnect(uint(0 * time.Millisecond))

	// Close the client
	err := client.Close()

	require.NoError(t, err)
}

func Test_parseQueryArgs(t *testing.T) {
	tests := []struct {
		name            string
		args            []any
		expectedTimeout time.Duration
		expectedLimit   int
	}{
		{"no args", []any{}, defaultQueryCollectTimeout, defaultQueryMessageLimit},
		{"only timeout arg", []any{10 * time.Second}, 10 * time.Second, defaultQueryMessageLimit},
		{"timeout and limit args", []any{15 * time.Second, 5}, 15 * time.Second, 5},
		{"invalid timeout type, valid limit", []any{"not a duration", 5}, defaultQueryCollectTimeout, 5},
		{"valid timeout, invalid limit type", []any{10 * time.Second, "not an int"}, 10 * time.Second, defaultQueryMessageLimit},
		{"only limit arg (nil for timeout)", []any{nil, 7}, defaultQueryCollectTimeout, 7},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			timeout, limit := parseQueryArgs(tt.args...)
			assert.Equal(t, tt.expectedTimeout, timeout, "Timeout mismatch")
			assert.Equal(t, tt.expectedLimit, limit, "Limit mismatch")
		})
	}
}

func TestMQTT_createQueryMessageHandler(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := NewMockLogger(ctrl)
	mq := &MQTT{logger: mockLogger}

	msgChan := make(chan *pubsub.Message, 1) // Buffer size of 1
	topic := "test/handler/topic"

	handler := mq.createQueryMessageHandler(t.Context(), msgChan, topic)

	mockMsg1 := &mockMessage{topic: topic, payload: "message 1", messageID: 123, qos: 1, retained: false}
	mockMsg2 := &mockMessage{topic: topic, payload: "message 2 (dropped)", messageID: 124, qos: 1, retained: false}

	// Send first message
	handler(nil, mockMsg1)

	// Expect a log when the second message is dropped due to buffer overflow
	mockLogger.EXPECT().Debugf("Query: msgChan full for topic %s, message dropped during collection", topic).Times(1)

	// Send second message, which should be dropped
	handler(nil, mockMsg2)

	// Assert the received message (single assertion block)
	receivedMsg := <-msgChan
	assert.Equal(t, mockMsg1.Topic(), receivedMsg.Topic)
	assert.Equal(t, mockMsg1.Payload(), receivedMsg.Value)

	meta := receivedMsg.MetaData.(map[string]string)
	assert.Equal(t, map[string]string{
		"messageID": strconv.Itoa(int(mockMsg1.MessageID())),
		"qos":       string(mockMsg1.Qos()),
		"retained":  strconv.FormatBool(mockMsg1.Retained()),
	}, meta, "Metadata mismatch")

	// Ensure the channel is empty
	assert.Empty(t, msgChan, "Channel should be empty after reading the first message")
}

func TestMQTT_subscribeToTopicForQuery_SuccessAndErrors(t *testing.T) {
	topic := "test/subquery"
	timeout := 50 * time.Millisecond
	dummyHandler := func(_ mqtt.Client, _ mqtt.Message) {}

	testCases := []struct {
		name        string
		waitSuccess bool
		tokenErr    error
		expectedErr error
	}{
		{"success", true, nil, nil},
		{"timeout without token error", false, nil, errSubscriptionTimeout},
		{"timeout with token error", false, errToken, errSubscriptionFailed},
		{"completed but token error", true, errToken, errSubscriptionFailed},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl, mq, mockClient, _, mockToken := getMockMQTT(t, mockConfigs)
			defer ctrl.Finish()

			mockClient.EXPECT().Subscribe(topic, mockConfigs.QoS, gomock.Any()).Return(mockToken)
			mockToken.EXPECT().WaitTimeout(timeout).Return(tc.waitSuccess)
			mockToken.EXPECT().Error().Return(tc.tokenErr)

			err := mq.subscribeToTopicForQuery(t.Context(), topic, timeout, dummyHandler)
			assert.ErrorIs(t, err, tc.expectedErr)
		})
	}
}

func TestMQTT_subscribeToTopicForQuery_ContextError(t *testing.T) {
	topicName := "test/subquery"
	subscribeTimeout := 50 * time.Millisecond // Short timeout for tests

	var dummyHandler mqtt.MessageHandler = func(_ mqtt.Client, _ mqtt.Message) {}

	t.Run("error_context_canceled_during_wait", func(t *testing.T) {
		ctrl, mq, mockClient, _, mockToken := getMockMQTT(t, mockConfigs)
		defer ctrl.Finish()

		cancelledCtx, cancel := context.WithCancel(t.Context())
		cancel() // Cancel context immediately

		mockClient.EXPECT().Subscribe(topicName, mockConfigs.QoS, gomock.Any()).Return(mockToken)
		mockToken.EXPECT().WaitTimeout(subscribeTimeout).Return(false) // Assume WaitTimeout returns false due to context

		err := mq.subscribeToTopicForQuery(cancelledCtx, topicName, subscribeTimeout, dummyHandler)

		require.Error(t, err)
		require.ErrorIs(t, err, context.Canceled) // Check that the specific context error is wrapped
		assert.Contains(t, err.Error(), "context error during MQTT subscription to '"+topicName+"': context canceled")
	})

	t.Run("error_context_deadline_exceeded_during_wait", func(t *testing.T) {
		ctrl, mq, mockClient, _, mockToken := getMockMQTT(t, mockConfigs)
		defer ctrl.Finish()

		deadlineCtx, cancel := context.WithTimeout(t.Context(), 1*time.Nanosecond) // Ensure deadline exceeded
		defer cancel()

		time.Sleep(5 * time.Millisecond) // Give time for deadline to pass

		mockClient.EXPECT().Subscribe(topicName, mockConfigs.QoS, gomock.Any()).Return(mockToken)
		mockToken.EXPECT().WaitTimeout(subscribeTimeout).Return(false)

		err := mq.subscribeToTopicForQuery(deadlineCtx, topicName, subscribeTimeout, dummyHandler)

		require.Error(t, err)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Contains(t, err.Error(), "context error during MQTT subscription to '"+topicName+"': context deadline exceeded")
	})
}

func TestMQTT_Query_SuccessCases(t *testing.T) {
	topic := "test/query/success"

	testCases := []struct {
		name         string
		messageLimit int
		timeout      time.Duration
		messages     []string
		expectedData string
	}{
		{"one_message_default_args", 1, 150 * time.Millisecond, []string{"hello query one"}, "hello query one"},
		{"multiple_messages_limit_reached", 2, 150 * time.Millisecond, []string{"msgA", "msgB", "msgC"}, "msgA\nmsgB"},
		{"timeout_reached_before_limit", 5, 30 * time.Millisecond, []string{"only"}, "only"},
		{"no_messages_collected", 1, 30 * time.Millisecond, []string{}, ""},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl, mq, mockClient, _, mockSubToken := getMockMQTT(t, mockConfigs)
			defer ctrl.Finish()

			mockClient.EXPECT().IsConnected().Return(true)

			mockClient.EXPECT().Subscribe(topic, mockConfigs.QoS, gomock.Any()).
				DoAndReturn(func(_ string, _ byte, h mqtt.MessageHandler) mqtt.Token {
					for _, msg := range tc.messages {
						h(nil, &mockMessage{topic: topic, payload: msg, qos: mockConfigs.QoS})
					}

					return mockSubToken
				})

			mockSubToken.EXPECT().WaitTimeout(tc.timeout).Return(true)
			mockSubToken.EXPECT().Error().Return(nil)

			mockUnsubToken := NewMockToken(ctrl)
			mockClient.EXPECT().Unsubscribe(topic).Return(mockUnsubToken)
			mockUnsubToken.EXPECT().WaitTimeout(unsubscribeOpTimeout).Return(true)

			result, err := mq.Query(t.Context(), topic, tc.timeout, tc.messageLimit)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedData, string(result))
		})
	}
}

func TestMQTT_Query_Errors(t *testing.T) {
	t.Run("client not connected", func(t *testing.T) {
		_, mq, mockClient, _, _ := getMockMQTT(t, mockConfigs)

		mockClient.EXPECT().IsConnected().Return(false)

		result, err := mq.Query(t.Context(), "test/query")

		require.ErrorIs(t, err, errClientNotConnected)
		assert.Nil(t, result)
	})

	t.Run("empty topic", func(t *testing.T) {
		_, mq, mockClient, _, _ := getMockMQTT(t, mockConfigs)

		mockClient.EXPECT().IsConnected().Return(true)

		result, err := mq.Query(t.Context(), "")

		require.ErrorIs(t, err, errEmptyTopicName)
		assert.Nil(t, result)
	})

	t.Run("subscribe fails", func(t *testing.T) {
		_, mq, mockClient, _, mockToken := getMockMQTT(t, mockConfigs)

		mockClient.EXPECT().IsConnected().Return(true)
		mockClient.EXPECT().Subscribe("test/query", mockConfigs.QoS, gomock.Any()).Return(mockToken)
		mockToken.EXPECT().WaitTimeout(defaultQueryCollectTimeout).Return(true)
		mockToken.EXPECT().Error().Return(errToken)

		result, err := mq.Query(t.Context(), "test/query")

		require.ErrorIs(t, err, errSubscriptionFailed)
		require.ErrorIs(t, err, errToken)
		assert.Nil(t, result)
	})
}

// A canceled Query returns the cancellation and still unsubscribes, even when the broker does not answer in time.
func TestMQTT_Query_CanceledWhileCollecting(t *testing.T) {
	ctrl, mq, mockClient, _, mockSubToken := getMockMQTT(t, mockConfigs)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	mockUnsubToken := NewMockToken(ctrl)

	mockClient.EXPECT().IsConnected().Return(true)
	mockClient.EXPECT().Subscribe("test/query", mockConfigs.QoS, gomock.Any()).Return(mockSubToken)
	mockSubToken.EXPECT().WaitTimeout(defaultQueryCollectTimeout).Return(true)
	mockSubToken.EXPECT().Error().Return(nil)
	mockClient.EXPECT().Unsubscribe("test/query").Return(mockUnsubToken)
	mockUnsubToken.EXPECT().WaitTimeout(unsubscribeOpTimeout).Return(false)

	result, err := mq.Query(ctx, "test/query")

	require.ErrorIs(t, err, errQueryCancelled)
	require.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, result)
}

func TestMQTT_PublishRetainFlag(t *testing.T) {
	testCases := []struct {
		desc         string
		conf         Config
		wantRetained bool
	}{
		{desc: "neither setting: publish without retain", conf: Config{QoS: 1}, wantRetained: false},
		{desc: "PublishRetained: publish with retain", conf: Config{QoS: 1, PublishRetained: true}, wantRetained: true},
		{desc: "deprecated RetrieveRetained keeps retaining", conf: Config{QoS: 1, RetrieveRetained: true}, wantRetained: true},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			conf := tc.conf

			ctrl, client, mockClient, mockMetrics, mockToken := getMockMQTT(t, &conf)
			defer ctrl.Finish()

			mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), "topic", "test/topic").Times(2)
			mockClient.EXPECT().Publish("test/topic", conf.QoS, tc.wantRetained, msg).Return(mockToken)
			mockToken.EXPECT().Wait().Return(true)
			mockToken.EXPECT().Error().Return(nil)

			require.NoError(t, client.Publish(t.Context(), "test/topic", msg))
		})
	}
}

func TestMQTT_getMQTTClientOptions_ResumeSubs(t *testing.T) {
	testCases := []struct {
		desc       string
		conf       Config
		wantResume bool
	}{
		{desc: "neither setting: no resume", conf: Config{}, wantResume: false},
		{desc: "PublishRetained does not resume subscriptions", conf: Config{PublishRetained: true}, wantResume: false},
		{desc: "deprecated RetrieveRetained still resumes subscriptions", conf: Config{RetrieveRetained: true}, wantResume: true},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			options := getMQTTClientOptions(&tc.conf)

			assert.Equal(t, tc.wantResume, options.ResumeSubs)
		})
	}
}

func TestMQTT_warnDeprecated(t *testing.T) {
	testCases := []struct {
		desc     string
		conf     Config
		wantWarn bool
	}{
		{desc: "deprecated RetrieveRetained logs a warning", conf: Config{RetrieveRetained: true}, wantWarn: true},
		{desc: "PublishRetained logs no warning", conf: Config{PublishRetained: true}, wantWarn: false},
		{desc: "neither setting logs no warning", conf: Config{}, wantWarn: false},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				warnDeprecated(&tc.conf, logging.NewMockLogger(logging.WARN))
			})

			assert.Equal(t, tc.wantWarn, strings.Contains(out, "MQTT_RETRIEVE_RETAINED (Config.RetrieveRetained) is deprecated"))
		})
	}
}
