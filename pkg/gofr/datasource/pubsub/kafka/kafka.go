// Package kafka provides a client for interacting with Apache Kafka message queues.This package facilitates interaction
// with Apache Kafka, allowing publishing and subscribing to topics, managing consumer groups, and handling messages.
package kafka

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel/trace"

	"gofr.dev/pkg/gofr/datasource/pubsub"
	"gofr.dev/pkg/gofr/datasource/pubsub/internal/keyfields"
)

const (
	DefaultBatchSize    = 100
	DefaultBatchBytes   = 1048576
	DefaultBatchTimeout = 1000
	defaultMaxBytes     = 10e6 // 10MB
	defaultMinBytes     = 10e3
	defaultRetryTimeout = 10 * time.Second
	defaultReadTimeout  = 30 * time.Second
	// reconnectErrLogInterval throttles error-level logs emitted when
	// ensureConnected repeatedly fails to re-dial the broker. Repeated
	// failures within this window are logged at debug level instead, so a
	// long unreachable cluster does not spam stderr at request rate.
	reconnectErrLogInterval = 60 * time.Second
	protocolPlainText       = "PLAINTEXT"
	protocolSASL            = "SASL_PLAINTEXT"
	protocolSSL             = "SSL"
	protocolSASLSSL         = "SASL_SSL"
	messageMultipleBrokers  = "MULTIPLE_BROKERS"
	brokerStatusUp          = "UP"
	kafkaBackend            = "KAFKA"
	healthKeyBroker         = "broker"
	healthKeyError          = "error"
)

var errEmptyTopicName = errors.New("topic name cannot be empty")

type Config struct {
	KeyFields        string
	Brokers          []string
	Partition        int
	ConsumerGroupID  string
	OffSet           int
	BatchSize        int
	BatchBytes       int
	BatchTimeout     int
	RetryTimeout     time.Duration
	SASLMechanism    string
	SASLUser         string
	SASLPassword     string
	SecurityProtocol string
	TLS              TLSConfig
}

type kafkaClient struct {
	dialer *kafka.Dialer
	conn   *multiConn

	writer Writer
	reader map[string]Reader

	// mu guards the reader map. A value, not a pointer, so the zero
	// kafkaClient is usable: Health and Close take it, and a nil pointer
	// here panicked on any client built without New.
	mu sync.RWMutex
	// connMu guards conn/dialer pointer swaps performed by reconnectAdmin.
	// Read-lock holders use the admin connection concurrently; the
	// write-lock holder swaps the pointer and closes the old multiConn.
	// It is intentionally separate from mu so a stuck network probe inside
	// ensureConnected cannot starve subscribers that hold mu for the
	// reader map.
	connMu sync.RWMutex
	// reconnectErrLogAt is the earliest time at which the next reconnect
	// failure may be logged at error level. Updated under connMu write lock
	// in ensureConnected to throttle log spam when the cluster is
	// unreachable for a sustained period.
	reconnectErrLogAt time.Time

	logger    pubsub.Logger
	config    Config
	keyFields keyfields.Fields
	metrics   Metrics

	// closed is shut by Close to stop the retryConnect goroutine New starts
	// when the first connect attempt fails. Without it that goroutine runs
	// for the life of the process on a context nobody can cancel, retrying
	// every defaultRetryTimeout long after the client was closed.
	closed    chan struct{}
	closeOnce sync.Once
}

func New(conf *Config, logger pubsub.Logger, metrics Metrics) *kafkaClient { //nolint:revive // New allows
	// returning unexported types as intended.
	err := validateConfigs(conf)
	if err != nil {
		logger.Errorf("could not initialize kafka, error: %v", err)

		return nil
	}

	if len(conf.Brokers) == 1 {
		logger.Debugf("connecting to Kafka broker: '%s'", conf.Brokers[0])
	} else {
		logger.Debugf("connecting to Kafka brokers: %v", conf.Brokers)
	}

	client := &kafkaClient{
		logger:    logger,
		config:    *conf,
		keyFields: keyfields.Parse(conf.KeyFields),
		metrics:   metrics,
		closed:    make(chan struct{}),
	}

	ctx := context.Background()

	err = client.initialize(ctx)
	if err != nil {
		logger.Errorf("failed to connect to kafka at %v, error: %v", conf.Brokers, err)

		go client.retryConnect(ctx)

		return client
	}

	return client
}

func (k *kafkaClient) Publish(ctx context.Context, topic string, message []byte) error {
	ctx, span, headers := startPublishSpan(ctx, topic)
	defer span.End()

	k.metrics.IncrementCounter(ctx, "app_pubsub_publish_total_count", "topic", topic)

	writer := k.snapshotWriter()
	if writer == nil || topic == "" {
		return errPublisherNotConfigured
	}

	start := time.Now()
	err := writer.WriteMessages(ctx,
		kafka.Message{
			Topic:   topic,
			Key:     k.keyFields.Key(topic, message, k.logger),
			Value:   message,
			Headers: headers,
			Time:    time.Now(),
		},
	)
	end := time.Since(start)

	if err != nil {
		k.logger.Errorf("failed to publish message to kafka broker, error: %v", err)
		return err
	}

	var hostName string

	if len(k.config.Brokers) > 1 {
		hostName = messageMultipleBrokers
	} else {
		hostName = k.config.Brokers[0]
	}

	k.logger.Debug(&pubsub.Log{
		Mode:          "PUB",
		CorrelationID: span.SpanContext().TraceID().String(),
		MessageValue:  string(message),
		Topic:         topic,
		Host:          hostName,
		PubSubBackend: kafkaBackend,
		Time:          end.Microseconds(),
	})

	k.metrics.IncrementCounter(ctx, "app_pubsub_publish_success_count", "topic", topic)

	return nil
}

func (k *kafkaClient) Query(ctx context.Context, query string, args ...any) ([]byte, error) {
	// Validate input before touching the network — no point re-dialing the
	// broker for an obviously bad call.
	if query == "" {
		return nil, errEmptyTopicName
	}

	if !k.ensureConnected(ctx) {
		return nil, errClientNotConnected
	}

	offset, limit := k.parseQueryArgs(args...)

	reader, err := k.createReader(query, offset)
	if err != nil {
		return nil, err
	}
	defer reader.Close()

	readCtx, cancel := k.getReadContext(ctx)
	defer cancel()

	return k.readMessages(readCtx, reader, limit)
}

// readerFor returns the reader for the topic, building it if missing. The reader map
// is locked so only one subscriber builds a reader at a time.
func (k *kafkaClient) readerFor(topic string) (Reader, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	if k.reader == nil {
		k.reader = make(map[string]Reader)
	}

	if k.reader[topic] == nil {
		// Checked here and not in New, so an app that only publishes logs nothing about a setting it
		// never uses. The offset is replaced under mu, so the error is logged once per client.
		normalizeStartOffset(&k.config, k.logger)

		r, err := k.newReaderSafe(topic)
		if err != nil {
			return nil, err
		}

		k.reader[topic] = r
	}

	return k.reader[topic], nil
}

// newReaderSafe builds a reader and turns a kafka-go config panic into an error, so a bad
// config cannot crash the subscriber goroutine or leave the reader map locked.
func (k *kafkaClient) newReaderSafe(topic string) (r Reader, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			r = nil
			err = fmt.Errorf("%w: %v", errInvalidReaderConfig, rec)
		}
	}()

	return k.getNewReader(topic), nil
}

func (k *kafkaClient) Subscribe(ctx context.Context, topic string) (*pubsub.Message, error) {
	if !k.ensureConnected(ctx) {
		time.Sleep(defaultRetryTimeout)

		return nil, errClientNotConnected
	}

	if k.config.ConsumerGroupID == "" {
		k.logger.Error("cannot subscribe as consumer_id is not provided in configs")

		return &pubsub.Message{}, ErrConsumerGroupNotProvided
	}

	// Span will be created after fetching message to access headers
	var span trace.Span

	k.metrics.IncrementCounter(ctx, "app_pubsub_subscribe_total_count", "topic", topic, "consumer_group", k.config.ConsumerGroupID)

	reader, err := k.readerFor(topic)
	if err != nil {
		k.logger.Errorf("failed to create kafka reader for topic %s: %v", topic, err)

		return nil, err
	}

	start := time.Now()

	msg, err := reader.FetchMessage(ctx)
	if err != nil {
		k.logger.Errorf("failed to read message from kafka topic %s: %v", topic, err)

		return nil, err
	}

	// Create span with links to producer span from message headers
	ctx, span = startSubscribeSpan(ctx, topic, msg.Headers)
	defer span.End()

	m := pubsub.NewMessage(ctx)
	m.Value = msg.Value
	m.Topic = topic
	m.Committer = newKafkaMessage(&msg, reader, k.logger)

	end := time.Since(start)

	var hostName string

	if len(k.config.Brokers) > 1 {
		hostName = "multiple brokers"
	} else {
		hostName = k.config.Brokers[0]
	}

	k.logger.Debug(&pubsub.Log{
		Mode:          "SUB",
		CorrelationID: span.SpanContext().TraceID().String(),
		MessageValue:  string(msg.Value),
		Topic:         topic,
		Host:          hostName,
		PubSubBackend: kafkaBackend,
		Time:          end.Microseconds(),
	})

	k.metrics.IncrementCounter(ctx, "app_pubsub_subscribe_success_count", "topic", topic, "consumer_group", k.config.ConsumerGroupID)

	return m, err
}

func (k *kafkaClient) Close() (err error) {
	// Stop the retryConnect goroutine first, so it cannot dial or swap the
	// conn out from under the teardown below.
	k.closeOnce.Do(func() {
		if k.closed != nil {
			close(k.closed)
		}
	})

	for _, r := range k.snapshotReaders() {
		err = errors.Join(err, r.Close())
	}

	k.connMu.Lock()

	if k.writer != nil {
		err = errors.Join(err, k.writer.Close())
		k.writer = nil
	}

	if k.conn != nil {
		err = errors.Join(err, k.conn.Close())
		k.conn = nil
	}

	k.connMu.Unlock()

	return err
}

// snapshotWriter reads k.writer under connMu, which initialize takes when it
// publishes one. Callers use the returned value rather than k.writer so a
// retryConnect swapping the pointer cannot race the read, and so no network
// call is made while holding the lock.
func (k *kafkaClient) snapshotWriter() Writer {
	k.connMu.RLock()
	defer k.connMu.RUnlock()

	return k.writer
}

// snapshotReaders copies the reader map under RLock so callers can work on the
// readers without holding it. Nothing that calls this may already hold connMu:
// Subscribe takes k.mu and then connMu inside getNewReader, so acquiring them
// the other way round is a lock-order inversion.
func (k *kafkaClient) snapshotReaders() []Reader {
	k.mu.RLock()
	defer k.mu.RUnlock()

	readers := make([]Reader, 0, len(k.reader))
	for _, r := range k.reader {
		readers = append(readers, r)
	}

	return readers
}
