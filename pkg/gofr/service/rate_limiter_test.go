package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gofr.dev/pkg/gofr/logging"
)

// recordingStore records every key it is asked about.
type recordingStore struct {
	mu      sync.Mutex
	allowed bool
	keys    []string
}

func (r *recordingStore) Allow(_ context.Context, key string, _ RateLimiterConfig) (bool, time.Duration, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.keys = append(r.keys, key)

	return r.allowed, time.Second, nil
}

func (*recordingStore) StartCleanup(_ context.Context) {}

func (*recordingStore) StopCleanup() {}

func (r *recordingStore) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string(nil), r.keys...)
}

type mockStore struct {
	allowed    bool
	retryAfter time.Duration
	err        error
}

func (m *mockStore) Allow(_ context.Context, _ string, _ RateLimiterConfig) (bool, time.Duration, error) {
	return m.allowed, m.retryAfter, m.err
}
func (*mockStore) StartCleanup(_ context.Context) {}

func (*mockStore) StopCleanup() {}

func TestRateLimiter_buildFullURL(t *testing.T) {
	httpSvc := &httpService{url: "http://base.com/api"}
	rl := &rateLimiter{HTTP: httpSvc}

	assert.Equal(t, "http://foo.com/bar", rl.buildFullURL("http://foo.com/bar"))
	assert.Equal(t, "https://foo.com/bar", rl.buildFullURL("https://foo.com/bar"))
	assert.Equal(t, "http://base.com/api/foo", rl.buildFullURL("foo"))
	assert.Equal(t, "http://base.com/api/foo", rl.buildFullURL("/foo"))

	httpSvc.url = ""

	assert.Equal(t, "bar", rl.buildFullURL("bar"))

	rl.HTTP = &mockHTTP{}

	assert.Equal(t, "baz", rl.buildFullURL("baz"))
}

func TestRateLimiter_checkRateLimit_Error(t *testing.T) {
	store := &mockStore{allowed: true, err: errTest}

	rl := &rateLimiter{
		config: RateLimiterConfig{
			KeyFunc: func(*http.Request) string { return "svc" },
			Store:   store,
		},
		store: store,
	}

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)

	err := rl.checkRateLimit(req)

	require.NoError(t, err)
}

func TestRateLimiter_checkRateLimit_Denied(t *testing.T) {
	store := &mockStore{allowed: false}

	rl := &rateLimiter{
		config: RateLimiterConfig{
			KeyFunc: func(*http.Request) string { return "svc" },
			Store:   store,
		},
		store: store,
	}

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
	err := rl.checkRateLimit(req)

	var target *RateLimitError

	assert.ErrorAs(t, err, &target)
}

func TestRateLimiter_checkRateLimit_Allowed(t *testing.T) {
	store := &mockStore{allowed: true}

	rl := &rateLimiter{
		config: RateLimiterConfig{
			KeyFunc: func(*http.Request) string { return "svc" },
			Store:   store,
		},
		store: store,
	}

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)

	err := rl.checkRateLimit(req)
	assert.NoError(t, err)
}

// unparsablePath has a bad percent escape, so http.NewRequestWithContext fails on it.
const unparsablePath = "search%zz"

type unparsableCall func(ctx context.Context, h HTTP) (*http.Response, error)

func unparsablePathCalls() map[string]unparsableCall {
	hdr := map[string]string{"X-Test": "1"}
	body := []byte("b")

	return map[string]unparsableCall{
		"Get": func(ctx context.Context, h HTTP) (*http.Response, error) {
			return h.Get(ctx, unparsablePath, nil)
		},
		"GetWithHeaders": func(ctx context.Context, h HTTP) (*http.Response, error) {
			return h.GetWithHeaders(ctx, unparsablePath, nil, hdr)
		},
		"Post": func(ctx context.Context, h HTTP) (*http.Response, error) {
			return h.Post(ctx, unparsablePath, nil, body)
		},
		"PostWithHeaders": func(ctx context.Context, h HTTP) (*http.Response, error) {
			return h.PostWithHeaders(ctx, unparsablePath, nil, body, hdr)
		},
		"Put": func(ctx context.Context, h HTTP) (*http.Response, error) {
			return h.Put(ctx, unparsablePath, nil, body)
		},
		"PutWithHeaders": func(ctx context.Context, h HTTP) (*http.Response, error) {
			return h.PutWithHeaders(ctx, unparsablePath, nil, body, hdr)
		},
		"Patch": func(ctx context.Context, h HTTP) (*http.Response, error) {
			return h.Patch(ctx, unparsablePath, nil, body)
		},
		"PatchWithHeaders": func(ctx context.Context, h HTTP) (*http.Response, error) {
			return h.PatchWithHeaders(ctx, unparsablePath, nil, body, hdr)
		},
		"Delete": func(ctx context.Context, h HTTP) (*http.Response, error) {
			return h.Delete(ctx, unparsablePath, body)
		},
		"DeleteWithHeaders": func(ctx context.Context, h HTTP) (*http.Response, error) {
			return h.DeleteWithHeaders(ctx, unparsablePath, body, hdr)
		},
		"Query": func(ctx context.Context, h HTTP) (*http.Response, error) {
			return h.Query(ctx, unparsablePath, nil, body)
		},
		"QueryWithHeaders": func(ctx context.Context, h HTTP) (*http.Response, error) {
			return h.QueryWithHeaders(ctx, unparsablePath, nil, body, hdr)
		},
	}
}

func TestRateLimiter_UnparsablePath_ReturnsParseError(t *testing.T) {
	for name, call := range unparsablePathCalls() {
		t.Run(name, func(t *testing.T) {
			var keyCalls int

			cfg := &RateLimiterConfig{
				Requests: 10, Window: time.Second, Burst: 10,
				Store:   &mockStore{allowed: true},
				KeyFunc: func(*http.Request) string { keyCalls++; return "svc" },
			}

			svc := NewHTTPService("http://example.com", logging.NewMockLogger(logging.DEBUG), nil, cfg)

			var err error

			require.NotPanics(t, func() {
				resp, e := call(t.Context(), svc)
				if resp != nil {
					_ = resp.Body.Close()
				}

				err = e
			})

			require.Error(t, err)

			var urlErr *url.Error

			require.ErrorAs(t, err, &urlErr)
			assert.Zero(t, keyCalls, "the key function must not run for a request that cannot be built")
		})
	}
}

func TestRateLimiter_UnparsablePath_SameErrorAsWithoutLimiter(t *testing.T) {
	addresses := []string{
		"http://example.com",
		"http://admin:hunter2@example.com",
		"http://admin:hun%zzter2@example.com",
	}

	for _, addr := range addresses {
		t.Run(addr, func(t *testing.T) {
			cfg := &RateLimiterConfig{Requests: 10, Window: time.Second, Burst: 10, Store: &mockStore{allowed: true}}

			plain := NewHTTPService(addr, logging.NewMockLogger(logging.DEBUG), nil)
			limited := NewHTTPService(addr, logging.NewMockLogger(logging.DEBUG), nil, cfg)

			resp, errWithout := plain.Get(t.Context(), unparsablePath, nil)
			if resp != nil {
				_ = resp.Body.Close()
			}

			var errWith error

			require.NotPanics(t, func() {
				r, e := limited.Get(t.Context(), unparsablePath, nil)
				if r != nil {
					_ = r.Body.Close()
				}

				errWith = e
			})

			require.Error(t, errWithout)
			require.Error(t, errWith)
			assert.Equal(t, errWithout.Error(), errWith.Error())

			for _, secret := range []string{"hunter2", "hun", "ter2", "admin"} {
				assert.NotContains(t, errWith.Error(), secret)
			}
		})
	}
}

func TestRateLimiter_UnparsablePath_WrappedService(t *testing.T) {
	cfg := &RateLimiterConfig{Requests: 10, Window: time.Second, Burst: 10, Store: &mockStore{allowed: true}}

	svc := NewHTTPService("http://admin:hunter2@example.com", logging.NewMockLogger(logging.DEBUG), nil,
		&DefaultHeaders{Headers: map[string]string{"X-Test": "1"}}, cfg)

	var err error

	require.NotPanics(t, func() {
		resp, e := svc.Get(t.Context(), unparsablePath, nil)
		if resp != nil {
			_ = resp.Body.Close()
		}

		err = e
	})

	require.Error(t, err)

	var urlErr *url.Error

	require.ErrorAs(t, err, &urlErr)

	for _, secret := range []string{"hunter2", "admin"} {
		assert.NotContains(t, err.Error(), secret)
	}
}

// The limit is keyed by the service address whether the rate limiter is added before or after another option.
func TestRateLimiter_ServiceKey_IndependentOfOptionOrder(t *testing.T) {
	headers := &DefaultHeaders{Headers: map[string]string{"X-Test": "1"}}

	tests := []struct {
		desc    string
		options func(limiter Options) []Options
	}{
		{desc: "rate limiter only", options: func(l Options) []Options { return []Options{l} }},
		{desc: "rate limiter first", options: func(l Options) []Options { return []Options{l, headers} }},
		{desc: "rate limiter last", options: func(l Options) []Options { return []Options{headers, l} }},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			cfg := &RateLimiterConfig{Requests: 10, Window: time.Second, Burst: 10, Store: &mockStore{allowed: false}}

			svc := NewHTTPService("http://example.com", logging.NewMockLogger(logging.DEBUG), nil, tc.options(cfg)...)

			resp, err := svc.Get(t.Context(), "foo", nil)
			if resp != nil {
				_ = resp.Body.Close()
			}

			var limitErr *RateLimitError

			require.ErrorAs(t, err, &limitErr)
			assert.Equal(t, "http://example.com", limitErr.ServiceKey)
		})
	}
}

func TestRateLimiter_HTTPMethods(t *testing.T) {
	mock := &mockHTTP{}

	store := &mockStore{allowed: true}

	rl := &rateLimiter{
		config: RateLimiterConfig{
			KeyFunc: func(*http.Request) string { return "svc" },
			Store:   store,
		},
		store: store,
		HTTP:  mock,
	}

	ctx := context.Background()
	resp, err := rl.Get(ctx, "foo", nil)

	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	defer resp.Body.Close()

	resp, err = rl.GetWithHeaders(ctx, "foo", nil, nil)

	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	defer resp.Body.Close()

	resp, err = rl.Post(ctx, "foo", nil, nil)

	require.NoError(t, err)
	assert.Equal(t, http.StatusCreated, resp.StatusCode)

	defer resp.Body.Close()

	resp, err = rl.PostWithHeaders(ctx, "foo", nil, nil, nil)

	require.NoError(t, err)
	assert.Equal(t, http.StatusCreated, resp.StatusCode)

	defer resp.Body.Close()

	resp, err = rl.Put(ctx, "foo", nil, nil)

	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	defer resp.Body.Close()

	resp, err = rl.PutWithHeaders(ctx, "foo", nil, nil, nil)

	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	defer resp.Body.Close()

	resp, err = rl.Patch(ctx, "foo", nil, nil)

	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	defer resp.Body.Close()

	resp, err = rl.PatchWithHeaders(ctx, "foo", nil, nil, nil)

	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	defer resp.Body.Close()

	resp, err = rl.Delete(ctx, "foo", nil)

	require.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, resp.StatusCode)

	defer resp.Body.Close()

	resp, err = rl.DeleteWithHeaders(ctx, "foo", nil, nil)

	require.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, resp.StatusCode)

	_ = resp.Body.Close()
}

func TestRateLimiter_QueryMethods(t *testing.T) {
	store := &mockStore{allowed: true}

	rl := &rateLimiter{
		config: RateLimiterConfig{
			KeyFunc: func(*http.Request) string { return "svc" },
			Store:   store,
		},
		store: store,
		HTTP:  &mockHTTP{},
	}

	ctx := context.Background()

	resp, err := rl.Query(ctx, "foo", nil, nil)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, methodQuery, resp.Header.Get("X-Mock-Method"), "rate limiter must delegate to Query, not another verb")

	defer resp.Body.Close()

	resp, err = rl.QueryWithHeaders(ctx, "foo", nil, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, methodQuery, resp.Header.Get("X-Mock-Method"),
		"rate limiter must delegate to QueryWithHeaders, not another verb")

	_ = resp.Body.Close()
}

func TestRateLimiter_MethodsDenied(t *testing.T) {
	store := &mockStore{allowed: false, retryAfter: 2 * time.Second}

	rl := &rateLimiter{
		config: RateLimiterConfig{
			KeyFunc: func(*http.Request) string { return "svc" },
			Store:   store,
		},
		store: store,
		HTTP:  &mockHTTP{},
	}

	denied := &RateLimitError{ServiceKey: "svc", RetryAfter: 2 * time.Second}
	headers := map[string]string{"k": "v"}

	testCases := []struct {
		desc    string
		method  string
		headers map[string]string
		expErr  error
	}{
		{desc: "GET", method: http.MethodGet, expErr: denied},
		{desc: "POST", method: http.MethodPost, expErr: denied},
		{desc: "PUT", method: http.MethodPut, expErr: denied},
		{desc: "PATCH", method: http.MethodPatch, expErr: denied},
		{desc: "DELETE", method: http.MethodDelete, expErr: denied},
		{desc: "QUERY", method: methodQuery, expErr: denied},
		{desc: "GET with headers", method: http.MethodGet, headers: headers, expErr: denied},
		{desc: "POST with headers", method: http.MethodPost, headers: headers, expErr: denied},
		{desc: "PUT with headers", method: http.MethodPut, headers: headers, expErr: denied},
		{desc: "PATCH with headers", method: http.MethodPatch, headers: headers, expErr: denied},
		{desc: "DELETE with headers", method: http.MethodDelete, headers: headers, expErr: denied},
		{desc: "QUERY with headers", method: methodQuery, headers: headers, expErr: denied},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			gotResponse, err := callHTTPServiceAndClose(t.Context(), rl, tc.method, tc.headers)

			assert.Equal(t, tc.expErr, err)
			assert.False(t, gotResponse)
		})
	}
}

func TestRateLimiter_buildFullURL_WrappedService(t *testing.T) {
	base := func() HTTP { return &httpService{url: "http://base.com/api"} }

	tests := []struct {
		name string
		wrap func(HTTP) HTTP
	}{
		{"circuit breaker", func(h HTTP) HTTP { return &circuitBreaker{HTTP: h} }},
		{"retry", func(h HTTP) HTTP { return &retryProvider{HTTP: h} }},
		{"auth provider", func(h HTTP) HTTP { return &authProvider{HTTP: h} }},
		{"default headers", func(h HTTP) HTTP { return &customHeader{HTTP: h} }},
		{"health", func(h HTTP) HTTP { return &customHealthService{HTTP: h} }},
		{"file token", func(h HTTP) HTTP { return &fileTokenDecorator{HTTP: h} }},
		{"nested rate limiter", func(h HTTP) HTTP { return &rateLimiter{HTTP: h} }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rl := &rateLimiter{HTTP: tc.wrap(base())}

			assert.Equal(t, "http://base.com/api/foo", rl.buildFullURL("foo"))
		})
	}
}

func TestNewHTTPService_RateLimiterKeyIndependentOfOptionOrder(t *testing.T) {
	const want = "http://orders:8000"

	tests := []struct {
		name string
		opts func(rl Options) []Options
	}{
		{"rate limiter first", func(rl Options) []Options { return []Options{rl} }},
		{"after circuit breaker", func(rl Options) []Options {
			return []Options{&CircuitBreakerConfig{Threshold: 1, Interval: time.Second}, rl}
		}},
		{"after retry", func(rl Options) []Options { return []Options{&RetryConfig{MaxRetries: 1}, rl} }},
		{"after default headers", func(rl Options) []Options {
			return []Options{&DefaultHeaders{Headers: map[string]string{"X-A": "b"}}, rl}
		}},
		{"after basic auth", func(rl Options) []Options {
			return []Options{&BasicAuthConfig{UserName: "u", Password: "p"}, rl}
		}},
		{"after health config", func(rl Options) []Options {
			return []Options{&HealthConfig{HealthEndpoint: "health"}, rl}
		}},
		{"after circuit breaker and retry", func(rl Options) []Options {
			return []Options{&CircuitBreakerConfig{Threshold: 1, Interval: time.Second}, &RetryConfig{MaxRetries: 1}, rl}
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := &recordingStore{allowed: false}
			rl := &RateLimiterConfig{Requests: 1, Window: time.Second, Burst: 1, Store: store}

			svc := NewHTTPService(want, logging.NewMockLogger(logging.ERROR), nil, tc.opts(rl)...)

			resp, err := svc.Get(t.Context(), "items", nil)
			if resp != nil {
				_ = resp.Body.Close()
			}

			var rlErr *RateLimitError

			require.ErrorAs(t, err, &rlErr)
			assert.Equal(t, want, rlErr.ServiceKey)
			assert.Equal(t, []string{want}, store.recorded())
		})
	}
}

func TestNewHTTPService_RateLimiter_UnparsableAddressDoesNotPanic(t *testing.T) {
	cb := &CircuitBreakerConfig{Threshold: 1, Interval: time.Second}
	newRL := func() *RateLimiterConfig {
		return &RateLimiterConfig{Requests: 1, Window: time.Second, Burst: 1}
	}

	tests := []struct {
		name string
		opts func() []Options
	}{
		{"after circuit breaker", func() []Options { return []Options{cb, newRL()} }},
		{"rate limiter first", func() []Options { return []Options{newRL(), cb} }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewHTTPService("http://exa mple.com", logging.NewMockLogger(logging.ERROR), nil, tc.opts()...)

			var err error

			require.NotPanics(t, func() {
				resp, getErr := svc.Get(t.Context(), "x", nil)
				if resp != nil {
					_ = resp.Body.Close()
				}

				err = getErr
			})

			require.Error(t, err)
		})
	}
}

func newOKServer(t *testing.T) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	return srv
}

func getRLStatus(t *testing.T, svc HTTP) (int, error) {
	t.Helper()

	resp, err := svc.Get(t.Context(), "", nil)
	if err != nil {
		return 0, err
	}

	defer resp.Body.Close()

	return resp.StatusCode, nil
}

func TestRateLimiter_SharedStoreKeepsServicesApart(t *testing.T) {
	srvA, srvB := newOKServer(t), newOKServer(t)
	shared := NewLocalRateLimiterStore()
	t.Cleanup(shared.StopCleanup)

	newSvc := func(url string) HTTP {
		return NewHTTPService(url, logging.NewMockLogger(logging.ERROR), nil,
			&CircuitBreakerConfig{Threshold: 1, Interval: time.Second},
			&RateLimiterConfig{Requests: 1, Window: time.Second, Burst: 1, Store: shared})
	}

	a, b := newSvc(srvA.URL), newSvc(srvB.URL)

	status, err := getRLStatus(t, a)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status)

	status, err = getRLStatus(t, b)
	require.NoError(t, err, "service B must not be limited by calls to service A")
	assert.Equal(t, http.StatusOK, status)
}

func TestRateLimiter_ReusedConfigPointerKeepsServicesApart(t *testing.T) {
	srvA, srvB := newOKServer(t), newOKServer(t)
	cfg := &RateLimiterConfig{Requests: 1, Window: time.Second, Burst: 1}

	newSvc := func(url string) HTTP {
		return NewHTTPService(url, logging.NewMockLogger(logging.ERROR), nil,
			&CircuitBreakerConfig{Threshold: 1, Interval: time.Second}, cfg)
	}

	a, b := newSvc(srvA.URL), newSvc(srvB.URL)

	t.Cleanup(cfg.Store.StopCleanup)

	status, err := getRLStatus(t, a)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status)

	status, err = getRLStatus(t, b)
	require.NoError(t, err, "service B must not be limited by calls to service A")
	assert.Equal(t, http.StatusOK, status)
}
