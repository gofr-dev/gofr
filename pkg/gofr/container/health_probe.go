package container

import (
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// healthProbe owns everything the health endpoint needs beyond the datasources themselves: the TTL
// cache, the singleflight that collapses concurrent probes into one round of checks, and the bound
// on how long that round may take.
//
// It hangs off Container behind a pointer deliberately, and every method tolerates a nil receiver.
// Container is copied by value on a supported path — injectContainer in package gofr sets a
// container.Container field on a user's gRPC server struct — so a mutex may not live in Container
// itself, and a Container built without Create has no probe at all.
//
// Caching is off unless HEALTH_CACHE_TTL is set. Serving a health body up to a TTL old is a trade an
// operator opts into: inside that window a recovered backend still reports DOWN, and one that has
// just failed still reports UP.
type healthProbe struct {
	// Set once by newHealthProbe and never written again, so get and set read ttl before taking
	// the lock. Making the TTL reloadable at runtime means moving it below and locking those reads.
	group   singleflight.Group
	timeout time.Duration
	ttl     time.Duration

	// strict and datasourceTimeout configure the report-only datasources (see
	// checkReportOnlyDatasources). They are set before the probe is shared and never written again,
	// so they are read without the lock like ttl and timeout.
	strict            bool
	datasourceTimeout time.Duration

	// Guarded by mu.
	mu         sync.RWMutex
	result     map[string]any
	storedAt   time.Time
	running    bool
	reportOnly map[string]*reportOnlyState
}

// reportOnlyState is what the probe keeps for one report-only datasource between calls. It is
// guarded by healthProbe.mu.
type reportOnlyState struct {
	health   any
	down     bool
	stored   bool // health and down hold a result
	timedOut bool // the last check ran past its time limit
	inFlight bool
}

// checkRun is one background check of a report-only datasource.
type checkRun struct {
	state    *reportOnlyState
	answered chan struct{} // closed once the run has stored a result
	settled  bool          // guarded by healthProbe.mu
}

// isStrict reports whether a DOWN from a report-only datasource changes the overall status.
func (p *healthProbe) isStrict() bool {
	return p != nil && p.strict
}

// datasourceLimit is the time one report-only check may take; zero means no limit.
func (p *healthProbe) datasourceLimit() time.Duration {
	if p == nil {
		return defaultDatasourceTimeout
	}

	return p.datasourceTimeout
}

// startCheck claims the single in-flight slot of one report-only datasource. The run is nil if the
// previous check of that key has not returned yet: a check can outlive its time limit (ArangoDB
// ignores its context), so without this guard every probe would leak one more goroutine against the
// same hung backend. wait is false if the last check timed out, so a hung backend is not waited for
// again. The probe must not be nil.
func (p *healthProbe) startCheck(key string) (run *checkRun, wait bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	state := p.reportOnly[key]
	if state == nil {
		if p.reportOnly == nil {
			p.reportOnly = make(map[string]*reportOnlyState)
		}

		state = &reportOnlyState{}
		p.reportOnly[key] = state
	}

	if state.inFlight {
		return nil, false
	}

	state.inFlight = true

	return &checkRun{state: state, answered: make(chan struct{})}, !state.timedOut
}

// expireCheck stores the timeout of a run that has not returned within its limit. The key stays in
// flight until finishCheck.
func (p *healthProbe) expireCheck(run *checkRun, limit time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if !run.settled {
		run.settle(timedOutHealth(limit), true, true)
	}
}

// finishCheck frees the key once the check has really returned, and stores its result unless the
// timeout of this run is already stored.
func (p *healthProbe) finishCheck(run *checkRun, health any, down bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	run.state.inFlight = false

	if !run.settled {
		run.settle(health, down, false)
	}
}

// settle stores the result of a run and wakes its waiter. The caller holds healthProbe.mu.
func (r *checkRun) settle(health any, down, timedOut bool) {
	r.state.health, r.state.down, r.state.timedOut = health, down, timedOut
	r.state.stored = true
	r.settled = true

	close(r.answered)
}

// lastResult returns the last stored result of a key; stored is false if there is none yet.
func (p *healthProbe) lastResult(key string) (health any, down, stored bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()

	state := p.reportOnly[key]
	if state == nil {
		return nil, false, false
	}

	return state.health, state.down, state.stored
}

// beginRound reports whether a fresh round of checks may start, and claims the round if so.
//
// It returns false only after a timeout: the leader abandons the outstanding checks rather than
// canceling them — SQL, Redis and PubSub health methods take no context — and singleflight
// releases its key as soon as that leader returns. Without this guard the next probe would start a
// second set of goroutines against the same unanswering backend, and under Kubernetes probe traffic
// that is one more leaked goroutine every probe interval, indefinitely.
func (p *healthProbe) beginRound() bool {
	if p == nil {
		return true
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.running {
		return false
	}

	p.running = true

	return true
}

// endRound releases the claim taken by beginRound. After a timeout it must not be called until the
// abandoned checks have actually finished, or the guard would let a second set start anyway.
func (p *healthProbe) endRound() {
	if p == nil {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	p.running = false
}

// newHealthProbe returns a probe with the given cache TTL and per-round timeout. Zero disables
// either one; a disabled cache is a working cache that never hits, not an absent one.
func newHealthProbe(ttl, timeout time.Duration) *healthProbe {
	if ttl < 0 {
		ttl = 0
	}

	if timeout < 0 {
		timeout = 0
	}

	return &healthProbe{ttl: ttl, timeout: timeout, datasourceTimeout: defaultDatasourceTimeout}
}

// get returns the stored map itself rather than a copy. Container.Health is its only caller and
// clones before the result leaves the package; nothing else may read from it.
func (p *healthProbe) get() (map[string]any, bool) {
	if p == nil || p.ttl == 0 {
		return nil, false
	}

	p.mu.RLock()
	defer p.mu.RUnlock()

	if p.result == nil || time.Since(p.storedAt) > p.ttl {
		return nil, false
	}

	return p.result, true
}

func (p *healthProbe) set(result map[string]any) {
	if p == nil || p.ttl == 0 {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	p.result = result
	p.storedAt = time.Now()
}

func (p *healthProbe) clear() {
	if p == nil {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	p.result = nil
}
