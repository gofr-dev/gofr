package dbresolver

import (
	"math"
	"time"
)

// Option is a function type for configuring the resolver.
type Option func(*Resolver)

// WithStrategy sets the strategy for the resolver.
func WithStrategy(strategy Strategy) Option {
	return func(r *Resolver) {
		r.strategy = strategy
	}
}

// WithFallback sets whether to fallback to primary on replica failure.
func WithFallback(fallback bool) Option {
	return func(r *Resolver) {
		r.readFallback = fallback
	}
}

func WithPrimaryRoutes(routes map[string]bool) Option {
	return func(r *Resolver) {
		r.primaryRoutes = routes
	}
}

// WithCircuitBreaker sets how many consecutive failed queries open a replica's circuit breaker,
// and how long a replica with an open breaker is skipped. A zero maxFailures, or a zero or
// negative timeout, keeps the default of 5 failures and 30 seconds.
func WithCircuitBreaker(maxFailures uint32, timeout time.Duration) Option {
	return func(r *Resolver) {
		if maxFailures > 0 {
			r.breakerMaxFailures = int32(min(maxFailures, math.MaxInt32))
		}

		if timeout > 0 {
			r.breakerTimeout = timeout
		}
	}
}
