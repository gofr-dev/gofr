package container

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/ai"
	"gofr.dev/pkg/gofr/datasource"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/service"
)

// barrierTimeout bounds how long a check waits at the barrier. It only elapses when the checks are
// not actually concurrent, which is the failure the barrier exists to catch.
const barrierTimeout = 5 * time.Second

// checkBarrier releases only once n checks are inside it at the same moment. A sequential
// implementation can never assemble n of them, so the barrier times out and the test reports it
// rather than hanging the suite.
//
// It proves concurrency by construction, which a wall-clock upper bound does not: a loaded CI box
// makes this assertion easier to satisfy, never harder.
type checkBarrier struct {
	pending  atomic.Int64
	release  chan struct{}
	timedOut atomic.Bool
}

func newCheckBarrier(n int) *checkBarrier {
	b := &checkBarrier{release: make(chan struct{})}
	b.pending.Store(int64(n))

	return b
}

func (b *checkBarrier) arrive() {
	if b.pending.Add(-1) == 0 {
		close(b.release)
	}

	select {
	case <-b.release:
	case <-time.After(barrierTimeout):
		b.timedOut.Store(true)
	}
}

// expectHealthyBackends sets an UP expectation on every backend a mock container carries. hook runs
// inside the Redis, PubSub and Mongo checks — one from each of the three fan-out groups — so a test
// can observe those three running together.
//
// The SQL mock queues its health results, pops one per call and asserts at cleanup that the queue
// came out empty, so rounds must be exactly the number of check rounds the test performs.
func expectHealthyBackends(mocks *Mocks, rounds int, hook func()) {
	up := datasource.Health{Status: datasource.StatusUp}

	for range rounds {
		mocks.SQL.ExpectHealthCheck().WillReturnHealthCheck(&datasource.Health{Status: datasource.StatusUp})
	}

	mocks.Redis.EXPECT().HealthCheck().DoAndReturn(func() datasource.Health {
		hook()

		return up
	}).AnyTimes()

	mocks.PubSub.EXPECT().Health().DoAndReturn(func() datasource.Health {
		hook()

		return up
	}).AnyTimes()

	mocks.Mongo.EXPECT().HealthCheck(gomock.Any()).DoAndReturn(func(context.Context) (any, error) {
		hook()

		return up, nil
	}).AnyTimes()

	mocks.Cassandra.EXPECT().HealthCheck(gomock.Any()).Return(up, nil).AnyTimes()
	mocks.Clickhouse.EXPECT().HealthCheck(gomock.Any()).Return(up, nil).AnyTimes()
	mocks.Oracle.EXPECT().HealthCheck(gomock.Any()).Return(up, nil).AnyTimes()
	mocks.KVStore.EXPECT().HealthCheck(gomock.Any()).Return(up, nil).AnyTimes()
	mocks.DGraph.EXPECT().HealthCheck(gomock.Any()).Return(up, nil).AnyTimes()
	mocks.OpenTSDB.EXPECT().HealthCheck(gomock.Any()).Return(up, nil).AnyTimes()
	mocks.Elasticsearch.EXPECT().HealthCheck(gomock.Any()).Return(up, nil).AnyTimes()
	mocks.Couchbase.EXPECT().HealthCheck(gomock.Any()).Return(up, nil).AnyTimes()
}

// The point of the change: checks from all three fan-out groups are in flight at once. Sequential
// execution cannot fill the barrier and the test says so.
func TestContainer_Health_ChecksRunConcurrently(t *testing.T) {
	c, mocks := NewMockContainer(t)
	c.appName, c.appVersion = "test-app", "test"

	barrier := newCheckBarrier(3)
	expectHealthyBackends(mocks, 1, barrier.arrive)

	result, ok := c.Health(t.Context()).(map[string]any)
	require.True(t, ok)

	assert.False(t, barrier.timedOut.Load(),
		"redis, pubsub and mongo never ran at the same time — the checks are still sequential")
	assert.Equal(t, datasource.StatusUp, result["status"])
}

// Concurrent probes must collapse into one round of checks, so a slow backend cannot be stampeded
// by probe traffic. This is what the cache alone does not give: it only helps after a round has
// already finished.
func TestContainer_Health_CollapsesConcurrentCalls(t *testing.T) {
	const callers = 8

	c, mocks := NewMockContainer(t)
	c.appName, c.appVersion = "test-app", "test"
	c.health = newHealthProbe(0, 0) // caching off, so only the singleflight can collapse these

	// The SQL mock queues a fixed number of results and panics past the end. Dropping it keeps a
	// failure here reported as the round count it is, rather than as a nil dereference.
	c.SQL = nil

	var (
		rounds  atomic.Int64
		entered atomic.Int64
	)

	// The leading round holds until every caller has entered Health and had a moment to reach the
	// singleflight, so a straggler cannot start a second round for reasons of scheduling.
	expectHealthyBackends(mocks, 0, func() {
		if rounds.Add(1) != 1 {
			return
		}

		deadline := time.Now().Add(barrierTimeout)
		for entered.Load() < callers && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}

		time.Sleep(50 * time.Millisecond)
	})

	var wg sync.WaitGroup

	results := make([]map[string]any, callers)

	for i := range callers {
		wg.Add(1)

		go func() {
			defer wg.Done()

			entered.Add(1)

			results[i], _ = c.Health(t.Context()).(map[string]any)
		}()
	}

	wg.Wait()

	// Three hooked backends, one round each.
	assert.Equal(t, int64(3), rounds.Load(), "%d concurrent calls ran more than one round of checks", callers)

	for i, result := range results {
		assert.Equal(t, datasource.StatusUp, result["status"], "caller %d got no result", i)
	}
}

// Every caller must get its own map. Handing out the cached one lets any consumer mutate what the
// next caller reads, and race the reader while doing it.
func TestContainer_Health_ReturnsIndependentCopies(t *testing.T) {
	c, mocks := NewMockContainer(t)
	c.appName, c.appVersion = "test-app", "test"
	c.health = newHealthProbe(time.Minute, 0)

	expectHealthyBackends(mocks, 1, func() {})

	first, ok := c.Health(t.Context()).(map[string]any)
	require.True(t, ok)

	first["status"] = "TAMPERED"
	delete(first, "redis")

	second, ok := c.Health(t.Context()).(map[string]any)
	require.True(t, ok)

	assert.Equal(t, datasource.StatusUp, second["status"], "a caller mutated the cached result")
	assert.Contains(t, second, "redis", "a caller deleted a key from the cached result")
}

// A cache hit must not touch the backends at all.
func TestContainer_Health_ServesFromCacheWithinTTL(t *testing.T) {
	c, mocks := NewMockContainer(t)
	c.appName, c.appVersion = "test-app", "test"
	c.health = newHealthProbe(time.Minute, 0)

	var checks atomic.Int64

	expectHealthyBackends(mocks, 1, func() { checks.Add(1) })

	for range 5 {
		result, ok := c.Health(t.Context()).(map[string]any)
		require.True(t, ok)
		assert.Equal(t, datasource.StatusUp, result["status"])
	}

	assert.Equal(t, int64(3), checks.Load(), "the cache did not spare the backends on repeat calls")
}

// An expired entry must fall through to a fresh round rather than being served forever.
func TestContainer_Health_RechecksAfterTTL(t *testing.T) {
	c, mocks := NewMockContainer(t)
	c.appName, c.appVersion = "test-app", "test"
	c.health = newHealthProbe(time.Minute, 0)

	var checks atomic.Int64

	expectHealthyBackends(mocks, 2, func() { checks.Add(1) })

	c.Health(t.Context())

	// Age the entry past its TTL instead of waiting one out.
	c.health.mu.Lock()
	c.health.storedAt = time.Now().Add(-time.Hour)
	c.health.mu.Unlock()

	c.Health(t.Context())

	assert.Equal(t, int64(6), checks.Load(), "an expired entry was served instead of re-checking")
}

// Caching is off unless configured, so an upgrade never silently starts serving a stale body.
func TestContainer_Health_NotCachedByDefault(t *testing.T) {
	c, mocks := NewMockContainer(t)
	c.appName, c.appVersion = "test-app", "test"
	c.health = newHealthProbe(
		c.healthDuration(healthConfig{}, healthCacheTTLKey),
		c.healthDuration(healthConfig{}, healthCheckTimeoutKey),
	)

	var checks atomic.Int64

	expectHealthyBackends(mocks, 2, func() { checks.Add(1) })

	c.Health(t.Context())
	c.Health(t.Context())

	assert.Equal(t, int64(6), checks.Load(), "health was cached without HEALTH_CACHE_TTL being set")
}

// A Container that never went through Create has no probe. The checks still have to run.
func TestContainer_Health_WithoutProbe(t *testing.T) {
	c, mocks := NewMockContainer(t)
	c.appName, c.appVersion = "test-app", "test"

	require.Nil(t, c.health, "NewMockContainer is expected to leave the probe unset")

	expectHealthyBackends(mocks, 1, func() {})

	result, ok := c.Health(t.Context()).(map[string]any)
	require.True(t, ok)

	assert.Equal(t, datasource.StatusUp, result["status"])
	assert.Contains(t, result, "redis")
}

// HEALTH_CHECK_TIMEOUT bounds one round, even when a check ignores its context: the probe returns
// at the timeout, the backend that did not answer is reported DOWN with the context error, the
// aggregate is DEGRADED, and the partial result is not cached.
func TestContainer_Health_TimesOutSlowBackend(t *testing.T) {
	const timeout = 200 * time.Millisecond

	// mongo answers at once, so the timeout must keep its own result next to the hung service
	mongo := NewMockMongo(gomock.NewController(t))
	mongo.EXPECT().HealthCheck(gomock.Any()).Return(&datasource.Health{Status: datasource.StatusUp}, nil)

	logger := logging.NewMockLogger(logging.ERROR)

	c := &Container{
		Logger:     logger,
		appName:    "test-app",
		appVersion: "test",
		health:     newHealthProbe(time.Minute, timeout),
		Mongo:      mongo,
		Services:   hungServices(t, logger, true),
	}

	start := time.Now()

	result, ok := c.Health(t.Context()).(map[string]any)
	require.True(t, ok)

	// a service health check does not stop at its context, so this is only the timeout; the margin
	// is for scheduling, well below the 100 ms a grace period would add
	assert.Less(t, time.Since(start), timeout+90*time.Millisecond, "the probe must return at HEALTH_CHECK_TIMEOUT")
	assert.Equal(t, datasource.StatusDegraded, result["status"], "a timed-out round must not report UP")
	assertDownWith(t, result, "hung-service", context.DeadlineExceeded)
	assert.Equal(t, &datasource.Health{Status: datasource.StatusUp}, result["mongo"], "a backend that answered keeps its result")

	_, cached := c.health.get()
	assert.False(t, cached, "a partial result must never be cached")
}

// A check that honors its context is canceled by HEALTH_CHECK_TIMEOUT and is reported DOWN with the
// context error instead of missing from the body, whether or not another check ignores the timeout.
func TestContainer_Health_ReportsCheckCanceledByTimeout(t *testing.T) {
	tests := []struct {
		desc        string
		withHungSvc bool
	}{
		{desc: "canceled check is reported"},
		{desc: "canceled check is reported next to a hung one", withHungSvc: true},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			mongo := NewMockMongo(gomock.NewController(t))
			mongo.EXPECT().HealthCheck(gomock.Any()).DoAndReturn(func(ctx context.Context) (any, error) {
				<-ctx.Done()

				return &datasource.Health{Status: datasource.StatusDown, Details: map[string]any{"error": ctx.Err().Error()}},
					ctx.Err()
			})

			logger := logging.NewMockLogger(logging.ERROR)

			c := &Container{
				Logger:     logger,
				appName:    "test-app",
				appVersion: "test",
				health:     newHealthProbe(time.Minute, 50*time.Millisecond),
				Mongo:      mongo,
				Services:   hungServices(t, logger, tc.withHungSvc),
			}

			result, ok := c.Health(t.Context()).(map[string]any)
			require.True(t, ok)

			assert.Equal(t, datasource.StatusDegraded, result["status"])
			assertDownWith(t, result, "mongo", context.DeadlineExceeded)

			if tc.withHungSvc {
				assertDownWith(t, result, "hung-service", context.DeadlineExceeded)

				_, cached := c.health.get()
				assert.False(t, cached, "a round with a check still running must not be cached")
			}
		})
	}
}

// assertDownWith checks that result reports key DOWN with err as its error detail. The mongo check
// returns at the same moment the timeout fires, so its entry is either its own *datasource.Health or
// the placeholder the timeout adds; both carry the same status and error.
func assertDownWith(t *testing.T, result map[string]any, key string, err error) {
	t.Helper()

	require.Contains(t, result, key, "a backend that did not answer in time must be reported")

	var health datasource.Health

	switch h := result[key].(type) {
	case datasource.Health:
		health = h
	case *datasource.Health:
		health = *h
	default:
		require.Failf(t, "unexpected health value", "%s is %T", key, result[key])
	}

	assert.Equal(t, datasource.StatusDown, health.Status)
	assert.Equal(t, err.Error(), health.Details[errorDetailKey])
}

// hungServices returns a service whose health endpoint never answers until the test ends, or no service.
func hungServices(t *testing.T, logger logging.Logger, withHung bool) map[string]service.HTTP {
	t.Helper()

	if !withHung {
		return nil
	}

	released := make(chan struct{})

	hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-released
		w.WriteHeader(http.StatusOK)
	}))

	t.Cleanup(func() {
		close(released)
		hung.Close()
	})

	return map[string]service.HTTP{"hung-service": service.NewHTTPService(hung.URL, logger, nil)}
}

// With no timeout configured the round is bounded only by each backend client's own timeout, which
// is how GoFr has always behaved.
func TestContainer_Health_NoTimeoutByDefault(t *testing.T) {
	c, mocks := NewMockContainer(t)
	c.appName, c.appVersion = "test-app", "test"
	c.health = newHealthProbe(0, 0)

	expectHealthyBackends(mocks, 1, func() { time.Sleep(100 * time.Millisecond) })

	result, ok := c.Health(t.Context()).(map[string]any)
	require.True(t, ok)

	assert.Equal(t, datasource.StatusUp, result["status"], "a slow but successful round was cut short")
	assert.Contains(t, result, "redis")
}

// A caller disconnecting must not cancel the round of checks — the other waiters on the
// singleflight are sharing it, and even alone a half-finished map is worse than a slow one. Both
// paths through Health have to hold to that, including the one without a probe.
func TestContainer_Health_SurvivesCallerCancellation(t *testing.T) {
	tests := []struct {
		desc  string
		probe *healthProbe
	}{
		{"with a probe", newHealthProbe(0, 0)},
		{"without a probe", nil},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			c, mocks := NewMockContainer(t)
			c.appName, c.appVersion = "test-app", "test"
			c.health = tc.probe

			ctx, cancel := context.WithCancel(t.Context())

			// The calling request goes away while the round is still running.
			expectHealthyBackends(mocks, 1, cancel)

			result, ok := c.Health(ctx).(map[string]any)
			require.True(t, ok)

			assert.Equal(t, datasource.StatusUp, result["status"],
				"canceling the calling request aborted the round of checks")
			assert.Contains(t, result, "mongo",
				"a context-aware check was canceled by the caller going away")
		})
	}
}

// Models added with AddLLM report alongside the datasources: the default under "llm", a named one
// under "llm_<name>". A model that is down degrades the aggregate like any other dependency.
func TestContainer_Health_IncludesLLMModels(t *testing.T) {
	tests := []struct {
		desc     string
		status   string
		expected string
	}{
		{"a healthy model", datasource.StatusUp, datasource.StatusUp},
		{"a model that is down", datasource.StatusDown, datasource.StatusDegraded},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			c, mocks := NewMockContainer(t)
			c.appName, c.appVersion = "test-app", "test"

			ctrl := gomock.NewController(t)

			defaultModel := ai.NewMockModel(ctrl)
			defaultModel.EXPECT().HealthCheck(gomock.Any()).Return(datasource.Health{Status: tc.status})

			namedModel := ai.NewMockModel(ctrl)
			namedModel.EXPECT().HealthCheck(gomock.Any()).Return(datasource.Health{Status: datasource.StatusUp})

			c.llmModels = map[string]ai.Model{"": defaultModel, "claude": namedModel}

			expectHealthyBackends(mocks, 1, func() {})

			result, ok := c.Health(t.Context()).(map[string]any)
			require.True(t, ok)

			assert.Equal(t, datasource.Health{Status: tc.status}, result[llmKey])
			assert.Equal(t, datasource.Health{Status: datasource.StatusUp}, result["llm_claude"])
			assert.Equal(t, tc.expected, result["status"])
		})
	}
}

// panicHTTPService is a service.HTTP whose health check panics, standing in for a driver that
// panics on a malformed response or a nil dependency.
type panicHTTPService struct {
	service.HTTP
}

func (*panicHTTPService) HealthCheck(context.Context) *service.Health {
	panic("boom")
}

// A panicking backend used to be contained by the handler's panic-recovery middleware, because the
// checks ran inline on the request goroutine. Running them concurrently moved them out from under
// it, where the same panic takes the process down instead of one request.
func TestContainer_Health_PanickingBackendIsReportedDown(t *testing.T) {
	c := &Container{
		Logger:     logging.NewMockLogger(logging.ERROR),
		appName:    "test-app",
		appVersion: "test",
		health:     newHealthProbe(0, 0),
		Services: map[string]service.HTTP{
			"panicking-service": &panicHTTPService{},
		},
	}

	// The assertion is as much that this line is reached at all: without the recover the panic
	// unwinds a goroutine of ours and the test binary dies rather than failing.
	result, ok := c.Health(t.Context()).(map[string]any)
	require.True(t, ok)

	assert.Equal(t, datasource.StatusDegraded, result["status"], "a panicking backend must not report UP")

	reported, ok := result["panicking-service"].(datasource.Health)
	require.True(t, ok, "the panicking backend must still appear in the body")
	assert.Equal(t, datasource.StatusDown, reported.Status)
	assert.Contains(t, reported.Details["error"], "panicked")
}

// After a timeout the outstanding checks are abandoned rather than canceled, so they are still
// running when the next probe arrives. That probe must not start a second set against the same
// unanswering backend: under Kubernetes probe traffic that is one more leaked goroutine every
// probe interval, for as long as the backend stays hung.
func TestContainer_Health_DoesNotStackRoundsAfterTimeout(t *testing.T) {
	var started atomic.Int64

	released := make(chan struct{})

	hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		started.Add(1)
		<-released
		w.WriteHeader(http.StatusOK)
	}))

	t.Cleanup(func() {
		close(released)
		hung.Close()
	})

	logger := logging.NewMockLogger(logging.ERROR)

	c := &Container{
		Logger:     logger,
		appName:    "test-app",
		appVersion: "test",
		health:     newHealthProbe(0, 50*time.Millisecond),
		Services: map[string]service.HTTP{
			"hung-service": service.NewHTTPService(hung.URL, logger, nil),
		},
	}

	// Several sequential probes, each of which times out. Sequential rather than concurrent on
	// purpose: singleflight already collapses concurrent callers, so only separate rounds can
	// expose the stacking.
	const probes = 4

	for range probes {
		result, ok := c.Health(t.Context()).(map[string]any)
		require.True(t, ok)
		assert.Equal(t, datasource.StatusDegraded, result["status"])
	}

	assert.Equal(t, int64(1), started.Load(),
		"each probe started another check against a backend that had not answered the first")
}

// The in-flight guard must not be a one-way door. Once the abandoned checks finally answer, the
// claim is released and the next probe runs a fresh round — otherwise a single slow backend would
// pin the endpoint to DEGRADED for the life of the process.
func TestContainer_Health_RecoversAfterHungBackendAnswers(t *testing.T) {
	release := make(chan struct{})

	var calls atomic.Int64

	hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(hung.Close)

	logger := logging.NewMockLogger(logging.ERROR)

	c := &Container{
		Logger:     logger,
		appName:    "test-app",
		appVersion: "test",
		health:     newHealthProbe(0, 50*time.Millisecond),
		Services: map[string]service.HTTP{
			"hung": service.NewHTTPService(hung.URL, logger, nil),
		},
	}

	for i := range 3 {
		m, ok := c.Health(t.Context()).(map[string]any)
		require.True(t, ok)
		require.Equal(t, datasource.StatusDegraded, m["status"], "probe %d while the backend hung", i)
	}

	require.Equal(t, int64(1), calls.Load(), "rounds stacked while the backend was hung")

	close(release)

	require.Eventually(t, func() bool {
		m, ok := c.Health(t.Context()).(map[string]any)

		return ok && m["status"] == datasource.StatusUp
	}, 10*time.Second, 50*time.Millisecond,
		"health never recovered after the hung backend answered — the round claim leaked")
}

// probeGoroutinePatterns returns the function names the health probe's goroutines carry on their
// stacks. One timed-out probe leaves one goroutine of each kind behind: the abandoned check, the
// waiter and the release of the round claim.
func probeGoroutinePatterns() []string {
	return []string{
		"container.runCheck.func",
		"container.waitForChecks.func",
		"container.(*Container).runHealthChecks.func",
	}
}

// probeGoroutines counts the goroutines the health probe started, per pattern in
// probeGoroutinePatterns(), found by the probe's functions on their stacks. runtime.NumGoroutine counts
// the whole process, which also holds whatever earlier tests left running — a Redis, SQL or MQTT
// retry loop that completes a connection mid-test adds the client's reader, writer and keepalive
// goroutines to the total.
func probeGoroutines() map[string]int {
	buf := make([]byte, 1<<20)

	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]

			break
		}

		buf = make([]byte, 2*len(buf))
	}

	patterns := probeGoroutinePatterns()
	counts := make(map[string]int, len(patterns))

	for _, stack := range strings.Split(string(buf), "\n\n") {
		for _, pattern := range patterns {
			if strings.Contains(stack, pattern) {
				counts[pattern]++
			}
		}
	}

	return counts
}

func sumGoroutines(counts map[string]int) int {
	total := 0

	for _, n := range counts {
		total += n
	}

	return total
}

// The point of the in-flight guard is that goroutines do not accumulate. Counting them directly is
// the only assertion that actually proves it: the round count could stay at one while each timed-out
// round still left a waiter behind.
func TestContainer_Health_TimeoutsDoNotAccumulateGoroutines(t *testing.T) {
	release := make(chan struct{})

	hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		w.WriteHeader(http.StatusOK)
	}))

	t.Cleanup(func() {
		close(release)
		hung.Close()
	})

	logger := logging.NewMockLogger(logging.ERROR)

	c := &Container{
		Logger:     logger,
		appName:    "test-app",
		appVersion: "test",
		health:     newHealthProbe(0, 20*time.Millisecond),
		Services: map[string]service.HTTP{
			"hung": service.NewHTTPService(hung.URL, logger, nil),
		},
	}

	// One probe first, so the goroutines a single timed-out round legitimately keeps — the
	// abandoned check and the waiter that releases the claim — are already in the baseline.
	_ = c.Health(t.Context())

	time.Sleep(50 * time.Millisecond)

	baseline := probeGoroutines()

	// The first timed-out probe keeps an abandoned check, a waiter and a release goroutine, so a
	// pattern with zero here no longer matches the probe's functions and would pass vacuously. Every
	// pattern is checked, not the total, so one stale pattern cannot hide behind the others.
	for _, pattern := range probeGoroutinePatterns() {
		require.Positive(t, baseline[pattern],
			"probeGoroutines found no goroutine matching %q in the baseline; was it renamed?", pattern)
	}

	for range 25 {
		_ = c.Health(t.Context())
	}

	time.Sleep(50 * time.Millisecond)

	baselineTotal := sumGoroutines(baseline)
	growth := sumGoroutines(probeGoroutines()) - baselineTotal

	// Without the guard each probe leaves behind its own check plus a waiter, so 25 probes grow
	// the count by roughly 50. Only the probe's own goroutines are counted, so a connection another
	// test's retry loop happens to complete meanwhile cannot move the number; a couple of goroutines
	// of slack absorbs the rest.
	assert.LessOrEqual(t, growth, 5,
		"25 timed-out probes grew the goroutine count by %d; rounds are accumulating", growth)

	t.Logf("25 timed-out probes: goroutine growth %d (baseline %d)", growth, baselineTotal)
}

// scyllaDBWith installs a ScyllaDB mock whose HealthCheck runs check, and returns a counter of how
// many times it was called.
func scyllaDBWith(t *testing.T, c *Container, check func(ctx context.Context, call int32) (any, error)) *atomic.Int32 {
	t.Helper()

	calls := &atomic.Int32{}

	m := NewMockScyllaDB(gomock.NewController(t))
	m.EXPECT().HealthCheck(gomock.Any()).DoAndReturn(func(ctx context.Context) (any, error) {
		return check(ctx, calls.Add(1))
	}).AnyTimes()

	c.ScyllaDB = m

	return calls
}

// blockingScyllaDB installs a ScyllaDB mock whose HealthCheck ignores its context and blocks until
// the test ends.
func blockingScyllaDB(t *testing.T, c *Container) *atomic.Int32 {
	t.Helper()

	release := make(chan struct{})

	t.Cleanup(func() { close(release) })

	return scyllaDBWith(t, c, func(context.Context, int32) (any, error) {
		<-release

		return datasource.Health{Status: datasource.StatusUp}, nil
	})
}

// healthOf runs one health call and returns the aggregate status and the scylladb entry.
func healthOf(t *testing.T, c *Container) (status any, scylla datasource.Health) {
	t.Helper()

	result, ok := c.Health(t.Context()).(map[string]any)
	require.True(t, ok)

	scylla, ok = result[scyllaDBKey].(datasource.Health)
	require.True(t, ok, "the key must be in the body")

	return result["status"], scylla
}

// atOnce is the bound of a call that must not wait for a report-only check.
const atOnce = reportOnlyGrace / 2

// With no result yet the entry is PENDING, which never counts as DOWN and is not cached. Only the
// call that started the check waits for it, and only one check of the key is in flight.
func TestContainer_Health_ReportOnlyFirstCallPending(t *testing.T) {
	c := &Container{health: newHealthProbe(time.Minute, 0)}
	c.health.strict = true

	calls := blockingScyllaDB(t, c)

	start := time.Now()
	status, got := healthOf(t, c)

	assert.GreaterOrEqual(t, time.Since(start), reportOnlyGrace)
	assert.Less(t, time.Since(start), 4*reportOnlyGrace)
	assert.Equal(t, statusPending, got.Status)
	assert.Equal(t, "health check has not finished yet", got.Details["message"])
	assert.Equal(t, datasource.StatusUp, status)

	_, cached := c.health.get()
	assert.False(t, cached, "a PENDING round must not be cached")

	start = time.Now()
	_, got = healthOf(t, c)

	assert.Less(t, time.Since(start), atOnce, "a check is already in flight")
	assert.Equal(t, statusPending, got.Status)
	assert.EqualValues(t, 1, calls.Load())
}

// While a check of an earlier call is in flight, the last result is returned at once.
func TestContainer_Health_ReportOnlyHungReturnsLastResult(t *testing.T) {
	c := &Container{health: newHealthProbe(0, 0)}
	release := make(chan struct{})

	t.Cleanup(func() { close(release) })

	calls := scyllaDBWith(t, c, func(_ context.Context, call int32) (any, error) {
		if call > 1 {
			<-release
		}

		return datasource.Health{Status: datasource.StatusUp}, nil
	})

	_, got := healthOf(t, c)
	require.Equal(t, datasource.StatusUp, got.Status)

	// starts the check that hangs, and waits the grace for it
	_, got = healthOf(t, c)
	require.Equal(t, datasource.StatusUp, got.Status)

	start := time.Now()
	_, got = healthOf(t, c)

	assert.Less(t, time.Since(start), atOnce)
	assert.Equal(t, datasource.StatusUp, got.Status)
	assert.EqualValues(t, 2, calls.Load())
}

// Past HEALTH_DATASOURCE_TIMEOUT the entry is DOWN. The late return does not replace that, it only
// frees the key, and the next check is not waited for. Its result shows on a later call.
func TestContainer_Health_ReportOnlyTimeoutAndRecovery(t *testing.T) {
	c := &Container{health: newHealthProbe(0, 0)}
	c.health.strict = true
	c.health.datasourceTimeout = 100 * time.Millisecond

	first, second := make(chan struct{}), make(chan struct{})

	calls := scyllaDBWith(t, c, func(_ context.Context, call int32) (any, error) {
		switch call {
		case 1:
			<-first
		case 2:
			<-second
		}

		return datasource.Health{Status: datasource.StatusUp}, nil
	})

	status, got := healthOf(t, c)

	assert.Equal(t, datasource.StatusDown, got.Status)
	assert.Equal(t, "health check timed out after 100ms", got.Details[errorDetailKey])
	assert.Equal(t, datasource.StatusDegraded, status)

	close(first)

	// The late return frees the key, so a second check starts.
	require.Eventually(t, func() bool {
		_, got = healthOf(t, c)

		return calls.Load() == 2
	}, 5*time.Second, 10*time.Millisecond)

	assert.Equal(t, datasource.StatusDown, got.Status, "the late result must not replace the timeout")

	close(second)

	require.Eventually(t, func() bool {
		status, got = healthOf(t, c)

		return got.Status == datasource.StatusUp && status == datasource.StatusUp
	}, 5*time.Second, 10*time.Millisecond)
}

// A client that honors its context returns as the limit passes: that is stored as a timeout, so the
// next call does not wait for the backend again.
func TestContainer_Health_ReportOnlyContextAwareTimeout(t *testing.T) {
	c := &Container{health: newHealthProbe(0, 0)}
	c.health.datasourceTimeout = 700 * time.Millisecond

	scyllaDBWith(t, c, func(ctx context.Context, _ int32) (any, error) {
		<-ctx.Done()

		return nil, ctx.Err()
	})

	_, got := healthOf(t, c)
	require.Equal(t, statusPending, got.Status)

	require.Eventually(t, func() bool {
		_, got = healthOf(t, c)

		return got.Status == datasource.StatusDown
	}, 5*time.Second, 10*time.Millisecond)

	assert.Equal(t, "health check timed out after 700ms", got.Details[errorDetailKey])

	start := time.Now()
	_, got = healthOf(t, c)

	assert.Less(t, time.Since(start), atOnce, "the last check timed out")
	assert.Equal(t, datasource.StatusDown, got.Status)
}

// With no limit a hung check stays in flight, and no second one is started.
func TestContainer_Health_ReportOnlyNoLimit(t *testing.T) {
	c := &Container{health: newHealthProbe(0, 0)}
	c.health.datasourceTimeout = 0

	calls := blockingScyllaDB(t, c)

	for range 3 {
		_, got := healthOf(t, c)

		assert.Equal(t, statusPending, got.Status)
	}

	assert.EqualValues(t, 1, calls.Load())
}

// The round's own deadline (HEALTH_CHECK_TIMEOUT) ends the wait before the grace does, and PENDING
// does not change the status even when strict.
func TestContainer_Health_ReportOnlyRoundTimeout(t *testing.T) {
	c := &Container{health: newHealthProbe(0, 50*time.Millisecond)}
	c.health.strict = true

	blockingScyllaDB(t, c)

	start := time.Now()
	status, got := healthOf(t, c)

	assert.Less(t, time.Since(start), atOnce, "the round must not wait for the grace")
	assert.Equal(t, statusPending, got.Status)
	assert.Equal(t, datasource.StatusUp, status)
}

// The check keeps the caller's context values but not its cancellation.
func TestContainer_Health_ReportOnlyCheckSurvivesCallerCancellation(t *testing.T) {
	type key struct{}

	c := &Container{health: newHealthProbe(0, 0)}

	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "trace"))
	defer cancel()

	scyllaDBWith(t, c, func(checkCtx context.Context, _ int32) (any, error) {
		cancel()

		if checkCtx.Err() != nil || checkCtx.Value(key{}) != "trace" {
			return datasource.Health{Status: datasource.StatusDown}, errBackendDown
		}

		return datasource.Health{Status: datasource.StatusUp}, nil
	})

	result, ok := c.Health(ctx).(map[string]any)
	require.True(t, ok)

	assert.Equal(t, datasource.Health{Status: datasource.StatusUp}, result[scyllaDBKey])
}

// A check that panics or calls runtime.Goexit still produces a DOWN result and frees its key.
func TestContainer_Health_ReportOnlyCheckPanicAndGoexit(t *testing.T) {
	tests := map[string]func(){
		"panic":  func() { panic("boom") },
		"goexit": runtime.Goexit,
	}

	for name, exit := range tests {
		t.Run(name, func(t *testing.T) {
			c := &Container{health: newHealthProbe(0, 0)}
			c.health.datasourceTimeout = 0

			calls := scyllaDBWith(t, c, func(context.Context, int32) (any, error) {
				exit()

				return nil, nil
			})

			for range 2 {
				_, got := healthOf(t, c)

				assert.Equal(t, datasource.StatusDown, got.Status)
			}

			assert.EqualValues(t, 2, calls.Load())
		})
	}
}
