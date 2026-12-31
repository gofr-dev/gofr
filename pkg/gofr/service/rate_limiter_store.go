package service

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	gofrRedis "gofr.dev/pkg/gofr/datasource/redis"
)

const (
	cleanupInterval = 5 * time.Minute  // How often to clean up unused buckets
	bucketTTL       = 10 * time.Minute // How long to keep unused buckets
)

// RateLimiterStore abstracts the storage and cleanup for rate limiter buckets.
type RateLimiterStore interface {
	Allow(ctx context.Context, key string, config RateLimiterConfig) (allowed bool, retryAfter time.Duration, err error)
	StartCleanup(ctx context.Context)
	StopCleanup()
}

// maxRefillPeriod (2^61 ns, about 73 years) bounds both the time to accrue one token and the burst credit
// (Burst*interval). Keeping the theoretical arrival time within now+2*maxRefillPeriod means it never overflows an int64.
const maxRefillPeriod = int64(1) << 61

// evictedTAT marks a bucket that cleanup has evicted. No live TAT reaches it, since a live TAT stays below
// now+2*maxRefillPeriod.
const evictedTAT = math.MaxInt64

// tokenBucket is a lock-free token bucket implemented as a GCRA (generic cell rate algorithm):
// the whole state is one int64, the theoretical arrival time (TAT) of the next conforming request,
// so fractional refill rates need no floating point and every update is a single CAS.
type tokenBucket struct {
	tat           int64 // Theoretical arrival time, nanoseconds on the owning store's clock; accessed atomically
	interval      int64 // Nanoseconds needed to accrue one token, in [1, maxRefillPeriod]
	burstInterval int64 // Burst * interval, burst capped so this stays in [0, maxRefillPeriod]
}

// bucketEntry holds bucket with last access time for cleanup.
type bucketEntry struct {
	bucket     *tokenBucket
	lastAccess int64 // Nanoseconds on the owning store's clock; accessed atomically
}

// newTokenBucket creates a token bucket that starts full. The refill interval is rounded up to a whole nanosecond,
// so the enforced rate never exceeds the configured one; only a burst whose credit would exceed maxRefillPeriod is
// reduced to the largest burst that fits.
func newTokenBucket(config *RateLimiterConfig) *tokenBucket {
	interval := refillInterval(config) // in [1, maxRefillPeriod], so the division below is at least 1
	burst := min(max(int64(config.Burst), 0), maxRefillPeriod/interval)

	return &tokenBucket{interval: interval, burstInterval: burst * interval}
}

// refillInterval returns the nanoseconds needed to accrue one token, rounded up and clamped to [1, maxRefillPeriod].
// Invalid values, only reachable when a caller skips Validate, get the same defaults that Validate applies:
// a Requests that Validate rejects becomes defaultRequestsPerMinute, and a non-positive Window becomes defaultWindow.
func refillInterval(config *RateLimiterConfig) int64 {
	requests, window := config.Requests, float64(config.Window)

	if !isValidRequests(requests) {
		requests = defaultRequestsPerMinute
	}

	if window <= 0 {
		window = float64(defaultWindow)
	}

	// Rounding up fails closed: a rate that does not divide the window is enforced just below the configured rate.
	interval := math.Ceil(window / requests)
	if interval > float64(maxRefillPeriod) {
		return maxRefillPeriod
	}

	return max(int64(interval), 1)
}

// allowAt checks if a token can be consumed at the given time, in nanoseconds on the owning store's clock.
// It reports evicted, and consumes nothing, when cleanup has evicted the bucket; the caller must use a new one.
func (tb *tokenBucket) allowAt(now int64) (allowed bool, waitTime time.Duration, evicted bool) {
	for {
		oldTAT := atomic.LoadInt64(&tb.tat)
		if oldTAT == evictedTAT {
			return false, 0, true
		}

		// A stored TAT is at most burstInterval ahead of the time it was set, so newTAT stays below
		// now+2*maxRefillPeriod and cannot overflow.
		newTAT := max(oldTAT, now) + tb.interval

		if wait := newTAT - now - tb.burstInterval; wait > 0 {
			return false, max(time.Duration(wait), time.Millisecond), false
		}

		if atomic.CompareAndSwapInt64(&tb.tat, oldTAT, newTAT) {
			return true, 0, false
		}
	}
}

// evictAt marks the bucket evicted if it has fully refilled at the given time, so that it holds exactly the
// state of a new bucket. The single CAS makes the check and the mark atomic: a request that consumes a token
// first makes the eviction fail, and a request that comes after it sees the mark.
func (tb *tokenBucket) evictAt(now int64) bool {
	tat := atomic.LoadInt64(&tb.tat)

	return tat <= now && atomic.CompareAndSwapInt64(&tb.tat, tat, evictedTAT)
}

// LocalRateLimiterStore implements RateLimiterStore using in-memory buckets.
type LocalRateLimiterStore struct {
	buckets         *sync.Map
	stopCh          chan struct{}
	stopOnce        sync.Once
	cleanupInterval time.Duration
	// epoch carries a monotonic clock reading. Bucket times are nanoseconds since epoch, so a wall-clock step
	// (an NTP correction, a VM resume) neither blocks nor frees a bucket.
	epoch time.Time
}

func NewLocalRateLimiterStore() *LocalRateLimiterStore {
	return &LocalRateLimiterStore{
		buckets:         &sync.Map{},
		stopCh:          make(chan struct{}),
		cleanupInterval: cleanupInterval,
		epoch:           time.Now(),
	}
}

func (l *LocalRateLimiterStore) Allow(_ context.Context, key string, config RateLimiterConfig) (bool, time.Duration, error) {
	allowed, retryAfter := l.allowAt(key, &config, l.now())

	return allowed, retryAfter, nil
}

// now returns the store's clock: monotonic nanoseconds since the store was created.
func (l *LocalRateLimiterStore) now() int64 {
	return int64(time.Since(l.epoch))
}

// allowAt checks the bucket for key at the given time on the store's clock, creating a full bucket on first use.
func (l *LocalRateLimiterStore) allowAt(key string, config *RateLimiterConfig, now int64) (allowed bool, retryAfter time.Duration) {
	for {
		// Load first so the steady-state path does not build a bucket only for LoadOrStore to discard it.
		value, ok := l.buckets.Load(key)
		if !ok {
			value, _ = l.buckets.LoadOrStore(key, &bucketEntry{
				bucket:     newTokenBucket(config),
				lastAccess: now,
			})
		}

		entry := value.(*bucketEntry)

		atomic.StoreInt64(&entry.lastAccess, now)

		allowed, retryAfter, evicted := entry.bucket.allowAt(now)
		if !evicted {
			return allowed, retryAfter
		}

		// Cleanup evicted this bucket between our load and our request. Drop it, unless cleanup already has,
		// and retry with a new bucket.
		l.buckets.CompareAndDelete(key, value)
	}
}

func (l *LocalRateLimiterStore) StartCleanup(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(l.cleanupInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				l.cleanupExpiredBuckets()
			case <-l.stopCh:
				return
			case <-ctx.Done():
				return
			}
		}
	}()
}

func (l *LocalRateLimiterStore) StopCleanup() {
	l.stopOnce.Do(func() {
		if l.stopCh != nil {
			close(l.stopCh)
		}
	})
}

func (l *LocalRateLimiterStore) cleanupExpiredBuckets() {
	l.cleanupAt(l.now())
}

// cleanupAt removes the buckets that, at the given time on the store's clock, have been idle for longer than
// bucketTTL and have fully refilled. A bucket that still owes credit is kept: deleting it would hand the next
// caller a fresh, full bucket, which lets a slow limiter (where Burst*interval exceeds bucketTTL) through early.
// evictAt marks a bucket before it is deleted, so a request racing the cleanup cannot spend a token on a bucket
// that is about to be dropped.
func (l *LocalRateLimiterStore) cleanupAt(now int64) {
	cutoff := now - int64(bucketTTL)

	l.buckets.Range(func(key, value any) bool {
		entry := value.(*bucketEntry)
		if atomic.LoadInt64(&entry.lastAccess) < cutoff && entry.bucket.evictAt(now) {
			l.buckets.CompareAndDelete(key, value)
		}

		return true
	})
}

// tokenBucketScript is a Lua script for atomic token bucket rate limiting in Redis.
// Tokens are stored as a float so that partial refills carry over between calls, and the refill rate is
// derived from the window in nanoseconds so that sub-second and non-integer windows are honored.
//
//nolint:gosec // This is a Lua script for Redis, not credentials
const tokenBucketScript = `
local key = KEYS[1]
local burst = tonumber(ARGV[1])
local requests = tonumber(ARGV[2])
local window_ns = tonumber(ARGV[3])
local ttl = tonumber(ARGV[4])
local now = tonumber(ARGV[5])

-- Fetch bucket
local bucket = redis.call("HMGET", key, "tokens", "last_refill")
local tokens = tonumber(bucket[1])
local last_refill = tonumber(bucket[2])

if tokens == nil then
    tokens = burst
    last_refill = now
end

-- Refill continuously and keep the fraction. The refill clock never moves backwards, so a caller whose
-- clock lags behind another caller's does not earn the same elapsed time twice.
if now > last_refill then
    tokens = tokens + (now - last_refill) * requests / window_ns
    last_refill = now
end

tokens = math.min(burst, tokens)

local allowed = 0
local retry_after = 0

if tokens >= 1 then
    allowed = 1
    tokens = tokens - 1
else
    retry_after = math.ceil((1 - tokens) * window_ns / requests / 1e6) -- ms
end

redis.call("HSET", key, "tokens", tokens, "last_refill", last_refill)
redis.call("EXPIRE", key, ttl)

return {allowed, retry_after}
`

// redisBucketTTL returns how long, in whole seconds, a Redis bucket key is kept after its last use: the time an
// empty bucket takes to refill completely, and never less than bucketTTL. Expiring a key earlier would hand the
// next caller a full bucket before it has earned one, which lets a slow limiter through early.
func redisBucketTTL(config *RateLimiterConfig) int64 {
	fullRefill := newTokenBucket(config).burstInterval // capped at maxRefillPeriod, so the addition cannot overflow
	second := int64(time.Second)

	return max(int64(bucketTTL/time.Second), (fullRefill+second-1)/second)
}

// RedisRateLimiterStore implements RateLimiterStore using Redis.
type RedisRateLimiterStore struct {
	client *gofrRedis.Redis
}

func NewRedisRateLimiterStore(client *gofrRedis.Redis) *RedisRateLimiterStore {
	return &RedisRateLimiterStore{client: client}
}

func (r *RedisRateLimiterStore) Allow(ctx context.Context, key string, config RateLimiterConfig) (bool, time.Duration, error) {
	return r.allowAt(ctx, key, config, time.Now().UnixNano())
}

// allowAt runs the token bucket script for key at the given Unix nanosecond time.
func (r *RedisRateLimiterStore) allowAt(ctx context.Context, key string, config RateLimiterConfig,
	now int64) (bool, time.Duration, error) {
	cmd := r.client.Eval(
		ctx,
		tokenBucketScript,
		[]string{"gofr:ratelimit:" + key},
		config.Burst,                // ARGV[1]: burst
		config.Requests,             // ARGV[2]: requests
		config.Window.Nanoseconds(), // ARGV[3]: window_ns
		redisBucketTTL(&config),     // ARGV[4]: ttl (seconds)
		now,                         // ARGV[5]: now (nanoseconds)
	)

	result, err := cmd.Result()
	if err != nil {
		return true, 0, err // Fail open
	}

	resultArray, ok := result.([]any)
	if !ok || len(resultArray) != 2 {
		return true, 0, errInvalidRedisResultType // Fail open
	}

	allowed, _ := toInt64(resultArray[0])
	retryAfterMs, _ := toInt64(resultArray[1])

	return allowed == 1, time.Duration(retryAfterMs) * time.Millisecond, nil
}

func (*RedisRateLimiterStore) StartCleanup(_ context.Context) {
	// No-op: Redis handles cleanup automatically via EXPIRE commands in Lua script.
}

func (*RedisRateLimiterStore) StopCleanup() {
	// No-op: Redis handles cleanup automatically.
}

// toInt64 safely converts Redis result to int64.
func toInt64(i any) (int64, error) {
	switch v := i.(type) {
	case int64:
		return v, nil
	case int:
		return int64(v), nil
	case float64:
		return int64(v), nil
	case string:
		if v == "" {
			return 0, nil
		}

		return strconv.ParseInt(v, 10, 64)
	default:
		return 0, fmt.Errorf("%w: %T", errInvalidRedisResultType, i)
	}
}
