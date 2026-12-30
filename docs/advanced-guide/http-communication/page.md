---
description: "Call other services from a GoFr handler with AddHTTPService. The instrumented client adds traces, metrics, retries, and circuit breakers to outbound HTTP calls."
nextjs:
  metadata:
    title: "Inter-Service HTTP in GoFr — AddHTTPService Client"
    description: "Call other services from a GoFr handler with AddHTTPService. The instrumented client adds traces, metrics, retries, and circuit breakers to outbound HTTP calls."
---

# Inter-Service HTTP Calls

GoFr promotes microservice architecture and to facilitate the same, it provides the support to initialize HTTP services
at application level using `AddHTTPService()` method.

Support for inter-service HTTP calls provide the following benefits:
1. Access to the methods from container - GET, PUT, POST, PATCH, DELETE, QUERY.
2. Logs and traces for the request.
3. {% new-tab-link newtab=false title="Circuit breaking" href="/docs/advanced-guide/circuit-breaker" /%} for enhanced resilience and fault tolerance.
4. {% new-tab-link newtab=false title="Custom Health Check" href="/docs/advanced-guide/monitoring-service-health" /%} Endpoints

## Usage

### Registering a simple HTTP Service

GoFr allows registering a new HTTP service using the application method `AddHTTPService()`.
It takes in a service name and service address argument to register the dependent service at application level.
Registration of multiple dependent services is quite easier, which is a common use case in a microservice architecture.

> The services instances are maintained by the container.

Other provided options can be added additionally to coat the basic HTTP client with features like circuit-breaker and
custom health check and add to the functionality of the HTTP service.
As many options as required can be added. Options are applied in the order given, and each option wraps the ones
registered before it, so the order changes behavior: `ConnectionPoolConfig` goes first, and see [Retries](#retries)
and the [circuit breaker guide](/docs/advanced-guide/circuit-breaker) for the order of retries and the breaker.

> Service names are to be kept unique to one service.

```go
app.AddHTTPService(<service_name>, <service_address>)
```

#### Example
```go
package main

import (
	"gofr.dev/pkg/gofr"
)

func main() {
	// Create a new application
	app := gofr.New()

	// register a payment service which is hosted at http://localhost:9000
	app.AddHTTPService("payment", "http://localhost:9000")

	app.GET("/customer", Customer)

	// Run the application
	app.Run()
}
```

### Accessing HTTP Service in handler

The HTTP service client is accessible anywhere from `gofr.Context` that gets passed on from the handler.
Using the `GetHTTPService` method with the service name that was given at the time of registering the service,
the client can be retrieved as shown below:

```go
svc := ctx.GetHTTPService(<service_name>)
```

#### Available Methods
The HTTP service client provides methods for making requests to downstream services:

- `Get(ctx, path, queryParams)`

- `Post(ctx, path, queryParams, body)`

- `Put(ctx, path, queryParams, body)`

- `Patch(ctx, path, queryParams, body)`

- `Delete(ctx, path, body)`

- `Query(ctx, path, queryParams, body)`

**For scenarios requiring custom header propagation (authentication, multi-tenancy, user identity propagation), use the `WithHeaders` variants:**

- `GetWithHeaders(ctx, path, queryParams, headers)`

- `PostWithHeaders(ctx, path, queryParams, body, headers)`

- `PutWithHeaders(ctx, path, queryParams, body, headers)`

- `PatchWithHeaders(ctx, path, queryParams, body, headers)`

- `DeleteWithHeaders(ctx, path, body, headers)`

- `QueryWithHeaders(ctx, path, queryParams, body, headers)`

> **QUERY** (RFC 10008) is a safe, idempotent method that carries the query in the
> request body — bridging the gap between GET (no body) and POST (not safe/idempotent).
> Like GET, QUERY calls are wrapped by the circuit-breaker and retry options when configured.

```go
func Customer(ctx *gofr.Context) (any, error) {
	// Get the payment service client
	paymentSvc := ctx.GetHTTPService("payment")

	// Use the Get method to call the GET /user endpoint of payments service
	// `path` may start with `/` or not; the address and path are joined with one `/`, and a trailing `/`
	// on the path is dropped unless the path carries a query.
	resp, err := paymentSvc.Get(ctx, "user", nil)
	if err != nil {
		return nil, err
	}

	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	return string(body), nil
}

// For microservice patterns involving authentication (ex: JWT Token Forwarding), use WithHeaders methods to forward custom headers.
func GatewayHandler(ctx *gofr.Context) (any, error) {
	authInfo := ctx.GetAuthInfo()
	claims := authInfo.GetClaims()

	userID, _ := claims.GetSubject()

	headers := map[string]string{
		"X-User-ID": userID,
	}

	userSvc := ctx.GetHTTPService("user-service")
	resp, err := userSvc.GetWithHeaders(ctx, "api/user/profile", nil, headers)
	if err != nil {
		return nil, err
	}

	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	return string(body), nil
}
```

### Additional Configurational Options

GoFr provides its user with additional configurational options while registering HTTP service for communication. These are:

- **ConnectionPoolConfig** - This option allows the user to configure HTTP connection pool settings to optimize performance for high-frequency requests. The default Go HTTP client has `MaxIdleConnsPerHost: 2`, which is often insufficient for microservices making frequent requests to the same host. This configuration allows customizing:
  - `MaxIdleConns`: Maximum idle connections across all hosts. If not explicitly set (0), a default of 100 will be used.
  - `MaxIdleConnsPerHost`: Maximum idle connections per host (critical for performance). If set to 0, Go's DefaultMaxIdleConnsPerHost (2) will be used. Negative values will cause validation error.
  - `IdleConnTimeout`: How long to keep idle connections alive. If not explicitly set (0), a default of 90 seconds will be used.

  **Important**: `ConnectionPoolConfig` must be applied **first** when using multiple options, as it needs access to the underlying HTTP client transport.

> The auth options below look for an existing `Authorization` (or `X-API-KEY`) header without regard to letter case, so a call that already sets `authorization` gets the "already exists" error rather than a second header (for OAuth and file-token auth, only when the value is non-empty; an empty value is replaced). Two keys in one map that differ only in case are not supported.

- **APIKeyConfig** - This option allows the user to set the `API-Key` Based authentication as the default auth for downstream HTTP Service.

  Redirects are followed, up to the same limit of 10 that `net/http` applies. The key is sent only to the host it was configured for and to that host's subdomains; it is dropped when a redirect goes to any other host, or when it downgrades from `https` to `http`. It follows the rule `net/http` applies to the `Authorization` header, with one difference: `Authorization` is still sent on an `https` to `http` hop to the same host while the api key is dropped there. As with `Authorization`, the drop is sticky: once a hop leaves the original host the key is not sent again, even if a later redirect points back at it.
  Headers set with `DefaultHeaders` are not covered by this rule: an `X-Auth-Token` set there is still forwarded to the redirect target. A service whose upstream redirects to a host that needs the key should register that host as its own service with its own `APIKeyConfig`, for example `app.AddHTTPService("eu", "https://eu.example.com", apiKey)`, so each key stays bound to the host it belongs to.
- **BasicAuthConfig** - This option allows the user to set basic auth (username and password) as the default auth for downstream HTTP Service.

**Important:** The password must be base64 encoded in your configuration/environment variables. GoFr will decode it internally before creating the Authorization header.


**Example:**
```bash
# Generate base64 encoded password
echo -n "your-password" | base64
# Output: eW91ci1wYXNzd29yZA==
```

- **OAuthConfig** - This option allows the user to add `OAuth` as default auth for downstream HTTP Service. The access token is cached and reused until it is close to expiring, so a new one is not requested on every call. Concurrent requests share a single token grant, and a failed grant is not cached so it is retried on the next call. The configuration is read once, when the service is registered.
- **FileTokenAuthConfig** - This option reads a bearer token from a file and refreshes it periodically, injecting an `Authorization: Bearer <token>` header on every outgoing call. It is intended for Kubernetes projected service account tokens, which are rotated on disk. See [File-Based Token Authentication](#file-based-token-authentication) below.
- **CircuitBreakerConfig** - This option allows the user to configure the GoFr Circuit Breaker's `threshold` and `interval` for the failing downstream HTTP Service calls. If the number of consecutive failing calls exceeds the threshold the circuit breaker will automatically be enabled.
- **DefaultHeaders** - This option allows the user to set some default headers that will be propagated to the downstream HTTP Service every time it is being called. Header names are matched without regard to letter case, and a default header replaces a call header of the same name.
- **HealthConfig** - This option allows the user to add the `HealthEndpoint` along with `Timeout` to enable and perform the timely health checks for downstream HTTP Service.
- **RetryConfig** - This option allows the user to add the maximum number of retry count before returning error if any downstream HTTP Service fails. Retries are triggered for network errors and status codes **> 500** (e.g., 503 Service Unavailable). HTTP 500 is not retried. Retries stop as soon as the caller's context is canceled or past its deadline -- including a deadline that passes while an attempt is already on the wire -- and the error of the attempt it ended is returned. A `MaxRetries` of `0` or less makes a single attempt. Optional fields add waits between attempts (backoff with jitter), honor `Retry-After`, retry only methods that are safe to repeat, bound each attempt, and cap retries with a budget. See [Retries](#retries) below.
- **RateLimiterConfig** -  This option allows the user to configure rate limiting for downstream service calls using token bucket algorithm. It controls the request rate to prevent overwhelming dependent services and supports both in-memory and Redis-based implementations. A path that does not parse as a URL (for example one with a bad percent escape such as `%zz`) returns the URL parse error (a `*url.Error`), as the service does without `RateLimiterConfig`, and does not use a token.

**Rate Limiter Store: Customization**
GoFr allows you to use a custom rate limiter store by implementing the RateLimiterStore interface. This enables integration with any backend (e.g., Redis, database, or custom logic)

**Interface:**

```go
type RateLimiterStore interface {
	Allow(ctx context.Context, key string, config RateLimiterConfig) (allowed bool, retryAfter time.Duration, err error)
	StartCleanup(ctx context.Context)
	StopCleanup()
}
```

**Rate limit key**
By default each call is counted under the service's scheme and host, including any explicit port (for example `https://catfact.ninja` or `http://orders:8000`; `:443` is a different key from none), whatever the position of `RateLimiterConfig` among GoFr's options. Services on the same scheme, host and port share one bucket when they share a store. Set `KeyFunc` to key differently.

#### Usage:

```go
rc := redis.NewClient(a.Config, a.Logger(), a.Metrics())

a.AddHTTPService("cat-facts", "https://catfact.ninja",
	// ConnectionPoolConfig must be applied FIRST
	&service.ConnectionPoolConfig{
		MaxIdleConns:        100,              // Maximum idle connections across all hosts
		MaxIdleConnsPerHost: 20,               // Maximum idle connections per host (increased from default 2)
		IdleConnTimeout:     90 * time.Second, // Keep connections alive for 90 seconds
	},

	// Other options can follow in any order
	service.NewAPIKeyConfig("some-random-key"),
	service.NewBasicAuthConfig("username", "password"),

	&service.CircuitBreakerConfig{
		Threshold: 4,
		Interval:  1 * time.Second,
	},

	&service.DefaultHeaders{Headers: map[string]string{"key": "value"}},

	&service.HealthConfig{
		HealthEndpoint: "breeds",
	},
	service.NewOAuthConfig("clientID", "clientSecret",
		"https://tokenurl.com", nil, nil, 0),

	&service.RetryConfig{
		MaxRetries: 5,
	},

	&service.RateLimiterConfig{
		Requests: 5,
		Window:   time.Minute,
		Burst:    10,
		Store:    service.NewRedisRateLimiterStore(rc), // Skip this field to use in-memory store
	},
)
```

**Best Practices:**
- For distributed systems: It is strongly recommended to use Redis-based store (`NewRedisRateLimiterStore`) to ensure consistent rate limiting across multiple instances of your application.
- For single-instance applications: The default in-memory store (`NewLocalRateLimiterStore`) is sufficient and provides better performance.
- Rate configuration: Set Burst higher than Requests to allow short traffic bursts while maintaining average rate limits.
- Low rates: `Requests` is counted per `Window` and may work out to less than one request per second. `Requests: 5, Window: time.Minute` refills one token every 12 seconds, with both the in-memory and the Redis store.
- Invalid rates: a zero, negative, NaN, `+Inf` or too large (`math.MaxInt` or more) `Requests` is treated as invalid and falls back to the default of 60 requests per window, and a zero or negative `Window` falls back to one minute. This differs from the server-side rate limiter middleware, where `+Inf` means unlimited.

### Retries

A `RetryConfig` with only `MaxRetries` set retries immediately, replays every method, and has no limit on load. When an upstream is slow or overloaded, every caller in a fleet then retries at once, which keeps it overloaded. The optional fields below are for that case. Each one's zero value keeps the plain behavior, so an existing `RetryConfig` is unchanged until a field is set.

> **Warning:** the fields are independent. Setting only `Backoff` still replays a `POST` and still does not retry a 429. A safe setup also sets `Methods` and `RetryOn: service.StandardRetryable`, as below.

```go
a.AddHTTPService("orders", "https://orders.example.com",
	// Each option wraps the ones registered before it. Registering the circuit breaker BEFORE the
	// retries puts it inside them: every attempt is counted by the breaker, and an open breaker
	// stops the retries.
	&service.CircuitBreakerConfig{Threshold: 4, Interval: time.Second},

	&service.RetryConfig{
		MaxRetries: 3,
		// Only methods that are safe to send twice; a POST or PATCH is retried only with an Idempotency-Key.
		Methods:           []string{http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPut, http.MethodDelete, "QUERY"},
		RetryOn:           service.StandardRetryable,
		Backoff:           &service.ExponentialBackoff{Base: 100 * time.Millisecond, Max: 2 * time.Second},
		RespectRetryAfter: true,
		PerAttemptTimeout: 2 * time.Second,
		Budget:            &service.RetryBudget{Ratio: 0.2, MinPerSecond: 10},
	},
)
```

| Field | Default (zero value) | Meaning |
|---|---|---|
| `MaxRetries` | `0`: no retry | Retries after the first attempt. `0` or less makes a single attempt. |
| `Backoff` | `nil`: no wait | The wait before retry `n` (`n` = 1 for the first retry). `ConstantBackoff{Delay}` waits the same each time. `ExponentialBackoff{Base, Max, Multiplier}` waits a random time between 0 and `min(Max, Base × Multiplier^(n-1))` ("full jitter"); `Multiplier` defaults to 2. |
| `RetryOn` | `nil`: any error, or a status above 500 | Decides whether a result is retried. `service.StandardRetryable` retries network errors (including timeouts, such as an attempt cut off by `PerAttemptTimeout`), a `RateLimitError`, and the statuses 408, 429, 502, 503 and 504. It never retries 500, 501 or 505. A custom rule can call `StandardRetryable` and add to it. |
| `RespectRetryAfter` | `false` | Wait for the server's `Retry-After` (seconds or an HTTP date) on a 429 or 503, and for `RetryAfter` of a `RateLimitError` from `RateLimiterConfig`, instead of the backoff. |
| `MaxRetryAfter` | `30s` | The longest `Retry-After` that is honored; a longer one is cut to this. Used only when `RespectRetryAfter` is set. |
| `Methods` | `nil`: every method | Methods that are always retried. When set, a request with any other method is sent once, unless it carries the idempotency key header. An empty list (`[]string{}`) retries only requests that carry the header. |
| `IdempotencyKeyHeader` | `Idempotency-Key` | Used only when `Methods` is set. A request carrying this header with a non-empty value is retried whatever its method (for example a `POST`), since the server can use the key to drop the duplicate. |
| `PerAttemptTimeout` | `0`: none | The longest one attempt may wait for the response headers. An attempt that takes longer is abandoned and retried. Reading the body of a successful response is not limited; reading a response before a retry is (a body that stalls is given up, so the retry is not held up). Without `PerAttemptTimeout`, only the caller's context bounds that read: an upstream that stalls a response body holds the call until the context ends, so set it whenever the caller's context has no deadline. An attempt that no retry would follow is never cut off: the last attempt, every attempt of a request that is never retried (such as a `POST` without an idempotency key, when `Methods` is set), and an attempt whose timeout finds that `RetryOn` does not retry a timeout, the budget is spent, or the caller's deadline has no room for another attempt. Cutting such an attempt off would report a timeout for a request the server may still complete; it runs until the server answers or the caller's context ends. |
| `Budget` | `nil`: unlimited | Caps retries per service to `Ratio` × first attempts plus `MinPerSecond` per second, counted over `TTL` (default 10s). `TTL` is counted in whole seconds, rounded up: a `TTL` of 300ms counts as 1s. When the budget is spent, the last result is returned without retrying. A retry is taken from the budget before its wait, so concurrent calls never all wait for the one retry left; a wait cut short by the caller's context gives it back. A negative or NaN `Ratio` counts as `0`. A budget with both `Ratio` and `MinPerSecond` left at `0`, such as `&service.RetryBudget{}`, uses `Ratio` 0.2 and `MinPerSecond` 10. To make no retries, leave `MaxRetries` at `0`. |

**Setting any field besides `MaxRetries` also switches three behaviors at once.** `MaxRetryAfter` and `IdempotencyKeyHeader` do not count on their own: they only qualify `RespectRetryAfter` and `Methods`. A `RetryConfig` with only `MaxRetries` set keeps them as they always were: `app_http_retry_count{service}` is counted after each retry that fails, an open circuit breaker (`ErrCircuitOpen`) is retried, and a retry is made whatever time the caller's deadline leaves. Once any other field is set, retries are counted and recorded as in step 5 below, an open circuit breaker is never retried, and a retry is skipped when the caller's deadline has no room for it (step 3). For example, adding only `Budget` to an existing `RetryConfig{MaxRetries: 3}` adds the `reason` label to its retry metric.

How a call proceeds when any field besides `MaxRetries` is set:

1. When `Methods` is set, a request is retried only if its method is in `Methods` or it carries the idempotency key header. So with the list above, `POST` and `PATCH` are sent once unless they carry `Idempotency-Key`. Pass the key per request with `PostWithHeaders`/`PatchWithHeaders`, a new value for each operation. Do not set it in `DefaultHeaders`: one fixed key on every request would make the server treat unrelated requests as duplicates of the first.
2. Before each retry, it waits for `Retry-After` (when `RespectRetryAfter` is set and the server sent one) or for the backoff.
3. If the wait would end after the caller's context deadline (or, when `PerAttemptTimeout` is set, would leave less than one full attempt before it), or the context ends during the wait, it stops and returns the last result, with its body still readable. (While it waits, a small body is held in memory so its connection can go back to the pool.) With `PerAttemptTimeout` set, a body that stalls while it is read before the wait is cut off after `PerAttemptTimeout`: reading the returned body then gives the bytes that arrived, followed by an error.
4. An open circuit breaker (`ErrCircuitOpen`) and the caller's own canceled or expired context are never retried, even when a custom `RetryOn` returns `true`.
5. Every retry increments `app_http_retry_count` with a `reason` label (`status_5xx`, `status_429`, `status_408`, `network`, `attempt_timeout`, or `status_other` for any other status a custom `RetryOn` retries), records the wait in `app_http_retry_wait_seconds`, adds an `http.retry` event to the caller's span, and is logged at debug level. A retry refused by the budget increments `app_http_retry_budget_exhausted_total` instead.

### File-Based Token Authentication

`FileTokenAuthConfig` (in `gofr.dev/pkg/gofr/service`) authenticates outgoing
HTTP calls with a bearer token read from a file, re-reading it on a configurable
interval so rotated tokens are picked up without restarting the process. The common
use case is a Kubernetes [projected service account token](https://kubernetes.io/docs/tasks/configure-pod-container/configure-service-account/#serviceaccount-token-volume-projection),
mounted by default at `/var/run/secrets/kubernetes.io/serviceaccount/token`.

The constructor is zero-config for the common K8s case — `service.NewFileTokenAuthConfig()`
reads from the default mount path and refreshes every 30s. Override either via
functional options: `service.WithTokenFilePath(path)` and
`service.WithRefreshInterval(d)`. The logger used to report background refresh
failures at WARN level is injected automatically by `AddHTTPService` — you do
not have to plumb it through. The cached token keeps serving until the next
successful read.

```go
package main

import (
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/service"
)

func main() {
	app := gofr.New()

	tokenCfg, err := service.NewFileTokenAuthConfig()
	if err != nil {
		app.Logger().Fatalf("failed to initialize file token auth: %v", err)
	}

	app.AddHTTPService("upstream", "https://example.com", tokenCfg)

	app.Run()
}
```

To override defaults:

```go
tokenCfg, err := service.NewFileTokenAuthConfig(
    service.WithTokenFilePath("/var/run/custom/token"),
    service.WithRefreshInterval(15*time.Second),
)
```

`tokenCfg` runs a background refresh goroutine for the lifetime of the process;
registering it with `AddHTTPService` keeps it alive until the app exits, so there
is no need to call `tokenCfg.Close()`. Call `Close()` only if you construct a config
that outlives the service using it.

## Metrics

GoFr publishes the following metrics for HTTP service communication:

- `app_http_retry_count`: Total number of retry events. (labels: `service`; also `reason` when the `RetryConfig` sets any field besides `MaxRetries`)
- `app_http_retry_wait_seconds`: Time waited before each retry, in seconds (histogram), when the `RetryConfig` sets any field besides `MaxRetries`. (labels: `service`)
- `app_http_retry_budget_exhausted_total`: Retries skipped because the `RetryConfig`'s `Budget` was spent. (labels: `service`)
- `app_http_circuit_breaker_state`: Current state of the circuit breaker (0 for Closed, 1 for Open). (labels: `service`)
- `app_http_service_response`: Response time of HTTP service requests in seconds (histogram). (labels: `service`, `path`, `method`, `status`)

If the service address carries credentials (`https://user:pass@host` or `https://token@host`), they are replaced
with `REDACTED` in the `path` label, in the service's request and error logs, in span names and in the errors the
service returns. The request itself still uses the address as given.

## Related production guides

- **Distributed Tracing**: [Trace inter-service HTTP calls end-to-end](/docs/guides/distributed-tracing) — context propagation across GoFr's HTTP client.
