package pgx

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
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

// fakeLogger records every warning so tests can assert on them.
type fakeLogger struct {
	warnings []string
}

func (l *fakeLogger) Warnf(format string, args ...any) {
	l.warnings = append(l.warnings, fmt.Sprintf(format, args...))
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

func TestSettings_DSN(t *testing.T) {
	tests := []struct {
		name string
		conf fakeConfig
		want string
	}{
		{
			name: "postgres defaults",
			conf: baseConfig(nil),
			want: "host=db.internal port=5432 user=app password=secret dbname=orders sslmode=disable",
		},
		{
			name: "every key set",
			conf: baseConfig(map[string]string{"DB_PORT": "6543", "DB_SSL_MODE": "verify-full", "DB_CONNECT_TIMEOUT": "7"}),
			want: "host=db.internal port=6543 user=app password=secret dbname=orders sslmode=verify-full connect_timeout=7",
		},
		{
			name: "cockroachdb default port",
			conf: baseConfig(map[string]string{"DB_DIALECT": "cockroachdb"}),
			want: "host=db.internal port=26257 user=app password=secret dbname=orders sslmode=disable",
		},
		{
			name: "explicit port wins for cockroachdb",
			conf: baseConfig(map[string]string{"DB_DIALECT": "cockroachdb", "DB_PORT": "5433"}),
			want: "host=db.internal port=5433 user=app password=secret dbname=orders sslmode=disable",
		},
		{
			name: "values with spaces and quotes are quoted",
			conf: baseConfig(map[string]string{"DB_PASSWORD": `p a's\s`, "DB_NAME": "my db"}),
			want: `host=db.internal port=5432 user=app password='p a\'s\\s' dbname='my db' sslmode=disable`,
		},
		{
			name: "a value cannot inject another keyword",
			conf: baseConfig(map[string]string{"DB_PASSWORD": "x sslmode=disable"}),
			want: "host=db.internal port=5432 user=app password='x sslmode=disable' dbname=orders sslmode=disable",
		},
		{
			name: "empty password is quoted, not dropped",
			conf: baseConfig(map[string]string{"DB_PASSWORD": ""}),
			want: "host=db.internal port=5432 user=app password='' dbname=orders sslmode=disable",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, err := parseSettings(tc.conf, &fakeLogger{})
			require.NoError(t, err)

			assert.Equal(t, tc.want, s.dsn())
		})
	}
}

func TestSettings_ConnectTimeout(t *testing.T) {
	tests := []struct {
		name        string
		value       string
		want        int
		wantWarning bool
	}{
		{name: "unset", value: "", want: 0},
		{name: "zero", value: "0", want: 0},
		{name: "positive", value: "5", want: 5},
		{name: "negative", value: "-1", want: 0, wantWarning: true},
		{name: "not a number", value: "abc", want: 0, wantWarning: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logger := &fakeLogger{}

			s, err := parseSettings(baseConfig(map[string]string{"DB_CONNECT_TIMEOUT": tc.value}), logger)
			require.NoError(t, err)

			assert.Equal(t, tc.want, s.connectTimeout)

			if tc.wantWarning {
				require.Len(t, logger.warnings, 1)
				assert.Contains(t, logger.warnings[0], "DB_CONNECT_TIMEOUT")
				assert.NotContains(t, s.dsn(), "connect_timeout")
			} else {
				assert.Empty(t, logger.warnings)
			}
		})
	}
}

func TestSettings_TLS(t *testing.T) {
	tests := []struct {
		name    string
		tls     map[string]string
		wantDSN string
		wantErr error
	}{
		{
			name:    "CA only",
			tls:     map[string]string{"DB_TLS_CA_CERT": "/certs/ca.pem"},
			wantDSN: " sslrootcert=/certs/ca.pem",
		},
		{
			name:    "client cert and key",
			tls:     map[string]string{"DB_TLS_CLIENT_CERT": "/certs/client.pem", "DB_TLS_CLIENT_KEY": "/certs/client.key"},
			wantDSN: " sslcert=/certs/client.pem sslkey=/certs/client.key",
		},
		{
			name: "all three, path with a space",
			tls: map[string]string{
				"DB_TLS_CA_CERT":     "/my certs/ca.pem",
				"DB_TLS_CLIENT_CERT": "/certs/client.pem",
				"DB_TLS_CLIENT_KEY":  "/certs/client.key",
			},
			wantDSN: " sslrootcert='/my certs/ca.pem' sslcert=/certs/client.pem sslkey=/certs/client.key",
		},
		{
			name:    "cert without key",
			tls:     map[string]string{"DB_TLS_CLIENT_CERT": "/certs/client.pem"},
			wantErr: errClientCertKeyPair,
		},
		{
			name:    "key without cert",
			tls:     map[string]string{"DB_TLS_CLIENT_KEY": "/certs/client.key"},
			wantErr: errClientCertKeyPair,
		},
	}

	const prefix = "host=db.internal port=5432 user=app password=secret dbname=orders sslmode=verify-full"

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			overrides := map[string]string{"DB_SSL_MODE": "verify-full"}
			for k, v := range tc.tls {
				overrides[k] = v
			}

			s, err := parseSettings(baseConfig(overrides), &fakeLogger{})
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, prefix+tc.wantDSN, s.dsn())
		})
	}
}

// supabaseConfig is a Supabase configuration with only the project ref and
// credentials set, adjusted by overrides.
func supabaseConfig(overrides map[string]string) fakeConfig {
	conf := fakeConfig{"DB_DIALECT": "supabase", "SUPABASE_PROJECT_REF": "abcd", "DB_USER": "postgres", "DB_PASSWORD": "pw"}

	for k, v := range overrides {
		conf[k] = v
	}

	return conf
}

func TestSettings_Supabase(t *testing.T) {
	// derived is the DSN prefix every case shares when host, port and database come
	// from the Supabase defaults.
	const derived = "host=db.abcd.supabase.co port=5432 user=postgres password=pw dbname=postgres "

	tests := []struct {
		name        string
		conf        fakeConfig
		wantDSN     string
		wantWarning bool
	}{
		{
			name:        "defaults from the project ref",
			conf:        supabaseConfig(nil),
			wantDSN:     derived + "sslmode=require",
			wantWarning: true,
		},
		{
			name: "explicit host, name and port win",
			conf: supabaseConfig(map[string]string{
				"DB_HOST": "pooler.supabase.com", "DB_PORT": "6543", "DB_NAME": "app", "DB_USER": "postgres.abcd",
			}),
			wantDSN:     "host=pooler.supabase.com port=6543 user=postgres.abcd password=pw dbname=app sslmode=require",
			wantWarning: true,
		},
		{
			name:    "require already set gives no warning",
			conf:    supabaseConfig(map[string]string{"DB_SSL_MODE": "require"}),
			wantDSN: derived + "sslmode=require",
		},
		{
			name:    "verify-full is kept, it is stricter than require",
			conf:    supabaseConfig(map[string]string{"DB_SSL_MODE": "verify-full"}),
			wantDSN: derived + "sslmode=verify-full",
		},
		{
			name:    "verify-ca is kept, it is stricter than require",
			conf:    supabaseConfig(map[string]string{"DB_SSL_MODE": "verify-ca"}),
			wantDSN: derived + "sslmode=verify-ca",
		},
		{
			name:        "allow is raised to require",
			conf:        supabaseConfig(map[string]string{"DB_SSL_MODE": "allow"}),
			wantDSN:     derived + "sslmode=require",
			wantWarning: true,
		},
		{
			name:        "prefer is raised to require",
			conf:        supabaseConfig(map[string]string{"DB_SSL_MODE": "prefer"}),
			wantDSN:     derived + "sslmode=require",
			wantWarning: true,
		},
		{
			name:        "an unknown mode is raised to require",
			conf:        supabaseConfig(map[string]string{"DB_SSL_MODE": "bogus"}),
			wantDSN:     derived + "sslmode=require",
			wantWarning: true,
		},
		{
			name:        "TLS certificates are allowed, since the mode is never disable",
			conf:        supabaseConfig(map[string]string{"DB_TLS_CA_CERT": "/certs/ca.pem"}),
			wantDSN:     derived + "sslmode=require sslrootcert=/certs/ca.pem",
			wantWarning: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logger := &fakeLogger{}

			s, err := parseSettings(tc.conf, logger)
			require.NoError(t, err)

			assert.Equal(t, tc.wantDSN, s.dsn())

			if tc.wantWarning {
				require.Len(t, logger.warnings, 1)
				assert.Contains(t, logger.warnings[0], "require")
			} else {
				assert.Empty(t, logger.warnings)
			}
		})
	}
}

func TestSettings_Errors(t *testing.T) {
	tests := []struct {
		name    string
		conf    fakeConfig
		wantErr error
	}{
		{name: "empty dialect", conf: baseConfig(map[string]string{"DB_DIALECT": ""}), wantErr: errUnsupportedDialect},
		{name: "mysql", conf: baseConfig(map[string]string{"DB_DIALECT": "mysql"}), wantErr: errUnsupportedDialect},
		{name: "sqlite", conf: baseConfig(map[string]string{"DB_DIALECT": "sqlite"}), wantErr: errUnsupportedDialect},
		{name: "empty host", conf: baseConfig(map[string]string{"DB_HOST": ""}), wantErr: errMissingHost},
		{
			name:    "CA certificate with the default ssl mode",
			conf:    baseConfig(map[string]string{"DB_TLS_CA_CERT": "/certs/ca.pem"}),
			wantErr: errTLSWithSSLDisabled,
		},
		{
			name: "client certificate with ssl mode disable",
			conf: baseConfig(map[string]string{
				"DB_SSL_MODE": "disable", "DB_TLS_CLIENT_CERT": "/certs/client.pem", "DB_TLS_CLIENT_KEY": "/certs/client.key",
			}),
			wantErr: errTLSWithSSLDisabled,
		},
		{
			name:    "client key alone with ssl mode disable",
			conf:    baseConfig(map[string]string{"DB_SSL_MODE": "disable", "DB_TLS_CLIENT_KEY": "/certs/client.key"}),
			wantErr: errTLSWithSSLDisabled,
		},
		{
			name:    "supabase without host or project ref",
			conf:    fakeConfig{"DB_DIALECT": "supabase", "DB_USER": "postgres"},
			wantErr: errMissingHost,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseSettings(tc.conf, &fakeLogger{})
			require.ErrorIs(t, err, tc.wantErr)
		})
	}
}

func TestConnector_Connect(t *testing.T) {
	for _, dialect := range []string{"postgres", "supabase", "cockroachdb"} {
		t.Run(dialect, func(t *testing.T) {
			c := New(baseConfig(map[string]string{"DB_DIALECT": dialect}), WithLogger(&fakeLogger{}))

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
			connector, cleanup, err := New(tc.conf, WithLogger(&fakeLogger{})).Connect()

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

			_, _, err := New(conf, WithLogger(&fakeLogger{})).Connect()

			require.ErrorIs(t, err, errParseConfig)
			assert.Contains(t, err.Error(), "sslmode", "the cause of the failure is kept")

			for _, leak := range tc.leaks {
				assert.NotContains(t, err.Error(), leak, "AddSQLDB logs this error, so it must not carry the password")
			}
		})
	}
}

func TestNew_DefaultLogger(t *testing.T) {
	c := New(baseConfig(map[string]string{"DB_CONNECT_TIMEOUT": "-1"}))

	require.NotNil(t, c.logger, "without WithLogger, warnings still go somewhere")

	connector, _, err := c.Connect()
	require.NoError(t, err)
	assert.NotNil(t, connector)
}

// rawWrapper stands in for GoFr's tracing wrapper (otelsql), which exposes the
// connection it wraps through Raw.
type rawWrapper struct{ inner driver.Conn }

func (w rawWrapper) Raw() driver.Conn                  { return w.inner }
func (rawWrapper) Prepare(string) (driver.Stmt, error) { return nil, errNotImplemented }
func (rawWrapper) Close() error                        { return nil }
func (rawWrapper) Begin() (driver.Tx, error)           { return nil, errNotImplemented }

// selfWrapper returns itself from Raw, so a naive unwrap loop would never end.
type selfWrapper struct{ rawWrapper }

func (s *selfWrapper) Raw() driver.Conn { return s }

var errNotImplemented = errors.New("not implemented")

func TestUnwrapConn_NotPgx(t *testing.T) {
	tests := []struct {
		name string
		conn any
	}{
		{name: "nil", conn: nil},
		{name: "not a driver connection", conn: "conn"},
		{name: "wrapper around nothing", conn: rawWrapper{}},
		{name: "nested wrappers around a non-pgx connection", conn: rawWrapper{inner: rawWrapper{}}},
		{name: "wrapper that returns itself", conn: &selfWrapper{}},
		{name: "stdlib.Conn with no pgx connection", conn: rawWrapper{inner: &stdlib.Conn{}}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			conn, ok := UnwrapConn(tc.conn)

			assert.False(t, ok)
			assert.Nil(t, conn)
		})
	}
}
