package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gofrHTTP "gofr.dev/pkg/gofr/http"
	"gofr.dev/pkg/gofr/internal/routemark"
	"gofr.dev/pkg/gofr/logging"
)

// catchAllRouterSetup says which routes a test router carries besides GoFr's catch-all.
type catchAllRouterSetup int

const (
	// withRootRoute registers an application route at "/".
	withRootRoute catchAllRouterSetup = iota
	// withStaticRoot serves a directory from "/" through AddStaticFiles.
	withStaticRoot
)

// catchAllRouter builds a GoFr router the way App does: the application's routes, then the
// catch-all, marked, last. The matcher is chosen through RouterEnvVar, as in production.
func catchAllRouter(t *testing.T, matcher string, setup catchAllRouterSetup, mw ...func(http.Handler) http.Handler) http.Handler {
	t.Helper()
	t.Setenv(gofrHTTP.RouterEnvVar, matcher)

	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	notFound := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })

	router := gofrHTTP.NewRouter()
	for _, m := range mw {
		router.Use(m)
	}

	switch setup {
	case withRootRoute:
		router.Add(http.MethodGet, "/", ok)
		router.Add(http.MethodGet, "/users/{id}", ok)
	case withStaticRoot:
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "readme"), []byte("r"), 0o600))
		router.AddStaticFiles(logging.NewMockLogger(logging.ERROR), "/", dir)
	}

	routemark.MarkCatchAll(router.PathPrefix("/")).Handler(notFound)

	require.Equal(t, matcher, router.Matcher())

	return router
}

func catchAllServe(t *testing.T, h http.Handler, target string) int {
	t.Helper()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, target, http.NoBody))

	return rec.Code
}

// unmatchedRouteLabelLiteral is the label the RBAC span gives a request GoFr's catch-all served
// (rbac.unknownRouteLabel). It is restated as a literal because the packages cannot share an
// unexported constant; rbac's own test pins the same literal, so a rename on either side fails.
const unmatchedRouteLabelLiteral = "<unmatched>"

func TestUnmatchedRouteLabelMatchesRBAC(t *testing.T) {
	assert.Equal(t, unmatchedRouteLabelLiteral, unmatchedRouteLabel)
}

// TestTracer_CatchAllIsNotARouteAtRoot is gofr#4457: the catch-all and a route at "/" share the
// template "/", so http.route must come from which route matched, not from the template. The span
// name is the requested path for all of them.
func TestTracer_CatchAllIsNotARouteAtRoot(t *testing.T) {
	tests := []struct {
		name      string
		setup     catchAllRouterSetup
		target    string
		wantCode  int
		wantName  string
		wantRoute string
	}{
		{"route at / keeps its template", withRootRoute, "/", http.StatusOK, "GET /", "/"},
		{"templated route is unaffected", withRootRoute, "/users/42", http.StatusOK, "GET /users/42", "/users/{id}"},
		{"catch-all reports unmatched", withRootRoute, "/nowhere", http.StatusNotFound,
			"GET /nowhere", unmatchedRouteLabelLiteral},
		{"static directory at / keeps its template", withStaticRoot, "/readme", http.StatusOK, "GET /readme", "/"},
	}

	for _, matcher := range []string{gofrHTTP.MatcherMux, gofrHTTP.MatcherTrie} {
		for _, tt := range tests {
			t.Run(matcher+": "+tt.name, func(t *testing.T) {
				rec := tracerCharInstallRecordingTP(t)
				h := catchAllRouter(t, matcher, tt.setup, Tracer)

				require.Equal(t, tt.wantCode, catchAllServe(t, h, tt.target))

				// The Tracer's span ends last: a route added with Add has the router's span inside it.
				spans := rec.Ended()
				require.NotEmpty(t, spans)

				span := spans[len(spans)-1]
				assert.Equal(t, tt.wantName, span.Name())

				attrs := map[string]string{}
				for _, kv := range span.Attributes() {
					attrs[string(kv.Key)] = kv.Value.String()
				}

				assert.Equal(t, tt.wantRoute, attrs["http.route"])
			})
		}
	}
}

// TestMetrics_CatchAllIsNotARouteAtRoot is gofr#4457 for the metrics middleware: a route at "/"
// is a templated route, so it never spends the untemplated budget and is never folded into
// __unmatched__. Its path label stays "" (Test_MetricsContractTrailingSlashTrimming). Catch-all
// requests are always __unmatched__. A static directory at "/" serves caller-controlled paths and
// stays untemplated.
func TestMetrics_CatchAllIsNotARouteAtRoot(t *testing.T) {
	tests := []struct {
		name     string
		setup    catchAllRouterSetup
		target   string
		limit    int // WithUnmatchedLimit; 0 = budget already full
		expected [3]string
	}{
		{"route at / is templated with a full budget", withRootRoute, "/", 0,
			[3]string{"", http.MethodGet, "200"}},
		{"route at / is templated with budget left", withRootRoute, "/", untemplatedLabelLimit,
			[3]string{"", http.MethodGet, "200"}},
		{"catch-all collapses with a full budget", withRootRoute, "/nowhere", 0,
			[3]string{unmatchedPathLabel, http.MethodGet, "404"}},
		{"catch-all collapses with budget left", withRootRoute, "/nowhere", untemplatedLabelLimit,
			[3]string{unmatchedPathLabel, http.MethodGet, "404"}},
		{"static directory at / collapses with a full budget", withStaticRoot, "/readme", 0,
			[3]string{unmatchedPathLabel, http.MethodGet, "200"}},
		{"static directory at / keeps its raw path with budget left", withStaticRoot, "/readme", untemplatedLabelLimit,
			[3]string{"/readme", http.MethodGet, "200"}},
	}

	for _, matcher := range []string{gofrHTTP.MatcherMux, gofrHTTP.MatcherTrie} {
		for _, tt := range tests {
			t.Run(matcher+": "+tt.name, func(t *testing.T) {
				untemplatedLabels.reset()
				defer untemplatedLabels.reset()

				rec := &cardRecorder{}
				mw := Metrics(rec, WithCardinalityLimit(2000), WithUnmatchedLimit(tt.limit))
				h := catchAllRouter(t, matcher, tt.setup, mw)

				catchAllServe(t, h, tt.target)

				assert.Equal(t, map[[3]string]int{tt.expected: 1}, rec.series())
			})
		}
	}
}
