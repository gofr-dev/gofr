---
description: "Add middleware to GoFr to intercept HTTP requests and responses. Implement auth, caching, logging, and cross-cutting concerns with composable wrappers."
nextjs:
  metadata:
    title: "Middleware in GoFr — Request and Response Interceptors"
    description: "Add middleware to GoFr to intercept HTTP requests and responses. Implement auth, caching, logging, and cross-cutting concerns with composable wrappers."
---

# Middleware in GoFr

Middleware allows you intercepting and manipulating HTTP requests and responses flowing through your application's
router. Middlewares can perform tasks such as authentication, authorization, caching etc. before
or after the request reaches your application's handler.

## CORS Middleware in GoFr
GoFr includes built-in CORS (Cross-Origin Resource Sharing) middleware to handle CORS-related headers. 
This middleware allows you to control access to your API from different origins. It automatically adds the necessary
headers to responses, allowing or restricting cross-origin requests. User can also override the default response headers
sent by GoFr by providing the suitable CORS configs.

The CORS middleware provides the following overridable configs:

- `ACCESS_CONTROL_ALLOW_ORIGIN`: Set the allowed origin(s) for cross-origin requests. By default, it allows all origins (`*`).
  Supports comma-separated values for multiple origins (e.g., `https://app.example.com,https://admin.example.com`).
  When multiple origins are configured, the middleware dynamically matches the request's `Origin` header and responds
  with the matched origin. Whenever an allow-list (one or more explicit origins) is configured, every response carries
  a `Vary: Origin` header, including responses to origins that are not allowed or requests with no `Origin` header, so
  shared caches never serve one origin's response to another. With the wildcard (`*`) no `Vary` header is sent.
- `ACCESS_CONTROL_ALLOW_HEADERS`: Define the allowed request headers (e.g., Authorization, Content-Type).
- `ACCESS_CONTROL_ALLOW_CREDENTIALS`: Set to true to allow credentials (cookies, HTTP authentication) in requests.
  Browsers reject credentialed responses whose allowed origin is `*`, so list explicit origins in
  `ACCESS_CONTROL_ALLOW_ORIGIN`; GoFr logs a startup warning when credentials are `true` and the origin is unset or
  contains `*`. The behavior is otherwise unchanged.
- `ACCESS_CONTROL_EXPOSE_HEADERS`: Specify additional headers exposed to the client.
- `ACCESS_CONTROL_MAX_AGE`: Set the maximum time (in seconds) for preflight request caching.

> Note: GoFr automatically interprets the registered route methods and based on that sets the value of `ACCESS_CONTROL_ALLOW_METHODS`

Configuration is read only under the exact names listed above (plus
`ACCESS_CONTROL_ALLOW_METHODS`) — a differently-spelled entry such as
`access_control_allow_origin` is not read at all. Two rules govern how the values are applied:

- `ACCESS_CONTROL_ALLOW_HEADERS` **extends** the headers GoFr already allows rather than
  replacing them, so the framework's own required headers cannot be dropped by adding one of
  your own.
- `ACCESS_CONTROL_ALLOW_METHODS` **replaces** the value derived from your registered routes.
- `Access-Control-Allow-Origin` is always decided by the allow-list above and cannot be
  overridden by another entry. This keeps a stray key from replacing an origin that was
  correctly negotiated against `ACCESS_CONTROL_ALLOW_ORIGIN`.

> Note: these values are validated as the configuration is read. `ACCESS_CONTROL_MAX_AGE` must be a whole number
> of seconds, and `ACCESS_CONTROL_ALLOW_CREDENTIALS` must be exactly `true` or `false` — a browser honors the credentials
> header only for the literal `true`. An invalid value is reported as a warning at startup and the header is omitted,
> instead of being sent in a form the browser would discard. Setting `ACCESS_CONTROL_ALLOW_CREDENTIALS` to `false` omits
> the header, which is what it means anyway.
>
> Use `ACCESS_CONTROL_MAX_AGE=0` to stop browsers caching the preflight response. A negative value such as `-1` means the
> same thing to a browser, so it is sent as `0`; likewise `+600` and `0600` are sent as `600`. Each of these rewrites is
> reported as a warning at startup.

If you construct the middleware yourself with `middleware.CORS(map[string]string{...}, ...)`,
entries are matched by canonical HTTP header name — so the spelling you use there does not change
which header an entry controls — and any additional entry is sent as a response header as-is.


## Adding Custom Middleware in GoFr

By adding custom middleware to your GoFr application, user can easily extend its functionality and implement 
cross-cutting concerns in a modular and reusable way.
User can use the `UseMiddleware` or `UseMiddlewareWithContainer` method on your GoFr application instance to register your custom middleware.

### Using UseMiddleware method for Custom Middleware
The UseMiddleware method is ideal for simple middleware that doesn't need direct access to the application's container.

#### Example:

```go
import (
	"net/http"

	gofrHTTP "gofr.dev/pkg/gofr/http"
)

// Define your custom middleware function
func customMiddleware() gofrHTTP.Middleware {
	return func(inner http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Your custom logic here
			// For example, logging, authentication, etc.

			// Call the next handler in the chain
			inner.ServeHTTP(w, r)
		})
	}
}

func main() {
	// Create a new instance of your GoFr application
	app := gofr.New()

	// Add your custom middleware to the application
	app.UseMiddleware(customMiddleware())

	// Define your application routes and handlers
	// ...

	// Run your GoFr application
	app.Run()
}
```

## Rate Limiter Middleware in GoFr

GoFr provides a built-in rate limiter middleware to protect your API from abuse and ensure fair resource distribution. 
It uses a token bucket algorithm for smooth rate limiting with configurable burst capacity.

### Features

- **Token Bucket Algorithm**: Allows smooth rate limiting with configurable burst capacity
- **Per-IP Rate Limiting**: Each client IP gets its own rate limit (configurable)
- **Health Check Exemption**: `/.well-known/alive` and `/.well-known/health` endpoints are automatically exempt
- **Prometheus Metrics**: Track rate limit violations via `app_http_rate_limit_exceeded_total` counter, and requests let through because `MaxKeys` was reached via `app_http_rate_limit_max_keys_exceeded_total`
- **429 Status Code**: Returns standard HTTP 429 (Too Many Requests) when limit is exceeded

### Configuration

```go
import (
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/middleware"
)

func main() {
	app := gofr.New()

	// Configure rate limiter
	rateLimiterConfig := middleware.RateLimiterConfig{
		RequestsPerSecond: 5,    // Average requests per second
		Burst:             10,   // Maximum burst size
		PerIP:             true, // Enable per-IP limiting
	}

	// Add rate limiter middleware. WithRateLimiterLogger is optional; it reports an
	// invalid config through the app's logger instead of the default stderr logger.
	app.UseMiddleware(middleware.RateLimiter(rateLimiterConfig, app.Metrics(),
		middleware.WithRateLimiterLogger(app.Logger())))

	app.GET("/api/resource", handler)
	app.Run()
}
```

### Parameters

- `RequestsPerSecond`: Average number of requests allowed per second
- `Burst`: Maximum number of requests that can be made in a burst (allows temporary spikes)
- `PerIP`: Set to `true` for per-IP limiting (recommended) or `false` for global rate limit across all clients
- `TrustedProxies`: *(Optional)* Set to `true` to trust `X-Forwarded-For` and `X-Real-IP` headers for IP extraction. Only enable when behind a trusted reverse proxy.

> **Invalid configuration**: `RequestsPerSecond` and `Burst` must both be greater than zero (a `NaN` rate is also
> rejected). If the config is invalid, GoFr logs the error at `ERROR` level and the middleware passes every request
> through **without rate limiting** (the app does not crash). To fail fast at startup instead, call
> `rateLimiterConfig.Validate()` and handle the returned error yourself.
>
> `MaxKeys` of `0` selects the default of 100000 keys. A negative `MaxKeys` does not disable the limiter: when GoFr
> builds the default in-memory store it falls back to the same default of 100000 and logs the correction at `ERROR`
> level. A custom `Store` is responsible for its own bound.
>
> **When `MaxKeys` is reached**: the default in-memory store stops tracking new clients and lets their requests
> through **without rate limiting** until stale keys are removed (cleanup runs every 5 minutes and removes keys idle for
> 10 minutes). Clients already tracked stay limited. Each such request increments
> `app_http_rate_limit_max_keys_exceeded_total`, and the first one in each window is logged at `ERROR` level
> (`rate limiter key limit N reached; ...`), so the log does not flood. Size `MaxKeys` for your client population and
> alert on this counter.
>
> A disabled limiter is only reported once, at startup. A zero `app_http_rate_limit_exceeded_total` therefore does not
> prove the limiter is active: check the startup logs, or call `Validate()` so a bad config never reaches production.

> **Security Warning**: Only set `TrustedProxies: true` if your application is behind a trusted reverse proxy (nginx, ALB, etc.). 
> Without a trusted proxy, clients can spoof headers to bypass rate limits.

