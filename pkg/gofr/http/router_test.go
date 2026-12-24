package http

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

func TestRouter(t *testing.T) {
	port := testutil.GetFreePort(t)

	cfg := map[string]string{"HTTP_PORT": fmt.Sprint(port), "LOG_LEVEL": "INFO"}
	c := container.NewContainer(config.NewMockConfig(cfg))

	c.Metrics().NewCounter("test-counter", "test")

	// Create a new router instance using the mock container
	router := NewRouter()

	// Add a test handler to the router
	router.Add(http.MethodGet, "/test", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Send a request to the test handler
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	// Verify the response
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestRouterWithMiddleware(t *testing.T) {
	port := testutil.GetFreePort(t)

	cfg := map[string]string{"HTTP_PORT": fmt.Sprint(port), "LOG_LEVEL": "INFO"}
	c := container.NewContainer(config.NewMockConfig(cfg))

	c.Metrics().NewCounter("test-counter", "test")

	// Create a new router instance using the mock container
	router := NewRouter()

	router.UseMiddleware(func(inner http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Test-Middleware", "applied")
			inner.ServeHTTP(w, r)
		})
	})

	// Add a test handler to the router
	router.Add(http.MethodGet, "/test", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Send a request to the test handler
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	// Verify the response
	assert.Equal(t, http.StatusOK, rec.Code)
	// checking if the testMiddleware has added the required header in the response properly.
	testHeaderValue := rec.Header().Get("X-Test-Middleware")
	assert.Equal(t, "applied", testHeaderValue, "Test_UseMiddleware Failed! header value mismatch.")
}

func TestRouter_HEAD(t *testing.T) {
	for _, matcher := range []string{MatcherMux, MatcherTrie} {
		t.Run(matcher, func(t *testing.T) {
			t.Setenv(RouterEnvVar, matcher)

			router := NewRouter()
			router.UseMiddleware(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("X-Request-Method", r.Method)
					next.ServeHTTP(w, r)
				})
			})

			router.Add(http.MethodGet, "/users/me", echoHandler("literal"))
			router.Add(http.MethodGet, "/users/{id:[0-9]+}", echoHandler("parameter"))
			router.Add(http.MethodGet, "/users/{id}", echoHandler("fallback parameter"))
			router.Add("get", "/lowercase", echoHandler("lowercase registration"))
			router.Add(http.MethodPost, "/post-only", echoHandler("POST"))

			tests := []struct {
				path string
				tag  string
				vars string
			}{
				{"/users/me", "literal", `[]`},
				{"/users/42", "parameter", `[["id","42"]]`},
				{"/users/other", "fallback parameter", `[["id","other"]]`},
				{"/lowercase", "lowercase registration", `[]`},
				{"//users/42/", "parameter", `[["id","42"]]`},
			}

			for _, tc := range tests {
				t.Run(tc.path, func(t *testing.T) {
					req := httptest.NewRequestWithContext(t.Context(), http.MethodHead, tc.path, http.NoBody)
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, req)

					assert.Equal(t, http.StatusOK, rec.Code)
					assert.Equal(t, http.MethodHead, rec.Header().Get("X-Request-Method"))
					// A recorder retains writes; net/http suppresses the body on the wire.
					assert.JSONEq(t, fmt.Sprintf(`{"tag":%q,"vars":%s}`, tc.tag, tc.vars), rec.Body.String())
				})
			}

			assert.Equal(t, []string{http.MethodGet, http.MethodHead},
				router.AllowedMethods(httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/users/42", http.NoBody)))
			assert.Equal(t, []string{http.MethodPost},
				router.AllowedMethods(httptest.NewRequestWithContext(t.Context(), http.MethodHead, "/post-only", http.NoBody)))
		})
	}
}

func TestRouter_HEADExistingRoutes(t *testing.T) {
	for _, matcher := range []string{MatcherMux, MatcherTrie} {
		t.Run(matcher, func(t *testing.T) {
			t.Setenv(RouterEnvVar, matcher)

			router := NewRouter()
			calls := 0

			router.UseMiddleware(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls++

					w.Header().Set("X-Method", r.Method)
					w.Header().Set("X-Route", RouteTemplate(r))

					if route := mux.CurrentRoute(r); route != nil {
						template, _ := route.GetPathTemplate()
						w.Header().Set("X-Mux-Route", template)
					}

					next.ServeHTTP(w, r)
				})
			})

			router.Add(http.MethodGet, "/files/{name}", echoHandler("GET"))
			router.Handle("/public", echoHandler("methodless"))

			tests := []struct {
				method, path, tag, template, vars string
			}{
				{http.MethodHead, "/files/other", "GET", "/files/{name}", `[["name","other"]]`},
				{http.MethodGet, "/files/asset", "GET", "/files/{name}", `[["name","asset"]]`},
				{http.MethodHead, "//files/other/", "GET", "/files/{name}", `[["name","other"]]`},
				{http.MethodHead, "/public", "methodless", "/public", `[]`},
			}

			for _, tc := range tests {
				req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, http.NoBody)
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)

				assert.Equal(t, http.StatusOK, rec.Code)
				assert.Equal(t, tc.method, req.Method)
				assert.Equal(t, tc.method, rec.Header().Get("X-Method"))
				assert.Equal(t, tc.template, rec.Header().Get("X-Route"))

				if matcher == MatcherMux {
					assert.Equal(t, tc.template, rec.Header().Get("X-Mux-Route"))
				}

				assert.JSONEq(t, fmt.Sprintf(`{"tag":%q,"vars":%s}`, tc.tag, tc.vars), rec.Body.String())
			}

			assert.Equal(t, len(tests), calls, "middleware must execute once per request")
		})
	}
}

func TestRouter_HEADSubrouterErrorHandlers(t *testing.T) {
	for _, matcher := range []string{MatcherMux, MatcherTrie} {
		for _, registration := range []string{"GET", "methodless"} {
			t.Run(matcher+"/"+registration, func(t *testing.T) {
				t.Setenv(RouterEnvVar, matcher)

				router := NewRouter()
				sub := router.PathPrefix("/api").Subrouter()
				sub.MethodNotAllowedHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Handler", "custom 405")
					w.WriteHeader(http.StatusMethodNotAllowed)
				})
				sub.NotFoundHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Handler", "custom 404")
					w.WriteHeader(http.StatusNotFound)
				})
				sub.Use(func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("X-Subrouter-Method", r.Method)
						next.ServeHTTP(w, r)
					})
				})
				getRoute := sub.HandleFunc("/users", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Handler", "GET")
				})

				if registration != "methodless" {
					getRoute.Methods(http.MethodGet, http.MethodHead)
				}

				tests := []struct {
					method, path, handler, subMethod string
					status                           int
				}{
					{http.MethodGet, "/api/users", "GET", http.MethodGet, http.StatusOK},
					{http.MethodHead, "/api/users", "GET", http.MethodHead, http.StatusOK},
					{http.MethodPost, "/api/users", "custom 405", "", http.StatusMethodNotAllowed},
					{http.MethodHead, "/api/missing", "custom 404", "", http.StatusNotFound},
				}

				for _, tc := range tests {
					if registration == "methodless" && tc.method == http.MethodPost {
						tc.handler, tc.subMethod, tc.status = "GET", http.MethodPost, http.StatusOK
					}

					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, http.NoBody))

					assert.Equal(t, tc.status, rec.Code, "%s %s", tc.method, tc.path)
					assert.Equal(t, tc.handler, rec.Header().Get("X-Handler"))
					assert.Equal(t, tc.subMethod, rec.Header().Get("X-Subrouter-Method"))
				}
			})
		}
	}
}

// TestRouter_DoubleSlashPath_GET verifies that GET requests with double slashes
// are normalized and routed correctly to the GET handler.
func TestRouter_DoubleSlashPath_GET(t *testing.T) {
	router := NewRouter()

	getHandlerCalled := false
	postHandlerCalled := false

	// Register both GET and POST handlers for /hello
	router.Add(http.MethodGet, "/hello", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		getHandlerCalled = true

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("GET handler"))
	}))

	router.Add(http.MethodPost, "/hello", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		postHandlerCalled = true

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("POST handler"))
	}))

	tests := []struct {
		desc string
		path string
	}{
		{desc: "GET request to /hello", path: "/hello"},
		{desc: "GET request to //hello", path: "//hello"},
		{desc: "GET request to ///hello", path: "///hello"},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			getHandlerCalled = false
			postHandlerCalled = false

			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, http.NoBody)
			rec := httptest.NewRecorder()

			router.ServeHTTP(rec, req)

			assert.Equal(t, http.StatusOK, rec.Code, "Status code mismatch")
			assert.True(t, getHandlerCalled, "GET handler should be called")
			assert.False(t, postHandlerCalled, "POST handler should NOT be called")
			assert.Equal(t, "GET handler", rec.Body.String(), "Response body mismatch")
			assert.Empty(t, rec.Header().Get("Location"), "No redirect should be issued")
		})
	}
}

// TestIsCleanPath pins the fast-path predicate that ServeHTTP uses to skip
// path.Clean for already-canonical URLs. A wrong negative would re-run the
// normalizer pointlessly (performance regression); a wrong positive would
// route a non-canonical URL without cleaning it (correctness regression).
func TestIsCleanPath(t *testing.T) {
	canonical := []string{
		"/",
		"/users",
		"/api/v1/things",
		"/users/42",
		"/a/b/c/d",
		"/path-with-dashes",
		"/path.with.dots",
		"/users/42.json",
	}
	dirty := []string{
		"",             // empty
		"users",        // no leading slash
		"//",           // double slash root
		"//users",      // leading double slash
		"/users//42",   // mid double slash
		"/.",           // trailing /.
		"/..",          // trailing /..
		"/./users",     // /./
		"/../users",    // /../
		"/users/.",     // /.
		"/users/..",    // /..
		"/users/./42",  // /./ mid
		"/users/../42", // /../ mid
		"/users/",      // trailing slash on non-root
	}

	for _, p := range canonical {
		if !isCleanPath(p) {
			t.Errorf("isCleanPath(%q) = false, want true", p)
		}
	}

	for _, p := range dirty {
		if isCleanPath(p) {
			t.Errorf("isCleanPath(%q) = true, want false", p)
		}
	}
}

// TestRouter_PathNormalization tests the path normalization function directly.
func TestRouter_PathNormalization(t *testing.T) {
	router := NewRouter()

	// Register handlers for testing
	router.Add(http.MethodGet, "/hello", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("hello"))
	}))

	router.Add(http.MethodGet, "/api/v1/users", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("users"))
	}))

	router.Add(http.MethodGet, "/bar", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("bar"))
	}))

	tests := []struct {
		name         string
		input        string
		expectedCode int
		expectedBody string
	}{
		{name: "simple path", input: "/hello", expectedCode: http.StatusOK, expectedBody: "hello"},
		{name: "double slash", input: "//hello", expectedCode: http.StatusOK, expectedBody: "hello"},
		{name: "triple slash", input: "///hello", expectedCode: http.StatusOK, expectedBody: "hello"},
		{name: "multiple slashes in middle", input: "/api//v1///users", expectedCode: http.StatusOK, expectedBody: "users"},
		{name: "current directory dot", input: "/.", expectedCode: http.StatusNotFound, expectedBody: "404 page not found\n"},
		{name: "parent directory", input: "/..", expectedCode: http.StatusNotFound, expectedBody: "404 page not found\n"},
		{name: "relative path no leading slash", input: "/hello", expectedCode: http.StatusOK, expectedBody: "hello"},
		{name: "parent directory traversal", input: "/foo/../bar", expectedCode: http.StatusOK, expectedBody: "bar"},
		{name: "parent directory with relative path", input: "/../hello", expectedCode: http.StatusOK, expectedBody: "hello"},
		{name: "root path", input: "/", expectedCode: http.StatusNotFound, expectedBody: "404 page not found\n"},
		{name: "empty path", input: "/", expectedCode: http.StatusNotFound, expectedBody: "404 page not found\n"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.input, http.NoBody)
			rec := httptest.NewRecorder()

			router.ServeHTTP(rec, req)

			assert.Equal(t, tc.expectedCode, rec.Code, "Status code mismatch")
			assert.Equal(t, tc.expectedBody, rec.Body.String(), "Response body mismatch")
		})
	}
}

// TestRouter_DoubleSlashPath_POST verifies that POST requests with double slashes
// are normalized and routed correctly to the POST handler.
func TestRouter_DoubleSlashPath_POST(t *testing.T) {
	router := NewRouter()

	getHandlerCalled := false
	postHandlerCalled := false

	// Register both GET and POST handlers for /hello
	router.Add(http.MethodGet, "/hello", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		getHandlerCalled = true

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("GET handler"))
	}))

	router.Add(http.MethodPost, "/hello", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		postHandlerCalled = true

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("POST handler"))
	}))

	tests := []struct {
		desc string
		path string
	}{
		{desc: "POST request to /hello", path: "/hello"},
		{desc: "POST request to //hello", path: "//hello"},
		{desc: "POST request to ////hello", path: "////hello"},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			getHandlerCalled = false
			postHandlerCalled = false

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, tc.path, http.NoBody)
			rec := httptest.NewRecorder()

			router.ServeHTTP(rec, req)

			assert.Equal(t, http.StatusOK, rec.Code, "Status code mismatch")
			assert.True(t, postHandlerCalled, "POST handler should be called")
			assert.False(t, getHandlerCalled, "GET handler should NOT be called")
			assert.Equal(t, "POST handler", rec.Body.String(), "Response body mismatch")
			assert.Empty(t, rec.Header().Get("Location"), "No redirect should be issued")
		})
	}
}

func Test_StaticFileServing_Static(t *testing.T) {
	tempDir := t.TempDir()

	testCases := []struct {
		name             string
		setupFiles       func() error
		path             string
		staticServerPath string
		expectedCode     int
		expectedBody     string
	}{
		{
			name: "Serve existing file from /static",
			setupFiles: func() error {
				return os.WriteFile(filepath.Join(tempDir, "test.txt"), []byte("Hello, World!"), 0600)
			},
			path:             "/static/test.txt",
			staticServerPath: "/static",
			expectedCode:     http.StatusOK,
			expectedBody:     "Hello, World!",
		},
		{
			name: "Serve existing file from /",
			setupFiles: func() error {
				return os.WriteFile(filepath.Join(tempDir, "test.txt"), []byte("Hello, Root!"), 0600)
			},
			path:             "/test.txt",
			staticServerPath: "/",
			expectedCode:     http.StatusOK,
			expectedBody:     "Hello, Root!",
		},
		{
			name: "Serve existing file from /public",
			setupFiles: func() error {
				return os.WriteFile(filepath.Join(tempDir, "test.txt"), []byte("Hello, Public!"), 0600)
			},
			path:             "/public/test.txt",
			staticServerPath: "/public",
			expectedCode:     http.StatusOK,
			expectedBody:     "Hello, Public!",
		},
		{
			name: "Serve 404.html for non-existent file",
			setupFiles: func() error {
				return os.WriteFile(filepath.Join(tempDir, "404.html"), []byte("<html>404 Not Found</html>"), 0600)
			},
			path:             "/static/nonexistent.html",
			staticServerPath: "/static",
			expectedCode:     http.StatusNotFound,
			expectedBody:     "<html>404 Not Found</html>",
		},
		{
			name: "Serve default 404 message when 404.html is missing",
			setupFiles: func() error {
				return os.Remove(filepath.Join(tempDir, "404.html"))
			},
			path:             "/static/nonexistent.html",
			staticServerPath: "/static",
			expectedCode:     http.StatusNotFound,
			expectedBody:     "404 Not Found",
		},
		{
			name: "Access forbidden OpenAPI JSON",
			setupFiles: func() error {
				return os.WriteFile(filepath.Join(tempDir, DefaultSwaggerFileName), []byte(`{"openapi": "3.0.0"}`), 0600)
			},
			path:             "/static/openapi.json",
			staticServerPath: "/static",
			expectedCode:     http.StatusForbidden,
			expectedBody:     "403 Forbidden",
		},
		{
			// The name is matched case-insensitively: on a case-insensitive filesystem this URL
			// opens the very file the exact comparison refused. The restriction is applied before
			// the file is resolved, so the case that is served is not what decides it and this
			// holds on a case-sensitive filesystem too.
			name: "Access forbidden OpenAPI JSON in a different case",
			setupFiles: func() error {
				return os.WriteFile(filepath.Join(tempDir, DefaultSwaggerFileName), []byte(`{"openapi": "3.0.0"}`), 0600)
			},
			path:             "/static/openapi.JSON",
			staticServerPath: "/static",
			expectedCode:     http.StatusForbidden,
			expectedBody:     "403 Forbidden",
		},
		{
			// An unreadable file is the caller being refused, not the server failing — the mapping
			// net/http's own toHTTPError makes. This asserted 500 before, which tells a monitor the
			// application is broken when what it has is a file mode.
			name: "Serving File with no Read permission",
			setupFiles: func() error {
				return os.WriteFile(filepath.Join(tempDir, "restricted.txt"), []byte("Restricted content"), 0000)
			},
			path:             "/static/restricted.txt",
			staticServerPath: "/static",
			expectedCode:     http.StatusForbidden,
			expectedBody:     "403 Forbidden",
		},
	}

	runStaticFileTests(t, tempDir, testCases)
}

// Test_StaticFileServing_EndpointRoot covers requests for the root of a static endpoint, as opposed
// to a file beneath it. The root resolves to the served directory itself, which both the
// containment check and the routing have to admit without also admitting a sibling endpoint.
func Test_StaticFileServing_EndpointRoot(t *testing.T) {
	tempDir := t.TempDir()

	testCases := []struct {
		name             string
		setupFiles       func() error
		path             string
		staticServerPath string
		expectedCode     int
		expectedBody     string
	}{
		{
			// The endpoint root resolves to the served directory itself, which the containment
			// check must admit — see Test_isRestrictedFile.
			name: "Serve index.html at the root endpoint's root",
			setupFiles: func() error {
				return os.WriteFile(filepath.Join(tempDir, "index.html"), []byte("<html>Index</html>"), 0600)
			},
			path:             "/",
			staticServerPath: "/",
			expectedCode:     http.StatusOK,
			expectedBody:     "<html>Index</html>",
		},
		{
			// Router.ServeHTTP cleans the trailing slash off "/static/", so the endpoint root
			// arrives as "/static" and must be routed by something.
			name: "Serve index.html at a non-root endpoint's root, with trailing slash",
			setupFiles: func() error {
				return os.WriteFile(filepath.Join(tempDir, "index.html"), []byte("<html>Index</html>"), 0600)
			},
			path:             "/static/",
			staticServerPath: "/static",
			expectedCode:     http.StatusOK,
			expectedBody:     "<html>Index</html>",
		},
		{
			name: "Serve index.html at a non-root endpoint's root, without trailing slash",
			setupFiles: func() error {
				return os.WriteFile(filepath.Join(tempDir, "index.html"), []byte("<html>Index</html>"), 0600)
			},
			path:             "/static",
			staticServerPath: "/static",
			expectedCode:     http.StatusOK,
			expectedBody:     "<html>Index</html>",
		},
		{
			// The prefix route must keep its trailing separator: a sibling endpoint sharing the
			// prefix is not this endpoint and must not be served from its directory.
			name: "Sibling endpoint sharing the prefix is not served",
			setupFiles: func() error {
				return os.WriteFile(filepath.Join(tempDir, "index.html"), []byte("<html>Index</html>"), 0600)
			},
			path:             "/staticother/index.html",
			staticServerPath: "/static",
			expectedCode:     http.StatusNotFound,
			expectedBody:     "404 page not found",
		},
	}

	runStaticFileTests(t, tempDir, testCases)
}

// Test_StaticFileServing_EndpointRootWithoutServableIndex covers an endpoint root that resolves to
// a directory holding no file the handler can serve. None of these may be answered with a listing
// of the directory's contents, and none may reach http.ServeContent: with http.FileServer gone,
// validateFile's file type check is the only thing standing between a non-regular path and a 200
// whose body never arrives.
func Test_StaticFileServing_EndpointRootWithoutServableIndex(t *testing.T) {
	tempDir := t.TempDir()

	testCases := []struct {
		name             string
		setupFiles       func() error
		path             string
		staticServerPath string
		expectedCode     int
		expectedBody     string
	}{
		{
			// Without an index file the directory must not be handed to http.FileServer, which
			// would answer with a listing of its contents.
			name: "Endpoint root without an index file is not listed",
			setupFiles: func() error {
				return os.RemoveAll(filepath.Join(tempDir, "index.html"))
			},
			path:             "/static",
			staticServerPath: "/static",
			expectedCode:     http.StatusNotFound,
			expectedBody:     "404 Not Found",
		},
		{
			// Nothing checks the type of the resolved path once http.FileServer is gone, so a
			// directory named index.html would reach http.ServeContent — which writes a
			// Content-Length from the directory's FileInfo and then no body, a 200 the client
			// reads as an unexpected EOF. It has to take the not-found path instead.
			name: "Endpoint root whose index.html is a directory is not served",
			setupFiles: func() error {
				return os.MkdirAll(filepath.Join(tempDir, "index.html"), 0750)
			},
			path:             "/static",
			staticServerPath: "/static",
			expectedCode:     http.StatusNotFound,
			expectedBody:     "404 Not Found",
		},
		{
			// A subdirectory root resolves to a directory the same way the endpoint root does, and
			// is likewise answered rather than listed when it holds no index file.
			name: "Subdirectory without an index file is not listed",
			setupFiles: func() error {
				return os.MkdirAll(filepath.Join(tempDir, "sub"), 0750)
			},
			path:             "/static/sub",
			staticServerPath: "/static",
			expectedCode:     http.StatusNotFound,
			expectedBody:     "404 Not Found",
		},
		{
			// A root without an index file takes the ordinary not-found path, so the directory's own
			// 404.html answers it — the same page a missing file gets, not a mux default.
			name: "Endpoint root without an index file serves 404.html",
			setupFiles: func() error {
				if err := os.RemoveAll(filepath.Join(tempDir, "index.html")); err != nil {
					return err
				}

				return os.WriteFile(filepath.Join(tempDir, "404.html"), []byte("<html>404 Not Found</html>"), 0600)
			},
			path:             "/static",
			staticServerPath: "/static",
			expectedCode:     http.StatusNotFound,
			expectedBody:     "<html>404 Not Found</html>",
		},
	}

	runStaticFileTests(t, tempDir, testCases)
}

// Test_StaticFileServing_DirectoryNameForms covers the forms a caller can give the served
// directory in. staticHandler builds the requested path with filepath.Abs, so the containment
// check compares an absolute, cleaned path against directoryName as it was handed in: a relative
// name, or an absolute one carrying a trailing separator, never matches and every request under
// the endpoint — root or not — is answered with 403. App.AddStaticFiles resolves "./x" and "x"
// against the working directory but leaves an absolute name untouched, so the trailing-separator
// form reaches here from the public API.
func Test_StaticFileServing_DirectoryNameForms(t *testing.T) {
	tempDir := t.TempDir()

	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "index.html"), []byte("<html>Index</html>"), 0600))

	workingDir, err := os.Getwd()
	require.NoError(t, err)

	relativeDir, err := filepath.Rel(workingDir, tempDir)
	require.NoError(t, err)

	sep := string(os.PathSeparator)

	tests := []struct {
		name    string
		dirName string
	}{
		{"absolute", tempDir},
		{"absolute with trailing separator", tempDir + sep},
		{"absolute unclean", tempDir + sep + "." + sep},
		{"relative", relativeDir},
		{"relative with dot prefix", "." + sep + relativeDir},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, path := range []string{"/static", "/static/index.html"} {
				router := NewRouter()
				router.AddStaticFiles(logging.NewMockLogger(logging.DEBUG), "/static", tc.dirName)

				w := httptest.NewRecorder()
				router.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody))

				assert.Equal(t, http.StatusOK, w.Code, "GET %s", path)
				assert.Equal(t, "<html>Index</html>", strings.TrimSpace(w.Body.String()), "GET %s", path)
			}
		})
	}
}

// staticTestEndpoint is the normalized form every endpoint spelling below must converge to.
// A const (rather than a repeated literal) keeps goconst quiet about the request paths.
const staticTestEndpoint = "/static"

// Test_StaticFileServing_EndpointForms covers the endpoint forms a direct caller can pass
// to Router.AddStaticFiles. The route patterns are built from endpoint verbatim while
// ServeHTTP normalizes incoming paths with path.Clean, so a leading or trailing slash
// registers a pattern no request can ever match — every request under the endpoint 404s
// even though registration logs success. (App.AddStaticFiles normalizes as well, so its
// error logs agree on one form; this is the guarantee at the site where the patterns
// are built.)
func Test_StaticFileServing_EndpointForms(t *testing.T) {
	tempDir := t.TempDir()

	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "index.html"), []byte("<html>Index</html>"), 0600))

	tests := []struct {
		name     string
		endpoint string
	}{
		{"bare", "static"},
		{"leading slash", "/static"},
		{"trailing slash", "static/"},
		{"leading and trailing slash", "/static/"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, path := range []string{staticTestEndpoint, staticTestEndpoint + "/index.html"} {
				router := NewRouter()
				router.AddStaticFiles(logging.NewMockLogger(logging.DEBUG), tc.endpoint, tempDir)

				w := httptest.NewRecorder()
				router.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody))

				assert.Equal(t, http.StatusOK, w.Code, "endpoint %q: GET %s", tc.endpoint, path)
				assert.Equal(t, "<html>Index</html>", strings.TrimSpace(w.Body.String()), "endpoint %q: GET %s", tc.endpoint, path)
			}
		})
	}
}

// Test_StaticFileServing_MethodNotAllowed covers the methods a static endpoint does not implement.
// The routes carry no .Methods() matcher — deliberately, because restricting them there drops the
// request to the catch-all and answers 404, which contradicts the 200 the same path gives for GET —
// so the handler is the only thing standing between a DELETE and a 200 carrying the file's content.
func Test_StaticFileServing_MethodNotAllowed(t *testing.T) {
	tempDir := t.TempDir()

	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "index.html"), []byte("<html>Index</html>"), 0600))

	tests := []struct {
		name          string
		method        string
		path          string
		expectedCode  int
		expectedBody  string
		expectedAllow string
	}{
		{"GET at the endpoint root is served", http.MethodGet, "/static", http.StatusOK, "<html>Index</html>", ""},
		{"GET of a file is served", http.MethodGet, "/static/index.html", http.StatusOK, "<html>Index</html>", ""},
		// HEAD is a GET without the body: http.ServeContent writes the headers and omits it.
		{"HEAD at the endpoint root is served", http.MethodHead, "/static", http.StatusOK, "", ""},
		{"POST is refused", http.MethodPost, "/static", http.StatusMethodNotAllowed, "405 Method Not Allowed", "GET, HEAD"},
		{"PUT is refused", http.MethodPut, "/static/index.html", http.StatusMethodNotAllowed, "405 Method Not Allowed", "GET, HEAD"},
		{"PATCH is refused", http.MethodPatch, "/static", http.StatusMethodNotAllowed, "405 Method Not Allowed", "GET, HEAD"},
		// The one that reads as an outright lie without this: "200, deleted, here it is."
		{"DELETE is refused", http.MethodDelete, "/static", http.StatusMethodNotAllowed, "405 Method Not Allowed", "GET, HEAD"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			router := NewRouter()
			router.AddStaticFiles(logging.NewMockLogger(logging.DEBUG), "/static", tempDir)

			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, http.NoBody))

			assert.Equal(t, tc.expectedCode, w.Code)
			assert.Equal(t, tc.expectedBody, strings.TrimSpace(w.Body.String()))

			// RFC 9110 §15.5.6 requires Allow on a 405, and requires it absent nowhere else here.
			assert.Equal(t, tc.expectedAllow, w.Header().Get("Allow"))
		})
	}
}

// Test_StaticFileServing_PermissionDenied covers a path the process is not allowed to read. It is
// the caller being refused rather than the server failing, which is the mapping net/http's own
// toHTTPError makes and the one nginx and Apache make; 500 would tell a monitor the application is
// broken when what it has is a file mode. Two routes reach it — validateFile's own
// errReadPermissionDenied, and a real EACCES from os.Stat — and they must not answer differently.
func Test_StaticFileServing_PermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: the permission bits under test are not enforced")
	}

	tempDir := t.TempDir()

	testCases := []struct {
		name             string
		setupFiles       func() error
		path             string
		staticServerPath string
		expectedCode     int
		expectedBody     string
	}{
		{
			// Caught by validateFile's mode check, which returns errReadPermissionDenied — an error
			// that has to satisfy fs.ErrPermission to be mapped rather than fall through to 500.
			name: "Unreadable file is forbidden, not a server error",
			setupFiles: func() error {
				return os.WriteFile(filepath.Join(tempDir, "noread.txt"), []byte("secret"), 0000)
			},
			path:             "/static/noread.txt",
			staticServerPath: "/static",
			expectedCode:     http.StatusForbidden,
			expectedBody:     "403 Forbidden",
		},
		{
			// The other route: the mode check never runs, because os.Stat of the index file inside an
			// untraversable directory fails with a real EACCES first.
			name: "Untraversable directory is forbidden, not a server error",
			setupFiles: func() error {
				nodir := filepath.Join(tempDir, "nodir")
				if err := os.MkdirAll(nodir, 0750); err != nil {
					return err
				}

				if err := os.WriteFile(filepath.Join(nodir, "index.html"), []byte("<html>X</html>"), 0600); err != nil {
					return err
				}

				return os.Chmod(nodir, 0000)
			},
			path:             "/static/nodir",
			staticServerPath: "/static",
			expectedCode:     http.StatusForbidden,
			expectedBody:     "403 Forbidden",
		},
	}

	// t.TempDir's cleanup cannot walk a directory it has no permission to enter.
	t.Cleanup(func() {
		_ = os.Chmod(filepath.Join(tempDir, "nodir"), 0750)
	})

	runStaticFileTests(t, tempDir, testCases)
}

// Test_StaticFileServing_NonDirectoryDirName covers a served path that is not a directory.
// App.AddStaticFiles only stats it, so a regular file passes registration, and the containment
// check admits the served path itself now that the endpoint root has to resolve to it — together
// that would serve the file verbatim at the endpoint. The old prefix-only comparison failed closed
// here by accident, and registration has to keep it closed on purpose.
func Test_StaticFileServing_NonDirectoryDirName(t *testing.T) {
	tempDir := t.TempDir()

	configFile := filepath.Join(tempDir, "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte("db_password: hunter2"), 0600))

	tests := []struct {
		name    string
		dirName string
	}{
		{"regular file", configFile},
		{"path that does not exist", filepath.Join(tempDir, "absent")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			router := NewRouter()
			router.AddStaticFiles(logging.NewMockLogger(logging.DEBUG), "/data", tc.dirName)

			for _, path := range []string{"/data", "/data/"} {
				w := httptest.NewRecorder()
				router.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody))

				// Nothing was registered, so the request is unrouted rather than refused by the handler.
				assert.Equal(t, http.StatusNotFound, w.Code, "GET %s", path)
				assert.NotContains(t, w.Body.String(), "hunter2", "GET %s", path)
			}
		})
	}
}

// Test_StaticFileServing_NoRedirect covers the paths a file server answers with a redirect rather
// than content. Every such redirect points at a trailing-slash or "./" form of the URL, and
// Router.ServeHTTP's path.Clean strips that form straight back off, so the client is sent in a
// circle it can never satisfy. runStaticFileTests asserts no Location header on every case; these
// are the requests that produce one if the serving path ever goes back through http.FileServer or
// http.ServeFile.
func Test_StaticFileServing_NoRedirect(t *testing.T) {
	tempDir := t.TempDir()

	setupSub := func() error {
		if err := os.MkdirAll(filepath.Join(tempDir, "sub"), 0750); err != nil {
			return err
		}

		return os.WriteFile(filepath.Join(tempDir, "sub", "index.html"), []byte("<html>Sub</html>"), 0600)
	}

	testCases := []struct {
		name             string
		setupFiles       func() error
		path             string
		staticServerPath string
		expectedCode     int
		expectedBody     string
	}{
		{
			// http.FileServer answers a directory with "301 Location: sub/".
			name:             "Subdirectory is served through its index file",
			setupFiles:       setupSub,
			path:             "/static/sub",
			staticServerPath: "/static",
			expectedCode:     http.StatusOK,
			expectedBody:     "<html>Sub</html>",
		},
		{
			// The endpoint's own index file. After StripPrefix the request path is "index.html",
			// which misses http.ServeFile's "/index.html" suffix rule — but http.FileServer, which
			// sees the unstripped path, answered this with "301 Location: ./".
			name: "Explicit index.html at the endpoint root",
			setupFiles: func() error {
				return os.WriteFile(filepath.Join(tempDir, "index.html"), []byte("<html>Index</html>"), 0600)
			},
			path:             "/static/index.html",
			staticServerPath: "/static",
			expectedCode:     http.StatusOK,
			expectedBody:     "<html>Index</html>",
		},
		{
			// The one path that trips http.ServeFile's rule as well: after StripPrefix the request
			// path is "sub/index.html", which does end in "/index.html". http.ServeContent, which
			// is handed an open file rather than a URL, has no such rule.
			name:             "Explicit index.html in a subdirectory",
			setupFiles:       setupSub,
			path:             "/static/sub/index.html",
			staticServerPath: "/static",
			expectedCode:     http.StatusOK,
			expectedBody:     "<html>Sub</html>",
		},
		{
			// A miss whose own path ends in "/index.html" must still get the 404 page, not a
			// redirect issued on the way to serving it.
			name: "Missing index.html in a subdirectory serves 404.html",
			setupFiles: func() error {
				if err := os.MkdirAll(filepath.Join(tempDir, "empty"), 0750); err != nil {
					return err
				}

				return os.WriteFile(filepath.Join(tempDir, "404.html"), []byte("<html>404 Not Found</html>"), 0600)
			},
			path:             "/static/empty/index.html",
			staticServerPath: "/static",
			expectedCode:     http.StatusNotFound,
			expectedBody:     "<html>404 Not Found</html>",
		},
	}

	runStaticFileTests(t, tempDir, testCases)
}

func Test_isRestrictedFile(t *testing.T) {
	tests := []struct {
		name          string
		directoryName string
		url           string
		absPath       string
		expected      bool
	}{
		{
			name:          "file inside static directory is not restricted",
			directoryName: "/app/public",
			url:           "/index.html",
			absPath:       "/app/public/index.html",
			expected:      false,
		},
		{
			name:          "openapi.json inside static directory is restricted",
			directoryName: "/app/public",
			url:           "/openapi.json",
			absPath:       "/app/public/openapi.json",
			expected:      true,
		},
		{
			// A case-insensitive filesystem opens the same spec for this name, so the restriction
			// has to cover every spelling of it rather than the one canonical form.
			name:          "openapi.json in a different case is restricted",
			directoryName: "/app/public",
			url:           "/openapi.JSON",
			absPath:       "/app/public/openapi.JSON",
			expected:      true,
		},
		{
			name:          "file outside static directory is restricted",
			directoryName: "/app/public",
			url:           "/secret.txt",
			absPath:       "/app/secret.txt",
			expected:      true,
		},
		{
			name:          "sibling directory with shared prefix is restricted",
			directoryName: "/app/public",
			url:           "/secret.txt",
			absPath:       "/app/publicother/secret.txt",
			expected:      true,
		},
		{
			name:          "nested file inside static directory is not restricted",
			directoryName: "/app/public",
			url:           "/sub/page.html",
			absPath:       "/app/public/sub/page.html",
			expected:      false,
		},
		{
			// A request for the endpoint root resolves to the directory itself, with no trailing
			// separator. It is the directory being served, not an escape from it.
			name:          "static directory itself is not restricted",
			directoryName: "/app/public",
			url:           "/",
			absPath:       "/app/public",
			expected:      false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := staticFileConfig{directoryName: tc.directoryName}
			result := cfg.isRestrictedFile(tc.url, tc.absPath)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func runStaticFileTests(t *testing.T, tempDir string, testCases []struct {
	name             string
	setupFiles       func() error
	path             string
	staticServerPath string
	expectedCode     int
	expectedBody     string
}) {
	t.Helper()

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.setupFiles(); err != nil {
				t.Fatalf("Failed to set up files: %v", err)
			}

			logger := logging.NewMockLogger(logging.DEBUG)

			router := NewRouter()
			router.AddStaticFiles(logger, tc.staticServerPath, tempDir)

			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, http.NoBody)
			w := httptest.NewRecorder()

			router.ServeHTTP(w, req)

			assert.Equal(t, tc.expectedCode, w.Code)
			assert.Equal(t, tc.expectedBody, strings.TrimSpace(w.Body.String()))

			// A static endpoint never redirects. Every redirect the file server used to issue
			// pointed at a trailing-slash or "./" form that Router.ServeHTTP's path.Clean undoes,
			// so any Location here is a client loop waiting to happen.
			assert.Empty(t, w.Header().Get("Location"), "static file serving must not redirect")
		})
	}
}

// discardingResponseWriter is a zero-cost ResponseWriter for benchmarks
// that should measure routing/handler cost without including the per-iter
// allocation of httptest.NewRecorder. Shared across the http-package
// benchmarks (router, responder).
type discardingResponseWriter struct {
	h http.Header
}

func (d *discardingResponseWriter) Header() http.Header {
	if d.h == nil {
		d.h = http.Header{}
	}

	return d.h
}

func (*discardingResponseWriter) Write(b []byte) (int, error) { return len(b), nil }
func (*discardingResponseWriter) WriteHeader(int)             {}

// noopHandler returns an http.Handler that discards the request and
// writes nothing. Used by router benchmarks to isolate router cost from
// any handler-side work.
func noopHandler() http.Handler {
	return http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
}

// BenchmarkRouter_Get_Static measures the per-request cost of routing
// a request to an exact-match route (no path parameters). Closest
// approximation to TFB's /plaintext routing cost.
//
// Hot path under measurement:
//   - Router.ServeHTTP path normalization (ServeHTTP, this file)
//   - gorilla/mux.Router.ServeHTTP route matching
//
// PR targets that should move this number:
//   - PR-12 (path-clean fast path) — small win
//   - PR-N (gorilla/mux → chi) — largest win, separate initiative
func BenchmarkRouter_Get_Static(b *testing.B) {
	r := NewRouter()
	r.Add(http.MethodGet, "/plaintext", noopHandler())

	req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/plaintext", http.NoBody)
	w := &discardingResponseWriter{}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		r.ServeHTTP(w, req)
	}
}

// BenchmarkRouter_Get_PathParam measures the per-request cost of routing
// to a path with a parameter ({id}). Includes gorilla/mux's parameter
// extraction overhead, which is part of why mux is slower than radix-tree
// routers (chi, httprouter).
func BenchmarkRouter_Get_PathParam(b *testing.B) {
	r := NewRouter()
	r.Add(http.MethodGet, "/users/{id}", noopHandler())

	req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/users/42", http.NoBody)
	w := &discardingResponseWriter{}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		r.ServeHTTP(w, req)
	}
}

func BenchmarkRouter_GET_HEAD(b *testing.B) {
	for _, matcher := range []string{MatcherMux, MatcherTrie} {
		b.Run(matcher, func(b *testing.B) {
			b.Setenv(RouterEnvVar, matcher)

			for _, route := range []struct {
				name, pattern, target string
			}{
				{"simple", "/users", "/users"},
				{"parameter", "/users/{id}", "/users/42"},
			} {
				for _, method := range []string{http.MethodGet, http.MethodHead} {
					b.Run(route.name+"/"+method, func(b *testing.B) {
						router := NewRouter()
						router.Add(http.MethodGet, route.pattern, noopHandler())
						req := httptest.NewRequestWithContext(b.Context(), method, route.target, http.NoBody)
						writer := &discardingResponseWriter{}
						router.ServeHTTP(writer, req)

						b.ReportAllocs()
						b.ResetTimer()

						for range b.N {
							router.ServeHTTP(writer, req)
						}
					})
				}
			}
		})
	}
}

func Test_Router_AllowedMethods(t *testing.T) {
	r := NewRouter()
	r.Add(http.MethodGet, "/users", noopHandler())
	r.Add(http.MethodPost, "/users", noopHandler())
	r.Add(http.MethodPut, "/users/{id}", noopHandler())
	r.Add(http.MethodDelete, "/users/{id}", noopHandler())
	r.Add(http.MethodGet, "/orders/{id:[0-9]+}", noopHandler())
	// Registered after the /orders route, so a mismatch it records must not leak into the next one.
	r.Add(http.MethodPost, "/orders/new", noopHandler())

	tests := []struct {
		name     string
		method   string
		path     string
		expected []string
	}{
		{"exact match with GET and POST", http.MethodPatch, "/users", []string{"GET", "HEAD", "POST"}},
		{"path param match with PUT and DELETE", http.MethodPatch, "/users/123", []string{"DELETE", "PUT"}},
		{"unregistered path", http.MethodPatch, "/unknown", nil},
		{"regexp parameter that does not match is not the route", http.MethodPatch, "/orders/abc", nil},
		{"regexp parameter that matches", http.MethodPatch, "/orders/42", []string{"GET", "HEAD"}},
		{"only the route whose path matches is listed", http.MethodGet, "/orders/new", []string{"POST"}},
		{"the request's own method is listed when registered", http.MethodGet, "/users", []string{"GET", "HEAD", "POST"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, http.NoBody)
			assert.Equal(t, tc.expected, r.AllowedMethods(req))
		})
	}
}

// countedRoutes registers n GET routes directly on mux, each counting how often it is asked to
// match. The counter is the route's first matcher, so it sees every Match call on that route.
func countedRoutes(r *Router, n int) *atomic.Int64 {
	var calls atomic.Int64

	for i := range n {
		r.Router.NewRoute().MatcherFunc(func(*http.Request, *mux.RouteMatch) bool {
			calls.Add(1)

			return true
		}).Methods(http.MethodGet).Path(fmt.Sprintf("/route-%d", i)).Handler(noopHandler())
	}

	return &calls
}

// Test_Router_AllowedMethods_DoesNotScanEveryRoute pins what keeps a 404 from costing two full
// scans: mux has already walked every route to reject the request, and AllowedMethods must not
// walk them again. It may only match the routes registered under the request's path.
func Test_Router_AllowedMethods_DoesNotScanEveryRoute(t *testing.T) {
	const routes = 500

	for _, matcher := range []string{MatcherMux, MatcherTrie} {
		t.Run(matcher, func(t *testing.T) {
			t.Setenv(RouterEnvVar, matcher)

			r := NewRouter()
			calls := countedRoutes(r, routes)

			unknown := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/nope", http.NoBody)
			assert.Nil(t, r.AllowedMethods(unknown))
			assert.Zero(t, calls.Load(), "an unregistered path must not match any route")

			wrongMethod := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/route-7", http.NoBody)
			// These routes bypass Router.Add and explicitly accept GET only.
			assert.Equal(t, []string{http.MethodGet}, r.AllowedMethods(wrongMethod))
			assert.EqualValues(t, 1, calls.Load(), "only the route registered at the path is matched")
		})
	}
}

// Benchmark_Router_AllowedMethods_Miss measures the lookup an unregistered path pays on top of
// mux's own scan, at a route count where a second scan would show.
func Benchmark_Router_AllowedMethods_Miss(b *testing.B) {
	r := NewRouter()

	for i := range 1000 {
		r.Add(http.MethodGet, fmt.Sprintf("/route-%d/{id}", i), noopHandler())
	}

	req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/nope", http.NoBody)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = r.AllowedMethods(req)
	}
}

// serveTraced serves r on a router with one route, inside the span a tracing middleware would have
// started, and returns the recorded spans by name.
func serveTraced(t *testing.T, r *http.Request, sampler sdktrace.Sampler, pattern string, handler http.HandlerFunc,
	mws ...Middleware) map[string]sdktrace.ReadOnlySpan {
	t.Helper()

	prev := otel.GetTextMapPropagator()

	t.Cleanup(func() { otel.SetTextMapPropagator(prev) })
	otel.SetTextMapPropagator(propagation.TraceContext{})

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSampler(sampler), sdktrace.WithSpanProcessor(recorder))

	router := NewRouter()
	router.UseMiddleware(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
			ctx, span := provider.Tracer("test").Start(ctx, "request")

			defer span.End()

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	router.UseMiddleware(mws...)
	router.Add(r.Method, pattern, handler)
	router.PathPrefix("/").HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })

	router.ServeHTTP(httptest.NewRecorder(), r)

	spans := make(map[string]sdktrace.ReadOnlySpan)
	for _, span := range recorder.Ended() {
		spans[span.Name()] = span
	}

	return spans
}

func spanAttrs(span sdktrace.ReadOnlySpan) map[string]string {
	attrs := make(map[string]string)
	for _, kv := range span.Attributes() {
		attrs[string(kv.Key)] = kv.Value.String()
	}

	return attrs
}

// The "gofr-router" span carries what it carried when otelhttp created it (up to v1.56.6). The query
// string was never on it, and must not be: it can hold secrets.
func Test_Router_RouterSpanAttributes(t *testing.T) {
	get := func(target string) *http.Request {
		return httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
	}

	full := get("http://shop.example:8000/users/42?token=secret")
	full.RemoteAddr = "10.1.2.3:4567"
	full.Header.Set("User-Agent", "curl/8.5")
	full.Header.Set("X-Forwarded-For", "203.0.113.7, 10.0.0.1")

	upload := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://[::1]/upload", strings.NewReader("hello"))
	upload.RemoteAddr = "[2001:db8::1]:99"

	tests := []struct {
		desc       string
		request    *http.Request
		pattern    string
		handler    http.HandlerFunc
		want       map[string]string
		wantStatus codes.Code
	}{
		{
			desc: "path parameter, proxy and query string", request: full, pattern: "/users/{id}",
			handler: func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") },
			want: map[string]string{
				"http.request.method": "GET", "url.scheme": "http", "url.path": "/users/42",
				"server.address": "shop.example", "server.port": "8000",
				"network.peer.address": "10.1.2.3", "network.peer.port": "4567", "network.protocol.version": "1.1",
				"client.address": "203.0.113.7", "user_agent.original": "curl/8.5",
				"http.response.status_code": "200", "http.response.body.size": "2",
			},
		},
		{
			desc: "request body, IPv6, default port and a server error", request: upload, pattern: "/upload",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)

				w.WriteHeader(http.StatusBadGateway)
			},
			want: map[string]string{
				"http.request.method": "POST", "url.scheme": "https", "url.path": "/upload", "server.address": "::1",
				"network.peer.address": "2001:db8::1", "network.peer.port": "99", "network.protocol.version": "1.1",
				"client.address": "2001:db8::1", "http.request.body.size": "5", "http.response.status_code": "502",
			},
			wantStatus: codes.Error,
		},
		{
			desc: "client error is not an error of the server", request: get("http://shop.example/missing"), pattern: "/missing",
			handler: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) },
			want: map[string]string{
				"http.request.method": "GET", "url.scheme": "http", "url.path": "/missing", "server.address": "shop.example",
				"network.peer.address": "192.0.2.1", "network.peer.port": "1234", "network.protocol.version": "1.1",
				"client.address": "192.0.2.1", "http.response.status_code": "404",
			},
		},
	}

	for i, tc := range tests {
		span := serveTraced(t, tc.request, sdktrace.AlwaysSample(), tc.pattern, tc.handler)["gofr-router"]
		require.NotNil(t, span, "TEST[%d], Failed.\n%s", i, tc.desc)

		assert.Equal(t, tc.want, spanAttrs(span), "TEST[%d], Failed.\n%s", i, tc.desc)
		assert.Equal(t, tc.wantStatus, span.Status().Code, "TEST[%d], Failed.\n%s", i, tc.desc)
		assert.Equal(t, trace.SpanKindServer, span.SpanKind(), "TEST[%d], Failed.\n%s", i, tc.desc)
		assert.Equal(t, routerSpanScope, span.InstrumentationScope().Name, "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

// Which requests get the span, and where it hangs: below the span around it, or, when the request
// carries a trace, below the caller's span.
func Test_Router_RouterSpanParent(t *testing.T) {
	const caller = "00f067aa0ba902b7" // spellchecker:disable-line

	endsEarly := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, span := trace.SpanFromContext(r.Context()).TracerProvider().Tracer("test").Start(r.Context(), "auth")
			span.End()

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}

	tests := []struct {
		desc        string
		path        string
		traceparent string
		sampler     sdktrace.Sampler
		mws         []Middleware
		wantParent  string // the name of the parent span, or the caller's span ID
	}{
		{desc: "no incoming trace", path: "/hello", sampler: sdktrace.AlwaysSample(), wantParent: "request"},
		{desc: "incoming trace", path: "/hello", sampler: sdktrace.AlwaysSample(), wantParent: caller,
			traceparent: "00-4bf92f3577b34da6a3ce929d0e0e4736-" + caller + "-01"},
		{desc: "a middleware ended its span before the handler", path: "/hello", sampler: sdktrace.AlwaysSample(),
			mws: []Middleware{endsEarly}, wantParent: "auth"},
		{desc: "not sampled", path: "/hello", sampler: sdktrace.NeverSample()},
		{desc: "no route added with Add", path: "/nope", sampler: sdktrace.AlwaysSample()},
	}

	for i, tc := range tests {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, http.NoBody)
		if tc.traceparent != "" {
			r.Header.Set("Traceparent", tc.traceparent)
		}

		var inHandler trace.SpanContext

		spans := serveTraced(t, r, tc.sampler, "/hello", func(_ http.ResponseWriter, r *http.Request) {
			inHandler = trace.SpanContextFromContext(r.Context())
		}, tc.mws...)

		span, ok := spans["gofr-router"]
		require.Equal(t, tc.wantParent != "", ok, "TEST[%d], Failed.\n%s", i, tc.desc)

		if !ok {
			continue
		}

		parent := span.Parent().SpanID().String()
		if p, found := spans[tc.wantParent]; found {
			assert.Equal(t, p.SpanContext().SpanID().String(), parent, "TEST[%d], Failed.\n%s", i, tc.desc)
		} else {
			assert.Equal(t, tc.wantParent, parent, "TEST[%d], Failed.\n%s", i, tc.desc)
		}

		assert.Equal(t, span.SpanContext().SpanID(), inHandler.SpanID(), "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

// A handler must reach the connection through the writer the span wraps, and an untraced one must
// get the writer as it is.
func Test_Router_RouterSpanWriter(t *testing.T) {
	serve := func(ctx context.Context, w http.ResponseWriter, handler http.HandlerFunc) {
		router := NewRouter()
		router.Add(http.MethodGet, "/stream", handler)
		router.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/stream", http.NoBody))
	}

	ctx, span := sdktrace.NewTracerProvider().Tracer("test").Start(t.Context(), "request")
	defer span.End()

	rec := httptest.NewRecorder()

	serve(ctx, rec, func(w http.ResponseWriter, _ *http.Request) {
		assert.NotSame(t, rec, w)
		assert.NoError(t, http.NewResponseController(w).Flush())

		_, _, err := w.(http.Hijacker).Hijack()
		assert.ErrorIs(t, err, http.ErrNotSupported)
	})
	assert.True(t, rec.Flushed)

	serve(t.Context(), rec, func(w http.ResponseWriter, _ *http.Request) { assert.Same(t, rec, w) })
}
