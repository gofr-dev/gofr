//go:build !race

// Allocation counts are only meaningful without the race detector, which adds
// bookkeeping allocations of its own. The guard is excluded from race builds
// rather than loosened to a tolerance that would no longer catch anything.

package gofr

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/require"

	gofrHTTP "gofr.dev/pkg/gofr/http"
)

const (
	// allocGuardChildEnv marks the fresh test process the guard re-runs itself in.
	allocGuardChildEnv = "GOFR_ALLOC_GUARD_CHILD"

	// allocGuardPlatform is the platform the counts below were measured on: the
	// ubuntu-latest runners CI uses. The runtime and the standard library take
	// different code paths per OS and architecture, so another platform has
	// different counts, every one of them correct for it.
	allocGuardPlatform = "linux/amd64"

	// allocGuardSamples is how many times a count is taken; the lowest is kept.
	allocGuardSamples = 5
)

// TestAppRequestAllocationsDoNotRegress counts the allocations of one request through a
// default app, on the same app and requests BenchmarkAppRequest measures.
//
// A benchmark reports numbers but never fails, so a change that makes every request
// allocate more passes CI unless someone compares two runs. This guard fails instead.
//
// The counts are exact, not ceilings. A change that LOWERS a count fails too, so that
// the saving is recorded here and cannot be given back silently later. When a count
// moves for a known reason, re-measure and update it in the same commit.
//
// For fixed code, Go version and platform the count is fixed, but only if nothing
// else allocates while it is taken: testing.AllocsPerRun reads the process-wide
// allocation counter. So the guard
//
//   - runs in a fresh test process, so no server, ticker or goroutine another test
//     in this package left running is counted with the request;
//   - stops the garbage collector while counting, so a collection cannot empty a
//     sync.Pool mid-measurement and make the next request allocate its contents again;
//   - takes the lowest of several counts, because noise only ever adds allocations.
//
// Not parallel: the app builder swaps os.Stdout and sets GOFR_ROUTER.
func TestAppRequestAllocationsDoNotRegress(t *testing.T) {
	if platform := runtime.GOOS + "/" + runtime.GOARCH; platform != allocGuardPlatform {
		t.Skipf("allocation counts are measured on %s, not %s", allocGuardPlatform, platform)
	}

	if os.Getenv(allocGuardChildEnv) == "" {
		runAllocGuardInFreshProcess(t)
		return
	}

	payload := []byte(`{"name":"Ada Lovelace","age":36,"email":"ada@example.com"}`)

	tests := []struct {
		matcher   string
		staticGET float64
		jsonPOST  float64
		userMW    bool
	}{
		{matcher: gofrHTTP.MatcherMux, staticGET: 21, jsonPOST: 29},
		// With one application middleware the chain is composed per request: the counts of
		// the chain composed per request (26 and 34) plus that middleware's one closure.
		{matcher: gofrHTTP.MatcherMux, staticGET: 27, jsonPOST: 35, userMW: true},
		{matcher: gofrHTTP.MatcherTrie, staticGET: 19, jsonPOST: 27},
	}

	for _, tc := range tests {
		name := tc.matcher
		if tc.userMW {
			name += "UserMiddleware"
		}

		t.Run(name, func(t *testing.T) {
			h := newRequestBenchApp(t, tc.matcher)

			if tc.userMW {
				router, ok := h.(*gofrHTTP.Router)
				require.True(t, ok)
				router.UseMiddleware(passThroughMiddleware)
			}

			t.Run("StaticGET", func(t *testing.T) {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/hello", http.NoBody)
				assertRequestAllocs(t, newRequestServer(t, h, req, nil, http.StatusOK), tc.staticGET)
			})

			t.Run("JSONBindPOST", func(t *testing.T) {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/users", bytes.NewReader(payload))
				req.Header.Set("Content-Type", "application/json")
				assertRequestAllocs(t, newRequestServer(t, h, req, payload, http.StatusCreated), tc.jsonPOST)
			})
		})
	}
}

// passThroughMiddleware is the smallest application middleware: one closure per composition.
func passThroughMiddleware(inner http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { inner.ServeHTTP(w, r) })
}

// runAllocGuardInFreshProcess re-runs the calling test, and only it, in a new process of
// this test binary, and fails if that run fails.
func runAllocGuardInFreshProcess(t *testing.T) {
	t.Helper()

	// os.Args[0] is this test binary, so the child runs exactly the code under test.
	cmd := exec.CommandContext(t.Context(), os.Args[0], //nolint:gosec // re-runs this test binary
		"-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v")

	cmd.Env = append(os.Environ(), allocGuardChildEnv+"=1")

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("allocation guard failed in its own process: %v\n%s", err, out)
	}

	t.Logf("allocation guard, run in its own process:\n%s", out)
}

func assertRequestAllocs(t *testing.T, serve func(), want float64) {
	t.Helper()

	got := minAllocsPerRun(200, serve)

	if got != want {
		t.Errorf("a request allocates %.0f objects, expected exactly %.0f: the request path "+
			"changed, or a Go or dependency upgrade moved the baseline (update the count if so)", got, want)
	}
}

// minAllocsPerRun returns the lowest of allocGuardSamples testing.AllocsPerRun counts,
// taken with the garbage collector stopped.
func minAllocsPerRun(runs int, f func()) float64 {
	runtime.GC()

	defer debug.SetGCPercent(debug.SetGCPercent(-1))

	lowest := testing.AllocsPerRun(runs, f)

	for range allocGuardSamples - 1 {
		lowest = min(lowest, testing.AllocsPerRun(runs, f))
	}

	return lowest
}
