package container

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"

	"go.opentelemetry.io/otel/trace"

	"gofr.dev/pkg/gofr/datasource"
	"gofr.dev/pkg/gofr/internal/untraced"
)

// Keys under which each backend reports into the health map. They are the field names of the
// health response body, so renaming one breaks every consumer parsing it.
const (
	sqlKey    = "sql"
	redisKey  = "redis"
	pubsubKey = "pubsub"
	llmKey    = "llm"

	mongoKey         = "mongo"
	cassandraKey     = "cassandra"
	clickHouseKey    = "clickHouse"
	kvStoreKey       = "kv-store"
	dgraphKey        = "dgraph"
	openTSDBKey      = "opentsdb"
	elasticsearchKey = "elasticsearch"
	oracleKey        = "oracle"
	couchbaseKey     = "couchbase"
	influxKey        = "influx"
	scyllaDBKey      = "scylladb"
	surrealDBKey     = "surrealdb"
	arangoDBKey      = "arangodb"
)

// aggregateKeyCount is how many keys appHealth adds on top of the per-backend ones: name and
// version. Only the snapshot buffer size depends on it.
const aggregateKeyCount = 2

// errorDetailKey is the key under which a health detail carries its failure reason, matching the
// spelling datasources already use in their own Health details.
const errorDetailKey = "error"

// statusPending is reported for a report-only datasource whose first check has not finished. It
// never counts as DOWN.
const statusPending = "PENDING"

// healthSingleflightKey names the single in-flight round of checks. There is only ever one, so the
// key is a constant; it exists only because singleflight is keyed by design.
const healthSingleflightKey = "health"

// Health probes every configured backend and returns the aggregate as a map[string]any.
//
// The checks run concurrently, so the call takes as long as the slowest backend rather than the sum
// of all of them. Concurrent calls are collapsed into one round of checks, so probe traffic cannot
// stampede a slow backend, and the result is cached for HEALTH_CACHE_TTL when that is configured.
//
// The returned map is a fresh one, so adding, removing or replacing keys cannot disturb the cached
// result or another caller holding it. The values inside are shared, not copied — reading them is
// safe from any number of callers, writing through one is not, and nothing in GoFr does.
func (c *Container) Health(ctx context.Context) any {
	if c.health == nil {
		// A Container built without Create — a zero value, or a test double — has no cache and no
		// singleflight to share. The checks themselves still run, unbounded, as they always have,
		// and WithoutCancel keeps a disconnecting caller from turning them into a partial result.
		healthMap, _ := c.runHealthChecks(context.WithoutCancel(ctx), 0)

		return healthMap
	}

	if cached, ok := c.health.get(); ok {
		return cloneHealth(cached)
	}

	// context.WithoutCancel: one round of checks is shared by every caller waiting on the
	// singleflight, so whichever caller happens to lead must not cancel the work the others are
	// waiting on by disconnecting. Values — trace and correlation ids — still propagate.
	res, _, _ := c.health.group.Do(healthSingleflightKey, func() (any, error) {
		if cached, ok := c.health.get(); ok {
			return cached, nil
		}

		if !c.health.beginRound() {
			// A previous round timed out and its checks are still running against a backend that
			// has not answered. Report that rather than piling a second set of checks onto it.
			return c.stalledHealth(), nil
		}

		healthMap, complete := c.runHealthChecks(context.WithoutCancel(ctx), c.health.timeout)

		// A partial result is never cached: the backends that did not answer are unknown, not healthy.
		if complete {
			c.health.set(healthMap)
		}

		return healthMap, nil
	})

	healthMap, _ := res.(map[string]any)

	return cloneHealth(healthMap)
}

// runHealthChecks fans out to every configured backend and waits for them. It reports whether the
// result may be cached: every check finished and none is PENDING. When the timeout elapses first,
// every backend that had not answered by then is in the map as DOWN with the context error, so the
// operator can see which one was slow.
//
// It releases the round claim that Health took with beginRound — split deliberately, because only
// this function knows when the abandoned checks are done, and releasing at the timeout is what the
// guard exists to prevent. The one other caller, Health's no-probe path, has a nil probe, so the
// release is a no-op there rather than a claim it never took.
func (c *Container) runHealthChecks(ctx context.Context, timeout time.Duration) (healthMap map[string]any, complete bool) {
	// A direct Health call has no HTTP probe to own its dependency spans.
	// Keep the checks together and report one failure for the whole round.
	// A request or job with an existing trace keeps its sampling decision.
	var standaloneStart time.Time

	if !trace.SpanContextFromContext(ctx).IsValid() && !untraced.Skipped(ctx) {
		standaloneStart = time.Now()
		ctx = untraced.Skip(ctx)
	}

	if timeout > 0 {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	collector := &healthCollector{results: make(map[string]any)}

	var wg sync.WaitGroup

	c.checkPrimaryDatasources(ctx, collector, &wg)
	c.checkExternalDatasources(ctx, collector, &wg)
	c.checkServices(ctx, collector, &wg)

	// The report-only checks have their own group, so a slow one can never make the round count as
	// incomplete (which would report DEGRADED) while HEALTH_CHECK_STRICT is off. They
	// wait for reportOnlyGrace at most, and no longer than ctx, so waiting for them below is short.
	var reportOnly sync.WaitGroup

	c.checkReportOnlyDatasources(ctx, collector, &reportOnly)

	complete, finished := waitForChecks(ctx, &wg)

	reportOnly.Wait()

	c.releaseRound(complete, finished)

	var timedOut error
	if !complete {
		timedOut = ctx.Err()
	}

	healthMap, downCount, unanswered := collector.snapshot(timedOut)

	if unanswered > 0 && c.Logger != nil {
		c.Logger.Warnf("health check timed out after %s, %d backend(s) had not answered", timeout, unanswered)
	}

	c.appHealth(healthMap, downCount)

	if downCount > 0 && !standaloneStart.IsZero() {
		untraced.CheckFailed("gofr.health", standaloneStart)
	}

	return healthMap, complete && !collector.hasUnfinished()
}

// releaseRound releases the round claim that Health took with beginRound, once every check is done.
func (c *Container) releaseRound(complete bool, finished <-chan struct{}) {
	if complete {
		c.health.endRound()

		return
	}

	// The abandoned checks are still writing into the collector, so the round is not over even
	// though this caller is done with it. Release it only once they finish, which is what keeps
	// the next probe from starting a second set against the same hung backend. This rides the
	// waiter waitForChecks already started rather than blocking on the same WaitGroup twice.
	go func() {
		<-finished
		c.health.endRound()
	}()
}

// waitForChecks blocks until every check has finished or until ctx is done, and reports which of the
// two happened. It returns the moment ctx is done, so a probe never outlasts HEALTH_CHECK_TIMEOUT.
// Datasources whose health check honors its context are canceled by the same deadline and return
// promptly; once every outstanding check has returned, the next round probes afresh instead of
// reporting a stalled one. Checks that cannot be canceled -- the health methods of SQL,
// Redis and PubSub take no context, and some datasources ignore the one they get -- are abandoned
// rather than canceled and keep writing into the collector afterwards, which is why only a
// snapshot ever leaves it.
// On a timeout it also returns a channel closed when those abandoned checks eventually do finish,
// so the caller can release the round claim then rather than starting a second goroutine of its own
// to wait for the same WaitGroup. It is nil whenever there is nothing left to wait for.
func waitForChecks(ctx context.Context, wg *sync.WaitGroup) (complete bool, finished <-chan struct{}) {
	if ctx.Done() == nil {
		// Nothing can interrupt this round, which is the case whenever no timeout is configured —
		// the default. Wait for it directly rather than making the common path pay for a goroutine
		// and a channel that only the timeout path can use.
		wg.Wait()

		return true, nil
	}

	done := make(chan struct{})

	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return true, nil
	case <-ctx.Done():
		return false, done
	}
}

func (c *Container) checkPrimaryDatasources(ctx context.Context, collector *healthCollector, wg *sync.WaitGroup) {
	if !isNil(c.SQL) {
		runCheck(wg, collector, sqlKey, func() {
			health := c.SQL.HealthCheck()
			collector.record(sqlKey, health, health.Status == datasource.StatusDown)
		})
	}

	if !isNil(c.Redis) {
		runCheck(wg, collector, redisKey, func() {
			health := c.Redis.HealthCheck()
			collector.record(redisKey, health, health.Status == datasource.StatusDown)
		})
	}

	// isNil, not a plain != nil: the pub/sub constructors assign the result of
	// google.New or kafka.New straight into this interface, and those return a
	// TYPED nil when they reject an incomplete config. A typed nil in an interface
	// is not equal to nil, so a plain check admits it and the Health call below
	// runs on a nil receiver. SQL and Redis above already use isNil for the same
	// reason; this guard was the odd one out.
	//
	// runCheck recovers, so this was never a crash here -- it surfaced as a
	// "pubsub": DOWN entry reading "health check panicked", which put the whole
	// app into DEGRADED over a dependency it does not have. The crash is on the
	// GetSubscriber path, where App.Subscribe's errgroup has no recover.
	if !isNil(c.PubSub) {
		runCheck(wg, collector, pubsubKey, func() {
			health := c.PubSub.Health()
			collector.record(pubsubKey, health, health.Status == datasource.StatusDown)
		})
	}

	for name, model := range c.llmModels {
		key := llmKey
		if name != "" {
			key = llmKey + "_" + name
		}

		runCheck(wg, collector, key, func() {
			health := model.HealthCheck(ctx)
			collector.record(key, health, health.Status == datasource.StatusDown)
		})
	}
}

func (c *Container) checkExternalDatasources(ctx context.Context, collector *healthCollector, wg *sync.WaitGroup) {
	datasources := map[string]interface {
		HealthCheck(context.Context) (any, error)
	}{
		mongoKey:         c.Mongo,
		cassandraKey:     c.Cassandra,
		clickHouseKey:    c.Clickhouse,
		kvStoreKey:       c.KVStore,
		dgraphKey:        c.DGraph,
		openTSDBKey:      c.OpenTSDB,
		elasticsearchKey: c.Elasticsearch,
		oracleKey:        c.Oracle,
		couchbaseKey:     c.Couchbase,
		influxKey:        c.InfluxDB,
	}

	for name, ds := range datasources {
		if isNil(ds) {
			continue
		}

		runCheck(wg, collector, name, func() {
			health, err := ds.HealthCheck(ctx)
			collector.record(name, health, err != nil)
		})
	}
}

// healthMarkerKey is the private context key marking a context created by reportOnlyCheck, so the
// default expectations in NewMockContainer can match only the framework's own probe.
type healthMarkerKey struct{}

// checkReportOnlyDatasources probes ScyllaDB, SurrealDB and ArangoDB. They are reported in the body
// like every other datasource, but a DOWN only changes the overall status when HEALTH_CHECK_STRICT
// is true, so adding them does not change the status or HTTP code existing apps already have.
func (c *Container) checkReportOnlyDatasources(ctx context.Context, collector *healthCollector, wg *sync.WaitGroup) {
	datasources := map[string]HealthChecker{
		scyllaDBKey:  c.ScyllaDB,
		surrealDBKey: c.SurrealDB,
		arangoDBKey:  c.ArangoDB,
	}

	for name, ds := range datasources {
		if isNil(ds) {
			continue
		}

		runCheck(wg, collector, name, func() {
			health, down, pending := c.reportOnlyCheck(ctx, name, ds)
			if pending {
				collector.markUnfinished()
			}

			collector.record(name, health, down && c.health.isStrict())
		})
	}
}

// reportOnlyCheck returns the result to report for one datasource, and whether it is DOWN.
//
// The check runs in the background and the probe keeps its result. The call waits at most
// reportOnlyGrace (or less, if the round's HEALTH_CHECK_TIMEOUT comes first) for the check it
// started, and not at all if an earlier check is still in flight or the last one timed out. It then
// returns the last result, or PENDING (pending true) if there is none yet.
func (c *Container) reportOnlyCheck(ctx context.Context, key string, ds HealthChecker) (health any, down, pending bool) {
	if c.health == nil {
		health, down = c.blockingCheck(ctx, ds)

		return health, down, false
	}

	if run, wait := c.health.startCheck(key); run != nil {
		c.startBackgroundCheck(ctx, run, ds)

		if wait {
			grace := time.NewTimer(reportOnlyGrace)
			defer grace.Stop()

			select {
			case <-run.answered:
			case <-grace.C:
			case <-ctx.Done():
			}
		}
	}

	health, down, stored := c.health.lastResult(key)
	if !stored {
		return datasource.Health{
			Status:  statusPending,
			Details: map[string]any{"message": "health check has not finished yet"},
		}, false, true
	}

	return health, down, false
}

// startBackgroundCheck runs a check that neither the caller nor the round can cancel: it keeps the
// context's values and is bounded only by HEALTH_DATASOURCE_TIMEOUT.
func (c *Container) startBackgroundCheck(ctx context.Context, run *checkRun, ds HealthChecker) {
	limit := c.health.datasourceLimit()
	checkCtx := context.WithValue(context.WithoutCancel(ctx), healthMarkerKey{}, true)
	cancel := context.CancelFunc(func() {})
	stopTimer := func() bool { return false }

	if limit > 0 {
		checkCtx, cancel = context.WithTimeout(checkCtx, limit)
		stopTimer = time.AfterFunc(limit, func() { c.health.expireCheck(run, limit) }).Stop
	}

	detachCheck(checkCtx, ds, func(health any, down bool) {
		// A client that honors its context returns as the limit passes, possibly before the
		// timer has run. That is a timeout too.
		if errors.Is(checkCtx.Err(), context.DeadlineExceeded) {
			c.health.expireCheck(run, limit)
		}

		stopTimer()
		cancel()
		c.health.finishCheck(run, health, down)
	})
}

// blockingCheck is the check of a Container without a probe, which has nowhere to keep a result: it
// waits for the answer, up to the default limit.
func (c *Container) blockingCheck(ctx context.Context, ds HealthChecker) (health any, down bool) {
	limit := c.health.datasourceLimit()

	checkCtx, cancel := context.WithTimeout(context.WithValue(ctx, healthMarkerKey{}, true), limit)
	defer cancel()

	type result struct {
		health any
		down   bool
	}

	// Buffered, so a check abandoned at the limit can still deliver and exit.
	done := make(chan result, 1)

	detachCheck(checkCtx, ds, func(health any, down bool) { done <- result{health, down} })

	timer := time.NewTimer(limit)
	defer timer.Stop()

	select {
	case res := <-done:
		return res.health, res.down
	case <-timer.C:
		return timedOutHealth(limit), true
	}
}

// detachCheck runs ds.HealthCheck on its own goroutine and hands its result to deliver.
//
// One deferred function owns the exit, so a result is always delivered. It also covers a panic (this
// goroutine is outside runCheck's recover, so a panicking driver would take the process down) and
// runtime.Goexit, which a mock's Fatalf calls on a non-test goroutine and which would otherwise
// leave the key in flight forever.
func detachCheck(ctx context.Context, ds HealthChecker, deliver func(health any, down bool)) {
	go func() {
		var (
			health   any
			err      error
			returned bool
		)

		defer func() {
			switch r := recover(); {
			case r != nil:
				deliver(downHealth(fmt.Sprintf("health check panicked: %v", r)), true)
			case !returned:
				deliver(downHealth("health check did not return a result"), true)
			case health == nil && err != nil:
				deliver(downHealth(err.Error()), true)
			default:
				deliver(health, err != nil)
			}
		}()

		health, err = ds.HealthCheck(ctx)
		returned = true
	}()
}

func timedOutHealth(limit time.Duration) datasource.Health {
	return downHealth(fmt.Sprintf("health check timed out after %s", limit))
}

func downHealth(reason string) datasource.Health {
	return datasource.Health{
		Status:  datasource.StatusDown,
		Details: map[string]any{errorDetailKey: reason},
	}
}

func (c *Container) checkServices(ctx context.Context, collector *healthCollector, wg *sync.WaitGroup) {
	for name, svc := range c.Services {
		runCheck(wg, collector, name, func() {
			health := svc.HealthCheck(ctx)
			collector.record(name, health, health.Status == datasource.StatusDown)
		})
	}
}

// runCheck runs one backend check on its own goroutine, registered with wg.
//
// The recover is load-bearing, not defensive habit. When these checks ran inline they were under
// the panic-recovery middleware of whichever handler called Health, so a driver that panicked cost
// one request; from a goroutine of our own the same panic takes the process down with it. A backend
// that panics is reported DOWN, which is what it is.
func runCheck(wg *sync.WaitGroup, collector *healthCollector, name string, check func()) {
	wg.Add(1)
	collector.expect(name)

	go func() {
		defer wg.Done()

		defer func() {
			if r := recover(); r != nil {
				collector.record(name, datasource.Health{
					Status:  datasource.StatusDown,
					Details: map[string]any{errorDetailKey: fmt.Sprintf("health check panicked: %v", r)},
				}, true)
			}
		}()

		check()
	}()
}

// healthCollector gathers the results of the concurrent checks. Everything is guarded by mu because
// a check abandoned at a timeout keeps writing here after the caller has taken its snapshot.
type healthCollector struct {
	mu        sync.Mutex
	results   map[string]any
	pending   map[string]struct{} // checks started and not yet recorded
	downCount int
	// unfinished is set when a report-only check is PENDING.
	unfinished bool
}

func (h *healthCollector) markUnfinished() {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.unfinished = true
}

func (h *healthCollector) hasUnfinished() bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.unfinished
}

// expect registers a check that has been started, so a snapshot can tell which ones are still out.
func (h *healthCollector) expect(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.pending == nil {
		h.pending = make(map[string]struct{})
	}

	h.pending[name] = struct{}{}
}

func (h *healthCollector) record(name string, result any, down bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.results[name] = result
	delete(h.pending, name)

	if down {
		h.downCount++
	}
}

// snapshot copies what has been recorded so far. The copy is what leaves the collector; the
// collector's own map stays private to whichever checks are still writing into it.
//
// A non-nil timedOut means the round was abandoned: every check that has not recorded yet is added to
// the copy as DOWN with that error, in the same shape as a check that panicked, and counted in
// downCount. unanswered is how many were added. The placeholder lives only in the copy, so a check
// that finishes later records into the collector and is picked up by the next round, not this one.
func (h *healthCollector) snapshot(timedOut error) (results map[string]any, downCount, unanswered int) {
	h.mu.Lock()
	defer h.mu.Unlock()

	results = make(map[string]any, len(h.results)+len(h.pending)+aggregateKeyCount)
	for name, result := range h.results {
		results[name] = result
	}

	downCount = h.downCount

	if timedOut == nil {
		return results, downCount, 0
	}

	for name := range h.pending {
		results[name] = datasource.Health{
			Status:  datasource.StatusDown,
			Details: map[string]any{errorDetailKey: timedOut.Error()},
		}
		downCount++
		unanswered++
	}

	return results, downCount, unanswered
}

// cloneHealth copies the health map so that neither the cached result nor a result shared between
// singleflight waiters can be re-keyed by one caller underneath another.
//
// The copy is one level deep, which is the level that matters: the map is what a caller is liable to
// add to. The values stay shared — some are pointers, and each datasource decides its own type, so
// copying them would mean a type switch that silently stops copying whatever is added next.
func cloneHealth(healthMap map[string]any) map[string]any {
	out := make(map[string]any, len(healthMap))
	for name, result := range healthMap {
		out[name] = result
	}

	return out
}

// appHealth writes the aggregate keys onto the map. The "status" key is read back out by
// healthHandler in package gofr, which serves it as the entire public body — renaming it here means
// changing that reader too.
func (c *Container) appHealth(healthMap map[string]any, downCount int) {
	healthMap["name"] = c.GetAppName()
	healthMap["version"] = c.GetAppVersion()

	if downCount == 0 {
		healthMap["status"] = datasource.StatusUp
	} else {
		healthMap["status"] = datasource.StatusDegraded
	}
}

// isNil reports whether i is absent: either an unset interface, or an interface
// holding a nil pointer.
//
// The Kind check is not optional. reflect.Value.IsNil PANICS on a value whose
// kind cannot be nil, and a datasource field can legitimately hold one:
// App.AddPubSub, App.AddMongo and the rest take an interface, so a caller whose
// implementation has value receivers can hand over a struct rather than a
// pointer -- ordinary Go, and nothing in the signature discourages it. The
// unguarded IsNil panicked on that, and Container.Close reaches it from the
// shutdown goroutine in startShutdownHandler, which has no recover.
//
// Anything not nillable is present by definition, so it reports false.
func isNil(i any) bool {
	val := reflect.ValueOf(i)
	if !val.IsValid() {
		return true
	}

	//nolint:exhaustive // the default is the point: every kind that cannot be nil is present.
	switch val.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface,
		reflect.Map, reflect.Pointer, reflect.Slice, reflect.UnsafePointer:
		return val.IsNil()
	default:
		return false
	}
}

// stalledHealth is the body returned while a previous round's checks are still outstanding. It
// carries no per-backend keys: what those backends are doing is exactly what is unknown, and
// reporting the last round's values would present stale results as fresh ones.
func (c *Container) stalledHealth() map[string]any {
	healthMap := make(map[string]any, aggregateKeyCount+1)

	// downCount is 1 rather than 0 so the aggregate is DEGRADED: the app is serving, but at least
	// one dependency has not answered within the timeout.
	c.appHealth(healthMap, 1)

	return healthMap
}
