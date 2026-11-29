package pgx

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"log"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

var (
	errParseConfig   = errors.New("pgx: parse connection config")
	errInvalidConfig = errors.New("invalid connection settings")
)

// Config is the read-only configuration accessor the module needs. It is defined
// here, rather than importing GoFr's config package, so this module never depends
// on GoFr core. GoFr's app.Config satisfies it.
type Config interface {
	Get(key string) string
	GetOrDefault(key, defaultValue string) string
}

// Logger receives configuration warnings, such as an invalid DB_CONNECT_TIMEOUT.
// GoFr's app.Logger() satisfies it.
type Logger interface {
	Warnf(format string, args ...any)
}

// Option configures a Connector.
type Option func(*Connector)

// WithLogger sends the module's configuration warnings to logger, normally
// app.Logger(). Without it they are written to standard error by Go's log package.
func WithLogger(logger Logger) Option {
	return func(c *Connector) {
		if logger != nil {
			c.logger = logger
		}
	}
}

// Connector builds a pgx database/sql driver.Connector from the DB_* configuration.
// Pass it to GoFr's App.AddSQLDB, which calls Connect and wraps the result in
// GoFr's standard SQL datasource.
type Connector struct {
	conf   Config
	logger Logger
}

// New returns a Connector that reads its configuration from conf. Nothing is
// parsed or dialed here; App.AddSQLDB calls Connect:
//
//	app.AddSQLDB(pgx.New(app.Config, pgx.WithLogger(app.Logger())))
func New(conf Config, opts ...Option) *Connector {
	c := &Connector{conf: conf, logger: stdLogger{}}

	for _, opt := range opts {
		opt(c)
	}

	return c
}

// Connect parses the configuration and returns a pgx driver.Connector. It does
// not dial: GoFr pings the pool after opening it. The cleanup is always nil,
// because the connector holds nothing that database/sql does not close itself.
func (c *Connector) Connect() (driver.Connector, func() error, error) {
	s, err := parseSettings(c.conf, c.logger)
	if err != nil {
		return nil, nil, err
	}

	cfg, err := pgx.ParseConfig(s.dsn())
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errParseConfig, maskedParseError(&s))
	}

	return stdlib.GetConnector(*cfg), nil, nil
}

// maskedParseError returns the parse error for s with the password replaced.
// pgx's ParseConfigError prints the connection string and only redacts the
// password on a best-effort basis (a quote inside the value defeats it), and
// AddSQLDB logs this error. A quoted value cannot make the parse fail, so
// parsing again with a placeholder password reproduces the same failure without
// the secret in it.
func maskedParseError(s *settings) error {
	masked := *s
	masked.password = "xxxxx"

	if _, err := pgx.ParseConfig(masked.dsn()); err != nil {
		return err
	}

	return errInvalidConfig
}

// stdLogger is the fallback when no Logger is given, so warnings are never lost.
type stdLogger struct{}

func (stdLogger) Warnf(format string, args ...any) {
	log.Printf("WARN pgx: "+format, args...)
}
