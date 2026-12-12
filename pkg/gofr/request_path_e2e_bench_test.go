package gofr

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	gofrHTTP "gofr.dev/pkg/gofr/http"
	"gofr.dev/pkg/gofr/http/middleware"
)

// BenchmarkAppRequest measures the cost of one HTTP request through a default GoFr app, end to end:
// the router, the default middleware chain (Tracer, Logging, CORS, Metrics and WSHandlerUpgrade,
// as New and httpServer.run install it), the gofr handler and the responder. The request is
// served through the router's ServeHTTP with a reusable request and a minimal ResponseWriter, so
// no network, listener or recorder allocation is measured.
//
// The app is built with New and the default configuration: TRACE_EXPORTER is unset, so tracing
// runs on the NeverSample SDK provider every app without an exporter gets, and the request log is
// encoded as JSON at the default INFO level. Standard output is pointed at os.DevNull while the
// benchmark runs, which keeps the encoding cost and leaves out the terminal.
//
// Each route matcher (GOFR_ROUTER mux and trie) runs the same workloads:
//
//   - StaticGET: GET /hello, the handler returns a string.
//   - PathParamGET: GET /users/{id}, the handler returns ctx.PathParam("id").
//   - JSONBindPOST: POST /users, the handler binds a small JSON body into a struct and returns it.
//   - ErrorGET: GET /missing/{id}, the handler returns a 404 ErrorEntityNotFound, which is logged.
//
// Run it, and compare two revisions with benchstat:
//
//	go test ./pkg/gofr -run '^$' -bench '^BenchmarkAppRequest$' -benchmem -count 10 > new.txt
//	benchstat old.txt new.txt
func BenchmarkAppRequest(b *testing.B) {
	payload := []byte(`{"name":"Ada Lovelace","age":36,"email":"ada@example.com"}`)

	for _, matcher := range []string{gofrHTTP.MatcherMux, gofrHTTP.MatcherTrie} {
		b.Run(matcher, func(b *testing.B) {
			h := newRequestBenchApp(b, matcher)

			b.Run("StaticGET", func(b *testing.B) {
				req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/hello", http.NoBody)
				runRequestBench(b, h, req, nil, http.StatusOK)
			})

			b.Run("PathParamGET", func(b *testing.B) {
				req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/users/42", http.NoBody)
				runRequestBench(b, h, req, nil, http.StatusOK)
			})

			b.Run("JSONBindPOST", func(b *testing.B) {
				req := httptest.NewRequestWithContext(b.Context(), http.MethodPost, "/users", bytes.NewReader(payload))
				req.Header.Set("Content-Type", "application/json")
				runRequestBench(b, h, req, payload, http.StatusCreated)
			})

			b.Run("ErrorGET", func(b *testing.B) {
				req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/missing/42", http.NoBody)
				runRequestBench(b, h, req, nil, http.StatusNotFound)
			})
		})
	}
}

// benchUser is the body JSONBindPOST binds and echoes back.
type benchUser struct {
	Name  string `json:"name"`
	Age   int    `json:"age"`
	Email string `json:"email"`
}

// newRequestBenchApp builds a default app on the given route matcher, registers the benchmark
// routes and prepares the HTTP server the way Run does, without listening.
func newRequestBenchApp(tb testing.TB, matcher string) http.Handler {
	tb.Helper()

	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		tb.Fatalf("open %s: %v", os.DevNull, err)
	}

	// The logger takes os.Stdout when New builds it, so the swap has to come first.
	stdout := os.Stdout
	os.Stdout = devNull

	tb.Cleanup(func() {
		os.Stdout = stdout

		_ = devNull.Close()
	})

	tb.Setenv(gofrHTTP.RouterEnvVar, matcher)

	app := New()

	app.GET("/hello", func(*Context) (any, error) { return "hello", nil })
	app.GET("/users/{id}", func(c *Context) (any, error) { return c.PathParam("id"), nil })
	app.GET("/missing/{id}", func(c *Context) (any, error) {
		return nil, gofrHTTP.ErrorEntityNotFound{Name: "id", Value: c.PathParam("id")}
	})
	app.POST("/users", func(c *Context) (any, error) {
		var u benchUser

		if bindErr := c.Bind(&u); bindErr != nil {
			return nil, bindErr
		}

		return u, nil
	})

	if app.prepareHTTPServer() != startupOK {
		tb.Fatal("preparing the HTTP server failed")
	}

	// The one middleware httpServer.run adds just before it starts listening.
	app.httpServer.router.Use(middleware.WSHandlerUpgrade(app.container, app.httpServer.ws))

	return app.httpServer.router
}

// runRequestBench serves req through h in a loop, after the warm-up newRequestServer does.
func runRequestBench(b *testing.B, h http.Handler, req *http.Request, body []byte, wantStatus int) {
	b.Helper()

	serve := newRequestServer(b, h, req, body, wantStatus)

	b.ReportAllocs()

	// b.Loop resets the timer on its first call, so the warm-up above is not timed.
	for b.Loop() {
		serve()
	}
}

// newRequestServer returns a function that serves req through h once. A non-nil body is re-read
// from the start on every call. One warm-up request, made here, checks the route answers
// wantStatus and fills the route and middleware caches, so later calls see the steady state.
func newRequestServer(tb testing.TB, h http.Handler, req *http.Request, body []byte, wantStatus int) func() {
	tb.Helper()

	// The body reader is wrapped once, here: wrapping it on every call would charge the
	// caller's own allocation to the request path. Rewinding it is enough because GoFr
	// replaces the body only on its derived copy of req; the warm-up checks that.
	rd := bytes.NewReader(body)
	if body != nil {
		req.Body = io.NopCloser(rd)
	}

	reqBody := req.Body
	w := &benchDiscardResponseWriter{}

	serve := func() {
		w.reset()
		rd.Reset(body)

		h.ServeHTTP(w, req)
	}

	serve()

	if w.code != wantStatus {
		tb.Fatalf("warm-up %s %s: got status %d, want %d", req.Method, req.URL.Path, w.code, wantStatus)
	}

	if req.Body != reqBody {
		tb.Fatalf("warm-up %s %s: the request body was replaced, so rewinding it would not resend it",
			req.Method, req.URL.Path)
	}

	return serve
}
