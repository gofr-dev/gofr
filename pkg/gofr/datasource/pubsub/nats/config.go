package nats

import (
	"time"

	"gofr.dev/pkg/gofr/datasource/pubsub"
)

const batchSize = 100

// defaultMaxWait is how long a fetch waits for messages when Config.MaxWait is not set.
// It matches the value used in the documentation example.
const defaultMaxWait = 5 * time.Second

// Config defines the Client configuration.
type Config struct {
	Server      string
	CredsFile   string
	Stream      StreamConfig
	Consumer    string
	MaxWait     time.Duration
	MaxPullWait int
}

// StreamConfig holds stream settings for NATS jStream.
type StreamConfig struct {
	Stream     string
	Subjects   []string
	MaxDeliver int
	MaxWait    time.Duration
	MaxBytes   int64
	Storage    string
	Retention  string
	MaxAge     time.Duration
}

// New creates a new Client.
func New(cfg *Config, logger pubsub.Logger) *PubSubWrapper {
	if cfg == nil {
		cfg = &Config{}
	}

	client := &Client{
		Config:     cfg,
		subManager: newSubscriptionManager(batchSize),
		logger:     logger,
	}

	return &PubSubWrapper{Client: client}
}

// validateConfigs validates the configuration for NATS jStream.
func validateConfigs(conf *Config) error {
	if conf.Server == "" {
		return errServerNotProvided
	}

	if len(conf.Stream.Subjects) == 0 {
		return errSubjectsNotProvided
	}

	if conf.Consumer == "" {
		return errConsumerNotProvided
	}

	if conf.MaxWait < 0 {
		return errInvalidMaxWait
	}

	return nil
}

// fetchMaxWait returns the wait to pass to a fetch: MaxWait, or defaultMaxWait when it is not set.
// nats.go rejects a zero wait, so the raw field must never reach FetchMaxWait.
func (c *Config) fetchMaxWait() time.Duration {
	if c.MaxWait > 0 {
		return c.MaxWait
	}

	return defaultMaxWait
}
