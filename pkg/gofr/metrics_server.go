package gofr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/http/middleware"
	"gofr.dev/pkg/gofr/internal/untraced"
	"gofr.dev/pkg/gofr/metrics"
)

type metricServer struct {
	port int
	// healthCacheTTL is the cache TTL of the /health route; see metricsHealthCacheTTL.
	healthCacheTTL time.Duration
	// srvMu guards srv and stopped; see the note on httpServer.stopped for why a
	// nil srv alone cannot tell Shutdown whether a start is still coming.
	srvMu   sync.Mutex
	srv     *http.Server
	stopped bool
}

func newMetricServer(port int) *metricServer {
	return &metricServer{port: port}
}

func (m *metricServer) Run(c *container.Container) {
	if m != nil {
		c.Logf("Starting metrics server on port: %d", m.port)

		// Assign under the lock, then serve on the local copy so the blocking
		// ListenAndServe call never holds it while Shutdown reads srv.
		srv := &http.Server{
			Addr:              fmt.Sprintf(":%d", m.port),
			Handler:           newMetricsMux(c, m.healthCacheTTL),
			ReadHeaderTimeout: 5 * time.Second,
		}

		m.srvMu.Lock()

		if m.stopped {
			m.srvMu.Unlock()
			c.Logf("Metrics server was shut down before it started on port: %d", m.port)

			return
		}

		m.srv = srv
		m.srvMu.Unlock()

		err := srv.ListenAndServe()

		if !errors.Is(err, http.ErrServerClosed) {
			c.Errorf("error while listening to metrics server, err: %v", err)
		}
	}
}

func (m *metricServer) Shutdown(ctx context.Context) error {
	m.srvMu.Lock()
	m.stopped = true
	srv := m.srv
	m.srvMu.Unlock()

	if srv == nil {
		return nil
	}

	return ShutdownWithContext(ctx, func(ctx context.Context) error {
		return srv.Shutdown(ctx)
	}, nil)
}

// healthCacheTTLKey is the setting Container.Health caches by; see the container package.
const healthCacheTTLKey = "HEALTH_CACHE_TTL"

// defaultMetricsHealthCacheTTL is how long the metrics /health route serves one result when
// HEALTH_CACHE_TTL is unset. The route is unauthenticated and every uncached request checks
// every dependency, so without it anything that can reach the port sets the check rate.
const defaultMetricsHealthCacheTTL = 5 * time.Second

// metricsHealthCacheTTL returns the cache TTL of the metrics /health route itself. It is the
// default only while HEALTH_CACHE_TTL is unset. Any value there — a duration, or 0 or
// "disabled" to turn caching off — is the operator's choice and Container.Health applies it,
// so the route adds no second layer of staleness on top.
//
// The default lives on this route, not in Container.Health, so the public
// /.well-known/health endpoint keeps answering from a fresh round of checks.
func metricsHealthCacheTTL(conf config.Config) time.Duration {
	if conf == nil || strings.TrimSpace(conf.Get(healthCacheTTLKey)) != "" {
		return 0
	}

	return defaultMetricsHealthCacheTTL
}

// newMetricsMux builds the metrics server's router: /metrics and /debug/pprof come from
// metrics.GetHandler, and the detailed health map is served at /health for ops tooling —
// the counterpart to the redacted public /.well-known/health endpoint. The /health route
// is registered here rather than inside metrics.GetHandler so that function's exported
// signature, and the metrics package's independence from container, stay untouched.
func newMetricsMux(c *container.Container, healthCacheTTL time.Duration) http.Handler {
	mux := http.NewServeMux()
	health := middleware.Tracer(detailedHealthHandler(c, healthCacheTTL))

	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		health.ServeHTTP(w, r.WithContext(untraced.Skip(r.Context())))
	})
	mux.Handle("/", metrics.GetHandler(c.Metrics()))

	return mux
}

// healthBodyCache holds the last encoded body of the metrics /health route for ttl.
// A zero ttl never hits.
type healthBodyCache struct {
	ttl time.Duration

	// Guarded by mu.
	mu       sync.Mutex
	result   healthBody
	storedAt time.Time
}

type healthBody struct {
	data     []byte
	degraded bool
}

func (h *healthBodyCache) get() (healthBody, bool) {
	if h.ttl == 0 {
		return healthBody{}, false
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	if h.result.data == nil || time.Since(h.storedAt) > h.ttl {
		return healthBody{}, false
	}

	return h.result, true
}

func (h *healthBodyCache) set(body healthBody) {
	if h.ttl == 0 {
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	h.result = body
	h.storedAt = time.Now()
}

// detailedHealthHandler serves the full map computed by Container.Health — per-dependency
// details included. It lives on the metrics port behind the same network boundary as
// /metrics and /debug/pprof, never on the public HTTP port, which is what makes serving
// the unredacted map acceptable. METRICS_PORT=0 disables the whole metrics server, this
// endpoint with it.
//
// The body is served from cache for cacheTTL; see metricsHealthCacheTTL. Requests that
// miss together still share one round of checks, because Container.Health collapses them.
func detailedHealthHandler(c *container.Container, cacheTTL time.Duration) http.HandlerFunc {
	cache := &healthBodyCache{ttl: cacheTTL}

	return func(w http.ResponseWriter, r *http.Request) {
		// The route carries no method matcher — deliberately, so any other method does
		// not fall through to the "/" catch-all and answer 404 for a path that exists.
		// HEAD is allowed for probes and uptime checkers that send it; net/http drops
		// the body and keeps the headers.
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", http.MethodGet+", "+http.MethodHead)
			http.Error(w, "method not allowed on health endpoint", http.StatusMethodNotAllowed)

			return
		}

		body, ok := cache.get()
		if !ok {
			var err error

			result, _ := c.Health(r.Context()).(map[string]any)
			body.degraded = result["status"] != statusUp

			body.data, err = json.Marshal(result)
			if err != nil {
				c.Errorf("failed to encode detailed health response: %v", err)
				http.Error(w, "failed to encode health response", http.StatusInternalServerError)

				return
			}

			cache.set(body)
		}

		if body.degraded {
			untraced.Degraded(r.Context())
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		_, _ = w.Write(body.data)
	}
}
