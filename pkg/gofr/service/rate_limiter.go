package service

import (
	"context"
	"net/http"
	"strings"
	"time"
)

const (
	defaultRequestsPerMinute = 60
	defaultBurstCapacity     = 10
	defaultWindow            = time.Minute
)

// rateLimiter provides unified rate limiting for HTTP clients.
type rateLimiter struct {
	config RateLimiterConfig
	store  RateLimiterStore
	HTTP   // Embedded HTTP service
}

// NewRateLimiter creates a new unified rate limiter.
func NewRateLimiter(config RateLimiterConfig, h HTTP) HTTP {
	rl := &rateLimiter{
		config: config,
		store:  config.Store,
		HTTP:   h,
	}

	// Start cleanup routine
	ctx := context.Background()
	rl.store.StartCleanup(ctx)

	return rl
}

// AddOption allows RateLimiterConfig to be used as a service.Options.
func (config *RateLimiterConfig) AddOption(h HTTP) HTTP {
	// Validate auto-corrects invalid values, so the option still applies when it returns an error. The error is
	// not logged because an Options value is not handed a logger here.
	_ = config.Validate()

	// Assume cfg is already validated via constructor
	if config.Store == nil {
		config.Store = NewLocalRateLimiterStore()
	}

	return NewRateLimiter(*config, h)
}

// buildFullURL constructs an absolute URL by combining the base service URL with the given path.
func (rl *rateLimiter) buildFullURL(path string) string {
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}

	// Get base URL from the underlying HTTP service, through any wrapping options.
	httpSvcImpl := extractHTTPService(rl.HTTP)
	if httpSvcImpl == nil {
		return path
	}

	base := strings.TrimRight(httpSvcImpl.url, "/")
	if base == "" {
		return path
	}

	// Ensure path starts with /
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	return base + path
}

// checkRateLimit performs rate limit check using the configured store.
func (rl *rateLimiter) checkRateLimit(req *http.Request) error {
	serviceKey := rl.config.KeyFunc(req)

	allowed, retryAfter, err := rl.store.Allow(req.Context(), serviceKey, rl.config)
	if err != nil {
		return nil // Fail open
	}

	if !allowed {
		return &RateLimitError{ServiceKey: serviceKey, RetryAfter: retryAfter}
	}

	return nil
}

// redactError strips the credentials of the service address from a URL parse error, as the service itself does.
func (rl *rateLimiter) redactError(err error) error {
	if h := extractHTTPService(rl.HTTP); h != nil {
		return h.redactError(err)
	}

	return err
}

// limit builds the request that keys the limit and checks it. A path that does not parse as a URL returns the
// URL parse error (a *url.Error, redacted), as the service does without a rate limiter, and uses no token.
func (rl *rateLimiter) limit(ctx context.Context, method, path string) error {
	req, err := http.NewRequestWithContext(ctx, method, rl.buildFullURL(path), http.NoBody)
	if err != nil {
		return rl.redactError(err)
	}

	return rl.checkRateLimit(req)
}

// Get performs rate-limited HTTP GET request.
func (rl *rateLimiter) Get(ctx context.Context, path string, queryParams map[string]any) (*http.Response, error) {
	if err := rl.limit(ctx, http.MethodGet, path); err != nil {
		return nil, err
	}

	return rl.HTTP.Get(ctx, path, queryParams)
}

// GetWithHeaders performs rate-limited HTTP GET request with custom headers.
func (rl *rateLimiter) GetWithHeaders(ctx context.Context, path string, queryParams map[string]any,
	headers map[string]string) (*http.Response, error) {
	if err := rl.limit(ctx, http.MethodGet, path); err != nil {
		return nil, err
	}

	return rl.HTTP.GetWithHeaders(ctx, path, queryParams, headers)
}

// Post performs rate-limited HTTP POST request.
func (rl *rateLimiter) Post(ctx context.Context, path string, queryParams map[string]any,
	body []byte) (*http.Response, error) {
	if err := rl.limit(ctx, http.MethodPost, path); err != nil {
		return nil, err
	}

	return rl.HTTP.Post(ctx, path, queryParams, body)
}

// PostWithHeaders performs rate-limited HTTP POST request with custom headers.
func (rl *rateLimiter) PostWithHeaders(ctx context.Context, path string, queryParams map[string]any,
	body []byte, headers map[string]string) (*http.Response, error) {
	if err := rl.limit(ctx, http.MethodPost, path); err != nil {
		return nil, err
	}

	return rl.HTTP.PostWithHeaders(ctx, path, queryParams, body, headers)
}

// Put performs rate-limited HTTP PUT request.
func (rl *rateLimiter) Put(ctx context.Context, path string, queryParams map[string]any,
	body []byte) (*http.Response, error) {
	if err := rl.limit(ctx, http.MethodPut, path); err != nil {
		return nil, err
	}

	return rl.HTTP.Put(ctx, path, queryParams, body)
}

// PutWithHeaders performs rate-limited HTTP PUT request with custom headers.
func (rl *rateLimiter) PutWithHeaders(ctx context.Context, path string, queryParams map[string]any, body []byte,
	headers map[string]string) (*http.Response, error) {
	if err := rl.limit(ctx, http.MethodPut, path); err != nil {
		return nil, err
	}

	return rl.HTTP.PutWithHeaders(ctx, path, queryParams, body, headers)
}

// Patch performs rate-limited HTTP PATCH request.
func (rl *rateLimiter) Patch(ctx context.Context, path string, queryParams map[string]any,
	body []byte) (*http.Response, error) {
	if err := rl.limit(ctx, http.MethodPatch, path); err != nil {
		return nil, err
	}

	return rl.HTTP.Patch(ctx, path, queryParams, body)
}

// PatchWithHeaders performs rate-limited HTTP PATCH request with custom headers.
func (rl *rateLimiter) PatchWithHeaders(ctx context.Context, path string, queryParams map[string]any,
	body []byte, headers map[string]string) (*http.Response, error) {
	if err := rl.limit(ctx, http.MethodPatch, path); err != nil {
		return nil, err
	}

	return rl.HTTP.PatchWithHeaders(ctx, path, queryParams, body, headers)
}

// Delete performs rate-limited HTTP DELETE request.
func (rl *rateLimiter) Delete(ctx context.Context, path string, body []byte) (*http.Response, error) {
	if err := rl.limit(ctx, http.MethodDelete, path); err != nil {
		return nil, err
	}

	return rl.HTTP.Delete(ctx, path, body)
}

// DeleteWithHeaders performs rate-limited HTTP DELETE request with custom headers.
func (rl *rateLimiter) DeleteWithHeaders(ctx context.Context, path string, body []byte,
	headers map[string]string) (*http.Response, error) {
	if err := rl.limit(ctx, http.MethodDelete, path); err != nil {
		return nil, err
	}

	return rl.HTTP.DeleteWithHeaders(ctx, path, body, headers)
}

// Query performs rate-limited HTTP QUERY request.
func (rl *rateLimiter) Query(ctx context.Context, path string, queryParams map[string]any,
	body []byte) (*http.Response, error) {
	if err := rl.limit(ctx, methodQuery, path); err != nil {
		return nil, err
	}

	return rl.HTTP.Query(ctx, path, queryParams, body)
}

// QueryWithHeaders performs rate-limited HTTP QUERY request with custom headers.
func (rl *rateLimiter) QueryWithHeaders(ctx context.Context, path string, queryParams map[string]any, body []byte,
	headers map[string]string) (*http.Response, error) {
	if err := rl.limit(ctx, methodQuery, path); err != nil {
		return nil, err
	}

	return rl.HTTP.QueryWithHeaders(ctx, path, queryParams, body, headers)
}
