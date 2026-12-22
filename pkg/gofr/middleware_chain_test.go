package gofr

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	gofrHTTP "gofr.dev/pkg/gofr/http"
	"gofr.dev/pkg/gofr/testutil"
	"gofr.dev/pkg/gofr/version"
)

// chainCounter counts the compositions of GoFr's chain: the Tracer middleware asks the provider
// for its tracer once each time it is composed.
type chainCounter struct {
	trace.TracerProvider

	composed *atomic.Int64
}

func (p chainCounter) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	if name == "gofr-"+version.Framework {
		p.composed.Add(1)
	}

	return p.TracerProvider.Tracer(name, opts...)
}

// Not parallel: it replaces the global tracer provider.
func TestAppComposesChainOncePerRouteOnlyWithOwnMiddleware(t *testing.T) {
	const requests = 3

	tests := []struct {
		desc       string
		middleware []gofrHTTP.Middleware
		want       int64
	}{
		{desc: "GoFr's middleware only, with auth and RBAC", want: 1},
		{
			desc:       "with an application middleware",
			middleware: []gofrHTTP.Middleware{func(inner http.Handler) http.Handler { return inner }},
			want:       requests,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			testutil.NewServerConfigs(t)
			t.Setenv(gofrHTTP.RouterEnvVar, gofrHTTP.MatcherMux)

			app := New()

			require.NoError(t, app.EnableBasicAuth("user", "password"))
			app.EnableAPIKeyAuth("key")
			require.NoError(t, app.EnableRBAC(writeRBACConfig(t, t.TempDir(), "rbac.json", `{"endpoints":[]}`)))
			app.UseMiddleware(tc.middleware...)
			app.GET("/hello", func(*Context) (any, error) { return "hello", nil })
			require.Equal(t, startupOK, app.prepareHTTPServer())

			previous := otel.GetTracerProvider()

			t.Cleanup(func() { otel.SetTracerProvider(previous) })

			var composed atomic.Int64

			otel.SetTracerProvider(chainCounter{TracerProvider: noop.NewTracerProvider(), composed: &composed})

			for range requests {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/hello", http.NoBody)
				app.httpServer.router.ServeHTTP(httptest.NewRecorder(), req)
			}

			assert.Equal(t, tc.want, composed.Load())
		})
	}
}
