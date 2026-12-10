package kafka

import (
	"strings"
	"testing"

	"github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

func TestNew_UnsupportedOffsetFallsBackToLatest(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	testCases := []struct {
		offset      int
		want        int
		expectError bool
	}{
		{offset: 10, want: -1, expectError: true},
		{offset: 1, want: -1, expectError: true},
		{offset: -3, want: -1, expectError: true},
		{offset: -5, want: -1, expectError: true},
		{offset: 0, want: 0},
		{offset: -1, want: -1},
		{offset: -2, want: -2},
	}

	for _, tc := range testCases {
		conf := &Config{
			Brokers:         []string{"kafka-broker"},
			ConsumerGroupID: "consumer",
			BatchBytes:      1,
			BatchSize:       1,
			BatchTimeout:    1,
			OffSet:          tc.offset,
		}

		var client *kafkaClient

		logs := testutil.StderrOutputForFunc(func() {
			client = New(conf, logging.NewMockLogger(logging.ERROR), NewMockMetrics(ctrl))
		})

		require.NotNil(t, client)
		t.Cleanup(func() { _ = client.Close() })

		assert.Equal(t, tc.want, client.config.OffSet, "offset %d", tc.offset)
		assert.Equal(t, tc.offset, conf.OffSet, "caller's config must not be modified")
		assert.Equal(t, tc.expectError, strings.Contains(logs, "unsupported PUBSUB_OFFSET"), "offset %d, logs: %s", tc.offset, logs)
	}
}

func TestKafkaClient_Subscribe_ReaderBuildErrorReturnsError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)
	mockConnection := NewMockConnection(ctrl)

	k := &kafkaClient{
		dialer: &kafka.Dialer{},
		conn:   &multiConn{conns: []Connection{mockConnection}},
		logger: logging.NewMockLogger(logging.ERROR),
		config: Config{
			ConsumerGroupID: "consumer",
			Brokers:         []string{"kafkabroker"},
			// Set directly to bypass kafka.New, so kafka-go rejects it in NewReader.
			OffSet: 10,
		},
		metrics: mockMetrics,
	}

	mockConnection.EXPECT().Controller().Return(kafka.Broker{}, nil)
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count", "topic", "test",
		"consumer_group", gomock.Any())

	var err error

	assert.NotPanics(t, func() {
		_, err = k.Subscribe(t.Context(), "test")
	})

	require.ErrorIs(t, err, errInvalidReaderConfig)
	assert.True(t, k.mu.TryLock(), "reader map lock must be released")

	k.mu.Unlock()

	assert.Nil(t, k.reader["test"])
}
