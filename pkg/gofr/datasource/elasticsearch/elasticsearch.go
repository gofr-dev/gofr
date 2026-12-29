package elasticsearch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	es "github.com/elastic/go-elasticsearch/v8"
	"github.com/elastic/go-elasticsearch/v8/esapi"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	statusDown     = "DOWN"
	statusUp       = "UP"
	defaultTimeout = 5 * time.Second

	// refreshTrue makes Elasticsearch refresh the affected shards before the request returns.
	refreshTrue = "true"
)

var (
	errEmptyIndex        = errors.New("index name cannot be empty")
	errEmptyDocumentID   = errors.New("document ID cannot be empty")
	errEmptyQuery        = errors.New("query cannot be empty")
	errEmptyOperations   = errors.New("operations cannot be empty")
	errHealthCheckFailed = errors.New("elasticsearch health check failed")
	errOperation         = errors.New("elasticsearch operation error")
	errOperationPanicked = errors.New("elasticsearch operation panicked")
	errMarshaling        = errors.New("error marshaling data")
	errParsingResponse   = errors.New("error parsing response")
	errResponse          = errors.New("invalid elasticsearch response")
	errEncodingOperation = errors.New("error encoding operation")
)

// Config holds the configuration for connecting to Elasticsearch.
type Config struct {
	Addresses []string
	Username  string
	Password  string
}

// Client represents the Elasticsearch client.
type Client struct {
	config  Config
	client  *es.Client
	logger  Logger
	metrics Metrics
	tracer  trace.Tracer
}

// UseLogger sets the logger for the Elasticsearch client.
func (c *Client) UseLogger(logger any) {
	if l, ok := logger.(Logger); ok {
		c.logger = l
	}
}

// UseMetrics sets the metrics for the Elasticsearch client.
func (c *Client) UseMetrics(metrics any) {
	if m, ok := metrics.(Metrics); ok {
		c.metrics = m
	}
}

// UseTracer sets the tracer for Elasticsearch client.
func (c *Client) UseTracer(tracer any) {
	if tracer, ok := tracer.(trace.Tracer); ok {
		c.tracer = tracer
	}
}

// New creates a new Elasticsearch client with the provided configuration.
func New(config Config) *Client {
	return &Client{
		config: config,
	}
}

func (c *Client) Connect() {
	cfg := es.Config{
		Addresses: c.config.Addresses,
		Username:  c.config.Username,
		Password:  c.config.Password,
	}

	addresses := redactAddresses(c.config.Addresses)

	c.logger.Debugf("connecting to Elasticsearch at %v", addresses)

	client, err := es.NewClient(cfg)
	if err != nil {
		c.logger.Errorf("error creating Elasticsearch client: %v", redactAddressesError(err, c.config.Addresses))

		return
	}

	c.client = client

	var responseTimeBuckets = []float64{
		.05, .075, .1, .125, .15, .2, .3, .5, .75, 1, 2, 3, 5, 7.5, 10, // 50µs-10ms
		25, 50, 100, 250, 500, 1000, 5000, 10000, 30000, 60000, 120000, 180000, // 25ms-3min
	}

	c.metrics.NewHistogram("es_request_duration_ms", "Duration of Elasticsearch requests in milliseconds", responseTimeBuckets...)

	if _, err := c.HealthCheck(context.Background()); err != nil {
		c.logger.Errorf("Elasticsearch health check failed: %v", err)
		return
	}

	c.logger.Logf("connected to Elasticsearch successfully at : %v", addresses)
}

// CreateIndex creates an index in Elasticsearch with the specified settings.
func (c *Client) CreateIndex(ctx context.Context, index string, settings map[string]any) (err error) {
	if strings.TrimSpace(index) == "" {
		return errEmptyIndex
	}

	start := time.Now()

	tracedCtx, span := c.addTrace(ctx, "create-index", []string{index}, "")

	defer func() {
		c.sendOperationStats(start, fmt.Sprintf("CREATE INDEX %s", index), []string{index}, "", span, err, recover())
	}()

	body, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("%w: settings: %w", errMarshaling, err)
	}

	req := esapi.IndicesCreateRequest{
		Index: index,
		Body:  bytes.NewReader(body),
	}

	res, err := req.Do(tracedCtx, c.client)
	if err != nil {
		return fmt.Errorf("%w: creating index: %w", errOperation, err)
	}
	defer res.Body.Close()

	if res.IsError() {
		return fmt.Errorf("%w: %s", errResponse, res.String())
	}

	return nil
}

func (c *Client) DeleteIndex(ctx context.Context, index string) (err error) {
	if strings.TrimSpace(index) == "" {
		return errEmptyIndex
	}

	start := time.Now()

	tracedCtx, span := c.addTrace(ctx, "delete-index", []string{index}, "")

	defer func() {
		c.sendOperationStats(start, fmt.Sprintf("DELETE INDEX %s", index), []string{index}, "", span, err, recover())
	}()

	req := esapi.IndicesDeleteRequest{
		Index: []string{index},
	}

	res, err := req.Do(tracedCtx, c.client)
	if err != nil {
		return fmt.Errorf("%w: deleting index: %w", errOperation, err)
	}
	defer res.Body.Close()

	if res.IsError() {
		return fmt.Errorf("%w: %s", errResponse, res.String())
	}

	return nil
}

// Search executes a query against one or more indices.
// Returns the entire response JSON as a map.
func (c *Client) Search(ctx context.Context, indices []string, query map[string]any) (result map[string]any, err error) {
	if len(indices) == 0 {
		return nil, errEmptyIndex
	}

	if len(query) == 0 {
		return nil, errEmptyQuery
	}

	start := time.Now()

	tracedCtx, span := c.addTrace(ctx, "search", indices, "")

	defer func() { c.sendOperationStats(start, "SEARCH", indices, "", span, err, recover()) }()

	body, err := json.Marshal(query)
	if err != nil {
		return nil, fmt.Errorf("%w: query: %w", errMarshaling, err)
	}

	req := esapi.SearchRequest{
		Index: indices,
		Body:  bytes.NewReader(body),
	}

	res, err := req.Do(tracedCtx, c.client)
	if err != nil {
		return nil, fmt.Errorf("%w: executing search: %w", errOperation, err)
	}

	defer res.Body.Close()

	if res.IsError() {
		return nil, fmt.Errorf("%w: %s", errResponse, res.String())
	}

	if err := json.NewDecoder(res.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("%w: %w", errParsingResponse, err)
	}

	return result, nil
}

// Bulk executes multiple indexing/updating/deleting operations in one request.
// Each entry in `operations` should be a JSON‑serializable object
// following the Elasticsearch bulk API format.
func (c *Client) Bulk(ctx context.Context, operations []map[string]any) (result map[string]any, err error) {
	if len(operations) == 0 {
		return nil, errEmptyOperations
	}

	start := time.Now()
	tracedCtx, span := c.addTrace(ctx, "bulk", nil, "")

	defer func() { c.sendOperationStats(start, "BULK", nil, "", span, err, recover()) }()

	var buf bytes.Buffer
	for _, op := range operations {
		if err = json.NewEncoder(&buf).Encode(op); err != nil {
			return nil, fmt.Errorf("%w: %w", errEncodingOperation, err)
		}
	}

	req := esapi.BulkRequest{
		Body:    &buf,
		Refresh: refreshTrue,
	}

	res, err := req.Do(tracedCtx, c.client)
	if err != nil {
		return nil, fmt.Errorf("%w: executing bulk: %w", errOperation, err)
	}

	defer res.Body.Close()

	if res.IsError() {
		return nil, fmt.Errorf("%w: %s", errResponse, res.String())
	}

	if err := json.NewDecoder(res.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("%w: %w", errParsingResponse, err)
	}

	return result, nil
}

// Health represents the health status of Elasticsearch connection.
type Health struct {
	Status  string         `json:"status"`            // "UP" or "DOWN"
	Details map[string]any `json:"details,omitempty"` // extra metadata
}

// HealthCheck verifies connectivity via Ping, then enriches via Info().
func (c *Client) HealthCheck(ctx context.Context) (any, error) {
	h := Health{Details: make(map[string]any)}
	h.Details["addresses"] = redactAddresses(c.config.Addresses)
	h.Details["username"] = c.config.Username

	// 1) Ping with a 2s timeout
	pingCtx, cancel := context.WithTimeout(ctx, defaultTimeout)
	defer cancel()

	pingRes, err := c.client.Ping(
		c.client.Ping.WithContext(pingCtx),
	)
	if err != nil {
		h.Status = statusDown
		h.Details["error"] = err.Error()

		return &h, errHealthCheckFailed
	}
	defer pingRes.Body.Close()

	if pingRes.IsError() {
		h.Status = statusDown
		h.Details["error"] = pingRes.String()

		return &h, errHealthCheckFailed
	}

	// 2) Fetch cluster info for more details
	infoRes, err := c.client.Info(c.client.Info.WithContext(ctx))
	if err == nil {
		defer infoRes.Body.Close()

		var clusterInfo struct {
			ClusterName string `json:"cluster_name"`
			Version     struct {
				Number string `json:"number"`
			} `json:"version"`
		}

		if err := json.NewDecoder(infoRes.Body).Decode(&clusterInfo); err == nil {
			h.Details["cluster_name"] = clusterInfo.ClusterName
			h.Details["version"] = clusterInfo.Version.Number
		}
	}

	h.Status = statusUp

	return &h, nil
}

func (c *Client) addTrace(ctx context.Context, method string, indices []string,
	documentID string) (context.Context, trace.Span) {
	if c.tracer == nil {
		return ctx, nil
	}

	spanName := fmt.Sprintf("elasticsearch-%s", strings.ToLower(method))
	tracedCtx, span := c.tracer.Start(ctx, spanName)

	span.SetAttributes(attribute.String("db.operation", method))

	if len(indices) > 0 {
		span.SetAttributes(attribute.StringSlice("elasticsearch.indices", indices))
	}

	if documentID != "" {
		span.SetAttributes(attribute.String("elasticsearch.document_id", documentID))
	}

	return tracedCtx, span
}

// sendOperationStats ends the span, records the duration and logs the operation. Each operation defers it right
// after starting its span, so failed operations are recorded too, with opErr set on the span. The deferred call
// also passes recover(), so an operation that panics is recorded as failed and then panics again with the same
// value, instead of ending its span as a success.
// The request payload is deliberately not passed here: document bodies,
// update payloads, bulk operations and search queries can carry personal
// data, and spans and debug logs leave the process. Operation, indices,
// document ID and duration are enough to see what ran.
func (c *Client) sendOperationStats(start time.Time, operation string, indices []string, documentID string,
	span trace.Span, opErr error, recovered any) {
	if recovered != nil {
		opErr = fmt.Errorf("%w: %v", errOperationPanicked, recovered)
	}

	duration := time.Since(start).Milliseconds()

	if span != nil {
		span.SetAttributes(
			attribute.Int64("elasticsearch.duration", duration),
		)

		if opErr != nil {
			span.RecordError(opErr)
			span.SetStatus(codes.Error, opErr.Error())
		}

		span.End()
	}

	c.metrics.RecordHistogram(context.Background(), "es_request_duration_ms", float64(duration))

	// Structured log
	ql := QueryLog{
		Operation:  operation,
		Indices:    indices,
		DocumentID: documentID,
		Duration:   duration,
	}

	ql.PrettyPrint(c.logger)

	if recovered != nil {
		panic(recovered)
	}
}
