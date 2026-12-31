package sqs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"go.opentelemetry.io/otel/trace"
	"gofr.dev/pkg/gofr/datasource/pubsub"
)

var (
	errClientNotConnected = errors.New("sqs client not connected")
	errQueueNotFound      = errors.New("sqs queue not found")
	errEmptyQueueName     = errors.New("queue name cannot be empty")
)

// Config holds the configuration for the SQS client.
type Config struct {
	Region string // Region is the AWS region where the SQS queue is located.Example: "us-east-1", "eu-west-1"

	Endpoint string // Endpoint is the custom endpoint URL for SQS.

	AccessKeyID string // AccessKeyID is the AWS access key ID for authentication.

	SecretAccessKey string // SecretAccessKey is the AWS secret access key for authentication.

	SessionToken string // SessionToken is the AWS session token for temporary credentials.
}

// Internal configuration with sensible defaults managed by the framework.
const (
	defaultMaxMessages       = int32(1)
	defaultWaitTimeSeconds   = int32(20)
	defaultVisibilityTimeout = int32(30)
	defaultRetryDuration     = 5 * time.Second
	defaultQueryTimeout      = 30 * time.Second
	defaultQueryMaxMessages  = int32(10)

	// queryVisibilityTimeout is how long Query hides the messages it reads. It is the smallest value the SDK
	// sends: zero is omitted by the request serializer and would leave the queue default in force.
	queryVisibilityTimeout = int32(1)

	// backendName identifies SQS in health details and query logs.
	backendName = "SQS"
)

// Client represents an SQS client that implements the pubsub.Client interface.
type Client struct {
	conn    sqsClient
	cfg     *Config
	logger  pubsub.Logger
	metrics Metrics
	tracer  trace.Tracer

	// queueURLCache caches queue URLs to avoid repeated GetQueueUrl API calls.
	queueURLCache map[string]string
	cacheMu       sync.RWMutex

	connMu      sync.Mutex
	retryMu     sync.Mutex // Guards retryCancel and retryDone, never held during network I/O.
	retryCancel context.CancelFunc
	retryDone   chan struct{}
	isRetrying  atomic.Bool
}

// New creates a new SQS client with the provided configuration.
// The client is not connected until Connect() is called.
func New(cfg *Config) *Client {
	if cfg == nil {
		cfg = &Config{}
	}

	return &Client{
		cfg:           cfg,
		queueURLCache: make(map[string]string),
	}
}

// UseLogger sets the logger for the SQS client.
func (c *Client) UseLogger(logger any) {
	if l, ok := logger.(pubsub.Logger); ok {
		c.logger = l
	}
}

// UseMetrics sets the metrics for the SQS client.
func (c *Client) UseMetrics(metrics any) {
	if m, ok := metrics.(Metrics); ok {
		c.metrics = m
	}
}

// UseTracer sets the tracer for the SQS client.
func (c *Client) UseTracer(tracer any) {
	if t, ok := tracer.(trace.Tracer); ok {
		c.tracer = t
	}
}

// stopRetry cancels any running retry goroutine and waits for it to exit.
// Callers must NOT hold c.connMu when calling stopRetry.
func (c *Client) stopRetry() {
	c.retryMu.Lock()
	cancel := c.retryCancel
	done := c.retryDone
	c.retryCancel = nil
	c.retryDone = nil
	c.retryMu.Unlock()

	if cancel != nil {
		cancel()
	}

	if done != nil {
		<-done
	}
}

// Connect establishes a connection to AWS SQS.
func (c *Client) Connect() {
	c.stopRetry()

	c.connMu.Lock()
	defer c.connMu.Unlock()

	if c.logger == nil {
		return
	}

	if c.cfg.Region == "" {
		c.logger.Error("SQS region is required")
		return
	}

	c.logger.Debugf("connecting to AWS SQS in region: %s", c.cfg.Region)

	ctx := context.Background()

	awsCfg, err := c.loadAWSConfig(ctx)
	if err != nil {
		c.logger.Errorf("failed to load AWS config: %v", err)
		return
	}

	// Create SQS client with custom endpoint if provided.
	opts := func(o *sqs.Options) {
		if c.cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(c.cfg.Endpoint)
		}
	}

	c.conn = sqs.NewFromConfig(awsCfg, opts)

	// Verify connection by listing queues
	_, err = c.conn.ListQueues(ctx, &sqs.ListQueuesInput{
		MaxResults: aws.Int32(1),
	})
	if err != nil {
		c.logger.Errorf("failed to connect to SQS: %v", err)
		c.conn = nil

		// Only start retry goroutine if not already retrying
		if c.isRetrying.CompareAndSwap(false, true) {
			retryCtx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})

			c.retryMu.Lock()
			c.retryCancel = cancel
			c.retryDone = done
			c.retryMu.Unlock()

			go c.retryConnect(retryCtx, done)
		}

		return
	}

	c.logger.Logf("connected to AWS SQS in region: %s", c.cfg.Region)
}

// loadAWSConfig loads the AWS configuration with credentials.
func (c *Client) loadAWSConfig(ctx context.Context) (aws.Config, error) {
	var opts []func(*config.LoadOptions) error

	opts = append(opts, config.WithRegion(c.cfg.Region))

	// Use static credentials if provided
	if c.cfg.AccessKeyID != "" && c.cfg.SecretAccessKey != "" {
		staticCreds := credentials.NewStaticCredentialsProvider(
			c.cfg.AccessKeyID,
			c.cfg.SecretAccessKey,
			c.cfg.SessionToken,
		)
		opts = append(opts, config.WithCredentialsProvider(staticCreds))
	}

	return config.LoadDefaultConfig(ctx, opts...)
}

// retryConnect attempts to reconnect to SQS on failure until connected or canceled.
func (c *Client) retryConnect(ctx context.Context, done chan struct{}) {
	defer close(done)
	defer c.isRetrying.Store(false)

	timer := time.NewTimer(defaultRetryDuration)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}

		c.logger.Debugf("retrying connection to SQS...")

		c.connectInternal(ctx)

		if ctx.Err() != nil {
			return
		}

		if c.isConnected() {
			c.logger.Logf("successfully reconnected to SQS")
			return
		}

		timer.Reset(defaultRetryDuration)
	}
}

// connectInternal establishes connection without spawning retry goroutine.
func (c *Client) connectInternal(ctx context.Context) {
	c.connMu.Lock()
	defer c.connMu.Unlock()

	if ctx.Err() != nil {
		return
	}

	awsCfg, err := c.loadAWSConfig(ctx)
	if err != nil {
		return
	}

	opts := func(o *sqs.Options) {
		if c.cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(c.cfg.Endpoint)
		}
	}

	conn := sqs.NewFromConfig(awsCfg, opts)

	_, err = conn.ListQueues(ctx, &sqs.ListQueuesInput{
		MaxResults: aws.Int32(1),
	})
	if err != nil || ctx.Err() != nil {
		return
	}

	c.conn = conn
}

// isConnected checks if the client is connected.
func (c *Client) isConnected() bool {
	c.connMu.Lock()
	defer c.connMu.Unlock()

	return c.conn != nil
}

// Publish sends a message to the specified SQS queue.
// The topic parameter is the queue name (not the full URL).
func (c *Client) Publish(ctx context.Context, topic string, message []byte) error {
	if !c.isConnected() {
		return errClientNotConnected
	}

	if topic == "" {
		return errEmptyQueueName
	}

	ctx, span, traceAttrs := startPublishSpan(ctx, topic)
	defer span.End()

	c.metrics.IncrementCounter(ctx, "app_pubsub_publish_total_count", "topic", topic)

	queueURL, err := c.getQueueURL(ctx, topic)
	if err != nil {
		c.logger.Errorf("failed to get queue URL for %s: %v", topic, err)
		return err
	}

	start := time.Now()

	input := &sqs.SendMessageInput{
		QueueUrl:          aws.String(queueURL),
		MessageBody:       aws.String(string(message)),
		MessageAttributes: traceAttrs,
	}

	result, err := c.conn.SendMessage(ctx, input)
	if err != nil {
		c.logger.Errorf("failed to publish message to queue %s: %v", topic, err)
		return err
	}

	c.logger.Debug(&pubsub.Log{
		Mode:          "PUB",
		CorrelationID: span.SpanContext().TraceID().String(),
		MessageValue:  string(message),
		Topic:         topic,
		Host:          c.cfg.Region,
		PubSubBackend: backendName,
		Time:          time.Since(start).Microseconds(),
	})

	c.logger.Debugf("message published to queue %s with ID: %s", topic, *result.MessageId)

	c.metrics.IncrementCounter(ctx, "app_pubsub_publish_success_count", "topic", topic)

	return nil
}

// Subscribe receives a single message from the specified SQS queue.
// The topic parameter is the queue name (not the full URL).
func (c *Client) Subscribe(ctx context.Context, topic string) (*pubsub.Message, error) {
	if !c.isConnected() {
		time.Sleep(defaultRetryDuration)
		return nil, errClientNotConnected
	}

	if topic == "" {
		return nil, errEmptyQueueName
	}

	// Span will be created after fetching message to access attributes for span links
	var span trace.Span

	c.metrics.IncrementCounter(ctx, "app_pubsub_subscribe_total_count", "topic", topic)

	queueURL, err := c.getQueueURL(ctx, topic)
	if err != nil {
		// Don't log for context cancellation or if it's a transient error
		if !isContextCanceled(err) && !isConnectionError(err) {
			c.logger.Errorf("queue %s not found: %v", topic, err)
		}

		return nil, err
	}

	start := time.Now()

	input := &sqs.ReceiveMessageInput{
		QueueUrl:            aws.String(queueURL),
		MaxNumberOfMessages: defaultMaxMessages,
		WaitTimeSeconds:     defaultWaitTimeSeconds,
		VisibilityTimeout:   defaultVisibilityTimeout,
		MessageAttributeNames: []string{
			"All",
		},
		MessageSystemAttributeNames: []types.MessageSystemAttributeName{
			types.MessageSystemAttributeNameAll,
		},
	}

	result, err := c.conn.ReceiveMessage(ctx, input)
	if err != nil {
		// Only log non-transient errors, avoid flooding logs
		if !isContextCanceled(err) && !isConnectionError(err) {
			c.logger.Errorf("failed to receive message from queue %s: %v", topic, err)
		}

		return nil, err
	}

	if len(result.Messages) == 0 {
		return nil, nil // No messages available
	}

	sqsMsg := result.Messages[0]
	duration := time.Since(start)

	// Create span with links to producer span from message attributes
	ctx, span = startSubscribeSpan(ctx, topic, sqsMsg.MessageAttributes)
	defer span.End()

	// Create pubsub message
	msg := pubsub.NewMessage(ctx)
	msg.Topic = topic
	msg.Value = []byte(*sqsMsg.Body)
	msg.MetaData = sqsMsg.MessageAttributes
	msg.Committer = newMessage(
		*sqsMsg.ReceiptHandle,
		queueURL,
		c.conn,
		c.logger,
	)

	c.logger.Debug(&pubsub.Log{
		Mode:          "SUB",
		CorrelationID: span.SpanContext().TraceID().String(),
		MessageValue:  string(msg.Value),
		Topic:         topic,
		Host:          c.cfg.Region,
		PubSubBackend: backendName,
		Time:          duration.Microseconds(),
	})

	c.metrics.IncrementCounter(ctx, "app_pubsub_subscribe_success_count", "topic", topic)

	return msg, nil
}

// CreateTopic creates a new SQS queue with the specified name.
// In SQS terminology, this creates a queue, not a topic.
func (c *Client) CreateTopic(ctx context.Context, name string) error {
	if !c.isConnected() {
		return errClientNotConnected
	}

	if name == "" {
		return errEmptyQueueName
	}

	c.logger.Debugf("creating SQS queue: %s", name)

	_, err := c.conn.CreateQueue(ctx, &sqs.CreateQueueInput{
		QueueName: aws.String(name),
	})
	if err != nil {
		c.logger.Errorf("failed to create queue %s: %v", name, err)
		return err
	}

	c.logger.Logf("SQS queue created: %s", name)

	return nil
}

// DeleteTopic deletes an SQS queue with the specified name.
func (c *Client) DeleteTopic(ctx context.Context, name string) error {
	if !c.isConnected() {
		return errClientNotConnected
	}

	if name == "" {
		return errEmptyQueueName
	}

	queueURL, err := c.getQueueURL(ctx, name)
	if err != nil {
		return err
	}

	c.logger.Debugf("deleting SQS queue: %s", name)

	_, err = c.conn.DeleteQueue(ctx, &sqs.DeleteQueueInput{
		QueueUrl: aws.String(queueURL),
	})
	if err != nil {
		c.logger.Errorf("failed to delete queue %s: %v", name, err)
		return err
	}

	// Remove from cache
	c.cacheMu.Lock()
	delete(c.queueURLCache, name)
	c.cacheMu.Unlock()

	c.logger.Logf("SQS queue deleted: %s", name)

	return nil
}

// Query retrieves multiple messages from an SQS queue without deleting them.
// The messages are hidden from subscribers for about one second, and each message it returns counts as one receive
// toward the queue's redrive maxReceiveCount, so it is not a free peek.
// Args: [0] = limit (int32, max 10).
func (c *Client) Query(ctx context.Context, query string, args ...any) ([]byte, error) {
	if !c.isConnected() {
		return nil, errClientNotConnected
	}

	if query == "" {
		return nil, errEmptyQueueName
	}

	queueURL, err := c.getQueueURL(ctx, query)
	if err != nil {
		return nil, err
	}

	limit := parseQueryArgs(args...)

	// Use provided context or add default timeout
	readCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc

		readCtx, cancel = context.WithTimeout(ctx, defaultQueryTimeout)
		defer cancel()
	}

	result, err := c.conn.ReceiveMessage(readCtx, &sqs.ReceiveMessageInput{
		QueueUrl:            aws.String(queueURL),
		MaxNumberOfMessages: limit,
		WaitTimeSeconds:     defaultWaitTimeSeconds,
		VisibilityTimeout:   queryVisibilityTimeout,
	})
	if err != nil {
		return nil, err
	}

	if len(result.Messages) == 0 {
		return nil, nil
	}

	// Combine all message bodies
	messages := make([]string, 0, len(result.Messages))
	for _, msg := range result.Messages {
		messages = append(messages, *msg.Body)
	}

	return []byte("[" + strings.Join(messages, ",") + "]"), nil
}

// Close closes the SQS client connection.
// SQS client doesn't require explicit closing, but we implement this for interface compliance.
func (c *Client) Close() error {
	c.stopRetry()

	c.connMu.Lock()
	defer c.connMu.Unlock()

	c.logger.Debug("closing SQS client")
	c.conn = nil

	return nil
}

// getQueueURL retrieves the queue URL for a given queue name.
// It caches the result to avoid repeated API calls.
func (c *Client) getQueueURL(ctx context.Context, queueName string) (string, error) {
	// Check cache first
	c.cacheMu.RLock()

	if url, ok := c.queueURLCache[queueName]; ok {
		c.cacheMu.RUnlock()

		return url, nil
	}

	c.cacheMu.RUnlock()

	// Get queue URL from SQS
	result, err := c.conn.GetQueueUrl(ctx, &sqs.GetQueueUrlInput{
		QueueName: aws.String(queueName),
	})
	if err != nil {
		return "", errQueueNotFound
	}

	// Cache the result
	c.cacheMu.Lock()
	c.queueURLCache[queueName] = *result.QueueUrl
	c.cacheMu.Unlock()

	return *result.QueueUrl, nil
}

// parseQueryArgs parses the query arguments for Query method.
func parseQueryArgs(args ...any) int32 {
	if len(args) > 0 {
		if l, ok := args[0].(int32); ok && l > 0 && l <= 10 {
			return l
		}
	}

	return defaultQueryMaxMessages
}

// isContextCanceled checks if the error is due to context cancellation.
// This is used to suppress error logs during graceful shutdown.
func isContextCanceled(err error) bool {
	if err == nil {
		return false
	}

	// Check for standard context errors
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}

	// Check error message for "canceled" (AWS SDK wraps context errors)
	errMsg := err.Error()

	return strings.Contains(errMsg, "context canceled") ||
		strings.Contains(errMsg, "context deadline exceeded") ||
		strings.Contains(errMsg, "canceled")
}

// isConnectionError checks if the error is a connection-related error.
// These errors are transient and don't need to be logged as errors during normal retry flow.
func isConnectionError(err error) bool {
	if err == nil {
		return false
	}

	errMsg := err.Error()

	return strings.Contains(errMsg, "connection refused") ||
		strings.Contains(errMsg, "no such host") ||
		strings.Contains(errMsg, "network is unreachable") ||
		strings.Contains(errMsg, "exceeded maximum number of attempts")
}
