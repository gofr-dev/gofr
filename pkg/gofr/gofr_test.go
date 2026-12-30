package gofr

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/container"
	gofrHTTP "gofr.dev/pkg/gofr/http"
	"gofr.dev/pkg/gofr/http/response"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/migration"
	"gofr.dev/pkg/gofr/testutil"
)

const helloWorld = "Hello World!"

func TestMain(m *testing.M) {
	os.Setenv("GOFR_TELEMETRY", "false")
	m.Run()
}

func TestNewCMD(t *testing.T) {
	originalArgs := os.Args
	os.Args = []string{""}

	t.Cleanup(func() { os.Args = originalArgs })

	a := NewCMD()

	var exits []int

	a.exit = func(code int) { exits = append(exits, code) }

	// Without args we should get error on stderr and a failed exit status.
	outputWithoutArgs := testutil.StderrOutputForFunc(a.Run)

	assert.Contains(t, outputWithoutArgs, "is not a valid command", "TEST Failed.\n%s", "Stderr output mismatch")
	assert.Equal(t, []int{1}, exits, "a missing command must exit with status 1")
}

func TestNewCMD_FileLoggerClosedAfterRun(t *testing.T) {
	tempFile, err := os.CreateTemp(t.TempDir(), "gofr_cmd_test_log_*.log")
	require.NoError(t, err)

	tempFile.Close() // Close it since NewFileLogger will open it.
	t.Setenv("CMD_LOGS_FILE", tempFile.Name())

	originalArgs := os.Args
	os.Args = []string{"", "test-log"}

	t.Cleanup(func() { os.Args = originalArgs })

	a := NewCMD()

	a.SubCommand("test-log", func(c *Context) (any, error) {
		c.Logger.Info("test log message in cmd")
		return "handler called", nil
	})

	a.Run()

	logBytes, err := os.ReadFile(tempFile.Name())
	require.NoError(t, err)

	assert.Contains(t, string(logBytes), "test log message in cmd")

	// Verify the logger is closed by checking if another Close() call returns an error.
	closer, ok := a.container.Logger.(io.Closer)
	require.True(t, ok, "logger should implement io.Closer")

	err = closer.Close()
	assert.ErrorIs(t, err, os.ErrClosed)
}

// TestNewCMD_LogsStayOffTheTerminal checks that a command that logs an error and still succeeds prints
// only its own output, whatever CMD_LOGS_FILE is.
func TestNewCMD_LogsStayOffTheTerminal(t *testing.T) {
	dir := t.TempDir()

	tests := []struct {
		desc      string
		logsFile  string
		expInFile bool
	}{
		{desc: "no log file"},
		{desc: "log file", logsFile: filepath.Join(dir, "cmd.log"), expInFile: true},
		{desc: "log file cannot be opened", logsFile: filepath.Join(dir, "missing", "cmd.log")},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			t.Setenv("CMD_LOGS_FILE", tc.logsFile)

			stdout, stderr := runLoggingCMD(t)

			assert.Equal(t, "done\n", stdout)
			assert.Empty(t, stderr)

			if !tc.expInFile {
				return
			}

			logs, err := os.ReadFile(tc.logsFile)
			require.NoError(t, err)

			for _, exp := range []string{"info line", "warn line", "error line"} {
				assert.Contains(t, string(logs), exp)
			}
		})
	}
}

// runLoggingCMD runs a CMD app whose command logs at INFO, WARN and ERROR and then succeeds.
func runLoggingCMD(t *testing.T) (stdout, stderr string) {
	t.Helper()

	originalArgs := os.Args
	os.Args = []string{"", "report"}

	t.Cleanup(func() { os.Args = originalArgs })

	stderr = testutil.StderrOutputForFunc(func() {
		stdout = testutil.StdoutOutputForFunc(func() {
			a := NewCMD()

			a.SubCommand("report", func(c *Context) (any, error) {
				c.Logger.Info("info line")
				c.Logger.Warn("warn line")
				c.Logger.Errorf("error %s", "line")

				return "done", nil
			})

			a.Run()
		})
	})

	return stdout, stderr
}

// runExitingTest runs the named test again in a subprocess, in dir and with GOFR_EXITER=1, because the
// logger exits the process. It checks that the exit code is 1 and returns what was written to stderr.
func runExitingTest(t *testing.T, name, dir string, env ...string) string {
	t.Helper()

	binary, err := os.Executable()
	require.NoError(t, err)

	var stderr strings.Builder

	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^"+name+"$")
	cmd.Dir = dir
	cmd.Stderr = &stderr

	cmd.Env = append(append(os.Environ(), "GOFR_EXITER=1"), env...)

	var exitErr *exec.ExitError

	require.ErrorAs(t, cmd.Run(), &exitErr)
	assert.Equal(t, 1, exitErr.ExitCode())

	return stderr.String()
}

func TestNewCMD_FatalIsAlsoOnStderr(t *testing.T) {
	if os.Getenv("GOFR_EXITER") == "1" {
		logger := NewCMD().Logger()
		logger.Error("error line")

		if os.Getenv("TEST_FATAL_METHOD") == "Fatalf" {
			logger.Fatalf("fatal %s", "line")
		}

		logger.Fatal("fatal line")

		return
	}

	for _, method := range []string{"Fatal", "Fatalf"} {
		for _, logsFile := range []string{"", "app.log"} {
			t.Run(fmt.Sprintf("%s with log file %q", method, logsFile), func(t *testing.T) {
				dir := t.TempDir()

				stderr := runExitingTest(t, "TestNewCMD_FatalIsAlsoOnStderr", dir,
					"TEST_FATAL_METHOD="+method, "CMD_LOGS_FILE="+logsFile)

				assert.Equal(t, "fatal line\n", stderr)

				if logsFile == "" {
					return
				}

				logs, err := os.ReadFile(filepath.Join(dir, logsFile))
				require.NoError(t, err)

				assert.Contains(t, string(logs), "error line")
				assert.Equal(t, 1, strings.Count(string(logs), "fatal line"))
			})
		}
	}
}

func TestNewCMD_BrokenEnvFileIsReported(t *testing.T) {
	if os.Getenv("GOFR_EXITER") == "1" {
		NewCMD()

		return
	}

	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "configs"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "configs", ".env"), []byte("DB_PASSWORD=\"pwsecret\n"), 0o600))

	stderr := runExitingTest(t, "TestNewCMD_BrokenEnvFileIsReported", dir)

	assert.Equal(t, "Failed to load config from file: ./configs/.env, Err: unterminated quoted value\n", stderr)
}

// TestNewCMD_ShutdownMetricsCalledAfterRun pins the CMD flush path in
// Run(): after a.cmd.Run returns, Run() must flush and shut down the
// metrics provider (via Container.ShutdownMetrics) before the process
// exits, so a short-lived CLI invocation does not lose buffered metrics.
// It also exercises the bounded flush context added to guard against an
// unreachable collector hanging a CLI invocation indefinitely.
func TestNewCMD_ShutdownMetricsCalledAfterRun(t *testing.T) {
	originalArgs := os.Args
	os.Args = []string{"", "test-flush"}

	t.Cleanup(func() { os.Args = originalArgs })

	a := NewCMD()

	handlerCalled := false

	a.SubCommand("test-flush", func(_ *Context) (any, error) {
		handlerCalled = true
		return "ok", nil
	})

	done := make(chan struct{})

	go func() {
		a.Run()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(telemetryFlushTimeout + 5*time.Second):
		t.Fatal("a.Run() did not return; CMD metrics flush appears to have hung")
	}

	assert.True(t, handlerCalled, "expected the subcommand handler to run")
}

// TestApp_Shutdown_flushesTraces pins the trace half of the shutdown path
// (closes #3771): the TracerProvider was never shut down, so the pending
// BatchSpanProcessor batch was dropped at exit — routine for a container
// scaling to zero, and enough to make a working exporter look broken.
// Shutdown is public API, so it must also survive being called twice.
func TestApp_Shutdown_flushesTraces(t *testing.T) {
	flushed := 0

	c := container.NewContainer(config.NewMockConfig(map[string]string{}))
	c.Logger = logging.NewMockLogger(logging.ERROR)

	a := &App{
		container: c,
		shutdownTracer: func(context.Context) error {
			flushed++
			return nil
		},
	}

	require.NoError(t, a.Shutdown(t.Context()))
	require.Equal(t, 1, flushed, "expected Shutdown to flush traces")

	require.NoError(t, a.Shutdown(t.Context()))
	require.Equal(t, 2, flushed, "shutdownTracer owns its own idempotency; Shutdown must still call it")
}

func TestGofr_readConfig(t *testing.T) {
	app := App{}

	app.readConfig(false)

	if app.Config == nil {
		t.Errorf("config was not read")
	}
}

func TestGoFr_isPortAvailable(t *testing.T) {
	configs := testutil.NewServerConfigs(t)

	tests := []struct {
		name        string
		isAvailable bool
	}{
		{"Port is available", true},
		{"Port is not available", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !tt.isAvailable {
				g := New()

				// Register a route to ensure HTTP server starts
				// (HTTP server only starts when user routes are registered)
				g.GET("/test", func(*Context) (any, error) {
					return "test", nil
				})

				go g.Run()

				time.Sleep(100 * time.Millisecond)
			}

			isAvailable := isPortAvailable(configs.HTTPPort)
			require.Equal(t, tt.isAvailable, isAvailable)
		})
	}
}

// mockRoundTripper is a mock implementation of http.RoundTripper.
type mockRoundTripper struct {
	lastRequest  *http.Request // Store the last request for assertions
	mockResponse *http.Response
	mockError    error
}

// RoundTrip mocks the HTTP request and stores the request for verification.
func (m *mockRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	m.lastRequest = req // Store the request for assertions
	return m.mockResponse, m.mockError
}

func TestPingGoFr(t *testing.T) {
	tests := []struct {
		name        string
		input       bool
		expectedURL string
	}{
		{"Ping Start Server", true, gofrHost + startServerPing},
		{"Ping Shut Server", false, gofrHost + shutServerPing},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockTransport := &mockRoundTripper{
				mockResponse: &http.Response{
					StatusCode: http.StatusOK,
					Body:       http.NoBody,
				},
				mockError: nil,
			}

			mockClient := &http.Client{Transport: mockTransport}

			_ = testutil.NewServerConfigs(t)

			a := New()

			a.sendTelemetry(mockClient, tt.input)

			assert.NotNil(t, mockTransport.lastRequest, "Request should not be nil")
			assert.Equal(t, tt.expectedURL, mockTransport.lastRequest.URL.String(), "Unexpected request URL")
			assert.Equal(t, http.MethodPost, mockTransport.lastRequest.Method, "Unexpected HTTP method")
		})
	}
}

func TestGofr_ServerRoutes(t *testing.T) {
	_ = testutil.NewServerConfigs(t)

	type response struct {
		Data any `json:"data"`
	}

	testCases := []struct {
		// Given
		method string
		target string
		// Expectations
		response  string
		headerKey string
		headerVal string
	}{
		{http.MethodGet, "/hello", "Hello World!", "content-type", "application/json"},
		{http.MethodGet, "/hello2", "Hello World!", "content-type", "application/json"},
		{http.MethodPut, "/hello", "Hello World!", "content-type", "application/json"},
		{http.MethodPost, "/hello", "Hello World!", "content-type", "application/json"},
		{http.MethodGet, "/params?name=Vikash", "Hello Vikash!", "content-type", "application/json"},
		{http.MethodDelete, "/delete", "Success", "content-type", "application/json"},
		{http.MethodPatch, "/patch", "Success", "content-type", "application/json"},
	}

	g := New()

	g.GET("/hello", func(*Context) (any, error) {
		return helloWorld, nil
	})

	// using add() func
	g.add(http.MethodGet, "/hello2", func(*Context) (any, error) {
		return helloWorld, nil
	})

	g.PUT("/hello", func(*Context) (any, error) {
		return helloWorld, nil
	})

	g.POST("/hello", func(*Context) (any, error) {
		return helloWorld, nil
	})

	g.GET("/params", func(c *Context) (any, error) {
		return fmt.Sprintf("Hello %s!", c.Param("name")), nil
	})

	g.DELETE("/delete", func(*Context) (any, error) {
		return "Success", nil
	})

	g.PATCH("/patch", func(*Context) (any, error) {
		return "Success", nil
	})

	for i, tc := range testCases {
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), tc.method, tc.target, http.NoBody)

		r.Header.Set("Content-Type", "application/json")

		g.httpServer.router.ServeHTTP(w, r)

		var res response

		respBytes, _ := io.ReadAll(w.Body)
		_ = json.Unmarshal(respBytes, &res)

		assert.Equal(t, res.Data, tc.response, "TEST[%d], Failed.\nUnexpected response for %s %s.", i, tc.method, tc.target)

		assert.Equal(t, w.Header().Get(tc.headerKey), tc.headerVal,
			"TEST[%d], Failed.\nHeader mismatch for %s %s", i, tc.method, tc.target)
	}
}

func TestGofr_ServerRun(t *testing.T) {
	configs := testutil.NewServerConfigs(t)

	g := New()

	g.GET("/hello", func(*Context) (any, error) {
		return helloWorld, nil
	})

	go g.Run()

	time.Sleep(100 * time.Millisecond)

	var netClient = &http.Client{
		Timeout: 200 * time.Millisecond,
	}

	re, _ := http.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://localhost:"+fmt.Sprint(configs.HTTPPort)+"/hello", http.NoBody)
	resp, err := netClient.Do(re)

	require.NoError(t, err, "TEST Failed.\n")

	assert.Equal(t, http.StatusOK, resp.StatusCode, "TEST Failed.\n")

	resp.Body.Close()
}

func Test_AddHTTPService(t *testing.T) {
	_ = testutil.NewServerConfigs(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/test", r.URL.Path)

		w.WriteHeader(http.StatusOK)
	}))

	g := New()

	g.AddHTTPService("test-service", server.URL)

	resp, _ := g.container.GetHTTPService("test-service").
		Get(t.Context(), "test", nil)

	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

func Test_AddDuplicateHTTPService(t *testing.T) {
	configs := testutil.NewServerConfigs(t)

	t.Setenv("LOG_LEVEL", "DEBUG")
	t.Setenv("METRICS_PORT", strconv.Itoa(configs.MetricsPort))
	t.Setenv("HTTP_PORT", strconv.Itoa(configs.HTTPPort))

	logs := testutil.StdoutOutputForFunc(func() {
		a := New()

		a.AddHTTPService("test-service", "http://localhost")
		a.AddHTTPService("test-service", "http://google")
	})

	assert.Contains(t, logs, "Service already registered Name: test-service")
}

func TestApp_Metrics(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	assert.NotNil(t, app.Metrics())
}

func TestApp_MetricsServerDisabled(t *testing.T) {
	// Set METRICS_PORT=0 to disable the metrics server
	t.Setenv("METRICS_PORT", "0")

	logs := testutil.StdoutOutputForFunc(func() {
		app := New()

		// Verify that metricServer is nil when METRICS_PORT=0
		assert.Nil(t, app.metricServer, "metrics server should be nil when METRICS_PORT=0")
	})

	// Verify log message is printed
	assert.Contains(t, logs, "Metrics server is disabled (METRICS_PORT=0)")
}

func TestApp_AddAndGetHTTPService(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	app.AddHTTPService("test-service", "http://test")

	svc := app.container.GetHTTPService("test-service")

	assert.NotNil(t, svc)
}

func TestApp_MigrateInvalidKeys(t *testing.T) {
	logs := testutil.StderrOutputForFunc(func() {
		testutil.NewServerConfigs(t)

		app := New()
		app.Migrate(map[int64]migration.Migrate{1: {}})
	})

	assert.Contains(t, logs, "migration run failed! UP not defined for the following keys: [1]")
}

func TestApp_MigratePanicRecovery(t *testing.T) {
	logs := testutil.StderrOutputForFunc(func() {
		testutil.NewServerConfigs(t)

		app := New()

		app.container.PubSub = &container.MockPubSub{}

		app.Migrate(map[int64]migration.Migrate{1: {UP: func(_ migration.Datasource) error {
			panic("test panic")
		}}})
	})

	assert.Contains(t, logs, "test panic")
}

func Test_otelErrorHandler(t *testing.T) {
	logs := testutil.StderrOutputForFunc(func() {
		h := otelErrorHandler{
			logger: logging.NewLogger(logging.DEBUG),
		}
		h.Handle(testutil.CustomError{ErrorMessage: "OTEL Error override"})
	})

	assert.Contains(t, logs, `"message":"OTEL Error override"`)
	assert.Contains(t, logs, `"level":"ERROR"`)
}

func Test_addRoute(t *testing.T) {
	originalArgs := os.Args // Save the original os.Args

	// Modify os.Args for the duration of this test
	os.Args = []string{"", "log"}

	t.Cleanup(func() { os.Args = originalArgs }) // Restore os.Args after the test

	// Capture the standard output to verify the logs.
	logs := testutil.StdoutOutputForFunc(func() {
		a := NewCMD()

		// Add the "log" sub-command with its handler and description.
		a.SubCommand("log", func(c *Context) (any, error) {
			c.Logger.Info("logging in handler")
			return "handler called", nil
		}, AddDescription("Logs a message"))

		// Run the command-line application.
		a.Run()
	})

	// Verify that the handler was called and the expected log message was output.
	assert.Contains(t, logs, "handler called")
}

func TestEnableBasicAuthWithFunc(t *testing.T) {
	port := testutil.GetFreePort(t)

	jwksServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	c := container.NewContainer(config.NewMockConfig(nil))

	// Initialize a new App instance
	a := &App{
		httpServer: &httpServer{
			router: gofrHTTP.NewRouter(),
			port:   port,
		},
		container: c,
	}

	a.httpServer.router.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Println(w, "Hello, world!")
	}))

	require.NoError(t, a.EnableOAuth(jwksServer.URL, 600))

	server := httptest.NewServer(a.httpServer.router)
	defer server.Close()

	client := server.Client()

	// Create a mock HTTP request
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	// Add a basic authorization header
	req.Header.Add("Authorization", "dXNlcjpwYXNzd29yZA==")

	// Send the HTTP request
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "TestEnableBasicAuthWithFunc Failed!")
}

func TestEnableOAuth_HealthCheckEndpoint(t *testing.T) {
	port := testutil.GetFreePort(t)

	// Mock server that serves both /.well-known/alive and /.well-known/jwks.json
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/alive":
			w.WriteHeader(http.StatusOK)
		case "/.well-known/jwks.json":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"keys":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockServer.Close()

	c := container.NewContainer(config.NewMockConfig(nil))

	a := &App{
		httpServer: &httpServer{
			router: gofrHTTP.NewRouter(),
			port:   port,
		},
		container: c,
	}

	// Pass full JWKS URL with path — the fix should extract the base URL
	require.NoError(t, a.EnableOAuth(mockServer.URL+"/.well-known/jwks.json", 600))

	// Verify the service is registered
	oauthService := a.container.GetHTTPService("gofr_oauth")
	require.NotNil(t, oauthService, "gofr_oauth service should be registered")

	// Health check should hit mockServer/.well-known/alive (not mockServer/.well-known/jwks.json/.well-known/alive)
	health := oauthService.HealthCheck(t.Context())
	assert.Equal(t, "UP", health.Status, "Health check should hit the host root, not the JWKS path")

	// JWKS fetch should hit mockServer/.well-known/jwks.json (not mockServer//.well-known/jwks.json)
	resp, err := oauthService.GetWithHeaders(t.Context(), ".well-known/jwks.json", nil, nil)
	require.NoError(t, err)

	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode, "JWKS fetch should hit the correct path without double slash")
}

func TestEnableOAuth_InvalidEndpoints(t *testing.T) {
	invalidEndpoints := []string{
		"",
		"not-a-url",
		"/.well-known/jwks.json",
		"http://",
		"ftp://host/.well-known/jwks.json",
	}

	for _, endpoint := range invalidEndpoints {
		t.Run(endpoint, func(t *testing.T) {
			port := testutil.GetFreePort(t)
			c := container.NewContainer(config.NewMockConfig(nil))

			a := &App{
				httpServer: &httpServer{
					router: gofrHTTP.NewRouter(),
					port:   port,
				},
				container: c,
			}

			require.Error(t, a.EnableOAuth(endpoint, 600), "endpoint: %q", endpoint)

			// Service should NOT be registered for invalid endpoints
			assert.Nil(t, a.container.GetHTTPService("gofr_oauth"),
				"gofr_oauth service should not be registered for invalid endpoint: %q", endpoint)
		})
	}
}

func encodeBasicAuthorization(t *testing.T, arg string) string {
	t.Helper()

	data := []byte(arg)

	dst := make([]byte, base64.StdEncoding.EncodedLen(len(data)))

	base64.StdEncoding.Encode(dst, data)

	s := "Basic " + string(dst)

	return s
}

func Test_EnableBasicAuth(t *testing.T) {
	port := testutil.GetFreePort(t)

	mockContainer, _ := container.NewMockContainer(t)

	tests := []struct {
		name               string
		args               []string
		passedCredentials  string
		expectedStatusCode int
	}{
		{
			"No Authorization header passed",
			[]string{"user1", "password1", "user2", "password2"},
			"",
			http.StatusUnauthorized,
		},
		{
			"Even number of arguments",
			[]string{"user1", "password1", "user2", "password2"},
			"user1:password1",
			http.StatusOK,
		},
		{
			"Odd number of arguments with no authorization header passed",
			[]string{"user1", "password1", "user2"},
			"",
			http.StatusOK,
		},
		{
			"Odd number of arguments with wrong authorization header passed",
			[]string{"user1", "password1", "user2"},
			"user1:password2",
			http.StatusOK,
		},
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Initialize a new App instance
			a := &App{
				httpServer: &httpServer{
					router: gofrHTTP.NewRouter(),
					port:   port,
				},
				container: mockContainer,
			}

			a.httpServer.router.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintln(w, "Hello, world!")
			}))

			// The odd-argument cases fail here and serve without auth; TestEnableBasicAuth_Errors checks the error.
			_ = a.EnableBasicAuth(tt.args...)

			server := httptest.NewServer(a.httpServer.router)
			defer server.Close()

			client := server.Client()

			// Create a mock HTTP request
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, http.NoBody)
			require.NoError(t, err)

			// Add a basic authorization header
			req.Header.Add("Authorization", encodeBasicAuthorization(t, tt.passedCredentials))

			// Send the HTTP request
			resp, err := client.Do(req)
			require.NoError(t, err)

			defer resp.Body.Close()

			assert.Equal(t, tt.expectedStatusCode, resp.StatusCode, "TEST[%d], Failed.\n%s", i, tt.name)
		})
	}
}

func Test_EnableBasicAuthWithValidator(t *testing.T) {
	port := testutil.GetFreePort(t)

	mockContainer, _ := container.NewMockContainer(t)

	tests := []struct {
		name               string
		passedCredentials  string
		expectedStatusCode int
	}{
		{
			"No Authorization header passed",
			"",
			http.StatusUnauthorized,
		},
		{
			"Correct Authorization",
			"user:password",
			http.StatusOK,
		},
		{
			"Wrong Authorization header passed",
			"user2:password2",
			http.StatusUnauthorized,
		},
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Initialize a new App instance
			a := &App{
				httpServer: &httpServer{
					router: gofrHTTP.NewRouter(),
					port:   port,
				},
				container: mockContainer,
			}

			validateFunc := func(_ *container.Container, username string, password string) bool {
				return username == "user" && password == "password"
			}

			a.EnableBasicAuthWithValidator(validateFunc)

			a.httpServer.router.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintln(w, "Hello, world!")
			}))

			server := httptest.NewServer(a.httpServer.router)
			defer server.Close()

			client := server.Client()

			// Create a mock HTTP request
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, http.NoBody)
			require.NoError(t, err)

			// Add a basic authorization header
			req.Header.Add("Authorization", encodeBasicAuthorization(t, tt.passedCredentials))

			// Send the HTTP request
			resp, err := client.Do(req)
			require.NoError(t, err)

			defer resp.Body.Close()

			assert.Equal(t, tt.expectedStatusCode, resp.StatusCode, "TEST[%d], Failed.\n%s", i, tt.name)
		})
	}
}

func Test_AddRESTHandlers(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	type user struct {
		ID   int
		Name string
	}

	var invalidObject int

	tests := []struct {
		desc  string
		input any
		err   error
	}{
		{"success case", &user{}, nil},
		{"invalid object", &invalidObject, errInvalidObject},
		{"invalid object", user{}, fmt.Errorf("failed to register routes for 'user' struct, %w", errNonPointerObject)},
		{"invalid object", nil, errObjectIsNil},
	}

	for i, tc := range tests {
		err := app.AddRESTHandlers(tc.input)

		assert.Equal(t, tc.err, err, "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

func Test_initTracer(t *testing.T) {
	createMockConfig := func(traceExporter, url, authKey string) config.Config {
		return config.NewMockConfig(map[string]string{
			"TRACE_EXPORTER":  traceExporter,
			"TRACER_URL":      url,
			"TRACER_AUTH_KEY": authKey,
		})
	}
	mockConfig1 := createMockConfig("zipkin", "http://localhost:2005/api/v2/spans", "")

	mockConfig2 := createMockConfig("zipkin", "http://localhost:2005/api/v2/spans", "valid-token")

	mockConfig7 := createMockConfig("gofr", "", "")

	tests := []struct {
		desc               string
		config             config.Config
		expectedLogMessage string
	}{
		{"tracing disabled", config.NewMockConfig(nil), "tracing is disabled"},
		{"zipkin exporter", mockConfig1, "Exporting traces to zipkin at http://localhost:2005/api/v2/spans"},
		{"zipkin exporter with authkey", mockConfig2, "Exporting traces to zipkin at http://localhost:2005/api/v2/spans"},
		{"gofr exporter with default url", mockConfig7, "Exporting traces to GoFr at https://tracer-api.gofr.dev/api/spans"},
	}

	for i, tc := range tests {
		logMessage := testutil.StdoutOutputForFunc(func() {
			mockContainer, _ := container.NewMockContainer(t)

			a := App{
				Config:    tc.config,
				container: mockContainer,
			}
			a.initTracer()
		})
		assert.Contains(t, logMessage, tc.expectedLogMessage, "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

// Test_initTracer_NoSamplingButValidIDs asserts that initTracer installs a
// non-recording SDK provider (NeverSample) when no TRACE_EXPORTER is
// configured. Spans must NOT record, but their SpanContext must be valid
// and carry a unique TraceID/SpanID per call. That guarantee keeps the
// X-Correlation-ID response header and the request-log trace_id field
// unique per request even on a deployment with tracing turned off.
func Test_initTracer_NoSamplingButValidIDs(t *testing.T) {
	mockContainer, _ := container.NewMockContainer(t)
	a := App{
		Config:    config.NewMockConfig(nil),
		container: mockContainer,
	}

	a.initTracer()

	tr := otel.Tracer("gofr-test")
	_, span1 := tr.Start(context.Background(), "probe-1")
	_, span2 := tr.Start(context.Background(), "probe-2")

	defer span1.End()
	defer span2.End()

	sc1, sc2 := span1.SpanContext(), span2.SpanContext()

	require.False(t, span1.IsRecording(), "spans must be non-recording when no exporter is configured")
	require.True(t, sc1.IsValid(), "SpanContext must be valid so trace_id / correlation IDs stay unique")
	require.NotEqual(t, sc1.TraceID(), sc2.TraceID(), "TraceIDs must differ across spans for correlation")
}

// Test_initTracer_SDKWhenExporterSet asserts that initTracer installs the recording
// SDK tracer provider when TRACE_EXPORTER is configured. Pair of Test_initTracer_NoSamplingButValidIDs.
func Test_initTracer_SDKWhenExporterSet(t *testing.T) {
	mockContainer, _ := container.NewMockContainer(t)
	a := App{
		Config: config.NewMockConfig(map[string]string{
			"TRACE_EXPORTER": "gofr",
		}),
		container: mockContainer,
	}

	a.initTracer()
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })

	_, span := otel.Tracer("gofr-test").Start(context.Background(), "probe")
	defer span.End()

	require.True(t, span.IsRecording(),
		"expected recording span when TRACE_EXPORTER=gofr; SDK provider should be installed")
}

func Test_UseMiddleware(t *testing.T) {
	port := testutil.GetFreePort(t)

	testMiddleware := func(inner http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Test-Middleware", "applied")
			inner.ServeHTTP(w, r)
		})
	}

	c := container.NewContainer(config.NewMockConfig(nil))

	app := &App{
		httpServer: &httpServer{
			router: gofrHTTP.NewRouter(),
			port:   port,
		},
		container: c,
		Config: config.NewMockConfig(map[string]string{
			"REQUEST_TIMEOUT":       "5",
			"SHUTDOWN_GRACE_PERIOD": "1s",
		}),
	}

	app.UseMiddleware(testMiddleware)

	app.GET("/test", func(*Context) (any, error) {
		return "success", nil
	})

	go app.Run()

	time.Sleep(100 * time.Millisecond)

	var netClient = &http.Client{
		Timeout: 200 * time.Millisecond,
	}

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet,
		fmt.Sprintf("http://localhost:%d", port)+"/test", http.NoBody)

	resp, err := netClient.Do(req)
	if err != nil {
		t.Errorf("error while making HTTP request in Test_UseMiddleware. err : %v", err)
		return
	}

	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode, "Test_UseMiddleware Failed! Expected Status 200 Got : %v", resp.StatusCode)

	// checking if the testMiddleware has added the required header in the response properly.
	testHeaderValue := resp.Header.Get("X-Test-Middleware")
	assert.Equal(t, "applied", testHeaderValue, "Test_UseMiddleware Failed! header value mismatch.")
}

// Test the UseMiddlewareWithContainer function.
func TestUseMiddlewareWithContainer(t *testing.T) {
	port := testutil.GetFreePort(t)

	// Initialize the mock container
	mockContainer := container.NewContainer(config.NewMockConfig(nil))

	// Create a simple handler to test middleware functionality
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Hello, world!"))
	})

	// Middleware to modify response and test container access
	middleware := func(c *container.Container, handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Ensure the container is passed correctly (for this test, we are just logging)
			assert.NotNil(t, c, "Container should not be nil in the middleware")

			// Continue with the handler execution
			handler.ServeHTTP(w, r)
		})
	}

	// Create a new App with a mock server
	app := &App{
		httpServer: &httpServer{
			router: gofrHTTP.NewRouter(),
			port:   port,
		},
		container: mockContainer,
		Config:    config.NewMockConfig(map[string]string{"REQUEST_TIMEOUT": "5"}),
	}

	// Use the middleware with the container
	app.UseMiddlewareWithContainer(middleware)

	// Register the handler to a route for testing
	app.httpServer.router.Handle("/test", handler)

	// Create a test request
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test", http.NoBody)
	// Create a test response recorder
	rr := httptest.NewRecorder()

	// Call the handler with the request and recorder
	app.httpServer.router.ServeHTTP(rr, req)

	// Assert the status code and response body
	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, "Hello, world!", rr.Body.String())
}

func Test_APIKeyAuthMiddleware(t *testing.T) {
	port := testutil.GetFreePort(t)

	c, _ := container.NewMockContainer(t)

	app := &App{
		httpServer: &httpServer{
			router: gofrHTTP.NewRouter(),
			port:   port,
		},
		container: c,
		Config:    config.NewMockConfig(map[string]string{"REQUEST_TIMEOUT": "5"}),
	}

	apiKeys := []string{"test-key"}
	validateFunc := func(_ *container.Container, apiKey string) bool {
		return apiKey == "test-key"
	}

	// Registering APIKey middleware with and without custom validator
	app.EnableAPIKeyAuth(apiKeys...)
	app.EnableAPIKeyAuthWithValidator(validateFunc)

	app.GET("/test", func(_ *Context) (any, error) {
		return "success", nil
	})

	go app.Run()

	time.Sleep(100 * time.Millisecond)

	var netClient = &http.Client{
		Timeout: 200 * time.Millisecond,
	}

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet,
		fmt.Sprintf("http://localhost:%d", port)+"/test", http.NoBody)
	req.Header.Set("X-Api-Key", "test-key")

	// Send the request and check for successful response
	resp, err := netClient.Do(req)
	if err != nil {
		t.Errorf("error while making HTTP request in Test_APIKeyAuthMiddleware. err: %v", err)
		return
	}

	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode, "Test_APIKeyAuthMiddleware Failed!")
}

func Test_SwaggerEndpoints(t *testing.T) {
	configs := testutil.NewServerConfigs(t)

	// Create the openapi.json file within the static directory
	openAPIFilePath := filepath.Join("static", OpenAPIJSON)

	openAPIContent := []byte(`{"swagger": "2.0", "info": {"version": "1.0.0", "title": "Sample API"}}`)
	if err := os.WriteFile(openAPIFilePath, openAPIContent, 0600); err != nil {
		t.Errorf("Failed to create openapi.json file: %v", err)
		return
	}

	// Defer removal of swagger file from the static directory
	defer func() {
		if err := os.RemoveAll("static/openapi.json"); err != nil {
			t.Errorf("Failed to remove swagger file from static directory: %v", err)
		}
	}()

	app := New()
	app.httpRegistered = true
	app.httpServer.port = configs.HTTPPort

	go app.Run()

	time.Sleep(100 * time.Millisecond)

	var netClient = &http.Client{
		Timeout: 200 * time.Millisecond,
	}

	re, _ := http.NewRequestWithContext(t.Context(), http.MethodGet,
		configs.HTTPHost+"/.well-known/swagger", http.NoBody)
	resp, err := netClient.Do(re)

	defer func() {
		err = resp.Body.Close()
		if err != nil {
			t.Errorf("error closing response body: %v", err)
		}
	}()

	require.NoError(t, err, "Expected error to be nil, got : %v", err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/html; charset=utf-8", resp.Header.Get("Content-Type"))
}

func Test_AddCronJob_Fail(t *testing.T) {
	a := App{container: &container.Container{}}
	stderr := testutil.StderrOutputForFunc(func() {
		a.container.Logger = logging.NewLogger(logging.ERROR)

		a.AddCronJob("* * * *", "test-job", func(ctx *Context) {
			ctx.Logger.Info("test-job-fail")
		})
	})

	// AddCronJob starts the scheduler even when the schedule itself is rejected;
	// without this the ticker goroutine outlives the test.
	a.cron.Stop()

	assert.Contains(t, stderr, "error adding cron job")
	assert.NotContains(t, stderr, "test-job-fail")
}

func Test_AddCronJob_Success(t *testing.T) {
	pass := false
	a := App{
		container: &container.Container{Logger: logging.NewMockLogger(logging.ERROR)},
	}

	a.AddCronJob("* * * * *", "test-job", func(ctx *Context) {
		ctx.Logger.Info("test-job-success")
	})

	// "* * * * *" fires at second 0 of every minute. Left running, this scheduler
	// outlives the test and its job goroutine logs against a container the test
	// no longer owns — the nil-logger panic seen in gofr-dev/gofr#3813.
	defer a.cron.Stop()

	assert.Len(t, a.cron.jobs, 1)

	for _, j := range a.cron.jobs {
		if j.name == "test-job" {
			pass = true
			break
		}
	}

	assert.Truef(t, pass, "unable to add cron job to cron table")
}

func setupTestEnvironment(t *testing.T) (host string, htmlContent []byte) {
	t.Helper()
	configs := testutil.NewServerConfigs(t)

	// Generating some files for testing
	htmlContent = []byte("<html><head><title>Test Static File</title></head><body><p>Testing Static File</p></body></html>")

	createPublicDirectory(t, defaultPublicStaticDir, htmlContent)

	createPublicDirectory(t, "testdir", htmlContent)

	// A directory the test owns end to end, so that the endpoint-root case does not depend on the
	// swagger-ui index.html checked in under pkg/gofr/static.
	indexDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(indexDir, "index.html"), htmlContent, 0600); err != nil {
		t.Fatalf("Couldn't create index.html in %s, error: %s", indexDir, err)
	}

	app := New()

	app.AddStaticFiles("gofrTest", "testdir")
	app.AddStaticFiles("gofrTestIndex", indexDir)

	app.httpServer.port = configs.HTTPPort

	go app.Run()

	time.Sleep(100 * time.Millisecond)

	host = configs.HTTPHost

	return host, htmlContent
}

func TestStaticHandler(t *testing.T) {
	const indexHTML = "indexTest.html"

	host, htmlContent := setupTestEnvironment(t)

	defer os.Remove("static/indexTest.html")
	defer os.RemoveAll("testdir")

	tests := []struct {
		desc                       string
		method                     string
		path                       string
		statusCode                 int
		expectedBody               string
		expectedBodyLength         int
		expectedResponseHeaderType string
	}{
		{
			desc: "check file content index.html", method: http.MethodGet, path: "/" + defaultPublicStaticDir + "/" + indexHTML,
			statusCode: http.StatusOK, expectedBodyLength: len(htmlContent),
			expectedResponseHeaderType: "text/html; charset=utf-8", expectedBody: string(htmlContent),
		},
		{
			// The endpoint root serves the directory's index.html. It answered 404 before the
			// endpoint root was routable at all. This one depends on the checked-in
			// pkg/gofr/static/index.html (the bundled swagger-ui page); the case below covers
			// the same behavior with a directory the test writes itself.
			desc: "check public endpoint", method: http.MethodGet,
			path: "/" + defaultPublicStaticDir, statusCode: http.StatusOK,
		},
		{
			desc: "check endpoint root of a directory with an index file", method: http.MethodGet,
			path: "/" + "gofrTestIndex", statusCode: http.StatusOK,
			expectedResponseHeaderType: "text/html; charset=utf-8", expectedBody: string(htmlContent),
		},
		{
			desc: "check file content index.html in custom dir", method: http.MethodGet, path: "/" + "gofrTest" + "/" + indexHTML,
			statusCode: http.StatusOK, expectedBodyLength: len(htmlContent),
			expectedResponseHeaderType: "text/html; charset=utf-8", expectedBody: string(htmlContent),
		},
		{
			// "testdir" has no index.html, so its root stays a 404 rather than becoming a
			// listing of the directory's contents.
			desc: "check public endpoint in custom dir", method: http.MethodGet, path: "/" + "gofrTest",
			statusCode: http.StatusNotFound,
		},
	}

	for i, tc := range tests {
		request, err := http.NewRequestWithContext(t.Context(), tc.method, host+tc.path, http.NoBody)
		if err != nil {
			t.Fatalf("TEST[%d], Failed to create request, error: %s", i, err)
		}

		request.Header.Set("Content-Type", "application/json")

		client := http.Client{}

		resp, err := client.Do(request)
		if err != nil {
			t.Fatalf("TEST[%d], Request failed, error: %s", i, err)
		}

		bodyBytes, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("TEST[%d], Failed to read response body, error: %s", i, err)
		}

		body := string(bodyBytes)

		require.NoError(t, err, "TEST[%d], Failed.\n%s", i, tc.desc)
		assert.Equal(t, tc.statusCode, resp.StatusCode, "TEST[%d], Failed with Status Body.\n%s", i, tc.desc)

		if tc.expectedBody != "" {
			assert.Contains(t, body, tc.expectedBody, "TEST[%d], Failed with Expected Body.\n%s", i, tc.desc)
		}

		if tc.expectedBodyLength != 0 {
			contentLength := resp.Header.Get("Content-Length")
			assert.Equal(t, strconv.Itoa(tc.expectedBodyLength), contentLength, "TEST[%d], Failed at Content-Length.\n%s", i, tc.desc)
		}

		if tc.expectedResponseHeaderType != "" {
			assert.Equal(t,
				tc.expectedResponseHeaderType,
				resp.Header.Get("Content-Type"),
				"TEST[%d], Failed at Expected Content-Type.\n%s", i, tc.desc)
		}

		resp.Body.Close()
	}
}

func TestStaticHandlerInvalidFilePath(t *testing.T) {
	// Generating some files for testing
	logs := testutil.StderrOutputForFunc(func() {
		testutil.NewServerConfigs(t)

		app := New()

		app.AddStaticFiles("gofrTest", ".//,.!@#$%^&")
	})

	assert.Contains(t, logs, "no such file or directory")
	assert.Contains(t, logs, "error in registering '/gofrTest' static endpoint")
}

func TestStaticHandlerGetwdError(t *testing.T) {
	testutil.NewServerConfigs(t)

	// Switch into a temporary directory and remove it so that os.Getwd()
	// inside AddStaticFiles fails when resolving the relative "./" path.
	// t.Chdir restores the original working directory at test cleanup.
	tmpDir := t.TempDir()

	t.Chdir(tmpDir)

	require.NoError(t, os.Remove(tmpDir))

	// On some platforms (e.g. macOS) the kernel still resolves the path of an
	// unlinked working directory, so os.Getwd() does not fail. Skip there since
	// the error branch cannot be exercised.
	if _, err := os.Getwd(); err == nil {
		t.Skip("os.Getwd() does not fail for a removed working directory on this platform")
	}

	// The app (and its logger) must be created inside StderrOutputForFunc so the
	// logger writes to the captured stderr rather than the real one.
	logs := testutil.StderrOutputForFunc(func() {
		app := New()
		app.AddStaticFiles("gofrTest", "./somedir")
	})

	assert.Contains(t, logs, "failed to get current working directory")
	assert.Contains(t, logs, "error in registering '/gofrTest' static endpoint")
}

// TestAddStaticFilesEndpointForms covers the endpoint forms a caller can pass to
// App.AddStaticFiles. The normalization used to strip only a leading slash, so a
// trailing slash survived into the stored endpoint and Router.AddStaticFiles registered
// Path("/static/") + PathPrefix("/static//") — neither matches once ServeHTTP normalizes
// the request with path.Clean, so every request under the endpoint 404'd.
func TestAddStaticFilesEndpointForms(t *testing.T) {
	testutil.NewServerConfigs(t)

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>Index</html>"), 0600))

	// A const (rather than a repeated literal) keeps goconst quiet about the request paths.
	const wantEndpoint = "/static"

	for _, endpoint := range []string{"static", "/static", "static/", "/static/"} {
		t.Run(endpoint, func(t *testing.T) {
			app := New()
			app.AddStaticFiles(endpoint, dir)

			stored := app.httpServer.staticFiles[dir]
			assert.Equal(t, wantEndpoint, stored, "endpoint %q should normalize to /static", endpoint)

			// Wire the stored endpoint exactly as App.Run does and prove it serves.
			router := gofrHTTP.NewRouter()
			router.AddStaticFiles(app.Logger(), stored, dir)

			for _, path := range []string{wantEndpoint, wantEndpoint + "/index.html"} {
				w := httptest.NewRecorder()
				router.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody))

				assert.Equal(t, http.StatusOK, w.Code, "endpoint %q: GET %s", endpoint, path)
				assert.Equal(t, "<html>Index</html>", strings.TrimSpace(w.Body.String()), "endpoint %q: GET %s", endpoint, path)
			}
		})
	}
}

func TestNewSetsHTTPRegisteredWhenStaticDirExists(t *testing.T) {
	testutil.NewServerConfigs(t)

	createPublicDirectory(t, defaultPublicStaticDir, []byte("<html></html>"))

	defer os.Remove("static/indexTest.html")

	app := New()

	assert.True(t, app.httpRegistered,
		"httpRegistered should be true when ./static directory exists")
	assert.NotEmpty(t, app.httpServer.staticFiles,
		"staticFiles map should contain the auto-detected directory")
}

func createPublicDirectory(t *testing.T, defaultPublicStaticDir string, htmlContent []byte) {
	t.Helper()

	const indexHTML = "indexTest.html"

	directory := "./" + defaultPublicStaticDir
	if _, err := os.Stat(directory); err != nil {
		if err = os.Mkdir("./"+defaultPublicStaticDir, os.ModePerm); err != nil {
			t.Fatalf("Couldn't create a "+defaultPublicStaticDir+" directory, error: %s", err)
		}
	}

	file, err := os.Create(filepath.Join(directory, indexHTML))
	if err != nil {
		t.Fatalf("Couldn't create %s file", indexHTML)
	}

	_, err = file.Write(htmlContent)
	if err != nil {
		t.Fatalf("Couldn't write to %s file", indexHTML)
	}

	file.Close()
}

func Test_Shutdown(t *testing.T) {
	logs := testutil.StdoutOutputForFunc(func() {
		testutil.NewServerConfigs(t)

		g := New()

		g.GET("/hello", func(*Context) (any, error) {
			return helloWorld, nil
		})

		go g.Run()

		time.Sleep(10 * time.Millisecond)

		err := g.Shutdown(t.Context())

		require.NoError(t, err, "Test_Shutdown Failed!")
	})

	assert.Contains(t, logs, "Application shutdown complete", "Test_Shutdown Failed!")
}

func TestShutdown_StopsCron(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	// Track whether the cron goroutine has exited via the done channel.
	jobRan := make(chan struct{}, 1)

	app.AddCronJob("* * * * * *", "shutdown-test-job", func(_ *Context) {
		select {
		case jobRan <- struct{}{}:
		default:
		}
	})

	require.NotNil(t, app.cron, "cron should be initialized after AddCronJob")

	doneCh := app.cron.ctx.Done()

	err := app.Shutdown(t.Context())
	require.NoError(t, err, "Shutdown should not return an error")

	select {
	case _, ok := <-doneCh:
		assert.False(t, ok, "cron done channel should be closed after Shutdown")
	case <-time.After(time.Second):
		t.Fatal("cron done channel was not closed within timeout — goroutine leak")
	}
}

// Issue #4632: Shutdown cancels a running cron job's context, so a job that honors ctx.Done()
// ends promptly and Shutdown does not sit out the whole grace period waiting for it.
func TestShutdown_CancelsRunningCronJob(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	jobErr := make(chan error, 1)

	t.Cleanup(func() { close(release) })

	app.AddCronJob("* * * * * *", "ctx-aware-job", func(ctx *Context) {
		select {
		case started <- struct{}{}:
		default:
			return // only the first run blocks; later ticks are irrelevant here
		}

		select {
		case <-ctx.Done():
		case <-release:
		}

		jobErr <- ctx.Err()
	})

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("cron job did not start")
	}

	const grace = 5 * time.Second

	ctx, cancel := context.WithTimeout(t.Context(), grace)
	defer cancel()

	begin := time.Now()

	_ = app.Shutdown(ctx)

	elapsed := time.Since(begin)

	select {
	case err := <-jobErr:
		require.ErrorIs(t, err, context.Canceled, "the running job must see its context canceled")
	default:
		t.Fatal("Shutdown returned while the job was still running: its context was never canceled")
	}

	assert.Less(t, elapsed, grace/2, "Shutdown waited for the deadline instead of canceling the job")
}

func TestApp_SubscriberInitialize(t *testing.T) {
	t.Run("subscriber is initialized", func(t *testing.T) {
		testutil.NewServerConfigs(t)

		app := New()

		mockContainer := container.Container{
			Logger: logging.NewLogger(logging.ERROR),
			PubSub: mockSubscriber{},
		}

		app.container = &mockContainer

		app.Subscribe("Hello", func(*Context) error {
			// this is a test subscriber
			return nil
		})

		_, ok := app.subscriptionManager.subscriptions["Hello"]

		assert.True(t, ok)
	})

	t.Run("subscriber is not initialized", func(t *testing.T) {
		testutil.NewServerConfigs(t)

		app := New()
		app.Subscribe("Hello", func(*Context) error {
			// this is a test subscriber
			return nil
		})

		_, ok := app.subscriptionManager.subscriptions["Hello"]

		assert.False(t, ok)
	})
}

func TestApp_Subscribe(t *testing.T) {
	t.Run("topic is empty", func(t *testing.T) {
		testutil.NewServerConfigs(t)

		app := New()

		mockContainer := container.Container{
			Logger: logging.NewLogger(logging.ERROR),
			PubSub: mockSubscriber{},
		}

		app.container = &mockContainer

		app.Subscribe("", func(*Context) error { return nil })

		_, ok := app.subscriptionManager.subscriptions[""]

		assert.False(t, ok)
	})

	t.Run("handler is nil", func(t *testing.T) {
		testutil.NewServerConfigs(t)

		app := New()

		mockContainer := container.Container{
			Logger: logging.NewLogger(logging.ERROR),
			PubSub: mockSubscriber{},
		}

		app.container = &mockContainer

		app.Subscribe("Hello", nil)

		_, ok := app.subscriptionManager.subscriptions["Hello"]

		assert.False(t, ok)
	})
}

// Define static error for testing.
var errHookFailed = errors.New("hook failed")

func TestApp_OnStart(t *testing.T) {
	// Test case 1: Hook executes successfully
	t.Run("success", func(t *testing.T) {
		var hookCalled bool

		app := New()

		app.OnStart(func(_ *Context) error {
			hookCalled = true
			return nil
		})

		err := app.runOnStartHooks(t.Context())

		require.NoError(t, err, "Expected no error from runOnStartHooks")
		assert.True(t, hookCalled, "Expected the OnStart hook to be called")
	})

	// Test case 2: Hook returns an error
	t.Run("error", func(t *testing.T) {
		app := New()

		app.OnStart(func(_ *Context) error {
			return errHookFailed
		})

		err := app.runOnStartHooks(t.Context())

		require.ErrorIs(t, err, errHookFailed, "Expected an error from runOnStartHooks")
	})

	// Test case 4: Verify panic recovery
	t.Run("panic recovery", func(t *testing.T) {
		app := New()

		app.OnStart(func(_ *Context) error {
			panic("test panic")
		})

		err := app.runOnStartHooks(t.Context())

		require.Error(t, err, "Expected error from panicked hook")
		assert.Contains(t, err.Error(), "panicked", "Expected error message to mention panic")
	})
}
func Test_EnableBasicAuthWithFunc(t *testing.T) {
	port := testutil.GetFreePort(t)

	mockContainer, _ := container.NewMockContainer(t)

	tests := []struct {
		name               string
		passedCredentials  string
		expectedStatusCode int
	}{
		{
			"No Authorization header passed",
			"",
			http.StatusUnauthorized,
		},
		{
			"Correct credentials",
			"user:password",
			http.StatusOK,
		},
		{
			"Wrong credentials",
			"user:wrongpassword",
			http.StatusUnauthorized,
		},
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &App{
				httpServer: &httpServer{
					router: gofrHTTP.NewRouter(),
					port:   port,
				},
				container: mockContainer,
			}

			a.EnableBasicAuthWithFunc(func(username, password string) bool {
				return username == "user" && password == "password"
			})

			a.httpServer.router.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintln(w, "Hello, world!")
			}))

			server := httptest.NewServer(a.httpServer.router)
			defer server.Close()

			client := server.Client()

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, http.NoBody)
			require.NoError(t, err)

			req.Header.Add("Authorization", encodeBasicAuthorization(t, tt.passedCredentials))

			resp, err := client.Do(req)
			require.NoError(t, err)

			defer resp.Body.Close()

			assert.Equal(t, tt.expectedStatusCode, resp.StatusCode, "TEST[%d], Failed.\n%s", i, tt.name)
		})
	}
}

func Test_EnableAPIKeyAuthWithFunc(t *testing.T) {
	port := testutil.GetFreePort(t)

	mockContainer, _ := container.NewMockContainer(t)

	tests := []struct {
		name               string
		apiKey             string
		expectedStatusCode int
	}{
		{
			"No API key header passed",
			"",
			http.StatusUnauthorized,
		},
		{
			"Valid API key",
			"valid-key",
			http.StatusOK,
		},
		{
			"Invalid API key",
			"wrong-key",
			http.StatusUnauthorized,
		},
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &App{
				httpServer: &httpServer{
					router: gofrHTTP.NewRouter(),
					port:   port,
				},
				container: mockContainer,
			}

			a.EnableAPIKeyAuthWithFunc(func(apiKey string) bool {
				return apiKey == "valid-key"
			})

			a.httpServer.router.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintln(w, "Hello, world!")
			}))

			server := httptest.NewServer(a.httpServer.router)
			defer server.Close()

			client := server.Client()

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, http.NoBody)
			require.NoError(t, err)

			if tt.apiKey != "" {
				req.Header.Set("X-Api-Key", tt.apiKey)
			}

			resp, err := client.Do(req)
			require.NoError(t, err)

			defer resp.Body.Close()

			assert.Equal(t, tt.expectedStatusCode, resp.StatusCode, "TEST[%d], Failed.\n%s", i, tt.name)
		})
	}
}

func TestHandleStartupHooks(t *testing.T) {
	tests := []struct {
		name     string
		hooks    []func(ctx *Context) error
		expected startupOutcome
	}{
		{
			name:     "No hooks continues",
			hooks:    nil,
			expected: startupOK,
		},
		{
			name: "Successful hook continues",
			hooks: []func(ctx *Context) error{
				func(_ *Context) error { return nil },
			},
			expected: startupOK,
		},
		{
			name: "Failed hook is a startup failure",
			hooks: []func(ctx *Context) error{
				func(_ *Context) error { return errHookFailed },
			},
			expected: startupFailed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("METRICS_PORT", "0")
			t.Setenv("HTTP_PORT", strconv.Itoa(testutil.GetFreePort(t)))

			app := New()

			for _, hook := range tt.hooks {
				app.OnStart(hook)
			}

			result := app.handleStartupHooks(t.Context())

			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestHandleStartupHooks_ContextCanceled(t *testing.T) {
	t.Setenv("METRICS_PORT", "0")
	t.Setenv("HTTP_PORT", strconv.Itoa(testutil.GetFreePort(t)))

	app := New()

	app.OnStart(func(_ *Context) error {
		return context.Canceled
	})

	result := app.handleStartupHooks(t.Context())

	// Canceled, not failed: an operator stopping the process during startup got what they asked
	// for, and Run must not report a non-zero exit status for it.
	assert.Equal(t, startupCanceled, result, "context.Canceled is a graceful stop, not a failure")
}

func Test_add_RequestTimeout(t *testing.T) {
	tests := []struct {
		name           string
		configTimeout  string
		expectedRoutes bool
	}{
		{
			name:           "Valid REQUEST_TIMEOUT",
			configTimeout:  "10",
			expectedRoutes: true,
		},
		{
			name:           "Empty REQUEST_TIMEOUT defaults to 0",
			configTimeout:  "",
			expectedRoutes: true,
		},
		{
			name:           "Invalid REQUEST_TIMEOUT defaults to 0",
			configTimeout:  "invalid",
			expectedRoutes: true,
		},
		{
			name:           "Negative REQUEST_TIMEOUT defaults to 0",
			configTimeout:  "-5",
			expectedRoutes: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			port := testutil.GetFreePort(t)

			mockContainer, _ := container.NewMockContainer(t)

			a := &App{
				httpServer: &httpServer{
					router: gofrHTTP.NewRouter(),
					port:   port,
				},
				container: mockContainer,
				Config:    config.NewMockConfig(map[string]string{"REQUEST_TIMEOUT": tt.configTimeout}),
			}

			a.GET("/test", func(_ *Context) (any, error) {
				return "ok", nil
			})

			assert.Equal(t, tt.expectedRoutes, a.httpRegistered)
		})
	}
}

func TestNew_InvalidGRPCPort(t *testing.T) {
	t.Setenv("METRICS_PORT", "0")
	t.Setenv("HTTP_PORT", strconv.Itoa(testutil.GetFreePort(t)))
	t.Setenv("GRPC_PORT", "-1")

	app := New()

	// gRPC server creation should fail gracefully, app should still be usable
	assert.NotNil(t, app)
	assert.NotNil(t, app.httpServer)
}

func TestNew_InvalidHTTPPort(t *testing.T) {
	t.Setenv("METRICS_PORT", "0")
	t.Setenv("HTTP_PORT", "invalid")

	app := New()

	// Should fall back to default HTTP port
	assert.NotNil(t, app)
	assert.NotNil(t, app.httpServer)
}

func TestInitMetricsServer_DefaultPort(t *testing.T) {
	t.Setenv("METRICS_PORT", "")
	t.Setenv("HTTP_PORT", strconv.Itoa(testutil.GetFreePort(t)))

	app := New()

	// metricServer should be initialized with default port
	assert.NotNil(t, app.metricServer)
}

func TestStartGRPCServer_NotRegistered(t *testing.T) {
	t.Setenv("METRICS_PORT", "0")
	t.Setenv("HTTP_PORT", strconv.Itoa(testutil.GetFreePort(t)))

	app := New()
	app.grpcRegistered = false

	wg := sync.WaitGroup{}

	// Should not add to WaitGroup when not registered
	app.startGRPCServer(&wg)

	// wg.Wait() should return immediately since nothing was added
	wg.Wait()
}

func TestStartSubscriptionManager_NoSubscriptions(t *testing.T) {
	t.Setenv("METRICS_PORT", "0")
	t.Setenv("HTTP_PORT", strconv.Itoa(testutil.GetFreePort(t)))

	app := New()

	wg := sync.WaitGroup{}

	app.startSubscriptionManager(t.Context(), &wg)

	wg.Wait()
}

func Test_HTTPMethods(t *testing.T) {
	tests := []struct {
		name   string
		method string
		setup  func(a *App)
	}{
		{
			name:   "PUT registers route",
			method: http.MethodPut,
			setup: func(a *App) {
				a.PUT("/put", func(_ *Context) (any, error) { return "ok", nil })
			},
		},
		{
			name:   "POST registers route",
			method: http.MethodPost,
			setup: func(a *App) {
				a.POST("/post", func(_ *Context) (any, error) { return "ok", nil })
			},
		},
		{
			name:   "DELETE registers route",
			method: http.MethodDelete,
			setup: func(a *App) {
				a.DELETE("/delete", func(_ *Context) (any, error) { return "ok", nil })
			},
		},
		{
			name:   "PATCH registers route",
			method: http.MethodPatch,
			setup: func(a *App) {
				a.PATCH("/patch", func(_ *Context) (any, error) { return "ok", nil })
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			port := testutil.GetFreePort(t)
			mockContainer, _ := container.NewMockContainer(t)

			a := &App{
				httpServer: &httpServer{
					router: gofrHTTP.NewRouter(),
					port:   port,
				},
				container: mockContainer,
				Config:    config.NewMockConfig(map[string]string{"REQUEST_TIMEOUT": "5"}),
			}

			tt.setup(a)

			assert.True(t, a.httpRegistered)
		})
	}
}

// TestHandleStartupHooks_FailureReleasesDatasources covers the other half of the abandoned-startup
// contract. The hooks run after the container has opened its datasources, and a failing hook returns
// from Run normally, so the connections have to be released on the way out rather than left to
// process exit.
func TestHandleStartupHooks_FailureReleasesDatasources(t *testing.T) {
	tests := []struct {
		name string
		err  error
		// The cleanup is the same either way; only what the process reports differs.
		want startupOutcome
	}{
		{name: "hook error", err: errHookFailed, want: startupFailed},
		{name: "context canceled", err: context.Canceled, want: startupCanceled},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("METRICS_PORT", "0")
			t.Setenv("HTTP_PORT", strconv.Itoa(testutil.GetFreePort(t)))

			var proceed startupOutcome

			// Shutdown logs its completion at INFO, on stdout.
			logs := testutil.StdoutOutputForFunc(func() {
				app := New()
				app.OnStart(func(_ *Context) error { return tt.err })

				proceed = app.handleStartupHooks(t.Context())
			})

			require.Equal(t, tt.want, proceed)
			assert.Contains(t, logs, "Application shutdown complete",
				"an abandoned startup must release what the container opened, either way")
		})
	}
}

// Test_QUERY_Registration verifies that app.QUERY registers a route for the HTTP
// QUERY method (RFC 10008) and that the handler can read the request body via Bind.
func Test_QUERY_Registration(t *testing.T) {
	port := testutil.GetFreePort(t)

	c := container.NewContainer(config.NewMockConfig(nil))

	app := &App{
		httpServer: &httpServer{
			router: gofrHTTP.NewRouter(),
			port:   port,
		},
		container: c,
		Config: config.NewMockConfig(map[string]string{
			"REQUEST_TIMEOUT":       "5",
			"SHUTDOWN_GRACE_PERIOD": "1s",
		}),
	}

	app.QUERY("/search", func(ctx *Context) (any, error) {
		body := struct {
			Filter string `json:"filter"`
		}{}
		if err := ctx.Bind(&body); err != nil {
			return nil, err
		}

		return map[string]string{"filter": body.Filter}, nil
	})

	go app.Run()

	testutil.WaitForHTTPServer(t, fmt.Sprintf("http://localhost:%d", port))

	netClient := &http.Client{Timeout: 500 * time.Millisecond}

	req, _ := http.NewRequestWithContext(t.Context(), "QUERY",
		fmt.Sprintf("http://localhost:%d/search", port), strings.NewReader(`{"filter":"title"}`))
	req.Header.Set("Content-Type", "application/json")

	resp, err := netClient.Do(req)
	require.NoError(t, err)

	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)

	respBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(respBody), `"filter":"title"`)
}

// TestQueryContentTypeGuardWiring pins that the RFC 10008 Content-Type guard is
// actually wired to registered QUERY routes and not to the router's catch-all.
// Removing the `if method == MethodQuery` block in rest.go would make all three
// sub-tests fail — the 200 path proves the guard passes a valid request, the
// rejection paths prove it runs before the handler, and the 404 path proves it
// does NOT run for unregistered paths (so a QUERY to an unknown route gets 404,
// not a spurious 400 or 415).
func TestQueryContentTypeGuardWiring(t *testing.T) {
	port := testutil.GetFreePort(t)

	c := container.NewContainer(config.NewMockConfig(nil))

	app := &App{
		httpServer: &httpServer{
			router: gofrHTTP.NewRouter(),
			port:   port,
		},
		container: c,
		Config: config.NewMockConfig(map[string]string{
			"REQUEST_TIMEOUT":       "5",
			"SHUTDOWN_GRACE_PERIOD": "1s",
		}),
	}

	app.QUERY("/guarded", func(_ *Context) (any, error) {
		return "ok", nil
	})

	go app.Run()

	base := fmt.Sprintf("http://localhost:%d", port)
	testutil.WaitForHTTPServer(t, base)

	netClient := &http.Client{Timeout: 500 * time.Millisecond}

	tests := []struct {
		desc            string
		path            string
		contentType     string
		body            string
		wantStatus      int
		wantAcceptQuery bool
	}{
		{
			desc:        "valid JSON body reaches the handler",
			path:        "/guarded",
			contentType: "application/json",
			body:        `{}`,
			wantStatus:  http.StatusOK,
		},
		{
			desc:       "missing Content-Type is rejected before the handler (guard wired)",
			path:       "/guarded",
			body:       `{}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			desc:            "unsupported Content-Type is rejected with Accept-Query header (RFC 10008 §3.1)",
			path:            "/guarded",
			contentType:     "text/plain",
			body:            "hello",
			wantStatus:      http.StatusUnsupportedMediaType,
			wantAcceptQuery: true,
		},
		{
			desc:        "QUERY to an unregistered path is 404, not 400/415 (guard not on catch-all)",
			path:        "/no-such-route",
			contentType: "application/json",
			body:        `{}`,
			wantStatus:  http.StatusNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			req, _ := http.NewRequestWithContext(t.Context(), MethodQuery,
				base+tc.path, strings.NewReader(tc.body))
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}

			resp, err := netClient.Do(req)
			require.NoError(t, err)

			acceptQuery := resp.Header.Get("Accept-Query")

			resp.Body.Close()

			assert.Equal(t, tc.wantStatus, resp.StatusCode)

			if tc.wantAcceptQuery {
				// Advertised set must be exactly the media types the guard would
				// have accepted, so a client cannot ask for a type Bind refuses.
				assert.Equal(t, gofrHTTP.AcceptedQueryMediaTypes(), acceptQuery,
					"415 must carry Accept-Query listing the accepted media types (RFC 10008 §3.1)")
			} else {
				assert.Empty(t, acceptQuery, "Accept-Query is only advertised on 415, not on %d", resp.StatusCode)
			}
		})
	}
}

func TestApp_startSubscriptions(t *testing.T) {
	tests := []struct {
		desc       string
		topics     []string
		setupMocks func(l *container.MockLogger)
	}{
		{
			desc:       "no subscriptions returns immediately",
			topics:     nil,
			setupMocks: func(*container.MockLogger) {},
		},
		{
			desc:   "every subscriber runs until the context is canceled",
			topics: []string{"orders", "payments"},
			setupMocks: func(l *container.MockLogger) {
				l.EXPECT().Infof("shutting down subscriber for topic %s", "orders")
				l.EXPECT().Infof("shutting down subscriber for topic %s", "payments")
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			logger := container.NewMockLogger(gomock.NewController(t))
			tc.setupMocks(logger)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			c := &container.Container{Logger: logger, PubSub: &cancelingSubscriber{cancel: cancel}}
			a := &App{container: c, subscriptionManager: newSubscriptionManager(c)}

			for _, topic := range tc.topics {
				a.subscriptionManager.subscriptions[topic] = func(*Context) error { return nil }
			}

			require.NoError(t, a.startSubscriptions(ctx))
		})
	}
}

func TestApp_HTTPRegistrationOnBlockedPort(t *testing.T) {
	tests := []struct {
		desc     string
		register func(a *App)
	}{
		{
			desc:     "graphql query",
			register: func(a *App) { a.GraphQLQuery("hello", func(*Context) (any, error) { return nil, nil }) },
		},
		{
			desc:     "graphql mutation",
			register: func(a *App) { a.GraphQLMutation("create", func(*Context) (any, error) { return nil, nil }) },
		},
		{
			desc:     "static files",
			register: func(a *App) { a.AddStaticFiles("/static", "./does-not-exist") },
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			// Occupy a port so isPortAvailable reports it as blocked.
			listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
			require.NoError(t, err)

			defer listener.Close()

			port := listener.Addr().(*net.TCPAddr).Port

			c, mocks := container.NewMockContainer(t)
			mocks.Metrics.EXPECT().NewCounter(gomock.Any(), gomock.Any()).AnyTimes()
			mocks.Metrics.EXPECT().NewHistogram(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

			logger := container.NewMockLogger(gomock.NewController(t))
			// The gomock controller fails the test unless Fatalf is called exactly once with the blocked port.
			logger.EXPECT().Fatalf("http port %d is blocked or unreachable", port)
			// A real Fatalf exits the process; the mocked one returns, so whatever runs after it is not asserted.
			logger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()
			c.Logger = logger

			a := &App{container: c, httpServer: &httpServer{port: port, staticFiles: map[string]string{}}}

			tc.register(a)
		})
	}
}

// Test_HTTPMethodNotAllowed_OptionsListedOnce covers a path that lists OPTIONS itself. App has no
// OPTIONS verb, so registering on the router is the one way that happens, and the catch-all must
// not add a second one.
func Test_HTTPMethodNotAllowed_OptionsListedOnce(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()
	app.GET("/preflighted", func(*Context) (any, error) { return "ok", nil })
	app.httpServer.router.Add(http.MethodOptions, "/preflighted", http.NotFoundHandler())

	app.httpServerSetup()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/preflighted", http.NoBody)
	w := httptest.NewRecorder()

	app.httpServer.router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
	assert.Equal(t, "GET, HEAD, OPTIONS", w.Header().Get("Allow"))
}

func Test_HTTPHEAD(t *testing.T) {
	for _, matcher := range []string{gofrHTTP.MatcherMux, gofrHTTP.MatcherTrie} {
		t.Run(matcher, func(t *testing.T) {
			testutil.NewServerConfigs(t)
			t.Setenv(gofrHTTP.RouterEnvVar, matcher)

			app := New()
			app.GET("/users/{id}", func(c *Context) (any, error) {
				return response.Response{Data: c.PathParam("id"), Headers: map[string]string{"ETag": `"user-42"`}}, nil
			})
			app.GET("/failure", func(*Context) (any, error) { return nil, gofrHTTP.ErrorEntityNotFound{} })
			app.POST("/post-only", func(*Context) (any, error) { return "created", nil })

			const staticPath = "/static"

			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "index.html"), []byte("static content"), 0600))
			app.AddStaticFiles(staticPath, dir)
			app.httpServerSetup()

			server := httptest.NewServer(app.httpServer.router)
			defer server.Close()

			tests := []struct {
				path   string
				status int
			}{
				{"/users/42", http.StatusOK},
				{"/.well-known/alive", http.StatusOK},
				{"/.well-known/health", http.StatusOK},
				{"/failure", http.StatusNotFound},
				{"/missing", http.StatusNotFound},
				{"/post-only", http.StatusMethodNotAllowed},
				{staticPath, http.StatusOK},
				{"/static/missing", http.StatusNotFound},
			}

			for _, tc := range tests {
				t.Run(tc.path, func(t *testing.T) {
					assertHTTPHEAD(t, server, tc.path, tc.status)
				})
			}

			app.AddReadinessCheck(func(*Context) error { return errFrameworkChecks }, ReplaceFrameworkChecks())
			t.Run("not ready", func(t *testing.T) {
				assertHTTPHEAD(t, server, "/.well-known/health", http.StatusServiceUnavailable)
			})
		})
	}
}

func assertHTTPHEAD(t *testing.T, server *httptest.Server, path string, status int) {
	t.Helper()

	var getHeader http.Header

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, http.NoBody)
		require.NoError(t, err)
		req.Header.Set("Origin", "https://example.com")

		res, err := server.Client().Do(req)
		require.NoError(t, err)

		body, err := io.ReadAll(res.Body)
		closeErr := res.Body.Close()

		require.NoError(t, err)
		require.NoError(t, closeErr)
		assert.Equal(t, status, res.StatusCode, "%s %s", method, path)
		assert.Equal(t, "*", res.Header.Get("Access-Control-Allow-Origin"))
		assert.Contains(t, res.Header.Get("Access-Control-Allow-Methods"), http.MethodHead)
		assert.NotEmpty(t, res.Header.Get("X-Correlation-ID"))

		if method == http.MethodGet {
			getHeader = res.Header

			assert.NotEmpty(t, body)

			continue
		}

		assert.Empty(t, body, "HEAD must not transmit a response body")

		for _, header := range []string{"Content-Type", "Content-Length", "ETag", "Last-Modified", "Allow"} {
			assert.Equal(t, getHeader.Get(header), res.Header.Get(header), header)
		}
	}
}

func Test_HTTPHEAD_SubrouterRBAC(t *testing.T) {
	for _, matcher := range []string{gofrHTTP.MatcherMux, gofrHTTP.MatcherTrie} {
		t.Run(matcher, func(t *testing.T) {
			testutil.NewServerConfigs(t)
			t.Setenv(gofrHTTP.RouterEnvVar, matcher)

			app := New()
			sub := app.httpServer.router.PathPrefix("/api").Subrouter()
			sub.MethodNotAllowedHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusMethodNotAllowed)
			})
			sub.Handle("/users", handler{
				function:  func(*Context) (any, error) { return "GET secret", nil },
				container: app.container,
			}).Methods(http.MethodGet, http.MethodHead)

			const rbacConfig = `{"roleHeader":"X-User-Role","roles":[{"name":"reader","permissions":["users:read"]}],` +
				`"endpoints":[{"path":"/api/users","methods":["GET"],"requiredPermissions":["users:read"]},` +
				`{"path":"/api/users","methods":["HEAD"],"public":true}]}`

			require.NoError(t, app.EnableRBAC(writeRBACConfig(t, t.TempDir(), "rbac.json", rbacConfig)))
			app.httpServerSetup()

			for _, tc := range []struct {
				method, role string
				status       int
			}{
				{http.MethodGet, "", http.StatusUnauthorized},
				{http.MethodHead, "", http.StatusUnauthorized},
				{http.MethodHead, "reader", http.StatusOK},
				{http.MethodPost, "", http.StatusMethodNotAllowed},
			} {
				req := httptest.NewRequestWithContext(t.Context(), tc.method, "/api/users", http.NoBody)
				req.Header.Set("X-User-Role", tc.role)

				rec := httptest.NewRecorder()
				app.httpServer.router.ServeHTTP(rec, req)

				assert.Equal(t, tc.status, rec.Code, "%s role=%q", tc.method, tc.role)

				if tc.status == http.StatusOK {
					assert.JSONEq(t, `{"data":"GET secret"}`, rec.Body.String())
				} else {
					assert.NotContains(t, rec.Body.String(), "GET secret")
				}
			}
		})
	}
}

func Test_HTTPHEAD_RBACPolicy(t *testing.T) {
	tests := []struct {
		name      string
		publicGET bool
		role      string
		status    int
	}{
		{"public HEAD rule cannot bypass GET policy", false, "", http.StatusUnauthorized},
		{"HEAD permission does not grant GET access", false, "head", http.StatusForbidden},
		{"GET permission authorizes HEAD", false, "get", http.StatusOK},
		{"public GET rule authorizes HEAD", true, "", http.StatusOK},
	}

	for _, matcher := range []string{gofrHTTP.MatcherMux, gofrHTTP.MatcherTrie} {
		for _, tc := range tests {
			t.Run(matcher+"/"+tc.name, func(t *testing.T) {
				testutil.NewServerConfigs(t)
				t.Setenv(gofrHTTP.RouterEnvVar, matcher)

				app := New()
				app.GET("/users", func(*Context) (any, error) {
					return response.Response{Data: "GET secret", Headers: map[string]string{"X-Handler": "GET"}}, nil
				})

				getRule, headRule := `"requiredPermissions":["get:read"]`, `"public":true`
				if tc.publicGET {
					getRule, headRule = `"public":true`, `"requiredPermissions":["head:read"]`
				}

				rbacConfig := fmt.Sprintf(`{"roleHeader":"X-User-Role","roles":[`+
					`{"name":"get","permissions":["get:read"]},{"name":"head","permissions":["head:read"]}],`+
					`"endpoints":[{"path":"/users","methods":["GET"],%s},{"path":"/users","methods":["HEAD"],%s}]}`,
					getRule, headRule)
				require.NoError(t, app.EnableRBAC(writeRBACConfig(t, t.TempDir(), "rbac.json", rbacConfig)))
				app.httpServerSetup()

				req := httptest.NewRequestWithContext(t.Context(), http.MethodHead, "/users", http.NoBody)
				req.Header.Set("X-User-Role", tc.role)

				rec := httptest.NewRecorder()
				app.httpServer.router.ServeHTTP(rec, req)

				assert.Equal(t, tc.status, rec.Code)

				if tc.status == http.StatusOK {
					assert.Equal(t, "GET", rec.Header().Get("X-Handler"))
				} else {
					assert.Empty(t, rec.Header().Get("X-Handler"))
				}
			})
		}
	}
}

// Test_HTTPMethodNotAllowed_And_NotFound covers #3853 through the app's real router, middleware
// chain included. Both matchers reach the catch-all for a 404/405, so both must answer identically.
// The default mux matcher builds its route index on the first unmatched request; GOFR_ROUTER=trie
// builds it up front. An earlier revision diverged here, so each matcher is driven end to end.
func Test_HTTPMethodNotAllowed_And_NotFound(t *testing.T) {
	testutil.NewServerConfigs(t)

	for _, matcher := range []struct {
		name string
		env  string
	}{
		{"default mux matcher", ""},
		{"trie matcher", "trie"},
	} {
		t.Run(matcher.name, func(t *testing.T) {
			assertMethodNotAllowedMatrix(t, matcher.env)
		})
	}
}

// assertMethodNotAllowedMatrix drives the #3853 behavior end to end under one route matcher: a wrong
// method on a registered path is a 405 naming the methods the path takes; an unregistered path stays
// a 404.
//
// The CORS and X-Correlation-ID headers and the request-log line are asserted on every row because
// they are what a 404 or 405 served outside the middleware chain loses: answered from mux's
// NotFoundHandler/MethodNotAllowedHandler, the CORS preflight to a GET-only path became a 405 with
// no CORS headers, and neither response was logged, traced or measured.
type methodNotAllowedCase struct {
	name          string
	method        string
	path          string
	expectedCode  int
	expectedAllow string
	expectedBody  string
}

// methodNotAllowedCases is the request matrix assertMethodNotAllowedMatrix drives through the real
// router. The app it runs against registers GET /thing, POST+PUT /multi, and DELETE /items/{id}.
func methodNotAllowedCases() []methodNotAllowedCase {
	return []methodNotAllowedCase{
		{"GET registered route returns 200", http.MethodGet, "/thing", http.StatusOK, "", `{"data":"ok"}`},
		{
			"POST on GET-only route returns 405 with Allow header", http.MethodPost, "/thing",
			http.StatusMethodNotAllowed, "GET, HEAD, OPTIONS", `{"error":{"message":"method not allowed"}}`,
		},
		{
			"DELETE on GET-only route returns 405 with Allow header", http.MethodDelete, "/thing",
			http.StatusMethodNotAllowed, "GET, HEAD, OPTIONS", `{"error":{"message":"method not allowed"}}`,
		},
		{
			// Direct recorder tests retain the GET-equivalent body. Test_HTTPHEAD checks the wire.
			"HEAD on GET-only route returns 200", http.MethodHead, "/thing",
			http.StatusOK, "", `{"data":"ok"}`,
		},
		{
			"GET on multi-method route returns 405 with the methods sorted", http.MethodGet, "/multi",
			http.StatusMethodNotAllowed, "OPTIONS, POST, PUT", `{"error":{"message":"method not allowed"}}`,
		},
		{
			"path parameter route returns 405 for its concrete path", http.MethodGet, "/items/42",
			http.StatusMethodNotAllowed, "DELETE, OPTIONS", `{"error":{"message":"method not allowed"}}`,
		},
		{
			"GET on unregistered route returns 404", http.MethodGet, "/unregistered",
			http.StatusNotFound, "", `{"error":{"message":"route not registered"}}`,
		},
		{
			"POST on unregistered route returns 404", http.MethodPost, "/unregistered",
			http.StatusNotFound, "", `{"error":{"message":"route not registered"}}`,
		},
		{
			// The preflight a browser sends before a cross-origin POST. CORS answers it before any
			// route handler, so it must never reach the 405.
			"CORS preflight on GET-only route is answered by CORS", http.MethodOptions, "/thing",
			http.StatusOK, "", "",
		},
	}
}

func assertMethodNotAllowedMatrix(t *testing.T, matcherEnv string) {
	t.Helper()
	t.Setenv("GOFR_ROUTER", matcherEnv)

	tests := methodNotAllowedCases()

	type result struct {
		code          int
		allow, body   string
		cors, traceID string
	}

	results := make([]result, len(tests))

	// The logger captures os.Stdout when it is created, so the app is built inside the capture.
	logs := testutil.StdoutOutputForFunc(func() {
		app := New()
		app.GET("/thing", func(*Context) (any, error) { return "ok", nil })
		app.POST("/multi", func(*Context) (any, error) { return "multi-post", nil })
		app.PUT("/multi", func(*Context) (any, error) { return "multi-put", nil })
		app.DELETE("/items/{id}", func(*Context) (any, error) { return nil, nil })

		app.httpServerSetup()

		for i, tc := range tests {
			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, http.NoBody)
			req.Header.Set("Origin", "https://example.com")

			if tc.method == http.MethodOptions {
				req.Header.Set("Access-Control-Request-Method", http.MethodGet)
			}

			w := httptest.NewRecorder()
			app.httpServer.router.ServeHTTP(w, req)

			results[i] = result{
				code:    w.Code,
				allow:   w.Header().Get("Allow"),
				body:    w.Body.String(),
				cors:    w.Header().Get("Access-Control-Allow-Origin"),
				traceID: w.Header().Get("X-Correlation-ID"),
			}
		}
	})

	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := results[i]

			assert.Equal(t, tc.expectedCode, got.code)
			assert.Equal(t, tc.expectedAllow, got.allow)

			if tc.expectedBody != "" {
				assert.JSONEq(t, tc.expectedBody, got.body)
			}

			assert.Equal(t, "*", got.cors, "CORS middleware did not run")
			assert.NotEmpty(t, got.traceID, "Tracer/Logging middleware did not run")
		})
	}

	assert.Contains(t, logs, `"response":405`, "a 405 was not access-logged")
	assert.Contains(t, logs, `"response":404`, "a 404 was not access-logged")
}

// rbacGuardingAdmin guards GET /admin and its implicit HEAD with a permission, so other methods
// are (method, path) pairs RBAC does not enforce.
const rbacGuardingAdmin = `{"roleHeader":"X-User-Role",` +
	`"roles":[{"name":"admin","permissions":["admin:read"]}],` +
	`"endpoints":[{"path":"/admin","methods":["GET"],"requiredPermissions":["admin:read"]}]}`

// Test_HTTPMethodNotAllowed_UnderRBAC pins the by-design interaction between RBAC and the 405
// catch-all. HEAD fallback uses GET's policy; other unconfigured methods pass through to route
// matching by design. A wrong method on an RBAC-guarded path is answered by the catch-all
// exactly as on any other registered path: 405 with an Allow header. RBAC governs authorization,
// not path concealment -- a caller refused the guarded method already learns the path exists
// from the 401, and the 405 adds no authorization bypass.
func Test_HTTPMethodNotAllowed_UnderRBAC(t *testing.T) {
	testutil.NewServerConfigs(t)

	path := writeRBACConfig(t, t.TempDir(), "rbac.json", rbacGuardingAdmin)

	tests := []struct {
		name          string
		method        string
		path          string
		role          string
		expectedCode  int
		expectedAllow string
	}{
		{"the guarded method unauthenticated is denied", http.MethodGet, "/admin", "", http.StatusUnauthorized, ""},
		{"HEAD inherits GET authorization", http.MethodHead, "/admin", "", http.StatusUnauthorized, ""},
		{"authorized HEAD reaches the GET handler", http.MethodHead, "/admin", "admin", http.StatusOK, ""},
		{
			"a wrong method on the guarded path is 405 with Allow", http.MethodPost, "/admin", "",
			http.StatusMethodNotAllowed, "GET, HEAD, OPTIONS",
		},
		{"an unregistered path is 404", http.MethodPost, "/nope", "", http.StatusNotFound, ""},
	}

	type result struct {
		code  int
		allow string
	}

	results := make([]result, len(tests))

	// The logger captures os.Stdout when it is created, so the app is built inside the capture.
	testutil.StdoutOutputForFunc(func() {
		app := New()
		app.GET("/admin", func(*Context) (any, error) { return "secret", nil })
		require.NoError(t, app.EnableRBAC(path))

		app.httpServerSetup()

		for i, tc := range tests {
			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, http.NoBody)
			req.Header.Set("X-User-Role", tc.role)

			w := httptest.NewRecorder()
			app.httpServer.router.ServeHTTP(w, req)

			results[i] = result{code: w.Code, allow: w.Header().Get("Allow")}
		}
	})

	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expectedCode, results[i].code)
			assert.Equal(t, tc.expectedAllow, results[i].allow)
		})
	}
}
