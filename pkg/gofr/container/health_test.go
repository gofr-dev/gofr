package container

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/datasource"
	"gofr.dev/pkg/gofr/datasource/sql"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/service"
)

func TestContainer_Health(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	logger := logging.NewMockLogger(logging.ERROR)

	tests := []struct {
		desc             string
		datasourceHealth string
		appHealth        string
	}{
		{"datasources UP", "UP", "UP"},
		{"datasources DOWN", "DOWN", "DEGRADED"},
	}

	for i, tc := range tests {
		expected := getExpectedData(tc.datasourceHealth, tc.appHealth, srv.URL)

		expectedJSONdata, _ := json.Marshal(expected)
		c, mocks := NewMockContainer(t)

		registerMocks(mocks, tc.datasourceHealth)

		c.appName = "test-app"
		c.appVersion = "test"
		c.Services = make(map[string]service.HTTP)
		c.Services["test-service"] = service.NewHTTPService(srv.URL, logger, nil)

		healthData := c.Health(t.Context())

		jsonData, _ := json.Marshal(healthData)

		assert.JSONEq(t, string(expectedJSONdata), string(jsonData), "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

func registerMocks(mocks *Mocks, health string) {
	mocks.SQL.ExpectHealthCheck().WillReturnHealthCheck(&datasource.Health{
		Status: health,
		Details: map[string]any{
			"host": "localhost:3306/test",
			"stats": sql.DBStats{
				MaxOpenConnections: 0, OpenConnections: 1, InUse: 0, Idle: 1, WaitCount: 0,
				WaitDuration: 0, MaxIdleClosed: 0, MaxIdleTimeClosed: 0, MaxLifetimeClosed: 0,
			},
		},
	})

	mocks.Redis.EXPECT().HealthCheck().Return(datasource.Health{
		Status: health,
		Details: map[string]any{
			"host":  "localhost:6379",
			"error": "redis not connected",
		},
	})

	mocks.Mongo.EXPECT().HealthCheck(gomock.Any()).Return(datasource.Health{
		Status: health,
		Details: map[string]any{
			"host":  "localhost:6379",
			"error": "mongo not connected",
		},
	}, nil)

	mocks.Cassandra.EXPECT().HealthCheck(gomock.Any()).Return(datasource.Health{
		Status: health,
		Details: map[string]any{
			"host":  "localhost:6379",
			"error": "cassandra not connected",
		},
	}, nil)

	mocks.Clickhouse.EXPECT().HealthCheck(gomock.Any()).Return(datasource.Health{
		Status: health,
		Details: map[string]any{
			"host":  "localhost:6379",
			"error": "clickhouse not connected",
		},
	}, nil)

	mocks.Oracle.EXPECT().HealthCheck(gomock.Any()).Return(datasource.Health{
		Status: health,
		Details: map[string]any{
			"host":  "localhost:1521",
			"error": "oracle not connected",
		},
	}, nil)

	mocks.KVStore.EXPECT().HealthCheck(gomock.Any()).Return(datasource.Health{
		Status: health,
		Details: map[string]any{
			"host":  "localhost:1234",
			"error": "kv-store not connected",
		},
	}, nil)

	mocks.DGraph.EXPECT().HealthCheck(gomock.Any()).Return(datasource.Health{
		Status: health,
		Details: map[string]any{
			"host":  "localhost:8000",
			"error": "dgraph not connected",
		},
	}, nil)

	mocks.OpenTSDB.EXPECT().HealthCheck(gomock.Any()).Return(datasource.Health{
		Status: health,
		Details: map[string]any{
			"host":  "localhost:8000",
			"error": "opentsdb not connected",
		},
	}, nil)

	mocks.PubSub.EXPECT().Health().Return(datasource.Health{
		Status: health,
		Details: map[string]any{
			"host":  "localhost:pubsub",
			"error": nil,
		},
	}).Times(1)

	mocks.Elasticsearch.EXPECT().HealthCheck(gomock.Any()).Return(datasource.Health{
		Status: health,
		Details: map[string]any{
			"host":  "localhost:9200",
			"error": "elasticsearch not connected",
		},
	}, nil)

	mocks.Couchbase.EXPECT().HealthCheck(gomock.Any()).Return(datasource.Health{
		Status: health,
		Details: map[string]any{
			"host":  "localhost:9000",
			"error": "couchbase not connected",
		},
	}, nil)
}

func getExpectedData(datasourceHealth, appHealth, srvURL string) map[string]any {
	return map[string]any{
		"kv-store": datasource.Health{
			Status: datasourceHealth, Details: map[string]any{
				"host":  "localhost:1234",
				"error": "kv-store not connected",
			},
		},
		"redis": datasource.Health{
			Status: datasourceHealth, Details: map[string]any{
				"host":  "localhost:6379",
				"error": "redis not connected",
			},
		},
		"mongo": datasource.Health{
			Status: datasourceHealth, Details: map[string]any{
				"host":  "localhost:6379",
				"error": "mongo not connected",
			},
		},
		"clickHouse": datasource.Health{
			Status: datasourceHealth, Details: map[string]any{
				"host":  "localhost:6379",
				"error": "clickhouse not connected",
			},
		},
		"oracle": datasource.Health{
			Status: datasourceHealth, Details: map[string]any{
				"host":  "localhost:1521",
				"error": "oracle not connected",
			},
		},
		"cassandra": datasource.Health{
			Status: datasourceHealth, Details: map[string]any{
				"host":  "localhost:6379",
				"error": "cassandra not connected",
			},
		},

		"sql": &datasource.Health{
			Status: datasourceHealth, Details: map[string]any{
				"host": "localhost:3306/test",
				"stats": sql.DBStats{
					MaxOpenConnections: 0, OpenConnections: 1, InUse: 0, Idle: 1, WaitCount: 0,
					WaitDuration: 0, MaxIdleClosed: 0, MaxIdleTimeClosed: 0, MaxLifetimeClosed: 0,
				},
			},
		},
		"dgraph": datasource.Health{
			Status: datasourceHealth, Details: map[string]any{
				"host":  "localhost:8000",
				"error": "dgraph not connected",
			},
		},
		"opentsdb": datasource.Health{
			Status: datasourceHealth, Details: map[string]any{
				"host":  "localhost:8000",
				"error": "opentsdb not connected",
			},
		},
		"elasticsearch": datasource.Health{
			Status: datasourceHealth, Details: map[string]any{
				"host":  "localhost:9200",
				"error": "elasticsearch not connected",
			},
		},
		"couchbase": datasource.Health{
			Status: datasourceHealth, Details: map[string]any{
				"host":  "localhost:9000",
				"error": "couchbase not connected",
			},
		},
		// The mock container answers these three by default, which is what lets a test written
		// before their checks existed keep passing without a new expectation.
		"scylladb":  datasource.Health{Status: datasource.StatusUp},
		"surrealdb": datasource.Health{Status: datasource.StatusUp},
		"arangodb":  datasource.Health{Status: datasource.StatusUp},
		"pubsub": datasource.Health{
			Status: datasourceHealth, Details: map[string]any{
				"host":  "localhost:pubsub",
				"error": nil,
			},
		},
		"test-service": &service.Health{
			Status: "UP", Details: map[string]any{
				"host": strings.TrimPrefix(srvURL, "http://"),
			},
		},
		"name":    "test-app",
		"status":  appHealth,
		"version": "test",
	}
}

var errBackendDown = errors.New("backend is down")

// healthCheckerFields maps every Container field that implements HealthChecker to the key it
// reports under and a function that installs a mock expecting exactly one HealthCheck call.
// TestContainer_Health_ChecksEveryHealthCheckerField fails if a new field is not listed here, so
// a datasource added to Container cannot be left out of the health map unnoticed again.
func healthCheckerFields() map[string]struct {
	key     string
	install func(c *Container, ctrl *gomock.Controller, health any, err error)
} {
	type installer = func(c *Container, ctrl *gomock.Controller, health any, err error)

	return map[string]struct {
		key     string
		install installer
	}{
		"Mongo": {mongoKey, func(c *Container, ctrl *gomock.Controller, h any, err error) {
			m := NewMockMongo(ctrl)
			m.EXPECT().HealthCheck(gomock.Any()).Return(h, err).Times(1)
			c.Mongo = m
		}},
		"Cassandra": {cassandraKey, func(c *Container, ctrl *gomock.Controller, h any, err error) {
			m := NewMockCassandraWithContext(ctrl)
			m.EXPECT().HealthCheck(gomock.Any()).Return(h, err).Times(1)
			c.Cassandra = m
		}},
		"Clickhouse": {clickHouseKey, func(c *Container, ctrl *gomock.Controller, h any, err error) {
			m := NewMockClickhouse(ctrl)
			m.EXPECT().HealthCheck(gomock.Any()).Return(h, err).Times(1)
			c.Clickhouse = m
		}},
		"DGraph": {dgraphKey, func(c *Container, ctrl *gomock.Controller, h any, err error) {
			m := NewMockDgraph(ctrl)
			m.EXPECT().HealthCheck(gomock.Any()).Return(h, err).Times(1)
			c.DGraph = m
		}},
		"OpenTSDB": {openTSDBKey, func(c *Container, ctrl *gomock.Controller, h any, err error) {
			m := NewMockOpenTSDB(ctrl)
			m.EXPECT().HealthCheck(gomock.Any()).Return(h, err).Times(1)
			c.OpenTSDB = m
		}},
		"ScyllaDB": {scyllaDBKey, func(c *Container, ctrl *gomock.Controller, h any, err error) {
			m := NewMockScyllaDB(ctrl)
			m.EXPECT().HealthCheck(gomock.Any()).Return(h, err).Times(1)
			c.ScyllaDB = m
		}},
		"SurrealDB": {surrealDBKey, func(c *Container, ctrl *gomock.Controller, h any, err error) {
			m := NewMockSurrealDB(ctrl)
			m.EXPECT().HealthCheck(gomock.Any()).Return(h, err).Times(1)
			c.SurrealDB = m
		}},
		"ArangoDB": {arangoDBKey, func(c *Container, ctrl *gomock.Controller, h any, err error) {
			m := NewMockArangoDB(ctrl)
			m.EXPECT().HealthCheck(gomock.Any()).Return(h, err).Times(1)
			c.ArangoDB = m
		}},
		"Elasticsearch": {elasticsearchKey, func(c *Container, ctrl *gomock.Controller, h any, err error) {
			m := NewMockElasticsearch(ctrl)
			m.EXPECT().HealthCheck(gomock.Any()).Return(h, err).Times(1)
			c.Elasticsearch = m
		}},
		"Oracle": {oracleKey, func(c *Container, ctrl *gomock.Controller, h any, err error) {
			m := NewMockOracleDB(ctrl)
			m.EXPECT().HealthCheck(gomock.Any()).Return(h, err).Times(1)
			c.Oracle = m
		}},
		"Couchbase": {couchbaseKey, func(c *Container, ctrl *gomock.Controller, h any, err error) {
			m := NewMockCouchbase(ctrl)
			m.EXPECT().HealthCheck(gomock.Any()).Return(h, err).Times(1)
			c.Couchbase = m
		}},
		"InfluxDB": {influxKey, func(c *Container, ctrl *gomock.Controller, h any, err error) {
			m := NewMockInfluxDB(ctrl)
			m.EXPECT().HealthCheck(gomock.Any()).Return(h, err).Times(1)
			c.InfluxDB = m
		}},
		"KVStore": {kvStoreKey, func(c *Container, ctrl *gomock.Controller, h any, err error) {
			m := NewMockKVStore(ctrl)
			m.EXPECT().HealthCheck(gomock.Any()).Return(h, err).Times(1)
			c.KVStore = m
		}},
	}
}

// TestContainer_Health_ReportsScyllaDBSurrealDBArangoDB is the regression for #4776: these
// datasources were configured and probed by nobody, so a down instance was invisible. They are
// report-only: the body shows the DOWN, and the overall status changes only with HEALTH_CHECK_STRICT.
// The mocks return a DOWN struct plus an error to prove the container wiring only.
func TestContainer_Health_ReportsScyllaDBSurrealDBArangoDB(t *testing.T) {
	fields := healthCheckerFields()

	for _, field := range []string{"ScyllaDB", "SurrealDB", "ArangoDB"} {
		entry := fields[field]

		for _, strict := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s DOWN strict=%t", field, strict), func(t *testing.T) {
				c := &Container{health: newHealthProbe(0, 0)}
				c.health.strict = strict

				down := datasource.Health{Status: datasource.StatusDown}
				entry.install(c, gomock.NewController(t), down, errBackendDown)

				result, ok := c.Health(t.Context()).(map[string]any)
				require.True(t, ok)

				assert.Equal(t, down, result[entry.key], "the DOWN must be in the body either way")

				want := datasource.StatusUp
				if strict {
					want = datasource.StatusDegraded
				}

				assert.Equal(t, want, result["status"])
			})
		}

		t.Run(field+" UP", func(t *testing.T) {
			c := &Container{health: newHealthProbe(0, 0)}
			c.health.strict = true

			up := datasource.Health{Status: datasource.StatusUp}
			entry.install(c, gomock.NewController(t), up, nil)

			result, ok := c.Health(t.Context()).(map[string]any)
			require.True(t, ok)

			assert.Equal(t, up, result[entry.key])
			assert.Equal(t, datasource.StatusUp, result["status"])
		})
	}
}

// TestContainer_Health_ChecksEveryHealthCheckerField fails when a Container field that implements
// HealthChecker is not probed by Health, or is not listed in healthCheckerFields.
func TestContainer_Health_ChecksEveryHealthCheckerField(t *testing.T) {
	fields := healthCheckerFields()
	healthChecker := reflect.TypeFor[HealthChecker]()

	c := &Container{}
	ctrl := gomock.NewController(t)
	up := datasource.Health{Status: datasource.StatusUp}

	var checkerFields int

	containerType := reflect.TypeFor[Container]()
	for i := range containerType.NumField() {
		field := containerType.Field(i)
		if field.Type.Kind() != reflect.Interface || !field.Type.Implements(healthChecker) {
			continue
		}

		// Solr's HealthCheck returns the raw /admin/info/system response rather than a status, so it
		// is left out of the health map until that is settled in #4793.
		if field.Name == "Solr" {
			continue
		}

		checkerFields++

		entry, ok := fields[field.Name]
		require.True(t, ok, "Container.%s implements HealthChecker: add it to healthCheckerFields and to checkExternalDatasources", field.Name)

		entry.install(c, ctrl, up, nil)
	}

	require.Equal(t, len(fields), checkerFields,
		"healthCheckerFields lists a field that Container does not have or that is not a HealthChecker")

	result, ok := c.Health(t.Context()).(map[string]any)
	require.True(t, ok)

	delete(result, "name")
	delete(result, "version")
	delete(result, "status")

	assert.Len(t, result, checkerFields, "every HealthChecker field must report under its own key")
}
