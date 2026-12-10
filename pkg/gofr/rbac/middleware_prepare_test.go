package rbac

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A config LoadPermissions already built is not built again by Middleware, so EnableRBAC logs and
// behaves as before.
func TestMiddleware_ProcessedConfigIsNotRebuilt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rbac.json")
	body := `{"roleHeader":"X-User-Role","roles":[{"name":"admin","permissions":["users:write"]}],` +
		`"endpoints":[{"path":"/users","methods":["POST"],"requiredPermissions":["users:write"]}]}`

	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))

	logger := &mockLogger{}

	config, err := LoadPermissions(path, logger, nil, nil)
	require.NoError(t, err)

	mapBefore := reflect.ValueOf(config.endpointMap).Pointer()
	logsBefore := len(logger.infoLogs)

	Middleware(config)

	assert.Equal(t, mapBefore, reflect.ValueOf(config.endpointMap).Pointer())
	assert.Len(t, logger.infoLogs, logsBefore)
}

// A second Middleware call on an invalid config must refuse too: validation runs again, so the
// config never looks processed after a failed build.
func TestMiddleware_InvalidConfigStaysInvalidOnSecondCall(t *testing.T) {
	config := &Config{
		Endpoints: []EndpointMapping{
			{Path: "/ok", Methods: []string{http.MethodGet}, Public: true},
			{Path: "/users", Methods: []string{http.MethodPost}},
		},
		RoleHeader: "X-User-Role",
	}

	for call := 1; call <= 2; call++ {
		reached := false
		handler := Middleware(config)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))

		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ok", http.NoBody))

		assert.Equal(t, http.StatusForbidden, w.Code, "call %d", call)
		assert.False(t, reached, "call %d", call)
	}
}
