package middleware

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gofr.dev/pkg/gofr/testutil"
)

type rateLimiterMockMetrics struct {
	mu       sync.Mutex
	counters map[string]int
}

func newRateLimiterMockMetrics() *rateLimiterMockMetrics {
	return &rateLimiterMockMetrics{
		counters: make(map[string]int),
	}
}

func (m *rateLimiterMockMetrics) IncrementCounter(_ context.Context, name string, _ ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.counters[name]++
}

func (*rateLimiterMockMetrics) DeltaUpDownCounter(_ context.Context, _ string, _ float64, _ ...string) {
	// Not used in rate limiter tests
}

func (*rateLimiterMockMetrics) RecordHistogram(_ context.Context, _ string, _ float64, _ ...string) {
	// Not used in rate limiter tests
}

func (*rateLimiterMockMetrics) SetGauge(_ string, _ float64, _ ...string) {
	// Not used in rate limiter tests
}

func (m *rateLimiterMockMetrics) GetCounter(name string) int {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.counters[name]
}

func TestRateLimiter_GlobalLimit(t *testing.T) {
	metrics := newRateLimiterMockMetrics()
	config := RateLimiterConfig{
		RequestsPerSecond: 2,
		Burst:             2,
		PerIP:             false,
	}

	handler := RateLimiter(config, metrics)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	}))

	// First 2 requests should succeed (burst)
	for i := 0; i < 2; i++ {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "Request %d should succeed", i+1)
	}

	// 3rd request should be rate limited
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusTooManyRequests, rr.Code, "Request should be rate limited")

	// Verify metric was incremented
	assert.Equal(t, 1, metrics.GetCounter("app_http_rate_limit_exceeded_total"))
}

func TestRateLimiter_PerIPLimit(t *testing.T) {
	metrics := newRateLimiterMockMetrics()
	config := RateLimiterConfig{
		RequestsPerSecond: 2,
		Burst:             2,
		PerIP:             true,
	}

	handler := RateLimiter(config, metrics)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// IP1: First 2 requests should succeed
	for i := 0; i < 2; i++ {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
		req.RemoteAddr = "192.168.1.1:12345"
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)
	}

	// IP1: 3rd request should be rate limited
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	req.RemoteAddr = "192.168.1.1:12345"
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusTooManyRequests, rr.Code)

	// IP2: Should still be able to make requests (different limiter)
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	req.RemoteAddr = "192.168.1.2:54321"
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusOK, rr.Code)
}

func TestRateLimiter_SkipHealthEndpoints(t *testing.T) {
	metrics := newRateLimiterMockMetrics()
	config := RateLimiterConfig{
		RequestsPerSecond: 1,
		Burst:             1,
		PerIP:             false,
	}

	handler := RateLimiter(config, metrics)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Health endpoints should not be rate limited
	healthPaths := []string{"/.well-known/health", "/.well-known/alive"}

	for _, path := range healthPaths {
		for i := 0; i < 5; i++ {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			assert.Equal(t, http.StatusOK, rr.Code, "Health endpoint %s should not be rate limited", path)
		}
	}
}

func TestRateLimiter_WellKnownPrefixIsRateLimited(t *testing.T) {
	metrics := newRateLimiterMockMetrics()
	config := RateLimiterConfig{
		RequestsPerSecond: 1,
		Burst:             1,
		PerIP:             false,
	}

	handler := RateLimiter(config, metrics)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// A path that only shares the well-known prefix is not exempt, so it consumes the bucket
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/.well-knownprivate", http.NoBody)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusOK, rr.Code, "First request should succeed")

	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/.well-knownprivate", http.NoBody)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusTooManyRequests, rr.Code, "Prefixed path should be rate limited")

	assert.Equal(t, 1, metrics.GetCounter("app_http_rate_limit_exceeded_total"))

	// Genuine well-known endpoints stay exempt even once the bucket is empty
	for i := 0; i < 5; i++ {
		req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/.well-known/alive", http.NoBody)
		rr = httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "Well-known endpoint should not be rate limited")
	}
}

func TestRateLimiter_ConcurrentRequests(t *testing.T) {
	metrics := newRateLimiterMockMetrics()
	config := RateLimiterConfig{
		RequestsPerSecond: 10,
		Burst:             10,
		PerIP:             true,
	}

	handler := RateLimiter(config, metrics)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	var wg sync.WaitGroup

	successCount := 0
	rateLimitedCount := 0

	var mu sync.Mutex

	// Send 20 concurrent requests from same IP
	for i := 0; i < 20; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
			req.RemoteAddr = "192.168.1.1:12345"
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			mu.Lock()

			if rr.Code == http.StatusOK {
				successCount++
			} else if rr.Code == http.StatusTooManyRequests {
				rateLimitedCount++
			}

			mu.Unlock()
		}()
	}

	wg.Wait()

	// Due to timing/race conditions in concurrent tests, we allow a small tolerance
	// The important thing is that rate limiting occurred
	assert.GreaterOrEqual(t, successCount, 9, "Should allow approximately burst size requests")
	assert.LessOrEqual(t, successCount, 11, "Should not allow significantly more than burst size")
	assert.Positive(t, rateLimitedCount, "Should have some rate limited requests")
	assert.Equal(t, 20, successCount+rateLimitedCount, "Total requests should be 20")
}

func TestRateLimiter_TokenRefill(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping time-based test in short mode")
	}

	metrics := newRateLimiterMockMetrics()
	config := RateLimiterConfig{
		RequestsPerSecond: 5, // 5 requests per second
		Burst:             2,
		PerIP:             false,
	}

	handler := RateLimiter(config, metrics)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Use up burst
	for i := 0; i < 2; i++ {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		require.Equal(t, http.StatusOK, rr.Code)
	}

	// Next request should be rate limited
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusTooManyRequests, rr.Code)

	// Wait for token refill (200ms = 1 token at 5 req/sec)
	time.Sleep(220 * time.Millisecond)

	// Should succeed now
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusOK, rr.Code)
}

func TestGetIP_XForwardedFor(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	req.Header.Set("X-Forwarded-For", "203.0.113.1, 198.51.100.1")
	req.RemoteAddr = "192.168.1.1:12345"

	ip := getIP(req, true)
	assert.Equal(t, "203.0.113.1", ip, "Should extract first IP from X-Forwarded-For when trusting proxies")

	// Without trusting proxies, should use RemoteAddr
	ip = getIP(req, false)
	assert.Equal(t, "192.168.1.1", ip, "Should use RemoteAddr when not trusting proxies")
}

func TestGetIP_XRealIP(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	req.Header.Set("X-Real-IP", "203.0.113.5")
	req.RemoteAddr = "192.168.1.1:12345"

	ip := getIP(req, true)
	assert.Equal(t, "203.0.113.5", ip, "Should extract IP from X-Real-IP when trusting proxies")

	// Without trusting proxies, should use RemoteAddr
	ip = getIP(req, false)
	assert.Equal(t, "192.168.1.1", ip, "Should use RemoteAddr when not trusting proxies")
}

func TestGetIP_RemoteAddr(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	req.RemoteAddr = "192.168.1.1:12345"

	ip := getIP(req, false)
	assert.Equal(t, "192.168.1.1", ip, "Should extract IP from RemoteAddr")
}

func TestGetIP_Priority(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	req.Header.Set("X-Forwarded-For", "203.0.113.1")
	req.Header.Set("X-Real-IP", "203.0.113.2")
	req.RemoteAddr = "192.168.1.1:12345"

	ip := getIP(req, true)
	assert.Equal(t, "203.0.113.1", ip, "X-Forwarded-For should have highest priority when trusting proxies")
}

func TestRateLimiter_RetryAfterHeader(t *testing.T) {
	metrics := newRateLimiterMockMetrics()
	config := RateLimiterConfig{
		RequestsPerSecond: 2,
		Burst:             1,
		PerIP:             false,
	}

	handler := RateLimiter(config, metrics)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// First request should succeed
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusOK, rr.Code)

	// Second request should be rate limited and include Retry-After header
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusTooManyRequests, rr.Code)
	assert.NotEmpty(t, rr.Header().Get("Retry-After"), "Retry-After header should be set")
}

func TestRateLimiterConfig_Validate(t *testing.T) {
	tests := []struct {
		name   string
		config RateLimiterConfig
		expErr error
	}{
		{"valid config", RateLimiterConfig{RequestsPerSecond: 10, Burst: 20, PerIP: true}, nil},
		{"infinite RequestsPerSecond is unlimited", RateLimiterConfig{RequestsPerSecond: math.Inf(1), Burst: 1}, nil},
		{"zero MaxKeys selects the default", RateLimiterConfig{RequestsPerSecond: 10, Burst: 20, MaxKeys: 0}, nil},
		{"zero RequestsPerSecond", RateLimiterConfig{RequestsPerSecond: 0, Burst: 20, PerIP: true}, errInvalidRequestsPerSecond},
		{"negative RequestsPerSecond", RateLimiterConfig{RequestsPerSecond: -5, Burst: 20, PerIP: true}, errInvalidRequestsPerSecond},
		{"NaN RequestsPerSecond", RateLimiterConfig{RequestsPerSecond: math.NaN(), Burst: 20}, errInvalidRequestsPerSecond},
		{"zero Burst", RateLimiterConfig{RequestsPerSecond: 10, Burst: 0, PerIP: true}, errInvalidBurst},
		{"negative Burst", RateLimiterConfig{RequestsPerSecond: 10, Burst: -5, PerIP: true}, errInvalidBurst},
		{"negative MaxKeys", RateLimiterConfig{RequestsPerSecond: 10, Burst: 20, MaxKeys: -1}, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.ErrorIs(t, tt.config.Validate(), tt.expErr)
		})
	}
}

func TestMemoryRateLimiterStore_StopCleanupMultipleCalls(t *testing.T) {
	t.Helper()

	config := RateLimiterConfig{
		RequestsPerSecond: 10,
		Burst:             20,
		PerIP:             true,
	}

	store := NewMemoryRateLimiterStore(config).(*memoryRateLimiterStore)
	ctx := context.Background()

	// Start cleanup
	store.StartCleanup(ctx)

	// Stop multiple times - should not panic
	store.StopCleanup()
	store.StopCleanup()
	store.StopCleanup()

	// Test passes if no panic occurs
}

func TestMemoryRateLimiterStore_Cleanup(t *testing.T) {
	config := RateLimiterConfig{
		RequestsPerSecond: 10,
		Burst:             20,
		PerIP:             true,
	}

	store := NewMemoryRateLimiterStore(config).(*memoryRateLimiterStore)
	ctx := context.Background()

	// Add some entries
	allowed1, _, _ := store.Allow(ctx, "ip1", config)
	allowed2, _, _ := store.Allow(ctx, "ip2", config)
	allowed3, _, _ := store.Allow(ctx, "ip3", config)

	assert.True(t, allowed1 && allowed2 && allowed3, "All initial requests should be allowed")

	// Verify entries exist
	count := 0

	store.limiters.Range(func(_, _ any) bool {
		count++
		return true
	})

	assert.Equal(t, 3, count, "Should have 3 entries")

	// Manually trigger cleanup with a threshold that marks all as stale
	// Set lastAccess to past time
	store.limiters.Range(func(_ any, value any) bool {
		entry := value.(*limiterEntry)
		atomic.StoreInt64(&entry.lastAccess, time.Now().Unix()-3600) // 1 hour ago

		return true
	})

	// Run cleanup with 10 minute threshold
	store.cleanup(10 * time.Minute)

	// Verify stale entries were removed
	count = 0

	store.limiters.Range(func(_, _ any) bool {
		count++
		return true
	})

	assert.Equal(t, 0, count, "Stale entries should be removed")
}

func TestRateLimiter_TrustedProxiesEnabled(t *testing.T) {
	metrics := newRateLimiterMockMetrics()
	config := RateLimiterConfig{
		RequestsPerSecond: 2,
		Burst:             2,
		PerIP:             true,
		TrustedProxies:    true, // Trust proxy headers
	}

	handler := RateLimiter(config, metrics)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Send 2 requests from same X-Forwarded-For IP
	for i := 0; i < 2; i++ {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
		req.RemoteAddr = "127.0.0.1:12345"               // Proxy IP
		req.Header.Set("X-Forwarded-For", "203.0.113.1") // Client IP

		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)
	}

	// 3rd request from same X-Forwarded-For IP should be rate limited
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-For", "203.0.113.1")

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusTooManyRequests, rr.Code, "Should rate limit based on X-Forwarded-For IP")

	// Different X-Forwarded-For IP should have separate limit
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	req.RemoteAddr = "127.0.0.1:12345"               // Same proxy
	req.Header.Set("X-Forwarded-For", "203.0.113.2") // Different client IP

	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusOK, rr.Code, "Different client IP should have separate rate limit")
}

func TestRateLimiter_TrustedProxiesDisabled(t *testing.T) {
	metrics := newRateLimiterMockMetrics()
	config := RateLimiterConfig{
		RequestsPerSecond: 2,
		Burst:             2,
		PerIP:             true,
		TrustedProxies:    false, // Do not trust proxy headers
	}

	handler := RateLimiter(config, metrics)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Send 2 requests with same RemoteAddr but different X-Forwarded-For
	for i := 0; i < 2; i++ {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i+1)) // Different spoofed IPs

		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)
	}
	// 3rd request should be rate limited based on RemoteAddr, ignoring X-Forwarded-For
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-For", "203.0.113.99") // Different spoofed IP

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusTooManyRequests, rr.Code, "Should rate limit based on RemoteAddr, ignoring spoofed headers")
}

// TestGetIP_EmptyFallback tests that empty IP should fallback to "unknown".
func TestGetIP_EmptyFallback(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	// Set RemoteAddr to empty (malformed)
	req.RemoteAddr = ""

	ip := getIP(req, false)

	// Even with empty RemoteAddr, getRemoteAddr returns it as-is
	// The fix is in the middleware layer, not in getIP itself
	// This test documents the current behavior
	assert.Empty(t, ip, "getIP returns empty string for empty RemoteAddr")
}

// TestRateLimiter_EmptyIPFallback tests that rate limiter uses "unknown" key for empty IP.
func TestRateLimiter_EmptyIPFallback(t *testing.T) {
	metrics := newRateLimiterMockMetrics()
	config := RateLimiterConfig{
		RequestsPerSecond: 2,
		Burst:             2,
		PerIP:             true,
	}

	handler := RateLimiter(config, metrics)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Send requests with empty RemoteAddr - should be grouped under "unknown"
	for i := 0; i < 2; i++ {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
		req.RemoteAddr = ""
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "Request %d should succeed", i+1)
	}

	// 3rd request with empty RemoteAddr should be rate limited under "unknown" key
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	req.RemoteAddr = ""
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusTooManyRequests, rr.Code, "Empty RemoteAddr should use 'unknown' key and be rate limited")
}

// TestMemoryRateLimiterStore_CalculateSafeDelay tests delay bounds checking.
func TestMemoryRateLimiterStore_CalculateSafeDelay(t *testing.T) {
	config := RateLimiterConfig{
		RequestsPerSecond: 10,
		Burst:             5,
	}
	store := NewMemoryRateLimiterStore(config).(*memoryRateLimiterStore)

	tests := []struct {
		name              string
		requestsPerSecond float64
		expectedMinDelay  time.Duration
		expectedMaxDelay  time.Duration
	}{
		{
			name:              "normal rate",
			requestsPerSecond: 10,
			expectedMinDelay:  time.Millisecond,
			expectedMaxDelay:  time.Second,
		},
		{
			name:              "zero rate returns max delay",
			requestsPerSecond: 0,
			expectedMinDelay:  time.Minute,
			expectedMaxDelay:  time.Minute,
		},
		{
			name:              "negative rate returns max delay",
			requestsPerSecond: -5,
			expectedMinDelay:  time.Minute,
			expectedMaxDelay:  time.Minute,
		},
		{
			name:              "very high rate returns min delay",
			requestsPerSecond: 1e15,
			expectedMinDelay:  time.Millisecond,
			expectedMaxDelay:  time.Millisecond,
		},
		{
			name:              "very low rate is capped at max delay",
			requestsPerSecond: 0.0001,
			expectedMinDelay:  time.Minute,
			expectedMaxDelay:  time.Minute,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			delay := store.calculateSafeDelay(tt.requestsPerSecond)
			assert.GreaterOrEqual(t, delay, tt.expectedMinDelay, "Delay should be >= expected min")
			assert.LessOrEqual(t, delay, tt.expectedMaxDelay, "Delay should be <= expected max")
		})
	}
}

// TestMemoryRateLimiterStore_MaxKeysLimit tests maximum keys limit.
func TestMemoryRateLimiterStore_MaxKeysLimit(t *testing.T) {
	maxKeys := int64(5)
	config := RateLimiterConfig{
		RequestsPerSecond: 10,
		Burst:             5,
		MaxKeys:           maxKeys,
	}

	store := NewMemoryRateLimiterStore(config).(*memoryRateLimiterStore)
	ctx := context.Background()

	// Add entries up to the limit
	for i := int64(0); i < maxKeys; i++ {
		key := fmt.Sprintf("ip-%d", i)
		allowed, _, err := store.Allow(ctx, key, config)
		require.NoError(t, err)
		assert.True(t, allowed, "Request for key %s should be allowed", key)
	}

	// Verify we're at capacity
	assert.Equal(t, maxKeys, atomic.LoadInt64(&store.keyCount), "Should have max keys")

	// Additional new key should fail open (allow request, don't create limiter)
	allowed, _, err := store.Allow(ctx, "overflow-key", config)
	require.NoError(t, err)
	assert.True(t, allowed, "Overflow request should fail open (be allowed)")

	// Verify key count hasn't increased
	assert.Equal(t, maxKeys, atomic.LoadInt64(&store.keyCount), "Key count should not exceed max")
}

// TestMemoryRateLimiterStore_ConcurrentLoadOrStore tests concurrent key creation.
func TestMemoryRateLimiterStore_ConcurrentLoadOrStore(t *testing.T) {
	config := RateLimiterConfig{
		RequestsPerSecond: 100,
		Burst:             10,
	}

	store := NewMemoryRateLimiterStore(config).(*memoryRateLimiterStore)
	ctx := context.Background()

	var wg sync.WaitGroup

	const (
		numGoroutines = 100
		key           = "concurrent-test-key"
	)

	successCount := int64(0)

	// Launch many goroutines trying to access the same key concurrently
	for i := 0; i < numGoroutines; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			allowed, _, err := store.Allow(ctx, key, config)
			if err == nil && allowed {
				atomic.AddInt64(&successCount, 1)
			}
		}()
	}

	wg.Wait()

	// Verify only one entry exists for this key
	entryCount := 0

	store.limiters.Range(func(k, _ any) bool {
		if k.(string) == key {
			entryCount++
		}

		return true
	})

	assert.Equal(t, 1, entryCount, "Should have exactly one entry for the key")
	assert.Equal(t, int64(1), atomic.LoadInt64(&store.keyCount), "Key count should be 1")

	// Some requests should succeed (burst allows up to 10), others should be rate limited
	assert.GreaterOrEqual(t, successCount, int64(1), "At least some requests should succeed")
	assert.LessOrEqual(t, successCount, int64(10)+1, "Not more than burst+1 should succeed due to timing")
}

// TestMemoryRateLimiterStore_CleanupDecrementsKeyCount tests that cleanup decrements key count.
func TestMemoryRateLimiterStore_CleanupDecrementsKeyCount(t *testing.T) {
	config := RateLimiterConfig{
		RequestsPerSecond: 10,
		Burst:             5,
	}

	store := NewMemoryRateLimiterStore(config).(*memoryRateLimiterStore)
	ctx := context.Background()

	// Add some entries
	for i := 0; i < 3; i++ {
		_, _, _ = store.Allow(ctx, fmt.Sprintf("key-%d", i), config)
	}

	assert.Equal(t, int64(3), atomic.LoadInt64(&store.keyCount), "Should have 3 keys")

	// Make all entries stale
	store.limiters.Range(func(_ any, value any) bool {
		entry := value.(*limiterEntry)
		atomic.StoreInt64(&entry.lastAccess, time.Now().Unix()-3600) // 1 hour ago

		return true
	})

	// Run cleanup
	store.cleanup(10 * time.Minute)

	// Verify key count is decremented
	assert.Equal(t, int64(0), atomic.LoadInt64(&store.keyCount), "Key count should be 0 after cleanup")
}

// errorfRecorder captures Errorf calls for asserting RateLimiter's invalid-config log.
type errorfRecorder struct {
	mu   sync.Mutex
	logs []string
}

func (r *errorfRecorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

func (r *errorfRecorder) entries() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string(nil), r.logs...)
}

func TestRateLimiter_InvalidConfigPassesThrough(t *testing.T) {
	tests := []struct {
		name    string
		config  RateLimiterConfig
		wantErr error
	}{
		{"zero values", RateLimiterConfig{}, errInvalidRequestsPerSecond},
		{"negative RequestsPerSecond", RateLimiterConfig{RequestsPerSecond: -1, Burst: 5}, errInvalidRequestsPerSecond},
		{"zero Burst", RateLimiterConfig{RequestsPerSecond: 10, Burst: 0}, errInvalidBurst},
		{"negative Burst", RateLimiterConfig{RequestsPerSecond: 10, Burst: -1}, errInvalidBurst},
		{"NaN RequestsPerSecond", RateLimiterConfig{RequestsPerSecond: math.NaN(), Burst: 5}, errInvalidRequestsPerSecond},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logger := &errorfRecorder{}
			metrics := newRateLimiterMockMetrics()

			var mw func(http.Handler) http.Handler

			require.NotPanics(t, func() {
				mw = RateLimiter(tc.config, metrics, WithRateLimiterLogger(logger))
			})

			handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))

			for i := 0; i < 10; i++ {
				rr := httptest.NewRecorder()
				handler.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody))

				assert.Equal(t, http.StatusOK, rr.Code, "request %d should pass through", i+1)
			}

			assert.Zero(t, metrics.GetCounter("app_http_rate_limit_exceeded_total"))

			logs := logger.entries()
			require.Len(t, logs, 1)
			assert.Contains(t, logs[0], "invalid rate limiter config")
			assert.Contains(t, logs[0], tc.wantErr.Error())
			assert.Contains(t, logs[0], "rate limiting is disabled")
		})
	}
}

func TestRateLimiter_InvalidConfigWithoutLoggerLogsToStderr(t *testing.T) {
	tests := []struct {
		name string
		opts []RateLimiterOption
	}{
		{"no option", nil},
		{"nil logger option", []RateLimiterOption{WithRateLimiterLogger(nil)}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var mw func(http.Handler) http.Handler

			logs := testutil.StderrOutputForFunc(func() {
				mw = RateLimiter(RateLimiterConfig{}, nil, tc.opts...)
			})

			assert.Contains(t, logs, "invalid rate limiter config")
			assert.Contains(t, logs, errInvalidRequestsPerSecond.Error())

			rr := httptest.NewRecorder()
			mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})).ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody))

			assert.Equal(t, http.StatusOK, rr.Code)
		})
	}
}

func TestRateLimiter_ValidConfigWithLoggerStillLimits(t *testing.T) {
	logger := &errorfRecorder{}
	config := RateLimiterConfig{RequestsPerSecond: 1, Burst: 1}
	config.Store = NewMemoryRateLimiterStore(config)

	t.Cleanup(config.Store.StopCleanup)

	handler := RateLimiter(config, nil, WithRateLimiterLogger(logger))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	codes := make([]int, 0, 2)

	for i := 0; i < 2; i++ {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody))
		codes = append(codes, rr.Code)
	}

	assert.Equal(t, []int{http.StatusOK, http.StatusTooManyRequests}, codes)
	assert.Empty(t, logger.entries())
}

// countingStore records calls so tests can assert a store is left untouched.
type countingStore struct {
	allowCalls   atomic.Int32
	cleanupCalls atomic.Int32
}

func (s *countingStore) Allow(context.Context, string, RateLimiterConfig) (bool, time.Duration, error) {
	s.allowCalls.Add(1)

	return true, 0, nil
}

func (s *countingStore) StartCleanup(context.Context) { s.cleanupCalls.Add(1) }

func (*countingStore) StopCleanup() {}

func TestRateLimiter_InvalidConfigLeavesStoreUntouched(t *testing.T) {
	store := &countingStore{}
	config := RateLimiterConfig{RequestsPerSecond: 10, Burst: 0, Store: store}

	handler := RateLimiter(config, nil, WithRateLimiterLogger(&errorfRecorder{}))(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody))

	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Zero(t, store.cleanupCalls.Load(), "cleanup must not start for an invalid config")
	assert.Zero(t, store.allowCalls.Load(), "store must not be consulted for an invalid config")
}

func TestRateLimiter_NegativeMaxKeysStillLimits(t *testing.T) {
	const correction = "invalid rate limiter MaxKeys -1; falling back to the default key limit"

	tests := []struct {
		name    string
		store   RateLimiterStore
		expLogs []string
	}{
		{"default store logs the correction", nil, []string{correction}},
		{"caller-supplied store owns its bound", NewMemoryRateLimiterStore(RateLimiterConfig{RequestsPerSecond: 1, Burst: 1}), nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logger := &errorfRecorder{}
			config := RateLimiterConfig{RequestsPerSecond: 1, Burst: 1, MaxKeys: -1, Store: tc.store}

			handler := RateLimiter(config, nil, WithRateLimiterLogger(logger))(
				http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))

			codes := make([]int, 0, 2)

			for i := 0; i < 2; i++ {
				rr := httptest.NewRecorder()
				handler.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody))
				codes = append(codes, rr.Code)
			}

			assert.Equal(t, []int{http.StatusOK, http.StatusTooManyRequests}, codes)
			assert.Equal(t, tc.expLogs, logger.entries())
		})
	}
}

func TestNewMemoryRateLimiterStore_MaxKeysDefault(t *testing.T) {
	tests := []struct {
		name       string
		maxKeys    int64
		expMaxKeys int64
	}{
		{"unset uses default", 0, defaultMaxKeys},
		{"negative uses default instead of unbounded", -1, defaultMaxKeys},
		{"positive is kept", 5, 5},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := NewMemoryRateLimiterStore(RateLimiterConfig{RequestsPerSecond: 1, Burst: 1, MaxKeys: tc.maxKeys})

			assert.Equal(t, tc.expMaxKeys, store.(*memoryRateLimiterStore).maxKeys)
		})
	}
}

func TestRateLimiter_MaxKeysOverflowLogsOnceAndCounts(t *testing.T) {
	logger := &errorfRecorder{}
	metrics := newRateLimiterMockMetrics()
	config := RateLimiterConfig{RequestsPerSecond: 1, Burst: 1, PerIP: true, MaxKeys: 1}

	handler := RateLimiter(config, metrics, WithRateLimiterLogger(logger))(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))

	for _, addr := range []string{"10.0.0.1:1000", "10.0.0.2:1000", "10.0.0.3:1000"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
		req.RemoteAddr = addr

		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)

		assert.Equal(t, http.StatusOK, rr.Code, "client %s must be let through", addr)
	}

	logs := logger.entries()
	require.Len(t, logs, 1)
	assert.Contains(t, logs[0], "key limit")
	assert.Equal(t, 2, metrics.GetCounter("app_http_rate_limit_max_keys_exceeded_total"))
}

func TestMemoryRateLimiterStore_OverflowHookNilSafe(t *testing.T) {
	store := NewMemoryRateLimiterStore(RateLimiterConfig{RequestsPerSecond: 1, Burst: 1, MaxKeys: 1})

	require.NotPanics(t, func() {
		allowed, _, err := store.Allow(t.Context(), "a", RateLimiterConfig{})
		require.NoError(t, err)
		assert.True(t, allowed)

		allowed, _, err = store.Allow(t.Context(), "b", RateLimiterConfig{})
		require.NoError(t, err)
		assert.True(t, allowed)
	})
}

func TestMemoryRateLimiterStore_OverflowLogResetsAfterCleanup(t *testing.T) {
	logger := &errorfRecorder{}
	opts := &rateLimiterOptions{logger: logger}
	store := opts.storeFor(RateLimiterConfig{RequestsPerSecond: 1, Burst: 1, MaxKeys: 1}, nil).(*memoryRateLimiterStore)

	for _, key := range []string{"a", "b", "c"} {
		_, _, err := store.Allow(t.Context(), key, RateLimiterConfig{})
		require.NoError(t, err)
	}

	require.Len(t, logger.entries(), 1)

	store.cleanup(time.Hour) // nothing is stale, but a pass still ends the window

	_, _, err := store.Allow(t.Context(), "d", RateLimiterConfig{})
	require.NoError(t, err)

	assert.Len(t, logger.entries(), 2)
}
