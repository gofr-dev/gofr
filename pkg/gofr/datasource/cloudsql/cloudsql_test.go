package cloudsql

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cloud.google.com/go/cloudsqlconn"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeConfig is a minimal Config implementation for tests. It satisfies the local
// Config interface without importing GoFr — the whole point of this module is that
// it (and its tests) carry no gofr.dev dependency.
type fakeConfig map[string]string

func (f fakeConfig) Get(key string) string { return f[key] }

func (f fakeConfig) GetOrDefault(key, defaultValue string) string {
	if v, ok := f[key]; ok && v != "" {
		return v
	}

	return defaultValue
}

func TestNormalizeDialect(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"postgres", "postgres", dialectPostgres},
		{"postgresql alias", "postgresql", dialectPostgres},
		{"pgx alias", "pgx", dialectPostgres},
		{"mixed case + spaces", "  PostGres  ", dialectPostgres},
		{"mysql", "mysql", dialectMySQL},
		{"mysql upper", "MYSQL", dialectMySQL},
		{"unsupported", "sqlite", ""},
		{"empty", "", ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, normalizeDialect(tc.input))
		})
	}
}

func TestNormalizeIPType(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"private", "PRIVATE", ipTypePrivate},
		{"private lower", "private", ipTypePrivate},
		{"psc", "PSC", ipTypePSC},
		{"public", "PUBLIC", ipTypePublic},
		{"empty defaults to public", "", ipTypePublic},
		{"unknown defaults to public", "internal", ipTypePublic},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, normalizeIPType(tc.input))
		})
	}
}

// TestAuthMode_LegacyIAMAuth covers how DB_IAM_AUTH alone is parsed: it is the older
// switch and keeps working.
func TestAuthMode_LegacyIAMAuth(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  bool
	}{
		{"true", "true", true},
		{"true mixed case", "TRUE", true},
		{"true padded", "  true  ", true},
		{"numeric one", "1", true},
		{"single char t", "t", true},
		{"false", "false", false},
		{"numeric zero", "0", false},
		{"empty", "", false},
		{"garbage", "yes", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			iam, warning, err := authMode(fakeConfig{"DB_IAM_AUTH": tc.value})

			require.NoError(t, err)
			assert.Equal(t, tc.want, iam)
			assert.Empty(t, warning)
		})
	}
}

// TestAuthMode_DBAuth covers DB_AUTH, alone and with DB_IAM_AUTH. The rule matches
// GoFr core's dbAuth in pkg/gofr/container/sql_auth.go except in one deliberate
// case: DB_IAM_AUTH=true wins over DB_AUTH=password or an unsupported value, with a
// warning, so setups that connect today keep connecting.
func TestAuthMode_DBAuth(t *testing.T) {
	tests := []struct {
		name      string
		dbAuth    string
		legacyIAM string
		wantIAM   bool
		wantWarn  bool
		wantErr   error
	}{
		{name: "unset means password", wantIAM: false},
		{name: "password", dbAuth: "password", wantIAM: false},
		{name: "password mixed case and padded", dbAuth: " Password ", wantIAM: false},
		{name: "iam", dbAuth: "iam", wantIAM: true},
		{name: "iam mixed case and padded", dbAuth: " IAM ", wantIAM: true},
		{name: "iam with legacy true", dbAuth: "iam", legacyIAM: "true", wantIAM: true},
		{name: "iam with legacy false", dbAuth: "iam", legacyIAM: "false", wantIAM: true},
		{name: "password with legacy false", dbAuth: "password", legacyIAM: "false", wantIAM: false},
		{name: "password with legacy true keeps IAM and warns", dbAuth: "password", legacyIAM: "true", wantIAM: true, wantWarn: true},
		{name: "unsupported value", dbAuth: "oauth", wantErr: errUnsupportedDBAuth},
		{name: "unsupported value with legacy true keeps IAM and warns", dbAuth: "oauth", legacyIAM: "true", wantIAM: true, wantWarn: true},
		{name: "unsupported value with legacy false", dbAuth: "oauth", legacyIAM: "false", wantErr: errUnsupportedDBAuth},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			iam, warning, err := authMode(fakeConfig{"DB_AUTH": tc.dbAuth, "DB_IAM_AUTH": tc.legacyIAM})

			require.ErrorIs(t, err, tc.wantErr)
			assert.Equal(t, tc.wantIAM, iam)
			assert.Equal(t, tc.wantWarn, warning != "")
		})
	}
}

func TestAuthMode_WarningNamesConflict(t *testing.T) {
	for _, dbAuth := range []string{" Password ", " OAuth "} {
		_, warning, err := authMode(fakeConfig{"DB_AUTH": dbAuth, "DB_IAM_AUTH": "true"})

		require.NoError(t, err)
		assert.Contains(t, warning, "DB_AUTH="+strings.TrimSpace(dbAuth), "names the DB_AUTH value as written, trimmed")
		assert.Contains(t, warning, "DB_IAM_AUTH=true")
		assert.Contains(t, warning, "Set DB_AUTH=iam")
	}
}

func TestAuthMode_UnsupportedNamesValue(t *testing.T) {
	_, _, err := authMode(fakeConfig{"DB_AUTH": " OAuth "})

	require.ErrorIs(t, err, errUnsupportedDBAuth)
	assert.Contains(t, err.Error(), `"OAuth"`, "the error names the value as written, trimmed")
}

func TestParseSettings(t *testing.T) {
	s := parseSettings(fakeConfig{
		"DB_HOST":             "proj:us-central1:inst",
		"DB_DIALECT":          "postgresql", // alias normalizes to postgres
		"DB_NAME":             "app",
		"DB_USER":             "app-sa@proj.iam",
		"DB_CLOUDSQL_IP_TYPE": "private",
	})

	assert.Equal(t, "proj:us-central1:inst", s.instanceConnectionName)
	assert.Equal(t, dialectPostgres, s.dialect)
	assert.Equal(t, "app", s.database)
	assert.Equal(t, "app-sa@proj.iam", s.user)
	assert.Equal(t, ipTypePrivate, s.ipType)
}

func TestParseSettings_DefaultIPType(t *testing.T) {
	s := parseSettings(fakeConfig{"DB_DIALECT": "mysql"})
	assert.Equal(t, ipTypePublic, s.ipType, "ip type defaults to public when unset")
}

func TestSettings_PostgresDSN(t *testing.T) {
	s := settings{
		instanceConnectionName: "proj:us-central1:inst",
		user:                   "app-sa@proj.iam",
		database:               "app",
	}

	assert.Equal(t,
		"host=proj:us-central1:inst user=app-sa@proj.iam dbname=app sslmode=disable",
		s.postgresDSN())
}

// TestSettings_PostgresDSN_Escaping verifies values containing DSN-significant
// characters are quoted instead of breaking out into additional libpq keywords.
func TestSettings_PostgresDSN_Escaping(t *testing.T) {
	testCases := []struct {
		desc     string
		database string
		expOut   string
	}{
		{
			desc:     "space and quote",
			database: "ap p' sslmode=require",
			expOut:   `host=proj:us-central1:inst user=app-sa@proj.iam dbname='ap p\' sslmode=require' sslmode=disable`,
		},
		{
			desc:     "tab",
			database: "ap\tdb",
			expOut:   "host=proj:us-central1:inst user=app-sa@proj.iam dbname='ap\tdb' sslmode=disable",
		},
		{
			desc:     "already quoted",
			database: "'ap p'",
			expOut:   "host=proj:us-central1:inst user=app-sa@proj.iam dbname='ap p' sslmode=disable",
		},
		{
			desc:     "already escaped space and backslash",
			database: `ap\ p\\db`,
			expOut:   `host=proj:us-central1:inst user=app-sa@proj.iam dbname=ap\ p\\db sslmode=disable`,
		},
		{
			desc:     "already escaped quote",
			database: `\'abc`,
			expOut:   `host=proj:us-central1:inst user=app-sa@proj.iam dbname=\'abc sslmode=disable`,
		},
		{
			desc:     "already escaped quote inside a word",
			database: `it\'s`,
			expOut:   `host=proj:us-central1:inst user=app-sa@proj.iam dbname=it\'s sslmode=disable`,
		},
		{
			desc:     "leading quote with an escaped pair",
			database: `'a\\b`,
			expOut:   `host=proj:us-central1:inst user=app-sa@proj.iam dbname='\'a\\\\b' sslmode=disable`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			s := settings{
				instanceConnectionName: "proj:us-central1:inst",
				user:                   "app-sa@proj.iam",
				database:               tc.database,
			}

			assert.Equal(t, tc.expOut, s.postgresDSN())
		})
	}
}

// TestSettings_PostgresDSN_ParsedBack reads the DSN with pgconn, the parser this
// datasource connects through, so it pins the values Postgres receives rather than the
// string. cloudsql has quoted these values since v0.1.2, so a value that is already
// written the way libpq reads it now arrives decoded where it used to arrive literally.
func TestSettings_PostgresDSN_ParsedBack(t *testing.T) {
	testCases := []struct {
		desc     string
		user     string
		database string
		expUser  string
		expDB    string
	}{
		{desc: "plain values", user: "app-sa@proj.iam", database: "app", expUser: "app-sa@proj.iam", expDB: "app"},
		{desc: "space is quoted", user: "app user", database: "my db", expUser: "app user", expDB: "my db"},
		{desc: "quoted value is read decoded", user: "'x'", database: "'db'", expUser: "x", expDB: "db"},
		{desc: "escaped space is read decoded", user: `my\ user`, database: `my\ db`, expUser: "my user", expDB: "my db"},
		{desc: "escaped backslash is read decoded", user: `a\\b`, database: `a\\b`, expUser: `a\b`, expDB: `a\b`},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			s := settings{
				instanceConnectionName: "proj:us-central1:inst",
				user:                   tc.user,
				database:               tc.database,
			}

			parsed, err := pgconn.ParseConfig(s.postgresDSN())
			require.NoError(t, err)
			assert.Equal(t, tc.expUser, parsed.User)
			assert.Equal(t, tc.expDB, parsed.Database)
		})
	}
}

func TestSettings_ConnectorOptions(t *testing.T) {
	// IAM auth, exactly one IP-type dial option, and the explicit WithBuiltInMetrics(false) that
	// keeps cloudsqlconn v1.26.0's default-on built-in metrics turned off, for every IP type.
	//
	// This count catches the WithBuiltInMetrics(false) option being removed (the count drops to 2).
	// It cannot catch it being flipped to true or swapped: cloudsqlconn.Dialer exposes no accessor
	// for the built-in-metrics state, and the metric client uses its own channel, not WithDialFunc,
	// so the "metrics stay off" behavior is not unit-assertable. That behavior is verified by a
	// live check: a dialer built from these options makes no request to monitoring.googleapis.com.
	for _, ip := range []string{ipTypePublic, ipTypePrivate, ipTypePSC, ""} {
		s := settings{ipType: normalizeIPType(ip)}
		assert.Len(t, s.connectorOptions(), 3, "ip=%q", ip)
	}
}

func TestNew(t *testing.T) {
	c := New(fakeConfig{"DB_IAM_AUTH": "false"})
	require.NotNil(t, c)
}

// TestConnector_Connect_Defers verifies that without IAM auth, Connect returns a nil
// connector (and nil cleanup/error), signaling App.AddSQLDB to keep GoFr's standard
// env-configured SQL connection.
func TestConnector_Connect_Defers(t *testing.T) {
	for _, conf := range []fakeConfig{
		{"DB_IAM_AUTH": "false"},
		{"DB_AUTH": "password"},
		{},
	} {
		connector, cleanup, err := New(conf).Connect()

		require.NoError(t, err, "%v", conf)
		assert.Nil(t, connector, "non-IAM Connect must not build a connector: %v", conf)
		assert.Nil(t, cleanup, "%v", conf)
	}
}

// TestConnector_Connect_IAMValidation verifies the IAM path validates configuration
// and fails (no connector) instead of attempting to dial, for the cases reachable
// without a live GCP instance.
func TestConnector_Connect_IAMValidation(t *testing.T) {
	tests := []struct {
		name    string
		configs fakeConfig
		wantErr error
	}{
		{
			name:    "unsupported dialect",
			configs: fakeConfig{"DB_IAM_AUTH": "true", "DB_DIALECT": "mongo", "DB_HOST": "p:r:i"},
			wantErr: errUnsupportedDialect,
		},
		{
			name:    "missing instance connection name",
			configs: fakeConfig{"DB_IAM_AUTH": "true", "DB_DIALECT": "postgres"},
			wantErr: errMissingInstance,
		},
		{
			// Reaching the DB_HOST check proves DB_AUTH=iam alone takes the IAM path.
			name:    "DB_AUTH=iam takes the IAM path",
			configs: fakeConfig{"DB_AUTH": "iam", "DB_DIALECT": "postgres"},
			wantErr: errMissingInstance,
		},
		{
			// Reaching the DB_HOST check proves DB_IAM_AUTH=true wins over DB_AUTH=password.
			name:    "DB_IAM_AUTH=true wins over DB_AUTH=password",
			configs: fakeConfig{"DB_AUTH": "password", "DB_IAM_AUTH": "true", "DB_DIALECT": "postgres"},
			wantErr: errMissingInstance,
		},
		{
			name:    "DB_IAM_AUTH=true wins over unsupported DB_AUTH",
			configs: fakeConfig{"DB_AUTH": "oauth", "DB_IAM_AUTH": "true", "DB_DIALECT": "postgres"},
			wantErr: errMissingInstance,
		},
		{
			name:    "unsupported DB_AUTH",
			configs: fakeConfig{"DB_AUTH": "oauth", "DB_DIALECT": "postgres", "DB_HOST": "p:r:i"},
			wantErr: errUnsupportedDBAuth,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			connector, cleanup, err := New(tc.configs).Connect()

			require.ErrorIs(t, err, tc.wantErr)
			assert.Nil(t, connector)
			assert.Nil(t, cleanup)
		})
	}
}

// fakeADC is an authorized_user Application Default Credentials file. Loading it
// performs no network I/O, so the Cloud SQL dialer can be constructed offline; the
// connectors built from it are never dialed in these tests.
const fakeADC = `{"type":"authorized_user","client_id":"id","client_secret":"secret","refresh_token":"token"}`

// setFakeADC points Application Default Credentials at a temp file holding content.
func setFakeADC(t *testing.T, content string) {
	t.Helper()

	adcPath := filepath.Join(t.TempDir(), "adc.json")
	require.NoError(t, os.WriteFile(adcPath, []byte(content), 0o600))
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adcPath)
}

// TestConnector_Connect_IAM verifies the IAM path builds a dialer-backed connector
// for each supported dialect and IP type without dialing, and that the returned
// cleanup tears the dialer down so the connector can no longer dial.
func TestConnector_Connect_IAM(t *testing.T) {
	tests := []struct {
		name    string
		configs fakeConfig
	}{
		{
			// DB_HOST is the instance connection name, as documented. pgx must not try to
			// resolve it as a hostname; the connect below has to reach the dialer.
			name:    "postgres public ip",
			configs: fakeConfig{"DB_IAM_AUTH": "true", "DB_DIALECT": "postgres", "DB_HOST": "p:r:i", "DB_USER": "u", "DB_NAME": "d"},
		},
		{
			name: "mysql private ip",
			configs: fakeConfig{"DB_IAM_AUTH": "true", "DB_DIALECT": "mysql", "DB_HOST": "p:r:i", "DB_USER": "u",
				"DB_NAME": "d", "DB_CLOUDSQL_IP_TYPE": "PRIVATE"},
		},
		{
			name:    "mysql psc",
			configs: fakeConfig{"DB_IAM_AUTH": "true", "DB_DIALECT": "mysql", "DB_HOST": "p:r:i", "DB_CLOUDSQL_IP_TYPE": "PSC"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setFakeADC(t, fakeADC)

			connector, cleanup, err := New(tc.configs).Connect()

			require.NoError(t, err)
			assert.NotNil(t, connector)
			require.NotNil(t, cleanup)
			require.NoError(t, cleanup())

			// Once cleaned up, the connector's dial path routes through the closed
			// dialer, so connecting fails fast without any network I/O.
			_, err = connector.Connect(t.Context())
			require.ErrorIs(t, err, cloudsqlconn.ErrDialerClosed)
		})
	}
}

// TestConnector_Connect_IAMBuildError verifies failures while building the IAM
// connector (dialer credentials, postgres DSN parsing) are surfaced with no
// connector or cleanup.
func TestConnector_Connect_IAMBuildError(t *testing.T) {
	tests := []struct {
		name    string
		configs fakeConfig
		adc     string
		wantErr string
	}{
		{
			name:    "postgres dialer credentials invalid",
			configs: fakeConfig{"DB_IAM_AUTH": "true", "DB_DIALECT": "postgres", "DB_HOST": "p:r:i"},
			adc:     "{not json",
			wantErr: "cloudsql: create dialer",
		},
		{
			name:    "mysql dialer credentials invalid",
			configs: fakeConfig{"DB_IAM_AUTH": "true", "DB_DIALECT": "mysql", "DB_HOST": "p:r:i"},
			adc:     "{not json",
			wantErr: "cloudsql: create dialer",
		},
		{
			name:    "postgres config unparsable",
			configs: fakeConfig{"DB_IAM_AUTH": "true", "DB_DIALECT": "postgres", "DB_HOST": "p:r:i", "DB_NAME": "a\x00b"},
			adc:     fakeADC,
			wantErr: "cloudsql: parse postgres config",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setFakeADC(t, tc.adc)

			connector, cleanup, err := New(tc.configs).Connect()

			require.ErrorContains(t, err, tc.wantErr)
			assert.Nil(t, connector)
			assert.Nil(t, cleanup)
		})
	}
}

// fakeLogger records Warnf calls.
type fakeLogger struct {
	warnings []string
}

func (l *fakeLogger) Warnf(format string, args ...any) {
	l.warnings = append(l.warnings, fmt.Sprintf(format, args...))
}

func TestConnector_Connect_LogsConflictWarning(t *testing.T) {
	conf := fakeConfig{"DB_AUTH": "password", "DB_IAM_AUTH": "true", "DB_DIALECT": "postgres"}
	logger := &fakeLogger{}
	c := New(conf)
	c.UseLogger(logger)

	_, _, err := c.Connect()

	require.ErrorIs(t, err, errMissingInstance)
	require.Len(t, logger.warnings, 1)
	assert.Contains(t, logger.warnings[0], "DB_AUTH=password")
	assert.Contains(t, logger.warnings[0], "Set DB_AUTH=iam")
}

func TestConnector_Connect_NoWarningWithoutConflict(t *testing.T) {
	logger := &fakeLogger{}
	c := New(fakeConfig{"DB_AUTH": "iam", "DB_IAM_AUTH": "true", "DB_DIALECT": "postgres"})
	c.UseLogger(logger)

	_, _, err := c.Connect()

	require.ErrorIs(t, err, errMissingInstance)
	assert.Empty(t, logger.warnings)
}

func TestConnector_Connect_ConflictWithoutLogger(t *testing.T) {
	c := New(fakeConfig{"DB_AUTH": "password", "DB_IAM_AUTH": "true", "DB_DIALECT": "postgres"})

	_, _, err := c.Connect()

	require.ErrorIs(t, err, errMissingInstance, "no logger set: the warning is skipped, IAM still wins")
}

func TestConnector_UseLogger_IgnoresValueWithoutWarnf(t *testing.T) {
	c := New(fakeConfig{})
	c.UseLogger("not a logger")
	c.UseLogger(nil)

	assert.Nil(t, c.logger)
}
