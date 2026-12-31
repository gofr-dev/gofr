package gofr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gofr.dev/pkg/gofr/ai"
	"gofr.dev/pkg/gofr/ai/mcp"
	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/container"
	gofrHTTP "gofr.dev/pkg/gofr/http"
	"gofr.dev/pkg/gofr/http/response"
	"gofr.dev/pkg/gofr/testutil"
)

// errMCPClientGone is returned by mcpFailingWriter to simulate a dropped MCP client.
var errMCPClientGone = errors.New("client went away")

// mcpFailingWriter delegates headers and status to the embedded recorder but fails every body write.
type mcpFailingWriter struct {
	*httptest.ResponseRecorder
}

func (*mcpFailingWriter) Write([]byte) (int, error) { return 0, errMCPClientGone }

func testRouterTools(t *testing.T, exclude ...string) (*App, *routerTools) {
	t.Helper()
	testutil.NewServerConfigs(t)

	app := New()
	ex := make(map[string]bool)

	for _, e := range exclude {
		ex[e] = true
	}

	return app, &routerTools{app: app, cfg: &mcpConfig{exclude: ex}}
}

func toolNames(specs []ai.ToolSpec) []string {
	names := make([]string, len(specs))
	for i, s := range specs {
		names[i] = s.Name
	}

	return names
}

func TestRouterTools_List_ReadOnlyByDefault(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/items", func(*Context) (any, error) { return nil, nil })
	app.POST("/items", func(*Context) (any, error) { return nil, nil })

	names := toolNames(rt.List())
	assert.Contains(t, names, "get_items")
	assert.NotContains(t, names, "post_items", "write handlers are not exposed by default")
}

func TestRouterTools_List_Excludes(t *testing.T) {
	app, rt := testRouterTools(t, "/secret")
	app.GET("/secret", func(*Context) (any, error) { return nil, nil })
	app.GET("/public", func(*Context) (any, error) { return nil, nil })

	names := toolNames(rt.List())
	assert.NotContains(t, names, "get_secret")
	assert.Contains(t, names, "get_public")
}

func TestRouterTools_List_ReadOnlyAccess(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/items", func(*Context) (any, error) { return nil, nil })

	specs := rt.List()
	require.Len(t, specs, 1)
	assert.Equal(t, ai.ReadOnly, specs[0].Access)
}

func TestRouterTools_ImplicitHEADExcluded(t *testing.T) {
	for _, matcher := range []string{gofrHTTP.MatcherMux, gofrHTTP.MatcherTrie} {
		t.Run(matcher, func(t *testing.T) {
			t.Setenv(gofrHTTP.RouterEnvVar, matcher)

			app, rt := testRouterTools(t)
			app.GET("/items", func(*Context) (any, error) { return "GET", nil })
			assert.Equal(t, []string{"get_items"}, toolNames(rt.List()))

			_, err := rt.Call(t.Context(), "head_items", nil)
			require.ErrorIs(t, err, ai.ErrToolNotFound)

			// A separately registered HEAD-only route remains eligible for discovery.
			app.add(http.MethodHead, "/probe", func(*Context) (any, error) { return "HEAD", nil })
			assert.ElementsMatch(t, []string{"get_items", "head_probe"}, toolNames(rt.List()))

			result, err := rt.Call(t.Context(), "head_probe", nil)
			require.NoError(t, err)
			data, err := result.JSON()
			require.NoError(t, err)
			assert.JSONEq(t, `{"data":"HEAD"}`, string(data))
		})
	}
}

func TestRouterTools_Call_DispatchesThroughRouter(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/ping", func(*Context) (any, error) { return "pong", nil })

	res, err := rt.Call(t.Context(), "get_ping", nil)
	require.NoError(t, err)

	body, err := res.JSON()
	require.NoError(t, err)
	assert.Contains(t, string(body), "pong")
}

func TestRouterTools_Call_PathParam(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/echo/{id}", func(c *Context) (any, error) { return c.PathParam("id"), nil })

	res, err := rt.Call(t.Context(), "get_echo_id", json.RawMessage(`{"id":"42"}`))
	require.NoError(t, err)

	body, _ := res.JSON()
	assert.Contains(t, string(body), "42")
}

func TestRouterTools_Call_QueryParam(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/search", func(c *Context) (any, error) { return c.Param("q"), nil })

	res, err := rt.Call(t.Context(), "get_search", json.RawMessage(`{"q":"gofr"}`))
	require.NoError(t, err)

	body, _ := res.JSON()
	assert.Contains(t, string(body), "gofr")
}

// An array argument to a read tool must arrive as repeated query values so ctx.Params returns each.
func TestRouterTools_Call_ArrayQueryParam(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/search", func(c *Context) (any, error) { return c.Params("tag"), nil })

	res, err := rt.Call(t.Context(), "get_search", json.RawMessage(`{"tag":["a","b","c"]}`))
	require.NoError(t, err)

	body, _ := res.JSON()
	assert.Contains(t, string(body), `["a","b","c"]`)
}

func TestRouterTools_Call_UnknownTool(t *testing.T) {
	_, rt := testRouterTools(t)

	_, err := rt.Call(t.Context(), "get_missing", nil)
	require.ErrorIs(t, err, ai.ErrToolNotFound)
}

func TestRouterTools_Call_PropagatesAuthHeader(t *testing.T) {
	app, rt := testRouterTools(t)

	var gotAuth string

	app.UseMiddleware(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			next.ServeHTTP(w, r)
		})
	})
	app.GET("/secure", func(*Context) (any, error) { return "ok", nil })

	ctx := mcp.WithHeaders(t.Context(), http.Header{"Authorization": []string{"Bearer tok-123"}})

	_, err := rt.Call(ctx, "get_secure", nil)
	require.NoError(t, err)
	assert.Equal(t, "Bearer tok-123", gotAuth, "the caller's auth header reaches the dispatched handler")
}

// Gating must hold at Call time, not only in List — a guessed write-tool name must not dispatch,
// since write handlers are never exposed.
func TestRouterTools_Call_WriteToolAlwaysRejected(t *testing.T) {
	app, rt := testRouterTools(t)
	app.POST("/orders", func(*Context) (any, error) { return "made", nil })

	_, err := rt.Call(t.Context(), "post_orders", json.RawMessage(`{}`))
	require.ErrorIs(t, err, ai.ErrToolNotFound)
}

func TestRouterTools_Call_ExcludedRejected(t *testing.T) {
	app, rt := testRouterTools(t, "/secret")
	app.GET("/secret", func(*Context) (any, error) { return "shh", nil })

	_, err := rt.Call(t.Context(), "get_secret", nil)
	require.ErrorIs(t, err, ai.ErrToolNotFound)
}

func TestRouterTools_Call_WellKnownRejected(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/.well-known/secret", func(*Context) (any, error) { return "shh", nil })

	_, err := rt.Call(t.Context(), toolName(http.MethodGet, "/.well-known/secret"), nil)
	require.ErrorIs(t, err, ai.ErrToolNotFound)
}

// A path parameter that could break out of its segment is rejected, so an allowed tool cannot be
// steered into another route. Regression test for the MCP path-traversal fix.
func TestRouterTools_Call_PathTraversalRejected(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/public/{id}", func(c *Context) (any, error) { return c.PathParam("id"), nil })

	for _, bad := range []string{"../secret", "a/b", "..", ".", "a/../b", ""} {
		_, err := rt.Call(t.Context(), "get_public_id", json.RawMessage(fmt.Sprintf(`{"id":%q}`, bad)))
		require.ErrorIsf(t, err, errUnsafePathParam, "value %q must be rejected", bad)
	}

	// A normal segment value still resolves.
	res, err := rt.Call(t.Context(), "get_public_id", json.RawMessage(`{"id":"WIDGET-1"}`))
	require.NoError(t, err)

	body, _ := res.JSON()
	assert.Contains(t, string(body), "WIDGET-1")
}

// The framework-registered favicon route is never exposed as an agent tool.
func TestRouterTools_List_ExcludesFavicon(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/favicon.ico", func(*Context) (any, error) { return nil, nil })
	app.GET("/items", func(*Context) (any, error) { return nil, nil })

	names := toolNames(rt.List())
	assert.NotContains(t, names, "get_favicon.ico")
	assert.Contains(t, names, "get_items")
}

func TestRouterTools_Call_AuthRequiredWithoutHeaderFails(t *testing.T) {
	app, rt := testRouterTools(t)

	app.UseMiddleware(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "" {
				w.WriteHeader(http.StatusUnauthorized)

				return
			}

			next.ServeHTTP(w, r)
		})
	})
	app.GET("/secure", func(*Context) (any, error) { return "ok", nil })

	_, err := rt.Call(t.Context(), "get_secure", nil) // no auth header in context
	require.ErrorIs(t, err, errToolStatus)
}

func TestFilteredTools_OnlyIntersects(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/a", func(*Context) (any, error) { return nil, nil })
	app.GET("/b", func(*Context) (any, error) { return nil, nil })

	// Chaining Only must narrow, never re-expose a name dropped by the first filter.
	narrowed := rt.Only("get_a").Only("get_b")
	assert.Empty(t, narrowed.List())
}

func TestRouterTools_Only(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/a", func(*Context) (any, error) { return nil, nil })
	app.GET("/b", func(*Context) (any, error) { return nil, nil })

	only := rt.Only("get_a")
	assert.Equal(t, []string{"get_a"}, toolNames(only.List()))

	_, err := only.Call(t.Context(), "get_a", nil) // whitelisted -> dispatches
	require.NoError(t, err)

	_, err = only.Call(t.Context(), "get_b", nil) // not whitelisted -> rejected
	require.ErrorIs(t, err, ai.ErrToolNotFound)
}

// EnableMCP may be called before routes are registered: tools are discovered lazily, so a route
// added afterwards is still exposed. This guards against a regression to eager route snapshotting.
func TestEnableMCP_BeforeRoutesStillExposesThem(t *testing.T) {
	testutil.NewServerConfigs(t)
	t.Setenv("MCP_PORT", "0")

	app := New()
	app.AddLLM(&testLLM{})
	app.EnableMCP() // called first, before any route exists

	app.GET("/late", func(*Context) (any, error) { return nil, nil })

	tools := app.container.LLM().Tools()
	assert.Contains(t, toolNames(tools.List()), "get_late",
		"a route registered after EnableMCP is still discovered")
}

func TestEnableMCP_WithExcludedRoutesOption(t *testing.T) {
	testutil.NewServerConfigs(t)
	t.Setenv("MCP_PORT", "0")

	app := New()
	app.AddLLM(&testLLM{})
	app.GET("/secret", func(*Context) (any, error) { return nil, nil })
	app.GET("/public", func(*Context) (any, error) { return nil, nil })
	app.EnableMCP(WithExcludedRoutes("/secret"))

	names := toolNames(app.container.LLM().Tools().List())
	assert.NotContains(t, names, "get_secret")
	assert.Contains(t, names, "get_public")
}

func TestEnableMCP_ExposesToolsViaLLM(t *testing.T) {
	testutil.NewServerConfigs(t)
	t.Setenv("MCP_PORT", "0") // disable the network server; in-process tools still work

	app := New()
	app.GET("/ping", func(*Context) (any, error) { return "pong", nil })
	app.AddLLM(&testLLM{})
	app.EnableMCP()

	assert.Nil(t, app.mcpServer, "MCP_PORT=0 disables the server")

	tools := app.container.LLM().Tools()
	assert.Contains(t, toolNames(tools.List()), "get_ping")
}

func TestEnableMCP_ServerConfigured(t *testing.T) {
	testutil.NewServerConfigs(t) // provides a free HTTP port; MCP_PORT is left unset

	app := New()
	app.GET("/ping", func(*Context) (any, error) { return "pong", nil })
	app.EnableMCP()

	// The assertion pins the default port, so this test cannot be handed a free one. That is only
	// safe because EnableMCP does no network I/O: whether 8200 happens to be occupied on the machine
	// running the suite is now irrelevant to the outcome.
	require.NotNil(t, app.mcpServer, "EnableMCP configures the server from config alone")
	assert.Equal(t, defaultMCPPort, app.mcpServer.port)
}

// TestEnableMCP_OccupiedPortStillConfigures is the regression test for the process exit.
//
// EnableMCP used to probe the port and call Logger.Fatalf when something held it, and that Fatalf
// calls os.Exit(1) — from library code, during setup. Any service whose MCP port was taken died at
// startup instead of serving, and in the test suite it killed the test binary mid-run, reporting
// every remaining test in the package as failed with nothing to identify the culprit.
func TestEnableMCP_OccupiedPortStillConfigures(t *testing.T) {
	testutil.NewServerConfigs(t)

	// A real listener, so the port is genuinely unavailable rather than assumed to be.
	occupied, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	t.Cleanup(func() { _ = occupied.Close() })

	port := occupied.Addr().(*net.TCPAddr).Port
	t.Setenv("MCP_PORT", strconv.Itoa(port))

	app := New()
	app.GET("/ping", func(*Context) (any, error) { return "pong", nil })

	// Reaching the next line at all is the assertion: before the fix, this call exited the process.
	app.EnableMCP()

	require.NotNil(t, app.mcpServer, "an occupied port must not prevent configuration")
	assert.Equal(t, port, app.mcpServer.port)
}

// TestBindMCPServer_OccupiedPortAbortsStartup covers the other half of the policy: EnableMCP was
// called, so MCP was asked for, and a port that cannot be claimed has to stop the run rather than
// leave the service up without the transport it was configured to expose.
//
// The abort is a false return, not an os.Exit, so Run unwinds like a failed OnStart hook.
func TestBindMCPServer_OccupiedPortAbortsStartup(t *testing.T) {
	testutil.NewServerConfigs(t)

	occupied, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	t.Cleanup(func() { _ = occupied.Close() })

	port := occupied.Addr().(*net.TCPAddr).Port
	t.Setenv("MCP_PORT", strconv.Itoa(port))

	var proceed startupOutcome

	// ERROR goes to the logger's errorOut, which is os.Stderr — and the logger captures it at
	// construction, so the app has to be built inside the capture.
	logs := testutil.StderrOutputForFunc(func() {
		app := New()
		app.GET("/ping", func(*Context) (any, error) { return "pong", nil })
		app.EnableMCP()

		proceed = app.bindMCPServer(t.Context())
	})

	assert.Equal(t, startupFailed, proceed, "startup must not continue when the MCP port cannot be claimed")
	assert.Contains(t, logs, "MCP server cannot start on port")
	// Deliberately not asserting the OS error text: Windows words EADDRINUSE differently
	// ("Only one usage of each socket address..."), and the framework's own remedy is the part of
	// the message this test is actually about.
	assert.Contains(t, logs, fmt.Sprintf("port %d", port))
	// The message has to be actionable: a bare error leaves the operator guessing at the remedy.
	assert.Contains(t, logs, "MCP_PORT=0")
}

// TestBindMCPServer_FreePortProceeds is the counterpart, and also pins that bind actually claims the
// port rather than reporting on it: the address must be occupied afterwards.
func TestBindMCPServer_FreePortProceeds(t *testing.T) {
	testutil.NewServerConfigs(t)
	t.Setenv("MCP_PORT", strconv.Itoa(testutil.GetFreePort(t)))

	app := New()
	app.GET("/ping", func(*Context) (any, error) { return "pong", nil })
	app.EnableMCP()

	require.Equal(t, startupOK, app.bindMCPServer(t.Context()))
	require.NotNil(t, app.mcpServer.listener)

	t.Cleanup(func() { _ = app.mcpServer.listener.Close() })

	// A second bind of the same port must now fail, which is only true if the first one took it.
	_, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp",
		fmt.Sprintf("127.0.0.1:%d", app.mcpServer.port))
	require.Error(t, err, "bind must claim the port, not merely check it")
}

// TestBindMCPServer_NoServerIsNotAFailure — MCP_PORT=0, or EnableMCP never called, leaves no server
// to bind, and that must not be mistaken for a startup failure.
func TestBindMCPServer_NoServerIsNotAFailure(t *testing.T) {
	testutil.NewServerConfigs(t)
	t.Setenv("MCP_PORT", "0")

	app := New()
	app.EnableMCP()

	require.Nil(t, app.mcpServer)
	assert.Equal(t, startupOK, app.bindMCPServer(t.Context()))
}

// TestMCPServer_Run_ServesOnTheBoundListener pins that Run serves the listener bind claimed, rather
// than binding a second time from the address.
func TestMCPServer_Run_ServesOnTheBoundListener(t *testing.T) {
	m := newMCPServer(testutil.GetFreePort(t), http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("mcp-up")) }))

	require.NoError(t, m.bind(t.Context()))

	done := make(chan struct{})

	go func() {
		defer close(done)

		m.Run(container.NewContainer(config.NewMockConfig(map[string]string{"LOG_LEVEL": "ERROR"})))
	}()

	require.Eventually(t, func() bool {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", m.port)) //nolint:noctx // readiness probe
		if err != nil {
			return false
		}

		defer resp.Body.Close()

		body, _ := io.ReadAll(resp.Body)

		return string(body) == "mcp-up"
	}, 5*time.Second, 20*time.Millisecond)

	require.NoError(t, m.Shutdown(t.Context()))

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("Run did not return after Shutdown; startMCPServer would hang on the waitgroup")
	}
}

// TestMCPServer_ShutdownBeforeRunReleasesTheListener pins the window between bind and Run. Run
// assigns srv on the serve goroutine, so a shutdown that lands after bind but before that assignment
// finds no server to stop. If Shutdown treated that as nothing to do, the listener bind claimed would
// stay open, Run would go on to Serve it with nothing left to close it, and startMCPServer's
// waitgroup would never return.
func TestMCPServer_ShutdownBeforeRunReleasesTheListener(t *testing.T) {
	m := newMCPServer(testutil.GetFreePort(t), http.NotFoundHandler())

	require.NoError(t, m.bind(t.Context()))
	require.NoError(t, m.Shutdown(t.Context()))

	done := make(chan struct{})

	logs := testutil.StderrOutputForFunc(func() {
		go func() {
			defer close(done)

			m.Run(container.NewContainer(config.NewMockConfig(map[string]string{"LOG_LEVEL": "ERROR"})))
		}()

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Run served after Shutdown; startMCPServer would hang on the waitgroup")
		}
	})

	assert.Empty(t, logs, "a shutdown before Run is not a serving fault and must not be logged as one")

	// The port must be free again: Shutdown released the listener rather than leaving it to Run.
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", fmt.Sprintf("127.0.0.1:%d", m.port))
	if assert.NoError(t, err, "Shutdown before Run left the MCP port bound") {
		_ = l.Close()
	}

	// Shutdown stays safe to call again, as (*App).Shutdown may on the failed-startup path.
	assert.NoError(t, m.Shutdown(t.Context()))
}

// TestMCPServer_Run_WithoutBindRefusesToServe guards the ordering the design depends on. Run is only
// ever reached after bindMCPServer succeeds, so an unbound server reaching it means the sequence in
// (*App).Run was broken — it must say so rather than silently serve nothing or panic.
func TestMCPServer_Run_WithoutBindRefusesToServe(t *testing.T) {
	logs := testutil.StderrOutputForFunc(func() {
		c := container.NewContainer(config.NewMockConfig(map[string]string{"LOG_LEVEL": "ERROR"}))
		newMCPServer(9999, http.NotFoundHandler()).Run(c)
	})

	assert.Contains(t, logs, "was not bound")
}

// EnableMCP wires the container logger into the MCP server, so a failed response write is logged.
func TestEnableMCP_LogsMCPResponseWriteFailure(t *testing.T) {
	testutil.NewServerConfigs(t) // provides a free HTTP port; MCP_PORT defaults to 8200

	logs := testutil.StderrOutputForFunc(func() {
		app := New()
		app.GET("/ping", func(*Context) (any, error) { return "pong", nil })
		app.EnableMCP()

		require.NotNil(t, app.mcpServer)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp",
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		app.mcpServer.handler.ServeHTTP(&mcpFailingWriter{ResponseRecorder: httptest.NewRecorder()}, req)
	})

	assert.Contains(t, logs, "failed to write MCP response")
	assert.Contains(t, logs, errMCPClientGone.Error())
}

func schemaFor(specs []ai.ToolSpec, name string) string {
	for _, s := range specs {
		if s.Name == name {
			return string(s.InputSchema)
		}
	}

	return ""
}

// A route's tool schema describes its path parameters. Only read-only handlers become tools, so
// there is no request body to describe.
func TestToolSchema_PathParamsOnly(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/orders/{id}", func(*Context) (any, error) { return nil, nil })

	schema := schemaFor(rt.List(), "get_orders_id")
	assert.Contains(t, schema, `"id"`)
	assert.Contains(t, schema, `"required":["id"]`)
	assert.NotContains(t, schema, `"item"`)
}

func TestHelpers(t *testing.T) {
	assert.Equal(t, "get_users_id", toolName(http.MethodGet, "/users/{id}"))
	assert.True(t, isReadOnlyMethod(http.MethodGet))
	assert.False(t, isReadOnlyMethod(http.MethodPost))
	assert.Equal(t, []string{"id"}, pathParams("/users/{id:[0-9]+}"))
	assert.Equal(t, "42", scalar(json.RawMessage(`"42"`)))
	assert.Equal(t, "true", scalar(json.RawMessage(`true`)))
}

// TestMCPPort_Resolution covers every branch of mcpPort. The values that matter here are the ones an
// operator actually mistypes: a port with an extra digit, a pasted URL fragment, and the several
// spellings of zero that all mean "off".
func TestMCPPort_Resolution(t *testing.T) {
	tests := []struct {
		name     string
		port     string
		wantPort int
		wantOK   bool
		// wantErr is the sentinel a value that can never be served must report. Run turns it into a
		// refused startup; see TestBindMCPServer_UnservablePortAbortsStartup.
		wantErr error
		// wantLog is matched against stdout for the disable notice (Logf); nothing else here logs,
		// because an unservable value is reported by Run rather than at the parse.
		wantLog string
	}{
		{name: "unset falls back to the default", port: "", wantPort: defaultMCPPort, wantOK: true},
		{name: "explicit port is honored", port: "9310", wantPort: 9310, wantOK: true},
		{name: "max valid port is honored", port: "65535", wantPort: 65535, wantOK: true},
		{name: "min valid port is honored", port: "1", wantPort: 1, wantOK: true},

		// The disable switch, in the spellings that reach a config file. Before the parse-then-compare
		// change these fell through to the default and silently enabled the transport on 8200.
		{name: "zero disables", port: "0", wantLog: "MCP server is disabled"},
		{name: "padded zero disables", port: "00", wantLog: "MCP server is disabled"},
		{name: "signed zero disables", port: "+0", wantLog: "MCP server is disabled"},
		{name: "whitespace around zero disables", port: " 0 ", wantLog: "MCP server is disabled"},

		// Out of range. net.Listen rejects these permanently, so folding to the default would start
		// the service on 8200 -- the port documented as colliding with Vault -- for an operator who
		// typed one digit too many. It is reported as unservable instead.
		{name: "extra digit is unservable", port: "99999", wantErr: errMCPPortOutOfRange},
		{name: "negative is unservable", port: "-1", wantErr: errMCPPortOutOfRange},

		// Not a number at all.
		{name: "typo is unservable", port: "82oo", wantErr: errMCPPortNotANumber},
		{name: "pasted host:port is unservable", port: "127.0.0.1:8200", wantErr: errMCPPortNotANumber},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.NewServerConfigs(t)
			t.Setenv("MCP_PORT", tt.port)

			var (
				gotPort int
				gotOK   bool
				gotErr  error
			)

			logs := testutil.StdoutOutputForFunc(func() {
				app := New()
				gotPort, gotOK, gotErr = app.mcpPort()
			})

			if tt.wantErr != nil {
				require.ErrorIs(t, gotErr, tt.wantErr)
				assert.False(t, gotOK, "an unservable value must not enable the transport")
				assert.Zero(t, gotPort, "an unservable value must not resolve to a port")

				return
			}

			require.NoError(t, gotErr)
			assert.Equal(t, tt.wantPort, gotPort)
			assert.Equal(t, tt.wantOK, gotOK)

			if tt.wantLog != "" {
				assert.Contains(t, logs, tt.wantLog)
			}
		})
	}
}

// TestEnableMCP_UnservablePortRefusesStartup pins the policy the folding behavior contradicted.
//
// An out-of-range MCP_PORT used to resolve to the default, so an operator who typed one extra digit
// got a running service on 8200 -- the port this package documents as colliding with Vault -- having
// only logged an error. That applied the gentler policy to the less ambiguous mistake: an occupied
// port can be a transient condition of the environment, while 99999 is wrong on every restart.
//
// EnableMCP records it instead of acting on it, because it runs in the application's own setup where
// there is nothing to abort, and Run reports it where it reports a port it could not claim.
func TestEnableMCP_UnservablePortRefusesStartup(t *testing.T) {
	testutil.NewServerConfigs(t)
	t.Setenv("MCP_PORT", "99999")

	var (
		proceed startupOutcome
		app     *App
	)

	// The logger captures its writers at construction, so the app has to be built inside the
	// capture for its ERROR line to be observable.
	logs := testutil.StderrOutputForFunc(func() {
		app = New()
		app.GET("/ping", func(*Context) (any, error) { return "pong", nil })
		app.EnableMCP()

		proceed = app.bindMCPServer(t.Context())
	})

	require.Nil(t, app.mcpServer, "an unservable port must not resolve to a server on the default port")
	require.ErrorIs(t, app.mcpConfigErr, errMCPPortOutOfRange)

	assert.Equal(t, startupFailed, proceed, "a port that can never be served must refuse startup")
	assert.Contains(t, logs, "outside the valid port range")
	assert.Contains(t, logs, "MCP_PORT=0 to run without the MCP transport",
		"the message has to carry the way out, not just the rejection")
}

// TestEnableMCP_UnparseablePortRefusesStartup is the same policy for a value that is not a number at
// all. It used to fold to 8200 too, which is the outcome this PR argues against everywhere else.
func TestEnableMCP_UnparseablePortRefusesStartup(t *testing.T) {
	testutil.NewServerConfigs(t)
	t.Setenv("MCP_PORT", "82oo")

	app := New()
	app.EnableMCP()

	require.Nil(t, app.mcpServer)
	require.ErrorIs(t, app.mcpConfigErr, errMCPPortNotANumber)
}

// TestBindMCPServer_CanceledContextReportsGracefulShutdown pins the other half of the bind-failure
// message. ListenConfig.Listen honors cancellation, so a SIGINT landing in the bind window fails
// the bind with context.Canceled - an operator stopping the process, not a port conflict. Reporting
// the port remedy for it sends them hunting a conflict that does not exist.
func TestBindMCPServer_CanceledContextReportsGracefulShutdown(t *testing.T) {
	testutil.NewServerConfigs(t)
	t.Setenv("MCP_PORT", strconv.Itoa(testutil.GetFreePort(t)))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	var proceed startupOutcome

	logs := testutil.StdoutOutputForFunc(func() {
		app := New()
		app.GET("/ping", func(*Context) (any, error) { return "pong", nil })
		app.EnableMCP()

		proceed = app.bindMCPServer(ctx)
	})

	assert.Equal(t, startupCanceled, proceed,
		"a signal during the bind window is a graceful stop, not a startup failure")
	assert.Contains(t, logs, "Startup canceled by context")
	assert.NotContains(t, logs, "Set MCP_PORT to a free port",
		"a canceled bind is not a port conflict and must not suggest the port remedy")
}

// TestBindMCPServer_FailedBindReleasesDatasources pins the cleanup, which is otherwise invisible:
// the run is abandoned before any server starts, but the startup hooks have already run and the
// container's datasources are open, and Run returns normally rather than exiting. Without the
// shutdown they would be left to process exit.
//
// "Application shutdown complete" is the last thing (*App).Shutdown logs, so its presence is what
// distinguishes a cleaned-up abort from a bare return.
func TestBindMCPServer_FailedBindReleasesDatasources(t *testing.T) {
	testutil.NewServerConfigs(t)

	occupied, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	t.Cleanup(func() { _ = occupied.Close() })

	t.Setenv("MCP_PORT", strconv.Itoa(occupied.Addr().(*net.TCPAddr).Port))

	var proceed startupOutcome

	// Shutdown logs at INFO, which goes to stdout — the bind error itself goes to stderr and is
	// asserted by TestBindMCPServer_OccupiedPortAbortsStartup.
	logs := testutil.StdoutOutputForFunc(func() {
		app := New()
		app.GET("/ping", func(*Context) (any, error) { return "pong", nil })
		app.EnableMCP()

		proceed = app.bindMCPServer(t.Context())
	})

	require.Equal(t, startupFailed, proceed)
	assert.Contains(t, logs, "Application shutdown complete",
		"a failed bind must release what startup opened, not return and leave it to process exit")
}

func TestRouterTools_List_ExposesQuery(t *testing.T) {
	app, rt := testRouterTools(t)
	app.QUERY("/search", func(*Context) (any, error) { return nil, nil })
	app.POST("/write", func(*Context) (any, error) { return nil, nil })

	specs := rt.List()
	names := toolNames(specs)

	assert.Contains(t, names, "query_search", "QUERY handlers are exposed (safe + idempotent)")
	assert.NotContains(t, names, "post_write", "write handlers remain unexposed")

	// The QUERY tool must advertise a required "body" argument for the query payload.
	var querySpec ai.ToolSpec

	for _, s := range specs {
		if s.Name == "query_search" {
			querySpec = s
		}
	}

	require.NotEmpty(t, querySpec.Name)
	assert.Equal(t, ai.ReadOnly, querySpec.Access, "QUERY is safe, so it is ReadOnly")

	schema := map[string]any{}
	require.NoError(t, json.Unmarshal(querySpec.InputSchema, &schema))

	props, _ := schema["properties"].(map[string]any)
	assert.Contains(t, props, "body", "QUERY tool schema must include a body property")
	assert.Contains(t, schema["required"], "body", "body must be required")
}

func TestRouterTools_Call_QueryForwardsBody(t *testing.T) {
	app, rt := testRouterTools(t)
	app.QUERY("/search", func(c *Context) (any, error) {
		payload := map[string]any{}
		if err := c.Bind(&payload); err != nil {
			return nil, err
		}

		return payload, nil
	})

	res, err := rt.Call(t.Context(), "query_search", json.RawMessage(`{"body":{"filter":"title"}}`))
	require.NoError(t, err)

	body, err := res.JSON()
	require.NoError(t, err)
	assert.Contains(t, string(body), `"filter":"title"`, "the QUERY body must reach the handler")
}

func TestRouterTools_Call_QueryWithPathParamAndBody(t *testing.T) {
	app, rt := testRouterTools(t)
	app.QUERY("/index/{name}/search", func(c *Context) (any, error) {
		payload := map[string]any{}
		_ = c.Bind(&payload)
		payload["index"] = c.PathParam("name")

		return payload, nil
	})

	res, err := rt.Call(t.Context(), "query_index_name_search",
		json.RawMessage(`{"name":"books","body":{"q":"go"}}`))
	require.NoError(t, err)

	body, _ := res.JSON()
	assert.Contains(t, string(body), `"index":"books"`)
	assert.Contains(t, string(body), `"q":"go"`)
}

// TestRun_FailedStartupExitsNonZero pins the exit status, which is the only thing an orchestrator
// reads.
//
// Replacing Logger.Fatalf with an unwound abort was right, but it also turned a refused startup into
// exit 0: under restartPolicy: OnFailure, or in a Job, a service that would not start was recorded
// as having succeeded and was never retried. That is the process-level version of the silent partial
// startup this package exists to prevent.
//
// The exit is indirected through App.exit so this can observe the status without the test binary
// going with it. The real path is os.Exit at the bottom of Run, after shutdownAfterFailedStartup has
// released everything -- not the mid-setup os.Exit that Fatalf was.
func TestRun_FailedStartupExitsNonZero(t *testing.T) {
	testutil.NewServerConfigs(t)

	occupied, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	t.Cleanup(func() { _ = occupied.Close() })

	t.Setenv("MCP_PORT", strconv.Itoa(occupied.Addr().(*net.TCPAddr).Port))

	var codes []int

	_ = testutil.StderrOutputForFunc(func() {
		app := New()
		app.GET("/ping", func(*Context) (any, error) { return "pong", nil })
		app.EnableMCP()
		app.exit = func(code int) { codes = append(codes, code) }

		app.Run()
	})

	// A literal, not exitCodeFailure: the test pins the status the process reports, so a change
	// to the constant's value has to fail here too.
	require.Equal(t, []int{1}, codes,
		"a startup that was refused must report failure to the process")
}

// TestRun_CanceledStartupExitsZero is the boundary the exit status has to respect: an operator
// stopping the process during startup got what they asked for. Reporting that as a failure would
// have every orchestrator retrying a deliberate stop.
func TestRun_CanceledStartupExitsZero(t *testing.T) {
	testutil.NewServerConfigs(t)

	var exited bool

	_ = testutil.StdoutOutputForFunc(func() {
		app := New()
		app.OnStart(func(*Context) error { return context.Canceled })
		app.exit = func(int) { exited = true }

		app.Run()
	})

	assert.False(t, exited, "a startup canceled by signal is a clean stop, not a failure")
}

func TestRouterTools_Call_NonJSONBodyIsText(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/report", func(*Context) (any, error) {
		return response.File{Content: []byte("a,b\n1,2\n"), ContentType: "text/csv"}, nil
	})

	res, err := rt.Call(t.Context(), "get_report", nil)
	require.NoError(t, err)

	assert.Equal(t, "a,b\n1,2\n", res.Value())

	_, err = res.JSON()
	require.NoError(t, err)
}

func TestRouterTools_Call_OversizeResultFails(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/big", func(*Context) (any, error) {
		return response.File{Content: []byte(strings.Repeat("x", 5<<20)), ContentType: "text/plain"}, nil
	})

	_, err := rt.Call(t.Context(), "get_big", nil)

	require.ErrorIs(t, err, errToolResultTooLarge)
	assert.Contains(t, err.Error(), "4 MiB")
}

func TestRouterTools_Call_BinaryResultFails(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/img", func(*Context) (any, error) {
		return response.File{Content: []byte{0x89, 'P', 'N', 'G', 0xff, 0xfe}, ContentType: "image/png"}, nil
	})

	_, err := rt.Call(t.Context(), "get_img", nil)

	require.ErrorIs(t, err, errToolResultNotText)
}

func TestRouterTools_Call_ResultAtCapSucceeds(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/cap", func(*Context) (any, error) {
		return response.File{Content: []byte(strings.Repeat("x", maxToolResponseBytes)), ContentType: "text/plain"}, nil
	})

	res, err := rt.Call(t.Context(), "get_cap", nil)
	require.NoError(t, err)

	text, ok := res.Value().(string)
	require.True(t, ok)
	assert.Len(t, text, maxToolResponseBytes)
}

func TestRouterTools_Call_TextNotUTF8NamesTheEncoding(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/latin", func(*Context) (any, error) {
		return response.File{Content: []byte("name\ncaf\xe9\n"), ContentType: "text/csv"}, nil
	})

	_, err := rt.Call(t.Context(), "get_latin", nil)

	require.ErrorIs(t, err, errToolResultNotText)
	assert.Contains(t, err.Error(), "UTF-8")
}

func TestRouterTools_Call_EmptyBody(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/empty", func(*Context) (any, error) {
		return response.File{ContentType: "text/plain"}, nil
	})

	res, err := rt.Call(t.Context(), "get_empty", nil)

	require.NoError(t, err)
	assert.Nil(t, res.Value())
}

func TestRouterTools_Call_JSONWithoutJSONContentType(t *testing.T) {
	app, rt := testRouterTools(t)
	app.GET("/raw", func(*Context) (any, error) {
		return response.File{Content: []byte(`{"a":1}`), ContentType: "text/plain"}, nil
	})

	res, err := rt.Call(t.Context(), "get_raw", nil)

	require.NoError(t, err)

	raw, ok := res.Value().(json.RawMessage)
	require.True(t, ok, "a JSON body must stay JSON, not become a string")
	assert.JSONEq(t, `{"a":1}`, string(raw))
}

func TestIsJSONContentType(t *testing.T) {
	for contentType, want := range map[string]bool{
		"application/json":                true,
		"Application/JSON; charset=utf-8": true,
		"application/problem+json":        true,
		"text/csv":                        false,
		"application/jsonp":               false,
		"":                                false,
	} {
		assert.Equal(t, want, isJSONContentType(contentType), contentType)
	}
}
