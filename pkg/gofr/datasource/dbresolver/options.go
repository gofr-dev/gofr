package dbresolver

import (
	"math"
	"time"

	"go.opentelemetry.io/otel/trace"
)

// Option is a function type for configuring the resolver.
type Option func(*Resolver)

func withTracer(tracer trace.Tracer) Option {
	return func(r *Resolver) {
		r.tracer = tracer
	}
}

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
// and for how many seconds a replica with an open breaker is skipped, in the same units as
// Config.MaxFailures and Config.TimeoutSec. A zero value keeps the default: 5 failures, 30 seconds.
func WithCircuitBreaker(maxFailures, timeoutSec uint32) Option {
	return func(r *Resolver) {
		if maxFailures > 0 {
			r.breakerMaxFailures = int32(min(maxFailures, math.MaxInt32))
		}

		if timeoutSec > 0 {
			r.breakerTimeout = time.Duration(timeoutSec) * time.Second
		}
	}
}
