package mongo

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readpref"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

type Client struct {
	// Database is the underlying driver database handle. It is nil until Connect succeeds in creating a driver
	// client, which does not happen when the config is invalid. GoFr's wrapped methods return errNotConnected in
	// that case, but driver methods promoted from this field (Collection, Client, RunCommand, ...) bypass that
	// guard and must not be called while it is nil.
	*mongo.Database

	uri      string
	database string
	logger   Logger
	metrics  Metrics
	config   *Config
	tracer   trace.Tracer
}

type Config struct {
	Host     string
	User     string
	Password string
	Port     int
	Database string
	// URI is the full connection string, mongodb:// or mongodb+srv://, and is the way to reach SRV clusters
	// such as MongoDB Atlas. When it is empty, the URI is built from Host, Port, User, Password and Database.
	URI               string
	ConnectionTimeout time.Duration
}

const (
	defaultTimeout = 5 * time.Second
	statusDown     = "DOWN"

	schemeMongoDB    = "mongodb"
	schemeMongoDBSRV = "mongodb+srv"
)

var (
	errStatusDown   = errors.New("status down")
	errMissingField = errors.New("missing required field in config")
	errIncorrectURI = errors.New("incorrect URI for MongoDB")
	errParseHost    = errors.New("failed to parse host from MongoDB URI")
	errNotConnected = errors.New("not connected to MongoDB, check the Connect error logs")
)

/*
Developer Note: We could have accepted logger and metrics as part of the factory function `New`, but when mongo driver is
initialized in GoFr, We want to ensure that the user need not to provides logger and metrics and then connect to the database,
i.e. by default observability features gets initialized when used with GoFr.
*/

// New initializes MongoDB driver with the provided configuration.
// The Connect method must be called to establish a connection to MongoDB.
// Usage:
// client := New(config)
// client.UseLogger(loggerInstance)
// client.UseMetrics(metricsInstance)
// client.Connect().
//
//nolint:gocritic // Configs do not need to be passed by reference
func New(c Config) *Client {
	return &Client{config: &c}
}

// UseLogger sets the logger for the MongoDB client which asserts the Logger interface.
func (c *Client) UseLogger(logger any) {
	if l, ok := logger.(Logger); ok {
		c.logger = l
	}
}

// UseMetrics sets the metrics for the MongoDB client which asserts the Metrics interface.
func (c *Client) UseMetrics(metrics any) {
	if m, ok := metrics.(Metrics); ok {
		c.metrics = m
	}
}

// UseTracer sets the tracer for the MongoDB client.
func (c *Client) UseTracer(tracer any) {
	if tracer, ok := tracer.(trace.Tracer); ok {
		c.tracer = tracer
	}
}

// Connect establishes a connection to MongoDB and registers metrics using the provided configuration when the client was Created.
func (c *Client) Connect() {
	// Register the histogram before any step that can fail, so operations record latency even when
	// the server is unreachable at startup and becomes available later.
	mongoBuckets := []float64{
		50, 75, 100, 125, 150, 200, 300, 500, 750, 1000, 2000, 3000, 5000, 7500, 10000, // 50µs-10ms
		25000, 50000, 100000, 250000, 500000, 1000000, 5000000, 10000000, 30000000, 60000000, 120000000, 180000000, // 25ms-3min
	}
	c.metrics.NewHistogram("app_mongo_stats", "Response time of MongoDB queries in microseconds.", mongoBuckets...)

	// Set before the URI is validated, so the database label and health details are filled even when it is not.
	c.database = c.config.Database

	uri, host, err := generateMongoURI(c.config)
	if err != nil {
		c.logger.Errorf("error generating MongoDB URI: %v", err)
		return
	}

	// Only the host is stored, never the full URI, as it may contain credentials.
	c.uri = host

	c.logger.Debugf("connecting to MongoDB at %v to database %v", host, c.config.Database)

	ctx, cancel := context.WithTimeout(context.Background(), c.connectionTimeout())
	defer cancel()

	m, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		c.logger.Errorf("error while connecting to MongoDB, err:%v", err)

		return
	}

	// The driver connects lazily and reconnects on its own, so the client is kept even when the ping fails:
	// operations start working once the server becomes reachable, without restarting the app.
	c.Database = m.Database(c.config.Database)

	if err = m.Ping(ctx, nil); err != nil {
		c.logger.Errorf("could not connect to MongoDB at %v due to err: %v; operations will reconnect "+
			"once the server is reachable", host, err)

		return
	}

	c.logger.Logf("connected to MongoDB at %v to database %v", host, c.config.Database)
}

// connectionTimeout returns the configured ConnectionTimeout, or defaultTimeout when it is not set.
func (c *Client) connectionTimeout() time.Duration {
	if c.config == nil || c.config.ConnectionTimeout == 0 {
		return defaultTimeout
	}

	return c.config.ConnectionTimeout
}

// db returns the underlying driver database, or errNotConnected when Connect failed before creating it.
func (c *Client) db() (*mongo.Database, error) {
	if c.Database == nil {
		return nil, errNotConnected
	}

	return c.Database, nil
}

func generateMongoURI(config *Config) (uri, host string, err error) {
	if config.URI != "" {
		host, err = getDBHost(config.URI)
		if err != nil {
			return "", "", err
		}

		return config.URI, host, nil
	}

	switch {
	case config.Host == "":
		return "", "", fmt.Errorf("%w: host is empty", errMissingField)
	case config.Port == 0:
		return "", "", fmt.Errorf("%w: port is empty", errMissingField)
	case config.Database == "":
		return "", "", fmt.Errorf("%w: database is empty", errMissingField)
	}

	u := &url.URL{
		Scheme: "mongodb",
		Host:   net.JoinHostPort(config.Host, strconv.Itoa(config.Port)),
		Path:   "/" + url.PathEscape(config.Database),
	}

	// url.UserPassword percent-encodes the credentials when the URL is built, so they must be passed unescaped.
	if config.User != "" && config.Password != "" {
		u.User = url.UserPassword(config.User, config.Password)
	}

	q := u.Query()
	q.Set("authSource", "admin")
	u.RawQuery = q.Encode()

	// Keep the host used for logs, metrics and health independent of the credentials in u.
	return u.String(), config.Host, nil
}

func getDBHost(uri string) (host string, err error) {
	parsedURL, err := url.ParseRequestURI(uri)
	if err != nil {
		// The parser error quotes the input URI, which may contain credentials.
		return "", errParseHost
	}

	if parsedURL.Scheme != schemeMongoDB && parsedURL.Scheme != schemeMongoDBSRV {
		return "", errIncorrectURI
	}

	if parsedURL.Hostname() == "" {
		return "", errParseHost
	}

	return parsedURL.Hostname(), nil
}

// instrumentOp starts tracing and returns a cleanup function that logs the query,
// records metrics, and ends the span. The cleanup captures time.Now() before the
// operation, ensuring accurate duration measurement.
func (c *Client) instrumentOp(ctx context.Context, ql *QueryLog) (tracedCtx context.Context, done func()) {
	tracerCtx, span := c.addTrace(ctx, ql.Query, ql.Collection)
	startTime := time.Now()

	return tracerCtx, func() {
		duration := time.Since(startTime).Microseconds()
		ql.Duration = duration

		c.logger.Debug(ql)

		c.metrics.RecordHistogram(context.Background(), "app_mongo_stats", float64(duration),
			"hostname", c.uri, "database", c.database, "type", ql.Query)

		if span != nil {
			span.SetAttributes(attribute.Int64(fmt.Sprintf("mongo.%v.duration", ql.Query), duration))
			span.End()
		}
	}
}

// instrumentQuery builds a QueryLog and instruments the operation.
func (c *Client) instrumentQuery(ctx context.Context, collection, operation string, filter, id, update any) (
	tracedCtx context.Context, done func()) {
	return c.instrumentOp(ctx, &QueryLog{
		Query:      operation,
		Collection: collection,
		Filter:     filter,
		ID:         id,
		Update:     update,
	})
}

// InsertOne inserts a single document into the specified collection.
func (c *Client) InsertOne(ctx context.Context, collection string, document any) (any, error) {
	ctx, done := c.instrumentQuery(ctx, collection, "insertOne", document, nil, nil)
	defer done()

	db, err := c.db()
	if err != nil {
		return nil, err
	}

	return db.Collection(collection).InsertOne(ctx, document)
}

// InsertMany inserts multiple documents into the specified collection.
func (c *Client) InsertMany(ctx context.Context, collection string, documents []any) ([]any, error) {
	ctx, done := c.instrumentQuery(ctx, collection, "insertMany", documents, nil, nil)
	defer done()

	db, err := c.db()
	if err != nil {
		return nil, err
	}

	res, err := db.Collection(collection).InsertMany(ctx, documents)
	if err != nil {
		return nil, err
	}

	return res.InsertedIDs, nil
}

// Find retrieves documents from the specified collection based on the provided filter and binds response to result.
func (c *Client) Find(ctx context.Context, collection string, filter, results any) error {
	ctx, done := c.instrumentQuery(ctx, collection, "find", filter, nil, nil)
	defer done()

	db, err := c.db()
	if err != nil {
		return err
	}

	cur, err := db.Collection(collection).Find(ctx, filter)
	if err != nil {
		return err
	}

	defer cur.Close(ctx)

	return cur.All(ctx, results)
}

// FindOne retrieves a single document from the specified collection based on the provided filter and binds response to result.
func (c *Client) FindOne(ctx context.Context, collection string, filter, result any) error {
	ctx, done := c.instrumentQuery(ctx, collection, "findOne", filter, nil, nil)
	defer done()

	db, err := c.db()
	if err != nil {
		return err
	}

	b, err := db.Collection(collection).FindOne(ctx, filter).Raw()
	if err != nil {
		return err
	}

	return bson.Unmarshal(b, result)
}

// UpdateByID updates a document in the specified collection by its ID.
// On a write error the driver returns no result for a single-document update, so the count is 0.
func (c *Client) UpdateByID(ctx context.Context, collection string, id, update any) (int64, error) {
	ctx, done := c.instrumentQuery(ctx, collection, "updateByID", nil, id, update)
	defer done()

	db, err := c.db()
	if err != nil {
		return 0, err
	}

	res, err := db.Collection(collection).UpdateByID(ctx, id, update)
	if res == nil {
		return 0, err
	}

	return res.ModifiedCount, err
}

// UpdateOne updates a single document in the specified collection based on the provided filter.
func (c *Client) UpdateOne(ctx context.Context, collection string, filter, update any) error {
	ctx, done := c.instrumentQuery(ctx, collection, "updateOne", filter, nil, update)
	defer done()

	db, err := c.db()
	if err != nil {
		return err
	}

	_, err = db.Collection(collection).UpdateOne(ctx, filter, update)

	return err
}

// UpdateMany updates multiple documents in the specified collection based on the provided filter.
// When some of the updates fail with a write error, the driver still reports how many documents
// were modified; that count is returned together with the error.
func (c *Client) UpdateMany(ctx context.Context, collection string, filter, update any) (int64, error) {
	ctx, done := c.instrumentQuery(ctx, collection, "updateMany", filter, nil, update)
	defer done()

	db, err := c.db()
	if err != nil {
		return 0, err
	}

	res, err := db.Collection(collection).UpdateMany(ctx, filter, update)
	if res == nil {
		return 0, err
	}

	return res.ModifiedCount, err
}

// CountDocuments counts the number of documents in the specified collection based on the provided filter.
func (c *Client) CountDocuments(ctx context.Context, collection string, filter any) (int64, error) {
	ctx, done := c.instrumentQuery(ctx, collection, "countDocuments", filter, nil, nil)
	defer done()

	db, err := c.db()
	if err != nil {
		return 0, err
	}

	return db.Collection(collection).CountDocuments(ctx, filter)
}

// DeleteOne deletes a single document from the specified collection based on the provided filter.
func (c *Client) DeleteOne(ctx context.Context, collection string, filter any) (int64, error) {
	ctx, done := c.instrumentQuery(ctx, collection, "deleteOne", filter, nil, nil)
	defer done()

	db, err := c.db()
	if err != nil {
		return 0, err
	}

	res, err := db.Collection(collection).DeleteOne(ctx, filter)
	if err != nil {
		return 0, err
	}

	return res.DeletedCount, nil
}

// DeleteMany deletes multiple documents from the specified collection based on the provided filter.
func (c *Client) DeleteMany(ctx context.Context, collection string, filter any) (int64, error) {
	ctx, done := c.instrumentQuery(ctx, collection, "deleteMany", filter, nil, nil)
	defer done()

	db, err := c.db()
	if err != nil {
		return 0, err
	}

	res, err := db.Collection(collection).DeleteMany(ctx, filter)
	if err != nil {
		return 0, err
	}

	return res.DeletedCount, nil
}

// Drop drops the specified collection from the database.
func (c *Client) Drop(ctx context.Context, collection string) error {
	ctx, done := c.instrumentQuery(ctx, collection, "drop", nil, nil, nil)
	defer done()

	db, err := c.db()
	if err != nil {
		return err
	}

	return db.Collection(collection).Drop(ctx)
}

// CreateCollection creates the specified collection in the database.
func (c *Client) CreateCollection(ctx context.Context, name string) error {
	ctx, done := c.instrumentQuery(ctx, name, "createCollection", nil, nil, nil)
	defer done()

	db, err := c.db()
	if err != nil {
		return err
	}

	return db.CreateCollection(ctx, name)
}

type Health struct {
	Status  string         `json:"status,omitempty"`
	Details map[string]any `json:"details,omitempty"`
}

// HealthCheck checks the health of the MongoDB client by pinging the database.
func (c *Client) HealthCheck(ctx context.Context) (any, error) {
	h := Health{
		Details: make(map[string]any),
	}

	h.Details["host"] = c.uri
	h.Details["database"] = c.database

	db, err := c.db()
	if err != nil {
		h.Status = statusDown
		h.Details["error"] = err.Error()

		return &h, errStatusDown
	}

	// Bound the ping by the connection timeout: while the server is unreachable the driver would otherwise wait for
	// its server-selection timeout (30 s by default), longer than a health probe or REQUEST_TIMEOUT allows.
	ctx, cancel := context.WithTimeout(ctx, c.connectionTimeout())
	defer cancel()

	err = db.Client().Ping(ctx, readpref.Primary())
	if err != nil {
		h.Status = statusDown
		h.Details["error"] = err.Error()

		return &h, errStatusDown
	}

	h.Status = "UP"

	return &h, nil
}

func (c *Client) StartSession() (any, error) {
	return c.StartSessionContext(context.Background())
}

// StartSessionContext attaches session creation to the caller's trace. The driver
// creates the session locally. Pass a context separately to each operation.
func (c *Client) StartSessionContext(ctx context.Context) (any, error) {
	_, done := c.instrumentQuery(ctx, "", "startSession", nil, nil, nil)
	defer done()

	db, err := c.db()
	if err != nil {
		return nil, err
	}

	s, err := db.Client().StartSession()
	if err != nil {
		return nil, err
	}

	return &session{s}, nil
}

type session struct {
	mongo.Session
}

func (s *session) StartTransaction() error {
	return s.Session.StartTransaction()
}

type Transaction interface {
	StartTransaction() error
	AbortTransaction(context.Context) error
	CommitTransaction(context.Context) error
	EndSession(context.Context)
}

func (c *Client) addTrace(ctx context.Context, method, collection string) (context.Context, trace.Span) {
	if c.tracer != nil {
		contextWithTrace, span := c.tracer.Start(ctx, fmt.Sprintf("mongodb-%v", method))

		span.SetAttributes(
			attribute.String("mongo.collection", collection),
		)

		return contextWithTrace, span
	}

	return ctx, nil
}
