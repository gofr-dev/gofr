package container

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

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

// blockingScyllaDB installs a ScyllaDB mock whose HealthCheck blocks until the test ends, and
// returns a counter of how many times it was called.
func blockingScyllaDB(t *testing.T, c *Container) *atomic.Int32 {
	t.Helper()

	release := make(chan struct{})

	t.Cleanup(func() { close(release) })

	calls := &atomic.Int32{}

	m := NewMockScyllaDB(gomock.NewController(t))
	m.EXPECT().HealthCheck(gomock.Any()).DoAndReturn(func(context.Context) (any, error) {
		calls.Add(1)
		<-release

		return datasource.Health{Status: datasource.StatusUp}, nil
	}).AnyTimes()

	c.ScyllaDB = m

	return calls
}

// A check that never returns must not hold the round: it is cut at HEALTH_DATASOURCE_TIMEOUT and
// reported DOWN, without changing the overall status when strict is off.
func TestContainer_Health_ReportOnlyCheckTimesOut(t *testing.T) {
	c := &Container{health: newHealthProbe(0, 0)}
	c.health.datasourceTimeout = 50 * time.Millisecond

	blockingScyllaDB(t, c)

	result, ok := c.Health(t.Context()).(map[string]any)
	require.True(t, ok)

	got, ok := result[scyllaDBKey].(datasource.Health)
	require.True(t, ok)

	assert.Equal(t, datasource.StatusDown, got.Status)
	assert.Contains(t, got.Details[errorDetailKey], "timed out")
	assert.Equal(t, datasource.StatusUp, result["status"])
}

// A second round started while the first check is still blocked must not start another check.
func TestContainer_Health_ReportOnlyCheckInFlightGuard(t *testing.T) {
	c := &Container{health: newHealthProbe(0, 0)}
	c.health.datasourceTimeout = 50 * time.Millisecond

	calls := blockingScyllaDB(t, c)

	c.Health(t.Context())

	result, ok := c.Health(t.Context()).(map[string]any)
	require.True(t, ok)

	got, ok := result[scyllaDBKey].(datasource.Health)
	require.True(t, ok)

	assert.Equal(t, datasource.StatusDown, got.Status)
	assert.Equal(t, "previous health check still running", got.Details[errorDetailKey])
	assert.EqualValues(t, 1, calls.Load(), "the hung backend must not be probed again")
}

// A blackholed report-only datasource that ignores its context must not turn the round incomplete
// when HEALTH_CHECK_TIMEOUT passes first: with strict off the status stays UP and the key is in the
// body as DOWN; with strict on it is DEGRADED.
func TestContainer_Health_ReportOnlyCheckCutByRoundTimeout(t *testing.T) {
	for _, strict := range []bool{false, true} {
		t.Run(fmt.Sprintf("strict=%t", strict), func(t *testing.T) {
			c := &Container{health: newHealthProbe(0, 50*time.Millisecond)}
			c.health.datasourceTimeout = time.Second
			c.health.strict = strict

			release := make(chan struct{})

			t.Cleanup(func() { close(release) })

			m := NewMockArangoDB(gomock.NewController(t))
			m.EXPECT().HealthCheck(gomock.Any()).DoAndReturn(func(context.Context) (any, error) {
				<-release

				return datasource.Health{Status: datasource.StatusUp}, nil
			}).AnyTimes()

			c.ArangoDB = m

			start := time.Now()

			result, ok := c.Health(t.Context()).(map[string]any)
			require.True(t, ok)

			assert.Less(t, time.Since(start), 500*time.Millisecond, "the round must not wait for the datasource limit")

			got, ok := result[arangoDBKey].(datasource.Health)
			require.True(t, ok, "the key must be in the body")
			assert.Equal(t, datasource.StatusDown, got.Status)

			want := datasource.StatusUp
			if strict {
				want = datasource.StatusDegraded
			}

			assert.Equal(t, want, result["status"])
		})
	}
}

// A check that calls runtime.Goexit must still produce a DOWN result rather than hang the round.
func TestContainer_Health_ReportOnlyCheckGoexit(t *testing.T) {
	c := &Container{health: newHealthProbe(0, 0)}
	c.health.datasourceTimeout = 0

	m := NewMockScyllaDB(gomock.NewController(t))
	m.EXPECT().HealthCheck(gomock.Any()).DoAndReturn(func(context.Context) (any, error) {
		runtime.Goexit()

		return nil, nil
	})

	c.ScyllaDB = m

	result, ok := c.Health(t.Context()).(map[string]any)
	require.True(t, ok)

	got, ok := result[scyllaDBKey].(datasource.Health)
	require.True(t, ok)

	assert.Equal(t, datasource.StatusDown, got.Status)
}

// WithoutDefaultHealthChecks hands the three report-only mocks back to the test, so Health can be
// made to report one of them DOWN.
func TestNewMockContainer_WithoutDefaultHealthChecks(t *testing.T) {
	c, mocks := NewMockContainer(t, WithoutDefaultHealthChecks())
	registerMocks(mocks, datasource.StatusUp)

	c.appName, c.appVersion = "test-app", "test"
	c.health = newHealthProbe(0, 0)
	c.health.strict = true

	down := datasource.Health{Status: datasource.StatusDown}
	mocks.ScyllaDB.EXPECT().HealthCheck(gomock.Any()).Return(down, errBackendDown).Times(1)
	mocks.SurrealDB.EXPECT().HealthCheck(gomock.Any()).Return(datasource.Health{Status: datasource.StatusUp}, nil).Times(1)
	mocks.ArangoDB.EXPECT().HealthCheck(gomock.Any()).Return(datasource.Health{Status: datasource.StatusUp}, nil).Times(1)

	result, ok := c.Health(t.Context()).(map[string]any)
	require.True(t, ok)

	assert.Equal(t, down, result[scyllaDBKey])
	assert.Equal(t, datasource.StatusDegraded, result["status"])
}

func TestContainer_healthDatasourceTimeout(t *testing.T) {
	tests := []struct {
		desc  string
		value string
		want  time.Duration
	}{
		{"unset keeps the default", "", defaultDatasourceTimeout},
		{"a duration", "2s", 2 * time.Second},
		{"zero disables the limit", "0", 0},
		{"disabled disables the limit", "disabled", 0},
		{"invalid keeps the default", "bad", defaultDatasourceTimeout},
		{"negative keeps the default", "-1s", defaultDatasourceTimeout},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			c := &Container{}

			got := c.healthDatasourceTimeout(healthConfig{healthDatasourceTimeoutKey: tc.value})

			assert.Equal(t, tc.want, got)
		})
	}
}

func TestContainer_healthStrict(t *testing.T) {
	tests := []struct {
		desc  string
		value string
		want  bool
	}{
		{"unset is off", "", false},
		{"true", "true", true},
		{"false", "false", false},
		{"invalid is off", "bad", false},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			c := &Container{}

			assert.Equal(t, tc.want, c.healthStrict(healthConfig{healthStrictKey: tc.value}))
		})
	}
}

// A mock container answers the three report-only checks itself, so a test written before they
// existed keeps passing; a test's own expectation, called directly, still wins.
func TestNewMockContainer_HealthDefaultsDoNotShadowUserExpectations(t *testing.T) {
	c, mocks := NewMockContainer(t)
	registerMocks(mocks, datasource.StatusUp)

	c.appName, c.appVersion = "test-app", "test"
	c.Services = nil

	result, ok := c.Health(t.Context()).(map[string]any)
	require.True(t, ok)

	assert.Equal(t, datasource.Health{Status: datasource.StatusUp}, result[scyllaDBKey])

	down := datasource.Health{Status: datasource.StatusDown}
	mocks.ScyllaDB.EXPECT().HealthCheck(gomock.Any()).Return(down, errBackendDown)

	got, err := mocks.ScyllaDB.HealthCheck(t.Context())

	require.ErrorIs(t, err, errBackendDown)
	assert.Equal(t, down, got)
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
