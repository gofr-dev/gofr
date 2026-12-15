package dbresolver

import (
	"sync/atomic"
	"time"
)

type circuitBreakerState int32

const (
	circuitStateClosed   circuitBreakerState = 0
	circuitStateOpen     circuitBreakerState = 1
	circuitStateHalfOpen circuitBreakerState = 2
)

// Names reported for each circuit breaker state in the health check details.
const (
	circuitStateClosedName   = "CLOSED"
	circuitStateOpenName     = "OPEN"
	circuitStateHalfOpenName = "HALF_OPEN"
)

// Circuit breaker for replica health with atomic operations.
type circuitBreaker struct {
	failures    atomic.Int32
	lastFailure atomic.Int64 // Unix nanoseconds of the last failure; 0 means no recent failure.
	state       atomic.Int32 // A circuitBreakerState, held by value so CompareAndSwap compares states.
	maxFailures int32
	timeout     time.Duration
}

// newCircuitBreaker returns a closed circuit breaker: circuitStateClosed is the zero value of state.
func newCircuitBreaker(maxFailures int32, timeout time.Duration) *circuitBreaker {
	return &circuitBreaker{
		maxFailures: maxFailures,
		timeout:     timeout,
	}
}

func (cb *circuitBreaker) currentState() circuitBreakerState {
	return circuitBreakerState(cb.state.Load())
}

func (cb *circuitBreaker) allowRequest() bool {
	if cb.currentState() != circuitStateOpen {
		return true
	}

	lastFailure := cb.lastFailure.Load()
	if lastFailure == 0 {
		return true
	}

	if time.Since(time.Unix(0, lastFailure)) <= cb.timeout {
		return false
	}

	// Move from open to half-open. If another goroutine changed the state since
	// the check above, the swap fails and this request is not let through.
	return cb.state.CompareAndSwap(int32(circuitStateOpen), int32(circuitStateHalfOpen))
}

func (cb *circuitBreaker) recordSuccess() {
	cb.failures.Store(0)
	cb.lastFailure.Store(0)
	cb.state.Store(int32(circuitStateClosed))
}

func (cb *circuitBreaker) recordFailure() {
	failures := cb.failures.Add(1)

	cb.lastFailure.Store(time.Now().UnixNano())

	if failures >= cb.maxFailures {
		cb.state.Store(int32(circuitStateOpen))
	}
}
