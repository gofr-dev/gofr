//go:build !race

// Allocation counts are only meaningful without the race detector, which adds
// bookkeeping allocations of its own. The guard is excluded from race builds
// rather than loosened to a tolerance that would no longer catch anything.

package gofr

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	gofrHTTP "gofr.dev/pkg/gofr/http"
)

// TestAppRequestAllocationsDoNotRegress counts the allocations of one request through a
// default app, on the same app and requests BenchmarkAppRequest measures.
//
// A benchmark reports numbers but never fails, so a change that makes every request
// allocate more passes CI unless someone compares two runs. This guard fails instead.
//
// The counts are exact, not ceilings. AllocsPerRun is deterministic for fixed code, so
// the only things that move them are a code change on the request path or a Go or
// dependency upgrade. A change that LOWERS a count fails too, so that the saving is
// recorded here and cannot be given back silently later. When a count moves for a
// known reason, re-measure and update it in the same commit.
//
// Not parallel: the app builder swaps os.Stdout and sets GOFR_ROUTER.
func TestAppRequestAllocationsDoNotRegress(t *testing.T) {
	payload := []byte(`{"name":"Ada Lovelace","age":36,"email":"ada@example.com"}`)

	tests := []struct {
		matcher   string
		staticGET float64
		jsonPOST  float64
	}{
		{matcher: gofrHTTP.MatcherMux, staticGET: 25, jsonPOST: 31},
		{matcher: gofrHTTP.MatcherTrie, staticGET: 17, jsonPOST: 23},
	}

	for _, tc := range tests {
		t.Run(tc.matcher, func(t *testing.T) {
			h := newRequestBenchApp(t, tc.matcher)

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

func assertRequestAllocs(t *testing.T, serve func(), want float64) {
	t.Helper()

	got := testing.AllocsPerRun(200, serve)

	if got != want {
		t.Errorf("a request allocates %.0f objects, expected exactly %.0f: the request path "+
			"changed, or a Go or dependency upgrade moved the baseline (update the count if so)", got, want)
	}
}
