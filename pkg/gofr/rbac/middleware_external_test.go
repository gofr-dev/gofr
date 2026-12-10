package rbac_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gofr.dev/pkg/gofr/rbac"
)

// recordingLogger keeps every Errorf line, which is all these tests read.
type recordingLogger struct {
	mu     sync.Mutex
	errors []string
}

func (*recordingLogger) Debug(...any)          {}
func (*recordingLogger) Debugf(string, ...any) {}
func (*recordingLogger) Info(...any)           {}
func (*recordingLogger) Infof(string, ...any)  {}
func (*recordingLogger) Error(...any)          {}
func (*recordingLogger) Warn(...any)           {}
func (*recordingLogger) Warnf(string, ...any)  {}

func (l *recordingLogger) Errorf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.errors = append(l.errors, fmt.Sprintf(format, args...))
}

func (l *recordingLogger) errorLines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]string(nil), l.errors...)
}

// serve sends one request through Middleware(config) and reports the status and whether the handler ran.
func serve(config *rbac.Config, method, path, role string) (status int, reached bool) {
	handler := rbac.Middleware(config)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true

		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequestWithContext(context.Background(), method, path, http.NoBody)
	if role != "" {
		req.Header.Set("X-User-Role", role)
	}

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	return w.Code, reached
}

func TestMiddleware_ConfigBuiltInCode_EnforcesRules(t *testing.T) {
	tests := []struct {
		desc        string
		method      string
		path        string
		role        string
		wantStatus  int
		wantReached bool
	}{
		{"no role header is unauthorized", http.MethodPost, "/users", "", http.StatusUnauthorized, false},
		{"role without the permission is forbidden", http.MethodPost, "/users", "viewer", http.StatusForbidden, false},
		{"role with the permission is served", http.MethodPost, "/users", "admin", http.StatusOK, true},
		{"route no rule matches is served", http.MethodGet, "/other", "", http.StatusOK, true},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			config := &rbac.Config{
				Roles: []rbac.RoleDefinition{
					{Name: "admin", Permissions: []string{"users:write"}},
					{Name: "viewer", Permissions: []string{"users:read"}},
				},
				Endpoints: []rbac.EndpointMapping{
					{Path: "/users", Methods: []string{http.MethodPost}, RequiredPermissions: []string{"users:write"}},
				},
				RoleHeader: "X-User-Role",
			}

			status, reached := serve(config, tc.method, tc.path, tc.role)

			assert.Equal(t, tc.wantStatus, status)
			assert.Equal(t, tc.wantReached, reached)
		})
	}
}

func TestMiddleware_InvalidConfigBuiltInCode_RefusesEveryRequest(t *testing.T) {
	tests := []struct {
		desc    string
		config  rbac.Config
		wantLog string
	}{
		{
			desc: "endpoint without required permissions",
			config: rbac.Config{
				Endpoints:  []rbac.EndpointMapping{{Path: "/users", Methods: []string{http.MethodPost}}},
				RoleHeader: "X-User-Role",
			},
			wantLog: rbac.ErrEndpointMissingPermissions.Error(),
		},
		{
			desc: "both claim paths set",
			config: rbac.Config{
				Endpoints: []rbac.EndpointMapping{
					{Path: "/users", Methods: []string{http.MethodPost}, RequiredPermissions: []string{"users:write"}},
				},
				JWTClaimPath:         "role",
				PermissionsClaimPath: "scope",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			logger := &recordingLogger{}
			config := tc.config
			config.Logger = logger

			handler := rbac.Middleware(&config)

			for _, path := range []string{"/users", "/unruled"} {
				reached := false
				h := handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))

				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, http.NoBody)
				req.Header.Set("X-User-Role", "admin")

				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)

				assert.Equal(t, http.StatusForbidden, w.Code, path)
				assert.False(t, reached, path)
			}

			lines := logger.errorLines()
			require.Len(t, lines, 1)

			if tc.wantLog != "" {
				assert.Contains(t, lines[0], tc.wantLog)
			}
		})
	}
}
