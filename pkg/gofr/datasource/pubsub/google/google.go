// Package google provides a client for interacting with Google Cloud Pub/Sub.This package facilitates interaction with
// Google Cloud Pub/Sub, allowing publishing and subscribing to topics, managing subscriptions, and handling messages.
package google

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	gcPubSub "cloud.google.com/go/pubsub" //nolint:staticcheck // pubsub v1 is deprecated in favor of v2; the migration is a separate change
	"google.golang.org/api/iterator"

	"gofr.dev/pkg/gofr/datasource/pubsub"
)

var (
	errProjectIDNotProvided    = errors.New("google project id not provided")
	errSubscriptionNotProvided = errors.New("subscription name not provided")
	errClientNotConnected      = errors.New("google pubsub client is not connected")
	errTopicName               = errors.New("empty topic name")
)

const (
	defaultRetryInterval = 10 * time.Second
	messageBufferSize    = 100
)

// Subscriber pull flow-control defaults, mirroring the SDK's DefaultReceiveSettings.
const (
	DefaultMaxOutstandingMessages = 1000
	DefaultMaxOutstandingBytes    = 1_000_000_000 // 1 GB
	DefaultNumGoroutines          = 10
)

type Config struct {
	ProjectID        string
	SubscriptionName string

	// Optional pull flow control, applied per subscribed topic (each topic gets its own
	// Receive flow controller). Zero uses the corresponding Default* (which mirrors the SDK).
	// A negative value is passed through to the SDK: for MaxOutstandingMessages and
	// MaxOutstandingBytes it means no limit, whereas NumGoroutines below 1 falls back to 10.
	// NumGoroutines is the number of StreamingPull streams, not handler concurrency, and does not
	// raise throughput under GoFr's one-message-at-a-time delivery per topic.
	MaxOutstandingMessages int
	MaxOutstandingBytes    int
	NumGoroutines          int
}

type googleClient struct {
	Config

	client      Client
	logger      pubsub.Logger
	metrics     Metrics
	receiveChan map[string]chan *pubsub.Message
	subStarted  map[string]struct{}
	mu          sync.RWMutex

	// ready is closed once the client is set, to wake subscribers waiting for the background connect.
	ready chan struct{}
}

const (
	defaultQueryTimeout = 30 * time.Second
	defaultMessageLimit = 10
)

//nolint:revive // We do not want anyone using the client without initialization steps.
func New(conf Config, logger pubsub.Logger, metrics Metrics) *googleClient {
	err := validateConfigs(&conf)
	if err != nil {
		logger.Errorf("could not configure google pubsub, error: %v", err)

		return nil
	}

	logger.Debugf("connecting to google pubsub client with projectID '%s' and subscriptionName '%s", conf.ProjectID, conf.SubscriptionName)

	var client googleClient

	client.Config = conf
	client.logger = logger
	client.metrics = metrics
	client.receiveChan = make(map[string]chan *pubsub.Message)
	client.subStarted = make(map[string]struct{})
	client.mu = sync.RWMutex{}

	gClient, err := connect(conf, logger)
	if err != nil {
		logWarnf(logger, "google pubsub client is not connected, retrying in the background every %s", defaultRetryInterval)

		go retryConnect(conf, logger, &client)

		return &client
	}

	client.client = gClient

	return &client
}

func connect(conf Config, logger pubsub.Logger) (*gcPubSub.Client, error) {
	return connectClient(conf, logger, true)
}

// connectClient dials and validates the connection; logFailures is false for the background retries,
// whose failures would otherwise repeat on every attempt.
func connectClient(conf Config, logger pubsub.Logger, logFailures bool) (*gcPubSub.Client, error) {
	client, err := gcPubSub.NewClient(context.Background(), conf.ProjectID)
	if err != nil {
		if logFailures {
			logger.Errorf("could not create Google PubSub client, error: %v", err)
		}

		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultRetryInterval)
	defer cancel()

	it := client.Topics(ctx)

	_, err = it.Next()
	if err != nil && !errors.Is(err, iterator.Done) {
		if logFailures {
			logger.Errorf("google pubsub connection validation failed, error: %v", err)
		}

		// The caller retries, so an open client here would leak on every attempt.
		_ = client.Close()

		return nil, err
	}

	// A project without topics is connected too.
	if err != nil {
		logger.Debugf("no topics found in Google PubSub")
	}

	logger.Logf("connected to google pubsub client, projectID: %s", client.Project())

	return client, nil
}

func (g *googleClient) Publish(ctx context.Context, topic string, message []byte) error {
	ctx, span, traceAttrs := startPublishSpan(ctx, topic)
	defer span.End()

	g.metrics.IncrementCounter(ctx, "app_pubsub_publish_total_count", "topic", topic)

	t, err := g.getTopic(ctx, topic)
	if err != nil {
		g.logger.Errorf("could not create topic '%s', error: %v", topic, err)

		return err
	}

	start := time.Now()
	result := t.Publish(ctx, &gcPubSub.Message{
		Data:        message,
		Attributes:  traceAttrs,
		PublishTime: time.Now(),
	})
	end := time.Since(start)

	_, err = result.Get(ctx)
	if err != nil {
		g.logger.Errorf("error publishing to google topic '%s', error: %v", topic, err)

		return err
	}

	g.logger.Debug(&pubsub.Log{
		Mode:          "PUB",
		CorrelationID: span.SpanContext().TraceID().String(),
		MessageValue:  string(message),
		Topic:         topic,
		Host:          g.ProjectID,
		PubSubBackend: "GCP",
		Time:          end.Microseconds(),
	})

	g.metrics.IncrementCounter(ctx, "app_pubsub_publish_success_count", "topic", topic)

	return nil
}

func (g *googleClient) Subscribe(ctx context.Context, topic string) (*pubsub.Message, error) {
	var end time.Duration

	// Wait for the background connect, which wakes this at once, so the subscription is created
	// without a delay and the caller does not log an error per retry.
	if !g.waitConnected(ctx) {
		return nil, errClientNotConnected
	}

	if !g.isConnected() {
		// wait before returning so the caller's loop does not spin while the connection is down.
		waitRetry(ctx)

		return nil, errClientNotConnected
	}

	g.metrics.IncrementCounter(ctx, "app_pubsub_subscribe_total_count", "topic", topic, "subscription_name", g.Config.SubscriptionName)

	receiveChan, err := g.startTopicSubscriber(ctx, topic, &end)
	if err != nil {
		return nil, err
	}

	select {
	case m := <-receiveChan:
		// Create span with links to producer span from message attributes
		spanCtx, span := startSubscribeSpan(ctx, topic, extractMessageAttrs(m.MetaData))
		defer span.End()

		g.metrics.IncrementCounter(spanCtx, "app_pubsub_subscribe_success_count", "topic", topic, "subscription_name",
			g.Config.SubscriptionName)

		g.logger.Debug(&pubsub.Log{
			Mode:          "SUB",
			CorrelationID: span.SpanContext().TraceID().String(),
			MessageValue:  string(m.Value),
			Topic:         topic,
			Host:          g.Config.ProjectID,
			PubSubBackend: "GCP",
			Time:          end.Microseconds(),
		})

		return m.WithSpan(span), nil
	case <-ctx.Done():
		return nil, nil
	}
}

// startTopicSubscriber lazily starts a receiver goroutine for the topic and returns its channel.
// Access to the shared receiveChan and subStarted maps is guarded by g.mu so that concurrent
// subscribers for different topics do not trigger a "concurrent map writes" fatal error.
func (g *googleClient) startTopicSubscriber(ctx context.Context, topic string, end *time.Duration) (chan *pubsub.Message, error) {
	g.mu.RLock()
	receiveChan, started := g.receiveChan[topic], false

	if _, ok := g.subStarted[topic]; ok {
		started = true
	}

	g.mu.RUnlock()

	if started {
		return receiveChan, nil
	}

	t, err := g.getTopic(ctx, topic)
	if err != nil {
		return nil, err
	}

	subscription, err := g.getSubscription(ctx, t)
	if err != nil {
		return nil, err
	}

	start := time.Now()

	receiveChan = make(chan *pubsub.Message)

	g.mu.Lock()

	// Recheck under the write lock: if another goroutine started this topic between the RLock
	// check and here, reuse its channel instead of starting a second receiver.
	if _, ok := g.subStarted[topic]; ok {
		receiveChan = g.receiveChan[topic]
		g.mu.Unlock()

		return receiveChan, nil
	}

	g.receiveChan[topic] = receiveChan
	g.subStarted[topic] = struct{}{}
	g.mu.Unlock()

	processMessage := func(ctx context.Context, msg *gcPubSub.Message) {
		m := pubsub.NewMessage(ctx)
		*end = time.Since(start)

		m.Topic = topic
		m.Value = msg.Data
		m.MetaData = msg.Attributes
		m.Committer = newGoogleMessage(msg)

		select {
		case receiveChan <- m:
		case <-ctx.Done():
		}
	}

	go func() {
		if recErr := subscription.Receive(ctx, processMessage); recErr != nil {
			g.logger.Errorf("error getting a message from google: %s", recErr.Error())
		}
	}()

	return receiveChan, nil
}

func (g *googleClient) Query(ctx context.Context, query string, args ...any) ([]byte, error) {
	if !g.isConnected() {
		return nil, errClientNotConnected
	}

	if query == "" {
		return nil, errTopicName
	}

	timeout, limit := parseQueryArgs(args...)

	// Query is a one-shot, bounded read via getQuerySubscription, so the subscriber's
	// ReceiveSettings (Config flow control) deliberately do not apply here.
	topic, err := g.getTopic(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to get topic: %w", err)
	}

	subscription, err := g.getQuerySubscription(ctx, topic)
	if err != nil {
		return nil, fmt.Errorf("failed to get subscription: %w", err)
	}

	msgChan := make(chan []byte, messageBufferSize)
	queryCtx, cancel := context.WithTimeout(ctx, timeout)

	defer cancel()

	// Start receiving messages
	go func() {
		defer close(msgChan)

		receiveCtx, receiveCancel := context.WithTimeout(queryCtx, timeout)
		defer receiveCancel()

		err := subscription.Receive(receiveCtx, func(_ context.Context, msg *gcPubSub.Message) {
			defer msg.Ack()

			select {
			case msgChan <- msg.Data:
			case <-receiveCtx.Done():
				return
			default:
				// Channel might be full, try non-blocking send
				g.logger.Debugf("Query: message channel full for topic %s", query)
			}
		})

		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			g.logger.Debugf("Query: receive ended for topic %s: %v", query, err)
		}
	}()

	// Collect messages
	return g.collectMessages(queryCtx, msgChan, limit), nil
}

// getClient returns the current client, which is nil until the background connect succeeds.
func (g *googleClient) getClient() Client {
	g.mu.RLock()
	defer g.mu.RUnlock()

	return g.client
}

func (g *googleClient) setClient(c Client) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.client = c

	ready := g.readyLocked()

	select {
	case <-ready:
	default:
		close(ready)
	}
}

// readyLocked returns the channel closed on connect; the caller must hold g.mu for writing.
func (g *googleClient) readyLocked() chan struct{} {
	if g.ready == nil {
		g.ready = make(chan struct{})
	}

	return g.ready
}

// waitConnected blocks until the client is set or ctx is done, and reports whether it is set.
func (g *googleClient) waitConnected(ctx context.Context) bool {
	g.mu.Lock()

	if g.client != nil {
		g.mu.Unlock()

		return true
	}

	ready := g.readyLocked()

	g.mu.Unlock()

	select {
	case <-ready:
		return true
	case <-ctx.Done():
		return false
	}
}

// logWarnf logs at WARN when the logger supports it, as the pubsub Logger interface has no Warnf.
func logWarnf(logger pubsub.Logger, format string, args ...any) {
	if w, ok := logger.(interface{ Warnf(string, ...any) }); ok {
		w.Warnf(format, args...)

		return
	}

	logger.Logf(format, args...)
}

// waitRetry blocks for the retry interval, or until ctx is done.
func waitRetry(ctx context.Context) {
	timer := time.NewTimer(defaultRetryInterval)
	defer timer.Stop()

	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func (g *googleClient) getTopic(ctx context.Context, topic string) (*gcPubSub.Topic, error) {
	c := g.getClient()
	if c == nil {
		return nil, errClientNotConnected
	}

	t := c.Topic(topic)

	// check if topic exists, if not create the topic
	if ok, err := t.Exists(ctx); !ok || err != nil {
		_, errTopicCreate := c.CreateTopic(ctx, topic)
		if errTopicCreate != nil {
			return nil, errTopicCreate
		}
	}

	return t, nil
}

func (g *googleClient) getSubscription(ctx context.Context, topic *gcPubSub.Topic) (*gcPubSub.Subscription, error) {
	c := g.getClient()
	if c == nil {
		return nil, errClientNotConnected
	}

	subscription := c.Subscription(g.SubscriptionName + "-" + topic.ID())

	// check if subscription already exists or not
	ok, err := subscription.Exists(context.Background())
	if err != nil {
		g.logger.Errorf("unable to check the existence of subscription, error: %v", err.Error())

		return nil, err
	}

	// if subscription is not present, create a new
	if !ok {
		subscription, err = c.CreateSubscription(ctx, g.SubscriptionName+"-"+topic.ID(), gcPubSub.SubscriptionConfig{
			Topic: topic,
		})
		if err != nil {
			return nil, err
		}
	}

	g.applyReceiveSettings(subscription)

	return subscription, nil
}

// applyReceiveSettings sets pull flow control, using defaults for zero-valued fields.
func (g *googleClient) applyReceiveSettings(subscription *gcPubSub.Subscription) {
	subscription.ReceiveSettings.MaxOutstandingMessages = orDefault(g.MaxOutstandingMessages, DefaultMaxOutstandingMessages)
	subscription.ReceiveSettings.MaxOutstandingBytes = orDefault(g.MaxOutstandingBytes, DefaultMaxOutstandingBytes)
	subscription.ReceiveSettings.NumGoroutines = orDefault(g.NumGoroutines, DefaultNumGoroutines)
}

func orDefault(val, fallback int) int {
	if val == 0 {
		return fallback
	}

	return val
}

func (g *googleClient) DeleteTopic(ctx context.Context, name string) error {
	c := g.getClient()
	if c == nil {
		return errClientNotConnected
	}

	err := c.Topic(name).Delete(ctx)
	if err != nil && strings.Contains(err.Error(), "Topic not found") {
		return nil
	}

	return err
}

func (g *googleClient) CreateTopic(ctx context.Context, name string) error {
	c := g.getClient()
	if c == nil {
		return errClientNotConnected
	}

	_, err := c.CreateTopic(ctx, name)
	if err != nil && strings.Contains(err.Error(), "Topic already exists") {
		return nil
	}

	return err
}

func (g *googleClient) Close() error {
	if c := g.getClient(); c != nil {
		return c.Close()
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	for _, c := range g.receiveChan {
		close(c)
	}

	return nil
}

// New logs the not-connected state once, and connectClient logs the connect, so failed retries are silent.
func retryConnect(conf Config, logger pubsub.Logger, g *googleClient) {
	for {
		client, err := connectClient(conf, logger, false)
		if err == nil {
			g.setClient(client)

			return
		}

		time.Sleep(defaultRetryInterval)
	}
}
