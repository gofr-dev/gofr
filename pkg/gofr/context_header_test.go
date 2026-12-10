package gofr

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cmd2 "gofr.dev/pkg/gofr/cmd"
	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/datasource/pubsub"
	gofrHTTP "gofr.dev/pkg/gofr/http"
	"gofr.dev/pkg/gofr/logging"
	gofrWebsocket "gofr.dev/pkg/gofr/websocket"
)

func newHeaderTestRequest(t *testing.T) *http.Request {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
	r.Header.Set("X-Tenant-Id", "acme")
	r.AddCookie(&http.Cookie{Name: "session", Value: "abc123", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})

	return r
}

func newHeaderTestContainer() *container.Container {
	return container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG)))
}

func TestContext_HeaderAndCookie_HTTP(t *testing.T) {
	tests := []struct {
		desc string
		ctx  func(t *testing.T) *Context
	}{
		{desc: "production path newHTTPContext", ctx: func(t *testing.T) *Context {
			t.Helper()

			return newHTTPContext(httptest.NewRecorder(), newHeaderTestRequest(t), newHeaderTestContainer())
		}},
		{desc: "newContext with the HTTP request", ctx: func(t *testing.T) *Context {
			t.Helper()

			return newContext(nil, gofrHTTP.NewRequest(newHeaderTestRequest(t)), newHeaderTestContainer())
		}},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctx := tc.ctx(t)

			assert.Equal(t, "acme", ctx.Header("x-tenant-id"))
			assert.Empty(t, ctx.Header("X-Missing"))

			c, err := ctx.Cookie("session")
			require.NoError(t, err)
			assert.Equal(t, "abc123", c.Value)

			c, err = ctx.Cookie("other")
			require.ErrorIs(t, err, http.ErrNoCookie)
			assert.Nil(t, c)
		})
	}
}

func TestContext_HeaderAndCookie_OtherTransports(t *testing.T) {
	tests := []struct {
		desc string
		req  Request
	}{
		{desc: "cmd", req: cmd2.NewRequest([]string{"app", "hello"})},
		{desc: "graphql", req: &graphQLRequest{}},
		{desc: "cron", req: noopRequest{}},
		{desc: "pubsub", req: &pubsub.Message{}},
		{desc: "websocket", req: &gofrWebsocket.Connection{}},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctx := &Context{Request: tc.req}

			assert.Empty(t, ctx.Header("X-Tenant-Id"))

			c, err := ctx.Cookie("session")
			require.ErrorIs(t, err, http.ErrNoCookie)
			assert.Nil(t, c)
		})
	}
}

type headerOnlyRequest struct{ noopRequest }

func (headerOnlyRequest) Header(key string) string { return "custom-" + key }

type cookieOnlyRequest struct{ noopRequest }

func (cookieOnlyRequest) Cookie(name string) (*http.Cookie, error) {
	return &http.Cookie{Name: name, Value: "custom", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode}, nil
}

func TestContext_HeaderAndCookie_CustomRequest(t *testing.T) {
	t.Run("a request with neither method keeps compiling and gets the fallbacks", func(t *testing.T) {
		ctx := &Context{Request: noopRequest{}}

		assert.Empty(t, ctx.Header("X"))

		_, err := ctx.Cookie("X")
		require.ErrorIs(t, err, http.ErrNoCookie)
	})

	t.Run("a request defining only Header is honored", func(t *testing.T) {
		ctx := &Context{Request: headerOnlyRequest{}}

		assert.Equal(t, "custom-X", ctx.Header("X"))

		_, err := ctx.Cookie("X")
		require.ErrorIs(t, err, http.ErrNoCookie)
	})

	t.Run("a request defining only Cookie is honored", func(t *testing.T) {
		ctx := &Context{Request: cookieOnlyRequest{}}

		assert.Empty(t, ctx.Header("X"))

		c, err := ctx.Cookie("X")
		require.NoError(t, err)
		assert.Equal(t, "custom", c.Value)
	})
}
