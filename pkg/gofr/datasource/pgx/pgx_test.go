package pgx

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeConfig is a minimal Config for tests. It satisfies the local Config interface
// without importing GoFr, so this module and its tests carry no gofr.dev dependency.
type fakeConfig map[string]string

func (f fakeConfig) Get(key string) string { return f[key] }

func (f fakeConfig) GetOrDefault(key, defaultValue string) string {
	if v, ok := f[key]; ok && v != "" {
		return v
	}

	return defaultValue
}

// baseConfig is a complete postgres configuration that each case adjusts.
func baseConfig(overrides map[string]string) fakeConfig {
	conf := fakeConfig{
		"DB_DIALECT":  "postgres",
		"DB_HOST":     "db.internal",
		"DB_USER":     "app",
		"DB_PASSWORD": "secret",
		"DB_NAME":     "orders",
	}

	for k, v := range overrides {
		conf[k] = v
	}

	return conf
}

// TestMaskedParseError_FallsBackWhenMaskedParseSucceeds pins the branch where
// the original parse failed but the re-parse with a placeholder password does
// not, so the masked error cannot be reproduced. A generic error is returned
// then, never the original one, which would carry the password.
func TestMaskedParseError_FallsBackWhenMaskedParseSucceeds(t *testing.T) {
	s, err := parseSettings(baseConfig(nil))
	require.NoError(t, err)

	assert.ErrorIs(t, maskedParseError(&s), errInvalidConfig)
}

func TestConnector_Connect(t *testing.T) {
	for _, dialect := range []string{"postgres", "supabase", "cockroachdb"} {
		t.Run(dialect, func(t *testing.T) {
			c := New(baseConfig(map[string]string{"DB_DIALECT": dialect}))

			connector, cleanup, err := c.Connect()
			require.NoError(t, err)

			require.NotNil(t, connector, "a connector is built without dialing the database")
			assert.NotNil(t, connector.Driver())
			assert.Nil(t, cleanup, "stdlib.GetConnector owns nothing that needs a cleanup")
		})
	}
}

func TestConnector_Connect_Errors(t *testing.T) {
	tests := []struct {
		name    string
		conf    fakeConfig
		wantErr error
	}{
		{name: "unsupported dialect", conf: baseConfig(map[string]string{"DB_DIALECT": "mysql"}), wantErr: errUnsupportedDialect},
		{name: "empty dialect", conf: baseConfig(map[string]string{"DB_DIALECT": ""}), wantErr: errUnsupportedDialect},
		{name: "invalid ssl mode from pgx", conf: baseConfig(map[string]string{"DB_SSL_MODE": "bogus"}), wantErr: errParseConfig},
		{name: "invalid port from pgx", conf: baseConfig(map[string]string{"DB_PORT": "abc"}), wantErr: errParseConfig},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			connector, cleanup, err := New(tc.conf).Connect()

			require.ErrorIs(t, err, tc.wantErr)
			assert.Nil(t, connector)
			assert.Nil(t, cleanup)
		})
	}
}

func TestConnector_ParseErrorHidesPassword(t *testing.T) {
	tests := []struct {
		name     string
		password string
		leaks    []string
	}{
		{name: "plain password", password: "hunter2", leaks: []string{"hunter2"}},
		// pgx's own redaction stops at the first quote, which would leave "b c" visible.
		{name: "password with a quote and a space", password: "a'b c", leaks: []string{"a'b c", "b c"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			conf := baseConfig(map[string]string{"DB_PASSWORD": tc.password, "DB_SSL_MODE": "bogus"})

			_, _, err := New(conf).Connect()

			require.ErrorIs(t, err, errParseConfig)
			assert.Contains(t, err.Error(), "sslmode", "the cause of the failure is kept")

			for _, leak := range tc.leaks {
				assert.NotContains(t, err.Error(), leak, "AddSQLDB logs this error, so it must not carry the password")
			}
		})
	}
}

func TestConnector_Connect_QueryExecMode(t *testing.T) {
	connector, _, err := New(baseConfig(map[string]string{"DB_QUERY_EXEC_MODE": queryExecModeExec})).Connect()
	require.NoError(t, err)
	require.NotNil(t, connector)

	connector, cleanup, err := New(baseConfig(map[string]string{"DB_QUERY_EXEC_MODE": "bogus"})).Connect()
	require.ErrorIs(t, err, errInvalidQueryExecMode)
	assert.Nil(t, connector)
	assert.Nil(t, cleanup)
}
