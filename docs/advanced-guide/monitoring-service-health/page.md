---
description: "Health checks in GoFr probe each service's status and dependencies, helping detect failures, prevent cascades, and route traffic in distributed systems."
nextjs:
  metadata:
    title: "Monitoring Service Health in GoFr — Health Checks"
    description: "Health checks in GoFr probe each service's status and dependencies, helping detect failures, prevent cascades, and route traffic in distributed systems."
---

# Monitoring Service Health

Health check in microservices refers to a mechanism or process implemented within each service to assess its operational status
and readiness to handle requests. It involves regularly querying the service to determine if it is functioning correctly,
typically by evaluating its responsiveness and ability to perform essential tasks. Health checks play a critical role in ensuring service availability,
detecting failures, preventing cascading issues, and facilitating effective traffic routing in distributed systems.

## GoFr by default registers two endpoints which are:

### 1. Aliveness - /.well-known/alive

It is an endpoint which returns the following response with a 200 status code, when the service is UP.

```json
{
  "data": {
    "status": "UP"
  }
}
```

It is also used when state of {% new-tab-link newtab=false title="circuit breaker" href="/docs/advanced-guide/circuit-breaker" /%} is open.

To override this endpoint, pass the following option while registering HTTP Service:
```go
&service.HealthConfig{
			HealthEndpoint: "breeds",
		}
```

### 2. Health-Check - /.well-known/health

It is an unauthenticated endpoint that reports an **aggregate status** for the application. It
aggregates the health of every registered datasource and service into a single status and returns
**only** the application `name` and that aggregate `status` — `UP` when all dependencies are healthy,
`DEGRADED` when one or more are down.

Note that the endpoint answers `200` in both cases: a `DEGRADED` aggregate does **not** produce a
non-2xx response, so a probe wired directly to the status code will always see the service as ready.
A caller that wants to act on degradation must read the `status` field itself, or register a
[readiness check](#controlling-readiness-with-a-readiness-check) so the endpoint answers `503` when
the service is not ready to serve traffic.

To avoid leaking infrastructure details on an unauthenticated port, this endpoint intentionally does
**not** expose per-dependency information (hosts, ports, database/keyspace/bucket names, connection
pool stats, usernames, or raw error strings). The detailed map is served instead at `GET /health`
on the metrics server — see below.

> **Changed response shape:** this endpoint previously returned the full per-dependency map. It now
> returns `{name, status}` only. The HTTP status code is unchanged (`200`), so existing readiness
> probes keep working; anything parsing the body for dependency details must be updated. The
> framework `version` field is also gone — it is exactly what an attacker enumerating known CVEs
> wants from an unauthenticated endpoint, so dropping it is part of the fix, but it is also the
> field most likely to be on an existing dashboard.

Sample response when the service is ready (HTTP 200):
```json
{
  "data": {
    "name": "sample-service",
    "status": "UP"
  }
}
```

#### Controlling readiness with a readiness check

By default the endpoint always responds with HTTP `200` (existing probes keep working unchanged).
To hold a pod out of service until it can actually serve traffic, register a readiness check:

```go
type ReadinessCheck func(ctx *gofr.Context) error

func (a *App) AddReadinessCheck(check ReadinessCheck, opts ...ReadinessOption)
func ReplaceFrameworkChecks() ReadinessOption
```

Return `nil` when ready, any error when not — in which case the endpoint answers `503` and
Kubernetes stops routing traffic to the pod. The error is logged, never written to the response:
the endpoint is unauthenticated and must not leak dependency details.

Checks accumulate, so two independent modules can each register one; they are evaluated in
registration order and the first not-ready verdict wins.

The check receives the probe request's context, which is canceled when the probe is abandoned —
`readinessProbe.timeoutSeconds` is small, so a slower check is abandoned on every probe. A check
that waits on anything must select on `ctx.Done()` or pass `ctx` down to whatever it calls;
otherwise it leaks a goroutine per probe for the life of the pod.

##### Requiring GoFr's checks in addition to your own

This is the default: GoFr's own verdict on every registered datasource and service is evaluated
first, and your check runs only if it passes. Because the check is a closure it can probe
dependencies GoFr never registered — a datasource you opened yourself, a third-party SDK client, an
in-process warm-up flag:

```go
package main

import (
	"database/sql"
	"errors"
	"sync/atomic"

	_ "github.com/lib/pq" // driver for the app-managed datasource below

	"gofr.dev/pkg/gofr"
)

// cacheWarm is flipped once the in-process cache has been populated.
var cacheWarm atomic.Bool

var errCacheNotWarm = errors.New("cache not warm")

func main() {
	app := gofr.New()

	// A downstream HTTP dependency — already covered by GoFr's own checks, which gate readiness
	// before the check below is called.
	app.AddHTTPService("payment", "https://payment.internal")

	// An external datasource the app connects to itself: GoFr's container has no handle on it,
	// so readiness can only account for it through a check that captures it.
	licenseDB := openLicenseStore(app)

	app.AddReadinessCheck(func(ctx *gofr.Context) error {
		if err := licenseDB.PingContext(ctx); err != nil {
			return err
		}

		if !cacheWarm.Load() {
			return errCacheNotWarm
		}

		return nil
	})

	app.Run()
}

// openLicenseStore connects to a datasource the application manages directly, outside GoFr.
func openLicenseStore(app *gofr.App) *sql.DB {
	db, err := sql.Open("postgres", app.Config.Get("LICENSE_DB_DSN"))
	if err != nil {
		app.Logger().Fatalf("license store: %v", err)
	}

	return db
}
```

##### Replacing GoFr's verdict

Pass `gofr.ReplaceFrameworkChecks()` and readiness is exactly what your checks say. This is what
readiness that is a *relationship between* dependencies needs, which a conjunction of independently
evaluated checks cannot express. For example, when the service can serve from either backing store:

```go
app.AddReadinessCheck(func(ctx *gofr.Context) error {
	if redisUp(ctx) || sqlUp(ctx) {
		return nil
	}

	return errNoBackingStore
}, gofr.ReplaceFrameworkChecks())
```

The same shape narrows readiness when only one of several registered datasources is critical:

```go
app.AddReadinessCheck(func(ctx *gofr.Context) error {
	if h := ctx.SQL.HealthCheck(); h == nil || h.Status != "UP" {
		return errors.New("postgres not reachable")
	}

	return nil
}, gofr.ReplaceFrameworkChecks())
```

The option is a property of readiness as a whole, not of one registration: passing it on any single
`AddReadinessCheck` call turns framework gating off for the endpoint, and GoFr says which mode is in
force at startup rather than leaving it to be inferred from a call site.

Because GoFr then knows its own checks no longer decide anything, it **skips the datasource sweep
entirely** — a probe costs only what your checks cost. That matters when a dependency is slow or
hanging, which is exactly when the sweep is expensive and the readiness probe earns its keep:
`readinessProbe.timeoutSeconds` is small (the
[Kubernetes guide](/docs/guides/deploying-to-kubernetes) ships `2`), so a check that disclaims those
dependencies should not be timed out by them.

A check that wants GoFr's verdict as one input among others — tolerating `DEGRADED` during a warm-up
window, or requiring it only when its own dependency is also down — can ask for it explicitly:

```go
app.AddReadinessCheck(func(ctx *gofr.Context) error {
	if err := gofr.FrameworkReadiness(ctx); err != nil && time.Since(started) > warmup {
		return err
	}

	return nil
}, gofr.ReplaceFrameworkChecks())
```

`gofr.FrameworkReadiness` returns `nil` when every registered datasource and service is up, and
otherwise an error naming the aggregate status only — never the per-dependency detail behind it, so
a check that returns it unchanged still cannot leak anything to the unauthenticated response. It
runs a full datasource sweep, so call it at most once per probe — and never from a default-mode
check, where GoFr has already run that sweep before the check and calling it again roughly doubles
the probe's cost.

##### What you see at startup and at runtime

When a check is registered, GoFr says so at startup — including which of the two policies is in
force, so a `503` from this endpoint, or a `200` with a dependency down, is never a surprise about
where the verdict came from:

```
INFO  readiness: 1 app check(s) registered - framework checks: enabled, evaluated before the app checks
INFO  readiness: 2 app check(s) registered - framework checks: replaced by the app checks
```

A readiness check is served only when GoFr starts the HTTP server — that is, when the app registers
at least one HTTP route or has a `static/` directory. An app that registers a readiness check but
has neither (a gRPC-only or cron-only app, or a pure-metrics app) starts no HTTP server, so
`/.well-known/health` is never served. GoFr logs a single `WARN` at startup that names the mismatch,
so the unreachable endpoint is not a silent surprise:

```
WARN  readiness: 1 app check(s) registered, but the HTTP server will not start - no route was registered and no static/ directory exists, so /.well-known/health is unreachable. Register at least one HTTP route.
```

A not-ready result responds `503` with `{"error":{"message":"DOWN"}}`. The reason — the error your
check returned — is logged at `WARN`, not `ERROR`: a `503` here is expected during startup and
rolling deploys, and Kubernetes probes it repeatedly.

The **request log** is a separate line and is keyed off the status code alone, so it reports every
probe `503` at `ERROR`. During a rolling deploy that is a burst of `ERROR`-level lines for an
expected condition, which a level-keyed alert will pick up. Set `LOG_DISABLE_PROBES=true` to silence
the request log for `/.well-known/health` and `/.well-known/alive`; the `WARN` line carrying the
reason is unaffected.

##### Readiness does not propagate to GoFr callers

`AddReadinessCheck` gates the load balancer, and nothing else. When another GoFr application depends
on this one through `AddHTTPService`, its dependency check probes `/.well-known/alive`, not
`/.well-known/health` — so a caller reports this service `UP` even while its readiness check is
answering `503`.

That is deliberate: `/.well-known/alive` answers immediately, whereas `/.well-known/health` runs the
callee's own dependency sweep, which would make every caller re-run its downstream's sweep and
report as down any downstream slower than the health-check timeout — while it is serving traffic
normally. Readiness is a signal for the orchestrator routing traffic to this pod, not for
application-level dependency checks.

### 3. Detailed health map - /health on the metrics server

Ops tooling that needs the full per-dependency map can scrape `GET /health` (or `HEAD`) on `METRICS_PORT`
(default `2121`), next to `/metrics` and `/debug/pprof`:

```json
{
  "name": "sample-service",
  "version": "v1.0.0",
  "status": "UP",
  "sql": { "...": "..." }
}
```

Each configured backend reports under its own key: `sql`, `redis`, `pubsub`, `mongo`, `cassandra`,
`clickHouse`, `kv-store`, `dgraph`, `opentsdb`, `elasticsearch`, `oracle`, `couchbase`, `influx`,
`scylladb`, `surrealdb`, `arangodb`, `llm` (or `llm_<name>` for a named model), and each HTTP service by its
name. If any key reports `DOWN`, the aggregate `status` is `DEGRADED`, except for `scylladb`, `surrealdb`
and `arangodb` unless `HEALTH_CHECK_STRICT=true` (below).

`scylladb`, `surrealdb` and `arangodb` are report-only by default: a `DOWN` from them, whatever its cause
(an error, a timeout or a panic), shows in the body but never changes the aggregate `status` or the HTTP
code of `/.well-known/health`. Set `HEALTH_CHECK_STRICT=true` to count them like every other datasource, so
a `DOWN` makes the app `DEGRADED`.

The checks of these three also run in the background, so a hung backend does not slow down the health
endpoint. A health call starts a check unless one is already running, and waits at most 500 ms for it (less if
`HEALTH_CHECK_TIMEOUT` comes first). If the check has not finished by then, the body shows the last result.
While an earlier check is still running, or if the last one timed out, the call does not wait at all. A
healthy backend therefore always reports a fresh result, and a hung one delays at most one call by 500 ms.

Before the first check has finished there is no result, and the key reports `PENDING`, with details saying
the check has not finished. `PENDING` never counts as `DOWN`, also with `HEALTH_CHECK_STRICT=true`, and a
body holding it is not stored in the `HEALTH_CACHE_TTL` cache.

Each background check has its own time limit, `HEALTH_DATASOURCE_TIMEOUT` (default `5s`). The limit cannot
be turned off, so a hung backend is not left showing its last result: `0`, `disabled`, a negative or an
unparsable value is logged and the default is kept. A check that exceeds the limit reports `DOWN` with
`health check timed out after <limit>`, and no new check of that datasource starts until it returns.
Cancelling the health request does not cancel the check.

`HEALTH_CHECK_TIMEOUT` still bounds how long a probe waits, but does not cancel these three checks. For
every other datasource, probes have no time limit unless you set `HEALTH_CHECK_TIMEOUT`; set it so an
unresponsive datasource cannot hang the health endpoint.

In unit tests, `container.NewMockContainer` answers the `scylladb`, `surrealdb` and `arangodb` checks with `UP`
by default, so an existing test that calls `Health` keeps passing. To make one of them report differently,
replace its mock after `NewMockContainer`, for example `c.ScyllaDB = container.NewMockScyllaDB(ctrl)`, and
set your own expectation on it.

> **Migrating from the old public map:** `/.well-known/health` used to wrap the map as
> `{"data": {...}}`. This endpoint returns it bare, so tooling that read `data.<backend>` must
> read `<backend>` at the top level.

It always answers `200`, whatever the aggregate `status` — read the `status` field itself to act
on degradation. Readiness checks registered with `AddReadinessCheck` do not apply here: they gate
the public endpoint only, so this one is a report, not a probe target. Setting `METRICS_PORT=0`
disables the metrics server entirely, this endpoint with it.

The path is `/health`, not `/.well-known/health`, on purpose. `/.well-known/` is the public, standard
location that probes and load balancers look for on the application port. The metrics port is internal
and uses its own short paths (`/metrics`, `/debug/pprof`). The two never share a port, and the framework
registers no `/health` route on `HTTP_PORT`, so the detailed map is not reachable from the application port.

A round of checks runs the health check of every configured datasource and service, so it costs a
round trip per dependency — unlike `/metrics` next to it, which only reads counters. Concurrent
requests share one round. While `HEALTH_CACHE_TTL` is unset, this endpoint also serves each result
for `5s`, so the scrape rate does not set the check rate; inside that window a backend that has
just failed still reads `UP`, and a recovered one still reads `DOWN`. The public
`/.well-known/health` endpoint has no such default and keeps checking on every request.

Set `HEALTH_CACHE_TTL` to choose the window for both endpoints, or to `0` to turn caching off on
both. Set `HEALTH_CHECK_TIMEOUT` to bound a round against a backend that does not answer; it is
unset by default.

> **Note:** "private" here means *not exposed through ingress*, identical to `/debug/pprof`'s
> current guarantee — the metrics server binds all interfaces, so the boundary is network
> policy, not loopback. Keep this port out of public ingress exactly as you would `/metrics`.

## Related production guides

- **Deploying to Kubernetes**: [Wire `/.well-known/alive` into liveness/readiness probes](/docs/guides/deploying-to-kubernetes) — make Kubernetes act on the health information GoFr exposes.
