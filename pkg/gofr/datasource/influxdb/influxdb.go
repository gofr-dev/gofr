package influxdb

import (
	"context"
	"errors"
	"strings"
	"time"

	influxdb "github.com/influxdata/influxdb-client-go/v2"
	octrace "go.opencensus.io/trace"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// Config holds the configuration for connecting to InfluxDB.
type Config struct {
	URL      string
	Token    string
	Username string
	Password string
}

type influx struct {
	client       client
	organization organization
	bucket       bucket
	query        query
}

// Client represents the InfluxDB client.
type Client struct {
	influx  influx
	config  Config
	logger  Logger
	metrics Metrics
	tracer  trace.Tracer

	// openCensus is true once UseTracer was given an OpenCensus tracer. Spans
	// then go to OpenCensus, whichever other tracer is set before or after.
	openCensus       bool
	openCensusWarned bool
}

type HealthInflux struct {
	URL      string
	Token    string
	Username string
	Password string
}

const (
	statusDown = "DOWN"
	statusUp   = "UP"
)

var (
	errEmptyOrganizationName = errors.New("organization name must not be empty")
	errEmptyOrganizationID   = errors.New("organization id must not be empty")
	errEmptyBucketID         = errors.New("bucket id must not be empty")
	errEmptyBucketName       = errors.New("bucket name must not be empty")
	errFetchOrganization     = errors.New("failed to fetch all organizations")
	errHealthCheckFailed     = errors.New("influxdb health check failed")
)

// CreateOrganization creates a new organization in InfluxDB with the specified name.
// It implements the container.InfluxDBProvider interface.
//
// Parameters:
// - ctx: Context for request cancellation and timeouts.
// - orgName: The name of the organization to be created. Must not be empty.
//
// Returns:
// - string: The ID of the newly created organization.
// - error: Error if organization creation fails or if orgName is empty.
func (c *Client) CreateOrganization(ctx context.Context, orgName string) (string, error) {
	if orgName == "" {
		return "", errEmptyOrganizationName
	}

	tracedCtx, span := c.addTrace(ctx, "create-organization", "")

	start := time.Now()
	defer c.sendOperationStats(start, "CreateOrganization", "create-organization", span, orgName)

	newOrg, err := c.influx.organization.CreateOrganizationWithName(tracedCtx, orgName)
	if err != nil {
		span.recordError(err)
		c.logger.Errorf("failed to create new organization with name '%v' %v", orgName, err)

		return "", err
	}

	return *newOrg.Id, nil
}

// DeleteOrganization deletes an organization in InfluxDB using its ID.
// It implements the container.InfluxDBProvider interface.
//
// Parameters:
// - ctx: Context for request cancellation and timeouts.
// - orgID: The ID of the organization to be deleted. Must not be empty.
//
// Returns:
// - err: Error if the organization deletion fails or if orgID is empty.
func (c *Client) DeleteOrganization(ctx context.Context, orgID string) error {
	if orgID == "" {
		return errEmptyOrganizationID
	}

	tracedCtx, span := c.addTrace(ctx, "delete-organization", "")

	start := time.Now()
	defer c.sendOperationStats(start, "DeleteOrganization", "delete-organization", span, orgID)

	err := c.influx.organization.DeleteOrganizationWithID(tracedCtx, orgID)
	if err != nil {
		span.recordError(err)

		return err
	}

	return nil
}

// ListOrganization retrieves all organizations from InfluxDB and returns their IDs and names.
// It implements the container.InfluxDBProvider interface.
//
// Parameters:
// - ctx: Context for request cancellation and timeouts.
//
// Returns:
// - orgs: A map of organization IDs to their corresponding names.
// - err: Error if the API call fails or the organizations cannot be retrieved.
func (c *Client) ListOrganization(ctx context.Context) (map[string]string, error) {
	start := time.Now()

	tracedCtx, span := c.addTrace(ctx, "list-organizations", "")
	defer c.sendOperationStats(start, "ListOrganization", "list-organizations", span)

	allOrg, err := c.influx.organization.GetOrganizations(tracedCtx)
	if err != nil {
		span.recordError(err)

		return nil, errFetchOrganization
	}

	if allOrg == nil || len(*allOrg) == 0 {
		return map[string]string{}, nil
	}

	orgs := make(map[string]string, len(*allOrg))

	for _, org := range *allOrg {
		if org.Id != nil {
			orgs[*org.Id] = org.Name
		}
	}

	return orgs, nil
}

// CreateBucket creates a new bucket in InfluxDB for the specified organization.
// Parameters:
// - ctx: Context for request cancellation and timeouts.
// - orgID: The ID of the organization in which the bucket will be created.
// - bucketName: The name of the bucket to be created.
//
// Returns:
// - bucketID: The ID of the newly created bucket.
// - err: Error if bucket creation fails.
func (c *Client) CreateBucket(ctx context.Context, orgID, bucketName string) (bucketID string, err error) {
	if orgID == "" {
		return "", errEmptyOrganizationID
	}

	if bucketName == "" {
		return "", errEmptyBucketName
	}

	tracedCtx, span := c.addTrace(ctx, "create-bucket", "")

	start := time.Now()
	defer c.sendOperationStats(start, "CreateBucket", "create-bucket", span, orgID, bucketName)

	newBucket, err := c.influx.bucket.CreateBucketWithNameWithID(tracedCtx, orgID, bucketName)
	if err != nil {
		span.recordError(err)

		return "", err
	}

	return *newBucket.Id, nil
}

// DeleteBucket deletes a bucket from InfluxDB by its ID.
// Parameters:
// - ctx: Context for request cancellation and timeouts.
// - org: The ID or name of the organization (not used directly in this implementation).
// - bucketID: The ID of the bucket to be deleted. Must not be empty.
//
// Returns:
// - err: Error if the bucket deletion fails or if bucketID is empty.
func (c *Client) DeleteBucket(ctx context.Context, bucketID string) error {
	if bucketID == "" {
		return errEmptyBucketID
	}

	tracedCtx, span := c.addTrace(ctx, "delete-bucket", "")

	start := time.Now()
	defer c.sendOperationStats(start, "DeleteBucket", "delete-bucket", span, bucketID)

	if err := c.influx.bucket.DeleteBucketWithID(tracedCtx, bucketID); err != nil {
		span.recordError(err)

		return err
	}

	return nil
}

type Health struct {
	Status  string         `json:"status"`            // "UP" or "DOWN"
	Details map[string]any `json:"details,omitempty"` // extra metadata
}

// HealthCheck retrieves the health status of the InfluxDB instance.
// It implements the container.InfluxDBProvider interface.
//
// Parameters:
// - ctx: Context for request cancellation and timeouts.
//
// Returns:
// - any: A datasource.Health object containing the status and details of the InfluxDB service.
// - err: Error if the health check request fails or the InfluxDB client returns an error.
func (c *Client) HealthCheck(ctx context.Context) (any, error) {
	start := time.Now()

	tracedCtx, span := c.addTrace(ctx, "health-check", "")
	defer c.sendOperationStats(start, "HealthCheck", "health-check", span)

	h := Health{Details: make(map[string]any)}
	h.Details["Username"] = c.config.Username
	h.Details["Url"] = c.config.URL

	health, err := c.influx.client.Health(tracedCtx)
	if err != nil {
		span.recordError(err)

		h.Status = statusDown
		h.Details["error"] = err.Error()

		return &h, errHealthCheckFailed
	}

	h.Status = statusUp
	h.Details["Name"] = health.Name
	h.Details["Commit"] = health.Commit
	h.Details["Version"] = health.Version
	h.Details["Message"] = health.Message
	h.Details["Checks"] = health.Checks
	h.Details["Status"] = health.Status

	return h, nil
}

/*
ListBuckets retrieves the names of all buckets for a given organization from InfluxDB.
It implements the container.InfluxDBProvider interface.

Parameters:
- ctx: Context for cancellation and deadlines.
- org: Organization name (must not be empty).

Returns:
- A slice of bucket names.
- An error, if any occurred during retrieval.
*/
func (c *Client) ListBuckets(ctx context.Context, org string) (buckets map[string]string, err error) {
	// Validate input
	if org == "" {
		return nil, errEmptyOrganizationName
	}

	start := time.Now()

	tracedCtx, span := c.addTrace(ctx, "list-buckets", "")
	defer c.sendOperationStats(start, "ListBuckets", "list-buckets", span, org)

	bucketsDomain, err := c.influx.bucket.FindBucketsByOrgName(tracedCtx, org)
	if err != nil {
		span.recordError(err)

		return nil, err
	}

	buckets = make(map[string]string) // Initialize the map

	for _, bucket := range *bucketsDomain {
		if bucket.Name != "" {
			buckets[*bucket.Id] = bucket.Name
		}
	}

	return buckets, nil
}

// Ping pings the InfluxDB server to check its availability.
// It implements the container.InfluxDBProvider interface.
//
// Parameters:
// - ctx: Context for request cancellation and timeouts.
//
// Returns:
// - bool: True if the InfluxDB server is reachable; false otherwise.
// - err: Error if the ping request fails.
func (c *Client) Ping(ctx context.Context) (bool, error) {
	start := time.Now()

	tracedCtx, span := c.addTrace(ctx, "ping", "")
	defer c.sendOperationStats(start, "Ping", "ping", span)

	ping, err := c.influx.client.Ping(tracedCtx)
	if err != nil {
		span.recordError(err)
		c.logger.Errorf("%v", err)

		return false, err
	}

	return ping, nil
}

func (c *Client) Query(ctx context.Context, org, fluxQuery string) ([]map[string]any, error) {
	tracedCtx, span := c.addTrace(ctx, "query", fluxQuery)

	start := time.Now()
	defer c.sendOperationStats(start, "Query", fluxQuery, span, org)

	queryAPI := c.influx.client.QueryAPI(org)

	result, err := queryAPI.Query(tracedCtx, fluxQuery)
	if err != nil {
		span.recordError(err)
		c.logger.Errorf("InfluxDB Flux Query '%v' failed: %v", fluxQuery, err.Error())

		return nil, err
	}

	var records []map[string]any

	for result.Next() {
		if result.Err() != nil {
			span.recordError(result.Err())
			c.logger.Errorf("Error processing InfluxDB Flux Query result: %v", result.Err().Error())

			return nil, result.Err()
		}

		record := make(map[string]any)

		for k, v := range result.Record().Values() {
			record[k] = v
		}

		records = append(records, record)
	}

	if result.Err() != nil {
		span.recordError(result.Err())
		c.logger.Errorf("Final error in InfluxDB Flux Query result: %v", result.Err().Error())

		return nil, result.Err()
	}

	return records, nil
}

func (c *Client) UseLogger(logger any) {
	if l, ok := logger.(Logger); ok {
		c.logger = l
		c.warnOpenCensus()
	}
}

func (c *Client) UseMetrics(metrics any) {
	if m, ok := metrics.(Metrics); ok {
		c.metrics = m
	}
}

// UseTracer sets the tracer for InfluxDB client. It accepts an OpenTelemetry tracer.
//
// An OpenCensus tracer is deprecated but still works: spans then go to the
// global OpenCensus API, even if an OpenTelemetry tracer is also set.
func (c *Client) UseTracer(tracer any) {
	switch t := tracer.(type) {
	case octrace.Tracer:
		c.openCensus = true
		c.warnOpenCensus()
	case trace.Tracer:
		c.tracer = t
	default:
		// Ignoring the tracer silently is what hid the missing spans before, so say so.
		if c.logger != nil {
			c.logger.Errorf("influxdb: ignoring a tracer of type %T; pass a go.opentelemetry.io/otel/trace.Tracer", tracer)
		}
	}
}

// warnOpenCensus logs the OpenCensus deprecation once. An app sets its tracer before
// app.AddInfluxDB sets the logger, so both UseTracer and UseLogger call it.
func (c *Client) warnOpenCensus() {
	if !c.openCensus || c.openCensusWarned || c.logger == nil {
		return
	}

	c.openCensusWarned = true

	const msg = "influxdb: OpenCensus tracers are deprecated and support will be removed in a future release; " +
		"remove the UseTracer call to use GoFr's OpenTelemetry tracer"

	// The Logger interface has no Warnf; adding it would make UseLogger reject existing loggers.
	if w, ok := c.logger.(interface{ Warnf(string, ...any) }); ok {
		w.Warnf(msg)

		return
	}

	c.logger.Errorf(msg)
}

func (c *Client) WritePoint(ctx context.Context,
	org, bucket, measurement string,
	tags map[string]string, fields map[string]any, timestamp time.Time,
) error {
	start := time.Now()

	tracedCtx, span := c.addTrace(ctx, "write-point", "")
	defer c.sendOperationStats(start, "WritePoint", "write-point", span, org, bucket, measurement)

	p := influxdb.NewPoint(measurement, tags, fields, timestamp)
	writeAPI := c.influx.client.WriteAPIBlocking(org, bucket)

	if err := writeAPI.WritePoint(tracedCtx, p); err != nil {
		span.recordError(err)
		c.logger.Errorf("Failed to write point to influxdb: %v", err.Error())

		return err
	}

	return nil
}

// New creates a new InfluxDB client with the provided configuration.
func New(config Config) *Client {
	return &Client{
		config: config,
	}
}

// Connect initializes a new InfluxDB client using the configured URL and authentication token.
// It logs the connection status and performs a health check to verify connectivity.
//
// If the health check fails, it logs an error and exits early without returning an error.
// No parameters or return values.
func (c *Client) Connect() {
	c.logger.Logf("connecting to influxdb at %v", c.config.URL)

	// Create a new client using an InfluxDB server base URL and an authentication token
	c.influx.client = influxdb.NewClient(
		c.config.URL,
		c.config.Token,
	)

	c.influx.organization = NewInfluxdbOrganizationAPI(c.influx.client.OrganizationsAPI())
	c.influx.bucket = NewInfluxdbBucketAPI(c.influx.client.BucketsAPI())
	c.influx.query = c.influx.client.QueryAPI("")

	if c.metrics != nil {
		influxBuckets := []float64{
			.05, .075, .1, .125, .15, .2, .3, .5, .75, 1, 2, 3, 5, 7.5, 10, // 50µs-10ms
			25, 50, 100, 250, 500, 1000, 5000, 10000, 30000, 60000, 120000, 180000, // 25ms-3min
		}
		c.metrics.NewHistogram(
			"app_influxdb_stats",
			"Response time of InfluxDB operations in milliseconds.",
			influxBuckets...,
		)
	}

	if _, err := c.HealthCheck(context.Background()); err != nil {
		c.logger.Errorf("InfluxDB health check failed: %v", err.Error())
		return
	}

	c.logger.Logf("connected to influxdb at : %v", c.config.URL)
}

// opSpan is the span of one operation: OpenTelemetry, OpenCensus, or none when no tracer is set.
type opSpan struct {
	otel       trace.Span
	openCensus *octrace.Span
}

// recordError marks the span as failed. OpenCensus spans are left as they always were.
func (s opSpan) recordError(err error) {
	if s.otel == nil {
		return
	}

	s.otel.RecordError(err)
	s.otel.SetStatus(codes.Error, err.Error())
}

func (s opSpan) end() {
	if s.otel != nil {
		s.otel.End()
	}

	if s.openCensus != nil {
		s.openCensus.End()
	}
}

func (c *Client) addTrace(ctx context.Context, method, query string) (context.Context, opSpan) {
	name := "influxdb-" + method

	if c.openCensus {
		ctxWithSpan, span := octrace.StartSpan(ctx, name)

		if query != "" {
			span.AddAttributes(octrace.StringAttribute("influxdb.query", query))
		}

		return ctxWithSpan, opSpan{openCensus: span}
	}

	if c.tracer != nil {
		ctxWithSpan, span := c.tracer.Start(ctx, name)

		if query != "" {
			span.SetAttributes(attribute.String("influxdb.query", query))
		}

		return ctxWithSpan, opSpan{otel: span}
	}

	return ctx, opSpan{}
}

// sendOperationStats logs duration, ends span, records histogram.
func (c *Client) sendOperationStats(start time.Time, methodType, query string, span opSpan, args ...any) {
	durationMS := time.Since(start).Milliseconds()

	c.logger.Debug(&QueryLog{
		Operation: methodType,
		Query:     query,
		Duration:  durationMS,
		Args:      args,
	})

	span.end()

	if c.metrics != nil {
		opType := getOperationType(query)
		if opType == "" {
			opType = methodType // fallback for non-query operations
		}

		c.metrics.RecordHistogram(
			context.Background(),
			"app_influxdb_stats",
			float64(durationMS),
			"url", c.config.URL,
			"type", opType,
		)
	}
}

// getOperationType extracts the first token (SELECT-like for Flux or blank).
func getOperationType(q string) string {
	q = strings.TrimSpace(q)

	if q == "" {
		return ""
	}

	parts := strings.Fields(q)

	return strings.ToUpper(parts[0])
}
