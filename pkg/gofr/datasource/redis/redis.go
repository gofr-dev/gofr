package redis

import (
	"context"
	"crypto/tls"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	otel "github.com/redis/go-redis/extra/redisotel/v9"
	"github.com/redis/go-redis/v9"
	otelglobal "go.opentelemetry.io/otel"
	oteltrace "go.opentelemetry.io/otel/trace"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/datasource"
	"gofr.dev/pkg/gofr/datasource/pubsub"
)

const (
	redisPingTimeout = 5 * time.Second

	// PubSub constants.
	defaultRetryTimeout       = 10 * time.Second
	subscribeRetryInterval    = 100 * time.Millisecond // Shorter interval for connection checks in Subscribe
	unsubscribeOpTimeout      = 2 * time.Second
	goroutineWaitTimeout      = 5 * time.Second
	defaultStreamClaimMinIdle = 30 * time.Second
	defaultStreamClaimStartID = "0-0"
)

var (
	// PubSub errors.
	errClientNotConnected             = errors.New("redis client not connected")
	errEmptyTopicName                 = errors.New("topic name cannot be empty")
	errPubSubConnectionFailed         = errors.New("failed to create PubSub connection for query")
	errPubSubChannelFailed            = errors.New("failed to get channel from PubSub for query")
	errConsumerGroupNotProvided       = errors.New("consumer group must be provided for streams mode")
	errPubSubConnectionFailedForTopic = errors.New("failed to create PubSub connection for topic")
	errPubSubChannelFailedForTopic    = errors.New("failed to get channel from PubSub for topic")
	errConsumerGroupNotConfigured     = errors.New("consumer group not configured for stream")
	errFailedToEnsureConsumerGroup    = errors.New("failed to ensure consumer group for stream")
)

type Config struct {
	HostName string
	Username string
	Password string
	Port     int
	DB       int
	Options  *redis.Options
	TLS      *tls.Config

	// PubSub configuration
	PubSubMode          string // "pubsub" or "streams"
	PubSubStreamsConfig *StreamsConfig
	PubSubBufferSize    int           // Message buffer size for channels (default: 100)
	PubSubQueryTimeout  time.Duration // Default query timeout (default: 5s)
	PubSubQueryLimit    int           // Default query message limit (default: 10)

	// hideArgs masks command arguments in the debug query log and drops
	// db.statement from trace spans (REDIS_REDACT_ARGS=true).
	hideArgs bool
}

// StreamsConfig holds configuration for Redis Streams.
type StreamsConfig struct {
	// ConsumerGroup is the name of the consumer group (required for Streams)
	ConsumerGroup string

	// ConsumerName is the name of the consumer (optional, auto-generated if empty)
	ConsumerName string

	// MaxLen is the maximum length of the stream (optional)
	// If > 0, the stream will be trimmed to this length on publish
	MaxLen int64

	// Block is the blocking duration for XREADGROUP (optional)
	// If > 0, calls will block for this duration waiting for new messages
	Block time.Duration

	// PELRatio is the ratio of PEL (pending) messages to read (0.0-1.0)
	// Default: 0.7 (70% PEL, 30% new messages)
	// 0.0 = only new messages, 1.0 = only PEL messages
	PELRatio float64

	// ClaimMinIdle is the minimum idle duration before another consumer claims
	// unacknowledged pending entries via XAUTOCLAIM (default: 30s).
	ClaimMinIdle time.Duration
}

type Redis struct {
	*redis.Client
	logger     datasource.Logger
	config     *Config
	stopSignal chan struct{}
	closeOnce  sync.Once
}

// PubSub handles Redis PubSub operations.
type PubSub struct {
	// Reference to Redis client connection
	client *redis.Client

	// Configuration, logger, and metrics
	config  *Config
	logger  datasource.Logger
	metrics Metrics

	// Tracer for OpenTelemetry distributed tracing
	tracer oteltrace.Tracer

	// Subscription management
	receiveChan     map[string]chan *pubsub.Message
	subStarted      map[string]struct{}
	subCancel       map[string]context.CancelFunc
	subPubSub       map[string]*redis.PubSub // Track active PubSub connections for unsubscribe
	subWg           map[string]*sync.WaitGroup
	chanClosed      map[string]bool
	closeOnce       map[string]*sync.Once // Ensure channels are closed only once
	streamConsumers map[string]*streamConsumer
	pendingRead     map[string]bool                // Track if pending messages have been read for streams
	nackedIDs       map[string][]string            // Explicitly nacked stream entry IDs awaiting targeted redelivery
	inFlightIDs     map[string]map[string]struct{} // Stream entry IDs dispatched to receiveChan and awaiting Commit/Nack
	claimCursor     map[string]string              // Cursor for XAUTOCLAIM idle pending entries per topic
	consumerSeq     atomic.Uint64
	mu              sync.RWMutex
	ctx             context.Context
	cancel          context.CancelFunc
}

// streamConsumer represents a consumer in a Redis Stream consumer group.
type streamConsumer struct {
	stream   string
	group    string
	consumer string
	cancel   context.CancelFunc
}

// NewClient returns a [Redis] client if connection is successful based on [Config].
// Supports both plain and TLS connections. TLS is configured via REDIS_TLS_ENABLED and related environment variables.
// In case of error, it returns an error as second parameter.
func NewClient(c config.Config, logger datasource.Logger, metrics Metrics) *Redis {
	redisConfig := getRedisConfig(c, logger)

	// if Hostname is not provided, we won't try to connect to Redis
	if redisConfig.HostName == "" {
		return nil
	}

	rc := redis.NewClient(redisConfig.Options)
	rc.AddHook(&redisHook{config: redisConfig, logger: logger, metrics: metrics})

	// No caller context exists at construction time; the ping is bounded by redisPingTimeout.
	ctx, cancel := context.WithTimeout(context.Background(), redisPingTimeout)
	defer cancel()

	stopSignal := make(chan struct{})

	if err := rc.Ping(ctx).Err(); err == nil {
		if err = otel.InstrumentTracing(rc, tracingOptions(redisConfig)...); err != nil {
			logger.Errorf("could not add tracing instrumentation, error: %s", err)
		}

		logger.Infof("connected to redis at %s on database %d", redisConfig.addr(), redisConfig.DB)
	} else {
		logger.Errorf("could not connect to redis at '%s' on database %d, error: %s", redisConfig.addr(), redisConfig.DB, err)

		go retryConnect(rc, redisConfig, logger, defaultRetryTimeout, stopSignal)
	}

	r := &Redis{
		Client:     rc,
		config:     redisConfig,
		logger:     logger,
		stopSignal: stopSignal,
	}

	if pm, ok := metrics.(poolMetrics); ok {
		go pushPoolMetrics(rc, pm, redisConfig.HostName, poolMetricsInterval, stopSignal)
	}

	return r
}

// tracingOptions returns the redisotel options derived from the config. With
// hideArgs set, spans omit db.statement, which would otherwise carry the full
// command including keys and values.
func tracingOptions(cfg *Config) []otel.TracingOption {
	if cfg.hideArgs {
		return []otel.TracingOption{otel.WithDBStatement(false)}
	}

	return nil
}

// retryConnect pings Redis every interval until it answers, then adds tracing instrumentation.
func retryConnect(client *redis.Client, redisConfig *Config, logger datasource.Logger, interval time.Duration,
	stopSignal <-chan struct{}) {
	for {
		select {
		case <-stopSignal:
			return
		case <-time.After(interval):
		}

		ctx, cancel := context.WithTimeout(context.Background(), redisPingTimeout)
		err := client.Ping(ctx).Err()

		cancel()

		if err == nil {
			if err = otel.InstrumentTracing(client, tracingOptions(redisConfig)...); err != nil {
				logger.Errorf("could not add tracing instrumentation, error: %s", err)
			}

			logger.Info("connected to redis successfully")

			return
		}

		logger.Errorf("could not connect to redis at '%s' on database %d, error: %s", redisConfig.addr(), redisConfig.DB, err)
	}
}

// Close shuts down the Redis client, ensuring the current dataset is saved before exiting.
func (r *Redis) Close() error {
	r.closeOnce.Do(func() {
		close(r.stopSignal)
	})

	if r.Client != nil {
		return r.Client.Close()
	}

	return nil
}

// NewPubSub creates a new PubSub client that implements pubsub.Client interface.
// This allows Redis PubSub to be initialized directly without type assertion,
// aligning with the pattern used by Kafka, MQTT, and Google PubSub implementations.
func NewPubSub(conf config.Config, logger datasource.Logger, metrics Metrics) pubsub.Client {
	redisConfig := getRedisConfig(conf, logger)

	// if Hostname is not provided, we won't try to connect to Redis
	if redisConfig.HostName == "" {
		return nil
	}

	// Allow PubSub to use a different Redis logical DB than the primary Redis datasource.
	// This prevents keyspace collisions (e.g., HASH vs STREAM on `gofr_migrations`) when Redis is used for both
	// migrations and PubSub (streams mode).
	//
	// If not set or invalid, we default to database 15 (highest default Redis database)
	// to avoid collisions with the main Redis database (typically 0).
	setPubSubDB(conf, redisConfig)

	rc := redis.NewClient(redisConfig.Options)
	rc.AddHook(&redisHook{config: redisConfig, logger: logger, metrics: metrics})

	ps := newPubSub(rc, redisConfig, logger, metrics)

	// Tie the initial ping to the PubSub lifecycle, like the retry loop below.
	ctx, cancel := context.WithTimeout(ps.ctx, redisPingTimeout)
	defer cancel()

	if err := rc.Ping(ctx).Err(); err == nil {
		if err = otel.InstrumentTracing(rc, tracingOptions(redisConfig)...); err != nil {
			logger.Errorf("could not add tracing instrumentation, error: %s", err)
		}

		logger.Infof("connected to redis at %s on database %d", redisConfig.addr(), redisConfig.DB)
	} else {
		logger.Errorf("could not connect to redis at '%s' on database %d, error: %s", redisConfig.addr(), redisConfig.DB, err)

		go retryConnect(rc, redisConfig, logger, defaultRetryTimeout, ps.ctx.Done())
	}

	return ps
}

// setPubSubDB sets the PubSub database number from config or defaults to 15.
func setPubSubDB(conf config.Config, redisConfig *Config) {
	dbStr := conf.GetOrDefault("REDIS_PUBSUB_DB", strconv.Itoa(defaultPubSubDB))

	db, err := strconv.Atoi(dbStr)
	if err != nil || db < 0 {
		// Invalid value, use default
		redisConfig.DB = defaultPubSubDB
		if redisConfig.Options != nil {
			redisConfig.Options.DB = defaultPubSubDB
		}

		return
	}

	// Valid value, use it
	redisConfig.DB = db
	if redisConfig.Options != nil {
		redisConfig.Options.DB = db
	}
}

// newPubSub creates a new PubSub instance.
func newPubSub(client *redis.Client, redisCfg *Config, logger datasource.Logger, metrics Metrics) *PubSub {
	ps := &PubSub{
		client:          client,
		config:          redisCfg,
		logger:          logger,
		metrics:         metrics,
		tracer:          otelglobal.GetTracerProvider().Tracer("gofr"),
		receiveChan:     make(map[string]chan *pubsub.Message),
		subStarted:      make(map[string]struct{}),
		subCancel:       make(map[string]context.CancelFunc),
		subPubSub:       make(map[string]*redis.PubSub),
		subWg:           make(map[string]*sync.WaitGroup),
		chanClosed:      make(map[string]bool),
		closeOnce:       make(map[string]*sync.Once),
		streamConsumers: make(map[string]*streamConsumer),
		pendingRead:     make(map[string]bool),
		nackedIDs:       make(map[string][]string),
		inFlightIDs:     make(map[string]map[string]struct{}),
		claimCursor:     make(map[string]string),
	}

	ps.ctx, ps.cancel = context.WithCancel(context.Background())
	go ps.monitorConnection(ps.ctx)

	return ps
}

// TODO - if we make Redis an interface and expose from container we can avoid c.Redis(c, command) using methods on c and still pass c.
// type Redis interface {
//	Get(string) (string, error)
// }
