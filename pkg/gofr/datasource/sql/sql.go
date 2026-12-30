package sql

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/XSAM/otelsql"
	"github.com/go-sql-driver/mysql"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/datasource"
	"gofr.dev/pkg/gofr/internal/untraced"
)

const (
	sqlite            = "sqlite"
	cockroachDB       = "cockroachdb"
	defaultDBPort     = 3306
	requireSSLMode    = "require"
	tlsSkipVerify     = "tls=skip-verify"
	sslModeDisable    = "disable"
	sslModeVerifyCA   = "verify-ca"
	sslModeVerifyFull = "verify-full"
	tlsCustom         = "tls=custom"
	localhost         = "localhost"

	// DB_SSL_MODE values that only MySQL understands.
	sslModePreferred  = "preferred"
	sslModeSkipVerify = "skip-verify"
	// loopbackIPv4 is the IPv4 loopback address, served under the name localhost.
	loopbackIPv4 = "127.0.0.1"
	// dbStructTag is the struct tag naming the column a field is scanned from.
	dbStructTag = "db"
	// supportedDialects lists every DB_DIALECT value, for the error logs that name them.
	supportedDialects = "mysql, postgres, " + supabaseDialect + ", " + sqlite + ", " + cockroachDB
)

var (
	errUnsupportedDialect = fmt.Errorf("unsupported db dialect; supported dialects are - %s", supportedDialects)
	errMissingDialect     = fmt.Errorf("DB_DIALECT is not set, so SQL is not initialized although DB_HOST or "+
		"DB_NAME is set; supported dialects are - %s", supportedDialects)
	errFailedCACerts = fmt.Errorf("failed to append CA certificate")
)

// DBConfig has those members which are necessary variables while connecting to database.
type DBConfig struct {
	Dialect     string
	HostName    string
	User        string
	Password    string
	Port        string
	Database    string
	SSLMode     string
	MaxIdleConn int
	MaxOpenConn int
	Charset     string
	// connectTimeout is the connect timeout in whole seconds for the networked dialects; zero
	// leaves the driver default (no timeout) in place. For MySQL it bounds only the TCP dial.
	connectTimeout int
	// connMaxLifetime is the longest a connection may be reused before it is closed
	// (DB_CONN_MAX_LIFETIME). Zero leaves connections open indefinitely.
	connMaxLifetime time.Duration
	// connMaxIdleTime is the longest a connection may sit idle before it is closed
	// (DB_CONN_MAX_IDLE_TIME). Zero never closes a connection for being idle.
	connMaxIdleTime time.Duration

	// TLS file paths (DB_TLS_CA_CERT, DB_TLS_CLIENT_CERT, DB_TLS_CLIENT_KEY), read through the app
	// config so a non-env config source is honored. The libpq dialects pass tlsCACert as
	// sslrootcert; the MySQL TLS setup uses all three.
	tlsCACert     string
	tlsClientCert string
	tlsClientKey  string

	// hideArgs masks query arguments in the debug query log (DB_REDACT_ARGS=true).
	// The zero value shows them, so a DBConfig built outside getDBConfig keeps the
	// existing behavior.
	hideArgs bool
}

// redactedPassword is the fixed mask substituted for a non-empty password whenever
// a DBConfig is stringified, so the raw secret is never printed. It also stands in
// for each query argument when DB_REDACT_ARGS is true.
const redactedPassword = "*****"

// redactArgsKey names the config that, set to true, masks query arguments.
const redactArgsKey = "DB_REDACT_ARGS"

// Config keys for the connection pool's time limits.
const (
	connMaxLifetimeKey = "DB_CONN_MAX_LIFETIME"
	connMaxIdleTimeKey = "DB_CONN_MAX_IDLE_TIME"
)

// String implements fmt.Stringer so that logging a DBConfig — directly or as part
// of a larger struct, with %v or %+v — never leaks the raw password. The Password
// field is redacted to a fixed mask while every other field is preserved, keeping
// the output useful for diagnosing connection issues.
func (c DBConfig) String() string {
	password := ""
	if c.Password != "" {
		password = redactedPassword
	}

	return fmt.Sprintf("{Dialect:%s HostName:%s User:%s Password:%s Port:%s Database:%s "+
		"SSLMode:%s MaxIdleConn:%d MaxOpenConn:%d Charset:%s}",
		c.Dialect, c.HostName, c.User, password, c.Port, c.Database,
		c.SSLMode, c.MaxIdleConn, c.MaxOpenConn, c.Charset)
}

// GoString implements fmt.GoStringer so that the %#v verb — which bypasses Stringer
// and would otherwise print the raw struct, password included — also redacts the
// password. It mirrors String's redaction so no formatting verb leaks the secret.
//
//nolint:gocritic // value receiver required so GoStringer is in the value's method set, matching String
func (c DBConfig) GoString() string {
	password := ""
	if c.Password != "" {
		password = redactedPassword
	}

	return fmt.Sprintf("sql.DBConfig{Dialect:%q, HostName:%q, User:%q, Password:%q, Port:%q, "+
		"Database:%q, SSLMode:%q, MaxIdleConn:%d, MaxOpenConn:%d, Charset:%q}",
		c.Dialect, c.HostName, c.User, password, c.Port, c.Database,
		c.SSLMode, c.MaxIdleConn, c.MaxOpenConn, c.Charset)
}

func setupSupabaseDefaults(dbConfig *DBConfig, configs config.Config, logger datasource.Logger) {
	if dbConfig.HostName == "" {
		projectRef := configs.Get("SUPABASE_PROJECT_REF")
		if projectRef != "" {
			dbConfig.HostName = fmt.Sprintf("db.%s.supabase.co", projectRef)
		}
	}

	if dbConfig.Database == "" {
		dbConfig.Database = dialectPostgres
	}

	mode, warning := supabaseSSLMode(dbConfig.SSLMode, dbConfig.tlsCACert)
	if warning != "" {
		logger.Warn(warning)
	}

	dbConfig.SSLMode = mode // Supabase needs at least require; verify-ca and verify-full are kept with a CA

	if dbConfig.Port == strconv.Itoa(defaultDBPort) {
		dbConfig.Port = "5432"
	}
}

// logMissingDialect logs an error when DB settings are present without DB_DIALECT: that usually means the
// dialect was forgotten, not that SQL is unwanted. With no DB settings at all it stays silent.
func logMissingDialect(dbConfig *DBConfig, logger datasource.Logger) {
	if dbConfig.HostName != "" || dbConfig.Database != "" {
		logger.Errorf("%v", errMissingDialect)
	}
}

func NewSQL(configs config.Config, logger datasource.Logger, metrics Metrics) *DB {
	dbConfig := getDBConfig(configs)

	if dbConfig.Dialect == supabaseDialect {
		setupSupabaseDefaults(dbConfig, configs, logger)
	}

	if dbConfig.Dialect == "" {
		logMissingDialect(dbConfig, logger)

		return nil
	}

	warnInvalidRedactArgs(configs, logger)

	dbConfig.connectTimeout = getConnectTimeout(dbConfig.Dialect, configs, logger)
	dbConfig.connMaxLifetime = getConnDuration(connMaxLifetimeKey, configs, logger)
	dbConfig.connMaxIdleTime = getConnDuration(connMaxIdleTimeKey, configs, logger)

	// An empty host means the database on the local machine: the mysql DSN becomes
	// tcp(:port) and lib/pq reads host='' as localhost. HostName stays empty, so the DSN
	// is the one earlier releases built and the drivers resolve the local address as before.
	if dbConfig.Dialect != sqlite && dbConfig.HostName == "" {
		logger.Warnf("DB_HOST is not set, connecting to the %s database on the local machine", dbConfig.Dialect)
	}

	// Register MySQL TLS config if needed (BEFORE opening connection)
	if err := registerMySQLTLSConfig(dbConfig, logger); err != nil {
		if strings.Contains(strings.ToLower(dbConfig.SSLMode), "verify") {
			logger.Errorf("failed to register MySQL TLS config: %v", err)

			return nil
		}

		logger.Warnf("failed to register MySQL TLS config: %v", err)
	}

	logger.Debugf("generating database connection string for '%s'", dbConfig.Dialect)

	dbConnectionString, err := getDBConnectionString(dbConfig)
	if err != nil {
		logger.Errorf("%v", errUnsupportedDialect)
		return nil
	}

	logger.Debugf("registering sql dialect '%s' for traces", dbConfig.Dialect)

	otelRegisteredDialect, err := registerOtel(dbConfig.Dialect, logger)
	if err != nil {
		logger.Errorf("could not register sql dialect '%s' for traces, error: %s", dbConfig.Dialect, err)
		return nil
	}

	database := &DB{config: dbConfig, logger: logger, metrics: metrics, stopSignal: make(chan struct{})}

	printConnectionSuccessLog("connecting", database.config, logger)

	database.DB, err = sql.Open(otelRegisteredDialect, dbConnectionString)
	if err != nil {
		printConnectionFailureLog("open connection with", database.config, database.logger, err)

		return database
	}

	return finalizeConnection(database)
}

// NewSQLFromDB wraps an already-opened *database/sql.DB in gofr's SQL datasource,
// adding query logging, metrics, health checks and the same background
// connection-retry/metrics goroutines used by NewSQL. Driver registration, DSN
// building and sql.Open are the caller's responsibility; this is the entry point
// for pluggable SQL datasources (for example GCP Cloud SQL with IAM auth) that are
// wired in via App.AddSQLDB.
//
// conf supplies the dialect plus the labels and pool sizing used in logs,
// metrics and health output. A nil conf or db returns nil.
//
// DB_REDACT_ARGS applies only to the SQL datasource GoFr creates from config; a
// connection passed to NewSQLFromDB does not have its query arguments redacted.
//
// Because it accepts any opened *sql.DB, this is the provider-agnostic seam for
// managed-database authentication: GCP Cloud SQL passes a connector-backed handle,
// while AWS RDS/Aurora IAM and Azure Entra ID modules pass a sql.OpenDB(connector)
// whose connector mints a fresh short-lived token per connection. Each such
// provider lives in its own published module so its cloud SDK stays out of core.
// See gofr.dev/pkg/gofr/datasource/cloudsql for the reference implementation.
func NewSQLFromDB(db *sql.DB, conf *DBConfig, logger datasource.Logger, metrics Metrics) *DB {
	if db == nil || conf == nil {
		return nil
	}

	database := &DB{DB: db, config: conf, logger: logger, metrics: metrics, stopSignal: make(chan struct{})}

	printConnectionSuccessLog("connecting", database.config, logger)

	return finalizeConnection(database)
}

// NewSQLFromConnector wraps a driver.Connector in gofr's SQL datasource. It opens
// the connection with otelsql (so queries are traced, exactly as NewSQL does) and
// then shares the standard post-open path — query logging, metrics, health checks
// and the background retry/metrics goroutines — via NewSQLFromDB's finalize logic.
//
// This is the seam for pluggable, connector-based SQL providers where credentials
// or routing are owned by the connector rather than a DSN: GCP Cloud SQL with IAM
// auth supplies a Cloud SQL connector; AWS RDS/Aurora IAM and Azure Entra ID can
// supply a token-minting connector the same way. Each such provider lives in its
// own module and constructs only the driver.Connector, so its cloud SDK stays out
// of core; core does the wrapping here. See gofr.dev/pkg/gofr/datasource/cloudsql.
//
// conf supplies the dialect plus the labels and pool sizing used in logs, metrics
// and health output. cleanup, if non-nil, is run on Close to tear down resources
// database/sql does not own (for Cloud SQL, the connector's dialer and its
// background credential refresh). A nil connector returns nil.
func NewSQLFromConnector(connector driver.Connector, conf config.Config,
	logger datasource.Logger, metrics Metrics, cleanup func() error) *DB {
	if connector == nil {
		return nil
	}

	dbConfig := getDBConfig(conf)
	warnInvalidRedactArgs(conf, logger)

	// The connector owns routing (host/port/TLS), so a port label is meaningless on
	// this path; clear it so connection logs don't print a dangling ':' after the host.
	dbConfig.Port = ""
	dbConfig.connMaxLifetime = getConnDuration(connMaxLifetimeKey, conf, logger)
	dbConfig.connMaxIdleTime = getConnDuration(connMaxIdleTimeKey, conf, logger)

	database := &DB{
		DB:         otelsql.OpenDB(connector, queryTraceOption()),
		config:     dbConfig,
		logger:     logger,
		metrics:    metrics,
		stopSignal: make(chan struct{}),
		cleanup:    cleanup,
	}

	printConnectionSuccessLog("connecting", database.config, logger)

	return finalizeConnection(database)
}

// finalizeConnection applies pool limits, verifies connectivity and starts the
// background retry + metrics goroutines. Shared by NewSQL and NewSQLFromDB so both
// connection paths get identical post-open behavior.
func finalizeConnection(database *DB) *DB {
	database.DB.SetMaxIdleConns(database.config.MaxIdleConn)

	// Zero means no limit, which is the database/sql default. Only a positive value is applied
	// so a *sql.DB handed to NewSQLFromDB keeps any limits its owner set on it.
	if database.config.connMaxLifetime > 0 {
		database.DB.SetConnMaxLifetime(database.config.connMaxLifetime)
	}

	if database.config.connMaxIdleTime > 0 {
		database.DB.SetConnMaxIdleTime(database.config.connMaxIdleTime)
	}

	database.logger.Debugf("sql pool limits: connection max lifetime %s, connection max idle time %s",
		poolLimitString(database.config.connMaxLifetime), poolLimitString(database.config.connMaxIdleTime))

	// We are not setting max open connection because any connection which is expired,
	// it is closed automatically.
	database.DB.SetMaxOpenConns(database.config.MaxOpenConn)

	database = pingToTestConnection(database)

	// Close cancels ctx and waits on background, so no goroutine outlives the pool.
	ctx, cancel := context.WithCancel(context.Background())
	database.cancelBackground = cancel

	database.background.Go(func() { retryConnection(ctx, database) })

	database.background.Go(func() { pushDBMetrics(database, database.metrics) })

	return database
}

// poolLimitString renders a pool time limit for logs. Zero means the key was not set, so
// nothing was applied and the *sql.DB keeps whatever limit its owner configured.
func poolLimitString(d time.Duration) string {
	if d <= 0 {
		return "not set"
	}

	return d.String()
}

func registerOtel(dialect string, logger datasource.Logger) (string, error) {
	// Supabase and CockroachDB use the PostgreSQL driver, so we register them as the "postgres" dialect
	// to ensure compatibility with OpenTelemetry instrumentation.
	otelSupportedDialect := dialect

	if dialect == supabaseDialect || dialect == cockroachDB {
		logger.Debugf("using '%s' as an alias for '%s' for otel-sql registration", dialectPostgres, dialect)
		otelSupportedDialect = dialectPostgres
	}

	return otelsql.Register(otelSupportedDialect, queryTraceOption())
}

// Keep result iteration under its query even when several queries share a caller.
func queryTraceOption() otelsql.Option {
	return otelsql.WithSpanOptions(otelsql.SpanOptions{RowsChildOfQuery: true})
}

func pingToTestConnection(database *DB) *DB {
	if err := database.DB.PingContext(context.Background()); err != nil {
		printConnectionFailureLog("connect", database.config, database.logger, err)

		return database
	}

	printConnectionSuccessLog("connected", database.config, database.logger)

	return database
}

func retryConnection(ctx context.Context, database *DB) {
	const connRetryFrequencyInSeconds = 10

	retryDuration := connRetryFrequencyInSeconds * time.Second

	// The pings below check the health of the connection. They belong to no request.
	ctx = untraced.Skip(ctx)

	for {
		select {
		case <-database.stopSignal:
			return
		default:
		}

		start := time.Now()
		if database.DB.PingContext(ctx) != nil {
			select {
			case <-database.stopSignal:
				// Close gave up waiting on this ping and closed the pool; exit quietly.
				return
			default:
			}

			untraced.CheckFailed("sql.connection.check", start)
			database.logger.Info("retrying SQL database connection")

			if !attemptReconnection(ctx, database, retryDuration) {
				return
			}
		}

		select {
		case <-time.After(retryDuration):
		case <-database.stopSignal:
			return
		}
	}
}

func attemptReconnection(ctx context.Context, database *DB, retryDuration time.Duration) bool {
	for {
		select {
		case <-database.stopSignal:
			return false
		default:
		}

		err := database.DB.PingContext(ctx)
		if err == nil {
			printConnectionSuccessLog("connected", database.config, database.logger)

			return true
		}

		printConnectionFailureLog("connect", database.config, database.logger, err)

		select {
		case <-time.After(retryDuration):
		case <-database.stopSignal:
			return false
		}
	}
}

func getDBConfig(configs config.Config) *DBConfig {
	const (
		defaultMaxIdleConn = 2
		defaultMaxOpenConn = 0
	)

	// if the value of maxIdleConn is negative or 0, no idle connections are retained.
	maxIdleConn, err := strconv.Atoi(configs.Get("DB_MAX_IDLE_CONNECTION"))
	if err != nil {
		// setting the max open connection as the default which is being provided by default package
		maxIdleConn = defaultMaxIdleConn
	}

	// if the value of maxOpenConn is negative, it is treated as 0 by sql package.
	maxOpenConn, err := strconv.Atoi(configs.Get("DB_MAX_OPEN_CONNECTION"))
	if err != nil {
		// setting the max open connection as the default which is being provided by default
		// in this case there will be no limit for number of max open connections.
		maxOpenConn = defaultMaxOpenConn
	}

	return &DBConfig{
		Dialect:     configs.Get("DB_DIALECT"),
		HostName:    configs.Get("DB_HOST"),
		User:        configs.Get("DB_USER"),
		Password:    configs.Get("DB_PASSWORD"),
		Port:        configs.GetOrDefault("DB_PORT", defaultPortFor(configs.Get("DB_DIALECT"))),
		Database:    configs.Get("DB_NAME"),
		MaxOpenConn: maxOpenConn,
		MaxIdleConn: maxIdleConn,
		// Supported for postgres, supabase, cockroachdb, and mysql
		SSLMode: configs.GetOrDefault("DB_SSL_MODE", sslModeDisable),
		Charset: configs.Get("DB_CHARSET"),

		tlsCACert:     configs.Get("DB_TLS_CA_CERT"),
		tlsClientCert: configs.Get("DB_TLS_CLIENT_CERT"),
		tlsClientKey:  configs.Get("DB_TLS_CLIENT_KEY"),
		hideArgs:      hideArgs(configs.Get(redactArgsKey)),
	}
}

// defaultPortFor returns the port a dialect's server listens on by default, used when DB_PORT is unset.
func defaultPortFor(dialect string) string {
	switch dialect {
	case dialectPostgres, supabaseDialect:
		return "5432"
	case cockroachDB:
		return "26257"
	default:
		return strconv.Itoa(defaultDBPort)
	}
}

// hideArgs reports whether a DB_REDACT_ARGS value asks for query arguments to be
// masked. Only a value that parses as boolean true hides them; an empty or
// unparsable value keeps them visible (see warnInvalidRedactArgs).
func hideArgs(redactArgs string) bool {
	redact, err := strconv.ParseBool(strings.TrimSpace(redactArgs))

	return err == nil && redact
}

// warnInvalidRedactArgs warns when DB_REDACT_ARGS is set to a value that is not a
// boolean, since getDBConfig then keeps showing query arguments.
func warnInvalidRedactArgs(configs config.Config, logger datasource.Logger) {
	redactArgs := configs.Get(redactArgsKey)
	if redactArgs == "" {
		return
	}

	if _, err := strconv.ParseBool(strings.TrimSpace(redactArgs)); err != nil {
		logger.Warnf("invalid %s %q, expected true or false; query arguments stay visible in logs", redactArgsKey, redactArgs)
	}
}

// getConnDuration reads a pool duration setting (DB_CONN_MAX_LIFETIME or DB_CONN_MAX_IDLE_TIME) written
// as a Go duration such as "30m". Unset or 0 means no limit, as before the keys existed; a negative or
// unparsable value is logged and ignored.
func getConnDuration(key string, configs config.Config, logger datasource.Logger) time.Duration {
	raw := strings.TrimSpace(configs.Get(key))
	if raw == "" {
		return 0
	}

	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		logger.Warnf("invalid %s %q, expected a non-negative duration such as 30m; connections have no such limit", key, raw)

		return 0
	}

	if d < time.Second && d > 0 {
		logger.Warnf("%s %q is under 1s, so connections are closed almost immediately and every query may open a new one", key, raw)
	}

	return d
}

// getConnectTimeout reads DB_CONNECT_TIMEOUT (whole seconds) for a networked dialect. Unset or 0
// means no timeout, as before the key existed; a negative or non-numeric value is logged and
// ignored. SQLite does not dial, so the key is not read for it. For PostgreSQL, Supabase and
// CockroachDB the limit covers the whole connection attempt; for MySQL it bounds only the TCP
// dial (an unreachable host), not a server that accepts the connection and then stalls.
func getConnectTimeout(dialect string, configs config.Config, logger datasource.Logger) int {
	raw := configs.Get("DB_CONNECT_TIMEOUT")
	if dialect == sqlite || raw == "" {
		return 0
	}

	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 0 {
		logger.Warnf("invalid DB_CONNECT_TIMEOUT %q, expected a whole number of seconds; connecting without a timeout", raw)

		return 0
	}

	return seconds
}

func getDBConnectionString(dbConfig *DBConfig) (string, error) {
	switch dbConfig.Dialect {
	case dialectMysql:
		if dbConfig.Charset == "" {
			dbConfig.Charset = "utf8"
		}

		connStr := fmt.Sprintf("%s:%s@tcp(%s:%s)/%s?charset=%s&parseTime=True&loc=Local&interpolateParams=true",
			dbConfig.User,
			dbConfig.Password,
			dbConfig.HostName,
			dbConfig.Port,
			dbConfig.Database,
			dbConfig.Charset,
		)

		if tlsParam := getMySQLTLSParam(dbConfig.SSLMode); tlsParam != "" {
			connStr = fmt.Sprintf("%s&%s", connStr, tlsParam)
		}

		// The driver's timeout is a dial timeout: it applies to the TCP connect only, not the
		// handshake (go-sql-driver/mysql connector.go). readTimeout is deliberately not used,
		// as it would also cap every query.
		if dbConfig.connectTimeout > 0 {
			connStr = fmt.Sprintf("%s&timeout=%ds", connStr, dbConfig.connectTimeout)
		}

		return connStr, nil
	case dialectPostgres, supabaseDialect, cockroachDB:
		connStr := fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=%s",
			quotePGValue(dbConfig.HostName), quotePGValue(dbConfig.Port), quotePGValue(dbConfig.User),
			quotePGValue(dbConfig.Password), quotePGValue(dbConfig.Database),
			quotePGValue(dbConfig.SSLMode))

		connStr += pgSSLRootCert(dbConfig)

		if dbConfig.connectTimeout > 0 {
			connStr = fmt.Sprintf("%s connect_timeout=%d", connStr, dbConfig.connectTimeout)
		}

		return connStr, nil
	case sqlite:
		s := strings.TrimSuffix(dbConfig.Database, ".db")

		return fmt.Sprintf("file:%s.db", s), nil
	default:
		return "", errUnsupportedDialect
	}
}

// quotePGValue renders a value for a libpq key/value connection string. lib/pq ends an
// unquoted value at the first unicode space and reads a backslash as an escape, so a value
// holding either of those, or a single quote, is single quoted with backslashes and quotes
// escaped. A value libpq already reads back as written is left alone, so .env files quoted
// by hand keep connecting. An empty value is quoted too, matching the copy in
// cloudsql/settings.go, which cannot be shared: that datasource is its own module.
func quotePGValue(value string) string {
	if isQuotedPGValue(value) || isEscapedPGValue(value) {
		return value
	}

	if value != "" && !strings.ContainsAny(value, "'\\") && !strings.ContainsFunc(value, unicode.IsSpace) {
		return value
	}

	var b strings.Builder

	b.WriteByte('\'')

	for _, r := range value {
		if r == '\\' || r == '\'' {
			b.WriteByte('\\')
		}

		b.WriteRune(r)
	}

	b.WriteByte('\'')

	return b.String()
}

// isQuotedPGValue reports whether value is already one complete single quoted libpq token:
// wrapped in single quotes, with every quote and backslash inside escaped. libpq reads such
// a token back as the value it was, so quoting it again would add the quotes to the value.
func isQuotedPGValue(value string) bool {
	if len(value) < 2 || value[0] != '\'' || value[len(value)-1] != '\'' {
		return false
	}

	escaped := false

	for _, r := range value[1 : len(value)-1] {
		if escaped {
			escaped = false

			continue
		}

		switch r {
		case '\\':
			escaped = true
		case '\'':
			return false
		}
	}

	return !escaped
}

// isEscapedPGValue reports whether value already escapes a space, a quote or a backslash by
// hand, the way `p@ss\ w0rd`, `it\'s` and `ab\\cd` were written before this fix. A bare `ab\cd`
// has no pair, so it is still quoted, and a value starting with a quote is left to
// isQuotedPGValue, which decides those.
func isEscapedPGValue(value string) bool {
	if strings.HasPrefix(value, "'") {
		return false
	}

	escaped, skipping := false, false

	for _, r := range value {
		if skipping {
			skipping = false

			if r == '\\' || r == '\'' || unicode.IsSpace(r) {
				escaped = true
			}

			continue
		}

		switch {
		case r == '\\':
			skipping = true
		case unicode.IsSpace(r):
			return false
		}
	}

	return escaped && !skipping
}

func pushDBMetrics(database *DB, metrics Metrics) {
	const frequency = 10

	for {
		select {
		case <-database.stopSignal:
			return
		default:
		}

		if database.DB != nil {
			stats := database.DB.Stats()

			// Each pool (a dbresolver primary and every replica) gets its own series.
			var host, name string
			if database.config != nil {
				host, name = database.config.HostName, database.config.Database
			}

			metrics.SetGauge("app_sql_open_connections", float64(stats.OpenConnections),
				"hostname", host, "database", name)
			metrics.SetGauge("app_sql_inUse_connections", float64(stats.InUse),
				"hostname", host, "database", name)

			select {
			case <-time.After(frequency * time.Second):
			case <-database.stopSignal:
				return
			}
		}
	}
}

func printConnectionSuccessLog(status string, dbconfig *DBConfig, logger datasource.Logger) {
	logFunc := logger.Infof
	if status != "connected" {
		logFunc = logger.Debugf
	}

	if dbconfig.Dialect == sqlite {
		logFunc("%s to '%s' database", status, dbconfig.Database)
	} else {
		logFunc("%s to '%s' user to '%s' database at '%s'", status, dbconfig.User, dbconfig.Database, hostEndpoint(dbconfig))
	}
}

func printConnectionFailureLog(action string, dbconfig *DBConfig, logger datasource.Logger, err error) {
	if dbconfig.Dialect == sqlite {
		logger.Errorf("could not %s database '%s', error: %v", action, dbconfig.Database, err)
	} else {
		logger.Errorf("could not %s '%s' user to '%s' database at '%s', error: %v",
			action, dbconfig.User, dbconfig.Database, hostEndpoint(dbconfig), err)
	}
}

// hostEndpoint renders the "host:port" connection endpoint for logs, omitting the
// ":port" suffix when no port is set. Connector-based datasources (e.g. Cloud SQL
// with IAM auth) leave Port empty because the connector owns routing, so this keeps
// their logs from printing a dangling ':' after the host.
func hostEndpoint(dbconfig *DBConfig) string {
	if dbconfig.Port == "" {
		return dbconfig.HostName
	}

	return dbconfig.HostName + ":" + dbconfig.Port
}

// getMySQLTLSParam converts the generic DB_SSL_MODE to MySQL-specific TLS parameter.
// For custom CA certificates, set the DB_TLS_CA_CERT config.
func getMySQLTLSParam(sslMode string) string {
	switch strings.ToLower(sslMode) {
	case sslModeDisable, "false":
		return "" // No TLS - insecure
	case sslModePreferred:
		return "tls=preferred" // Try TLS, fallback to plain
	case requireSSLMode, "true":
		return tlsSkipVerify // TLS required but no cert validation
	case sslModeSkipVerify:
		return tlsSkipVerify // Explicit skip verification
	case sslModeVerifyCA, sslModeVerifyFull:
		return tlsCustom // Use custom TLS config with CA verification
	default:
		return "" // Default to no TLS
	}
}

// registerMySQLTLSConfig registers custom TLS configuration for MySQL if needed.
func registerMySQLTLSConfig(dbConfig *DBConfig, logger datasource.Logger) error {
	// Only for MySQL with verify-ca or verify-full
	if dbConfig.Dialect != dialectMysql {
		return nil
	}

	if !strings.Contains(strings.ToLower(dbConfig.SSLMode), "verify") {
		return nil // skip-verify doesn't need custom config
	}

	caCertPath := dbConfig.tlsCACert
	if caCertPath == "" {
		logger.Warn("DB_SSL_MODE=verify-ca requires DB_TLS_CA_CERT. Falling back to system CA pool")

		// Use system CA pool
		tlsConfig := &tls.Config{
			ServerName: getServerName(dbConfig.HostName),
			MinVersion: tls.VersionTLS12,
		}

		return mysql.RegisterTLSConfig("custom", tlsConfig)
	}

	// Load custom CA certificate
	caCert, err := os.ReadFile(caCertPath)
	if err != nil {
		return fmt.Errorf("failed to read CA certificate from %s: %w", caCertPath, err)
	}

	caCertPool := x509.NewCertPool()
	if !caCertPool.AppendCertsFromPEM(caCert) {
		return errFailedCACerts
	}

	tlsConfig := &tls.Config{
		RootCAs:    caCertPool,
		ServerName: dbConfig.HostName,
		MinVersion: tls.VersionTLS12,
	}

	// Optional: Support client certificates (mutual TLS)
	clientCertPath := dbConfig.tlsClientCert
	clientKeyPath := dbConfig.tlsClientKey

	if clientCertPath != "" && clientKeyPath != "" {
		clientCert, err := tls.LoadX509KeyPair(clientCertPath, clientKeyPath)
		if err != nil {
			return fmt.Errorf("failed to load client certificate: %w", err)
		}

		tlsConfig.Certificates = []tls.Certificate{clientCert}

		logger.Debug("loaded client certificate for mutual TLS")
	}

	return mysql.RegisterTLSConfig("custom", tlsConfig)
}

func getServerName(hostname string) string {
	// For localhost/127.0.0.1, use "localhost" explicitly
	if hostname == loopbackIPv4 || hostname == "::1" {
		return localhost
	}

	return hostname
}

// pgSSLRootCert returns the sslrootcert keyword for the libpq dialects, or "" when it must not be set.
// Only the verify modes get the CA file. With require, lib/pq would also check the server certificate
// against it once the file exists (lib/pq ssl.go, the libpq behavior), and require means encrypted but
// not checked.
func pgSSLRootCert(dbConfig *DBConfig) string {
	if dbConfig.tlsCACert == "" || (dbConfig.SSLMode != sslModeVerifyCA && dbConfig.SSLMode != sslModeVerifyFull) {
		return ""
	}

	return " sslrootcert=" + quotePGValue(dbConfig.tlsCACert)
}
