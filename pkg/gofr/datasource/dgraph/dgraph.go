package dgraph

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/dgraph-io/dgo/v210"
	"github.com/dgraph-io/dgo/v210/protos/api"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// Config holds the configuration for connecting to Dgraph.
type Config struct {
	Host string
	Port string
}

// Client represents the Dgraph client with logging and metrics.
type Client struct {
	client  DgraphClient
	logger  Logger
	metrics Metrics
	config  Config
	tracer  trace.Tracer
}

type (
	Mutation  = api.Mutation
	Operation = api.Operation
)

// Health check statuses reported by HealthCheck.
const (
	healthStatusUp   = "UP"
	healthStatusDown = "DOWN"
)

var (
	errInvalidMutation     = errors.New("invalid mutation type")
	errInvalidOperation    = errors.New("invalid operation type")
	errHealthCheckFailed   = errors.New("dgraph health check failed")
	errEmptyHealthResponse = errors.New("empty response")
	errEmptySchema         = errors.New("schema cannot be empty")
	errEmptyField          = errors.New("field name cannot be empty")
)

// New creates a new Dgraph client with the given configuration.
func New(config Config) *Client {
	return &Client{
		config: config,
	}
}

// Connect connects to the Dgraph database using the provided configuration.
func (d *Client) Connect() {
	address := fmt.Sprintf("%s:%s", d.config.Host, d.config.Port)
	d.logger.Debugf("connecting to Dgraph at %v", address)

	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		d.logger.Errorf("error while connecting to Dgraph, err: %v", err)
		return
	}

	var responseTimeBuckets = []float64{
		50, 75, 100, 125, 150, 200, 300, 500, 750, 1000, 2000, 3000, 5000, 7500, 10000, // 50µs-10ms
		25000, 50000, 100000, 250000, 500000, 1000000, 5000000, 10000000, 30000000, 60000000, 120000000, 180000000, // 25ms-3min
	}

	// Register metrics
	d.metrics.NewHistogram("dgraph_query_duration", "Response time of Dgraph queries in microseconds.", responseTimeBuckets...)
	d.metrics.NewHistogram("dgraph_query_with_vars_duration", "Response time of Dgraph "+
		"queries with variables in microseconds.", responseTimeBuckets...)
	d.metrics.NewHistogram("dgraph_mutate_duration", "Response time of Dgraph mutations in microseconds.", responseTimeBuckets...)
	d.metrics.NewHistogram("dgraph_alter_duration", "Response time of Dgraph alter operations in microseconds.", responseTimeBuckets...)

	dg := dgo.NewDgraphClient(api.NewDgraphClient(conn))
	d.client = NewDgraphClient(dg)

	// Check connection by performing a basic health check
	if _, err := d.HealthCheck(context.Background()); err != nil {
		d.logger.Errorf("error while connecting to Dgraph: %v", err)
		return
	}

	d.logger.Logf("connected to Dgraph server at %v:%v", d.config.Host, d.config.Port)
}

// UseLogger sets the logger for the Dgraph client which asserts the Logger interface.
func (d *Client) UseLogger(logger any) {
	if l, ok := logger.(Logger); ok {
		d.logger = l
	}
}

// UseMetrics sets the metrics for the Dgraph client which asserts the Metrics interface.
func (d *Client) UseMetrics(metrics any) {
	if m, ok := metrics.(Metrics); ok {
		d.metrics = m
	}
}

// UseTracer sets the tracer for DGraph client.
func (d *Client) UseTracer(tracer any) {
	if tracer, ok := tracer.(trace.Tracer); ok {
		d.tracer = tracer
	}
}

// ApplySchema applies a validated Dgraph schema.
// The provided schema must be non-empty; otherwise, an error is returned.
func (d *Client) ApplySchema(ctx context.Context, schema string) error {
	if schema == "" {
		return errEmptySchema
	}

	op := &api.Operation{Schema: schema}

	return d.Alter(ctx, op)
}

// AddOrUpdateField creates or updates a field (predicate) definition in the Dgraph schema.
// It adds a new field if it does not exist, or updates the field's type and/or directives if it does.
func (d *Client) AddOrUpdateField(ctx context.Context, fieldName, fieldType, directives string) error {
	if strings.TrimSpace(fieldName) == "" {
		return errEmptyField
	}

	// Construct the field definition in the format: "<fieldName>: <fieldType> <directives>."
	newDef := fmt.Sprintf("%s: %s %s.", fieldName, fieldType, directives)

	return d.ApplySchema(ctx, newDef)
}

// DropField removes a specific field (predicate) and its associated data from the Dgraph schema.
// It does so by creating an operation that instructs Dgraph to drop the given attribute.
// An error is returned if the operation fails.
func (d *Client) DropField(ctx context.Context, fieldName string) error {
	op := &api.Operation{DropAttr: fieldName}
	return d.Alter(ctx, op)
}

// Query executes a read-only query in the Dgraph database and returns the result.
func (d *Client) Query(ctx context.Context, query string) (_ any, err error) {
	start := time.Now()

	tracedCtx, span := d.addTrace(ctx, "query")
	defer func() { finishSpan(span, err) }()

	// Execute query
	var resp *api.Response

	resp, err = d.client.NewTxn().Query(tracedCtx, query)
	duration := time.Since(start).Microseconds()

	// Create and log the query details
	ql := &QueryLog{
		Type:     "query",
		URL:      query,
		Duration: duration,
	}

	d.sendOperationStats(tracedCtx, query, "query", span, ql, "dgraph_query_duration")

	if err != nil {
		d.logger.Error("dgraph query failed: ", err)

		return nil, err
	}

	return resp, nil
}

// QueryWithVars executes a read-only query with variables in the Dgraph database.
// QueryWithVars executes a read-only query with variables in the Dgraph database.
func (d *Client) QueryWithVars(ctx context.Context, query string, vars map[string]string) (_ any, err error) {
	start := time.Now()

	tracedCtx, span := d.addTrace(ctx, "query-with-vars")
	defer func() { finishSpan(span, err) }()

	// Execute the query with variables
	var resp *api.Response

	resp, err = d.client.NewTxn().QueryWithVars(tracedCtx, query, vars)
	duration := time.Since(start).Microseconds()

	// Create and log the query details
	ql := &QueryLog{
		Type:     "queryWithVars",
		URL:      fmt.Sprintf("Query: %s, Vars: %v", query, vars),
		Duration: duration,
	}

	if span != nil {
		span.SetAttributes(attribute.StringSlice("dgraph.query.var_names", varNames(vars)))
	}

	d.sendOperationStats(tracedCtx, query, "query-with-vars", span, ql, "dgraph_query_with_vars_duration")

	if err != nil {
		d.logger.Error("dgraph queryWithVars failed: ", err)

		return nil, err
	}

	return resp, nil
}

// Mutate executes a write operation (mutation) in the Dgraph database and returns the result.
//
// The write is committed before this returns, whether or not CommitNow is set on the mutation.
func (d *Client) Mutate(ctx context.Context, mu any) (_ any, err error) {
	start := time.Now()

	tracedCtx, span := d.addTrace(ctx, "mutate")
	defer func() { finishSpan(span, err) }()

	// Cast to proper mutation type
	mutation, ok := mu.(*api.Mutation)
	if !ok {
		return nil, errInvalidMutation
	}

	// Execute mutation
	var resp *api.Response

	resp, err = d.mutateInTxn(tracedCtx, mutation)
	duration := time.Since(start).Microseconds()

	// Create and log the mutation details
	ql := &QueryLog{
		Type:     "mutation",
		URL:      mutationToString(mutation),
		Duration: duration,
	}

	d.sendOperationStats(tracedCtx, mutationSummary(mutation), "mutate", span, ql, "dgraph_mutate_duration")

	if err != nil {
		d.logger.Error("dgraph mutation failed: ", err)

		return nil, err
	}

	return resp, nil
}

// mutateInTxn runs the mutation and resolves the transaction it opens.
//
// dgo only finishes the transaction when the caller set CommitNow on the mutation — Txn.Mutate
// copies the field into the api.Request it builds, and Txn.Do marks the transaction finished only
// when that field is set. Mutating without it therefore staged the write into a transaction that
// was then abandoned to the garbage collector: nothing was persisted, no error was returned, and
// the transaction stayed open on the server until Dgraph timed it out. Committing here makes a
// single Mutate call atomic whichever way the caller wrote it.
func (d *Client) mutateInTxn(ctx context.Context, mutation *api.Mutation) (*api.Response, error) {
	txn := d.client.NewTxn()

	// Discard delegates to Txn.commitOrAbort, which returns immediately once the transaction is
	// finished. Every path out of this function leaves it finished — Txn.Do finishes a CommitNow
	// mutation, Txn.Commit below finishes the rest, and Txn.Do discards the transaction itself
	// when the mutation fails — so the discard costs no round trip. It is here so that a
	// transaction is still released if any of those paths stops finishing it.
	//
	// The cancellation is dropped for the discard alone: a caller whose context is canceled
	// between the commit returning and this deferred call would otherwise have a successful
	// write report a discard failure in the logs. The deadline-free context only ever covers
	// the abort of a transaction that is already being abandoned.
	discardCtx := context.WithoutCancel(ctx)

	defer func() {
		if err := txn.Discard(discardCtx); err != nil {
			d.logger.Error("dgraph mutation transaction discard failed: ", err)
		}
	}()

	resp, err := txn.Mutate(ctx, mutation)
	if err != nil {
		return nil, err
	}

	// dgo already committed and marked the transaction finished; Txn.Commit returns ErrFinished
	// for a finished transaction.
	if mutation.CommitNow {
		return resp, nil
	}

	if err := txn.Commit(ctx); err != nil {
		return nil, err
	}

	return resp, nil
}

// Alter applies schema or other changes to the Dgraph database.
func (d *Client) Alter(ctx context.Context, op any) (err error) {
	start := time.Now()

	tracedCtx, span := d.addTrace(ctx, "alter")
	defer func() { finishSpan(span, err) }()

	// Cast to proper operation type
	operation, ok := op.(*api.Operation)
	if !ok {
		d.logger.Error("invalid operation type provided to alter")
		return errInvalidOperation
	}

	// Apply the schema changes
	err = d.client.Alter(tracedCtx, operation)
	duration := time.Since(start).Microseconds()

	// Create and log the operation details
	ql := &QueryLog{
		Type:     "Alter",
		URL:      operation.String(),
		Duration: duration,
	}

	if span != nil {
		span.SetAttributes(attribute.String("dgraph.alter.operation", operation.String()))
	}

	d.sendOperationStats(tracedCtx, operation.String(), "alter", span, ql, "dgraph_alter_duration")

	if err != nil {
		d.logger.Error("dgraph alter failed: ", err)

		return err
	}

	return nil
}

// NewTxn creates a new transaction (read-write) for interacting with the Dgraph database.
func (d *Client) NewTxn() any {
	return d.client.NewTxn()
}

// NewReadOnlyTxn creates a new read-only transaction for querying the Dgraph database.
func (d *Client) NewReadOnlyTxn() any {
	return d.client.NewReadOnlyTxn()
}

// HealthCheck performs a basic health check by pinging the Dgraph server.
func (d *Client) HealthCheck(ctx context.Context) (any, error) {
	healthResponse, err := d.client.NewTxn().Query(ctx, `{
        health(func: has(dgraph.type)) {
            status
        }
    }`)

	if err == nil && len(healthResponse.GetJson()) == 0 {
		err = errEmptyHealthResponse
	}

	if err != nil {
		d.logger.Errorf("dgraph health check failed: %v", err)

		return healthStatusDown, fmt.Errorf("%w: %w", errHealthCheckFailed, err)
	}

	return healthStatusUp, nil
}

func (d *Client) addTrace(ctx context.Context, method string) (context.Context, trace.Span) {
	if d.tracer == nil {
		return ctx, nil
	}

	tracedCtx, span := d.tracer.Start(ctx, fmt.Sprintf("dgraph-%v", method))

	return tracedCtx, span
}

func (d *Client) sendOperationStats(ctx context.Context, query, method string,
	span trace.Span, queryLog *QueryLog, metricName string) {
	if span != nil {
		span.SetAttributes(attribute.String(fmt.Sprintf("dgraph.%v.query", method), query))
		span.SetAttributes(attribute.Int64(fmt.Sprintf("dgraph.%v.duration", method), queryLog.Duration))
	}

	queryLog.PrettyPrint(d.logger)
	d.metrics.RecordHistogram(ctx, metricName, float64(queryLog.Duration))
}

// finishSpan records err on span, if any, and ends it. It is a no-op when tracing is disabled.
func finishSpan(span trace.Span, err error) {
	if span == nil {
		return
	}

	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}

	span.End()
}

func mutationToString(mutation *api.Mutation) string {
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, mutation.SetJson); err != nil {
		return ""
	}

	return compacted.String()
}

// mutationSummary describes a mutation for the span without its body. The
// payload is the document being written or deleted, so only sizes are kept.
// The DEBUG log line keeps the full mutation, like the other clients.
func mutationSummary(mutation *api.Mutation) string {
	return fmt.Sprintf("mutation set_json_bytes=%d set_nquads_bytes=%d delete_json_bytes=%d del_nquads_bytes=%d",
		len(mutation.SetJson), len(mutation.SetNquads), len(mutation.DeleteJson), len(mutation.DelNquads))
}

// varNames returns the sorted variable names, without their values, for the span.
func varNames(vars map[string]string) []string {
	names := make([]string, 0, len(vars))
	for name := range vars {
		names = append(names, name)
	}

	sort.Strings(names)

	return names
}
