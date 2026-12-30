---
description: "GoFr ships built-in observability: structured JSON logs, OpenTelemetry traces, and Prometheus metrics from server start, with no extra configuration required."
nextjs:
  metadata:
    title: "Observability in GoFr — Logs, Traces, Metrics"
    description: "GoFr ships built-in observability: structured JSON logs, OpenTelemetry traces, and Prometheus metrics from server start, with no extra configuration required."
---

# Observability

GoFr, by default, manages observability in different ways once the server starts:

## Logs
Logs offer real-time information, providing valuable insights and immediate visibility into the ongoing state and activities of the system.
It helps in identifying errors, debugging and troubleshooting, monitor performance, analyzing application usage, communications etc.

GoFr logger allows customizing the log level, which provides flexibility to adjust logs based on specific needs.

Logs are generated only for events equal to or above the specified log level; by default, GoFr logs at _INFO_ level.
Log Level can be changed by setting the environment variable `LOG_LEVEL` value to _DEBUG, INFO, NOTICE, WARN, ERROR or FATAL_.

When the GoFr server runs, it prints a log for reading configs, database connection, requests, database queries, missing configs, etc.
They contain information such as request's correlation ID, status codes, request time, etc.

### Log Levels

#### DEBUG
This is the lowest priority level. It represents the most detailed/granular information.

**Note:** `DEBUG` logs should be enabled only in development or controlled troubleshooting scenarios.They are typically disabled in production environments due to performance overhead and security risks.


**Example**
```Go
ctx.Debug("Calc trace - Price:", 150, "Discount:", 0.2, "Tax Multiplier:", 1.05)
```

---
#### INFO
`INFO` Represents normal operational events during application execution and acts as the default logging level, ensuring baseline observability without excessive verbosity.



**Example**
```Go
ctx.Info("Application configuration loaded", "Source", "env")
```

---

#### NOTICE
A level higher than `INFO` but lower than `WARN`. It shares the same visual prominence as a Warning but implies a "normal" condition rather than a problem. In simple words, it's used for events that are normal but rare and significant.



**Example**
```Go
ctx.Notice("Configuration hot-reload triggered by system admin")
```

---
#### WARN
`WARN` should represent abnormal runtime conditions that indicate instability or degraded operation (retries, fallbacks, transient failures), not long-term code hygiene issues like deprecated API usage. If something would show up repeatedly in a healthy system, it shouldn’t be a `WARN`, otherwise the signal gets diluted and operators start ignoring it.



**Example**
```Go
ctx.Warn("Database connection timeout. Retrying...", "attempt", 1, "retry_after", "2s")
```

---

#### ERROR
Indicates a failure event. This level routes logs to `stderr` (Standard Error), ensuring visibility to error tracking tools.



**Example**
```Go
ctx.Error("DB Query Timeout: Analytics fetch failed.", "error", errors.New("query execution exceeded 3000ms"))
```

---

#### FATAL
The highest priority level. `FATAL` represents a critical system failures where the application cannot function. 

**Note:** `FATAL` terminates the process immediately and is intended only for startup-time failures, not runtime request handling.


**Example**
```Go
app.Logger().Fatal("Startup Failure: Mandatory SSL certificate missing.", "path", "/etc/certs/server.crt")
```

---
> **Note:** Performance & Log Volume.
>1. Early Exit Optimization: The logger implements an "Early Exit" strategy. If the incoming log level is lower than the configured `LOG_LEVEL`, the function returns immediately before performing any formatting or allocation.
>2. Locking Overhead: The terminal output utilizes a mutex lock to ensure thread safety.

---

{% figure src="/quick-start-logs.png" alt="Pretty Printed Logs" /%}



Logs are well-structured, they are of type JSON when exported to a file, such that they can be pushed to logging systems such as {% new-tab-link title="Loki" href="https://grafana.com/oss/loki/" /%}, Elasticsearch, etc.

An `error` argument whose type has no exported fields is written as its `Error()` text, so with `err := errors.New("disk full")`, `ctx.Error("save failed:", err)` produces `"message":["save failed:","disk full"]`. Errors made with `fmt.Errorf` and `errors.Join` are written the same way. An error type with exported fields, such as `*url.Error`, or one that implements `json.Marshaler` or `encoding.TextMarshaler`, keeps its JSON encoding. To log the text of such an error, pass `err.Error()`.

## Metrics

Metrics enable performance monitoring by providing insights into response times, latency, throughput, resource utilization, tracking CPU, memory, and disk I/O consumption across services, facilitating capacity planning and scalability efforts.

Metrics play a pivotal role in fault detection and troubleshooting, offering visibility into system behavior.

They are instrumental in measuring and meeting service-level agreements (SLAs) to ensure expected performance and reliability.

GoFr publishes metrics to port: _2121_ on _/metrics_ endpoint in Prometheus format.

### Default Metrics

{% table %}

- Name
- Type
- Description

---

- app_go_numGC
- gauge
- Number of completed Garbage Collector cycles

---

- app_go_routines
- gauge
- Number of Go routines running

---

- app_go_sys
- gauge
- Number of total bytes of memory

---

- app_sys_memory_alloc
- gauge
- Number of bytes allocated for heap objects

---

- app_sys_total_alloc
- gauge
- Number of cumulative bytes allocated for heap objects

---

- app_info
- gauge
- Number of instances running with info of app and framework

---

- app_http_response
- histogram
- Response time of HTTP requests in seconds

---

- app_http_service_response
- histogram
- Response time of HTTP service requests in seconds


---

- app_sql_open_connections
- gauge
- Number of open SQL connections

---

- app_sql_inUse_connections
- gauge
- Number of inUse SQL connections

---

- app_sql_stats
- histogram
- Response time of SQL queries in milliseconds

---

- app_redis_stats
- histogram
- Response time of Redis commands in microseconds

---

- app_file_stats
- histogram
- Response time of file-store operations in microseconds, labeled by `type` (the operation), `provider` (the store, such as `GCS`, `Azure` or `FTP`, also for reads and writes on an open file) and `status` (`SUCCESS`, `ERROR`, or `NOT_FOUND` when the object does not exist)

---

- app_redis_pool_hits
- gauge
- Cumulative number of times a free connection was found in the Redis pool. Label: `hostname`.

---

- app_redis_pool_misses
- gauge
- Cumulative number of times no free connection was found in the Redis pool, so a new one was dialed. Label: `hostname`.

---

- app_redis_pool_timeouts
- gauge
- Cumulative number of times waiting for a Redis pool connection timed out. Label: `hostname`.

---

- app_redis_pool_stale_conns
- gauge
- Cumulative number of stale connections removed from the Redis pool. Label: `hostname`.

---

- app_redis_open_connections
- gauge
- Number of connections in the Redis pool. Label: `hostname`.

---

- app_redis_idle_connections
- gauge
- Number of idle connections in the Redis pool. Label: `hostname`.

---

- app_pubsub_publish_total_count
- counter
- Number of total publish operations

---

- app_pubsub_publish_success_count
- counter
- Number of successful publish operations

---

- app_pubsub_subscribe_total_count
- counter
- Number of total subscribe operations

---

- app_pubsub_subscribe_success_count
- counter
- Number of successful subscribe operations

---

- app_http_retry_count
- counter
- Total number of retry events

---

- app_http_retry_wait_seconds
- histogram
- Time waited before each retry of an HTTP service call made with a `RetryConfig` that sets more than `MaxRetries`, in seconds

---

- app_http_retry_budget_exhausted_total
- counter
- Number of retries skipped because the HTTP service's retry budget was spent

---

- app_http_rate_limit_max_keys_exceeded_total
- counter
- Number of requests let through unlimited because the default in-memory rate limiter reached its `MaxKeys` limit

---

- app_http_circuit_breaker_state
- gauge
- Current state of the circuit breaker (0 for Closed, 1 for Open). Used for historical timeline visualization.

---

- app_graphql_operations_total
- counter
- Total number of GraphQL operations received. Labels: `operation_name`, `type`.

---

- app_graphql_error_total
- counter
- Total number of GraphQL operations that returned an error. Labels: `operation_name`, `type`.

---

- app_graphql_request_duration
- histogram
- Response time of GraphQL requests in seconds. Labels: `operation_name`, `type`, `status`.

---

- app_cron_job_total
- counter
- Total number of cron job executions. Label: `job`.

---

- app_cron_job_success
- counter
- Number of successful cron job executions. Label: `job`.

---

- app_cron_job_failures
- counter
- Number of failed cron job executions. Label: `job`.

---

- app_cron_job_duration
- histogram
- Duration of cron job execution in seconds. Label: `job`.

{% /table %}

The Redis pool metrics (`app_redis_pool_*`, `app_redis_open_connections`, `app_redis_idle_connections`) come from the primary Redis client only and are sampled every 10 seconds. The Redis Pub/Sub client (`PUBSUB_BACKEND=REDIS`) has its own connection pool, which is not covered. The hits, misses, timeouts and stale connections gauges hold cumulative totals since the client started, so graph them with `rate()` or `increase()`.

For example: When running the application locally, we can access the /metrics endpoint on port 2121 from: {% new-tab-link title="http://localhost:2121/metrics" href="http://localhost:2121/metrics" /%}

GoFr also supports creating {% new-tab-link newtab=false title="custom metrics" href="/docs/advanced-guide/publishing-custom-metrics" /%}.

### Disabling the Metrics Server

To disable the metrics server entirely, set the `METRICS_PORT` environment variable to `0`:

```dotenv
METRICS_PORT=0
```

### Limiting Metric Cardinality

Each metric instrument keeps a bounded number of distinct label sets per collection cycle; the remaining series
collapse into a single `otel.metric.overflow` series, protecting the backend from a cardinality explosion. The
limit is inclusive of that overflow slot, so a value of `n` keeps up to `n-1` real label sets. The default is
`2000`; override it with `METRICS_CARDINALITY_LIMIT` (set `0` or a negative value for unlimited):

```dotenv
METRICS_CARDINALITY_LIMIT=5000
```

HTTP metrics record a request that matches no route as `__unmatched__`. This covers scanner paths such as `/.env`
or `/wp-json`, and a known path called with a method it does not serve, which is answered 405. The raw path is in
the request log and in the trace.

Static files are recorded under their own path until each process has seen 500 distinct label sets, then as
`__unmatched__`. Set `METRICS_UNMATCHED_LIMIT` to lower that budget; `0` records every static file as
`__unmatched__` from the first one, while registered routes keep their own series:

```dotenv
METRICS_UNMATCHED_LIMIT=0
```

A route registered at `/` is a registered route and keeps its own series, with an empty `path` label. So does a
route registered with a path template, such as `/reports/{id}` serving `/reports/1.pdf`: its label is the template
whatever the file extension.

### Example Dashboard

These metrics can be easily consumed by monitoring systems like {% new-tab-link title="Prometheus" href="https://prometheus.io/" /%}
and visualized in dashboards using tools like {% new-tab-link title="Grafana" href="https://grafana.com/" /%}.

You can find the dashboard source in the {% new-tab-link title="GoFr repository" href="https://github.com/gofr-dev/gofr/tree/main/examples/http-server/docker/provisioning/dashboards/gofr-dashboard" /%}.

{% figure src="/metrics-dashboard.png" alt="Grafana Dashboard showing GoFr metrics including HTTP request rates,
response times, etc." caption="Example monitoring dashboard using GoFr's built-in metrics" /%}


## Tracing

{% new-tab-link title="Tracing" href="https://opentelemetry.io/docs/concepts/signals/#traces" /%} is a powerful tool for gaining insights into your application's behavior, identifying bottlenecks, and improving
system performance. A trace is a tree of spans. It is a collective of observable signals showing the path of work
through a system. A trace on its own is distinguishable by a `TraceID`.

In complex distributed systems, understanding how requests flow through the system is crucial for troubleshooting performance
issues and identifying bottlenecks. Traditional logging approaches often fall short, providing limited visibility into
the intricate interactions between components.



### Automated Tracing in GoFr

GoFr automatically exports traces for all requests and responses. GoFr uses
{% new-tab-link title="OpenTelemetry" href="https://opentelemetry.io/docs/concepts/what-is-opentelemetry/" /%} , a popular tracing framework, to
automatically add traces to all requests and responses.

**HTTP Span Names:**

Each HTTP request has a span named after its method and the path that was requested, for example
`GET /users/42`. Its `http.route` attribute has the route template, `/users/{id}`, so group by `http.route`
to see all requests to one route together. For a request that matches no route, which GoFr answers with 404,
`http.route` is `<unmatched>`, the same label the RBAC span uses.

For request rates, latency and error counts, use the built-in `app_http_response` histogram. Its `path` label
groups requests by route template. Using individual URLs as metric labels creates a new series for each ID.

The handler of a route runs inside a second span, `gofr-router`, of kind `SERVER`. It has the details of the
request and the response: method, path, client address, user agent, status code and body sizes, and it is
marked as an error when the status is 5xx. The query string is not recorded. An app without a trace exporter
records no spans, and passes on the sampling decision of its caller, or its own `TRACER_RATIO`, to the
services it calls.

**Automatic Correlation ID Propagation:**

When a request enters your GoFr application, GoFr automatically generates a correlation-ID `X-Correlation-ID` and adds it
to the response headers. This correlation ID is then propagated to all downstream requests. This means that user can track
a request as it travels through your distributed system by simply looking at the correlation ID in the request headers.

**Pub/Sub Tracing:**

Tracing automatically extends across pub/sub boundaries. Every `Publish` injects the active trace context into the outgoing message (Kafka headers, NATS headers, Google Pub/Sub / SQS attributes, etc.) and every `Subscribe` extracts it to start the consumer span as a child of the producer — so an `HTTP → publish → subscribe → publish → subscribe` flow shows up as one connected trace. See {% new-tab-link newtab=false title="Publisher Subscriber → Distributed Tracing" href="/docs/advanced-guide/using-publisher-subscriber#distributed-tracing" /%} for details.

### Configuration & Usage:

GoFr has support for following trace-exporters. Pick **one** — don't run all of them at once.

#### 1. [OpenTelemetry Protocol](https://opentelemetry.io/docs/specs/otlp/) (recommended):

OTLP over gRPC is the current OpenTelemetry standard and works with any OTLP-compatible backend (Jaeger 1.35+, Tempo, Honeycomb, the OpenTelemetry Collector, etc.).

Add OTLP configs in `.env` file, your `.env` will be updated to:

```dotenv
APP_NAME=test-service
HTTP_PORT=8000

REDIS_HOST=localhost
REDIS_PORT=2002
REDIS_PASSWORD=password

DB_HOST=localhost
DB_USER=root
DB_PASSWORD=root123
DB_NAME=test_db
DB_PORT=3306

# tracing configs
TRACE_EXPORTER=otlp
TRACER_URL=localhost:4317
TRACER_RATIO=1.0

LOG_LEVEL=DEBUG
```

> [!NOTE]
> `TRACER_RATIO=1.0` samples 100% of traces — convenient for local development so a single `curl` produces a visible trace. In production lower this (e.g. `0.05` for 5%) to keep export volume manageable.

> [!NOTE]
> Successful plain probes to `/.well-known/alive`, `/.well-known/health` and the metrics server's `/health` stay out of traces. With tracing enabled, a failed probe or a `DEGRADED` result produces a timed error span subject to `TRACER_RATIO`. A valid incoming `traceparent` keeps the caller's sampling decision. A sampled probe includes the downstream spans recorded in that context.
>
> GoFr filters successful `sql.conn.reset_session` spans from its export pipeline. Failed session resets, SQL queries and row processing remain visible on sampled traces.
>
> GoFr's Redis clients omit individual pool dial attempts. A failed command records its error on the command span. Framework health checks keep their connection checks quiet. Application calls to `PING` and `INFO` remain traceable.

#### 2. [Jaeger](https://www.jaegertracing.io/):

To see the traces, install Jaeger image using the following Docker command:

```bash
docker run -d --name jaeger \
	-e COLLECTOR_OTLP_ENABLED=true \
	-p 16686:16686 \
	-p 14317:4317 \
	-p 14318:4318 \
	jaegertracing/all-in-one:1.41
```

Add Jaeger Tracer configs in `.env` file, your `.env` will be updated to:
```dotenv
# ... no change in other env variables

# tracing configs
TRACE_EXPORTER=jaeger
TRACER_URL=localhost:14317
TRACER_RATIO=1.0
```

Open {% new-tab-link title="jaeger" href="http://localhost:16686/trace/" /%} and search by TraceID (correlationID) to see the trace.
{% figure src="/jaeger-traces.png" alt="Jaeger traces" /%}

#### 3. [Zipkin](https://zipkin.io/) (legacy):

> [!NOTE]
> `TRACE_EXPORTER=zipkin` is deprecated and will be removed in a future release. Zipkin v2.24+ supports OTLP natively — prefer the OTLP exporter above. The Zipkin exporter remains for users on older Zipkin servers.

To see the traces install zipkin image using the following Docker command:

```bash
docker run --name gofr-zipkin -p 2005:9411 -d openzipkin/zipkin:latest
```

Add Tracer configs in `.env` file:

```dotenv
# ... no change in other env variables

# tracing configs
TRACE_EXPORTER=zipkin
TRACER_URL=http://localhost:2005/api/v2/spans
TRACER_RATIO=1.0
```

Open {% new-tab-link title="zipkin" href="http://localhost:2005/zipkin/" /%} and search by TraceID (correlationID) to see the trace.
{% figure src="/quick-start-trace.png" alt="Zipkin traces" /%}



#### 4. [Google Cloud Trace](https://cloud.google.com/trace) (keyless):

Exports spans straight to Google Cloud's Telemetry (OTLP) API — no key file and no Collector
sidecar. Authentication uses Application Default Credentials, so on Cloud Run, GKE or GCE the
attached service account is enough. The exporter lives in its own module, enabled by a blank import:

```go
import _ "gofr.dev/pkg/gofr/traces/exporters/gcp"
```

```dotenv
# ... no change in other env variables

# tracing configs
TRACE_EXPORTER=gcp
TRACER_RATIO=1.0
# TRACER_URL is optional; it defaults to telemetry.googleapis.com:443
```

Grant the workload's service account `roles/telemetry.tracesWriter` on the project receiving the
spans — the least-privilege predefined role carrying `telemetry.traces.write`, which is what
`telemetry.googleapis.com` checks. Locally, run `gcloud auth application-default login` and set
`GOOGLE_CLOUD_PROJECT`, since a user credential carries no project.

`TRACER_URL` must be a schemeless `host:port` for `gcp`; a scheme is rejected at startup.

See `examples/using-gcp-traces` for a full Cloud Run deployment.

#### 5. [GoFr Tracer](https://tracer.gofr.dev/):

GoFr tracer is GoFr's own custom trace exporter as well as collector. Users can search a trace by its TraceID (correlationID)
in GoFr's own tracer service, available anywhere, anytime.

Add GoFr Tracer configs in `.env` file, your .env will be updated to
```dotenv
# ... no change in other env variables

# tracing configs
TRACE_EXPORTER=gofr
TRACER_RATIO=0.1
```

> [!NOTE]
> `TRACER_RATIO` refers to the proportion of traces that are exported through sampling. It ranges between 0 and 1. By default, this ratio is set to 1, meaning all traces are exported.
>
> Open {% new-tab-link title="gofr-tracer" href="https://tracer.gofr.dev/" /%} and search by TraceID (correlationID) to see the trace.


### Custom Authentication Headers

Many observability platforms require custom headers for authentication. GoFr supports this through the `TRACER_HEADERS` configuration, which accepts comma-separated `key=value` pairs following the OpenTelemetry standard format.

#### Usage Examples

**Single Header:**
```dotenv
# Honeycomb
TRACER_HEADERS="X-Honeycomb-Team=your_api_key"
```

**Multiple Headers:**
```dotenv
# Grafana Cloud with multiple headers
TRACER_HEADERS="Authorization=Basic base64encodedcreds,X-Scope-OrgID=tenant-1"
```

```dotenv
# API key with special characters
TRACER_HEADERS="X-Api-Key=secret123,Authorization=Bearer token"
```

####  Configuration Example

Here's an example for sending traces to Grafana Cloud with authentication:

```dotenv
APP_NAME=my-service

# Grafana Cloud OTLP endpoint with authentication
TRACE_EXPORTER=otlp
TRACER_URL=https://otlp-gateway-prod-us-east-0.grafana.net:443
TRACER_HEADERS="Authorization=Basic dXNlcm5hbWU6cGFzc3dvcmQ=,X-Scope-OrgID=123456"
TRACER_RATIO=1.0
```
