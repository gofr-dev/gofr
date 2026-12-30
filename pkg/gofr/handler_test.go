package gofr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/datasource"
	gofrHTTP "gofr.dev/pkg/gofr/http"
	"gofr.dev/pkg/gofr/http/response"
	"gofr.dev/pkg/gofr/internal/errhide"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

var (
	errTest = errors.New("some error")
)

func TestHandler_ServeHTTP(t *testing.T) {
	testCases := []struct {
		desc       string
		method     string
		data       any
		err        error
		statusCode int
		body       string
	}{
		{"method is get, data is nil and error is nil", http.MethodGet, nil, nil, http.StatusOK,
			`{}`},
		{"method is get, data is mil, error is not nil", http.MethodGet, nil, errTest, http.StatusInternalServerError,
			`{"error":{"message":"some error"}}`},
		{"method is get, data is mil, error is http error", http.MethodGet, nil, gofrHTTP.ErrorEntityNotFound{}, http.StatusNotFound,
			`{"error":{"message":"No entity found with : "}}`},
		{"method is post, data is nil and error is nil", http.MethodPost, "Created", nil, http.StatusCreated,
			`{"data":"Created"}`},
		{"method is delete, data is nil and error is nil", http.MethodDelete, nil, nil, http.StatusNoContent,
			`{}`},
	}

	for i, tc := range testCases {
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), tc.method, "/", http.NoBody)
		c := &container.Container{
			Logger: logging.NewLogger(logging.FATAL),
		}

		handler{
			function: func(*Context) (any, error) {
				return tc.data, tc.err
			},
			container: c,
		}.ServeHTTP(w, r)

		assert.Containsf(t, w.Body.String(), tc.body, "TEST[%d], Failed.\n%s", i, tc.desc)
		assert.Equal(t, tc.statusCode, w.Code, "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

func TestHandler_ServeHTTP_Timeout(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)

	h := handler{requestTimeout: 100 * time.Millisecond}

	h.container = &container.Container{Logger: logging.NewLogger(logging.FATAL)}
	h.function = func(*Context) (any, error) {
		time.Sleep(200 * time.Millisecond)

		return "hey", nil
	}

	h.ServeHTTP(w, r)

	assert.Equal(t, http.StatusRequestTimeout, w.Code, "TestHandler_ServeHTTP_Timeout Failed")
	assert.Contains(t, w.Body.String(), "request timed out", "TestHandler_ServeHTTP_Timeout Failed")
}

func TestHandler_ServeHTTP_Panic(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)

	h := handler{}

	h.container = &container.Container{Logger: logging.NewLogger(logging.FATAL)}
	h.function = func(*Context) (any, error) {
		panic("runtime panic")
	}

	h.ServeHTTP(w, r)

	assert.Equal(t, http.StatusInternalServerError, w.Code, "TestHandler_ServeHTTP_Panic Failed")

	assert.Contains(t, w.Body.String(), http.StatusText(http.StatusInternalServerError), "TestHandler_ServeHTTP_Panic Failed")
}

func TestHandler_ServeHTTP_WithHeaders(t *testing.T) {
	testCases := []struct {
		desc       string
		method     string
		data       any
		headers    map[string]string
		err        error
		statusCode int
		body       string
	}{
		{
			desc:   "Response with headers, method is GET, no error",
			method: http.MethodGet,
			data: response.Response{
				Headers: map[string]string{
					"X-Custom-Header": "custom-value",
					"Content-Type":    "application/json",
				},
				Data: map[string]string{
					"message": "Hello, World!",
				},
			},
			headers: map[string]string{
				"X-Custom-Header": "custom-value",
				"Content-Type":    "application/json",
			},
			statusCode: http.StatusOK,
			body:       `{"message":"Hello, World!"}`,
		},
		{
			desc:       "No headers, method is GET, data is simple string, no error",
			method:     http.MethodGet,
			data:       "simple string",
			statusCode: http.StatusOK,
			body:       `"simple string"`,
		},
	}

	for i, tc := range testCases {
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), tc.method, "/", http.NoBody)
		c := &container.Container{
			Logger: logging.NewLogger(logging.FATAL),
		}

		handler{
			function: func(*Context) (any, error) {
				return tc.data, tc.err
			},
			container: c,
		}.ServeHTTP(w, r)

		assert.Containsf(t, w.Body.String(), tc.body, "TEST[%d], Failed.\n%s", i, tc.desc)

		assert.Equal(t, tc.statusCode, w.Code, "TEST[%d], Failed.\n%s", i, tc.desc)

		for key, expectedValue := range tc.headers {
			assert.Equal(t, expectedValue, w.Header().Get(key), "TEST[%d], Failed. Header mismatch: %s", i, key)
		}
	}
}

func TestHandler_faviconHandlerError(t *testing.T) {
	c := Context{
		Context: t.Context(),
	}

	d, _ := os.ReadFile("static/favicon.ico")

	// renaming the file to produce the error case and rename it back to original after completion of test.
	_, err := os.Stat("static/favicon.ico")
	if err != nil {
		t.Errorf("favicon.ico file not found in static directory")
		return
	}

	err = os.Rename("static/favicon.ico", "static/newFavicon.ico")
	if err != nil {
		t.Errorf("error in renaming favicon.ico!")
	}

	defer func() {
		err = os.Rename("static/newFavicon.ico", "static/favicon.ico")
		if err != nil {
			t.Errorf("error in renaming file back to favicon.ico")
		}
	}()

	data, err := faviconHandler(&c)

	require.NoError(t, err, "TEST Failed.\n")

	assert.Equal(t, response.File{
		Content:     d,
		ContentType: "image/x-icon",
	}, data, "TEST Failed.\n")
}

func TestHandler_faviconHandler(t *testing.T) {
	c := Context{
		Context: t.Context(),
	}

	d, _ := os.ReadFile("static/favicon.ico")
	data, err := faviconHandler(&c)

	require.NoError(t, err, "TEST Failed.\n")

	assert.Equal(t, response.File{
		Content:     d,
		ContentType: "image/x-icon",
	}, data, "TEST Failed.\n")
}

func TestHandler_catchAllHandler(t *testing.T) {
	c := Context{
		Context: t.Context(),
	}

	data, err := catchAllHandler(&c)

	assert.Nil(t, data, "TEST Failed.\n")

	assert.Equal(t, gofrHTTP.ErrorInvalidRoute{}, err, "TEST Failed.\n")
}

func TestHandler_methodNotAllowedHandler(t *testing.T) {
	c := Context{
		Context: t.Context(),
	}

	data, err := methodNotAllowedHandler(&c)

	assert.Nil(t, data, "TEST Failed.\n")

	assert.Equal(t, gofrHTTP.ErrorMethodNotAllowed{}, err, "TEST Failed.\n")
}

func TestHandler_livelinessHandler(t *testing.T) {
	resp, err := liveHandler(&Context{})

	require.NoError(t, err)
	assert.Contains(t, fmt.Sprint(resp), "UP")
}

func TestHandler_healthHandler(t *testing.T) {
	testutil.NewServerConfigs(t)

	a := New()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/.well-known/alive", r.URL.Path)

		w.WriteHeader(http.StatusOK)
	}))

	a.AddHTTPService("test-service", server.URL)

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "", http.NoBody)

	r := gofrHTTP.NewRequest(req)

	ctx := newContext(nil, r, a.container)

	h, err := a.healthHandler(ctx)

	require.NoError(t, err)
	require.NotNil(t, h)

	// The public endpoint must expose only {name, status} and never per-dependency details
	// (hosts, ports, credentials, connection stats). See issue #3802.
	resp, ok := h.(healthResponse)
	require.True(t, ok, "expected redacted healthResponse, got %T", h)
	assert.NotEmpty(t, resp.Status)

	body, err := json.Marshal(resp)
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(body, &got))

	// Pin the exact key set rather than blocklisting known-bad keys, so any future field added to
	// the public body — an ES username, a port, a version — fails this test instead of leaking.
	assert.Equal(t, []string{"name", "status"}, slices.Sorted(maps.Keys(got)))
}

func TestHandler_aggregateStatus(t *testing.T) {
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer live.Close()

	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer dead.Close()

	tests := []struct {
		desc string
		url  string
		want string
	}{
		{"all dependencies healthy", live.URL, "UP"},
		{"a dependency down", dead.URL, "DEGRADED"},
	}

	for i, tc := range tests {
		testutil.NewServerConfigs(t)

		a := New()
		a.AddHTTPService("test-service", tc.url)

		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "", http.NoBody)
		ctx := newContext(nil, gofrHTTP.NewRequest(req), a.container)

		// Only the aggregate string survives — never a per-dependency details map.
		assert.Equal(t, tc.want, aggregateStatus(ctx), "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

// downstream returns a dependency URL that makes GoFr's own dependency checks report DEGRADED
// (500) or UP (200), so readiness can be exercised against both framework verdicts.
func downstream(t *testing.T, healthy bool) string {
	t.Helper()

	code := http.StatusInternalServerError
	if healthy {
		code = http.StatusOK
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)

	return srv.URL
}

// assertReadiness drives healthHandler and asserts the outcome. wantStatus is the status expected in
// the redacted {name, status} body of a 200; an empty wantStatus expects a not-ready result instead —
// no body and a 503 whose message is only "DOWN", the reason staying in the logs.
func assertReadiness(t *testing.T, a *App, ctx *Context, wantStatus, msg string) {
	t.Helper()

	h, err := a.healthHandler(ctx)

	if wantStatus != "" {
		require.NoError(t, err, msg)

		resp, ok := h.(healthResponse)
		require.True(t, ok, "%s: expected healthResponse, got %T", msg, h)
		assert.Equal(t, wantStatus, resp.Status, msg)

		return
	}

	require.Nil(t, h, msg)

	var sc interface{ StatusCode() int }

	require.ErrorAs(t, err, &sc, msg)
	assert.Equal(t, http.StatusServiceUnavailable, sc.StatusCode(), msg)
	assert.Equal(t, statusDown, err.Error(), msg)
}

// errCheck is the failure a registered readiness check reports in these tests.
var errCheck = errors.New("dependency unavailable")

// readinessApp returns an app with one registered dependency, healthy or not, together with a
// context to drive healthHandler with — so readiness is exercised against a real framework verdict.
func readinessApp(t *testing.T, depHealthy bool) (*App, *Context) {
	t.Helper()

	testutil.NewServerConfigs(t)

	a := New()
	a.AddHTTPService("test-service", downstream(t, depHealthy))

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "", http.NoBody)

	return a, newContext(nil, gofrHTTP.NewRequest(req), a.container)
}

// check returns a readiness check that always reports err.
func check(err error) ReadinessCheck {
	return func(*Context) error { return err }
}

func TestApp_AddReadinessCheck(t *testing.T) {
	tests := []struct {
		desc       string
		depHealthy bool
		register   func(a *App)
		// wantStatus is the status reported with a 200; empty means a not-ready 503 is expected.
		wantStatus string
	}{
		{"no check registered still answers 200 with the aggregate", false, nil, "DEGRADED"},
		{"a nil check is ignored", false, func(a *App) { a.AddReadinessCheck(nil) }, "DEGRADED"},
		{
			"default check is ready when both sides pass", true,
			func(a *App) { a.AddReadinessCheck(check(nil)) }, statusUp,
		},
		{
			"default check fails on the framework verdict", false,
			func(a *App) { a.AddReadinessCheck(check(nil)) }, "",
		},
		{
			"default check fails on its own verdict", true,
			func(a *App) { a.AddReadinessCheck(check(errCheck)) }, "",
		},
		{
			"replacing check ignores a degraded framework", false,
			func(a *App) { a.AddReadinessCheck(check(nil), ReplaceFrameworkChecks()) }, statusUp,
		},
		{
			"replacing check still gates readiness", true,
			func(a *App) { a.AddReadinessCheck(check(errCheck), ReplaceFrameworkChecks()) }, "",
		},
		{
			"checks accumulate - all must pass", true,
			func(a *App) { a.AddReadinessCheck(check(nil)); a.AddReadinessCheck(check(nil)) }, statusUp,
		},
		{
			"checks accumulate - the second is not lost", true,
			func(a *App) { a.AddReadinessCheck(check(nil)); a.AddReadinessCheck(check(errCheck)) }, "",
		},
		{
			"a nil check drops its options too, rather than half-applying a bug", false,
			func(a *App) {
				a.AddReadinessCheck(nil, ReplaceFrameworkChecks())
				a.AddReadinessCheck(check(nil))
			},
			"",
		},
		{
			"a nil check with options still leaves the default behavior", false,
			func(a *App) { a.AddReadinessCheck(nil, ReplaceFrameworkChecks()) }, "DEGRADED",
		},
		{
			"the option on any one registration replaces the framework checks", false,
			func(a *App) {
				a.AddReadinessCheck(check(nil))
				a.AddReadinessCheck(check(nil), ReplaceFrameworkChecks())
			},
			statusUp,
		},
	}

	for i, tc := range tests {
		a, ctx := readinessApp(t, tc.depHealthy)

		if tc.register != nil {
			tc.register(a)
		}

		assertReadiness(t, a, ctx, tc.wantStatus, fmt.Sprintf("TEST[%d], Failed.\n%s", i, tc.desc))
	}
}

// TestApp_healthHandler_logsReason pins the only record of why a probe failed: the response body is
// deliberately just "DOWN", so if this line regresses an operator has a 503 and no reason anywhere.
func TestApp_healthHandler_logsReason(t *testing.T) {
	logs := testutil.StdoutOutputForFunc(func() {
		a, ctx := readinessApp(t, true)
		a.AddReadinessCheck(check(errCheck), ReplaceFrameworkChecks())

		_, err := a.healthHandler(ctx)
		require.Error(t, err)
	})

	assert.Contains(t, logs, "readiness: not ready")
	assert.Contains(t, logs, errCheck.Error())
}

// TestApp_AddReadinessCheck_nilIsLogged pins that a dropped registration is reported: a nil check is
// a programming error, and dropping it silently is what made the option-carrying case ambiguous.
func TestApp_AddReadinessCheck_nilIsLogged(t *testing.T) {
	logs := testutil.StderrOutputForFunc(func() {
		testutil.NewServerConfigs(t)

		a := New()
		a.AddReadinessCheck(nil, ReplaceFrameworkChecks())
	})

	assert.Contains(t, logs, "invalid readiness check")
}

// TestApp_healthHandler_evaluationOrder pins that GoFr's own checks are evaluated before the
// application's, which is only observable in which reason reaches the log when both sides fail.
func TestApp_healthHandler_evaluationOrder(t *testing.T) {
	logs := testutil.StdoutOutputForFunc(func() {
		a, ctx := readinessApp(t, false)
		a.AddReadinessCheck(check(errCheck))

		_, err := a.healthHandler(ctx)
		require.Error(t, err)
	})

	assert.Contains(t, logs, errFrameworkChecks.Error())
	assert.NotContains(t, logs, errCheck.Error())
}

// TestApp_errNotReady pins what a not-ready result reports: only "DOWN", a 503, and WARN — the
// level #3857 asked for, since a 503 here is expected during startup and rolling deploys.
func TestApp_errNotReady(t *testing.T) {
	assert.Equal(t, statusDown, errNotReady{}.Error())
	assert.Equal(t, http.StatusServiceUnavailable, errNotReady{}.StatusCode())
	assert.Equal(t, logging.WARN, errNotReady{}.LogLevel())
}

func TestApp_FrameworkReadiness(t *testing.T) {
	tests := []struct {
		desc       string
		depHealthy bool
		wantErr    bool
	}{
		{"all dependencies healthy", true, false},
		{"a dependency down", false, true},
	}

	for i, tc := range tests {
		_, ctx := readinessApp(t, tc.depHealthy)

		err := FrameworkReadiness(ctx)

		if !tc.wantErr {
			require.NoError(t, err, "TEST[%d], Failed.\n%s", i, tc.desc)
			continue
		}

		require.ErrorIs(t, err, errFrameworkChecks, "TEST[%d], Failed.\n%s", i, tc.desc)
		// The aggregate status may be reported, but never the per-dependency detail behind it.
		assert.Contains(t, err.Error(), "DEGRADED", "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

func TestApp_logReadiness(t *testing.T) {
	tests := []struct {
		desc     string
		register func(a *App)
		want     string
	}{
		{"nothing logged without an app check", nil, ""},
		{
			"the default mode says the framework checks still gate",
			func(a *App) { a.AddReadinessCheck(check(nil)) },
			"readiness: 1 app check(s) registered - framework checks: enabled",
		},
		{
			"the replacing mode says so, rather than being inferred from a call site",
			func(a *App) {
				a.AddReadinessCheck(check(nil))
				a.AddReadinessCheck(check(nil), ReplaceFrameworkChecks())
			},
			"readiness: 2 app check(s) registered - framework checks: replaced by the app checks",
		},
	}

	for i, tc := range tests {
		logs := testutil.StdoutOutputForFunc(func() {
			testutil.NewServerConfigs(t)

			a := New()
			if tc.register != nil {
				tc.register(a)
			}

			a.logReadiness()
		})

		if tc.want == "" {
			assert.NotContains(t, logs, "readiness:", "TEST[%d], Failed.\n%s", i, tc.desc)
			continue
		}

		assert.Contains(t, logs, tc.want, "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

// TestApp_AddReadinessCheck_concurrent registers checks while probes and the startup announcement
// are in flight. Registration is documented as pre-Run, but nothing enforces it — httpServerSetup
// runs on whichever goroutine called Run — and the endpoint is probed at Kubernetes frequency, so
// the field is guarded on every path: this fails under -race if any of those guards is dropped.
func TestApp_AddReadinessCheck_concurrent(t *testing.T) {
	a, ctx := readinessApp(t, true)

	var wg sync.WaitGroup

	for range 10 {
		wg.Add(3)

		go func() {
			defer wg.Done()

			a.AddReadinessCheck(check(nil))
		}()

		go func() {
			defer wg.Done()

			_, _ = a.healthHandler(ctx)
		}()

		go func() {
			defer wg.Done()

			a.logReadiness()
		}()
	}

	wg.Wait()
}

// TestApp_httpServerSetup_logsReadiness tests the wiring, not the function: TestApp_logReadiness
// calls the method directly, so it stays green if the call is dropped from httpServerSetup.
func TestApp_httpServerSetup_logsReadiness(t *testing.T) {
	logs := testutil.StdoutOutputForFunc(func() {
		testutil.NewServerConfigs(t)

		a := New()
		a.AddReadinessCheck(check(nil))
		a.httpServerSetup()
	})

	assert.Contains(t, logs, "readiness: 1 app check(s) registered")
}

func TestHandler_ServeHTTP_ContextCanceled(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)

	// Create a context that's already canceled
	ctx, cancel := context.WithCancel(r.Context())
	cancel() // Cancel immediately

	r = r.WithContext(ctx)

	h := handler{
		container: &container.Container{Logger: logging.NewLogger(logging.FATAL)},
	}

	h.function = func(*Context) (any, error) {
		time.Sleep(100 * time.Millisecond)
		return "should not reach", nil
	}

	h.ServeHTTP(w, r)

	assert.Equal(t, 499, w.Code, "Should return HTTP 499 for client closed request")
	assert.Contains(t, w.Body.String(), "client closed request", "Should contain error message")
}

// TestHandler_ServeHTTP_InlinePath_NormalResponse pins the byte shape of
// a successful response on the inline (no-timeout, no-WS) path so a
// refactor of the goroutine-elimination optimization can not silently
// drop bytes from the on-the-wire JSON envelope. Goroutine path is
// exercised by TestHandler_ServeHTTP_Timeout.
func TestHandler_ServeHTTP_InlinePath_NormalResponse(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)

	h := handler{
		container: &container.Container{Logger: logging.NewLogger(logging.FATAL)},
	}
	h.function = func(*Context) (any, error) {
		return map[string]string{"message": "hi"}, nil
	}

	h.ServeHTTP(w, r)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `{"data":{"message":"hi"}}`)
}

// TestHandler_ServeHTTP_InlinePath_HandlerError pins the wire shape when
// the handler returns an error on the inline path. The "wire shape
// preservation" claim is the whole point of this optimization — if this
// test fails, the optimization is breaking error responses for users
// without REQUEST_TIMEOUT.
func TestHandler_ServeHTTP_InlinePath_HandlerError(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)

	h := handler{
		container: &container.Container{Logger: logging.NewLogger(logging.FATAL)},
	}
	h.function = func(*Context) (any, error) {
		return nil, gofrHTTP.ErrorEntityNotFound{}
	}

	h.ServeHTTP(w, r)

	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Contains(t, w.Body.String(), `"error"`)
	assert.Contains(t, w.Body.String(), "No entity found")
}

func TestHandler_ServeHTTP_ContextTimeout(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)

	// Create context with 50ms timeout
	ctx, cancel := context.WithTimeout(r.Context(), 1*time.Millisecond)
	defer cancel()

	r = r.WithContext(ctx)

	h := handler{
		container: &container.Container{Logger: logging.NewLogger(logging.FATAL)},
	}

	h.function = func(*Context) (any, error) {
		// Sleep longer than timeout to trigger deadline exceeded
		time.Sleep(10 * time.Millisecond)
		return "should timeout", nil
	}

	h.ServeHTTP(w, r)

	assert.Equal(t, http.StatusRequestTimeout, w.Code, "Should return HTTP 408 for context timeout")
	assert.Contains(t, w.Body.String(), "request timed out")
}

func TestIntegration_ConcurrentClientCancellations(t *testing.T) {
	ports := testutil.NewServerConfigs(t)
	t.Setenv("METRICS_PORT", strconv.Itoa(ports.MetricsPort))

	t.Setenv("HTTP_PORT", strconv.Itoa(ports.HTTPPort))

	var requestCount atomic.Int64

	var completedCount atomic.Int64

	app := New()

	app.GET("/concurrent", func(_ *Context) (any, error) {
		requestCount.Add(1)

		// Simulate work
		time.Sleep(10 * time.Millisecond)

		completedCount.Add(1)

		return map[string]string{"status": "completed"}, nil
	})

	go func() {
		app.Run()
	}()

	time.Sleep(5 * time.Millisecond)

	// Launch multiple concurrent requests with early cancellation
	const numRequests = 10

	var wg sync.WaitGroup

	var canceledCount atomic.Int64

	for i := 0; i < numRequests; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			ctx, cancel := context.WithCancel(t.Context())

			// Cancel after short delay
			go func() {
				time.Sleep(5 * time.Millisecond)
				cancel()
			}()

			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprint("http://localhost:", ports.HTTPPort, "/concurrent"), http.NoBody)
			client := &http.Client{}

			resp, err := client.Do(req)
			if err != nil {
				if strings.Contains(err.Error(), "canceled") {
					canceledCount.Add(1)
				}

				return
			}

			if resp != nil {
				resp.Body.Close()
			}
		}()
	}

	wg.Wait()
	time.Sleep(50 * time.Millisecond) // Let remaining requests complete

	// Verify some requests were canceled
	canceled := canceledCount.Load()
	started := requestCount.Load()
	completed := completedCount.Load()

	t.Logf("Started: %d, Completed: %d, Canceled: %d", started, completed, canceled)
	assert.Positive(t, canceled, "Some requests should have been canceled")
	assert.LessOrEqual(t, completed, started, "Completed should not exceed started")
}

func TestIntegration_ServerTimeout(t *testing.T) {
	ports := testutil.NewServerConfigs(t)

	t.Setenv("METRICS_PORT", strconv.Itoa(ports.MetricsPort))
	t.Setenv("HTTP_PORT", strconv.Itoa(ports.HTTPPort))

	// Set GoFr's built-in request timeout to 1 second
	t.Setenv("REQUEST_TIMEOUT", "1")

	app := New()

	// Handler that takes longer than server timeout
	app.GET("/timeout-test", func(*Context) (any, error) {
		// Sleep longer than REQUEST_TIMEOUT (1 second)
		time.Sleep(2 * time.Second)
		return map[string]string{"message": "should timeout"}, nil
	})

	go func() {
		app.Run()
	}()

	// Wait for server to be ready
	testURL := fmt.Sprintf("http://localhost:%d/timeout-test", ports.HTTPPort)
	client := &http.Client{Timeout: 10 * time.Second} // Client timeout longer than server

	ready := false

	for i := 0; i < 50; i++ {
		time.Sleep(10 * time.Millisecond)

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, testURL, http.NoBody)
		require.NoError(t, err)

		resp, err := client.Do(req)
		if err == nil {
			ready = true

			resp.Body.Close()

			break
		}
	}

	require.True(t, ready, "Server should be ready")

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, testURL, http.NoBody)
	require.NoError(t, err)

	resp, err := client.Do(req)

	require.NoError(t, err, "HTTP request should complete")

	defer resp.Body.Close()

	// GoFr should return 408 Request Timeout
	assert.Equal(t, http.StatusRequestTimeout, resp.StatusCode,
		"Server should return 408 for request timeout")

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	var errorResponse map[string]any

	err = json.Unmarshal(body, &errorResponse)
	require.NoError(t, err)

	errorObj := errorResponse["error"].(map[string]any)
	assert.Equal(t, "request timed out", errorObj["message"])
}

// TestLogErrorStillCarriesTraceID is the feature guard for resolving the trace
// ID lazily: an erroring handler must still log it. The value is now formatted
// inside logError rather than on every request, so this pins that the error path
// did not lose it.
func TestLogErrorStillCarriesTraceID(t *testing.T) {
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{0x1, 0x2, 0x3, 0x4, 0x5, 0x6, 0x7, 0x8, 0x9, 0xa, 0xb, 0xc, 0xd, 0xe, 0xf, 0x10},
		SpanID:     trace.SpanID{0x1, 0x2, 0x3, 0x4, 0x5, 0x6, 0x7, 0x8},
		TraceFlags: trace.FlagsSampled,
	})

	logs := testutil.StderrOutputForFunc(func() {
		c := container.NewContainer(config.NewMockConfig(map[string]string{"LOG_LEVEL": "ERROR"}))
		h := handler{
			function:  func(*Context) (any, error) { return nil, errTraceIDGuard },
			container: c,
		}

		// Chain from t.Context(), not context.Background(): the chained WithContext replaces the
		// one NewRequestWithContext installed, so backgrounding it here would silently drop the
		// test's cancellation and make the NewRequestWithContext call pointless.
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody).
			WithContext(trace.ContextWithSpanContext(t.Context(), sc))

		h.ServeHTTP(httptest.NewRecorder(), req)
	})

	assert.Contains(t, logs, "0102030405060708090a0b0c0d0e0f10",
		"the error log must still carry the trace ID")
}

var errTraceIDGuard = errors.New("trace id guard")

// buildRealPathRouter mirrors what a GoFr application actually serves: the handler is wrapped in
// gofr's own handler{}, so newHTTPContext builds the Context/Request/Responder and the result goes
// back through responder.Respond as a JSON envelope.
//
// The existing BenchmarkRequest_FullChain family registers raw http.HandlerFunc values straight on
// the router, so none of that code runs there — it measures the middleware chain only.
//
// The chain itself comes from useGoFrMiddleware rather than being rebuilt here, so there is one
// definition to keep in sync with newHTTPServer.
func buildRealPathRouter(c *container.Container) http.Handler {
	r := gofrHTTP.NewRouter()

	useGoFrMiddleware(r, c)

	r.Add(http.MethodGet, "/real/{id}", handler{
		function:  func(ctx *Context) (any, error) { return map[string]string{"id": ctx.PathParam("id")}, nil },
		container: c,
	})

	return r
}

// BenchmarkRequest_RealHandlerPath measures the per-request allocations of the wrapped-handler path.
//
// Note what it does NOT exercise: the handler always returns a nil error, and the mock config
// installs no real TracerProvider, so the span context is invalid. After this PR TraceID().String()
// runs only inside logError, on the error path — so no trace ID is formatted here. The alloc delta
// this reports is the Context/Request/Responder bundling alone, which is what the PR claims.
func BenchmarkRequest_RealHandlerPath(b *testing.B) {
	c := container.NewContainer(config.NewMockConfig(map[string]string{"LOG_LEVEL": "ERROR"}))
	h := buildRealPathRouter(c)
	req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/real/42", http.NoBody)
	w := &benchDiscardResponseWriter{}

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		w.reset()
		h.ServeHTTP(w, req)
	}
}

// Characterization suite for handler.ServeHTTP.
//
// Pins the handler-execution contract with exact status codes and exact body
// bytes for both execution paths (serveInline and serveWithGoroutine), for
// timeout, cancellation, panic recovery and the WebSocket bypass. The two paths
// are asserted against the SAME expectations wherever they should agree, so a
// refactor cannot let them drift.
// ---------------------------------------------------------------------------

// charHandler builds a handler with a silent logger.
func charHandler(fn Handler, timeout time.Duration) handler {
	return handler{
		function:       fn,
		container:      &container.Container{Logger: logging.NewLogger(logging.FATAL)},
		requestTimeout: timeout,
	}
}

// charServe runs h against a fresh recorder for the given method.
func charServe(t *testing.T, h handler, method string) *httptest.ResponseRecorder {
	t.Helper()

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, "/", http.NoBody))

	return w
}

// TestHandler_Char_BothPathsAgree pins that serveInline (requestTimeout == 0)
// and serveWithGoroutine (requestTimeout > 0) produce byte-identical responses
// for every ordinary handler outcome. The timeout is generous so the deadline
// branch never fires.
func TestHandler_Char_BothPathsAgree(t *testing.T) {
	cases := []struct {
		name       string
		method     string
		fn         Handler
		wantStatus int
		wantBody   string
	}{
		{
			"nil-nil", http.MethodGet,
			func(*Context) (any, error) { return nil, nil },
			http.StatusOK, "{}\n",
		},
		{
			"data", http.MethodGet,
			func(*Context) (any, error) { return map[string]string{"m": "hi"}, nil },
			http.StatusOK, "{\"data\":{\"m\":\"hi\"}}\n",
		},
		{
			"post-created", http.MethodPost,
			func(*Context) (any, error) { return "Created", nil },
			http.StatusCreated, "{\"data\":\"Created\"}\n",
		},
		{
			"delete-no-content", http.MethodDelete,
			func(*Context) (any, error) { return nil, nil },
			http.StatusNoContent, "{}\n",
		},
		{
			"plain-error", http.MethodGet,
			func(*Context) (any, error) { return nil, errTest },
			http.StatusInternalServerError, "{\"error\":{\"message\":\"some error\"}}\n",
		},
		{
			"status-coded-error", http.MethodGet,
			func(*Context) (any, error) { return nil, gofrHTTP.ErrorEntityNotFound{Name: "id", Value: "3"} },
			http.StatusNotFound, "{\"error\":{\"message\":\"No entity found with id: 3\"}}\n",
		},
		{
			"data-and-error-partial", http.MethodGet,
			func(*Context) (any, error) { return map[string]string{"p": "ok"}, errTest },
			http.StatusPartialContent, "{\"error\":{\"message\":\"some error\"},\"data\":{\"p\":\"ok\"}}\n",
		},
		{
			"invalid-route", http.MethodGet,
			catchAllHandler,
			http.StatusNotFound, "{\"error\":{\"message\":\"route not registered\"}}\n",
		},
		{
			"liveness", http.MethodGet,
			liveHandler,
			http.StatusOK, "{\"data\":{\"status\":\"UP\"}}\n",
		},
	}

	paths := []struct {
		name    string
		timeout time.Duration
	}{
		{"inline", 0},
		{"goroutine", time.Minute},
	}

	for _, p := range paths {
		for _, tc := range cases {
			t.Run(p.name+"/"+tc.name, func(t *testing.T) {
				w := charServe(t, charHandler(tc.fn, p.timeout), tc.method)

				assert.Equal(t, tc.wantStatus, w.Code, "status code")
				assert.Equal(t, "application/json", w.Header().Get("Content-Type"), "Content-Type")
				assert.Equal(t, tc.wantBody, w.Body.String(), "body bytes")
			})
		}
	}
}

// TestHandler_Char_PanicRecovery pins panic recovery on BOTH paths: the client
// gets a 500 with the generic "Internal Server Error" envelope, and neither the
// panic value nor any stack frame leaks onto the wire.
func TestHandler_Char_PanicRecovery(t *testing.T) {
	const secret = "SUPER-SECRET-PANIC-VALUE"

	errSecretPanic := errors.New(secret) //nolint:err113 // panic payload under test.

	panics := []struct {
		name string
		fn   Handler
	}{
		{"string-panic", func(*Context) (any, error) { panic(secret) }},
		{"error-panic", func(*Context) (any, error) { panic(errSecretPanic) }},
		{"runtime-panic", func(*Context) (any, error) {
			s := []int{1}
			idx := len(s) + 1

			return s[idx], nil // index out of range
		}},
	}

	timeouts := []struct {
		name    string
		timeout time.Duration
	}{
		{"inline", 0},
		{"goroutine", time.Minute},
	}

	for _, to := range timeouts {
		for _, p := range panics {
			t.Run(to.name+"/"+p.name, func(t *testing.T) {
				w := charServe(t, charHandler(p.fn, to.timeout), http.MethodGet)

				assert.Equal(t, http.StatusInternalServerError, w.Code)
				assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
				//nolint:testifylint // exact bytes are the contract.
				assert.Equal(t, "{\"error\":{\"message\":\"Internal Server Error\"}}\n", w.Body.String())

				// Nothing about the panic reaches the client.
				assert.NotContains(t, w.Body.String(), secret)
				assert.NotContains(t, w.Body.String(), "goroutine")
				assert.NotContains(t, w.Body.String(), "handler_test.go")
			})
		}
	}
}

// panicRecorder records what logPanic writes through Error. The handler goroutine may log after
// ServeHTTP has returned, so reads go through a mutex and callers wait on logged.
type panicRecorder struct {
	logging.Logger

	mu     sync.Mutex
	lines  []string
	logged chan struct{}
}

func newPanicRecorder() *panicRecorder {
	return &panicRecorder{Logger: logging.NewMockLogger(logging.FATAL), logged: make(chan struct{}, 8)}
}

func (r *panicRecorder) Error(args ...any) {
	r.mu.Lock()
	r.lines = append(r.lines, fmt.Sprintf("%+v", args))
	r.mu.Unlock()

	r.logged <- struct{}{}
}

func (r *panicRecorder) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return strings.Join(r.lines, "\n")
}

// serveCatchingPanic runs h and returns what ServeHTTP re-panicked with on the calling goroutine,
// the way net/http would see it, along with the response recorder and the panic logger.
func serveCatchingPanic(t *testing.T, fn Handler, timeout time.Duration) (recovered any, w *httptest.ResponseRecorder, rec *panicRecorder) {
	t.Helper()

	h := charHandler(fn, timeout)
	rec = newPanicRecorder()
	h.container.Logger = rec
	w = httptest.NewRecorder()

	func() {
		defer func() { recovered = recover() }()

		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody))
	}()

	return recovered, w, rec
}

// A handler panicking with http.ErrAbortHandler asks net/http to abort the response: no 500 envelope
// and no panic log. The abort must reach net/http, so ServeHTTP re-panics it on its own goroutine.
func TestHandler_ErrAbortHandler_Inline(t *testing.T) {
	recovered, w, rec := serveCatchingPanic(t, func(*Context) (any, error) { panic(http.ErrAbortHandler) }, 0)

	assert.Equal(t, http.ErrAbortHandler, recovered)
	assert.Empty(t, w.Body.String(), "no error envelope is written")
	assert.Empty(t, rec.String(), "an abort is not logged as a panic")
}

// On the goroutine path the abort branch returns before logPanic is reached, so no log can be
// awaited; the re-panic and the empty body are the observable contract.
func TestHandler_ErrAbortHandler_WithRequestTimeout(t *testing.T) {
	recovered, w, _ := serveCatchingPanic(t, func(*Context) (any, error) { panic(http.ErrAbortHandler) }, time.Minute)

	assert.Equal(t, http.ErrAbortHandler, recovered, "the re-panic must arrive on the ServeHTTP goroutine")
	assert.Empty(t, w.Body.String(), "no error envelope is written")
}

func TestHandler_OrdinaryPanicStill500(t *testing.T) {
	for _, timeout := range []time.Duration{0, time.Minute} {
		recovered, w, rec := serveCatchingPanic(t, func(*Context) (any, error) { panic("boom") }, timeout)

		// logPanic runs after the goroutine path has already released ServeHTTP.
		select {
		case <-rec.logged:
		case <-time.After(5 * time.Second):
			t.Fatalf("timeout %v: the panic was never logged", timeout)
		}

		assert.Nil(t, recovered, "timeout %v: an ordinary panic is recovered", timeout)
		assert.Equal(t, http.StatusInternalServerError, w.Code, "timeout %v", timeout)
		assert.Contains(t, rec.String(), "boom", "timeout %v", timeout)
	}
}

// TestHandler_Char_PanicAfterPartialResult pins that a handler which panics
// AFTER computing a value still yields the bare 500 envelope — the partial
// result is discarded, not returned as 206.
func TestHandler_Char_PanicAfterPartialResult(t *testing.T) {
	for _, timeout := range []time.Duration{0, time.Minute} {
		w := charServe(t, charHandler(func(*Context) (any, error) {
			defer panic("late")

			return map[string]string{"leaked": "value"}, nil
		}, timeout), http.MethodGet)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
		//nolint:testifylint // exact bytes are the contract.
		assert.Equal(t, "{\"error\":{\"message\":\"Internal Server Error\"}}\n", w.Body.String())
	}
}

// TestHandler_Char_ServerTimeout pins the server-side request timeout: the
// deadline branch of serveWithGoroutine fires while the handler is still
// running and the client gets exactly 408 with the timeout envelope. Any result
// the handler eventually produces is dropped.
func TestHandler_Char_ServerTimeout(t *testing.T) {
	release := make(chan struct{})
	defer close(release)

	h := charHandler(func(*Context) (any, error) {
		<-release

		return "too late", nil
	}, 10*time.Millisecond)

	w := charServe(t, h, http.MethodGet)

	assert.Equal(t, http.StatusRequestTimeout, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	//nolint:testifylint // exact bytes are the contract.
	assert.Equal(t, "{\"error\":{\"message\":\"request timed out\"}}\n", w.Body.String())
}

// TestHandler_Char_InlineDeadlineExceeded pins the inline path's post-hoc
// deadline check: the handler runs to completion (Go cannot kill a goroutine),
// but because the inherited context expired the result is dropped and the
// client sees 408 rather than the handler's value.
func TestHandler_Char_InlineDeadlineExceeded(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()

	var ran bool

	h := charHandler(func(*Context) (any, error) {
		ran = true

		time.Sleep(20 * time.Millisecond)

		return "computed anyway", nil
	}, 0)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/", http.NoBody))

	assert.True(t, ran, "the handler still runs to completion on the inline path")
	assert.Equal(t, http.StatusRequestTimeout, w.Code)
	//nolint:testifylint // exact bytes are the contract.
	assert.Equal(t, "{\"error\":{\"message\":\"request timed out\"}}\n", w.Body.String())
}

// TestHandler_Char_ClientCanceled pins client cancellation on both paths: the
// non-standard 499 with the "client closed request" envelope.
//
// The goroutine path needs the handler to stay in flight for the assertion to
// mean anything. serveWithGoroutine selects over c.Context.Done() and the
// handler's done channel, and a handler that returns immediately makes BOTH
// ready on an already-canceled context — Go then picks uniformly at random, so
// asserting 499 would be a coin flip that fails on loaded CI about half the
// time. Blocking the handler until the test releases it leaves Done() as the
// only ready case, which is the path this test is about.
func TestHandler_Char_ClientCanceled(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
	}{
		{"inline", 0},
		{"goroutine", time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()

			// Buffered and closed on cleanup, so the handler goroutine on the
			// goroutine path always drains rather than leaking into later tests.
			release := make(chan struct{})

			t.Cleanup(func() { close(release) })

			h := charHandler(func(*Context) (any, error) {
				// The inline path runs this on the calling goroutine, where the
				// context is already canceled and nothing would release it.
				if tc.timeout > 0 {
					<-release
				}

				return "ignored", nil
			}, tc.timeout)

			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/", http.NoBody))

			assert.Equal(t, gofrHTTP.StatusClientClosedRequest, w.Code)
			assert.Equal(t, 499, w.Code)
			//nolint:testifylint // exact bytes are the contract.
			assert.Equal(t, "{\"error\":{\"message\":\"client closed request\"}}\n", w.Body.String())
		})
	}
}

// TestHandler_Char_PanicBeatsCancellation pins the precedence on the inline
// path: a handler that panics on an already-canceled context reports the panic
// (500), because the cancellation remap is skipped when panicked is set.
func TestHandler_Char_PanicBeatsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	h := charHandler(func(*Context) (any, error) { panic("boom") }, 0)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/", http.NoBody))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	//nolint:testifylint // exact bytes are the contract.
	assert.Equal(t, "{\"error\":{\"message\":\"Internal Server Error\"}}\n", w.Body.String())
}

// TestHandler_Char_ContextDeadlinePropagation pins which context the user
// handler actually receives on each path.
func TestHandler_Char_ContextDeadlinePropagation(t *testing.T) {
	t.Run("no-timeout-has-no-deadline", func(t *testing.T) {
		var hasDeadline bool

		charServe(t, charHandler(func(c *Context) (any, error) {
			_, hasDeadline = c.Deadline()

			return nil, nil
		}, 0), http.MethodGet)

		assert.False(t, hasDeadline)
	})

	t.Run("timeout-sets-deadline", func(t *testing.T) {
		var (
			hasDeadline bool
			remaining   time.Duration
		)

		charServe(t, charHandler(func(c *Context) (any, error) {
			var dl time.Time

			dl, hasDeadline = c.Deadline()
			remaining = time.Until(dl)

			return nil, nil
		}, time.Minute), http.MethodGet)

		assert.True(t, hasDeadline)
		// Normalized: only the ballpark is asserted, never the wall clock.
		assert.Positive(t, remaining)
		assert.LessOrEqual(t, remaining, time.Minute)
	})
}

// TestHandler_Char_WebSocketBypassesTimeout pins that a WebSocket upgrade
// request ignores requestTimeout entirely: the handler's context carries no
// deadline and a handler slower than the configured timeout still returns its
// own result rather than a 408.
func TestHandler_Char_WebSocketBypassesTimeout(t *testing.T) {
	var hasDeadline bool

	h := charHandler(func(c *Context) (any, error) {
		_, hasDeadline = c.Deadline()

		time.Sleep(30 * time.Millisecond)

		return "ws-ok", nil
	}, 5*time.Millisecond)

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ws", http.NoBody)
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")

	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	assert.False(t, hasDeadline, "a WebSocket request must not inherit the request timeout")
	assert.Equal(t, http.StatusOK, w.Code)
	//nolint:testifylint // exact bytes are the contract.
	assert.Equal(t, "{\"data\":\"ws-ok\"}\n", w.Body.String())
}

// TestHandler_Char_WebSocketStillWritesJSONEnvelope pins a sharp edge: despite
// the "do not respond with HTTP headers since this is a WebSocket request"
// comment in handleWebSocketUpgrade, the normal JSON envelope IS still written
// for an upgrade request whose handler returns without hijacking the
// connection. handleWebSocketUpgrade is a no-op in both of its branches.
func TestHandler_Char_WebSocketStillWritesJSONEnvelope(t *testing.T) {
	h := charHandler(func(*Context) (any, error) { return "ws", nil }, 0)

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ws", http.NoBody)
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")

	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	//nolint:testifylint // exact bytes are the contract.
	assert.Equal(t, "{\"data\":\"ws\"}\n", w.Body.String())
}

// TestHandler_Char_ResponseCustomHeaders pins that ServeHTTP applies
// response.Response.Headers to the writer (Respond itself never does) and that
// the headers do not appear in the JSON body.
func TestHandler_Char_ResponseCustomHeaders(t *testing.T) {
	for _, timeout := range []time.Duration{0, time.Minute} {
		w := charServe(t, charHandler(func(*Context) (any, error) {
			return response.Response{
				Data:     map[string]string{"m": "hi"},
				Metadata: map[string]any{"page": 1},
				Headers:  map[string]string{"X-One": "1", "x-two": "2"},
			}, nil
		}, timeout), http.MethodGet)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "1", w.Header().Get("X-One"))
		// Header keys are canonicalized by net/http.
		assert.Equal(t, "2", w.Header().Get("X-Two"))
		assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
		//nolint:testifylint // exact bytes are the contract.
		assert.Equal(t, "{\"metadata\":{\"page\":1},\"data\":{\"m\":\"hi\"}}\n", w.Body.String())
	}
}

// TestHandler_Char_ResponseCustomHeadersCanOverrideContentType pins that a
// handler-supplied Content-Type wins, because ServeHTTP sets the custom headers
// before Respond decides whether to default it.
func TestHandler_Char_ResponseCustomHeadersCanOverrideContentType(t *testing.T) {
	w := charServe(t, charHandler(func(*Context) (any, error) {
		return response.Response{
			Data:    "x",
			Headers: map[string]string{"Content-Type": "application/vnd.custom+json"},
		}, nil
	}, 0), http.MethodGet)

	assert.Equal(t, "application/vnd.custom+json", w.Header().Get("Content-Type"))
	//nolint:testifylint // exact bytes are the contract.
	assert.Equal(t, "{\"data\":\"x\"}\n", w.Body.String())
}

// TestHandler_Char_ResponsePointerHeadersApplied pins the fix: returning a
// POINTER to response.Response now applies the custom headers and takes the
// Response envelope path, exactly like the value form. Previously the type
// assertion in ServeHTTP was by value, so the headers were silently dropped and
// the struct was serialized as ordinary data. WIRE-FORMAT CHANGE.
func TestHandler_Char_ResponsePointerHeadersApplied(t *testing.T) {
	w := charServe(t, charHandler(func(*Context) (any, error) {
		return &response.Response{Data: "x", Headers: map[string]string{"X-One": "1"}}, nil
	}, 0), http.MethodGet)

	assert.Equal(t, "1", w.Header().Get("X-One"), "custom headers apply to a *Response too")
	// The BODY is still double-enveloped, because the pointer is not
	// dereferenced: only SetCustomHeaders is reached through the pointer.
	//nolint:testifylint // exact bytes are the contract.
	assert.Equal(t, "{\"data\":{\"data\":\"x\"}}\n", w.Body.String())
}

// TestHandler_Char_SpecialResponseTypes pins that the special response types
// survive the handler path unchanged.
func TestHandler_Char_SpecialResponseTypes(t *testing.T) {
	t.Run("file", func(t *testing.T) {
		w := charServe(t, charHandler(func(*Context) (any, error) {
			return response.File{Content: []byte("abc"), ContentType: "text/csv"}, nil
		}, 0), http.MethodGet)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "text/csv", w.Header().Get("Content-Type"))
		assert.Equal(t, "abc", w.Body.String())
	})

	t.Run("redirect-get", func(t *testing.T) {
		w := charServe(t, charHandler(func(*Context) (any, error) {
			return response.Redirect{URL: "/elsewhere"}, nil
		}, 0), http.MethodGet)

		assert.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/elsewhere", w.Header().Get("Location"))
		assert.Empty(t, w.Body.String())
	})

	t.Run("redirect-post", func(t *testing.T) {
		w := charServe(t, charHandler(func(*Context) (any, error) {
			return response.Redirect{URL: "/elsewhere"}, nil
		}, time.Minute), http.MethodPost)

		assert.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "/elsewhere", w.Header().Get("Location"))
	})

	t.Run("raw", func(t *testing.T) {
		w := charServe(t, charHandler(func(*Context) (any, error) {
			return response.Raw{Data: map[string]string{"k": "v"}}, nil
		}, 0), http.MethodGet)

		//nolint:testifylint // exact bytes are the contract.
		assert.Equal(t, "{\"k\":\"v\"}\n", w.Body.String())
	})
}

// TestHandler_Char_ErrorLogging pins WHICH log level each error class is
// emitted at by logError — the level is part of the operational contract even
// though it never reaches the client.
func TestHandler_Char_ErrorLogging(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		wantLevel string
		// ERROR (and above) is written to stderr; everything else to stdout.
		onStderr bool
	}{
		{"plain-error-is-ERROR", errTest, "ERROR", true},
		{"entity-not-found-is-INFO", gofrHTTP.ErrorEntityNotFound{}, "INFO", false},
		{"already-exists-is-WARN", gofrHTTP.ErrorEntityAlreadyExist{}, "WARN", false},
		{"invalid-route-is-INFO", gofrHTTP.ErrorInvalidRoute{}, "INFO", false},
		{"method-not-allowed-is-INFO", gofrHTTP.ErrorMethodNotAllowed{}, "INFO", false},
		{"panic-recovery-is-ERROR", gofrHTTP.ErrorPanicRecovery{}, "ERROR", true},
		{"too-many-requests-is-WARN", gofrHTTP.ErrorTooManyRequests{}, "WARN", false},
		{"client-closed-is-DEBUG", gofrHTTP.ErrorClientClosedRequest{}, "DEBUG", false},
		{"request-timeout-is-INFO", gofrHTTP.ErrorRequestTimeout{}, "INFO", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			serve := func() {
				h := handler{
					function:  func(*Context) (any, error) { return nil, tc.err },
					container: &container.Container{Logger: logging.NewLogger(logging.DEBUG)},
				}

				h.ServeHTTP(httptest.NewRecorder(),
					httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody))
			}

			logs := testutil.StdoutOutputForFunc(serve)
			if tc.onStderr {
				logs = testutil.StderrOutputForFunc(serve)
			}

			assert.Contains(t, logs, tc.wantLevel)
			assert.Contains(t, logs, tc.err.Error())
		})
	}
}

// TestHandler_Char_NoErrorNoLog pins that a successful handler logs nothing
// from logError.
func TestHandler_Char_NoErrorNoLog(t *testing.T) {
	logs := testutil.StdoutOutputForFunc(func() {
		h := handler{
			function:  func(*Context) (any, error) { return "ok", nil },
			container: &container.Container{Logger: logging.NewLogger(logging.DEBUG)},
		}

		h.ServeHTTP(httptest.NewRecorder(),
			httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody))
	})

	assert.Empty(t, logs)
}

// TestErrorLogEntry_Char_PrettyPrint pins the exact bytes of the pretty-printed
// error log line, ANSI color escapes included.
func TestErrorLogEntry_Char_PrettyPrint(t *testing.T) {
	var buf strings.Builder

	(&ErrorLogEntry{TraceID: "abc123", Error: "went wrong"}).PrettyPrint(&buf)

	assert.Equal(t, "\u001B[38;5;8mabc123 \u001B[38;5;202mwent wrong \n", buf.String())
}

// largeUpload returns a multipart request whose file part is bigger than the 32 MB that binding keeps in memory,
// so binding it spools the part to a temporary file.
func largeUpload(t *testing.T) *http.Request {
	t.Helper()

	var body bytes.Buffer

	mw := multipart.NewWriter(&body)

	part, err := mw.CreateFormFile("doc", "big.bin")
	require.NoError(t, err)

	_, err = part.Write(make([]byte, 33<<20))
	require.NoError(t, err)
	require.NoError(t, mw.Close())

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())

	return r
}

// tempFiles returns the multipart temporary files left in dir.
func tempFiles(t *testing.T, dir string) []string {
	t.Helper()

	files, err := filepath.Glob(filepath.Join(dir, "multipart-*"))
	require.NoError(t, err)

	return files
}

// An upload bound past the in-memory limit is spooled to a temporary file, which must be removed once the handler
// returns, whichever way it returns, but not while a handler that outlived the request timeout can still read it.
func TestHandler_ServeHTTP_RemovesMultipartTempFiles(t *testing.T) {
	type upload struct {
		Doc *multipart.FileHeader `file:"doc"`
	}

	bind := func(c *Context) (*upload, error) {
		var u upload

		return &u, c.Bind(&u)
	}

	tests := []struct {
		desc    string
		timeout time.Duration
		handler func(c *Context) (any, error)
		expCode int
	}{
		{desc: "inline handler", expCode: http.StatusCreated, handler: func(c *Context) (any, error) {
			u, err := bind(c)

			return u.Doc.Size, err
		}},
		{desc: "inline handler that panics", expCode: http.StatusInternalServerError,
			handler: func(c *Context) (any, error) {
				_, _ = bind(c)

				panic("handler failed after binding")
			}},
		{desc: "handler with a request timeout", timeout: time.Minute, expCode: http.StatusCreated,
			handler: func(c *Context) (any, error) {
				u, err := bind(c)

				return u.Doc.Size, err
			}},
		{desc: "handler with a request timeout that panics", timeout: time.Minute, expCode: http.StatusInternalServerError,
			handler: func(c *Context) (any, error) {
				_, _ = bind(c)

				panic("handler failed after binding")
			}},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("TMPDIR", dir)

			w := httptest.NewRecorder()
			h := handler{
				function:       tc.handler,
				container:      &container.Container{Logger: logging.NewLogger(logging.FATAL)},
				requestTimeout: tc.timeout,
			}

			h.ServeHTTP(w, largeUpload(t))

			assert.Equal(t, tc.expCode, w.Code)
			// With a timeout the handler runs in its own goroutine, which removes the files after replying.
			assert.Eventually(t, func() bool { return len(tempFiles(t, dir)) == 0 }, 5*time.Second, 10*time.Millisecond)
		})
	}
}

// A handler that outlives REQUEST_TIMEOUT keeps its upload until it returns: the 408 is sent first, and the
// handler can still open the file it bound.
func TestHandler_ServeHTTP_KeepsMultipartTempFilesUntilATimedOutHandlerReturns(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)

	bound, release, opened := make(chan struct{}), make(chan struct{}), make(chan error, 1)

	h := handler{
		container:      &container.Container{Logger: logging.NewLogger(logging.FATAL)},
		requestTimeout: 50 * time.Millisecond,
		function: func(c *Context) (any, error) {
			var u struct {
				Doc *multipart.FileHeader `file:"doc"`
			}

			err := c.Bind(&u)

			close(bound)

			<-release

			f, openErr := u.Doc.Open()
			if openErr == nil {
				openErr = f.Close()
			}

			opened <- openErr

			return nil, err
		},
	}

	w := httptest.NewRecorder()
	h.ServeHTTP(w, largeUpload(t))
	<-bound

	assert.Equal(t, http.StatusRequestTimeout, w.Code)
	assert.Len(t, tempFiles(t, dir), 1, "the file must stay while the handler can still read it")

	close(release)
	require.NoError(t, <-opened)
	assert.Eventually(t, func() bool { return len(tempFiles(t, dir)) == 0 }, 5*time.Second, 10*time.Millisecond)
}

var errDriverDetail = errors.New("dial tcp 10.0.3.7:5432: connect: connection refused")

// hideErrors turns HIDE_INTERNAL_ERRORS on or off for one test and restores the previous value.
// The switch is process-wide, so tests that use it must not run in parallel.
func hideErrors(t *testing.T, on bool) {
	t.Helper()

	prev := errhide.Enabled()

	errhide.Enable(on)
	t.Cleanup(func() { errhide.Enable(prev) })
}

// marshaledServerError is an app error that declares 500 and adds custom fields to the response.
type marshaledServerError struct{}

func (marshaledServerError) Error() string   { return "payment provider is down, retry later" }
func (marshaledServerError) StatusCode() int { return http.StatusInternalServerError }

func (marshaledServerError) Response() map[string]any {
	return map[string]any{"code": "DB_UNAVAILABLE", "message": "ignored"}
}

// zeroStatusError is an app error whose StatusCode is 0, which the responder sends as a 500.
type zeroStatusError struct{}

func (zeroStatusError) Error() string   { return "secret: vault token rejected" }
func (zeroStatusError) StatusCode() int { return 0 }

func TestHandler_HideInternalErrors(t *testing.T) {
	testCases := []struct {
		desc       string
		hide       bool
		data       any
		err        error
		statusCode int
		body       string
	}{
		{"switch off keeps the original message", false, nil, errDriverDetail,
			http.StatusInternalServerError, `{"error":{"message":"dial tcp 10.0.3.7:5432: connect: connection refused"}}`},
		{"unclassified error is hidden", true, nil, errDriverDetail,
			http.StatusInternalServerError, `{"error":{"message":"Internal Server Error"}}`},
		{"datasource.ErrorDB is hidden", true, nil, datasource.ErrorDB{Err: errDriverDetail, Message: "query failed"},
			http.StatusInternalServerError, `{"error":{"message":"Internal Server Error"}}`},
		{"wrapped gofr error is unclassified and hidden", true, nil,
			fmt.Errorf("lookup: %w", gofrHTTP.ErrorEntityNotFound{Name: "id", Value: "7"}),
			http.StatusInternalServerError, `{"error":{"message":"Internal Server Error"}}`},
		{"4xx error keeps its message", true, nil, gofrHTTP.ErrorEntityNotFound{Name: "id", Value: "7"},
			http.StatusNotFound, `{"error":{"message":"No entity found with id: 7"}}`},
		{"503 error keeps its message", true, nil, gofrHTTP.ErrorServiceUnavailable{Dependency: "redis", ErrorMessage: "timeout"},
			http.StatusServiceUnavailable, `{"error":{"message":"Service unavailable due to error: timeout from dependency redis"}}`},
		{"unclassified error with data is 206 and hidden", true, "partial", errDriverDetail,
			http.StatusPartialContent, `{"data":"partial","error":{"message":"Internal Server Error"}}`},
		{"classified 400 with data keeps its message", true, "partial", gofrHTTP.ErrorInvalidParam{Params: []string{"id"}},
			http.StatusPartialContent, `{"data":"partial","error":{"message":"'1' invalid parameter(s): id"}}`},
		{"status 0 is sent as 500, switch off keeps the message", false, nil, zeroStatusError{},
			http.StatusInternalServerError, `{"error":{"message":"secret: vault token rejected"}}`},
		{"status 0 is sent as 500 and hidden", true, nil, zeroStatusError{},
			http.StatusInternalServerError, `{"error":{"message":"Internal Server Error"}}`},
		{"status 0 with data is 206 and hidden", true, "partial", zeroStatusError{},
			http.StatusPartialContent, `{"data":"partial","error":{"message":"Internal Server Error"}}`},
		{"custom 500 keeps its message and custom fields", true, nil, marshaledServerError{},
			http.StatusInternalServerError, `{"error":{"message":"payment provider is down, retry later","code":"DB_UNAVAILABLE"}}`},
		{"pointer to datasource.ErrorDB is hidden", true, nil, &datasource.ErrorDB{Err: errDriverDetail},
			http.StatusInternalServerError, `{"error":{"message":"Internal Server Error"}}`},
	}

	hideErrors(t, false)

	for i, tc := range testCases {
		w := httptest.NewRecorder()

		errhide.Enable(tc.hide)

		logs := testutil.StderrOutputForFunc(func() {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)

			handler{
				function:  func(*Context) (any, error) { return tc.data, tc.err },
				container: container.NewContainer(config.NewMockConfig(map[string]string{"LOG_LEVEL": "DEBUG"})),
			}.ServeHTTP(w, r)
		})

		assert.Equal(t, tc.statusCode, w.Code, "TEST[%d], Failed.\n%s", i, tc.desc)
		assert.JSONEq(t, tc.body, w.Body.String(), "TEST[%d], Failed.\n%s", i, tc.desc)

		if tc.hide && !strings.Contains(tc.body, tc.err.Error()) {
			assert.NotContains(t, w.Body.String(), tc.err.Error(), "TEST[%d], Failed.\n%s", i, tc.desc)
			assert.Contains(t, logs, tc.err.Error(), "TEST[%d], the server log must keep the original error.\n%s", i, tc.desc)
		}
	}
}

func TestApp_HideInternalErrorsConfig(t *testing.T) {
	testCases := []struct {
		desc    string
		value   string
		message string
		warned  bool
	}{
		{"unset keeps the original message", "", errDriverDetail.Error(), false},
		{"false keeps the original message", "false", errDriverDetail.Error(), false},
		{"true hides the message", "true", "Internal Server Error", false},
		{"invalid value warns and keeps the original message", "yes", errDriverDetail.Error(), true},
	}

	hideErrors(t, false)

	for i, tc := range testCases {
		testutil.NewServerConfigs(t)
		t.Setenv("HIDE_INTERNAL_ERRORS", tc.value)
		errhide.Enable(false) // New only turns the switch on, so start each case from off

		w := httptest.NewRecorder()

		logs := testutil.StdoutOutputForFunc(func() {
			app := New()
			app.GET("/fail", func(*Context) (any, error) { return nil, errDriverDetail })

			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/fail", http.NoBody)
			app.httpServer.router.ServeHTTP(w, r)
		})

		assert.Equal(t, http.StatusInternalServerError, w.Code, "TEST[%d], Failed.\n%s", i, tc.desc)
		assert.JSONEq(t, `{"error":{"message":"`+tc.message+`"}}`, w.Body.String(), "TEST[%d], Failed.\n%s", i, tc.desc)
		assert.Equal(t, tc.warned, strings.Contains(logs, "invalid value of config HIDE_INTERNAL_ERRORS"),
			"TEST[%d], Failed.\n%s", i, tc.desc)
	}
}
