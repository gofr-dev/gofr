package mqtt

import (
	"context"
	"errors"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"gofr.dev/pkg/gofr/datasource"
	"gofr.dev/pkg/gofr/datasource/pubsub"
)

const (
	publicBroker               = "broker.emqx.io"
	messageBuffer              = 10
	defaultRetryTimeout        = 10 * time.Second
	maxRetryTimeout            = 1 * time.Minute
	defaultQueryMessageLimit   = 10
	defaultQueryCollectTimeout = 5 * time.Second
	unsubscribeOpTimeout       = 2 * time.Second
	mqttBackend                = "MQTT"

	// Health-details keys.
	healthDetailBackend = "backend"
	healthDetailHost    = "host"

	// Metadata keys set on every received message.
	metaDataQoS       = "qos"
	metaDataRetained  = "retained"
	metaDataMessageID = "messageID"
)

var (
	errClientNotConnected  = errors.New("mqtt client not connected")
	errEmptyTopicName      = errors.New("empty topic name")
	errSubscriptionTimeout = errors.New("timed out waiting for MQTT subscription")
	errSubscriptionFailed  = errors.New("failed to subscribe to MQTT topic")
	errQueryCancelled      = errors.New("query canceled")
)

type SubscribeFunc func(*pubsub.Message) error

// MQTT is the struct that implements PublisherSubscriber interface to
// provide functionality for the MQTT as a pubsub.
type MQTT struct {
	// contains filtered or unexported fields
	mqtt.Client

	logger  Logger
	metrics Metrics

	config        *Config
	subscriptions map[string]subscription
	mu            *sync.RWMutex

	// pending is set only with a persistent session, see pendingMessages.
	pending *pendingMessages
	// unacked is set only with a persistent session, see unackedTracker.
	unacked *unackedTracker
}

type Config struct {
	Protocol string
	Hostname string
	Port     int
	Username string
	Password string
	ClientID string
	QoS      byte
	Order    bool
	// Deprecated: use PublishRetained. Despite its name, RetrieveRetained sets the retain flag on
	// every published message; it does not control receiving retained messages, which MQTT 3.1.1
	// brokers always deliver to new subscribers. When Hostname is set, it also enables paho's
	// ResumeSubs option, which PublishRetained does not.
	RetrieveRetained bool
	PublishRetained  bool // retain every published message; the broker keeps the last one per topic for later subscribers
	KeepAlive        time.Duration
	CloseTimeout     time.Duration

	// PersistentSession turns paho's auto-ack off and uses a persistent session, so a message is acked
	// only in Commit and the broker redelivers unacked ones on reconnect. It needs FixedClientID.
	PersistentSession bool
	// FixedClientID is used as the client ID as is, instead of a random one. A persistent session
	// needs it, because the broker keys the session by client ID.
	FixedClientID string
}

// subscription is what Subscribe keeps per topic. Unsubscribe closes done, never msgs: paho can
// still be running the handler, and a send on a closed msgs would panic.
type subscription struct {
	msgs    chan *pubsub.Message
	done    chan struct{}
	handler func(_ mqtt.Client, msg mqtt.Message)
}

// New establishes a connection to MQTT Broker using the configs and return pubsub.MqttPublisherSubscriber
// with more MQTT focused functionalities related to subscribing(push), unsubscribing and disconnecting from broker.
func New(config *Config, logger Logger, metrics Metrics) *MQTT {
	warnDeprecated(config, logger)

	if config.PersistentSession && config.FixedClientID == "" {
		logger.Errorf("a persistent MQTT session needs a fixed client ID (MQTT_CLIENT_ID); using a clean session")
	}

	if config.Hostname == "" {
		if config.PersistentSession || config.FixedClientID != "" {
			logger.Warnf("no MQTT host is set, so the public broker is used and the persistent session and fixed client ID are ignored")
		}

		return getDefaultClient(config, logger, metrics)
	}

	options := getMQTTClientOptions(config)
	subs := make(map[string]subscription)
	mu := new(sync.RWMutex)

	var (
		pending *pendingMessages
		unacked *unackedTracker
	)

	onConnect := createReconnectHandler(mu, config, subs, logger)

	if options.AutoAckDisabled {
		unacked = newUnackedTracker(logger.Warnf)
		resubscribe := onConnect

		// the broker redelivers its unacked messages after a connect, so they are counted afresh
		onConnect = func(c mqtt.Client) {
			unacked.reset()
			resubscribe(c)
		}

		if config.QoS == 0 {
			logger.Warnf("a persistent MQTT session has no effect with QoS 0, " +
				"the broker keeps and redelivers only QoS 1 and 2 messages; set MQTT_QOS")
		}

		// The broker may send queued messages right after the connect, before Subscribe adds a route.
		pending = newPendingMessages(logger.Warnf)
		options.SetDefaultPublishHandler(pending.handler)
	}

	logger.Debugf("connecting to MQTT at '%v:%v' with clientID '%v'", config.Hostname, config.Port, options.ClientID)

	options.SetOnConnectHandler(onConnect)
	options.SetConnectionLostHandler(createConnectionLostHandler(logger))
	options.SetReconnectingHandler(createReconnectingHandler(logger, config))
	// create the client using the options above
	client := mqtt.NewClient(options)

	if token := client.Connect(); token.Wait() && token.Error() != nil {
		logger.Errorf("could not connect to MQTT at '%v:%v', error: %v", config.Hostname, config.Port, token.Error())

		go retryConnect(client, config, logger, options)
	} else {
		logger.Infof("connected to MQTT at '%v:%v' with clientID '%v'", config.Hostname, config.Port, options.ClientID)
	}

	return &MQTT{Client: client, config: config, logger: logger, subscriptions: subs, mu: mu, metrics: metrics,
		pending: pending, unacked: unacked}
}

// Subscribe returns the next message on the topic, subscribing to it on the broker on the first call.
// It returns nil, nil when ctx is done or when Unsubscribe is called for the topic while it waits.
// Unsubscribe is only final for a caller that then stops calling Subscribe: the next call subscribes
// to the topic again, and the subscriber loop behind app.Subscribe makes that call.
func (m *MQTT) Subscribe(ctx context.Context, topic string) (*pubsub.Message, error) {
	if !m.Client.IsConnected() {
		time.Sleep(defaultRetryTimeout)

		return nil, errClientNotConnected
	}

	m.mu.Lock()

	// get the message channel for the given topic
	subs, ok := m.subscriptions[topic]
	if !ok {
		subs.msgs = make(chan *pubsub.Message, messageBuffer)
		subs.done = make(chan struct{})
		subs.handler = m.createMqttHandler(subs.msgs, subs.done)
		token := m.Client.Subscribe(topic, m.config.QoS, subs.handler)

		if token.Wait() && token.Error() != nil {
			m.mu.Unlock()
			m.logger.Errorf("error getting a message from MQTT, error: %v", token.Error())

			return nil, token.Error()
		}

		m.subscriptions[topic] = subs
		m.replayPending(topic, subs)
	}

	m.mu.Unlock()

	m.metrics.IncrementCounter(ctx, "app_pubsub_subscribe_total_count", "topic", topic)

	select {
	// blocks if there are no messages in the channel
	case msg := <-subs.msgs:
		spanCtx, span := startSubscribeSpan(ctx, topic)
		defer span.End()

		if c, ok := msg.Committer.(*message); ok && m.unacked != nil {
			c.track(m.unacked)
		}

		m.metrics.IncrementCounter(spanCtx, "app_pubsub_subscribe_success_count", "topic", msg.Topic)

		m.logger.Debug(&pubsub.Log{
			Mode:          "SUB",
			CorrelationID: span.SpanContext().TraceID().String(),
			MessageValue:  string(msg.Value),
			Topic:         msg.Topic,
			Host:          m.config.Hostname,
			PubSubBackend: mqttBackend,
		})

		return msg.WithSpan(span), nil
	case <-subs.done:
		return nil, nil
	case <-ctx.Done():
		return nil, nil
	}
}

// replayPending hands the messages that arrived before this subscription existed to its handler.
// It runs in a goroutine, as the message buffer is smaller than what may be waiting.
func (m *MQTT) replayPending(topic string, subs subscription) {
	if m.pending == nil {
		return
	}

	held := m.pending.take(topic)
	if len(held) == 0 {
		return
	}

	go func() {
		for _, msg := range held {
			subs.handler(m.Client, msg)
		}
	}()
}

// Query retrieves messages from a topic, waiting up to a specified duration and message limit.
func (m *MQTT) Query(ctx context.Context, query string, args ...any) ([]byte, error) {
	if !m.Client.IsConnected() {
		return nil, errClientNotConnected
	}

	if query == "" {
		return nil, errEmptyTopicName
	}

	collectTimeout, messageLimit := parseQueryArgs(args...)

	msgChan := make(chan *pubsub.Message, messageBuffer)
	handler := m.createQueryMessageHandler(ctx, msgChan, query)

	if err := m.subscribeToTopicForQuery(ctx, query, collectTimeout, handler); err != nil {
		return nil, err
	}

	defer func() {
		unsubToken := m.Client.Unsubscribe(query)
		if !unsubToken.WaitTimeout(unsubscribeOpTimeout) {
			m.logger.Warnf("Query: timed out unsubscribing from topic %s", query)
		}
	}()

	queryCtx, cancel := context.WithTimeout(ctx, collectTimeout)
	defer cancel()

	resultBuffer, messagesCollected, collectionErr := m.collectMessages(queryCtx, msgChan, messageLimit, query)
	if collectionErr != nil {
		return nil, collectionErr
	}

	if resultBuffer.Len() == 0 && messagesCollected == 0 {
		m.logger.Debugf("Query: no messages collected for topic %s within timeout/limit", query)
	}

	return resultBuffer.Bytes(), nil
}

func (m *MQTT) Publish(ctx context.Context, topic string, message []byte) error {
	ctx, span := startPublishSpan(ctx, topic)
	defer span.End()

	m.metrics.IncrementCounter(ctx, "app_pubsub_publish_total_count", "topic", topic)

	s := time.Now()

	token := m.Client.Publish(topic, m.config.QoS, m.config.retainOnPublish(), message)

	// Check for errors during publishing (More on error reporting
	// https://pkg.go.dev/github.com/eclipse/paho.mqtt.golang#readme-error-handling)
	if token.Wait() && token.Error() != nil {
		m.logger.Errorf("error while publishing message, error: %v", token.Error())

		return token.Error()
	}

	t := time.Since(s)

	m.logger.Debug(&pubsub.Log{
		Mode:          "PUB",
		CorrelationID: span.SpanContext().TraceID().String(),
		MessageValue:  string(message),
		Topic:         topic,
		Host:          m.config.Hostname,
		PubSubBackend: mqttBackend,
		Time:          t.Microseconds(),
	})

	m.metrics.IncrementCounter(ctx, "app_pubsub_publish_success_count", "topic", topic)

	return nil
}

// warnDeprecated logs a warning for each deprecated setting in config.
func warnDeprecated(config *Config, logger Logger) {
	if config.RetrieveRetained {
		logger.Warnf("MQTT_RETRIEVE_RETAINED (Config.RetrieveRetained) is deprecated: it sets the retain flag " +
			"on every published message. Use MQTT_PUBLISH_RETAINED (Config.PublishRetained) instead.")
	}
}

// retainOnPublish reports whether published messages carry the retain flag. The deprecated
// RetrieveRetained keeps its original effect so existing configurations behave the same.
func (c *Config) retainOnPublish() bool {
	return c.PublishRetained || c.RetrieveRetained
}

func (m *MQTT) Health() datasource.Health {
	res := datasource.Health{
		Status: datasource.StatusDown,
		Details: map[string]any{
			healthDetailBackend: mqttBackend,
			healthDetailHost:    m.config.Hostname,
		},
	}

	if m.Client == nil {
		m.logger.Errorf("%v", "datasource not initialized")

		return res
	}

	err := m.Ping()
	if err != nil {
		m.logger.Errorf("%v", "health check failed")

		return res
	}

	res.Status = datasource.StatusUp

	return res
}

func (m *MQTT) CreateTopic(_ context.Context, topic string) error {
	token := m.Client.Publish(topic, m.config.QoS, false, []byte("topic creation"))
	token.Wait()

	if token.Error() != nil {
		m.logger.Errorf("unable to create topic '%s', error: %v", topic, token.Error())

		return token.Error()
	}

	return nil
}

// DeleteTopic is implemented to adhere to the PubSub Client interface
// Note: there is no concept of deletion.
func (*MQTT) DeleteTopic(_ context.Context, _ string) error {
	return nil
}

// Extended Functionalities for MQTT

// SubscribeWithFunction subscribe with a subscribing function, called whenever broker publishes a message.
func (m *MQTT) SubscribeWithFunction(topic string, subscribeFunc SubscribeFunc) error {
	token := m.Client.Subscribe(topic, 1, getHandler(subscribeFunc))

	if token.Wait() && token.Error() != nil {
		return token.Error()
	}

	return nil
}
