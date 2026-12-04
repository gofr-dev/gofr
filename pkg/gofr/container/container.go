/*
Package container provides a centralized structure to manage common application-level concerns such as
logging, connection pools, and service management. This package is designed to facilitate the sharing and
management of these concerns across different parts of an application.

Supported data sources:
  - Databases (Cassandra, ClickHouse, MongoDB, DGraph, MySQL, PostgreSQL, SQLite)
  - Key-value storages (Redis, BadgerDB)
  - Pub/Sub systems (Azure Event Hub, Google as backend, Kafka, MQTT)
  - Search engines (Solr)
  - File systems (FTP, SFTP, S3, GCS, Azure File Storage)
*/
package container

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql" // This is required to be blank import
	goredis "github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel"

	"gofr.dev/pkg/gofr/ai"
	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/datasource"
	"gofr.dev/pkg/gofr/datasource/file"
	"gofr.dev/pkg/gofr/datasource/pubsub"
	"gofr.dev/pkg/gofr/datasource/redis"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/logging/remotelogger"
	"gofr.dev/pkg/gofr/metrics"
	"gofr.dev/pkg/gofr/metrics/exporters"
	"gofr.dev/pkg/gofr/service"
	"gofr.dev/pkg/gofr/version"
	"gofr.dev/pkg/gofr/websocket"
)

const (
	redisPubSubModeStreams = "streams"
	redisPubSubModePubSub  = "pubsub"

	pubSubBackendKafka  = "KAFKA"
	pubSubBackendGoogle = "GOOGLE"
	pubSubBackendMQTT   = "MQTT"
	pubSubBackendRedis  = "REDIS"
)

// Container is a collection of all common application level concerns. Things like Logger, Connection Pool for Redis
// etc. which is shared across is placed here.
type Container struct {
	logging.Logger

	appName    string
	appVersion string

	Services        map[string]service.HTTP
	metricsManager  metrics.Manager
	shutdownMetrics exporters.ShutdownFunc
	PubSub          pubsub.Client

	WSManager *websocket.Manager

	Redis Redis
	SQL   DB

	Cassandra     CassandraWithContext
	Clickhouse    Clickhouse
	Mongo         Mongo
	Solr          Solr
	DGraph        Dgraph
	OpenTSDB      OpenTSDB
	ScyllaDB      ScyllaDB
	SurrealDB     SurrealDB
	ArangoDB      ArangoDB
	Elasticsearch Elasticsearch
	Oracle        OracleDB
	Couchbase     Couchbase
	InfluxDB      InfluxDB

	KVStore KVStore

	File file.FileSystem

	llms      map[string]ai.LLM   // instrumented models by name ("" = default); a mock sets the default directly
	llmModels map[string]ai.Model // raw providers by name, for uninstrumented health probes
	tools     ai.Tools            // set by app.EnableMCP so ctx.LLM().Tools() exposes the service's own handlers
	// usageObserver is set by app.UseLLMUsageObserver and read on each call, so it covers every model.
	usageObserver ai.UsageObserver

	// health carries the health endpoint's TTL cache, its singleflight and its timeout. It is a
	// pointer because Container is copied by value by injectContainer; see healthProbe.
	health *healthProbe
}

func NewContainer(conf config.Config) *Container {
	if conf == nil {
		return &Container{}
	}

	c := &Container{
		appName:    conf.GetOrDefault("APP_NAME", "gofr-app"),
		appVersion: conf.GetOrDefault("APP_VERSION", "dev"),
	}

	c.Create(conf)

	return c
}

func (c *Container) Create(conf config.Config) {
	if c.appName == "" {
		c.appName = conf.GetOrDefault("APP_NAME", "gofr-app")
	}

	if c.appVersion == "" {
		c.appVersion = conf.GetOrDefault("APP_VERSION", "dev")
	}

	if c.Logger == nil {
		levelFetchConfig, err := strconv.Atoi(conf.GetOrDefault("REMOTE_LOG_FETCH_INTERVAL", "15"))
		if err != nil {
			levelFetchConfig = 15
		}

		c.Logger = remotelogger.New(logging.GetLevelFromString(conf.Get("LOG_LEVEL")), conf.Get("REMOTE_LOG_URL"),
			time.Duration(levelFetchConfig)*time.Second)

		if err != nil {
			c.Logger.Error("invalid value for REMOTE_LOG_FETCH_INTERVAL. setting default of 15 sec.")
		}
	}

	c.Logger.Debug("Container is being created")

	metricsCfg := metricsExporterConfig(conf, c.GetAppName(), c.GetAppVersion(), c.Logger)
	shutdown, meter := exporters.Build(context.Background(), &metricsCfg, c.Logger)
	c.shutdownMetrics = shutdown
	c.metricsManager = metrics.NewMetricsManager(meter, c.Logger)

	exporters.SendFrameworkStartupTelemetry(c.GetAppName(), c.GetAppVersion())

	// Register framework metrics
	c.registerFrameworkMetrics()

	// Populating an instance of app_info with the app details, the value is set as 1 to depict the no. of instances
	c.Metrics().SetGauge("app_info", 1,
		"app_name", c.GetAppName(), "app_version", c.GetAppVersion(), "framework_version", version.Framework)

	// Assign only a non-nil *redis.Redis: storing a nil pointer in the Redis interface makes c.Redis == nil false.
	if rc := redis.NewClient(conf, c.Logger, c.metricsManager); rc != nil {
		c.Redis = rc
	}

	c.createSQL(conf)

	c.createPubSub(conf)

	c.File = file.NewLocalFileSystem(c.Logger)

	c.WSManager = websocket.New()

	c.health = newHealthProbe(c.healthDuration(conf, healthCacheTTLKey), c.healthDuration(conf, healthCheckTimeoutKey))
}

func (c *Container) createPubSub(conf config.Config) {
	switch strings.ToUpper(conf.Get("PUBSUB_BACKEND")) {
	case pubSubBackendKafka:
		c.createKafkaPubSub(conf)
	case pubSubBackendGoogle:
		c.createGooglePubSub(conf)
	case pubSubBackendMQTT:
		c.PubSub = c.createMqttPubSub(conf)
	case pubSubBackendRedis:
		c.createRedisPubSub(conf)
	}
}

// ShutdownMetrics flushes pending metrics and shuts down the metrics provider.
// It is safe to call when no provider was configured, and idempotent (see
// exporters.Build for the flush/idempotency guarantees). Push exporters (e.g.
// OTLP) rely on this to emit their final window before the process exits.
func (c *Container) ShutdownMetrics(ctx context.Context) error {
	if c.shutdownMetrics == nil {
		return nil
	}

	return c.shutdownMetrics(ctx)
}

func (c *Container) Close() error {
	var err error

	if !isNil(c.SQL) {
		err = errors.Join(err, c.SQL.Close())
	}

	if !isNil(c.Redis) {
		err = errors.Join(err, c.Redis.Close())
	}

	if !isNil(c.PubSub) {
		err = errors.Join(err, c.PubSub.Close())
	}

	for _, conn := range c.WSManager.ListConnections() {
		c.WSManager.CloseConnection(conn)
	}

	return err
}

// GetHTTPService returns registered HTTP services.
// HTTP services are registered from AddHTTPService method of GoFr object.
func (c *Container) GetHTTPService(serviceName string) service.HTTP {
	return c.Services[serviceName]
}

func (c *Container) Metrics() metrics.Manager {
	return c.metricsManager
}

// SetLLM stores the model added via app.AddLLM, building the instrumented ai.LLM once. The tracer
// is available here because initTracer runs before any AddLLM; the tool provider is resolved lazily
// so tools registered later (by EnableMCP) are still visible via ctx.LLM().Tools().
func (c *Container) SetLLM(m ai.Model, name ...string) {
	if c.llmModels == nil {
		c.llmModels = map[string]ai.Model{}
		c.llms = map[string]ai.LLM{}
	}

	n := llmName(name)
	c.llmModels[n] = m
	c.llms[n] = ai.NewLLM(m, ai.Deps{
		Metrics:  c.metricsManager,
		Tracer:   otel.GetTracerProvider().Tracer("gofr-llm"),
		Logger:   c.Logger,
		Tools:    lazyTools{c},
		Observer: lazyUsageObserver{c},
	})
}

// SetLLMUsageObserver installs the observer that receives the usage of every LLM call, on every
// model, whether the model was added before or after it. A nil observer removes it. It is meant to be
// called during setup, before the app serves requests.
func (c *Container) SetLLMUsageObserver(o ai.UsageObserver) {
	c.usageObserver = o
}

// lazyUsageObserver resolves the container's usage observer at call time, so an observer registered
// after a model was added (including the one wired from LLM_PROVIDER in gofr.New) still sees its calls.
type lazyUsageObserver struct{ c *Container }

func (l lazyUsageObserver) ObserveUsage(ctx context.Context, e *ai.UsageEvent) {
	if l.c.usageObserver != nil {
		l.c.usageObserver.ObserveUsage(ctx, e)
	}
}

// LLMModel returns the raw model added via app.AddLLM (the default, or the one named by WithName),
// or nil if none was added. Prefer LLM() in handlers; this exposes the uninstrumented provider for
// advanced use.
func (c *Container) LLMModel(name ...string) ai.Model {
	return c.llmModels[llmName(name)]
}

// HasLLM reports whether any model has been registered (under any name). Used to register the LLM
// metrics exactly once, on the first model added.
func (c *Container) HasLLM() bool {
	return len(c.llms) > 0
}

// llmName resolves the optional variadic model name to the default ("") when omitted.
func llmName(name []string) string {
	if len(name) > 0 {
		return name[0]
	}

	return ""
}

// SetTools installs the agent-tool provider exposed to handlers via ctx.LLM().Tools().
func (c *Container) SetTools(t ai.Tools) {
	c.tools = t
}

// LLM returns the instrumented model exposed to handlers. For an unknown or absent model name it
// returns a not-configured LLM whose calls fail with ai.ErrLLMNotConfigured, rather than a nil
// interface, so a typo'd or missing name gives a clear error instead of a nil-pointer panic. A mock
// container injects its mock through the same field.
func (c *Container) LLM(name ...string) ai.LLM {
	if llm := c.llms[llmName(name)]; llm != nil {
		return llm
	}

	return notConfiguredLLM{c: c}
}

// notConfiguredLLM is the nil-safe LLM returned by LLM(name) for an unknown or absent model name. The
// model calls fail with ai.ErrLLMNotConfigured; Tools() still resolves the service's own tools, which
// are independent of any registered model.
type notConfiguredLLM struct{ c *Container }

// notConfiguredLLM must satisfy the whole ai.LLM interface, so a handler reaches every capability
// whether or not a model is configured — the absence is reported as ai.ErrLLMNotConfigured from the
// call itself rather than as a nil dereference.
var _ ai.LLM = notConfiguredLLM{}

func (notConfiguredLLM) Chat(context.Context, []ai.Message, ...ai.Option) (*ai.Response, error) {
	return nil, ai.ErrLLMNotConfigured
}

func (notConfiguredLLM) Generate(context.Context, string, ...ai.Option) (*ai.Response, error) {
	return nil, ai.ErrLLMNotConfigured
}

func (notConfiguredLLM) Stream(context.Context, []ai.Message, ...ai.Option) (ai.Streamer, error) {
	return nil, ai.ErrLLMNotConfigured
}

func (notConfiguredLLM) Embed(context.Context, []string, ...ai.Option) (*ai.EmbeddingResponse, error) {
	return nil, ai.ErrLLMNotConfigured
}

func (notConfiguredLLM) HealthCheck(context.Context) datasource.Health {
	return datasource.Health{Status: datasource.StatusDown}
}

func (notConfiguredLLM) Name() string { return "" }

// Tools resolves the service's own tools, which exist independently of any model. notConfiguredLLM
// and lazyTools both wrap only *Container, so the conversion reuses that late-binding plumbing.
func (n notConfiguredLLM) Tools() ai.Tools { return lazyTools(n) }

// lazyTools resolves the container's tool provider at call time, so tools registered after the LLM
// (for example by EnableMCP) are still visible via ctx.LLM().Tools().
type lazyTools struct{ c *Container }

func (l lazyTools) List() []ai.ToolSpec {
	if l.c.tools == nil {
		return nil
	}

	return l.c.tools.List()
}

func (l lazyTools) Only(names ...string) ai.Tools {
	if l.c.tools == nil {
		return l
	}

	return l.c.tools.Only(names...)
}

func (l lazyTools) Call(ctx context.Context, name string, args json.RawMessage) (ai.Result, error) {
	if l.c.tools == nil {
		return ai.Result{}, ai.ErrToolNotFound
	}

	return l.c.tools.Call(ctx, name, args)
}

func (c *Container) registerFrameworkMetrics() {
	// system info metrics
	c.Metrics().NewGauge("app_info", "Info for app_name, app_version and framework_version.")
	c.Metrics().NewGauge("app_go_routines", "Number of Go routines running.")
	c.Metrics().NewGauge("app_sys_memory_alloc", "Number of bytes allocated for heap objects.")
	c.Metrics().NewGauge("app_sys_total_alloc", "Number of cumulative bytes allocated for heap objects.")
	c.Metrics().NewGauge("app_go_numGC", "Number of completed Garbage Collector cycles.")
	c.Metrics().NewGauge("app_go_sys", "Number of total bytes of memory.")

	{ // HTTP metrics
		httpBuckets := []float64{.001, .003, .005, .01, .02, .03, .05, .1, .2, .3, .5, .75, 1, 2, 3, 5, 10, 30}
		c.Metrics().NewHistogram("app_http_response", "Response time of HTTP requests in seconds.", httpBuckets...)
		c.Metrics().NewHistogram("app_http_service_response", "Response time of HTTP service requests in seconds.", httpBuckets...)
		c.Metrics().NewCounter("app_http_retry_count", "Total number of retry events")

		retryWaitBuckets := []float64{.01, .05, .1, .25, .5, 1, 2.5, 5, 10, 30}
		c.Metrics().NewHistogram("app_http_retry_wait_seconds", "Time waited before each HTTP service retry in seconds.",
			retryWaitBuckets...)
		c.Metrics().NewCounter("app_http_retry_budget_exhausted_total",
			"Total number of HTTP service retries skipped because the retry budget was spent.")
		c.Metrics().NewGauge("app_http_circuit_breaker_state", "Current state of the circuit breaker (0 for Closed, 1 for Open)")
		c.Metrics().NewCounter("app_circuit_open_count", "Total number of times a service circuit breaker has opened.")
	}

	{ // Redis metrics
		// Redis records latency in microseconds (see datasource/redis hook), so it uses the microsecond buckets.
		redisBuckets := getDefaultDatasourceMicrosecondBuckets()
		c.Metrics().NewHistogram("app_redis_stats", "Response time of Redis commands in microseconds.", redisBuckets...)

		// Connection-pool statistics, sampled every 10 seconds and exported as gauges. Hits, misses,
		// timeouts and stale connections are cumulative totals since the client started.
		c.Metrics().NewGauge("app_redis_pool_hits", "Cumulative number of times a free connection was found in the Redis pool.")
		c.Metrics().NewGauge("app_redis_pool_misses",
			"Cumulative number of times no free connection was found in the Redis pool, so a new one was dialed.")
		c.Metrics().NewGauge("app_redis_pool_timeouts", "Cumulative number of times waiting for a Redis pool connection timed out.")
		c.Metrics().NewGauge("app_redis_pool_stale_conns", "Cumulative number of stale connections removed from the Redis pool.")
		c.Metrics().NewGauge("app_redis_open_connections", "Number of connections in the Redis pool.")
		c.Metrics().NewGauge("app_redis_idle_connections", "Number of idle connections in the Redis pool.")
	}

	{ // SQL metrics
		sqlBuckets := getDefaultDatasourceBuckets()
		c.Metrics().NewHistogram("app_sql_stats", "Response time of SQL queries in milliseconds.", sqlBuckets...)
		c.Metrics().NewGauge("app_sql_open_connections", "Number of open SQL connections.")
		c.Metrics().NewGauge("app_sql_inUse_connections", "Number of inUse SQL connections.")
	}

	// pubsub metrics
	c.Metrics().NewCounter("app_pubsub_publish_total_count", "Number of total publish operations.")
	c.Metrics().NewCounter("app_pubsub_publish_success_count", "Number of successful publish operations.")
	c.Metrics().NewCounter("app_pubsub_subscribe_total_count", "Number of total subscribe operations.")
	c.Metrics().NewCounter("app_pubsub_subscribe_success_count", "Number of successful subscribe operations.")
}

func (c *Container) GetAppName() string {
	return c.appName
}

func (c *Container) GetAppVersion() string {
	return c.appVersion
}

// GetPublisher returns the pub/sub client, or nil when none is usable.
//
// Same filter, same reason as GetSubscriber below -- a handler calling
// ctx.GetPublisher().Publish(...) against a typed-nil client hits the identical
// nil receiver, it just surfaces on a request instead of at startup.
//
// To be precise about what this does and does not buy: an unconditional
// ctx.GetPublisher().Publish(...) still panics, now on a nil interface rather
// than a nil receiver. What the filter fixes is every caller that DOES check,
// whose `!= nil` guard the typed nil used to walk straight through. The
// constructors no longer put a typed nil in the field at all, so this is
// defense in depth rather than the only line of it.
func (c *Container) GetPublisher() pubsub.Publisher {
	if isNil(c.PubSub) {
		return nil
	}

	return c.PubSub
}

// GetSubscriber returns the pub/sub client, or nil when none is usable.
//
// The nil check is isNil rather than a plain comparison because the pub/sub
// constructors assign the result of google.New or kafka.New straight into the
// interface, and those return a TYPED nil when they reject an incomplete
// config. A typed nil is not equal to nil, so returning c.PubSub unfiltered let
// every caller's own nil guard pass and then call a method on a nil receiver.
// Filtering here fixes all of them at once, the worst being App.Subscribe: its
// `GetSubscriber() == nil` guard admitted the typed nil, registered the
// subscription, and handleSubscription then called Subscribe on the nil
// receiver. That call sits outside the recover it installs around the handler,
// and errgroup does not recover either -- x/sync v0.23.0 says so in
// errgroup.go, "It is tempting to propagate panics from f() [...]" -- so the
// panic killed the process at startup rather than surfacing on a request.
func (c *Container) GetSubscriber() pubsub.Subscriber {
	if isNil(c.PubSub) {
		return nil
	}

	return c.PubSub
}

// GetConnectionFromContext retrieves a WebSocket connection from the context using the Manager.
func (c *Container) GetConnectionFromContext(ctx context.Context) *websocket.Connection {
	if c.WSManager == nil {
		return nil
	}

	// First check if connection is directly stored in context
	if conn, ok := ctx.Value(websocket.WSConnectionKey).(*websocket.Connection); ok {
		return conn
	}

	// Fallback to connection ID lookup
	if connID, ok := ctx.Value(websocket.WSConnectionKey).(string); ok {
		return c.WSManager.GetWebsocketConnection(connID)
	}

	return nil
}

// GetWSConnectionByServiceName retrieves a WebSocket connection by its service name.
func (c *Container) GetWSConnectionByServiceName(serviceName string) *websocket.Connection {
	return c.WSManager.GetConnectionByServiceName(serviceName)
}

// AddConnection adds a WebSocket connection to the Manager.
func (c *Container) AddConnection(connID string, conn *websocket.Connection) {
	c.WSManager.AddWebsocketConnection(connID, conn)
}

// RemoveConnection removes a WebSocket connection from the Manager.
func (c *Container) RemoveConnection(connID string) {
	c.WSManager.CloseConnection(connID)
}

// getDefaultDatasourceBuckets returns the standard histogram buckets, in milliseconds, for datasources
// that record latency in milliseconds (e.g. SQL). Covers 50µs-3min to span everything from fast
// in-memory hits to long-running queries near request-timeout boundaries, giving consistent
// observability across SQL and other millisecond-based datasources.
func getDefaultDatasourceBuckets() []float64 {
	return []float64{
		.05, .075, .1, .125, .15, .2, .3, .5, .75, 1, 2, 3, 5, 7.5, 10, // 50µs-10ms
		25, 50, 100, 250, 500, 1000, 5000, 10000, 30000, 60000, 120000, 180000, // 25ms-3min
	}
}

// getDefaultDatasourceMicrosecondBuckets mirrors getDefaultDatasourceBuckets scaled to microseconds,
// for datasources that record latency in microseconds (e.g. Redis). Covers 50µs-3min.
func getDefaultDatasourceMicrosecondBuckets() []float64 {
	return []float64{
		50, 75, 100, 125, 150, 200, 300, 500, 750, 1000, 2000, 3000, 5000, 7500, 10000, // 50µs-10ms
		25000, 50000, 100000, 250000, 500000, 1000000, 5000000, 10000000, 30000000, 60000000, 120000000, 180000000, // 25ms-3min
	}
}

func (c *Container) createRedisPubSub(conf config.Config) {
	c.warnIfRedisPubSubSharesRedisDB(conf)

	// Redis PubSub is initialized via NewPubSub constructor, aligning with other PubSub implementations.
	c.PubSub = redis.NewPubSub(conf, c.Logger, c.metricsManager)
}

func (c *Container) warnIfRedisPubSubSharesRedisDB(conf config.Config) {
	// Warn (do not fail): if Redis PubSub (streams mode) shares the same Redis logical DB as the primary Redis datasource,
	// GoFr migrations can later fail due to `gofr_migrations` key-type collision (HASH vs STREAM).
	if isNil(c.Redis) || effectiveRedisPubSubMode(conf) != redisPubSubModeStreams {
		return
	}

	redisDB := primaryRedisDB(conf)

	pubsubDBStr := conf.Get("REDIS_PUBSUB_DB")
	if pubsubDBStr == "" {
		// No warning needed - defaults to DB 15 which is safe and different from typical REDIS_DB (0)
		return
	}

	// Only warn if user explicitly set it to the same as REDIS_DB
	pubsubDB, err := strconv.Atoi(pubsubDBStr)
	if err != nil {
		// Invalid value - will use default DB 15, no warning needed
		return
	}

	if pubsubDB == redisDB {
		c.Logger.Warnf(
			"REDIS_PUBSUB_DB (%d) is the same as REDIS_DB (%d); migrations may fail (gofr_migrations HASH/STREAM). "+
				"Set REDIS_PUBSUB_DB to a different DB.",
			pubsubDB, redisDB,
		)
	}
}

// primaryRedisDB returns the logical DB the primary Redis datasource uses. A valid REDIS_URL decides it
// (path or ?db=), as the discrete REDIS_DB is ignored then; otherwise REDIS_DB, defaulting to 0.
func primaryRedisDB(conf config.Config) int {
	if rawURL := conf.Get("REDIS_URL"); rawURL != "" {
		if opts, err := goredis.ParseURL(rawURL); err == nil {
			return opts.DB
		}
	}

	redisDB, err := strconv.Atoi(conf.Get("REDIS_DB"))
	if err != nil {
		return 0
	}

	return redisDB
}

func effectiveRedisPubSubMode(conf config.Config) string {
	mode := strings.ToLower(conf.Get("REDIS_PUBSUB_MODE"))
	if mode == redisPubSubModePubSub {
		return redisPubSubModePubSub
	}

	// Default and fallback is streams.
	return redisPubSubModeStreams
}
