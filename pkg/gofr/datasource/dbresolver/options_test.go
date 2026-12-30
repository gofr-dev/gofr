package dbresolver

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newResolverWithOptions(t *testing.T, replicaCount int, opts ...Option) *Resolver {
	t.Helper()

	ctrl, mockPrimary, replicas, mockLogger, mockMetrics := setupNewResolverTest(t, replicaCount, true)
	t.Cleanup(ctrl.Finish)

	r, ok := NewResolver(mockPrimary, replicas, mockLogger, mockMetrics, opts...).(*Resolver)
	require.True(t, ok)

	return r
}

func TestWithCircuitBreaker(t *testing.T) {
	tests := []struct {
		desc           string
		maxFailures    uint32
		timeoutSec     uint32
		expMaxFailures int32
		expTimeout     time.Duration
	}{
		{desc: "custom values", maxFailures: 1, timeoutSec: 5, expMaxFailures: 1, expTimeout: 5 * time.Second},
		{desc: "zero keeps both defaults", expMaxFailures: defaultMaxFailures, expTimeout: defaultTimeoutSec * time.Second},
		{desc: "zero timeout keeps default timeout", maxFailures: 3,
			expMaxFailures: 3, expTimeout: defaultTimeoutSec * time.Second},
		{desc: "zero max failures keeps default max failures", timeoutSec: 7,
			expMaxFailures: defaultMaxFailures, expTimeout: 7 * time.Second},
		{desc: "max failures above int32 is clamped", maxFailures: math.MaxUint32, timeoutSec: 1,
			expMaxFailures: math.MaxInt32, expTimeout: time.Second},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			r := newResolverWithOptions(t, 2, WithCircuitBreaker(tc.maxFailures, tc.timeoutSec))

			require.Len(t, r.replicas, 2)

			for i, replica := range r.replicas {
				assert.Equal(t, tc.expMaxFailures, replica.breaker.maxFailures, "replica %d maxFailures", i)
				assert.Equal(t, tc.expTimeout, replica.breaker.timeout, "replica %d timeout", i)
			}
		})
	}
}

func TestWithCircuitBreaker_OpensAtConfiguredThreshold(t *testing.T) {
	r := newResolverWithOptions(t, 1, WithCircuitBreaker(2, 60))
	breaker := r.replicas[0].breaker

	breaker.recordFailure()
	assert.True(t, breaker.allowRequest(), "breaker opened after 1 failure, want 2")

	breaker.recordFailure()
	assert.False(t, breaker.allowRequest(), "breaker still closed after 2 failures")
}

func TestWithCircuitBreaker_OrderIndependent(t *testing.T) {
	before := newResolverWithOptions(t, 1, WithCircuitBreaker(2, 1), WithStrategy(NewRandomStrategy()))
	after := newResolverWithOptions(t, 1, WithStrategy(NewRandomStrategy()), WithCircuitBreaker(2, 1))

	for _, r := range []*Resolver{before, after} {
		assert.Equal(t, int32(2), r.replicas[0].breaker.maxFailures)
		assert.Equal(t, time.Second, r.replicas[0].breaker.timeout)
	}
}
