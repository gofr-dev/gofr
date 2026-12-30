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
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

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

	// topics caches one publisher handle per topic name, so Publish needs no admin RPC and
	// concurrent publishes to a topic share a bundler.
	// closed is set by Close so a later Publish fails fast instead of caching a handle on a closed client.
	topics   map[string]*gcPubSub.Topic
	closed   bool
	topicsMu sync.Mutex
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
	client.topics = make(map[string]*gcPubSub.Topic)

	gClient, err := connect(conf, logger)
	if err != nil {
		go retryConnect(conf, logger, &client)

		return &client
	}

	client.client = gClient

	return &client
}

func connect(conf Config, logger pubsub.Logger) (*gcPubSub.Client, error) {
	client, err := gcPubSub.NewClient(context.Background(), conf.ProjectID)
	if err != nil {
		logger.Errorf("could not create Google PubSub client, error: %v", err)
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultRetryInterval)
	defer cancel()

	it := client.Topics(ctx)

	_, err = it.Next()
	if err != nil {
		if errors.Is(err, iterator.Done) {
			logger.Debugf("no topics found in Google PubSub")
			return client, nil
		}

		logger.Errorf("google pubsub connection validation failed, error: %v", err)

		return nil, err
	}

	logger.Logf("connected to google pubsub client, projectID: %s", client.Project())

	return client, nil
}

func (g *googleClient) Publish(ctx context.Context, topic string, message []byte) error {
	ctx, span, traceAttrs := startPublishSpan(ctx, topic)
	defer span.End()

	g.metrics.IncrementCounter(ctx, "app_pubsub_publish_total_count", "topic", topic)

	if g.client == nil {
		g.logger.Errorf("could not publish to topic '%s', error: %v", topic, errClientNotConnected)

		return errClientNotConnected
	}

	// the SDK queues a message whatever the ctx state, so an already-canceled call must not publish.
	if err := ctx.Err(); err != nil {
		g.logger.Errorf("could not publish to topic '%s', error: %v", topic, err)

		return err
	}

	t, err := g.publisherTopic(topic)
	if err != nil {
		g.logger.Errorf("could not publish to topic '%s', error: %v", topic, err)

		return err
	}

	start := time.Now()
	_, err = publishOnce(ctx, t, message, traceAttrs)

	if status.Code(err) == codes.NotFound {
		// the topic does not exist yet: create it once and publish again
		if errCreate := g.createTopicIfMissing(ctx, topic); errCreate != nil {
			g.logger.Errorf("could not create topic '%s', error: %v", topic, errCreate)

			return errCreate
		}

		start = time.Now()
		_, err = publishOnce(ctx, t, message, traceAttrs)
	}

	end := time.Since(start)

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

	if g.client == nil {
		return nil, nil
	}

	if !g.isConnected() {
		time.Sleep(defaultRetryInterval)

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

func (g *googleClient) getTopic(ctx context.Context, topic string) (*gcPubSub.Topic, error) {
	if g.client == nil {
		return nil, errClientNotConnected
	}

	t := g.client.Topic(topic)

	// check if topic exists, if not create the topic
	ok, err := t.Exists(ctx)
	if err != nil {
		return nil, err
	}

	if !ok {
		if err := g.createTopicIfMissing(ctx, topic); err != nil {
			return nil, err
		}
	}

	return t, nil
}

// publisherTopic returns the cached publisher handle for the topic, creating it on first use.
// Handles are never evicted, so a service with unbounded dynamic topic names grows the cache.
func (g *googleClient) publisherTopic(name string) (*gcPubSub.Topic, error) {
	g.topicsMu.Lock()
	defer g.topicsMu.Unlock()

	if g.closed {
		return nil, errClientNotConnected
	}

	if t, ok := g.topics[name]; ok {
		return t, nil
	}

	if g.topics == nil {
		g.topics = make(map[string]*gcPubSub.Topic)
	}

	t := g.client.Topic(name)
	g.topics[name] = t

	return t, nil
}

// createTopicIfMissing creates the topic; a topic that already exists (for example created by a
// concurrent caller) counts as success.
func (g *googleClient) createTopicIfMissing(ctx context.Context, name string) error {
	_, err := g.client.CreateTopic(ctx, name)
	if err != nil && status.Code(err) != codes.AlreadyExists {
		return err
	}

	return nil
}

func publishOnce(ctx context.Context, t *gcPubSub.Topic, message []byte, attrs map[string]string) (string, error) {
	return t.Publish(ctx, &gcPubSub.Message{
		Data:        message,
		Attributes:  attrs,
		PublishTime: time.Now(),
	}).Get(ctx)
}

func (g *googleClient) getSubscription(ctx context.Context, topic *gcPubSub.Topic) (*gcPubSub.Subscription, error) {
	if g.client == nil {
		return nil, errClientNotConnected
	}

	subscription := g.client.Subscription(g.SubscriptionName + "-" + topic.ID())

	// check if subscription already exists or not
	ok, err := subscription.Exists(context.Background())
	if err != nil {
		g.logger.Errorf("unable to check the existence of subscription, error: %v", err.Error())

		return nil, err
	}

	// if subscription is not present, create a new
	if !ok {
		subscription, err = g.client.CreateSubscription(ctx, g.SubscriptionName+"-"+topic.ID(), gcPubSub.SubscriptionConfig{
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
	if g.client == nil {
		return errClientNotConnected
	}

	err := g.client.Topic(name).Delete(ctx)
	if err != nil && strings.Contains(err.Error(), "Topic not found") {
		return nil
	}

	return err
}

func (g *googleClient) CreateTopic(ctx context.Context, name string) error {
	if g.client == nil {
		return errClientNotConnected
	}

	_, err := g.client.CreateTopic(ctx, name)
	if err != nil && strings.Contains(err.Error(), "Topic already exists") {
		return nil
	}

	return err
}

func (g *googleClient) Close() error {
	g.topicsMu.Lock()

	g.closed = true

	for name, t := range g.topics {
		t.Stop()
		delete(g.topics, name)
	}

	g.topicsMu.Unlock()

	if g.client != nil {
		return g.client.Close()
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	for _, c := range g.receiveChan {
		close(c)
	}

	return nil
}

func retryConnect(conf Config, logger pubsub.Logger, g *googleClient) {
	for {
		client, err := connect(conf, logger)
		if err == nil {
			g.mu.Lock()
			g.client = client
			g.mu.Unlock()

			logger.Logf("connected to google pubsub client, projectID: %s", conf.ProjectID)

			return
		}

		logger.Errorf("could not connect to Google PubSub, error: %v", err)

		time.Sleep(defaultRetryInterval)
	}
}
