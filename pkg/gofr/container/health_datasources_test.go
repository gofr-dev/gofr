package container

import (
	"errors"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/datasource"
)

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
		"Solr": {solrKey, func(c *Container, ctrl *gomock.Controller, h any, err error) {
			m := NewMockSolr(ctrl)
			m.EXPECT().HealthCheck(gomock.Any()).Return(h, err).Times(1)
			c.Solr = m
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

// TestContainer_Health_ReportsSolrScyllaDBSurrealDBArangoDB is the regression for #4776: these four
// datasources were configured and probed by nobody, so a down instance left the app UP. The mocks return a
// DOWN struct plus an error to prove the container wiring only; the real Solr driver returns its raw response.
func TestContainer_Health_ReportsSolrScyllaDBSurrealDBArangoDB(t *testing.T) {
	fields := healthCheckerFields()

	for _, field := range []string{"Solr", "ScyllaDB", "SurrealDB", "ArangoDB"} {
		entry := fields[field]

		t.Run(field+" DOWN", func(t *testing.T) {
			c := &Container{}
			down := datasource.Health{Status: datasource.StatusDown}
			entry.install(c, gomock.NewController(t), down, errBackendDown)

			result, ok := c.Health(t.Context()).(map[string]any)
			require.True(t, ok)

			assert.Equal(t, down, result[entry.key])
			assert.Equal(t, datasource.StatusDegraded, result["status"])
		})

		t.Run(field+" UP", func(t *testing.T) {
			c := &Container{}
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
