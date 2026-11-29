package pgx

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	dialectPostgres    = "postgres"
	dialectSupabase    = "supabase"
	dialectCockroachDB = "cockroachdb"

	defaultPostgresPort    = "5432"
	defaultCockroachDBPort = "26257"

	sslModeDisable    = "disable"
	sslModeRequire    = "require"
	sslModeVerifyCA   = "verify-ca"
	sslModeVerifyFull = "verify-full"
)

var (
	errUnsupportedDialect = errors.New("pgx: unsupported DB_DIALECT; supported dialects are postgres, supabase and cockroachdb")
	errMissingHost        = errors.New("pgx: DB_HOST is empty")
	errClientCertKeyPair  = errors.New("pgx: DB_TLS_CLIENT_CERT and DB_TLS_CLIENT_KEY must be set together")
	errTLSWithSSLDisabled = errors.New("pgx: DB_TLS_* is set but DB_SSL_MODE is disable; " +
		"set DB_SSL_MODE to require, verify-ca or verify-full")
)

// settings holds the connection parameters parsed from the DB_* configuration.
// Pool sizing is not here: GoFr applies DB_MAX_*_CONNECTION itself when it wraps
// the connector, exactly as for its built-in driver.
type settings struct {
	host     string
	port     string
	user     string
	password string
	database string
	sslMode  string

	// connectTimeout is in whole seconds; 0 means no timeout.
	connectTimeout int

	caCert     string // DB_TLS_CA_CERT → sslrootcert
	clientCert string // DB_TLS_CLIENT_CERT → sslcert
	clientKey  string // DB_TLS_CLIENT_KEY → sslkey
}

// parseSettings reads the DB_* keys with the same rules as GoFr's built-in
// PostgreSQL support (pkg/gofr/datasource/sql), except that the default port
// follows the dialect and the DB_TLS_* certificate paths are applied.
func parseSettings(conf Config, logger Logger) (settings, error) {
	dialect := conf.Get("DB_DIALECT")

	defaultPort := defaultPostgresPort

	switch dialect {
	case dialectPostgres, dialectSupabase:
	case dialectCockroachDB:
		defaultPort = defaultCockroachDBPort
	default:
		return settings{}, errUnsupportedDialect
	}

	s := settings{
		host:           conf.Get("DB_HOST"),
		port:           conf.GetOrDefault("DB_PORT", defaultPort),
		user:           conf.Get("DB_USER"),
		password:       conf.Get("DB_PASSWORD"),
		database:       conf.Get("DB_NAME"),
		sslMode:        conf.GetOrDefault("DB_SSL_MODE", sslModeDisable),
		connectTimeout: connectTimeout(conf, logger),
		caCert:         conf.Get("DB_TLS_CA_CERT"),
		clientCert:     conf.Get("DB_TLS_CLIENT_CERT"),
		clientKey:      conf.Get("DB_TLS_CLIENT_KEY"),
	}

	if dialect == dialectSupabase {
		s.applySupabaseDefaults(conf, logger)
	}

	if s.host == "" {
		return settings{}, errMissingHost
	}

	if err := s.validateTLS(); err != nil {
		return settings{}, err
	}

	return s, nil
}

// validateTLS rejects certificate settings that would not take effect. pgx drops
// the TLS config entirely for sslmode=disable, so certificates set alongside it
// would be silently ignored on a plaintext connection.
func (s *settings) validateTLS() error {
	if s.sslMode == sslModeDisable && (s.caCert != "" || s.clientCert != "" || s.clientKey != "") {
		return errTLSWithSSLDisabled
	}

	if (s.clientCert == "") != (s.clientKey == "") {
		return errClientCertKeyPair
	}

	return nil
}

// applySupabaseDefaults follows setupSupabaseDefaults in GoFr core, except that a
// stricter verify-ca or verify-full mode is kept rather than lowered to require.
// The port is already 5432 when DB_PORT is unset, so only host, database and SSL
// mode remain.
func (s *settings) applySupabaseDefaults(conf Config, logger Logger) {
	if s.host == "" {
		if ref := conf.Get("SUPABASE_PROJECT_REF"); ref != "" {
			s.host = fmt.Sprintf("db.%s.supabase.co", ref)
		}
	}

	if s.database == "" {
		s.database = dialectPostgres
	}

	switch s.sslMode {
	case sslModeRequire, sslModeVerifyCA, sslModeVerifyFull:
	default:
		logger.Warnf("Supabase connections require SSL. Setting DB_SSL_MODE to 'require'")

		s.sslMode = sslModeRequire
	}
}

// connectTimeout reads DB_CONNECT_TIMEOUT as whole seconds. Unset or 0 means no
// timeout; a negative or non-numeric value is logged and ignored, as in GoFr core.
func connectTimeout(conf Config, logger Logger) int {
	raw := conf.Get("DB_CONNECT_TIMEOUT")
	if raw == "" {
		return 0
	}

	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 0 {
		logger.Warnf("invalid DB_CONNECT_TIMEOUT %q, expected a whole number of seconds; connecting without a timeout", raw)

		return 0
	}

	return seconds
}

// dsn renders the libpq keyword/value connection string pgx parses. Every value is
// quoted with quotePGValue, so a value containing a space or quote stays one token
// and cannot add another keyword.
func (s *settings) dsn() string {
	var b strings.Builder

	fmt.Fprintf(&b, "host=%s port=%s user=%s password=%s dbname=%s sslmode=%s",
		quotePGValue(s.host), quotePGValue(s.port), quotePGValue(s.user), quotePGValue(s.password),
		quotePGValue(s.database), quotePGValue(s.sslMode))

	if s.connectTimeout > 0 {
		fmt.Fprintf(&b, " connect_timeout=%d", s.connectTimeout)
	}

	if s.caCert != "" {
		fmt.Fprintf(&b, " sslrootcert=%s", quotePGValue(s.caCert))
	}

	if s.clientCert != "" {
		fmt.Fprintf(&b, " sslcert=%s sslkey=%s", quotePGValue(s.clientCert), quotePGValue(s.clientKey))
	}

	return b.String()
}

// quotePGValue renders a libpq connection-string value. Values without a space,
// single quote or backslash are returned as-is, keeping the common case readable.
// Anything else, including the empty string, is single-quoted with backslash
// escaping. It is the same rule as in gofr.dev/pkg/gofr/datasource/cloudsql.
func quotePGValue(v string) string {
	if v != "" && !strings.ContainsAny(v, " '\\") {
		return v
	}

	var b strings.Builder

	b.WriteByte('\'')

	for _, r := range v {
		if r == '\\' || r == '\'' {
			b.WriteByte('\\')
		}

		b.WriteRune(r)
	}

	b.WriteByte('\'')

	return b.String()
}
