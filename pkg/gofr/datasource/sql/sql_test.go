package sql

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

func TestNewSQL_ErrorCase(t *testing.T) {
	ctrl := gomock.NewController(t)

	expectedLog := "could not connect 'testuser' user to 'testdb' database at 'localhost:3306'"

	mockConfig := config.NewMockConfig(map[string]string{
		"DB_DIALECT":  "mysql",
		"DB_HOST":     "localhost",
		"DB_USER":     "testuser",
		"DB_PASSWORD": "testpassword",
		"DB_PORT":     "3306",
		"DB_NAME":     "testdb",
		"DB_SSL_MODE": "disable",
	})

	testLogs := testutil.StderrOutputForFunc(func() {
		mockLogger := logging.NewMockLogger(logging.ERROR)
		mockMetrics := NewMockMetrics(ctrl)

		mockMetrics.EXPECT().SetGauge(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

		db := NewSQL(mockConfig, mockLogger, mockMetrics)

		// Fix: Stop the goroutine by closing the DB connection
		if db != nil && db.DB != nil {
			db.Close()
		}

		time.Sleep(10 * time.Millisecond)
	})

	assert.Containsf(t, testLogs, expectedLog, "TestNewSQL_ErrorCase Failed! Expected error log doesn't match actual.")
}

func TestNewSQL_ConnectTimeout(t *testing.T) {
	testCases := []struct {
		name     string
		dialect  string
		timeout  string
		want     int
		wantWarn bool
	}{
		{name: "unset means no timeout", dialect: dialectMysql},
		{name: "zero means no timeout", dialect: dialectMysql, timeout: "0"},
		{name: "mysql override", dialect: dialectMysql, timeout: "7", want: 7},
		{name: "postgres override", dialect: dialectPostgres, timeout: "3", want: 3},
		{name: "not a number warns and is ignored", dialect: dialectPostgres, timeout: "abc", wantWarn: true},
		{name: "fractional warns and is ignored", dialect: dialectMysql, timeout: "1.5", wantWarn: true},
		{name: "negative warns and is ignored", dialect: dialectMysql, timeout: "-5", wantWarn: true},
		{name: "sqlite does not read it", dialect: sqlite, timeout: "abc"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Port 1 refuses the connection at once, so the networked cases fail fast.
			conf := map[string]string{"DB_DIALECT": tc.dialect, "DB_HOST": "127.0.0.1", "DB_PORT": "1",
				"DB_NAME": filepath.Join(t.TempDir(), "t.db")}
			if tc.timeout != "" {
				conf["DB_CONNECT_TIMEOUT"] = tc.timeout
			}

			var db *DB

			logs := testutil.StdoutOutputForFunc(func() {
				db = NewSQL(config.NewMockConfig(conf), logging.NewMockLogger(logging.DEBUG), newConnectorMetrics(t))
				require.NotNil(t, db)
				require.NoError(t, db.Close())
			})

			assert.Equal(t, tc.want, db.config.connectTimeout)

			if tc.wantWarn {
				assert.Contains(t, logs, "invalid DB_CONNECT_TIMEOUT")
			} else {
				assert.NotContains(t, logs, "invalid DB_CONNECT_TIMEOUT")
			}
		})
	}
}

func TestNewSQL_DialectLogs(t *testing.T) {
	testCases := []struct {
		desc    string
		configs map[string]string
		wantLog string
	}{
		{
			desc:    "empty dialect with DB_HOST set",
			configs: map[string]string{"DB_HOST": "localhost"},
			wantLog: errMissingDialect.Error(),
		},
		{
			desc:    "empty dialect with only DB_NAME set",
			configs: map[string]string{"DB_NAME": "orders"},
			wantLog: errMissingDialect.Error(),
		},
		{
			desc:    "empty dialect with no DB settings",
			configs: map[string]string{},
		},
		{
			desc:    "unsupported dialect",
			configs: map[string]string{"DB_DIALECT": "abc", "DB_HOST": "localhost"},
			wantLog: errUnsupportedDialect.Error(),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			var db *DB

			// The real logger, not the mock: it writes JSON, which is where an error value logged as-is loses its text.
			testLogs := testutil.StderrOutputForFunc(func() {
				logger := logging.NewLogger(logging.ERROR)
				mockMetrics := NewMockMetrics(ctrl)

				db = NewSQL(config.NewMockConfig(tc.configs), logger, mockMetrics)
			})

			assert.Nil(t, db)

			if tc.wantLog == "" {
				assert.Empty(t, testLogs)

				return
			}

			assert.Contains(t, testLogs, tc.wantLog)
		})
	}
}

// NewSQL opens whatever connection its config describes and ignores DB_AUTH: the
// container decides whether to call it. dbresolver calls NewSQL for each replica with
// the app's config, so a replica with its own user and password must still open when
// the primary uses DB_AUTH=iam.
func TestNewSQL_IgnoresDBAuth(t *testing.T) {
	testCases := []struct {
		desc      string
		auth      string
		legacyIAM string
	}{
		{desc: "iam", auth: "iam"},
		{desc: "legacy flag", legacyIAM: "true"},
		{desc: "unknown value", auth: "token"},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			conf := map[string]string{
				"DB_DIALECT":  sqlite,
				"DB_NAME":     filepath.Join(t.TempDir(), "t.db"),
				"DB_AUTH":     tc.auth,
				"DB_IAM_AUTH": tc.legacyIAM,
			}

			var db *DB

			testutil.StderrOutputForFunc(func() {
				testutil.StdoutOutputForFunc(func() {
					db = NewSQL(config.NewMockConfig(conf), logging.NewLogger(logging.DEBUG), newConnectorMetrics(t))
				})
			})

			require.NotNil(t, db)
			require.NoError(t, db.Close())
		})
	}
}

func TestNewSQL_GetDBDialect(t *testing.T) {
	ctrl := gomock.NewController(t)

	mockConfig := config.NewMockConfig(map[string]string{
		"DB_DIALECT": "postgres",
		"DB_HOST":    "localhost",
	})

	mockLogger := logging.NewMockLogger(logging.ERROR)
	mockMetrics := NewMockMetrics(ctrl)

	// using gomock.Any as we are not actually testing any feature related to metrics
	mockMetrics.EXPECT().SetGauge(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	db := NewSQL(mockConfig, mockLogger, mockMetrics)

	dialect := db.Dialect()

	assert.Equal(t, "postgres", dialect)

	time.Sleep(100 * time.Millisecond)
}

func TestNewSQL_InvalidConfig(t *testing.T) {
	ctrl := gomock.NewController(t)

	mockConfig := config.NewMockConfig(map[string]string{
		"DB_DIALECT": "",
	})

	mockLogger := logging.NewMockLogger(logging.ERROR)
	mockMetrics := NewMockMetrics(ctrl)

	db := NewSQL(mockConfig, mockLogger, mockMetrics)

	assert.Nil(t, db, "TestNewSQL_InvalidConfig. expected db to be nil.")
}

func TestSQL_GetDBConfig(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{
		"DB_DIALECT":             "mysql",
		"DB_HOST":                "host",
		"DB_USER":                "user",
		"DB_PASSWORD":            "password",
		"DB_PORT":                "3201",
		"DB_NAME":                "test",
		"DB_SSL_MODE":            "require",
		"DB_MAX_IDLE_CONNECTION": "25",
		"DB_MAX_OPEN_CONNECTION": "50",
		"DB_CHARSET":             "utf8mb4",
	})

	expectedConfigs := &DBConfig{
		Dialect:     "mysql",
		HostName:    "host",
		User:        "user",
		Password:    "password",
		Port:        "3201",
		Database:    "test",
		SSLMode:     "require",
		MaxIdleConn: 25,
		MaxOpenConn: 50,
		Charset:     "utf8mb4",
	}

	configs := getDBConfig(mockConfig)

	assert.Equal(t, expectedConfigs, configs)
}

func TestSQL_ConfigCases(t *testing.T) {
	testCases := []struct {
		name         string
		idleConn     string
		openConn     string
		expectedIdle int
		expectedOpen int
	}{
		{
			name:         "Invalid Max Idle and Open Connections",
			idleConn:     "abc",
			openConn:     "def",
			expectedIdle: 2,
			expectedOpen: 0,
		},
		{
			name:         "Negative Max Idle and Open Connections",
			idleConn:     "-2",
			openConn:     "-3",
			expectedIdle: -2,
			expectedOpen: -3,
		},
	}

	for _, tc := range testCases {
		mockConfig := config.NewMockConfig(map[string]string{
			"DB_MAX_IDLE_CONNECTION": tc.idleConn,
			"DB_MAX_OPEN_CONNECTION": tc.openConn,
		})

		expectedConfig := &DBConfig{
			Port:        "3306",
			MaxIdleConn: tc.expectedIdle,
			MaxOpenConn: tc.expectedOpen,
			SSLMode:     "disable",
		}

		configs := getDBConfig(mockConfig)

		assert.Equal(t, expectedConfig, configs)
	}
}

func TestGetConnDuration(t *testing.T) {
	testCases := []struct {
		desc     string
		value    string
		want     time.Duration
		wantWarn bool
	}{
		{desc: "unset means no limit", value: "", want: 0},
		{desc: "zero means no limit", value: "0", want: 0},
		{desc: "minutes", value: "30m", want: 30 * time.Minute},
		{desc: "padded value", value: " 1h30m ", want: 90 * time.Minute},
		{desc: "negative is ignored", value: "-5m", want: 0, wantWarn: true},
		{desc: "missing unit is ignored", value: "30", want: 0, wantWarn: true},
		{desc: "garbage is ignored", value: "soon", want: 0, wantWarn: true},
		{desc: "under one second is applied with a warning", value: "1ns", want: time.Nanosecond, wantWarn: true},
		{desc: "one second has no warning", value: "1s", want: time.Second},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			var got time.Duration

			out := testutil.StdoutOutputForFunc(func() {
				got = getConnDuration("DB_CONN_MAX_LIFETIME",
					config.NewMockConfig(map[string]string{"DB_CONN_MAX_LIFETIME": tc.value}),
					logging.NewMockLogger(logging.WARN))
			})

			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.wantWarn, strings.Contains(out, "DB_CONN_MAX_LIFETIME"))
		})
	}
}

func TestGetDBConfig_DefaultPortFollowsDialect(t *testing.T) {
	tests := []struct {
		name    string
		dialect string
		port    string
		expPort string
	}{
		{"mysql default", dialectMysql, "", "3306"},
		{"unset dialect default", "", "", "3306"},
		{"sqlite default", sqlite, "", "3306"},
		{"postgres default", dialectPostgres, "", "5432"},
		{"supabase default", supabaseDialect, "", "5432"},
		{"cockroachdb default", cockroachDB, "", "26257"},
		{"explicit port wins", dialectPostgres, "6000", "6000"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			conf := map[string]string{"DB_DIALECT": tc.dialect}
			if tc.port != "" {
				conf["DB_PORT"] = tc.port
			}

			cfg := getDBConfig(config.NewMockConfig(conf))

			assert.Equal(t, tc.expPort, cfg.Port)
		})
	}
}

func TestGetDBConfig_RedactArgs(t *testing.T) {
	testCases := []struct {
		desc         string
		redactArgs   string
		wantHideArgs bool
	}{
		{desc: "unset shows args", redactArgs: "", wantHideArgs: false},
		{desc: "FALSE shows args", redactArgs: "FALSE", wantHideArgs: false},
		{desc: "TRUE hides args", redactArgs: "TRUE", wantHideArgs: true},
		{desc: "padded true hides args", redactArgs: " true ", wantHideArgs: true},
		{desc: "1 hides args", redactArgs: "1", wantHideArgs: true},
		{desc: "invalid value shows args", redactArgs: "maybe", wantHideArgs: false},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			mockConfig := config.NewMockConfig(map[string]string{"DB_REDACT_ARGS": tc.redactArgs})

			assert.Equal(t, tc.wantHideArgs, getDBConfig(mockConfig).hideArgs)
		})
	}
}

func TestWarnInvalidRedactArgs(t *testing.T) {
	testCases := []struct {
		desc       string
		redactArgs string
		wantWarn   bool
	}{
		{desc: "unset", redactArgs: "", wantWarn: false},
		{desc: "valid boolean", redactArgs: "True", wantWarn: false},
		{desc: "padded boolean", redactArgs: " true ", wantWarn: false},
		{desc: "invalid value", redactArgs: "maybe", wantWarn: true},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				mockConfig := config.NewMockConfig(map[string]string{"DB_REDACT_ARGS": tc.redactArgs})

				warnInvalidRedactArgs(mockConfig, logging.NewMockLogger(logging.WARN))
			})

			if tc.wantWarn {
				assert.Contains(t, out, `invalid DB_REDACT_ARGS "maybe"`)
			} else {
				assert.Empty(t, out)
			}
		})
	}
}

func TestSQL_getDBConnectionString(t *testing.T) {
	testCases := []struct {
		desc    string
		configs *DBConfig
		expOut  string
		expErr  error
	}{
		{
			desc: "mysql dialect",
			configs: &DBConfig{
				Dialect:  "mysql",
				HostName: "host",
				User:     "user",
				Password: "password",
				Port:     "3201",
				Database: "test",
			},
			expOut: "user:password@tcp(host:3201)/test?charset=utf8&parseTime=True&loc=Local&interpolateParams=true",
		},
		{
			desc: "mysql dialect with Configurable charset",
			configs: &DBConfig{
				Dialect:  "mysql",
				HostName: "host",
				User:     "user",
				Password: "password",
				Port:     "3201",
				Database: "test",
				Charset:  "utf8mb4",
			},
			expOut: "user:password@tcp(host:3201)/test?charset=utf8mb4&parseTime=True&loc=Local&interpolateParams=true",
		},
		{
			desc: "postgresql dialect",
			configs: &DBConfig{
				Dialect:  "postgres",
				HostName: "host",
				User:     "user",
				Password: "password",
				Port:     "3201",
				Database: "test",
				SSLMode:  "require",
			},
			expOut: "host=host port=3201 user=user password=password dbname=test sslmode=require",
		},
		{
			desc: "postgresql dialect",
			configs: &DBConfig{
				Dialect:  "postgres",
				HostName: "host",
				User:     "user",
				Password: "password",
				Port:     "3201",
				Database: "test",
				SSLMode:  "disable",
			},
			expOut: "host=host port=3201 user=user password=password dbname=test sslmode=disable",
		},
		{
			desc: "sqlite dialect",
			configs: &DBConfig{
				Dialect:  "sqlite",
				Database: "test.db",
			},
			expOut: "file:test.db",
		},
		{
			desc: "cockroachdb dialect",
			configs: &DBConfig{
				Dialect:  "cockroachdb",
				HostName: "host",
				User:     "user",
				Password: "password",
				Port:     "26257",
				Database: "test",
				SSLMode:  "require",
			},
			expOut: "host=host port=26257 user=user password=password dbname=test sslmode=require",
		},
		{
			desc:    "unsupported dialect",
			configs: &DBConfig{Dialect: "mssql"},
			expOut:  "",
			expErr:  errUnsupportedDialect,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			connString, err := getDBConnectionString(tc.configs)

			assert.Equal(t, tc.expOut, connString)
			assert.Equal(t, tc.expErr, err)
		})
	}
}

func TestSQL_getDBConnectionString_connectTimeout(t *testing.T) {
	testCases := []struct {
		dialect string
		timeout int
		want    string
	}{
		{"mysql", 7, "&timeout=7s"},
		{"mysql", 0, ""},
		{"postgres", 10, " connect_timeout=10"},
		{"supabase", 3, " connect_timeout=3"},
		{"cockroachdb", 4, " connect_timeout=4"},
		{"postgres", 0, ""},
		{"sqlite", 10, ""},
	}

	for _, tc := range testCases {
		t.Run(fmt.Sprintf("%s/%d", tc.dialect, tc.timeout), func(t *testing.T) {
			base := &DBConfig{Dialect: tc.dialect, HostName: "h", User: "u", Password: "p", Port: "1", Database: "d.db", SSLMode: "disable"}
			want, err := getDBConnectionString(base)
			require.NoError(t, err)

			withTimeout := *base
			withTimeout.connectTimeout = tc.timeout

			got, err := getDBConnectionString(&withTimeout)

			require.NoError(t, err)
			assert.Equal(t, want+tc.want, got)
		})
	}
}

func TestSQL_getDBConnectionString_MySQLTLSParam(t *testing.T) {
	const base = "user:password@tcp(host:3201)/test?charset=utf8&parseTime=True&loc=Local&interpolateParams=true"

	testCases := []struct {
		desc    string
		sslMode string
		expOut  string
	}{
		{desc: "require appends skip-verify tls param", sslMode: "require", expOut: base + "&tls=skip-verify"},
		{desc: "verify-ca appends custom tls param", sslMode: sslModeVerifyCA, expOut: base + "&tls=custom"},
		{desc: "preferred appends preferred tls param", sslMode: "preferred", expOut: base + "&tls=preferred"},
		{desc: "disable adds no tls param", sslMode: sslModeDisable, expOut: base},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			connString, err := getDBConnectionString(&DBConfig{
				Dialect:  "mysql",
				HostName: "host",
				User:     "user",
				Password: "password",
				Port:     "3201",
				Database: "test",
				SSLMode:  tc.sslMode,
			})

			require.NoError(t, err)
			assert.Equal(t, tc.expOut, connString)
		})
	}
}

//nolint:gochecknoglobals // table kept out of the test body so the test stays within funlen.
var postgresQuotingTestCases = []struct {
	desc    string
	configs *DBConfig
	expOut  string
}{
	{
		desc: "password with a space is quoted",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: "p@ss w0rd",
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: "host=host port=3201 user=user password='p@ss w0rd' dbname=test sslmode=disable",
	},
	{
		desc: "password with a tab is quoted",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: "p@ss\tword",
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: "host=host port=3201 user=user password='p@ss\tword' dbname=test sslmode=disable",
	},
	{
		desc: "password with a newline is quoted",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: "p@ss\nword",
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: "host=host port=3201 user=user password='p@ss\nword' dbname=test sslmode=disable",
	},
	{
		desc: "password with a non-breaking space is quoted",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: "p@ss\u00a0word",
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: "host=host port=3201 user=user password='p@ss\u00a0word' dbname=test sslmode=disable",
	},
	{
		desc: "password with an equals sign needs no quoting",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: "p=ss=word",
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: "host=host port=3201 user=user password=p=ss=word dbname=test sslmode=disable",
	},
	{
		desc: "password with a backslash is quoted and escaped",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: `ab\cd`,
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: `host=host port=3201 user=user password='ab\\cd' dbname=test sslmode=disable`,
	},
	{
		desc: "password with a single quote is quoted and escaped",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: "a'b",
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: `host=host port=3201 user=user password='a\'b' dbname=test sslmode=disable`,
	},
	{
		desc: "password with all three characters at once",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: `p \'s w0rd`,
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: `host=host port=3201 user=user password='p \\\'s w0rd' dbname=test sslmode=disable`,
	},
	{
		desc: "every field goes through the rule, port and sslmode included",
		configs: &DBConfig{
			Dialect: "cockroachdb", HostName: "db host", User: "us er", Password: "p'w",
			Port: "26257", Database: "db name", SSLMode: "require",
		},
		expOut: "host='db host' port=26257 user='us er' password='p\\'w' dbname='db name' sslmode=require",
	},
	{
		desc: "empty password is quoted as an empty value",
		configs: &DBConfig{
			Dialect: "supabase", HostName: "host", User: "user", Password: "",
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: "host=host port=3201 user=user password='' dbname=test sslmode=disable",
	},
	{
		desc: "values without special characters are left untouched",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: "p@ssw0rd",
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: "host=host port=3201 user=user password=p@ssw0rd dbname=test sslmode=disable",
	},
	{
		desc: "password already wrapped in single quotes is left alone",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: `'p@ss w0rd'`,
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: `host=host port=3201 user=user password='p@ss w0rd' dbname=test sslmode=disable`,
	},
	{
		desc: "quoted password with an escaped quote is left alone",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: `'a\'b'`,
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: `host=host port=3201 user=user password='a\'b' dbname=test sslmode=disable`,
	},
	{
		desc: "password with a doubled backslash is left alone",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: `ab\\cd`,
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: `host=host port=3201 user=user password=ab\\cd dbname=test sslmode=disable`,
	},
	{
		desc: "password with an escaped space is left alone",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: `p@ss\ w0rd`,
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: `host=host port=3201 user=user password=p@ss\ w0rd dbname=test sslmode=disable`,
	},
	{
		desc: "unbalanced quote is not taken for a quoted value",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: `'abc`,
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: `host=host port=3201 user=user password='\'abc' dbname=test sslmode=disable`,
	},
	{
		desc: "quoted value ending in a bare backslash is escaped again",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: `'abc\'`,
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: `host=host port=3201 user=user password='\'abc\\\'' dbname=test sslmode=disable`,
	},
	{
		desc: "password with an escaped quote is left alone",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: `\'abc`,
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: `host=host port=3201 user=user password=\'abc dbname=test sslmode=disable`,
	},
	{
		desc: "password with an escaped quote inside a word is left alone",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: `it\'s`,
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: `host=host port=3201 user=user password=it\'s dbname=test sslmode=disable`,
	},
	{
		desc: "leading quote with an escaped pair is quoted, not passed through",
		configs: &DBConfig{
			Dialect: "postgres", HostName: "host", User: "user", Password: `'a\\b`,
			Port: "3201", Database: "test", SSLMode: "disable",
		},
		expOut: `host=host port=3201 user=user password='\'a\\\\b' dbname=test sslmode=disable`,
	},
}

func TestSQL_getDBConnectionString_PostgresQuoting(t *testing.T) {
	for _, tc := range postgresQuotingTestCases {
		t.Run(tc.desc, func(t *testing.T) {
			connString, err := getDBConnectionString(tc.configs)

			require.NoError(t, err)
			assert.Equal(t, tc.expOut, connString)
		})
	}
}

func TestSQL_getDBConnectionString_PostgresSSLRootCert(t *testing.T) {
	const base = "host=host port=5432 user=user password=pw dbname=test sslmode="

	testCases := []struct {
		desc    string
		dialect string
		sslMode string
		caCert  string
		expCert string
	}{
		{desc: "postgres verify-full", dialect: "postgres", sslMode: "verify-full", caCert: "/certs/ca.crt",
			expCert: " sslrootcert=/certs/ca.crt"},
		{desc: "postgres verify-ca", dialect: "postgres", sslMode: "verify-ca", caCert: "/certs/ca.crt",
			expCert: " sslrootcert=/certs/ca.crt"},
		{desc: "supabase verify-full", dialect: "supabase", sslMode: "verify-full", caCert: "/certs/ca.crt",
			expCert: " sslrootcert=/certs/ca.crt"},
		{desc: "cockroachdb verify-full", dialect: "cockroachdb", sslMode: "verify-full", caCert: "/certs/ca.crt",
			expCert: " sslrootcert=/certs/ca.crt"},
		{desc: "path with a space and a quote", dialect: "postgres", sslMode: "verify-full", caCert: `/my certs/it's.crt`,
			expCert: ` sslrootcert='/my certs/it\'s.crt'`},
		{desc: "no CA cert", dialect: "postgres", sslMode: "verify-full"},
		// With a CA, lib/pq would check the certificate for require too, and stop connections that work.
		{desc: "require ignores the CA cert", dialect: "postgres", sslMode: "require", caCert: "/certs/ca.crt"},
		{desc: "supabase require ignores the CA cert", dialect: "supabase", sslMode: "require", caCert: "/certs/ca.crt"},
		{desc: "disable ignores the CA cert", dialect: "postgres", sslMode: "disable", caCert: "/certs/ca.crt"},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			connString, err := getDBConnectionString(&DBConfig{
				Dialect: tc.dialect, HostName: "host", User: "user", Password: "pw",
				Port: "5432", Database: "test", SSLMode: tc.sslMode, tlsCACert: tc.caCert,
			})

			require.NoError(t, err)
			assert.Equal(t, base+tc.sslMode+tc.expCert, connString)

			if tc.expCert != "" {
				parsed, perr := pq.NewConfig(connString)
				require.NoError(t, perr)
				assert.Equal(t, tc.caCert, parsed.SSLRootCert)
			}
		})
	}
}

func TestSQL_getDBConfig_TLSCACert(t *testing.T) {
	withCert := getDBConfig(config.NewMockConfig(map[string]string{
		"DB_DIALECT": "postgres", "DB_TLS_CA_CERT": "/certs/ca.crt",
	}))
	withoutCert := getDBConfig(config.NewMockConfig(map[string]string{"DB_DIALECT": "postgres"}))

	assert.Equal(t, "/certs/ca.crt", withCert.tlsCACert)
	assert.Empty(t, withoutCert.tlsCACert)
}

// TestSQL_getDBConnectionString_PostgresParsedBack runs the connection string through the
// parser lib/pq itself uses, so the quoting is checked against something other than our own
// expectation, and asserts the values survive the trip.
func TestSQL_getDBConnectionString_PostgresParsedBack(t *testing.T) {
	configs := &DBConfig{
		Dialect: "postgres", HostName: "db host", User: "us er", Password: "p@ss w0rd\t'\\=",
		Port: "55000", Database: "db name", SSLMode: "disable",
	}

	unquoted := fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=%s",
		configs.HostName, configs.Port, configs.User, configs.Password, configs.Database, configs.SSLMode)

	_, err := pq.NewConfig(unquoted)
	require.Error(t, err, "a value with a space should not survive the lib/pq parser as it is")

	connString, err := getDBConnectionString(configs)
	require.NoError(t, err)

	parsed, err := pq.NewConfig(connString)
	require.NoError(t, err, "lib/pq rejected the quoted connection string: %s", connString)

	assert.Equal(t, configs.HostName, parsed.Host)
	assert.Equal(t, configs.User, parsed.User)
	assert.Equal(t, configs.Password, parsed.Password)
	assert.Equal(t, configs.Database, parsed.Database)
	assert.Equal(t, configs.Port, fmt.Sprint(parsed.Port))
	assert.Equal(t, configs.SSLMode, string(parsed.SSLMode))
}

// TestSQL_getDBConnectionString_PostgresHandEncoded checks that values already quoted or
// escaped by hand go out untouched and lib/pq reads back what those .env files used to get.
func TestSQL_getDBConnectionString_PostgresHandEncoded(t *testing.T) {
	testCases := []struct {
		desc      string
		password  string
		expParsed string
	}{
		{desc: "quoted", password: `'p@ss w0rd'`, expParsed: "p@ss w0rd"},
		{desc: "quoted with an escaped quote", password: `'a\'b'`, expParsed: "a'b"},
		{desc: "doubled backslash", password: `ab\\cd`, expParsed: `ab\cd`},
		{desc: "escaped space", password: `p@ss\ w0rd`, expParsed: "p@ss w0rd"},
		{desc: "escaped quote", password: `\'abc`, expParsed: "'abc"},
		{desc: "escaped quote inside a word", password: `it\'s`, expParsed: "it's"},
		{desc: "leading quote with a doubled backslash", password: `'a\\b`, expParsed: `'a\\b`},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			configs := &DBConfig{
				Dialect: "postgres", HostName: "host", User: "user", Password: tc.password,
				Port: "3201", Database: "test", SSLMode: "disable",
			}

			connString, err := getDBConnectionString(configs)
			require.NoError(t, err)

			parsed, err := pq.NewConfig(connString)
			require.NoError(t, err, "lib/pq rejected the connection string: %s", connString)

			assert.Equal(t, tc.expParsed, parsed.Password)
		})
	}
}

func Test_NewSQLMock(t *testing.T) {
	db, mock, mockMetric := NewSQLMocks(t)

	assert.NotNil(t, db)
	assert.NotNil(t, mock)
	assert.NotNil(t, mockMetric)
}

func Test_NewSQLMockWithConfig(t *testing.T) {
	dbConfig := DBConfig{Dialect: "dialect", HostName: "hostname", User: "user", Password: "password", Port: "port", Database: "database"}
	db, mock, mockMetric := NewSQLMocksWithConfig(t, &dbConfig)

	assert.NotNil(t, db)
	assert.Equal(t, db.config, &dbConfig)
	assert.NotNil(t, mock)
	assert.NotNil(t, mockMetric)
}

var errSqliteConnection = errors.New("connection failed")

func Test_sqliteSuccessfulConnLogs(t *testing.T) {
	tests := []struct {
		desc        string
		status      string
		expectedLog string
	}{
		{"sqlite connection in process", "connecting", `connecting to 'test' database`},
		{"sqlite connected successfully", "connected", `connected to 'test' database`},
	}

	for _, test := range tests {
		logs := testutil.StdoutOutputForFunc(func() {
			mockLogger := logging.NewMockLogger(logging.DEBUG)
			mockConfig := &DBConfig{
				Dialect:  sqlite,
				Database: "test",
			}

			printConnectionSuccessLog(test.status, mockConfig, mockLogger)
		})

		assert.Contains(t, logs, test.expectedLog)
	}
}

func Test_sqliteErrConnLogs(t *testing.T) {
	test := []struct {
		desc        string
		action      string
		err         error
		expectedLog string
	}{
		{"sqlite connection failure", "connect", errSqliteConnection,
			`could not connect database 'test', error: connection failed`},
		{"sqlite open connection failure", "open connection with", errSqliteConnection,
			`could not open connection with database 'test', error: connection failed`},
	}
	for _, tt := range test {
		logs := testutil.StderrOutputForFunc(func() {
			mockLogger := logging.NewMockLogger(logging.DEBUG)
			mockConfig := &DBConfig{
				Dialect:  sqlite,
				Database: "test",
			}

			printConnectionFailureLog(tt.action, mockConfig, mockLogger, tt.err)
		})

		assert.Contains(t, logs, tt.expectedLog)
	}
}

// waitLogger is a datasource.Logger that closes seen once a message containing
// want has been logged. It replaces capturing stdout and sleeping for a fixed
// duration: the retry goroutine only logs after its first ping fails, and that
// ping's cost is a DNS lookup on the CI host, not a constant.
type waitLogger struct {
	want string
	seen chan struct{}
	once sync.Once
}

func newWaitLogger(want string) *waitLogger {
	return &waitLogger{want: want, seen: make(chan struct{})}
}

func (l *waitLogger) record(msg string) {
	if strings.Contains(msg, l.want) {
		l.once.Do(func() { close(l.seen) })
	}
}

func (l *waitLogger) Debug(args ...any)            { l.record(fmt.Sprint(args...)) }
func (l *waitLogger) Debugf(f string, args ...any) { l.record(fmt.Sprintf(f, args...)) }
func (l *waitLogger) Info(args ...any)             { l.record(fmt.Sprint(args...)) }
func (l *waitLogger) Infof(f string, args ...any)  { l.record(fmt.Sprintf(f, args...)) }
func (l *waitLogger) Warn(args ...any)             { l.record(fmt.Sprint(args...)) }
func (l *waitLogger) Warnf(f string, args ...any)  { l.record(fmt.Sprintf(f, args...)) }
func (l *waitLogger) Error(args ...any)            { l.record(fmt.Sprint(args...)) }
func (l *waitLogger) Errorf(f string, args ...any) { l.record(fmt.Sprintf(f, args...)) }

func Test_SQLRetryConnectionInfoLog(t *testing.T) {
	ctrl := gomock.NewController(t)

	mockMetrics := NewMockMetrics(ctrl)
	mockConfig := config.NewMockConfig(map[string]string{
		"DB_DIALECT":  "postgres",
		"DB_HOST":     "host",
		"DB_USER":     "user",
		"DB_PASSWORD": "password",
		"DB_PORT":     "3201",
		"DB_NAME":     "test",
	})

	logger := newWaitLogger("retrying SQL database connection")

	// pushDBMetrics emits both gauges from its own goroutine and repeats every
	// 10s, so neither the number of calls nor their timing relative to the end of
	// this test is something the test controls. Pinning them to the default
	// Times(1) is what made this flaky; the gauges are incidental here anyway.
	mockMetrics.EXPECT().SetGauge("app_sql_open_connections", gomock.Any(), gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().SetGauge("app_sql_inUse_connections", gomock.Any(), gomock.Any()).AnyTimes()

	db := NewSQL(mockConfig, logger, mockMetrics)
	require.NotNil(t, db)

	// Close stops the retry and metrics goroutines, so neither can touch the
	// gomock controller after the test has finished.
	t.Cleanup(func() { _ = db.Close() })

	select {
	case <-logger.seen:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the retry connection log")
	}
}

func TestNewSQL_CockroachDB(t *testing.T) {
	ctrl := gomock.NewController(t)

	mockConfig := config.NewMockConfig(map[string]string{
		"DB_DIALECT":  "cockroachdb",
		"DB_HOST":     "localhost",
		"DB_USER":     "testuser",
		"DB_PASSWORD": "testpassword",
		"DB_PORT":     "26257",
		"DB_NAME":     "testdb",
		"DB_SSL_MODE": "disable",
	})

	mockLogger := logging.NewMockLogger(logging.DEBUG)
	mockMetrics := NewMockMetrics(ctrl)

	mockMetrics.EXPECT().SetGauge(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	testLogs := testutil.StderrOutputForFunc(func() {
		db := NewSQL(mockConfig, mockLogger, mockMetrics)
		assert.NotNil(t, db, "Expected a non-nil DB object for cockroachdb")

		if db != nil {
			assert.Equal(t, "cockroachdb", db.Dialect(), "Expected dialect to be cockroachdb")
		}
	})

	fmt.Println("Test Logs for CockroachDB:", testLogs)
}

func TestGetServerName(t *testing.T) {
	tests := []struct {
		hostname string
		expected string
	}{
		{"127.0.0.1", "localhost"},
		{"::1", "localhost"},
		{"db.example.com", "db.example.com"},
		{"192.168.1.100", "192.168.1.100"},
	}

	for _, tt := range tests {
		result := getServerName(tt.hostname)

		assert.Equal(t, tt.expected, result)
	}
}

func TestGetMySQLTLSParam(t *testing.T) {
	tests := []struct {
		sslMode  string
		expected string
	}{
		{"disable", ""},
		{"require", "tls=skip-verify"},
		{"verify-ca", "tls=custom"},
		{"verify-full", "tls=custom"},
		{"preferred", "tls=preferred"},
		{"skip-verify", "tls=skip-verify"},
		{"true", "tls=skip-verify"},
		{"false", ""},
		{"unknown-mode", ""},
	}

	for _, tt := range tests {
		result := getMySQLTLSParam(tt.sslMode)

		assert.Equal(t, tt.expected, result)
	}
}

func TestRegisterMySQLTLSConfig_WithValidCA(t *testing.T) {
	tests := []struct {
		name       string
		setupCerts func(t *testing.T) map[string]string
		sslMode    string
		wantErr    bool
	}{
		{
			name: "MySQL verify-ca with valid CA cert",
			setupCerts: func(t *testing.T) map[string]string {
				t.Helper()
				caCertPath := createValidCACert(t)

				return map[string]string{"ca": caCertPath}
			},
			sslMode: "verify-ca",
			wantErr: false,
		},
		{
			name: "MySQL verify-full with valid CA cert",
			setupCerts: func(t *testing.T) map[string]string {
				t.Helper()
				caCertPath := createValidCACert(t)

				return map[string]string{"ca": caCertPath}
			},
			sslMode: "verify-full",
			wantErr: false,
		},
		{
			name: "MySQL with 127.0.0.1 hostname - uses localhost as ServerName",
			setupCerts: func(t *testing.T) map[string]string {
				t.Helper()
				caCertPath := createValidCACert(t)

				return map[string]string{"ca": caCertPath}
			},
			sslMode: "verify-ca",
			wantErr: false,
		},
		{
			name: "MySQL with ::1 hostname - uses localhost as ServerName",
			setupCerts: func(t *testing.T) map[string]string {
				t.Helper()
				caCertPath := createValidCACert(t)

				return map[string]string{"ca": caCertPath}
			},
			sslMode: "verify-ca",
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			certPaths := tt.setupCerts(t)
			defer cleanupCerts(certPaths)

			mockLogger := logging.NewMockLogger(logging.DEBUG)

			dbConfig := &DBConfig{
				Dialect:       "mysql",
				HostName:      "localhost",
				SSLMode:       tt.sslMode,
				tlsCACert:     certPaths["ca"],
				tlsClientCert: certPaths["cert"],
				tlsClientKey:  certPaths["key"],
			}

			err := registerMySQLTLSConfig(dbConfig, mockLogger)
			assert.NoError(t, err)
		})
	}
}

func TestRegisterMySQLTLSConfig_WithMutualTLS(t *testing.T) {
	tests := []struct {
		name       string
		setupCerts func(t *testing.T) map[string]string
		sslMode    string
		wantErr    bool
	}{
		{
			name: "MySQL with valid CA and client certificates",
			setupCerts: func(t *testing.T) map[string]string {
				t.Helper()
				caCertPath := createValidCACert(t)
				clientCertPath, clientKeyPath := createValidClientCert(t)

				return map[string]string{"ca": caCertPath, "cert": clientCertPath, "key": clientKeyPath}
			},
			sslMode: "verify-ca",
			wantErr: false,
		},
		{
			name: "MySQL verify-full with mutual TLS",
			setupCerts: func(t *testing.T) map[string]string {
				t.Helper()
				caCertPath := createValidCACert(t)
				clientCertPath, clientKeyPath := createValidClientCert(t)

				return map[string]string{"ca": caCertPath, "cert": clientCertPath, "key": clientKeyPath}
			},
			sslMode: "verify-full",
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			certPaths := tt.setupCerts(t)
			defer cleanupCerts(certPaths)

			mockLogger := logging.NewMockLogger(logging.DEBUG)

			dbConfig := &DBConfig{
				Dialect:       "mysql",
				HostName:      "localhost",
				SSLMode:       tt.sslMode,
				tlsCACert:     certPaths["ca"],
				tlsClientCert: certPaths["cert"],
				tlsClientKey:  certPaths["key"],
			}

			err := registerMySQLTLSConfig(dbConfig, mockLogger)
			assert.NoError(t, err)
		})
	}
}

func TestRegisterMySQLTLSConfig_PartialClientCert(t *testing.T) {
	tests := []struct {
		name       string
		setupCerts func(t *testing.T) map[string]string
		sslMode    string
		wantErr    bool
	}{
		{
			name: "MySQL with only client cert - no key provided",
			setupCerts: func(t *testing.T) map[string]string {
				t.Helper()
				caCertPath := createValidCACert(t)
				clientCertPath, _ := createValidClientCert(t)

				return map[string]string{"ca": caCertPath, "cert": clientCertPath}
			},
			sslMode: "verify-ca",
			wantErr: false,
		},
		{
			name: "MySQL with only client key - no cert provided",
			setupCerts: func(t *testing.T) map[string]string {
				t.Helper()
				caCertPath := createValidCACert(t)
				_, clientKeyPath := createValidClientCert(t)

				return map[string]string{"ca": caCertPath, "key": clientKeyPath}
			},
			sslMode: "verify-ca",
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			certPaths := tt.setupCerts(t)
			defer cleanupCerts(certPaths)

			mockLogger := logging.NewMockLogger(logging.DEBUG)

			dbConfig := &DBConfig{
				Dialect:       "mysql",
				HostName:      "localhost",
				SSLMode:       tt.sslMode,
				tlsCACert:     certPaths["ca"],
				tlsClientCert: certPaths["cert"],
				tlsClientKey:  certPaths["key"],
			}

			err := registerMySQLTLSConfig(dbConfig, mockLogger)
			assert.NoError(t, err)
		})
	}
}

func TestRegisterMySQLTLSConfig_InvalidClientCert(t *testing.T) {
	tests := []struct {
		name       string
		setupCerts func(t *testing.T) map[string]string
		sslMode    string
		wantErr    bool
	}{
		{
			name: "MySQL with invalid client certificate file",
			setupCerts: func(t *testing.T) map[string]string {
				t.Helper()
				caCertPath := createValidCACert(t)
				invalidCertPath := createInvalidCert(t)
				_, clientKeyPath := createValidClientCert(t)

				return map[string]string{"ca": caCertPath, "cert": invalidCertPath, "key": clientKeyPath}
			},
			sslMode: "verify-ca",
			wantErr: true,
		},
		{
			name: "MySQL with invalid client key file",
			setupCerts: func(t *testing.T) map[string]string {
				t.Helper()
				caCertPath := createValidCACert(t)
				clientCertPath, _ := createValidClientCert(t)
				invalidKeyPath := createInvalidCert(t)

				return map[string]string{"ca": caCertPath, "cert": clientCertPath, "key": invalidKeyPath}
			},
			sslMode: "verify-ca",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			certPaths := tt.setupCerts(t)
			defer cleanupCerts(certPaths)

			mockLogger := logging.NewMockLogger(logging.DEBUG)

			dbConfig := &DBConfig{
				Dialect:       "mysql",
				HostName:      "localhost",
				SSLMode:       tt.sslMode,
				tlsCACert:     certPaths["ca"],
				tlsClientCert: certPaths["cert"],
				tlsClientKey:  certPaths["key"],
			}

			err := registerMySQLTLSConfig(dbConfig, mockLogger)

			require.Error(t, err)
			assert.Contains(t, err.Error(), "failed to load client certificate")
		})
	}
}

func createValidCACert(t *testing.T) string {
	t.Helper()

	tmpFile, err := os.CreateTemp(t.TempDir(), "test-ca-*.pem")
	require.NoError(t, err)

	caCert := `-----BEGIN CERTIFICATE-----
MIIDvTCCAqWgAwIBAgIUJz8pRPZUcAMOWjDIFs+5pA88kdswDQYJKoZIhvcNAQEL
BQAwZjELMAkGA1UEBhMCVVMxDjAMBgNVBAgMBVN0YXRlMQ0wCwYDVQQHDARDaXR5
MRUwEwYDVQQKDAxPcmdhbml6YXRpb24xDTALBgNVBAsMBFVuaXQxEjAQBgNVBAMM
CWxvY2FsaG9zdDAeFw0yNTEyMDgxMDE1MTZaFw0zNTEyMDYxMDE1MTZaMGYxCzAJ
BgNVBAYTAlVTMQ4wDAYDVQQIDAVTdGF0ZTENMAsGA1UEBwwEQ2l0eTEVMBMGA1UE
CgwMT3JnYW5pemF0aW9uMQ0wCwYDVQQLDARVbml0MRIwEAYDVQQDDAlsb2NhbGhv
c3QwggEiMA0GCSqGSIb3DQEBAQUAA4IBDwAwggEKAoIBAQCgoYPEAOt59viipZCS
2ziFAcsCWKO2A7kLnTXkrwJYu0qkDf/liT1Eh+XYRDeURJd/9kjZoLpKKsY9ychI
Ap7beZK2YP5ZjqpP4xg4n66hdXlaUW4zW0PnjrlrG41yKx+t4U/pvw/C8it/x1eV
SLkPqb6cKB7Gibuu8CaqGTB6Dcn4OTM36jMqLvwniNoowU9TpUriONnnwKSevA/y
Q2PVcfF7dsgVxN7FkpGvB5YDhA3ZILIudBEDQsHzPeMWW/OzCCD50OEzvVTNbcxK
Jm8LpD43fWhnpZ/rd5t10/d2AESZTFP4IKMIxIY6ZZNtg7khlBEPClQtOfPnr3IN
w731AgMBAAGjYzBhMB0GA1UdDgQWBBQIV03Kq2NkXPSiizzpatoaYeLtPjAfBgNV
HSMEGDAWgBQIV03Kq2NkXPSiizzpatoaYeLtPjAPBgNVHRMBAf8EBTADAQH/MA4G
A1UdDwEB/wQEAwIBhjANBgkqhkiG9w0BAQsFAAOCAQEAAaf4ZKoeFnxtUBAD1WI+
bHYezP8kQ0qSpXd5685SQ4EfG7zrEjzXMM19JCemss3euiJ2AgoqCRRPAtPTc2IR
Y99NvmoNnIlISaG2pmI5M0I9YKNdD8D8y/Dm6DQoBJ7gSlAIzKlWTT+wmeJmGFBW
+N95qB2BqoOlXF707ngnEA26o0Phdwvl+H006CebAA1vx7ZTln5CCjEd6VWZ/8Jg
Q+JQBufVKWbvnEcERZXHPV8+hut4qLhJmKHW76/2da7wefsU2B2CuKVdfKHo9SSF
A3PeXPVPJSAoBmD0o7nmviZWP+TaIxBojSnDeE7eNSWNF2Ug/PJo/LHvyeaGuq+5
uw==
-----END CERTIFICATE-----`

	_, err = tmpFile.WriteString(caCert)
	require.NoError(t, err)

	tmpFile.Close()

	return tmpFile.Name()
}

func createValidClientCert(t *testing.T) (certName, keyName string) {
	t.Helper()

	certFile, err := os.CreateTemp(t.TempDir(), "test-client-cert-*.pem")
	require.NoError(t, err)

	clientCert := `-----BEGIN CERTIFICATE-----
MIIDhjCCAm6gAwIBAgIBAjANBgkqhkiG9w0BAQsFADBmMQswCQYDVQQGEwJVUzEO
MAwGA1UECAwFU3RhdGUxDTALBgNVBAcMBENpdHkxFTATBgNVBAoMDE9yZ2FuaXph
dGlvbjENMAsGA1UECwwEVW5pdDESMBAGA1UEAwwJbG9jYWxob3N0MB4XDTI1MTIw
ODEwMTUxNloXDTM1MTIwNjEwMTUxNlowYzELMAkGA1UEBhMCVVMxDjAMBgNVBAgM
BVN0YXRlMQ0wCwYDVQQHDARDaXR5MRUwEwYDVQQKDAxPcmdhbml6YXRpb24xDTAL
BgNVBAsMBFVuaXQxDzANBgNVBAMMBmNsaWVudDCCASIwDQYJKoZIhvcNAQEBBQAD
ggEPADCCAQoCggEBAPQxEO4bOB3U5qjGcl7D+qciCCOYvHnP5bTWjkI/0G+3LDa1
oJkhQsKn3jW7VlhUP9pnMiazS+Be2X4+NwcXX40jcBwPJTAFHdNnqtXwqaVeTzJv
nSRgBZvDNUEFjx14rHHqMBWqyaYPeLt2rd53dCxExHFtUJLyMiGKuv57YiNu00h7
umGTaOrZx2KjvssiDVo3MlckhKvr+H4MR6ashsP5Nx8bls3916iHX10APblpw6oZ
ZgrPY8Hw5ucL/dSyfAhlweUKwD/MT7P4OtXLtp6DX7UAdjC/YhXog4gIWurvCYAo
P7/2cl2+86JdjYXas55SfBoY9N9Y+rQQQO0I7SsCAwEAAaNCMEAwHQYDVR0OBBYE
FJWdyIL+p4qd4u7kGc1PsAa/tSZ5MB8GA1UdIwQYMBaAFAhXTcqrY2Rc9KKLPOlq
2hph4u0+MA0GCSqGSIb3DQEBCwUAA4IBAQAB70Pjep8SyWKJ2uqzHcMSO9VuNs37
BFRJ1F1zkmBmg5WmgJ61Cwf4PZofF5MRSQui0Bzkhi8A8pF558Sf8fZHkxQ0DHmH
jVNOp06K8BEfmpXVMR6AGwRx6WLjyoQ0g+z7xcIRhS3DDPz4R3WiTbOf4eZ0j+uq
GAYsLM9Ql4D6jdLPfn8A3mqy0xief9bj5dkLCkoEb4csPlmutrbSSTxEi+byEnQM
ASDTTY2dJpEJLXboZYwXY25R+69eVl6CjWnReGYrAoYueIS/1fJ0ik3wGvWZNtGz
TA8/qi+HLJqT79lYy5YVA0d4PuOJVyuAla4Mv64uyOv3g8HYvIUaWdMJ
-----END CERTIFICATE-----`

	_, err = certFile.WriteString(clientCert)
	require.NoError(t, err)

	certFile.Close()

	keyFile, err := os.CreateTemp(t.TempDir(), "test-client-key-*.pem")
	require.NoError(t, err)

	clientKey := `-----BEGIN PRIVATE KEY-----
MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQD0MRDuGzgd1Oao
xnJew/qnIggjmLx5z+W01o5CP9Bvtyw2taCZIULCp941u1ZYVD/aZzIms0vgXtl+
PjcHF1+NI3AcDyUwBR3TZ6rV8KmlXk8yb50kYAWbwzVBBY8deKxx6jAVqsmmD3i7
dq3ed3QsRMRxbVCS8jIhirr+e2IjbtNIe7phk2jq2cdio77LIg1aNzJXJISr6/h+
DEemrIbD+TcfG5bN/deoh19dAD25acOqGWYKz2PB8ObnC/3UsnwIZcHlCsA/zE+z
+DrVy7aeg1+1AHYwv2IV6IOICFrq7wmAKD+/9nJdvvOiXY2F2rOeUnwaGPTfWPq0
EEDtCO0rAgMBAAECggEAANICC2K7sLH3PRLpmHLnw9ROmwas1MCY4Molu92TWYS6
g8vevb+fBfYNaOMiZPU81QLVaCGLEYu6sadg2ke+/O46YVsVq2XLq1r6TRyxXTUG
EWvO5yvhaPFiG5VQB+/QrdNKamWNUYmqGgB0kL5C/Xu/qIfkUOdlDrgfbQfEv8y3
qph9IWUX35nUKDF5MzrT7nlafpHw64fXsxDrlwGZUJZr1tQdayMc0GJs6cnFalQH
VhZ1CfEebiWJ4JcYcrlS3MLP9jqiJsLdE6V9FNVHOF8JGyU2QHjlwRs8g/iAsNp9
BI3lCoNJrDNE4bvgSW8BxJMRaTjNjdjcBGtDpTFTwQKBgQD7LzkHs/jbgzkTETy/
z8V2PiAHSYSBtfkKOzeno8Uru4NdTZL0ruSdfNH9zvtfvEhUmqbGFUYIeLZLDetA
E15N1KzX7QMb3/X0D2L58QuE0TXzlnKDrYzfn5GF4b7Rl2zYxtooRTc1N5yokaiI
cbis2bj4zLod1FPq4enb0OEMQQKBgQD434YRk/TvbpAgPCCUWns3OA2D5iqVsdDx
d8pd0dk5GKiEEMNz5kf874xWpdW7kmp/AoKP/eFLFhqa7FhQqohnd1i6P223S3jA
NaheK3RcEZuMFBuJEaevOU5Se9NUM1MN/EPnVSgPCkurYHGOT6xaleSHCOgcokdN
gsFasf1OawKBgQCVj2KXsZNlsNaVAdh4JVBfvVH4xM9/JEjqzKOwz5ShG392WLA9
vL0nAKFQTKPkNwmiRosyuov+k1GHkvwWJPIryYw47UjCmjGqZlb6l4nSRXeoWFZL
DVUp+ar+WpHx3gXTdWOEQuJCb6B5xnDg/UWGtgSrL8tJ45kr6+QBHHhDgQKBgE86
2fO+pruS909L1RNlutRZg/P50pTVhy9Yc5RqujzzHLLuo0rChSiBGqx7HxAYDM9i
fS5aJN9CqjWoCHWl1Mcbt6OTjdpMrKSEcJWKQAEPmfV+cUWx2TBvjf+0bBLiRA6v
wO5krdwb6vskOQKVWsl77sUOkNaM0yZZ+jRldb8BAoGAMpVJkshl4tPEOSF4Df/V
m63wZdsQP/X6tqJj+spzcrE2+vr+dyZoBy/XsWsATTVctcXyFEmjvcDCQ1LO84Ax
WxwqJrZDjE25KEkBYof96+VCOeOijx/UO8IjYDSlW74MFFqHkpg/pbVLbHLcGkne
RNJCjPCWqmCTE2F26ABGVXM=
-----END PRIVATE KEY-----`

	_, err = keyFile.WriteString(clientKey)
	require.NoError(t, err)

	keyFile.Close()

	return certFile.Name(), keyFile.Name()
}

func createInvalidCert(t *testing.T) string {
	t.Helper()

	tmpFile, err := os.CreateTemp(t.TempDir(), "test-invalid-*.pem")
	require.NoError(t, err)

	_, err = tmpFile.WriteString("INVALID CERTIFICATE CONTENT")
	require.NoError(t, err)

	tmpFile.Close()

	return tmpFile.Name()
}

func cleanupCerts(certPaths map[string]string) {
	for _, path := range certPaths {
		os.Remove(path)
	}
}

func TestDBConfig_String_RedactsPassword(t *testing.T) {
	tests := []struct {
		desc            string
		config          DBConfig
		wantContains    string
		wantNotContains string
	}{
		{
			desc: "password is redacted, never printed raw",
			config: DBConfig{
				Dialect:  "postgres",
				HostName: "localhost",
				User:     "user",
				Password: "super-secret",
				Port:     "5432",
				Database: "app",
			},
			wantContains:    "Password:" + redactedPassword,
			wantNotContains: "super-secret",
		},
		{
			desc: "empty password stays empty, no mask",
			config: DBConfig{
				Dialect:  "postgres",
				HostName: "localhost",
				User:     "user",
				Database: "app",
			},
			wantContains:    "Password: ",
			wantNotContains: redactedPassword,
		},
	}

	// wrapper mimics the realistic leak vector: a DBConfig logged as a field of a
	// larger struct, where %+v recurses into DBConfig.String().
	type wrapper struct{ Cfg DBConfig }

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			// Cover the direct String() call and printing the config as a struct field.
			for _, got := range []string{tc.config.String(), fmt.Sprintf("%+v", wrapper{Cfg: tc.config})} {
				assert.Contains(t, got, tc.wantContains)
				assert.NotContains(t, got, tc.wantNotContains)
			}
		})
	}
}

// TestDBConfig_GoString_RedactsPassword guards the %#v verb, which bypasses Stringer
// and would otherwise print the raw password. GoString must redact it identically.
func TestDBConfig_GoString_RedactsPassword(t *testing.T) {
	cfg := DBConfig{
		Dialect:  "postgres",
		HostName: "localhost",
		User:     "user",
		Password: "super-secret",
		Port:     "5432",
		Database: "app",
	}

	type wrapper struct{ Cfg DBConfig }

	// Direct %#v and %#v as a nested struct field both route through GoString.
	for _, got := range []string{
		fmt.Sprintf("%#v", cfg),
		cfg.GoString(),
		fmt.Sprintf("%#v", wrapper{Cfg: cfg}),
	} {
		assert.Contains(t, got, redactedPassword)
		assert.NotContains(t, got, "super-secret")
	}
}

var errPingFailed = errors.New("ping failed")

func TestRegisterMySQLTLSConfig_Errors(t *testing.T) {
	tests := []struct {
		name    string
		caCert  func(t *testing.T) string
		dialect string
		sslMode string
		expErr  error
	}{
		{
			name:    "non mysql dialect skips tls registration",
			dialect: dialectPostgres,
			sslMode: sslModeVerifyCA,
		},
		{
			name:    "mysql without verify mode skips tls registration",
			dialect: dialectMysql,
			sslMode: "skip-verify",
		},
		{
			name:    "mysql verify-ca without CA cert falls back to system pool",
			dialect: dialectMysql,
			sslMode: sslModeVerifyCA,
		},
		{
			name: "mysql verify-ca with missing CA cert file",
			caCert: func(t *testing.T) string {
				t.Helper()

				return t.TempDir() + "/missing-ca.pem"
			},
			dialect: dialectMysql,
			sslMode: sslModeVerifyCA,
			expErr:  fs.ErrNotExist,
		},
		{
			name: "mysql verify-full with invalid CA cert content",
			caCert: func(t *testing.T) string {
				t.Helper()

				return createInvalidCert(t)
			},
			dialect: dialectMysql,
			sslMode: sslModeVerifyFull,
			expErr:  errFailedCACerts,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbConfig := &DBConfig{Dialect: tc.dialect, HostName: "127.0.0.1", SSLMode: tc.sslMode}
			if tc.caCert != nil {
				dbConfig.tlsCACert = tc.caCert(t)
			}

			err := registerMySQLTLSConfig(dbConfig, logging.NewMockLogger(logging.DEBUG))

			require.ErrorIs(t, err, tc.expErr)
		})
	}
}

// TestRegisterMySQLTLSConfig_ReadsPathsFromConfig pins #4867: the TLS file paths come from the app
// config, not os.Getenv, so a value from a non-env config source is honored. With the env unset the old
// code took the system-pool fallback and returned nil instead of failing on the missing file.
func TestRegisterMySQLTLSConfig_ReadsPathsFromConfig(t *testing.T) {
	t.Setenv("DB_TLS_CA_CERT", "")
	t.Setenv("DB_TLS_CLIENT_CERT", "")
	t.Setenv("DB_TLS_CLIENT_KEY", "")

	missing := t.TempDir() + "/missing.pem"

	cfg := getDBConfig(config.NewMockConfig(map[string]string{
		"DB_DIALECT":     dialectMysql,
		"DB_HOST":        "localhost",
		"DB_SSL_MODE":    sslModeVerifyCA,
		"DB_TLS_CA_CERT": missing,
	}))

	err := registerMySQLTLSConfig(cfg, logging.NewMockLogger(logging.DEBUG))

	require.ErrorIs(t, err, fs.ErrNotExist)
	assert.Contains(t, err.Error(), missing)
}

func TestGetDBConfig_ReadsTLSPaths(t *testing.T) {
	cfg := getDBConfig(config.NewMockConfig(map[string]string{
		"DB_TLS_CA_CERT":     "/ca.pem",
		"DB_TLS_CLIENT_CERT": "/client.pem",
		"DB_TLS_CLIENT_KEY":  "/client.key",
	}))

	assert.Equal(t, "/ca.pem", cfg.tlsCACert)
	assert.Equal(t, "/client.pem", cfg.tlsClientCert)
	assert.Equal(t, "/client.key", cfg.tlsClientKey)
}

func TestNewSQL_TLSRegistrationFailure(t *testing.T) {
	tests := []struct {
		desc    string
		configs map[string]string
		expLogs []string
	}{
		{
			desc: "verify mode with unreadable CA cert returns nil",
			configs: map[string]string{
				"DB_DIALECT":  dialectMysql,
				"DB_HOST":     "localhost",
				"DB_SSL_MODE": sslModeVerifyCA,
			},
			expLogs: []string{"failed to register MySQL TLS config"},
		},
		{
			desc: "empty host name is warned about before tls failure",
			configs: map[string]string{
				"DB_DIALECT":  dialectMysql,
				"DB_SSL_MODE": sslModeVerifyFull,
			},
			expLogs: []string{"DB_HOST is not set, connecting to the mysql database on the local machine",
				"failed to register MySQL TLS config"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			tc.configs["DB_TLS_CA_CERT"] = t.TempDir() + "/missing-ca.pem"

			var db *DB

			var errLogs string

			infoLogs := testutil.StdoutOutputForFunc(func() {
				errLogs = testutil.StderrOutputForFunc(func() {
					db = NewSQL(config.NewMockConfig(tc.configs), logging.NewMockLogger(logging.DEBUG),
						NewMockMetrics(gomock.NewController(t)))
				})
			})

			logs := infoLogs + errLogs

			assert.Nil(t, db)

			for _, l := range tc.expLogs {
				assert.Contains(t, logs, l)
			}
		})
	}
}

// TestNewSQL_EmptyHostConnectsLocally pins the v1.65.0 behavior restored after #4679: a
// networked dialect with no DB_HOST still builds its DSN and opens a pool against the local
// machine, and the only startup signal is a WARN. DB_PORT points at a closed port so the
// test never reaches a real local database.
func TestNewSQL_EmptyHostConnectsLocally(t *testing.T) {
	for _, dialect := range []string{dialectMysql, dialectPostgres, cockroachDB, supabaseDialect} {
		t.Run(dialect, func(t *testing.T) {
			configs := map[string]string{"DB_DIALECT": dialect, "DB_USER": "gofr", "DB_NAME": "gofr", "DB_PORT": "1"}

			// The returned pool pushes its stats in the background until Close.
			mockMetrics := NewMockMetrics(gomock.NewController(t))
			mockMetrics.EXPECT().SetGauge(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

			var db *DB

			var errLogs string

			infoLogs := testutil.StdoutOutputForFunc(func() {
				errLogs = testutil.StderrOutputForFunc(func() {
					db = NewSQL(config.NewMockConfig(configs), logging.NewMockLogger(logging.DEBUG), mockMetrics)
				})
			})

			require.NotNil(t, db)
			t.Cleanup(func() { _ = db.Close() })

			assert.Empty(t, db.config.HostName, "an empty DB_HOST must not be rewritten")
			assert.Contains(t, infoLogs, "DB_HOST is not set, connecting to the "+dialect+" database on the local machine")
			assert.NotContains(t, errLogs, "connection to "+dialect+" failed")
			assert.Contains(t, infoLogs, "generating database connection string")
		})
	}
}

// TestGetDBConnectionString_EmptyHost pins the DSN for an empty host to the bytes v1.65.0
// built (taken from tag v1.65.0). Writing "localhost" instead would change how the drivers
// resolve the address, for example trying IPv6 first.
func TestGetDBConnectionString_EmptyHost(t *testing.T) {
	tests := []struct {
		desc string
		cfg  DBConfig
		want string
	}{
		{
			desc: "mysql",
			cfg:  DBConfig{Dialect: dialectMysql, User: "root", Password: "pw", Port: "3306", Database: "test"},
			want: "root:pw@tcp(:3306)/test?charset=utf8&parseTime=True&loc=Local&interpolateParams=true",
		},
		{
			desc: "mysql with connect timeout",
			cfg: DBConfig{Dialect: dialectMysql, User: "root", Password: "pw", Port: "3306", Database: "test",
				connectTimeout: 5},
			want: "root:pw@tcp(:3306)/test?charset=utf8&parseTime=True&loc=Local&interpolateParams=true&timeout=5s",
		},
		{
			desc: "postgres",
			cfg: DBConfig{Dialect: dialectPostgres, User: "postgres", Password: "pw", Port: "5432", Database: "test",
				SSLMode: "disable"},
			want: "host='' port=5432 user=postgres password=pw dbname=test sslmode=disable",
		},
		{
			desc: "postgres with connect timeout",
			cfg: DBConfig{Dialect: dialectPostgres, User: "postgres", Password: "pw", Port: "5432", Database: "test",
				SSLMode: "disable", connectTimeout: 5},
			want: "host='' port=5432 user=postgres password=pw dbname=test sslmode=disable connect_timeout=5",
		},
		{
			desc: "cockroachdb",
			cfg: DBConfig{Dialect: cockroachDB, User: "root", Port: "26257", Database: "defaultdb",
				SSLMode: "disable"},
			want: "host='' port=26257 user=root password='' dbname=defaultdb sslmode=disable",
		},
		{
			desc: "supabase without project ref",
			cfg: DBConfig{Dialect: supabaseDialect, User: "postgres", Password: "pw", Port: "5432", Database: "postgres",
				SSLMode: "require"},
			want: "host='' port=5432 user=postgres password=pw dbname=postgres sslmode=require",
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			got, err := getDBConnectionString(&tc.cfg)

			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestNewSQL_SQLiteConnected(t *testing.T) {
	dbName := t.TempDir() + "/gofr-test"

	mockMetrics := NewMockMetrics(gomock.NewController(t))
	mockMetrics.EXPECT().SetGauge(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	var db *DB

	logs := testutil.StdoutOutputForFunc(func() {
		db = NewSQL(config.NewMockConfig(map[string]string{
			"DB_DIALECT": sqlite,
			"DB_NAME":    dbName,
		}), logging.NewMockLogger(logging.DEBUG), mockMetrics)
	})

	require.NotNil(t, db)
	t.Cleanup(func() { _ = db.Close() })

	assert.Equal(t, sqlite, db.Dialect())
	assert.Contains(t, logs, fmt.Sprintf("connected to '%s' database", dbName))
	require.NoError(t, db.DB.PingContext(t.Context()))
}

func newPingMockDB(t *testing.T) (*DB, sqlmock.Sqlmock) {
	t.Helper()

	rawDB, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	require.NoError(t, err)

	t.Cleanup(func() { _ = rawDB.Close() })

	return &DB{
		DB:         rawDB,
		config:     &DBConfig{Dialect: dialectPostgres, HostName: "host", Port: "5432", User: "user", Database: "db"},
		logger:     logging.NewMockLogger(logging.DEBUG),
		stopSignal: make(chan struct{}),
	}, mock
}

func TestPingToTestConnection(t *testing.T) {
	tests := []struct {
		desc      string
		setupMock func(mock sqlmock.Sqlmock)
		capture   func(func()) string
		expLog    string
	}{
		{
			desc:      "successful ping logs connected",
			setupMock: func(mock sqlmock.Sqlmock) { mock.ExpectPing() },
			capture:   testutil.StdoutOutputForFunc,
			expLog:    "connected to 'user' user to 'db' database at 'host:5432'",
		},
		{
			desc:      "failed ping logs connection failure",
			setupMock: func(mock sqlmock.Sqlmock) { mock.ExpectPing().WillReturnError(errPingFailed) },
			capture:   testutil.StderrOutputForFunc,
			expLog:    "could not connect 'user' user to 'db' database at 'host:5432', error: ping failed",
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			database, mock := newPingMockDB(t)
			tc.setupMock(mock)

			var got *DB

			logs := tc.capture(func() {
				database.logger = logging.NewMockLogger(logging.DEBUG)
				got = pingToTestConnection(database)
			})

			assert.Same(t, database, got)
			assert.Contains(t, logs, tc.expLog)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestAttemptReconnection(t *testing.T) {
	closedSignal := func() chan struct{} {
		ch := make(chan struct{})
		close(ch)

		return ch
	}

	tests := []struct {
		desc       string
		setupMock  func(mock sqlmock.Sqlmock)
		stopSignal func() chan struct{}
		expResult  bool
	}{
		{
			desc:       "ping succeeds on first attempt",
			setupMock:  func(mock sqlmock.Sqlmock) { mock.ExpectPing() },
			stopSignal: func() chan struct{} { return make(chan struct{}) },
			expResult:  true,
		},
		{
			desc: "ping fails then succeeds after retry duration",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectPing().WillReturnError(errPingFailed)
				mock.ExpectPing()
			},
			stopSignal: func() chan struct{} { return make(chan struct{}) },
			expResult:  true,
		},
		{
			desc:       "stop signal received before attempting",
			setupMock:  func(sqlmock.Sqlmock) {},
			stopSignal: closedSignal,
			expResult:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			database, mock := newPingMockDB(t)
			database.stopSignal = tc.stopSignal()
			tc.setupMock(mock)

			got := attemptReconnection(context.Background(), database, time.Millisecond)

			assert.Equal(t, tc.expResult, got)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestRetryConnection_StopsWhileWaiting(t *testing.T) {
	database, mock := newPingMockDB(t)
	mock.ExpectPing()

	done := make(chan struct{})

	go func() {
		retryConnection(context.Background(), database)
		close(done)
	}()

	require.Eventually(t, func() bool { return mock.ExpectationsWereMet() == nil }, 5*time.Second, time.Millisecond)

	close(database.stopSignal)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("retryConnection did not return after stop signal")
	}
}

// TestPushDBMetrics_LabelsEachPool pins #4867: every pool (a dbresolver primary and each replica builds
// its own DB) writes the same two gauges, so without hostname/database labels they overwrite one series.
func TestPushDBMetrics_LabelsEachPool(t *testing.T) {
	pools := []struct{ host, database string }{
		{"primary.local", "orders"},
		{"replica.local", "orders_ro"},
	}

	for _, pool := range pools {
		t.Run(pool.host, func(t *testing.T) {
			sqlDB, _, err := sqlmock.New()
			require.NoError(t, err)

			t.Cleanup(func() { _ = sqlDB.Close() })

			database := &DB{
				DB:         sqlDB,
				config:     &DBConfig{HostName: pool.host, Database: pool.database},
				stopSignal: make(chan struct{}),
			}

			metrics := NewMockMetrics(gomock.NewController(t))
			done := make(chan struct{})

			metrics.EXPECT().SetGauge("app_sql_open_connections", gomock.Any(),
				"hostname", pool.host, "database", pool.database).Times(1)
			metrics.EXPECT().SetGauge("app_sql_inUse_connections", gomock.Any(),
				"hostname", pool.host, "database", pool.database).Times(1).
				Do(func(string, float64, ...string) { close(done) })

			finished := make(chan struct{})

			go func() {
				defer close(finished)

				pushDBMetrics(database, metrics)
			}()

			// A mismatch makes gomock Fatalf inside the goroutine (Goexit), which closes finished but never done.
			select {
			case <-done:
			case <-finished:
			}

			close(database.stopSignal)
			<-finished
		})
	}
}

func TestFinalizeConnection_LogsPoolLimits(t *testing.T) {
	tests := []struct {
		desc     string
		lifetime time.Duration
		idleTime time.Duration
		expLog   string
	}{
		{"both set", 30 * time.Minute, 5 * time.Minute,
			"connection max lifetime 30m0s, connection max idle time 5m0s"},
		{"neither set", 0, 0,
			"connection max lifetime not set, connection max idle time not set"},
		{"only idle time set", 0, time.Minute,
			"connection max lifetime not set, connection max idle time 1m0s"},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			database, mock := newPingMockDB(t)
			mock.ExpectPing()

			database.metrics = newConnectorMetrics(t)
			database.config.connMaxLifetime = tc.lifetime
			database.config.connMaxIdleTime = tc.idleTime

			logs := testutil.StdoutOutputForFunc(func() {
				database.logger = logging.NewMockLogger(logging.DEBUG)
				database = finalizeConnection(database)
			})

			t.Cleanup(func() { _ = database.Close() })

			assert.Contains(t, logs, tc.expLog)
		})
	}
}
