package container

import (
	"context"
	"testing"

	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/ai"
	"gofr.dev/pkg/gofr/datasource"
	"gofr.dev/pkg/gofr/datasource/file"
	"gofr.dev/pkg/gofr/datasource/pubsub"
	"gofr.dev/pkg/gofr/datasource/sql"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/service"
)

type Mocks struct {
	Redis         *MockRedis
	SQL           *mockSQL
	Clickhouse    *MockClickhouse
	Cassandra     *MockCassandraWithContext
	Mongo         *MockMongo
	KVStore       *MockKVStore
	DGraph        *MockDgraph
	ArangoDB      *MockArangoDBProvider
	OpenTSDB      *MockOpenTSDB
	SurrealDB     *MockSurrealDB
	Elasticsearch *MockElasticsearch
	PubSub        *MockPubSubProvider
	Couchbase     *MockCouchbase
	File          *file.MockFileSystemProvider
	// Deprecated: Use HTTPServices map instead. This field is kept for backward compatibility only and will be removed in a future version.
	HTTPService *service.MockHTTP
	// Map of service names to their mock instances. Use this to set different expectations for different services.
	HTTPServices map[string]*service.MockHTTP
	Metrics      *MockMetrics
	Oracle       *MockOracleDB
	ScyllaDB     *MockScyllaDB
	LLM          *ai.MockLLM
}

type options func(c *Container, ctrl *gomock.Controller) any

func WithMockHTTPService(httpServiceNames ...string) options { //nolint:revive // WithMockHTTPService returns an
	// exported type intentionally; options are internal and subject to change.
	return func(c *Container, ctrl *gomock.Controller) any {
		// Create a separate mock instance for each service name
		// This allows different services to have different expectations
		serviceMocks := make(map[string]*service.MockHTTP)

		for _, s := range httpServiceNames {
			mockservice := service.NewMockHTTP(ctrl)
			c.Services[s] = mockservice
			serviceMocks[s] = mockservice
		}

		// Return the map of service mocks
		return serviceMocks
	}
}

// Helper function to initialize all container DB/service mocks.
func setContainerMocks(c *Container, ctrl *gomock.Controller) {
	c.Redis = NewMockRedis(ctrl)

	c.Cassandra = NewMockCassandraWithContext(ctrl)

	c.Clickhouse = NewMockClickhouse(ctrl)

	c.Oracle = NewMockOracleDB(ctrl)

	c.Mongo = NewMockMongo(ctrl)

	c.KVStore = NewMockKVStore(ctrl)

	c.File = file.NewMockFileSystemProvider(ctrl)

	c.DGraph = NewMockDgraph(ctrl)

	c.OpenTSDB = NewMockOpenTSDB(ctrl)

	c.ArangoDB = NewMockArangoDBProvider(ctrl)

	c.SurrealDB = NewMockSurrealDB(ctrl)

	c.Elasticsearch = NewMockElasticsearch(ctrl)

	c.ScyllaDB = NewMockScyllaDB(ctrl)

	c.PubSub = NewMockPubSubProvider(ctrl)

	c.Couchbase = NewMockCouchbase(ctrl)
}

// skipDefaultHealthChecks is what WithoutDefaultHealthChecks hands back to NewMockContainer.
type skipDefaultHealthChecks struct{}

// WithoutDefaultHealthChecks stops NewMockContainer from registering its default HealthCheck
// expectations on the ScyllaDB, SurrealDB and ArangoDB mocks. Use it when a test needs Health to
// report one of them differently: gomock answers with the first matching expectation, so the
// default (which matches every call Health makes) would otherwise win over the test's own.
// With the option, the test must set an expectation for each of the three, as it does for
// every other datasource.
func WithoutDefaultHealthChecks() options { //nolint:revive // returns an unexported type like the other options.
	return func(*Container, *gomock.Controller) any {
		return skipDefaultHealthChecks{}
	}
}

// setDefaultHealthExpectations lets Health run on a mock container whose test predates the ScyllaDB,
// SurrealDB and ArangoDB checks, without a new expectation per test.
//
// The matcher accepts only the context Health itself builds. gomock returns the first registered
// expectation that matches, so an unconditional default would answer a test's own HealthCheck
// expectation, registered later, before it was ever consulted. A test calling the mock directly
// passes a context without the marker and falls through to its own expectations.
func setDefaultHealthExpectations(c *Container) {
	fromHealth := gomock.Cond(func(ctx context.Context) bool {
		return ctx != nil && ctx.Value(healthMarkerKey{}) != nil
	})

	up := datasource.Health{Status: datasource.StatusUp}

	c.ScyllaDB.(*MockScyllaDB).EXPECT().HealthCheck(fromHealth).Return(up, nil).AnyTimes()
	c.SurrealDB.(*MockSurrealDB).EXPECT().HealthCheck(fromHealth).Return(up, nil).AnyTimes()
	c.ArangoDB.(*MockArangoDBProvider).EXPECT().HealthCheck(fromHealth).Return(up, nil).AnyTimes()
}

func NewMockContainer(t *testing.T, options ...options) (*Container, *Mocks) {
	t.Helper()

	container := &Container{}
	container.Logger = logging.NewLogger(logging.DEBUG)

	ctrl := gomock.NewController(t)

	mockDB, sqlMock, _ := sql.NewSQLMocks(t)
	// initialization of expectations.
	expectation := expectedQuery{}

	sqlMockWrapper := &mockSQL{sqlMock, &expectation}

	sqlDB := &sqlMockDB{DB: mockDB, expectedQuery: &expectation, logger: logging.NewLogger(logging.DEBUG), reporter: newTestReporter(t)}
	sqlDB.finish(t)

	container.SQL = sqlDB

	// Initialize all other mocks via helpers.
	setContainerMocks(container, ctrl)

	var httpMock *service.MockHTTP

	httpServiceMocks := make(map[string]*service.MockHTTP)

	// Initialize Services map BEFORE processing options so WithMockHTTPService can populate it
	container.Services = make(map[string]service.HTTP)

	defaultHealthChecks := true

	for _, option := range options {
		optionsAdded := option(container, ctrl)

		// Check if the option returned a map of HTTP service mocks
		switch val := optionsAdded.(type) {
		case skipDefaultHealthChecks:
			defaultHealthChecks = false
		case map[string]*service.MockHTTP:
			// Merge the service mocks into our map
			for name, mock := range val {
				httpServiceMocks[name] = mock
			}
			// Set httpMock to the first service mock for backward compatibility
			if httpMock == nil && len(val) > 0 {
				for _, mock := range val {
					httpMock = mock
					break
				}
			}
		case *service.MockHTTP:
			// Legacy support: if a single mock is returned, use it
			httpMock = val
		}
	}

	if defaultHealthChecks {
		setDefaultHealthExpectations(container)
	}

	// Setup expectations/mockmetrics
	container.Redis.(*MockRedis).EXPECT().Close().AnyTimes()

	mockMetrics := NewMockMetrics(ctrl)
	container.metricsManager = mockMetrics

	mockLLM := ai.NewMockLLM(ctrl)
	container.llms = map[string]ai.LLM{"": mockLLM}

	mocks := Mocks{
		Redis:         container.Redis.(*MockRedis),
		SQL:           sqlMockWrapper,
		Clickhouse:    container.Clickhouse.(*MockClickhouse),
		Cassandra:     container.Cassandra.(*MockCassandraWithContext),
		Mongo:         container.Mongo.(*MockMongo),
		KVStore:       container.KVStore.(*MockKVStore),
		File:          container.File.(*file.MockFileSystemProvider),
		HTTPService:   httpMock,         // Backward compatibility: first service mock or nil
		HTTPServices:  httpServiceMocks, // Map of all service mocks
		DGraph:        container.DGraph.(*MockDgraph),
		OpenTSDB:      container.OpenTSDB.(*MockOpenTSDB),
		ArangoDB:      container.ArangoDB.(*MockArangoDBProvider),
		SurrealDB:     container.SurrealDB.(*MockSurrealDB),
		Elasticsearch: container.Elasticsearch.(*MockElasticsearch),
		PubSub:        container.PubSub.(*MockPubSubProvider),
		Metrics:       mockMetrics,
		Oracle:        container.Oracle.(*MockOracleDB),
		ScyllaDB:      container.ScyllaDB.(*MockScyllaDB),
		Couchbase:     container.Couchbase.(*MockCouchbase),
		LLM:           mockLLM,
	}

	container.metricsManager = mocks.Metrics
	// TODO: Remove this expectation from mock container (previous generalization) to the actual tests where their expectations are being set.
	mocks.Metrics.EXPECT().RecordHistogram(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(),
		gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	return container, &mocks
}

type MockPubSub struct{}

func (*MockPubSub) Query(_ context.Context, _ string, _ ...any) ([]byte, error) {
	return nil, nil
}

func (*MockPubSub) CreateTopic(_ context.Context, _ string) error {
	return nil
}

func (*MockPubSub) DeleteTopic(_ context.Context, _ string) error {
	return nil
}

func (*MockPubSub) Health() datasource.Health {
	return datasource.Health{}
}

func (*MockPubSub) Publish(_ context.Context, _ string, _ []byte) error {
	return nil
}

func (*MockPubSub) Subscribe(_ context.Context, _ string) (*pubsub.Message, error) {
	return nil, nil
}

func (*MockPubSub) Close() error { return nil }
