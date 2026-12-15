package nats

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

func TestNew_NilConfig(t *testing.T) {
	w := New(nil, logging.NewMockLogger(logging.DEBUG))

	require.NotNil(t, w.Client.Config, "a nil config must be replaced with an empty one")
	assert.Equal(t, &Config{}, w.Client.Config)
	assert.NotNil(t, w.Client.subManager)
}

func TestValidateConfigs(t *testing.T) {
	tests := []struct {
		name   string
		cfg    *Config
		expErr error
	}{
		{
			name:   "missing server",
			cfg:    &Config{Stream: StreamConfig{Subjects: []string{"s"}}, Consumer: "c"},
			expErr: errServerNotProvided,
		},
		{
			name:   "missing subjects",
			cfg:    &Config{Server: NATSServer, Consumer: "c"},
			expErr: errSubjectsNotProvided,
		},
		{
			name:   "missing consumer",
			cfg:    &Config{Server: NATSServer, Stream: StreamConfig{Subjects: []string{"s"}}},
			expErr: errConsumerNotProvided,
		},
		{
			name:   "valid",
			cfg:    &Config{Server: NATSServer, Stream: StreamConfig{Subjects: []string{"s"}}, Consumer: "c"},
			expErr: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expErr, validateConfigs(tt.cfg))
		})
	}
}

func TestValidateAndPrepare_MaxWait(t *testing.T) {
	const warning = "NATS MaxWait -1s is negative, using the default of 5s"

	tests := []struct {
		name     string
		maxWait  time.Duration
		expWait  time.Duration
		expWarns int
	}{
		{name: "negative is treated as unset, with one warning", maxWait: -time.Second, expWait: 0, expWarns: 1},
		{name: "unset stays unset", maxWait: 0, expWait: 0},
		{name: "positive is kept", maxWait: 2 * time.Second, expWait: 2 * time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{
				Server: NATSServer, Stream: StreamConfig{Subjects: []string{"s"}}, Consumer: "c", MaxWait: tt.maxWait,
			}

			var firstErr, secondErr error

			// Twice, as when Connect is called again.
			logs := testutil.StdoutOutputForFunc(func() {
				logger := logging.NewMockLogger(logging.WARN)

				firstErr = validateAndPrepare(cfg, logger)
				secondErr = validateAndPrepare(cfg, logger)
			})

			require.NoError(t, firstErr)
			require.NoError(t, secondErr)
			assert.Equal(t, tt.expWait, cfg.MaxWait)
			assert.Equal(t, tt.expWarns, strings.Count(logs, warning), "logs: %s", logs)
		})
	}
}

func TestConfig_fetchMaxWait(t *testing.T) {
	tests := []struct {
		name    string
		maxWait time.Duration
		exp     time.Duration
	}{
		{name: "unset uses the default", maxWait: 0, exp: 5 * time.Second},
		{name: "configured value is kept", maxWait: 2 * time.Second, exp: 2 * time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.exp, (&Config{MaxWait: tt.maxWait}).fetchMaxWait())
		})
	}
}
