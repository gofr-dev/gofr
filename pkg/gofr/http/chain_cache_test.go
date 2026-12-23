package http

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gorilla/mux"

	"gofr.dev/pkg/gofr/internal/ownmw"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

// TestChainCacheBuildsOncePerRoute pins the optimization itself: the middleware
// CONSTRUCTORS run once per route, not once per request.
//
// This is the whole point of the cache -- each constructor returns a fresh
// closure, so running them per request allocated one object per middleware on
// every request.
func TestChainCacheBuildsOncePerRoute(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherTrie)

	var built atomic.Int64

	r := NewRouter()
	r.Use(func(inner http.Handler) http.Handler {
		built.Add(1)

		return inner
	})

	r.Add(http.MethodGet, "/a", chainOKHandler())
	r.Add(http.MethodGet, "/b", chainOKHandler())

	for range 20 {
		serveBody(t, r, "/a")
	}

	for range 20 {
		serveBody(t, r, "/b")
	}

	// Two routes served: two chains built, regardless of request count.
	if got := built.Load(); got != 2 {
		t.Errorf("middleware constructor ran %d times for 2 routes over 40 requests; want 2", got)
	}
}

// TestChainCacheRunsMiddlewareEveryRequest is the other half, and the one that
// would catch a cache that memoized too much: the middleware BODY must still run
// on every single request. A chain cached as a no-op would silently disable
// tracing, logging, metrics and CORS for every GoFr service.
func TestChainCacheRunsMiddlewareEveryRequest(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherTrie)

	var ran atomic.Int64

	r := NewRouter()
	r.Use(func(inner http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ran.Add(1)
			inner.ServeHTTP(w, req)
		})
	})
	r.Add(http.MethodGet, "/x", chainOKHandler())

	const requests = 25
	for range requests {
		serveBody(t, r, "/x")
	}

	if got := ran.Load(); got != requests {
		t.Errorf("middleware body ran %d times over %d requests; want %d", got, requests, requests)
	}
}

// TestChainCacheOrderIsPreserved pins that memoising does not reorder the chain.
// GoFr's ordering is load-bearing: Tracer must be outermost so the whole request
// sits inside its span, and Logging must wrap Metrics so both share one status
// writer.
func TestChainCacheOrderIsPreserved(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherTrie)

	var (
		mu    sync.Mutex
		order []string
	)

	record := func(name string) mux.MiddlewareFunc {
		return func(inner http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				mu.Lock()

				order = append(order, name)
				mu.Unlock()

				inner.ServeHTTP(w, req)
			})
		}
	}

	r := NewRouter()
	r.Use(record("first"), record("second"), record("third"))
	r.Add(http.MethodGet, "/o", chainOKHandler())

	// Twice: the second request is served from the cache, and must order the
	// same as the first.
	for range 2 {
		mu.Lock()
		order = order[:0]
		mu.Unlock()

		serveBody(t, r, "/o")

		mu.Lock()
		got := fmt.Sprint(order)
		mu.Unlock()

		if want := "[first second third]"; got != want {
			t.Errorf("chain order %s, want %s", got, want)
		}
	}
}

// TestChainCacheIsPerRoute pins that two routes get their own chains rather than
// one route being served another's handler -- the failure a cache keyed too
// loosely would produce, and one that would route traffic to the wrong handler.
func TestChainCacheIsPerRoute(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherTrie)

	r := NewRouter()
	r.Use(func(inner http.Handler) http.Handler { return inner })

	for _, name := range []string{"alpha", "beta", "gamma"} {
		body := name
		r.NewRoute().Methods(http.MethodGet).Path("/" + name).
			Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
	}

	// Twice each, interleaved, so a cache collision shows up as a wrong body.
	for range 3 {
		for _, name := range []string{"alpha", "beta", "gamma"} {
			if got := serveBody(t, r, "/"+name); got != name {
				t.Errorf("GET /%s returned %q", name, got)
			}
		}
	}
}

// TestChainCacheConcurrentFirstRequests pins that concurrent first requests to
// the same route do not corrupt the cache or drop middleware. The cache is
// populated on first use, so this is the window where a race would live.
func TestChainCacheConcurrentFirstRequests(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherTrie)

	var ran atomic.Int64

	r := NewRouter()
	r.Use(func(inner http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ran.Add(1)
			inner.ServeHTTP(w, req)
		})
	})
	r.Add(http.MethodGet, "/race", chainOKHandler())

	const n = 64

	var wg sync.WaitGroup

	for range n {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if got := serveBody(t, r, "/race"); got != "ok" {
				t.Errorf("body %q", got)
			}
		}()
	}

	wg.Wait()

	if got := ran.Load(); got != n {
		t.Errorf("middleware body ran %d times over %d concurrent requests; want %d", got, n, n)
	}
}

// TestMuxPathUnaffectedByChainCache pins that the default matcher still behaves
// exactly as before -- the cache lives only on the trie path.
func TestMuxPathUnaffectedByChainCache(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherMux)

	var ran atomic.Int64

	r := NewRouter()
	r.Use(func(inner http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ran.Add(1)
			inner.ServeHTTP(w, req)
		})
	})
	r.Add(http.MethodGet, "/m", chainOKHandler())

	const requests = 10
	for range requests {
		if got := serveBody(t, r, "/m"); got != "ok" {
			t.Fatalf("body %q", got)
		}
	}

	if got := ran.Load(); got != requests {
		t.Errorf("middleware body ran %d times; want %d", got, requests)
	}
}

// TestMuxChainCacheBuildsOncePerRoute pins the optimization in the default matcher: the middleware
// constructors run once per route, not once per request.
func TestMuxChainCacheBuildsOncePerRoute(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherMux)

	var built atomic.Int64

	r := NewRouter()
	r.Use(ownmw.Mark(func(inner http.Handler) http.Handler {
		built.Add(1)

		return inner
	}))

	r.Add(http.MethodGet, "/a", chainOKHandler())
	r.Add(http.MethodGet, "/b", chainOKHandler())

	for range 20 {
		serveBody(t, r, "/a")
	}

	for range 20 {
		serveBody(t, r, "/b")
	}

	if got := built.Load(); got != 2 {
		t.Errorf("middleware constructor ran %d times for 2 routes over 40 requests; want 2", got)
	}
}

// TestMuxChainCacheKeepsGetAndHeadOnOneChain pins that a GET route, which also answers HEAD, is a
// single route with a single chain, and the middleware body still runs per request.
func TestMuxChainCacheKeepsGetAndHeadOnOneChain(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherMux)

	var built, ran atomic.Int64

	r := NewRouter()
	r.Use(ownmw.Mark(func(inner http.Handler) http.Handler {
		built.Add(1)

		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ran.Add(1)
			inner.ServeHTTP(w, req)
		})
	}))
	r.Add(http.MethodGet, "/g", chainOKHandler())

	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodGet, http.MethodHead} {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), m, "/g", http.NoBody))
	}

	if built.Load() != 1 || ran.Load() != 4 {
		t.Errorf("built=%d ran=%d; want built=1 ran=4", built.Load(), ran.Load())
	}
}

// TestMuxChainCacheOrderIsPreserved pins that the cached chain keeps registration order,
// outermost first, on the first request and on cached ones.
func TestMuxChainCacheOrderIsPreserved(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherMux)

	var order []string

	record := func(name string) mux.MiddlewareFunc {
		return ownmw.Mark(func(inner http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				order = append(order, name)

				inner.ServeHTTP(w, req)
			})
		})
	}

	r := NewRouter()
	r.Use(record("first"))
	r.Use(record("second"), record("third"))
	r.Add(http.MethodGet, "/o", chainOKHandler())

	for range 3 {
		order = order[:0]

		serveBody(t, r, "/o")

		if got := strings.Join(order, ","); got != "first,second,third" {
			t.Errorf("middleware order = %q; want first,second,third", got)
		}
	}
}

// TestMuxChainCacheKeepsRouteContext pins that mux.Vars and mux.CurrentRoute stay visible to both a
// middleware and the handler, on the first request and on cached ones, with a distinct value per
// request on the same cached chain.
func TestMuxChainCacheKeepsRouteContext(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherMux)

	var mwID, mwTmpl string

	r := NewRouter()
	r.Use(ownmw.Mark(func(inner http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			mwID = mux.Vars(req)["id"]
			if route := mux.CurrentRoute(req); route != nil {
				mwTmpl, _ = route.GetPathTemplate()
			}

			inner.ServeHTTP(w, req)
		})
	}))
	r.Add(http.MethodGet, "/items/{id}", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		tmpl := ""
		if route := mux.CurrentRoute(req); route != nil {
			tmpl, _ = route.GetPathTemplate()
		}

		_, _ = w.Write([]byte(mux.Vars(req)["id"] + "|" + tmpl)) //nolint:gosec // test handler echoing its own path parameter.
	}))

	for _, id := range []string{"1", "2", "3"} {
		if got := serveBody(t, r, "/items/"+id); got != id+"|/items/{id}" {
			t.Errorf("handler saw %q for id %s", got, id)
		}

		if mwID != id || mwTmpl != "/items/{id}" {
			t.Errorf("middleware saw id=%q template=%q for id %s", mwID, mwTmpl, id)
		}
	}
}

// TestMuxChainCacheUnownedRouteComposesPerRequest pins that a route registered straight on the
// embedded mux.Router, which GoFr did not wrap, is not cached in mux mode either.
func TestMuxChainCacheUnownedRouteComposesPerRequest(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherMux)

	var built atomic.Int64

	r := NewRouter()
	r.Use(ownmw.Mark(func(inner http.Handler) http.Handler {
		built.Add(1)

		return inner
	}))
	r.NewRoute().Methods(http.MethodGet).Path("/unowned").Handler(chainOKHandler())

	for range 5 {
		if got := serveBody(t, r, "/unowned"); got != "ok" {
			t.Fatalf("body %q", got)
		}
	}

	if got := built.Load(); got != 5 {
		t.Errorf("unowned route: constructor ran %d times over 5 requests; want 5", got)
	}
}

// TestMuxSubrouterMiddlewareRunsItsOwnInstance is the mux-mode form of
// TestSubrouterMiddlewareRunsItsOwnInstance: a subrouter's fresh per-request wrapper must never be
// pinned by the cache.
func TestMuxSubrouterMiddlewareRunsItsOwnInstance(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherMux)

	r := NewRouter()

	var seq atomic.Int64

	r.Use(ownmw.Mark(func(inner http.Handler) http.Handler { return inner }))

	sub := r.PathPrefix("/api").Subrouter()
	sub.Use(func(inner http.Handler) http.Handler {
		n := seq.Add(1)

		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-Seq", strconv.FormatInt(n, 10))
			inner.ServeHTTP(w, req)
		})
	})
	sub.NewRoute().Methods(http.MethodGet).Path("/thing").Handler(chainOKHandler())

	got := make([]string, 0, 3)

	for range 3 {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/thing", http.NoBody))
		got = append(got, w.Header().Get("X-Seq"))
	}

	if got[0] == got[1] && got[1] == got[2] {
		t.Errorf("every request ran the same subrouter middleware instance (%v)", got)
	}
}

// TestMuxUnmatchedRequestsSkipChain pins 404 and 405 handling: neither runs the chain, and neither
// builds one.
func TestMuxUnmatchedRequestsSkipChain(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherMux)

	var built atomic.Int64

	r := NewRouter()
	r.Use(ownmw.Mark(func(inner http.Handler) http.Handler {
		built.Add(1)

		return inner
	}))
	r.Add(http.MethodGet, "/only-get", chainOKHandler())

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/missing", http.NoBody))

	if w.Code != http.StatusNotFound {
		t.Errorf("unknown path: status %d; want 404", w.Code)
	}

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/only-get", http.NoBody))

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("wrong method: status %d; want 405", w.Code)
	}

	if built.Load() != 0 {
		t.Errorf("a chain was built for unmatched requests (%d)", built.Load())
	}
}

// TestMuxUserMiddlewareComposesPerRequest pins that an application middleware's outer function runs
// on every request, so state it sets up there is never shared between requests, even concurrent ones.
func TestMuxUserMiddlewareComposesPerRequest(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherMux)

	perRequestCounter := func(inner http.Handler) http.Handler {
		count := 0

		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			count++

			w.Header().Set("X-Count", strconv.Itoa(count))
			inner.ServeHTTP(w, req)
		})
	}

	registrations := map[string]func(r *Router){
		"Use":           func(r *Router) { r.Use(perRequestCounter) },
		"UseMiddleware": func(r *Router) { r.UseMiddleware(perRequestCounter) },
		"after own": func(r *Router) {
			r.Use(ownmw.Mark(func(inner http.Handler) http.Handler { return inner }))
			r.Use(perRequestCounter)
		},
		"wrapping own": func(r *Router) {
			own := ownmw.Mark(func(inner http.Handler) http.Handler { return inner })
			r.Use(func(inner http.Handler) http.Handler { return perRequestCounter(own(inner)) })
		},
		"before own": func(r *Router) {
			r.Use(perRequestCounter)
			r.Use(ownmw.Mark(func(inner http.Handler) http.Handler { return inner }))
		},
	}

	for name, register := range registrations {
		t.Run(name, func(t *testing.T) {
			r := NewRouter()
			register(r)
			r.Add(http.MethodGet, "/c", chainOKHandler())

			var wg sync.WaitGroup

			for range 128 {
				wg.Add(1)

				go func() {
					defer wg.Done()

					w := httptest.NewRecorder()
					r.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/c", http.NoBody))

					if got := w.Header().Get("X-Count"); got != "1" {
						t.Errorf("counter = %q; want 1", got)
					}
				}()
			}

			wg.Wait()
		})
	}
}

// TestMuxLateMiddlewareAppliesToServedRoute pins that a middleware registered after a route has
// served runs from the next request, whoever registered it, and that the cached chain is rebuilt
// once per change while every middleware is GoFr's own.
func TestMuxLateMiddlewareAppliesToServedRoute(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherMux)

	var built, lateOwn, lateUser atomic.Int64

	r := NewRouter()
	r.Use(ownmw.Mark(func(inner http.Handler) http.Handler {
		built.Add(1)

		return inner
	}))
	r.Add(http.MethodGet, "/served", chainOKHandler())

	serve := func() {
		for range 3 {
			serveBody(t, r, "/served")
		}
	}
	check := func(stage string, wantBuilt, wantOwn, wantUser int64) {
		t.Helper()

		if built.Load() != wantBuilt || lateOwn.Load() != wantOwn || lateUser.Load() != wantUser {
			t.Errorf("%s: built=%d lateOwn=%d lateUser=%d; want %d %d %d",
				stage, built.Load(), lateOwn.Load(), lateUser.Load(), wantBuilt, wantOwn, wantUser)
		}
	}

	serve()
	check("own only", 1, 0, 0)

	r.Use(ownmw.Mark(func(inner http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			lateOwn.Add(1)
			inner.ServeHTTP(w, req)
		})
	}))
	serve()
	check("late own", 2, 3, 0)

	r.Use(func(inner http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			lateUser.Add(1)
			inner.ServeHTTP(w, req)
		})
	})
	serve()
	check("late user", 5, 6, 3)
}

// TestMuxChainCacheConcurrentFirstRequests pins that concurrent first requests compose the chain once.
func TestMuxChainCacheConcurrentFirstRequests(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherMux)

	var built atomic.Int64

	r := NewRouter()
	r.Use(ownmw.Mark(func(inner http.Handler) http.Handler {
		built.Add(1)

		return inner
	}))
	r.Add(http.MethodGet, "/race", chainOKHandler())

	var wg sync.WaitGroup

	for range 64 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			serveBody(t, r, "/race")
		}()
	}

	wg.Wait()

	if got := built.Load(); got != 1 {
		t.Errorf("chain composed %d times; want 1", got)
	}
}

// TestMuxRegistrationWhileServing exists for the race detector: registering a middleware while
// requests are being served must not race with them.
func TestMuxRegistrationWhileServing(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherMux)

	passThrough := func(inner http.Handler) http.Handler { return inner }

	r := NewRouter()
	r.Add(http.MethodGet, "/w", chainOKHandler())

	var wg sync.WaitGroup

	for range 16 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for range 50 {
				serveBody(t, r, "/w")
			}
		}()
	}

	for range 10 {
		r.Use(ownmw.Mark(func(inner http.Handler) http.Handler { return inner }))
	}

	r.Use(passThrough)
	wg.Wait()
}

func chainOKHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
}

func serveBody(t *testing.T, r *Router, path string) string {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	return w.Body.String()
}

// TestChainCacheSkipsRoutesItDoesNotOwn pins the limit of the cache.
//
// Router embeds mux.Router publicly, so a user can register a subrouter. When
// mux matches through one it builds a fresh wrapper around the subrouter's
// handler for THAT request, while match.Route still points at the inner route --
// so the route alone does not identify the handler. Caching on it would pin the
// first wrapper and every later request would run that one instead of its own.
//
// Only routes registered through Add, whose handler is the one Add installed and
// never changes, are eligible.
func TestChainCacheSkipsRoutesItDoesNotOwn(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherTrie)

	r := NewRouter()

	// Registered straight on the embedded mux.Router, exactly as a user adding a
	// subrouter would: not through Add, therefore not owned.
	unowned := r.NewRoute().Methods(http.MethodGet).Path("/unowned").Handler(chainOKHandler())

	r.Add(http.MethodGet, "/owned", chainOKHandler())

	serveBody(t, r, "/unowned")
	serveBody(t, r, "/owned")

	if _, cached := r.chains.Load(unowned); cached {
		t.Error("a route GoFr did not register must never enter the chain cache")
	}

	var ownedCached bool

	r.chains.Range(func(_, _ any) bool {
		ownedCached = true

		return false
	})

	if !ownedCached {
		t.Error("a route registered through Add should be cached")
	}
}

// TestSubrouterMiddlewareRunsItsOwnInstance is the black-box form of the same
// guarantee, and the one that reproduces the user-visible defect.
//
// mux builds a fresh wrapper around a subrouter's handler for every request,
// while match.Route keeps pointing at the inner route. Caching on the route alone
// therefore pinned the FIRST request's wrapper and every later request ran that
// one instead of its own -- visible here as a sequence number frozen at 1.
func TestSubrouterMiddlewareRunsItsOwnInstance(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherTrie)

	r := NewRouter()

	var seq atomic.Int64

	sub := r.PathPrefix("/api").Subrouter()
	sub.Use(func(inner http.Handler) http.Handler {
		// Captured per wrapper construction, so a reused wrapper reports a stale
		// number while a fresh one reports its own.
		n := seq.Add(1)

		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-Seq", strconv.FormatInt(n, 10))
			inner.ServeHTTP(w, req)
		})
	})
	sub.NewRoute().Methods(http.MethodGet).Path("/thing").Handler(chainOKHandler())

	got := make([]string, 0, 3)

	for range 3 {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/thing", http.NoBody))
		got = append(got, w.Header().Get("X-Seq"))
	}

	if got[0] == got[1] && got[1] == got[2] {
		t.Errorf("every request ran the same subrouter middleware instance (%v); the chain "+
			"cache pinned the first request's wrapper", got)
	}
}

// TestLateMiddlewareRegistrationIsReported pins that the lifecycle assumption
// announces itself when it is broken.
//
// Memoizing per route makes registration order load-bearing: a middleware added
// after a route has served never runs for that route, and nothing about the
// symptom points at the router. GoFr registers everything before Run, so this
// can only be reached by an application holding the router itself -- which is
// precisely the case that had no way to find out.
func TestLateMiddlewareRegistrationIsReported(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherTrie)

	out := testutil.StderrOutputForFunc(func() {
		r := NewRouter()
		r.UseLogger(logging.NewLogger(logging.ERROR))
		r.Add(http.MethodGet, "/ping", chainOKHandler())

		// Before the first request there is nothing cached, so this is the ordinary
		// startup path and must stay silent.
		r.UseMiddleware(func(inner http.Handler) http.Handler { return inner })

		serveBody(t, r, "/ping")

		// After it, the route's chain is fixed and this middleware will never run.
		r.UseMiddleware(func(inner http.Handler) http.Handler { return inner })
	})

	if !strings.Contains(out, "registered after the router began serving") {
		t.Errorf("a middleware registered after the first request must be reported, got: %q", out)
	}

	if strings.Count(out, "registered after the router began serving") != 1 {
		t.Errorf("only the late registration should be reported, got: %q", out)
	}
}

// TestLateMiddlewareRegistrationSilentInMuxMode pins the other half: mux composes
// the chain per request, so a late registration takes effect there and there is
// nothing to warn about. Warning anyway would train users to ignore the message.
func TestLateMiddlewareRegistrationSilentInMuxMode(t *testing.T) {
	t.Setenv(RouterEnvVar, MatcherMux)

	out := testutil.StderrOutputForFunc(func() {
		r := NewRouter()
		r.UseLogger(logging.NewLogger(logging.ERROR))
		r.Add(http.MethodGet, "/ping", chainOKHandler())

		serveBody(t, r, "/ping")
		r.UseMiddleware(func(inner http.Handler) http.Handler { return inner })
	})

	if strings.Contains(out, "registered after the router began serving") {
		t.Errorf("mux mode applies late middleware, so it must not warn, got: %q", out)
	}
}
