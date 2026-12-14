package scylladb

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"time"

	"github.com/gocql/gocql"
	"go.opentelemetry.io/otel/trace"
)

const (
	LoggedBatch = iota
	UnLoggedBatch
	CounterBatch
)

var errStatusDown = errors.New("status down")

// Config holds the configuration settings for connecting to a ScyllaDB cluster,
// including host addresses, keyspace, port, and authentication credentials.
type Config struct {
	Host     string
	Keyspace string
	Port     int
	Username string
	Password string
}

// ScyllaDB represents the connection and operations context for interacting with a ScyllaDB cluster,
// including configuration, active session, query handling, and initialized batches.
type ScyllaDB struct {
	clusterConfig clusterConfig
	session       session
	query         query
	// batchMu guards the batches map only. Each entry carries its own lock for the batch it holds.
	// It does not guard the session, which is safe for concurrent use.
	batchMu sync.Mutex
	batches map[string]*namedBatch
}

// namedBatch is one entry of the batches map. Its lock serializes the appends and the runs of that
// batch, so different names never wait on each other.
type namedBatch struct {
	mu sync.Mutex
	b  batch
}

// Client is the main interface for interacting with a ScyllaDB cluster,
// managing configuration, ScyllaDB operations, logging, metrics, and tracing.
type Client struct {
	config *Config

	scylla *ScyllaDB
	logger Logger

	metrics Metrics

	tracer trace.Tracer
}

// Health represents the health status of the ScyllaDB cluster,
// including the overall status (e.g., "UP" or "DOWN") and additional details.
type Health struct {
	Status  string         `json:" status,omitempty"`
	Details map[string]any `json:"details,omitempty"`
}

// New initializes ScyllaDB driver with the provided configuration.
func New(conf Config) *Client {
	scylla := &ScyllaDB{clusterConfig: newClusterConfig(&conf)}

	return &Client{config: &conf, scylla: scylla}
}

// Connect establishes a connection to Scylladb.
func (c *Client) Connect() {
	c.logger.Debugf("connecting to ScyllaDB at %v on port %v to keyspace %v", c.config.Host, c.config.Port, c.config.Keyspace)

	sess, err := c.scylla.clusterConfig.createSession()
	if err != nil {
		c.logger.Error("failed to connect to ScyllaDB:", err)
		return
	}

	scyllaBuckets := []float64{
		50, 75, 100, 125, 150, 200, 300, 500, 750, 1000, 2000, 3000, 5000, 7500, 10000, // 50µs-10ms
		25000, 50000, 100000, 250000, 500000, 1000000, 5000000, 10000000, 30000000, 60000000, 120000000, 180000000, // 25ms-3min
	}
	c.metrics.NewHistogram("app_scylla_stats", "Response time of ScyllaDB queries in microseconds", scyllaBuckets...)

	c.logger.Logf("connected to '%s' keyspace at host '%s' and port '%d'", c.config.Keyspace, c.config.Host, c.config.Port)
	c.scylla.session = sess
}

// UseLogger sets the logger for the scylladb client.
func (c *Client) UseLogger(logger any) {
	if l, ok := logger.(Logger); ok {
		c.logger = l
	}
}

// UseMetrics sets the metrics for the scylladb client.
func (c *Client) UseMetrics(metrics any) {
	if m, ok := metrics.(Metrics); ok {
		c.metrics = m
	}
}

// UseTracer sets the tracer for the scylladb client.
func (c *Client) UseTracer(tracer any) {
	if t, ok := tracer.(trace.Tracer); ok {
		c.tracer = t
	}
}

// Query is the original method without context.
// It internally delegates to QueryWithCtx using context.Background() as the default context.
func (c *Client) Query(dest any, stmt string, values ...any) error {
	return c.QueryWithCtx(context.Background(), dest, stmt, values...)
}

// Exec executes a CQL (Cassandra Query Language) statement on a ScyllaDB cluster
// with the provided values, using the default context (context.Background()).
func (c *Client) Exec(stmt string, values ...any) error {
	return c.ExecWithCtx(context.Background(), stmt, values...)
}

// ExecWithCtx executes a CQL statement by using the context,statement,values and returns error.
func (c *Client) ExecWithCtx(ctx context.Context, stmt string, values ...any) error {
	span := c.addTrace(ctx, "exec", stmt)
	defer c.sendOperationStats(&QueryLog{Operation: "ExecWithCtx", Query: stmt, Keyspace: c.config.Keyspace}, time.Now(), "exec", span)

	return c.scylla.session.Query(stmt, values...).Exec()
}

// ExecCAS performs Compare and Set operation on ScyllaDB cluster.
func (c *Client) ExecCAS(dest any, stmt string, values ...any) (bool, error) {
	return c.ExecCASWithCtx(context.Background(), dest, stmt, values...)
}

// ExecCASWithCtx takes default context,destination,statement,values and  return bool and error.
//
//nolint:exhaustive // We just want to take care of slice and struct in this case.
func (c *Client) ExecCASWithCtx(ctx context.Context, dest any, stmt string, values ...any) (bool, error) {
	var (
		applied bool
		err     error
	)

	span := c.addTrace(ctx, "exec-cas", stmt)

	defer c.sendOperationStats(&QueryLog{Operation: "ExecCASWithCtx", Query: stmt, Keyspace: c.config.Keyspace}, time.Now(), "exec-cas", span)

	rvo := reflect.ValueOf(dest)
	if rvo.Kind() != reflect.Pointer {
		c.logger.Errorf("we did not get a pointer. data is not settable.")

		return false, errDestinationIsNotPointer
	}

	rv := rvo.Elem()
	q := c.scylla.session.Query(stmt, values...)

	switch rv.Kind() {
	case reflect.Struct:
		applied, err = c.rowsToStructCAS(q, rv)

	case reflect.Slice:
		c.logger.Debugf("a slice of %v was not expected.", reflect.SliceOf(reflect.TypeOf(dest)).String())

		return false, errUnexpectedSlice{target: reflect.SliceOf(reflect.TypeOf(dest)).String()}

	case reflect.Map:
		c.logger.Debugf("a map was not expected.")

		return false, errUnexpectedMap

	default:
		applied, err = q.ScanCAS(dest)
	}

	return applied, err
}

// QueryWithCtx takes context ,destination,statement,values and returns error.
//
//nolint:exhaustive // We just want to take care of slice and struct in this case
func (c *Client) QueryWithCtx(ctx context.Context, dest any, stmt string, values ...any) (err error) {
	span := c.addTrace(ctx, "query", stmt)

	defer c.sendOperationStats(&QueryLog{Operation: "QueryWithCtx", Query: stmt, Keyspace: c.config.Keyspace}, time.Now(), "query", span)

	rvo := reflect.ValueOf(dest)
	if rvo.Kind() != reflect.Pointer {
		c.logger.Debug("we did not get a pointer. data is not settable.")
		return errDestinationIsNotPointer
	}

	rv := rvo.Elem()
	iter := c.scylla.session.Query(stmt, values...).Iter()

	// gocql only reports a failed query through Close, Scan/NumRows just look
	// like an empty result set. Close on every path and keep the first error.
	defer func() {
		if closeErr := iter.Close(); closeErr != nil {
			c.logger.Errorf("scylladb query failed: %v", closeErr)

			if err == nil {
				err = closeErr
			}
		}
	}()

	switch rv.Kind() {
	case reflect.Slice:
		numRows := iter.NumRows()

		for numRows > 0 {
			val := reflect.New(rv.Type().Elem())

			if rv.Type().Elem().Kind() == reflect.Struct {
				c.rowsToStruct(iter, val)
			} else {
				_ = iter.Scan(val.Interface())
			}

			rv = reflect.Append(rv, val.Elem())

			numRows--
		}

		if rvo.Elem().CanSet() {
			rvo.Elem().Set(rv)
		}

	case reflect.Struct:
		c.rowsToStruct(iter, rv)

	default:
		c.logger.Debugf("a pointer to %v was not expected.", rv.Kind().String())

		return errUnexpectedPointer{target: rv.Kind().String()}
	}

	return nil
}

// NewBatch creates a new batch operation for a ScyllaDB cluster with the provided
// batch name and batch type, using the default context (context.Background()).
func (c *Client) NewBatch(name string, batchType int) error {
	return c.NewBatchWithCtx(context.Background(), name, batchType)
}

// NewBatchWithCtx creates a named batch of the given type, replacing any batch of the same name.
// Names are shared by every caller of the client, so use a name that is unique to each in-flight batch.
func (c *Client) NewBatchWithCtx(_ context.Context, name string, batchType int) error {
	gocqlBatchType, ok := toGocqlBatchType(batchType)
	if !ok {
		return errUnsupportedBatchType
	}

	// the session call stays outside the lock, so the lock only covers map access.
	b := c.scylla.session.newBatch(gocqlBatchType)

	c.scylla.batchMu.Lock()
	defer c.scylla.batchMu.Unlock()

	if c.scylla.batches == nil {
		c.scylla.batches = make(map[string]*namedBatch)
	}

	c.scylla.batches[name] = &namedBatch{b: b}

	return nil
}

// lookupBatch returns the named batch without removing it, so a batch stays on the client
// after it runs, as it always has.
func (c *ScyllaDB) lookupBatch(name string) (*namedBatch, bool) {
	c.batchMu.Lock()
	defer c.batchMu.Unlock()

	nb, ok := c.batches[name]

	return nb, ok
}

// toGocqlBatchType maps one of the package's batch type constants to its gocql.BatchType,
// reporting false for any other value.
func toGocqlBatchType(batchType int) (gocql.BatchType, bool) {
	switch batchType {
	case LoggedBatch:
		return gocql.LoggedBatch, true
	case UnLoggedBatch:
		return gocql.UnloggedBatch, true
	case CounterBatch:
		return gocql.CounterBatch, true
	default:
		return 0, false
	}
}

// BatchQuery executes a batched query in a ScyllaDB cluster with the provided
// batch name, statement, and values, using the default context (context.Background()).
func (c *Client) BatchQuery(name, stmt string, values ...any) error {
	return c.BatchQueryWithCtx(context.Background(), name, stmt, values...)
}

// BatchQueryWithCtx adds a statement to the named batch, which must have been created with NewBatchWithCtx.
func (c *Client) BatchQueryWithCtx(ctx context.Context, name, stmt string, values ...any) error {
	span := c.addTrace(ctx, "batch-query", stmt)

	defer c.sendOperationStats(&QueryLog{
		Operation: "BatchQueryWithCtx",
		Query:     stmt,
		Keyspace:  c.config.Keyspace,
	}, time.Now(), "batch-query", span)

	nb, ok := c.scylla.lookupBatch(name)
	if !ok {
		return errBatchNotInitialized
	}

	nb.mu.Lock()
	defer nb.mu.Unlock()

	nb.b.Query(stmt, values...)

	return nil
}

// ExecuteBatchWithCtx runs the named batch. The batch stays on the client after it runs, so it can be
// retried after an error; running it again re-runs every statement in it.
func (c *Client) ExecuteBatchWithCtx(ctx context.Context, name string) error {
	span := c.addTrace(ctx, "execute-batch", "batch")

	defer c.sendOperationStats(&QueryLog{
		Operation: "ExecuteBatchWithCtx",
		Query:     "batch",
		Keyspace:  c.config.Keyspace,
	}, time.Now(), "execute-batch", span)

	nb, ok := c.scylla.lookupBatch(name)
	if !ok {
		return errBatchNotInitialized
	}

	nb.mu.Lock()
	defer nb.mu.Unlock()

	return c.scylla.session.executeBatch(nb.b)
}

// ExecuteBatchCAS executes a Compare and set operation on ScyllaDB cluster using the provided batch name.
func (c *Client) ExecuteBatchCAS(name string, dest ...any) (bool, error) {
	return c.ExecuteBatchCASWithCtx(context.Background(), name, dest...)
}

// ExecuteBatchCASWithCtx runs the named batch as a compare-and-set. Like ExecuteBatchWithCtx, it leaves
// the batch on the client whether the run succeeds or fails.
func (c *Client) ExecuteBatchCASWithCtx(ctx context.Context, name string, dest ...any) (bool, error) {
	span := c.addTrace(ctx, "execute-batch-cas", "batch")

	defer c.sendOperationStats(&QueryLog{
		Operation: "ExecuteBatchCASWithCtx",
		Query:     "batch",
		Keyspace:  c.config.Keyspace,
	}, time.Now(), "execute-batch-cas", span)

	nb, ok := c.scylla.lookupBatch(name)
	if !ok {
		return false, errBatchNotInitialized
	}

	nb.mu.Lock()
	defer nb.mu.Unlock()

	return c.scylla.session.executeBatchCAS(nb.b, dest...)
}

// ExecuteBatch executes a previously initialized batch operation in a ScyllaDB cluster
// using the provided batch name, with the default context (context.Background()).
func (c *Client) ExecuteBatch(name string) error {
	return c.ExecuteBatchWithCtx(context.Background(), name)
}

// HealthCheck performs a health check on the ScyllaDB cluster by querying.
func (c *Client) HealthCheck(ctx context.Context) (any, error) {
	const (
		statusDown = "DOWN"
		statusUp   = "UP"
	)

	h := Health{
		Details: make(map[string]any),
	}

	h.Details["host"] = c.config.Host
	h.Details["keyspace"] = c.config.Keyspace

	if c.scylla.session == nil {
		h.Status = statusDown
		h.Details["message"] = "ScyllaDB not connected"

		return &h, errStatusDown
	}

	err := c.scylla.session.Query("SELECT now() FROM system.local").ExecWithCtx(ctx)
	if err != nil {
		h.Status = statusDown
		h.Details["message"] = err.Error()

		return &h, errStatusDown
	}

	h.Status = statusUp

	return &h, nil
}
