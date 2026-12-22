package container

import (
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr/config"
)

const (
	// healthCacheTTLKey configures how long a health result may be served without re-checking the
	// backends. Unset means no caching, so upgrading GoFr never silently starts serving a stale
	// health body; 5s is the value to set for a service whose probes outpace its backends.
	// The metrics server's /health route is new, so it has no such history: while this is unset it
	// caches for 5s on its own; see metricsHealthCacheTTL in package gofr.
	healthCacheTTLKey = "HEALTH_CACHE_TTL"

	// healthCheckTimeoutKey bounds one round of checks. Unset means the round is bounded only by
	// each backend client's own timeout, which is how GoFr has always behaved.
	healthCheckTimeoutKey = "HEALTH_CHECK_TIMEOUT"

	// healthStrictKey makes a DOWN from the report-only datasources (ScyllaDB, SurrealDB and
	// ArangoDB) change the overall status. Off by default so that adding their checks never turns an
	// UP app DEGRADED, and a readiness probe 503, on an upgrade.
	healthStrictKey = "HEALTH_CHECK_STRICT"

	// healthDatasourceTimeoutKey bounds each report-only datasource check on its own. Unlike the two
	// keys above it defaults to on, because the ArangoDB client has no timeout of its own and these
	// checks are new, so there is no existing behavior to preserve.
	healthDatasourceTimeoutKey = "HEALTH_DATASOURCE_TIMEOUT"

	// defaultDatasourceTimeout is the per-check limit when HEALTH_DATASOURCE_TIMEOUT is unset or unusable.
	defaultDatasourceTimeout = 5 * time.Second

	// reportOnlyGrace is the longest a health call waits for a report-only check it has started.
	reportOnlyGrace = 500 * time.Millisecond
)

// healthDuration reads one of the health duration settings. Both default to disabled, so anything
// that is not a usable positive duration -- unset, "0", "disabled", unparsable, or negative --
// turns the feature off. The two malformed cases are logged, because they are almost always a typo
// in a config file rather than an intent to disable.
func (c *Container) healthDuration(conf config.Config, key string) time.Duration {
	value := strings.TrimSpace(conf.Get(key))

	if value == "" || value == "0" || strings.EqualFold(value, "disabled") {
		return 0
	}

	d, err := time.ParseDuration(value)
	if err != nil {
		c.logHealthConfigWarningf("invalid %s value %q, disabling it", key, value)

		return 0
	}

	if d < 0 {
		c.logHealthConfigWarningf("negative %s value %q, disabling it", key, value)

		return 0
	}

	return d
}

// healthStrict reads HEALTH_CHECK_STRICT. Anything that is not a boolean is logged and treated as
// false, the safe default: a typo must not flip the overall status of a running service.
func (c *Container) healthStrict(conf config.Config) bool {
	value := strings.TrimSpace(conf.Get(healthStrictKey))
	if value == "" {
		return false
	}

	strict, err := strconv.ParseBool(value)
	if err != nil {
		c.logHealthConfigWarningf("invalid %s value %q, keeping it off", healthStrictKey, value)

		return false
	}

	return strict
}

// healthDatasourceTimeout reads HEALTH_DATASOURCE_TIMEOUT. It is a sibling of healthDuration rather
// than a parameter of it because the defaults differ: here unset means 5s and only an explicit "0" or
// "disabled" removes the limit, while a malformed or negative value keeps the 5s default.
func (c *Container) healthDatasourceTimeout(conf config.Config) time.Duration {
	value := strings.TrimSpace(conf.Get(healthDatasourceTimeoutKey))

	if value == "" {
		return defaultDatasourceTimeout
	}

	if value == "0" || strings.EqualFold(value, "disabled") {
		return 0
	}

	d, err := time.ParseDuration(value)
	if err != nil {
		c.logHealthConfigWarningf("invalid %s value %q, keeping %s", healthDatasourceTimeoutKey, value, defaultDatasourceTimeout)

		return defaultDatasourceTimeout
	}

	if d < 0 {
		c.logHealthConfigWarningf("negative %s value %q, keeping %s", healthDatasourceTimeoutKey, value, defaultDatasourceTimeout)

		return defaultDatasourceTimeout
	}

	return d
}

// logHealthConfigWarning tolerates a nil Logger: healthDuration is reachable from a Container built
// in a test without one.
func (c *Container) logHealthConfigWarningf(format string, args ...any) {
	if c.Logger == nil {
		return
	}

	c.Logger.Warnf(format, args...)
}
