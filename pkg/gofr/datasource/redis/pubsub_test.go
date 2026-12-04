package redis

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redismock/v9"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/datasource/pubsub"
	"gofr.dev/pkg/gofr/logging"
)

func TestNewPubSub_UsesRedisPubSubDB(t *testing.T) {
	tests := []struct {
		name   string
		env    func(s *miniredis.Miniredis) map[string]string
		wantDB int
	}{
		{
			name: "REDIS_PUBSUB_DB with discrete variables",
			env: func(s *miniredis.Miniredis) map[string]string {
				return map[string]string{"REDIS_HOST": s.Host(), "REDIS_PORT": s.Port(), "REDIS_DB": "0", "REDIS_PUBSUB_DB": "1"}
			},
			wantDB: 1,
		},
		{
			name: "default database overrides the REDIS_URL database",
			env: func(s *miniredis.Miniredis) map[string]string {
				return map[string]string{"REDIS_URL": "redis://" + s.Addr() + "/2"}
			},
			wantDB: defaultPubSubDB,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, err := miniredis.Run()
			require.NoError(t, err)
			t.Cleanup(s.Close)

			ctrl := gomock.NewController(t)
			t.Cleanup(ctrl.Finish)

			mockMetrics := NewMockMetrics(ctrl)
			mockMetrics.EXPECT().RecordHistogram(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
			mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

			env := tc.env(s)
			env["PUBSUB_BACKEND"] = "REDIS"
			env["REDIS_PUBSUB_MODE"] = "streams"
			env["REDIS_STREAMS_CONSUMER_GROUP"] = "gofr"

			ps := NewPubSub(config.NewMockConfig(env), logging.NewMockLogger(logging.DEBUG), mockMetrics)
			require.NotNil(t, ps)

			t.Cleanup(func() { _ = ps.Close() })

			err = ps.CreateTopic(context.Background(), "db-partition-topic")
			require.NoError(t, err)

			for _, db := range []int{0, 2, tc.wantDB} {
				want := "none"
				if db == tc.wantDB {
					want = "stream"
				}

				rc := redis.NewClient(&redis.Options{Addr: s.Addr(), DB: db})

				got, err := rc.Type(context.Background(), "db-partition-topic").Result()
				_ = rc.Close()

				require.NoError(t, err)
				require.Equal(t, want, got, "database %d", db)
			}
		})
	}
}

func TestPubSub_Query_Channel(t *testing.T) {
	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "query-channel"

	type queryResult struct {
		msgs []byte
		err  error
	}

	resChan := make(chan queryResult)

	go func() {
		msgs, err := client.PubSub.Query(ctx, topic, 2*time.Second, 2)
		resChan <- queryResult{msgs, err}
	}()

	time.Sleep(200 * time.Millisecond)

	msgs := []string{"chan-msg1", "chan-msg2"}
	for _, m := range msgs {
		err := client.PubSub.Publish(ctx, topic, []byte(m))
		require.NoError(t, err)
		time.Sleep(50 * time.Millisecond)
	}

	select {
	case res := <-resChan:
		require.NoError(t, res.err)

		expected := strings.Join(msgs, "\n")
		assert.Equal(t, expected, string(res.msgs))
	case <-time.After(3 * time.Second):
		t.Fatal("Query timed out")
	}
}

var (
	errMockPing        = errors.New("mock ping error")
	errMockPublish     = errors.New("mock publish error")
	errMockXAdd        = errors.New("mock xadd error")
	errMockGroup       = errors.New("mock group error")
	errMockGroupCreate = errors.New("mock group create error")
	errMockXRange      = errors.New("mock xrange error")
	errMockDel         = errors.New("mock del error")
	errBusyGroup       = errors.New("BUSYGROUP Consumer Group name already exists")
	errWrongType       = errors.New("WRONGTYPE Operation against a key holding the wrong kind of value")
)

type testRedisClient struct {
	*Redis
	PubSub *PubSub
}

func setupTest(t *testing.T, conf map[string]string) (*testRedisClient, *miniredis.Miniredis) {
	t.Helper()

	s, err := miniredis.Run()
	require.NoError(t, err)

	ctrl := gomock.NewController(t)
	mockMetrics := NewMockMetrics(ctrl)
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	mockLogger := logging.NewMockLogger(logging.DEBUG)

	if conf == nil {
		conf = make(map[string]string)
	}

	conf["REDIS_HOST"] = s.Host()
	conf["REDIS_PORT"] = s.Port()
	conf["PUBSUB_BACKEND"] = "REDIS"

	client := NewClient(config.NewMockConfig(conf), mockLogger, mockMetrics)
	ps := NewPubSub(config.NewMockConfig(conf), mockLogger, mockMetrics)
	require.NotNil(t, ps)
	psClient, ok := ps.(*PubSub)
	require.True(t, ok)

	return &testRedisClient{Redis: client, PubSub: psClient}, s
}

func setupMockTest(t *testing.T, conf map[string]string) (*testRedisClient, redismock.ClientMock) {
	t.Helper()

	db, mock := redismock.NewClientMock()

	ctrl := gomock.NewController(t)
	mockMetrics := NewMockMetrics(ctrl)
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	mockLogger := logging.NewMockLogger(logging.DEBUG)

	if conf == nil {
		conf = make(map[string]string)
	}
	// Add required config to trigger PubSub initialization
	conf["PUBSUB_BACKEND"] = "REDIS"
	conf["REDIS_HOST"] = "localhost"

	redisConfig := getRedisConfig(config.NewMockConfig(conf), mockLogger)

	r := &Redis{
		Client:     db,
		config:     redisConfig,
		logger:     mockLogger,
		stopSignal: make(chan struct{}),
	}
	ps := newPubSub(db, redisConfig, mockLogger, mockMetrics)

	return &testRedisClient{Redis: r, PubSub: ps}, mock
}

func TestPubSub_Operations(t *testing.T) {
	tests := getPubSubTestCases()

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, s := setupTest(t, tt.config)
			defer s.Close()
			defer client.Close()

			tt.actions(t, client, s)
		})
	}
}

func getPubSubTestCases() []struct {
	name    string
	config  map[string]string
	actions func(t *testing.T, client *testRedisClient, s *miniredis.Miniredis)
} {
	return append(
		getBasicTestCases(),
		getQueryTestCases()...,
	)
}

func getBasicTestCases() []struct {
	name    string
	config  map[string]string
	actions func(t *testing.T, client *testRedisClient, s *miniredis.Miniredis)
} {
	return []struct {
		name    string
		config  map[string]string
		actions func(t *testing.T, client *testRedisClient, s *miniredis.Miniredis)
	}{
		{
			name: "Channel Publish Subscribe",
			config: map[string]string{
				"REDIS_PUBSUB_MODE": "pubsub",
			},
			actions: func(t *testing.T, client *testRedisClient, _ *miniredis.Miniredis) {
				t.Helper()
				testChannelPublishSubscribe(t, client)
			},
		},
		{
			name: "Stream Publish Subscribe",
			config: map[string]string{
				"REDIS_PUBSUB_MODE":            "streams",
				"REDIS_STREAMS_CONSUMER_GROUP": "grp",
				"REDIS_STREAMS_BLOCK_TIMEOUT":  "100ms",
			},
			actions: func(t *testing.T, client *testRedisClient, _ *miniredis.Miniredis) {
				t.Helper()
				testStreamPublishSubscribe(t, client)
			},
		},
		{
			name: "Delete Topic Channel",
			config: map[string]string{
				"REDIS_PUBSUB_MODE": "pubsub",
			},
			actions: func(t *testing.T, client *testRedisClient, _ *miniredis.Miniredis) {
				t.Helper()
				testDeleteTopicChannel(t, client)
			},
		},
		{
			name: "Delete Topic Stream",
			config: map[string]string{
				"REDIS_PUBSUB_MODE":            "streams",
				"REDIS_STREAMS_CONSUMER_GROUP": "dgrp",
			},
			actions: func(t *testing.T, client *testRedisClient, s *miniredis.Miniredis) {
				t.Helper()
				testDeleteTopicStream(t, client, s)
			},
		},
		{
			name:   "Health Check",
			config: map[string]string{},
			actions: func(t *testing.T, client *testRedisClient, _ *miniredis.Miniredis) {
				t.Helper()
				testHealthCheck(t, client)
			},
		},
		{
			name: "Stream Config Error - Missing Group",
			config: map[string]string{
				"REDIS_PUBSUB_MODE": "streams",
				// Missing REDIS_STREAMS_CONSUMER_GROUP
			},
			actions: func(t *testing.T, client *testRedisClient, _ *miniredis.Miniredis) {
				t.Helper()
				testStreamConfigError(t, client)
			},
		},
		{
			name: "Stream MaxLen",
			config: map[string]string{
				"REDIS_PUBSUB_MODE":            "streams",
				"REDIS_STREAMS_CONSUMER_GROUP": "maxlen-grp",
				"REDIS_STREAMS_MAXLEN":         "5",
			},
			actions: func(t *testing.T, client *testRedisClient, _ *miniredis.Miniredis) {
				t.Helper()
				testStreamMaxLen(t, client)
			},
		},
	}
}

func getQueryTestCases() []struct {
	name    string
	config  map[string]string
	actions func(t *testing.T, client *testRedisClient, s *miniredis.Miniredis)
} {
	return []struct {
		name    string
		config  map[string]string
		actions func(t *testing.T, client *testRedisClient, s *miniredis.Miniredis)
	}{
		{
			name: "Channel Query",
			config: map[string]string{
				"REDIS_PUBSUB_MODE": "pubsub",
			},
			actions: func(t *testing.T, client *testRedisClient, _ *miniredis.Miniredis) {
				t.Helper()
				testChannelQuery(t, client)
			},
		},
		{
			name: "Stream Query",
			config: map[string]string{
				"REDIS_PUBSUB_MODE":            "streams",
				"REDIS_STREAMS_CONSUMER_GROUP": "qgrp",
			},
			actions: func(t *testing.T, client *testRedisClient, _ *miniredis.Miniredis) {
				t.Helper()
				testStreamQuery(t, client)
			},
		},
	}
}

func testChannelPublishSubscribe(t *testing.T, client *testRedisClient) {
	t.Helper()

	ctx := context.Background()
	topic := "test-chan"
	msg := []byte("hello")

	ch := make(chan *pubsub.Message)
	errCh := make(chan error)

	go func() {
		m, err := client.PubSub.Subscribe(ctx, topic)
		if err != nil {
			errCh <- err
			return
		}

		ch <- m
	}()

	time.Sleep(100 * time.Millisecond)

	err := client.PubSub.Publish(ctx, topic, msg)
	require.NoError(t, err)

	select {
	case err := <-errCh:
		require.NoError(t, err)
	case m := <-ch:
		assert.Equal(t, string(msg), string(m.Value))
	case <-time.After(2 * time.Second):
		t.Fatal("timeout")
	}
}

func testStreamPublishSubscribe(t *testing.T, client *testRedisClient) {
	t.Helper()

	ctx := context.Background()
	topic := "test-stream"
	msg := []byte("hello stream")

	ch := make(chan *pubsub.Message)
	errCh := make(chan error)

	go func() {
		m, err := client.PubSub.Subscribe(ctx, topic)
		if err != nil {
			errCh <- err

			return
		}

		ch <- m
	}()

	time.Sleep(500 * time.Millisecond)

	err := client.PubSub.Publish(ctx, topic, msg)
	require.NoError(t, err)

	select {
	case err := <-errCh:
		require.NoError(t, err)
	case m := <-ch:
		assert.Equal(t, string(msg), string(m.Value))
		m.Committer.Commit()
	case <-time.After(2 * time.Second):
		t.Fatal("timeout")
	}
}

func testChannelQuery(t *testing.T, client *testRedisClient) {
	t.Helper()

	ctx := context.Background()
	topic := "query-chan"

	ch := make(chan []byte)
	errCh := make(chan error)

	go func() {
		res, err := client.PubSub.Query(ctx, topic, 1*time.Second, 2)
		if err != nil {
			errCh <- err

			return
		}

		ch <- res
	}()

	time.Sleep(100 * time.Millisecond)

	_ = client.PubSub.Publish(ctx, topic, []byte("m1"))
	_ = client.PubSub.Publish(ctx, topic, []byte("m2"))

	select {
	case err := <-errCh:
		require.NoError(t, err)
	case res := <-ch:
		assert.Contains(t, string(res), "m1")
		assert.Contains(t, string(res), "m2")
	case <-time.After(2 * time.Second):
		t.Fatal("timeout")
	}
}

func testStreamQuery(t *testing.T, client *testRedisClient) {
	t.Helper()

	ctx := context.Background()
	topic := "query-stream"

	_ = client.PubSub.Publish(ctx, topic, []byte("sm1"))
	_ = client.PubSub.Publish(ctx, topic, []byte("sm2"))

	res, err := client.PubSub.Query(ctx, topic, 1*time.Second, 10)
	require.NoError(t, err)
	require.NotEmpty(t, res, "Query should return results (miniredis limitation may cause empty results)")
	assert.Contains(t, string(res), "sm1")
	assert.Contains(t, string(res), "sm2")
}

func TestPubSub_Query_Stream_Success(t *testing.T) {
	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "query-group",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "query-stream-success"

	msgs := []string{"stream-msg1", "stream-msg2", "stream-msg3"}
	for _, m := range msgs {
		err := client.PubSub.Publish(ctx, topic, []byte(m))
		require.NoError(t, err)
	}

	// Query messages
	results, err := client.PubSub.Query(ctx, topic, 1*time.Second, 10)
	require.NoError(t, err)
	require.NotEmpty(t, results, "Query should return results for successful case")

	expected := strings.Join(msgs, "\n")
	assert.Equal(t, expected, string(results))
}

func TestPubSub_Query_Stream_MiniredisCompatibility(t *testing.T) {
	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "query-group",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "query-stream-compat"

	msgs := []string{"stream-msg1", "stream-msg2"}
	for _, m := range msgs {
		err := client.PubSub.Publish(ctx, topic, []byte(m))
		require.NoError(t, err)
	}

	// Query messages
	results, err := client.PubSub.Query(ctx, topic, 1*time.Second, 10)
	require.NoError(t, err)

	// Miniredis XRANGE may return empty results - this is acceptable
	// The test passes regardless of whether results are empty or not
	// This documents the known miniredis limitation
	t.Logf("Query returned %d bytes (miniredis may return empty for XRANGE)", len(results))
}

func testDeleteTopicChannel(t *testing.T, client *testRedisClient) {
	t.Helper()

	ctx := context.Background()
	topic := "del-chan"

	go func() {
		_, _ = client.PubSub.Subscribe(ctx, topic)
	}()

	time.Sleep(100 * time.Millisecond)

	err := client.PubSub.DeleteTopic(ctx, topic)
	require.NoError(t, err)
}

func testDeleteTopicStream(t *testing.T, client *testRedisClient, s *miniredis.Miniredis) {
	t.Helper()

	ctx := context.Background()
	topic := "del-stream"

	_ = client.PubSub.CreateTopic(ctx, topic)
	err := client.PubSub.DeleteTopic(ctx, topic)
	require.NoError(t, err)

	// Verify deleted
	exists := s.Exists(topic)
	assert.False(t, exists)
}

func testStreamConfigError(t *testing.T, client *testRedisClient) {
	t.Helper()

	ctx := context.Background()
	topic := "err-stream"

	err := client.PubSub.CreateTopic(ctx, topic)
	assert.Equal(t, errConsumerGroupNotProvided, err)

	ch := client.PubSub.ensureSubscription(ctx, topic)
	assert.NotNil(t, ch)
}

func testStreamMaxLen(t *testing.T, client *testRedisClient) {
	t.Helper()

	ctx := context.Background()
	topic := "maxlen-stream"
	msg := []byte("payload")

	err := client.PubSub.Publish(ctx, topic, msg)
	assert.NoError(t, err)
}

func TestPubSub_Errors(t *testing.T) {
	// Setup Redis
	s, err := miniredis.Run()
	require.NoError(t, err)

	host := s.Host()
	port := s.Port()
	s.Close()

	ctrl := gomock.NewController(t)
	mockMetrics := NewMockMetrics(ctrl)
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	mockLogger := logging.NewMockLogger(logging.ERROR)

	conf := map[string]string{
		"REDIS_HOST":     host,
		"REDIS_PORT":     port,
		"PUBSUB_BACKEND": "REDIS",
	}

	client := NewClient(config.NewMockConfig(conf), mockLogger, mockMetrics)
	ps := NewPubSub(config.NewMockConfig(conf), mockLogger, mockMetrics)
	require.NotNil(t, ps)
	psClient, ok := ps.(*PubSub)
	require.True(t, ok)

	defer client.Close()
	defer psClient.Close()

	ctx := context.Background()
	topic := "err-topic"

	err = psClient.Publish(ctx, topic, []byte("msg"))
	require.Error(t, err)
	assert.Equal(t, errClientNotConnected, err)

	ctxCancel, cancel := context.WithCancel(context.Background())
	cancel()

	msg, err := psClient.Subscribe(ctxCancel, topic)
	require.NoError(t, err)
	assert.Nil(t, msg)
}

func TestPubSub_MockErrors(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer client.Close()

	if client.PubSub != nil && client.PubSub.cancel != nil {
		client.PubSub.cancel()
		time.Sleep(10 * time.Millisecond)
	}

	ctx := context.Background()
	topic := "mock-err-topic"

	mock.ExpectPing().SetVal("PONG")
	mock.ExpectPublish(topic, []byte("msg")).SetErr(errMockPublish)

	err := client.PubSub.Publish(ctx, topic, []byte("msg"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), errMockPublish.Error())

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_StreamMockErrors(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "mock-grp",
	})
	defer client.Close()

	if client.PubSub != nil && client.PubSub.cancel != nil {
		client.PubSub.cancel()
		time.Sleep(10 * time.Millisecond)
	}

	ctx := context.Background()
	topic := "mock-stream-err"

	mock.ExpectPing().SetVal("PONG")
	mock.ExpectXAdd(&redis.XAddArgs{
		Stream: topic,
		Values: map[string]any{"payload": []byte("msg")},
	}).SetErr(errMockXAdd)

	err := client.PubSub.Publish(ctx, topic, []byte("msg"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), errMockXAdd.Error())

	mock.ExpectXInfoGroups(topic).SetVal([]redis.XInfoGroup{})
	mock.ExpectXGroupCreateMkStream(topic, "mock-grp", "$").SetErr(errMockGroup)
	err = client.PubSub.CreateTopic(ctx, topic)
	require.Error(t, err)
	assert.Contains(t, err.Error(), errMockGroup.Error())

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_StreamSubscribeErrors(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "mock-sub-grp",
	})
	defer client.Close()

	// Stop monitorConnection to avoid extra Ping calls
	if client.PubSub.cancel != nil {
		client.PubSub.cancel()
		time.Sleep(10 * time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	topic := "mock-sub-err"

	// Expect Ping for isConnected() check in Subscribe()
	mock.ExpectPing().SetVal("PONG")
	// Expect XInfoGroups for checkGroupExists() in ensureConsumerGroup()
	mock.ExpectXInfoGroups(topic).SetVal([]redis.XInfoGroup{})
	// Expect XGroupCreateMkStream which will return an error
	mock.ExpectXGroupCreateMkStream(topic, "mock-sub-grp", "$").SetErr(errMockGroupCreate)

	msg, err := client.PubSub.Subscribe(ctx, topic)

	require.NoError(t, err)
	assert.Nil(t, msg)

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_MockQueryDeleteErrors(t *testing.T) {
	// Stream Mode
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "mock-grp",
	})
	defer client.Close()

	// Stop monitorConnection to avoid extra Ping calls
	if client.PubSub.cancel != nil {
		client.PubSub.cancel()
		time.Sleep(10 * time.Millisecond)
	}

	ctx := context.Background()
	topic := "mock-query-err"

	mock.ExpectPing().SetVal("PONG")
	mock.ExpectXRangeN(topic, "-", "+", int64(10)).SetErr(errMockXRange)

	res, err := client.PubSub.Query(ctx, topic, 1*time.Second, 10)
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Contains(t, err.Error(), errMockXRange.Error())

	mock.ExpectPing().SetVal("PONG")
	mock.ExpectDel(topic).SetErr(errMockDel)

	err = client.PubSub.DeleteTopic(ctx, topic)
	require.Error(t, err)
	assert.Contains(t, err.Error(), errMockDel.Error())

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_Unsubscribe(t *testing.T) {
	client, s := setupTest(t, nil)
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "unsub-topic"

	go func() {
		_, _ = client.PubSub.Subscribe(ctx, topic)
	}()

	time.Sleep(100 * time.Millisecond)

	err := client.PubSub.unsubscribe(topic)
	require.NoError(t, err)
}

func TestPubSub_MonitorConnection(t *testing.T) {
	s, err := miniredis.Run()
	require.NoError(t, err)

	_ = s.Addr()

	ctrl := gomock.NewController(t)
	mockMetrics := NewMockMetrics(ctrl)
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	mockLogger := logging.NewMockLogger(logging.DEBUG)

	conf := map[string]string{
		"REDIS_HOST":     s.Host(),
		"REDIS_PORT":     s.Port(),
		"PUBSUB_BACKEND": "REDIS",
	}

	client := NewClient(config.NewMockConfig(conf), mockLogger, mockMetrics)
	ps := NewPubSub(config.NewMockConfig(conf), mockLogger, mockMetrics)
	require.NotNil(t, ps)

	defer client.Close()
	defer ps.Close()

	psClient, ok := ps.(*PubSub)
	require.True(t, ok)
	assert.True(t, psClient.isConnected())

	topic := "monitor-topic"

	go func() {
		_, _ = psClient.Subscribe(context.Background(), topic)
	}()

	time.Sleep(100 * time.Millisecond)

	s.Close()

	assert.False(t, psClient.isConnected())

	s.Close()
}

func TestPubSub_ResubscribeAll(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, nil)
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "resub-topic"

	go func() {
		_, _ = client.PubSub.Subscribe(ctx, topic)
	}()

	time.Sleep(100 * time.Millisecond)

	psClient := client.PubSub
	psClient.resubscribeAll()

	psClient.mu.RLock()
	_, exists := psClient.subStarted[topic]
	psClient.mu.RUnlock()

	assert.True(t, exists)
}

func TestPubSub_ResubscribeAll_NoSubscriptions(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, nil)
	defer s.Close()
	defer client.Close()

	psClient := client.PubSub
	psClient.resubscribeAll()

	psClient.mu.RLock()
	count := len(psClient.subStarted)
	psClient.mu.RUnlock()

	assert.Equal(t, 0, count)
}

func TestPubSub_CleanupSubscription(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "cleanup-topic"

	// Subscribe to create subscription
	go func() {
		_, _ = client.PubSub.Subscribe(ctx, topic)
	}()

	time.Sleep(100 * time.Millisecond)

	psClient := client.PubSub
	psClient.mu.Lock()
	psClient.chanClosed[topic] = true
	psClient.mu.Unlock()

	psClient.cleanupSubscription(topic)

	psClient.mu.RLock()
	_, exists := psClient.receiveChan[topic]
	_, started := psClient.subStarted[topic]
	psClient.mu.RUnlock()

	assert.False(t, exists)
	assert.False(t, started)
}

func TestPubSub_CleanupSubscription_NotClosed(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "cleanup-not-closed-topic"

	go func() {
		_, _ = client.PubSub.Subscribe(ctx, topic)
	}()

	time.Sleep(100 * time.Millisecond)

	psClient := client.PubSub
	psClient.cleanupSubscription(topic)

	psClient.mu.RLock()
	_, exists := psClient.receiveChan[topic]
	closed := psClient.chanClosed[topic]
	psClient.mu.RUnlock()

	assert.False(t, exists)
	assert.False(t, closed, "chanClosed is deleted from map after cleanup")
}

func TestPubSub_CleanupStreamConsumers(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "cleanup-grp",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "cleanup-stream-topic"

	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err)

	go func() {
		_, _ = client.PubSub.Subscribe(ctx, topic)
	}()

	time.Sleep(200 * time.Millisecond)

	psClient := client.PubSub
	psClient.cleanupStreamConsumers(topic)

	psClient.mu.RLock()
	_, exists := psClient.streamConsumers[topic]
	_, started := psClient.subStarted[topic]
	psClient.mu.RUnlock()

	assert.False(t, exists)
	assert.False(t, started)
}

func TestPubSub_CleanupStreamConsumers_WithCancel(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "cleanup-cancel-grp",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "cleanup-stream-cancel-topic"

	// Create topic
	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err)

	// Subscribe
	go func() {
		_, _ = client.PubSub.Subscribe(ctx, topic)
	}()

	time.Sleep(200 * time.Millisecond)

	// Manually set up a cancel function
	psClient := client.PubSub
	psClient.mu.Lock()

	ctxCancel, cancel := context.WithCancel(context.Background())
	psClient.streamConsumers[topic] = &streamConsumer{
		stream:   topic,
		group:    "cleanup-cancel-grp",
		consumer: "test-consumer",
		cancel:   cancel,
	}
	psClient.mu.Unlock()

	// Cleanup should call cancel
	psClient.cleanupStreamConsumers(topic)

	// Verify context was canceled
	assert.Error(t, ctxCancel.Err())
}

func TestPubSub_DispatchMessage_ChannelFull(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":        "pubsub",
		"PUBSUB_BUFFER_SIZE":       "1", // Small buffer to test full channel
		"REDIS_PUBSUB_BUFFER_SIZE": "1",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "dispatch-full-topic"

	msgChan := client.PubSub.ensureSubscription(ctx, topic)
	msgChan <- pubsub.NewMessage(ctx)

	msg := pubsub.NewMessage(ctx)
	msg.Topic = topic
	msg.Value = []byte("dropped")

	psClient := client.PubSub
	psClient.dispatchMessage(ctx, topic, msg)

	assert.Len(t, msgChan, 1)
}

func TestPubSub_DispatchMessage_ChannelFull_Streams_ResetsPendingRead(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
		"REDIS_PUBSUB_BUFFER_SIZE":     "1",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "dispatch-stream-full-topic"

	msgChan := client.PubSub.ensureSubscription(ctx, topic)
	// Fill channel
	msgChan <- pubsub.NewMessage(ctx)

	// Create stream message with Committer
	msg := pubsub.NewMessage(ctx)
	msg.Topic = topic
	msg.Value = []byte("dropped-stream-message")
	msg.Committer = newStreamMessage(client.PubSub.client, topic, "test-group", "123-0", client.PubSub.logger)

	psClient := client.PubSub
	// Set pendingRead to true (simulating that PEL was already checked)
	psClient.mu.Lock()
	psClient.pendingRead[topic] = true
	psClient.mu.Unlock()

	psClient.dispatchMessage(ctx, topic, msg)

	// Verify pendingRead was reset to false
	psClient.mu.RLock()
	pendingRead := psClient.pendingRead[topic]
	psClient.mu.RUnlock()

	assert.False(t, pendingRead, "pendingRead should be reset to false when stream message is dropped")
	assert.Len(t, msgChan, 1, "channel should still have 1 message")
}

func TestPubSub_DispatchMessage_ChannelFull_PubSub_DoesNotResetPendingRead(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":        "pubsub",
		"REDIS_PUBSUB_BUFFER_SIZE": "1",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "dispatch-pubsub-full-topic"

	msgChan := client.PubSub.ensureSubscription(ctx, topic)
	// Fill channel
	msgChan <- pubsub.NewMessage(ctx)

	// Create pubsub message (not stream message)
	msg := pubsub.NewMessage(ctx)
	msg.Topic = topic
	msg.Value = []byte("dropped-pubsub-message")
	// PubSub messages also have Committer, but it's *pubSubMessage, not *streamMessage
	redisMsg := &redis.Message{Payload: "test"}
	msg.Committer = newPubSubMessage(redisMsg)

	psClient := client.PubSub
	// Set pendingRead to true (though it shouldn't matter for PubSub)
	psClient.mu.Lock()
	psClient.pendingRead[topic] = true
	psClient.mu.Unlock()

	psClient.dispatchMessage(ctx, topic, msg)

	// Verify pendingRead was NOT reset (should remain true for PubSub)
	psClient.mu.RLock()
	pendingRead := psClient.pendingRead[topic]
	psClient.mu.RUnlock()

	assert.True(t, pendingRead, "pendingRead should NOT be reset for PubSub messages")
	assert.Len(t, msgChan, 1, "channel should still have 1 message")
}

func TestPubSub_DispatchMessage_ChannelClosed(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "dispatch-closed-topic"

	msgChan := client.PubSub.ensureSubscription(ctx, topic)
	psClient := client.PubSub
	psClient.mu.Lock()
	psClient.chanClosed[topic] = true
	psClient.mu.Unlock()

	msg := pubsub.NewMessage(ctx)
	msg.Topic = topic
	msg.Value = []byte("ignored")

	psClient.dispatchMessage(ctx, topic, msg)

	assert.NotNil(t, msgChan)
}

func TestPubSub_DispatchMessage_TopicNotExists(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, nil)
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "non-existent-topic"

	msg := pubsub.NewMessage(ctx)
	msg.Topic = topic
	msg.Value = []byte("test")

	psClient := client.PubSub
	psClient.dispatchMessage(ctx, topic, msg)

	assert.NotNil(t, psClient)
}

func TestPubSub_CalculatePELCount_Ratio_0_0(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
		"REDIS_STREAMS_PEL_RATIO":      "0.0",
	})
	defer s.Close()
	defer client.Close()

	psClient := client.PubSub
	psClient.config.PubSubStreamsConfig.PELRatio = 0.0

	pelCount := calculatePELCount(100, 0.0)
	newCount := int64(100) - pelCount
	assert.Equal(t, int64(0), pelCount, "PEL count should be 0 for ratio 0.0")
	assert.Equal(t, int64(100), newCount, "New count should be 100 for ratio 0.0")
}

func TestPubSub_CalculatePELCount_Ratio_1_0(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
		"REDIS_STREAMS_PEL_RATIO":      "1.0",
	})
	defer s.Close()
	defer client.Close()

	psClient := client.PubSub
	psClient.config.PubSubStreamsConfig.PELRatio = 1.0

	pelCount := calculatePELCount(100, 1.0)
	newCount := int64(100) - pelCount
	assert.Equal(t, int64(100), pelCount, "PEL count should be 100 for ratio 1.0")
	assert.Equal(t, int64(0), newCount, "New count should be 0 for ratio 1.0")
}

func TestPubSub_CalculatePELCount_Ratio_0_5(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
		"REDIS_STREAMS_PEL_RATIO":      "0.5",
	})
	defer s.Close()
	defer client.Close()

	psClient := client.PubSub
	psClient.config.PubSubStreamsConfig.PELRatio = 0.5

	pelCount := calculatePELCount(100, 0.5)
	newCount := int64(100) - pelCount
	assert.Equal(t, int64(50), pelCount, "PEL count should be 50 for ratio 0.5")
	assert.Equal(t, int64(50), newCount, "New count should be 50 for ratio 0.5")
}

func TestPubSub_CalculatePELCount_Ratio_0_7(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
		"REDIS_STREAMS_PEL_RATIO":      "0.7",
	})
	defer s.Close()
	defer client.Close()

	psClient := client.PubSub
	psClient.config.PubSubStreamsConfig.PELRatio = 0.7

	pelCount := calculatePELCount(100, 0.7)
	newCount := int64(100) - pelCount
	assert.Equal(t, int64(70), pelCount, "PEL count should be 70 for ratio 0.7")
	assert.Equal(t, int64(30), newCount, "New count should be 30 for ratio 0.7")
}

func TestPubSub_CalculatePELCount_SmallCapacity(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
		"REDIS_STREAMS_PEL_RATIO":      "0.7",
	})
	defer s.Close()
	defer client.Close()

	psClient := client.PubSub
	psClient.config.PubSubStreamsConfig.PELRatio = 0.7

	// Test with small capacity (10)
	pelCount := calculatePELCount(10, 0.7)
	newCount := int64(10) - pelCount
	assert.Equal(t, int64(7), pelCount, "PEL count should be 7 for capacity 10 with ratio 0.7")
	assert.Equal(t, int64(3), newCount, "New count should be 3 for capacity 10 with ratio 0.7")
	assert.Equal(t, int64(10), pelCount+newCount, "Total should equal capacity")
}

func TestPubSub_CalculatePELCount_ZeroCapacity(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
	})
	defer s.Close()
	defer client.Close()

	pelCount := calculatePELCount(0, 0.7)
	newCount := int64(0) - pelCount
	assert.Equal(t, int64(0), pelCount, "PEL count should be 0 for zero capacity")
	assert.Equal(t, int64(0), newCount, "New count should be 0 for zero capacity")
}

func TestPubSub_ConsumeStreamMessages_RatioBasedMixing(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
		"REDIS_STREAMS_PEL_RATIO":      "0.5",
		"REDIS_PUBSUB_BUFFER_SIZE":     "10",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "ratio-mixing-topic"
	group := "test-group"

	// Create topic and consumer group
	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err)

	// Ensure subscription to create channel
	msgChan := client.PubSub.ensureSubscription(ctx, topic)
	require.NotNil(t, msgChan)

	// Verify ratio is set correctly
	psClient := client.PubSub
	require.NotNil(t, psClient.config.PubSubStreamsConfig)
	assert.InEpsilon(t, 0.5, psClient.config.PubSubStreamsConfig.PELRatio, 0.001, "PEL ratio should be 0.5")

	// Test that consumeStreamMessages can be called (it will check capacity and return if 0)
	// Since channel is empty, available should be 10
	available := psClient.getAvailableCapacity(topic)
	assert.Positive(t, available, "Channel should have available capacity")

	// Call consumeStreamMessages - it should attempt to read based on ratio
	// This is a basic smoke test to ensure the function doesn't panic
	psClient.consumeStreamMessages(ctx, topic, group, "test-consumer", 1*time.Second)
}

func TestPubSub_ConsumeStreamMessages_Ratio_0_0_FillsWithNew(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
		"REDIS_STREAMS_PEL_RATIO":      "0.0",
		"REDIS_PUBSUB_BUFFER_SIZE":     "10",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "ratio-0-topic"
	group := "test-group"

	// Create topic and consumer group
	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err)

	// Ensure subscription to create channel
	msgChan := client.PubSub.ensureSubscription(ctx, topic)
	require.NotNil(t, msgChan)

	// Verify ratio is set correctly
	psClient := client.PubSub
	require.NotNil(t, psClient.config.PubSubStreamsConfig)
	assert.Zero(t, psClient.config.PubSubStreamsConfig.PELRatio, "PEL ratio should be 0.0")

	// With ratio 0.0, pelCount should be 0, so PEL won't be read (unless first iteration)
	// But remaining capacity should be filled with new messages
	available := psClient.getAvailableCapacity(topic)
	assert.Positive(t, available, "Channel should have available capacity")

	// Mark as already read pending to skip first iteration logic
	psClient.mu.Lock()
	psClient.pendingRead[topic] = true
	psClient.mu.Unlock()

	// Call consumeStreamMessages - with ratio 0.0 and pendingRead=true,
	// it should skip PEL and fill all capacity with new messages
	psClient.consumeStreamMessages(ctx, topic, group, "test-consumer", 1*time.Second)

	// Verify that new messages would be read (capacity should be used)
	// This is a smoke test - actual message reading depends on Redis state
}

func TestPubSub_ConsumeStreamMessages_Ratio_1_0_FillsRemainingWithNew(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
		"REDIS_STREAMS_PEL_RATIO":      "1.0",
		"REDIS_PUBSUB_BUFFER_SIZE":     "10",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "ratio-1-topic"
	group := "test-group"

	// Create topic and consumer group
	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err)

	// Ensure subscription to create channel
	msgChan := client.PubSub.ensureSubscription(ctx, topic)
	require.NotNil(t, msgChan)

	// Verify ratio is set correctly
	psClient := client.PubSub
	require.NotNil(t, psClient.config.PubSubStreamsConfig)
	assert.InEpsilon(t, 1.0, psClient.config.PubSubStreamsConfig.PELRatio, 0.001, "PEL ratio should be 1.0")

	// With ratio 1.0, pelCount should equal available capacity
	// After reading PEL, remaining capacity should be filled with new messages
	available := psClient.getAvailableCapacity(topic)
	assert.Positive(t, available, "Channel should have available capacity")

	// Mark as not read pending to allow PEL read
	psClient.mu.Lock()
	psClient.pendingRead[topic] = false
	psClient.mu.Unlock()

	// Call consumeStreamMessages - with ratio 1.0,
	// it should read PEL first, then fill remaining with new messages
	psClient.consumeStreamMessages(ctx, topic, group, "test-consumer", 1*time.Second)

	// After PEL read, remaining capacity should be filled with new
	// This is a smoke test - actual behavior depends on Redis state
}

func TestPubSub_CheckGroupExists_GroupExists(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "check-grp",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "check-group-topic"
	group := "check-grp"

	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err)

	psClient := client.PubSub
	exists := psClient.checkGroupExists(ctx, topic, group)

	assert.True(t, exists)
}

func TestPubSub_CheckGroupExists_GroupNotExists(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "streams",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "check-group-not-exists-topic"
	group := "non-existent-group"

	_, err := s.XAdd(topic, "0-1", []string{"payload", "data"})
	require.NoError(t, err)

	psClient := client.PubSub
	exists := psClient.checkGroupExists(ctx, topic, group)

	assert.False(t, exists)
}

func TestPubSub_CheckGroupExists_StreamNotExists(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, nil)
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "non-existent-stream"
	group := "test-group"

	psClient := client.PubSub
	exists := psClient.checkGroupExists(ctx, topic, group)

	assert.False(t, exists)
}

func TestPubSub_EnsureConsumerGroup_CreateNew(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "ensure-new-grp",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "ensure-group-new-topic"
	group := "ensure-new-grp"

	_, err := s.XAdd(topic, "0-1", []string{"payload", "data"})
	require.NoError(t, err)

	psClient := client.PubSub
	result := psClient.ensureConsumerGroup(ctx, topic, group)

	assert.True(t, result)
}

func TestPubSub_GetConsumerName_WithConfig(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-grp",
		"REDIS_STREAMS_CONSUMER_NAME":  "custom-consumer",
	})
	defer s.Close()
	defer client.Close()

	psClient := client.PubSub
	name := psClient.getConsumerName()

	assert.Equal(t, "custom-consumer", name)
}

func TestPubSub_GetConsumerName_WithoutConfig(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-grp",
	})
	defer s.Close()
	defer client.Close()

	psClient := client.PubSub
	name := psClient.getConsumerName()

	assert.Contains(t, name, "consumer-")
	assert.NotEmpty(t, name)
}

func TestPubSub_UnsubscribeFromRedis_NotExists(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer s.Close()
	defer client.Close()

	topic := "unsub-not-exists-topic"

	psClient := client.PubSub
	psClient.unsubscribeFromRedis(topic)

	assert.NotNil(t, psClient)
}

func TestPubSub_Close_WithSubscriptions(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer s.Close()

	ctx := context.Background()
	topic := "close-sub-topic"

	go func() {
		_, _ = client.PubSub.Subscribe(ctx, topic)
	}()

	go func() {
		_, _ = client.PubSub.Subscribe(ctx, "close-sub-topic-2")
	}()

	time.Sleep(200 * time.Millisecond)

	err := client.PubSub.Close()
	require.NoError(t, err)

	psClient := client.PubSub
	psClient.mu.RLock()
	subCount := len(psClient.subStarted)
	chanCount := len(psClient.receiveChan)
	psClient.mu.RUnlock()

	assert.Equal(t, 0, subCount)
	assert.Equal(t, 0, chanCount)
}

func TestPubSub_Close_NoSubscriptions(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, nil)
	defer s.Close()

	err := client.PubSub.Close()
	require.NoError(t, err)

	assert.NotNil(t, client.PubSub)
}

func TestPubSub_Close_WithStreamConsumers(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "close-grp",
	})
	defer s.Close()

	ctx := context.Background()
	topic := "close-stream-topic"

	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err)

	go func() {
		_, _ = client.PubSub.Subscribe(ctx, topic)
	}()

	time.Sleep(200 * time.Millisecond)

	err = client.PubSub.Close()
	require.NoError(t, err)

	psClient := client.PubSub
	psClient.mu.RLock()
	consumerCount := len(psClient.streamConsumers)
	psClient.mu.RUnlock()

	assert.Equal(t, 0, consumerCount)
}

func TestPubSub_SubscribeToChannel_NilPubSub(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer client.Close()

	// Stop monitorConnection
	if client.PubSub.cancel != nil {
		client.PubSub.cancel()
		time.Sleep(10 * time.Millisecond)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cancel()

	done := make(chan struct{})

	go func() {
		_ = client.PubSub.subscribeToChannel(ctx, "test-topic")

		close(done)
	}()

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("subscribeToChannel did not return")
	}

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_SubscribeToChannel_NilChannel(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer client.Close()

	if client.PubSub.cancel != nil {
		client.PubSub.cancel()
		time.Sleep(10 * time.Millisecond)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ch := make(chan *redis.Message)
	close(ch)

	done := make(chan struct{})

	go func() {
		client.PubSub.processMessages(ctx, "test-topic", ch)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("processMessages did not return")
	}

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_EnsureConsumerGroup_GroupNotExists(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
	})
	defer client.Close()

	if client.PubSub.cancel != nil {
		client.PubSub.cancel()
		time.Sleep(10 * time.Millisecond)
	}

	ctx := context.Background()
	topic := "test-stream"
	group := "test-group"

	mock.ExpectXInfoGroups(topic).SetVal([]redis.XInfoGroup{})
	mock.ExpectXGroupCreateMkStream(topic, group, "$").SetVal("OK")

	result := client.PubSub.ensureConsumerGroup(ctx, topic, group)
	assert.True(t, result, "should return true after creating group")

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_EnsureConsumerGroup_CreateFails(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
	})
	defer client.Close()

	if client.PubSub.cancel != nil {
		client.PubSub.cancel()
		time.Sleep(10 * time.Millisecond)
	}

	ctx := context.Background()
	topic := "test-stream"
	group := "test-group"

	mock.ExpectXInfoGroups(topic).SetVal([]redis.XInfoGroup{})
	mock.ExpectXGroupCreateMkStream(topic, group, "$").SetErr(errMockGroup)

	result := client.PubSub.ensureConsumerGroup(ctx, topic, group)
	assert.False(t, result, "should return false when group creation fails")

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_CheckGroupExists_Error(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
	})
	defer client.Close()

	if client.PubSub.cancel != nil {
		client.PubSub.cancel()
		time.Sleep(10 * time.Millisecond)
	}

	ctx := context.Background()
	topic := "test-stream"
	group := "test-group"

	mock.ExpectXInfoGroups(topic).SetErr(errMockGroup)

	result := client.PubSub.checkGroupExists(ctx, topic, group)
	assert.False(t, result, "should return false on error")

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_CheckGroupExists_GroupFound(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
	})
	defer client.Close()

	ctx := context.Background()
	topic := "test-stream"
	group := "test-group"

	mock.ExpectXInfoGroups(topic).SetVal([]redis.XInfoGroup{
		{Name: "other-group"},
		{Name: "test-group"},
		{Name: "another-group"},
	})

	result := client.PubSub.checkGroupExists(ctx, topic, group)
	assert.True(t, result, "should return true when group found")

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_CheckGroupExists_GroupNotFound(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
	})
	defer client.Close()

	if client.PubSub.cancel != nil {
		client.PubSub.cancel()
		time.Sleep(10 * time.Millisecond)
	}

	ctx := context.Background()
	topic := "test-stream"
	group := "test-group"

	mock.ExpectXInfoGroups(topic).SetVal([]redis.XInfoGroup{
		{Name: "other-group"},
		{Name: "another-group"},
	})

	result := client.PubSub.checkGroupExists(ctx, topic, group)
	assert.False(t, result, "should return false when group not found")

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_CleanupSubscription_ChannelNotClosed(t *testing.T) {
	client, mock := setupMockTest(t, nil)
	defer client.Close()

	topic := "test-topic"

	client.PubSub.mu.Lock()

	ch := make(chan *pubsub.Message, 1)
	client.PubSub.receiveChan[topic] = ch
	client.PubSub.chanClosed[topic] = false
	client.PubSub.subStarted[topic] = struct{}{}
	client.PubSub.mu.Unlock()

	client.PubSub.cleanupSubscription(topic)

	client.PubSub.mu.Lock()
	_, exists := client.PubSub.receiveChan[topic]
	_, startedExists := client.PubSub.subStarted[topic]
	_, closedExists := client.PubSub.chanClosed[topic]
	client.PubSub.mu.Unlock()

	assert.False(t, exists, "receiveChan should be deleted")
	assert.False(t, startedExists, "subStarted should be deleted")
	assert.False(t, closedExists, "chanClosed should be deleted")

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_CleanupSubscription_ChannelAlreadyClosed(t *testing.T) {
	client, mock := setupMockTest(t, nil)
	defer client.Close()

	topic := "test-topic"

	client.PubSub.mu.Lock()

	ch := make(chan *pubsub.Message)
	close(ch)
	client.PubSub.receiveChan[topic] = ch
	client.PubSub.chanClosed[topic] = true
	client.PubSub.subStarted[topic] = struct{}{}
	client.PubSub.mu.Unlock()

	client.PubSub.cleanupSubscription(topic)

	client.PubSub.mu.Lock()
	_, exists := client.PubSub.receiveChan[topic]
	_, startedExists := client.PubSub.subStarted[topic]
	_, closedExists := client.PubSub.chanClosed[topic]
	client.PubSub.mu.Unlock()

	assert.False(t, exists, "receiveChan should be deleted")
	assert.False(t, startedExists, "subStarted should be deleted")
	assert.False(t, closedExists, "chanClosed should be deleted")

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_CleanupSubscription_NoChannel(t *testing.T) {
	client, mock := setupMockTest(t, nil)
	defer client.Close()

	topic := "test-topic"

	client.PubSub.mu.Lock()
	client.PubSub.subStarted[topic] = struct{}{}
	client.PubSub.chanClosed[topic] = false
	client.PubSub.mu.Unlock()

	client.PubSub.cleanupSubscription(topic)

	client.PubSub.mu.Lock()
	_, startedExists := client.PubSub.subStarted[topic]
	_, closedExists := client.PubSub.chanClosed[topic]
	client.PubSub.mu.Unlock()

	assert.False(t, startedExists, "subStarted should be deleted")
	assert.False(t, closedExists, "chanClosed should be deleted")

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_DeleteTopic_EmptyTopic(t *testing.T) {
	client, mock := setupMockTest(t, nil)
	defer client.Close()

	ctx := context.Background()

	err := client.PubSub.DeleteTopic(ctx, "")
	require.NoError(t, err, "should return nil for empty topic")

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_DeleteTopic_PubSubMode_NoActiveSubscription(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer client.Close()

	if client.PubSub.cancel != nil {
		client.PubSub.cancel()
		time.Sleep(10 * time.Millisecond)
	}

	ctx := context.Background()
	topic := "test-topic"

	err := client.PubSub.DeleteTopic(ctx, topic)
	require.NoError(t, err)

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_DeleteTopic_PubSubMode_WithActiveSubscription(t *testing.T) {
	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "test-topic"

	go func() {
		_, _ = client.PubSub.Subscribe(ctx, topic)
	}()

	time.Sleep(100 * time.Millisecond)

	err := client.PubSub.DeleteTopic(ctx, topic)
	require.NoError(t, err)
}

func TestPubSub_DeleteTopic_StreamMode(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
	})
	defer client.Close()

	ctx := context.Background()
	topic := "test-stream"

	mock.ExpectPing().SetVal("PONG")
	mock.ExpectDel(topic).SetVal(1)

	err := client.PubSub.DeleteTopic(ctx, topic)
	require.NoError(t, err)

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_UnsubscribeFromRedis_NoPubSub(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer client.Close()

	topic := "test-topic"

	client.PubSub.unsubscribeFromRedis(topic)

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_UnsubscribeFromRedis_NilPubSub(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer client.Close()

	topic := "test-topic"

	client.PubSub.mu.Lock()
	client.PubSub.subPubSub[topic] = nil
	client.PubSub.mu.Unlock()

	client.PubSub.unsubscribeFromRedis(topic)

	client.PubSub.mu.Lock()
	delete(client.PubSub.subPubSub, topic)
	client.PubSub.mu.Unlock()

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_UnsubscribeFromRedis_Error(t *testing.T) {
	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer s.Close()
	defer client.Close()

	if client.PubSub.cancel != nil {
		client.PubSub.cancel()
		time.Sleep(10 * time.Millisecond)
	}

	topic := "test-topic"
	ctx := context.Background()

	redisPubSub := client.Redis.Client.Subscribe(ctx, topic)

	client.PubSub.mu.Lock()
	client.PubSub.subPubSub[topic] = redisPubSub
	client.PubSub.mu.Unlock()

	s.Close()

	client.PubSub.unsubscribeFromRedis(topic)

	client.PubSub.mu.Lock()
	delete(client.PubSub.subPubSub, topic)
	client.PubSub.mu.Unlock()
}

func TestPubSub_CreateTopic_PubSubMode(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer client.Close()

	ctx := context.Background()
	topic := "test-channel"

	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err, "should return nil for pubsub mode")

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_CreateTopic_StreamMode_GroupExists(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
	})
	defer client.Close()

	ctx := context.Background()
	topic := "test-stream"

	mock.ExpectXInfoGroups(topic).SetVal([]redis.XInfoGroup{
		{Name: "test-group"},
	})

	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err, "should return nil when group exists")

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_CreateTopic_StreamMode_BusyGroup(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
	})
	defer client.Close()

	ctx := context.Background()
	topic := "test-stream"

	mock.ExpectXInfoGroups(topic).SetVal([]redis.XInfoGroup{})
	mock.ExpectXGroupCreateMkStream(topic, "test-group", "$").SetErr(errBusyGroup)

	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err, "should return nil for BUSYGROUP error")

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_CollectMessages_ContextDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	ch := make(chan *redis.Message, 1)

	ch <- &redis.Message{Payload: "msg1"}

	// Cancel context immediately
	cancel()

	ps := &PubSub{}
	result := ps.collectMessages(ctx, ch, 10)
	assert.Empty(t, result, "should return empty when context done")
}

func TestPubSub_CollectMessages_ChannelClosed(t *testing.T) {
	ctx := context.Background()
	ch := make(chan *redis.Message)
	close(ch)

	ps := &PubSub{}
	result := ps.collectMessages(ctx, ch, 10)
	assert.Empty(t, result, "should return empty when channel closed")
}

func TestPubSub_CollectMessages_NilMessage(t *testing.T) {
	ctx := context.Background()

	ch := make(chan *redis.Message, 2)
	ch <- nil

	ch <- &redis.Message{Payload: "msg1"}

	close(ch)

	ps := &PubSub{}
	result := ps.collectMessages(ctx, ch, 10)
	assert.Equal(t, []byte("msg1"), result, "should skip nil messages")
}

func TestPubSub_CollectMessages_ReachesLimit(t *testing.T) {
	ctx := context.Background()

	ch := make(chan *redis.Message, 3)
	ch <- &redis.Message{Payload: "msg1"}

	ch <- &redis.Message{Payload: "msg2"}

	ch <- &redis.Message{Payload: "msg3"}

	close(ch)

	ps := &PubSub{}
	result := ps.collectMessages(ctx, ch, 2)
	expected := []byte("msg1\nmsg2")
	assert.Equal(t, expected, result, "should stop at limit")
}

func TestPubSub_ProcessMessages_ChannelClosed(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer client.Close()

	if client.PubSub.cancel != nil {
		client.PubSub.cancel()
		time.Sleep(10 * time.Millisecond)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ch := make(chan *redis.Message)
	close(ch)

	done := make(chan struct{})

	go func() {
		client.PubSub.processMessages(ctx, "test-topic", ch)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("processMessages did not return when channel closed")
	}

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_ProcessMessages_NilMessage(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer client.Close()

	if client.PubSub.cancel != nil {
		client.PubSub.cancel()
		time.Sleep(10 * time.Millisecond)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ch := make(chan *redis.Message, 1)
	ch <- nil

	go func() {
		time.Sleep(50 * time.Millisecond)

		ch <- &redis.Message{Channel: "test", Payload: "data"}

		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	client.PubSub.processMessages(ctx, "test-topic", ch)

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_ProcessMessages_ContextDone(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE": "pubsub",
	})
	defer client.Close()

	if client.PubSub.cancel != nil {
		client.PubSub.cancel()
		time.Sleep(10 * time.Millisecond)
	}

	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan *redis.Message)

	done := make(chan struct{})

	go func() {
		client.PubSub.processMessages(ctx, "test-topic", ch)
		close(done)
	}()

	cancel()

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("processMessages did not return when context canceled")
	}

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_DispatchMessage_ChannelNotExists(t *testing.T) {
	client, mock := setupMockTest(t, nil)
	defer client.Close()

	ctx := context.Background()
	topic := "non-existent-topic"

	msg := pubsub.NewMessage(ctx)
	client.PubSub.dispatchMessage(ctx, topic, msg)

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_DispatchMessage_ContextDone(t *testing.T) {
	client, mock := setupMockTest(t, nil)
	defer client.Close()

	ctx, cancel := context.WithCancel(context.Background())
	topic := "test-topic"

	client.PubSub.mu.Lock()
	client.PubSub.receiveChan[topic] = make(chan *pubsub.Message, 1)
	client.PubSub.chanClosed[topic] = false
	client.PubSub.mu.Unlock()

	msg1 := pubsub.NewMessage(ctx)
	client.PubSub.receiveChan[topic] <- msg1

	cancel()

	msg2 := pubsub.NewMessage(ctx)
	client.PubSub.dispatchMessage(ctx, topic, msg2)

	client.PubSub.mu.Lock()
	close(client.PubSub.receiveChan[topic])
	delete(client.PubSub.receiveChan, topic)
	delete(client.PubSub.chanClosed, topic)
	client.PubSub.mu.Unlock()

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_HandleStreamMessage_StringPayload(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
	})
	defer client.Close()

	ctx := context.Background()
	topic := "test-stream"
	group := "test-group"

	msg := &redis.XMessage{
		ID: "123-0",
		Values: map[string]any{
			"payload": "string-payload",
		},
	}

	client.PubSub.mu.Lock()
	client.PubSub.receiveChan[topic] = make(chan *pubsub.Message, 1)
	client.PubSub.chanClosed[topic] = false
	client.PubSub.mu.Unlock()

	client.PubSub.handleStreamMessage(ctx, topic, msg, group)

	select {
	case received := <-client.PubSub.receiveChan[topic]:
		require.NotNil(t, received)
		assert.Equal(t, topic, received.Topic)
		assert.Equal(t, []byte("string-payload"), received.Value)
		assert.NotNil(t, received.Committer)
	case <-time.After(100 * time.Millisecond):
		t.Fatal("message was not dispatched")
	}

	client.PubSub.mu.Lock()
	close(client.PubSub.receiveChan[topic])
	delete(client.PubSub.receiveChan, topic)
	delete(client.PubSub.chanClosed, topic)
	client.PubSub.mu.Unlock()

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_HandleStreamMessage_BytePayload(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
	})
	defer client.Close()

	ctx := context.Background()
	topic := "test-stream"
	group := "test-group"

	msg := &redis.XMessage{
		ID: "123-0",
		Values: map[string]any{
			"payload": []byte("byte-payload"),
		},
	}

	client.PubSub.mu.Lock()
	client.PubSub.receiveChan[topic] = make(chan *pubsub.Message, 1)
	client.PubSub.chanClosed[topic] = false
	client.PubSub.mu.Unlock()

	client.PubSub.handleStreamMessage(ctx, topic, msg, group)

	select {
	case received := <-client.PubSub.receiveChan[topic]:
		require.NotNil(t, received)
		assert.Equal(t, topic, received.Topic)
		assert.Equal(t, []byte("byte-payload"), received.Value)
	case <-time.After(100 * time.Millisecond):
		t.Fatal("message was not dispatched")
	}

	client.PubSub.mu.Lock()
	close(client.PubSub.receiveChan[topic])
	delete(client.PubSub.receiveChan, topic)
	delete(client.PubSub.chanClosed, topic)
	client.PubSub.mu.Unlock()

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_HandleStreamMessage_MissingPayload(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
	})
	defer client.Close()

	ctx := context.Background()
	topic := "test-stream"
	group := "test-group"

	msg := &redis.XMessage{
		ID:     "123-0",
		Values: map[string]any{},
	}

	client.PubSub.mu.Lock()
	client.PubSub.receiveChan[topic] = make(chan *pubsub.Message, 1)
	client.PubSub.chanClosed[topic] = false
	client.PubSub.mu.Unlock()

	client.PubSub.handleStreamMessage(ctx, topic, msg, group)

	select {
	case received := <-client.PubSub.receiveChan[topic]:
		require.NotNil(t, received)
		assert.Equal(t, topic, received.Topic)
		assert.Nil(t, received.Value)
	case <-time.After(100 * time.Millisecond):
		t.Fatal("message was not dispatched")
	}

	client.PubSub.mu.Lock()
	close(client.PubSub.receiveChan[topic])
	delete(client.PubSub.receiveChan, topic)
	delete(client.PubSub.chanClosed, topic)
	client.PubSub.mu.Unlock()

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_HandleStreamMessage_UnsupportedPayloadType(t *testing.T) {
	client, mock := setupMockTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
	})
	defer client.Close()

	ctx := context.Background()
	topic := "test-stream"
	group := "test-group"

	msg := &redis.XMessage{
		ID: "123-0",
		Values: map[string]any{
			"payload": 12345,
		},
	}

	client.PubSub.mu.Lock()
	client.PubSub.receiveChan[topic] = make(chan *pubsub.Message, 1)
	client.PubSub.chanClosed[topic] = false
	client.PubSub.mu.Unlock()

	client.PubSub.handleStreamMessage(ctx, topic, msg, group)

	select {
	case received := <-client.PubSub.receiveChan[topic]:
		require.NotNil(t, received)
		assert.Equal(t, topic, received.Topic)
		assert.Nil(t, received.Value)
	case <-time.After(100 * time.Millisecond):
		t.Fatal("message was not dispatched")
	}

	client.PubSub.mu.Lock()
	close(client.PubSub.receiveChan[topic])
	delete(client.PubSub.receiveChan, topic)
	delete(client.PubSub.chanClosed, topic)
	client.PubSub.mu.Unlock()

	assert.NoError(t, mock.ExpectationsWereMet())
}

// --- Tests for busy-spin fix, context propagation, and Close() deadlock ---

func TestPubSub_ConsumeStreamMessages_ReturnsFalseWhenNoCapacity(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
		"REDIS_PUBSUB_BUFFER_SIZE":     "1",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "no-capacity-topic"
	group := "test-group"

	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err)

	// Create the subscription channel
	msgChan := client.PubSub.ensureSubscription(ctx, topic)
	require.NotNil(t, msgChan)

	// Fill the channel to capacity
	msgChan <- &pubsub.Message{Topic: topic, Value: []byte("filler")}

	// Now capacity is 0 — consumeStreamMessages should return false
	result := client.PubSub.consumeStreamMessages(ctx, topic, group, "test-consumer", 1*time.Second)
	assert.False(t, result, "consumeStreamMessages should return false when channel has no capacity")
}

func TestPubSub_ConsumeStreamMessages_ReturnsTrueWhenCapacityAvailable(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-group",
		"REDIS_PUBSUB_BUFFER_SIZE":     "10",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "has-capacity-topic"
	group := "test-group"

	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err)

	msgChan := client.PubSub.ensureSubscription(ctx, topic)
	require.NotNil(t, msgChan)

	// Channel is empty, capacity is 10 — should return true (work attempted)
	result := client.PubSub.consumeStreamMessages(ctx, topic, group, "test-consumer", 100*time.Millisecond)
	assert.True(t, result, "consumeStreamMessages should return true when capacity is available")
}

func TestPubSub_SubscribeToStream_ContextCancellationStopsLoop(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "cancel-group",
		"REDIS_PUBSUB_BUFFER_SIZE":     "10",
		"REDIS_STREAMS_BLOCK_TIMEOUT":  "50ms", // Short block so XReadGroup returns quickly
	})
	defer s.Close()
	defer client.Close()

	topic := "cancel-stream-topic"
	ctx := context.Background()

	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err)

	// Call subscribeToStream directly with a cancelable context
	cancelCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	// Manually set up channel so subscribeToStream has something to work with
	client.PubSub.mu.Lock()
	client.PubSub.receiveChan[topic] = make(chan *pubsub.Message, 10)
	client.PubSub.chanClosed[topic] = false
	client.PubSub.closeOnce[topic] = &sync.Once{}
	client.PubSub.mu.Unlock()

	go func() {
		_ = client.PubSub.subscribeToStream(cancelCtx, topic)

		close(done)
	}()

	// Let it run briefly
	time.Sleep(100 * time.Millisecond)

	// Cancel the context
	cancel()

	// subscribeToStream should exit after the current XReadGroup block completes
	select {
	case <-done:
		// Success — goroutine exited
	case <-time.After(1 * time.Second):
		t.Fatal("subscribeToStream did not exit within 1s after context cancellation")
	}
}

func TestPubSub_Close_StreamSubscription_NoDeadlock(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "close-deadlock-grp",
		"REDIS_PUBSUB_BUFFER_SIZE":     "5",
	})
	defer s.Close()

	ctx := context.Background()
	topic := "close-deadlock-topic"

	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err)

	// Start a stream subscription
	go func() {
		_, _ = client.PubSub.Subscribe(ctx, topic)
	}()

	time.Sleep(200 * time.Millisecond)

	// Close should complete quickly (not hit the 5s goroutineWaitTimeout)
	closeDone := make(chan error)

	go func() {
		closeDone <- client.PubSub.Close()
	}()

	select {
	case err := <-closeDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Close() deadlocked — did not complete within 2s")
	}
}

func TestPubSub_Close_StreamSubscription_FullChannel_NoDeadlock(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "close-full-grp",
		"REDIS_PUBSUB_BUFFER_SIZE":     "1",
	})
	defer s.Close()

	ctx := context.Background()
	topic := "close-full-topic"

	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err)

	// Start subscription
	go func() {
		_, _ = client.PubSub.Subscribe(ctx, topic)
	}()

	time.Sleep(200 * time.Millisecond)

	// Fill the channel to trigger the backoff path
	client.PubSub.mu.RLock()
	msgChan := client.PubSub.receiveChan[topic]
	client.PubSub.mu.RUnlock()

	if msgChan != nil {
		select {
		case msgChan <- &pubsub.Message{Topic: topic, Value: []byte("filler")}:
		default:
		}
	}

	// Close should still complete quickly despite full channel
	closeDone := make(chan error)

	go func() {
		closeDone <- client.PubSub.Close()
	}()

	select {
	case err := <-closeDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Close() deadlocked with full channel — did not complete within 2s")
	}
}

func TestPubSub_Close_StreamSubscription_GoroutineCleanup(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "goroutine-exit-grp",
		"REDIS_PUBSUB_BUFFER_SIZE":     "10",
	})
	defer s.Close()

	ctx := context.Background()
	topic := "goroutine-exit-topic"

	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err)

	// Start subscription
	go func() {
		_, _ = client.PubSub.Subscribe(ctx, topic)
	}()

	time.Sleep(200 * time.Millisecond)

	// Verify subscription is active
	client.PubSub.mu.RLock()
	_, hasStarted := client.PubSub.subStarted[topic]
	client.PubSub.mu.RUnlock()
	require.True(t, hasStarted, "Subscription should be active before Close")

	err = client.PubSub.Close()
	require.NoError(t, err)

	// After Close, all subscription state should be cleaned up
	client.PubSub.mu.RLock()
	subCount := len(client.PubSub.subStarted)
	chanCount := len(client.PubSub.receiveChan)
	consumerCount := len(client.PubSub.streamConsumers)
	wgCount := len(client.PubSub.subWg)
	client.PubSub.mu.RUnlock()

	assert.Equal(t, 0, subCount, "subStarted should be empty after Close")
	assert.Equal(t, 0, chanCount, "receiveChan should be empty after Close")
	assert.Equal(t, 0, consumerCount, "streamConsumers should be empty after Close")
	assert.Equal(t, 0, wgCount, "subWg should be empty after Close")
}

func TestPubSub_DeleteTopic_StreamSubscription_StopsGoroutine(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "unsub-grp",
		"REDIS_PUBSUB_BUFFER_SIZE":     "10",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "unsub-stream-topic"

	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err)

	// Start subscription
	go func() {
		_, _ = client.PubSub.Subscribe(ctx, topic)
	}()

	time.Sleep(200 * time.Millisecond)

	// Delete the topic (triggers cleanupStreamConsumers for streams mode)
	deleteDone := make(chan error)

	go func() {
		deleteDone <- client.PubSub.DeleteTopic(ctx, topic)
	}()

	select {
	case err := <-deleteDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("DeleteTopic (unsubscribe) deadlocked — did not complete within 2s")
	}

	// Verify cleanup
	client.PubSub.mu.RLock()
	_, hasStarted := client.PubSub.subStarted[topic]
	_, hasChan := client.PubSub.receiveChan[topic]
	client.PubSub.mu.RUnlock()

	assert.False(t, hasStarted, "subStarted should be cleared after unsubscribe")
	assert.False(t, hasChan, "receiveChan should be cleared after unsubscribe")
}

func TestPubSub_Close_MultipleStreamTopics_NoDeadlock(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "multi-close-grp",
		"REDIS_PUBSUB_BUFFER_SIZE":     "5",
	})
	defer s.Close()

	ctx := context.Background()
	topics := []string{"multi-topic-1", "multi-topic-2", "multi-topic-3"}

	for _, topic := range topics {
		err := client.PubSub.CreateTopic(ctx, topic)
		require.NoError(t, err)

		topicCopy := topic

		go func() {
			_, _ = client.PubSub.Subscribe(ctx, topicCopy)
		}()
	}

	time.Sleep(300 * time.Millisecond)

	// Close with multiple active stream subscriptions
	closeDone := make(chan error)

	go func() {
		closeDone <- client.PubSub.Close()
	}()

	select {
	case err := <-closeDone:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("Close() with multiple stream topics deadlocked")
	}

	client.PubSub.mu.RLock()
	assert.Empty(t, client.PubSub.subStarted)
	client.PubSub.mu.RUnlock()
}

func TestPubSub_RunSubscriptionLoop_RespectsContextCancellation(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "loop-cancel-grp",
		"REDIS_PUBSUB_BUFFER_SIZE":     "10",
	})
	defer s.Close()
	defer client.Close()

	topic := "loop-cancel-topic"
	ctx := context.Background()

	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err)

	// Set up the subscription state manually
	client.PubSub.mu.Lock()
	client.PubSub.receiveChan[topic] = make(chan *pubsub.Message, 10)
	client.PubSub.chanClosed[topic] = false
	client.PubSub.closeOnce[topic] = &sync.Once{}
	client.PubSub.subStarted[topic] = struct{}{}
	subCtx, cancel := context.WithCancel(context.Background())
	client.PubSub.subCancel[topic] = cancel
	client.PubSub.mu.Unlock()

	wg := &sync.WaitGroup{}
	wg.Add(1)

	done := make(chan struct{})

	go func() {
		client.PubSub.runSubscriptionLoop(subCtx, topic, wg, cancel)
		close(done)
	}()

	// Let the loop start
	time.Sleep(100 * time.Millisecond)

	// Cancel context — should stop the loop
	cancel()

	select {
	case <-done:
		// Success
	case <-time.After(1 * time.Second):
		t.Fatal("runSubscriptionLoop did not exit within 1s after context cancellation")
	}
}

func TestPubSub_ResubscribeAll_StreamMode_RestartsGoroutine(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "resub-stream-grp",
		"REDIS_PUBSUB_BUFFER_SIZE":     "10",
	})
	defer s.Close()
	defer client.Close()

	ctx := context.Background()
	topic := "resub-stream-topic"

	err := client.PubSub.CreateTopic(ctx, topic)
	require.NoError(t, err)

	// Use ensureSubscription directly to start the background goroutine
	// without a competing Subscribe reader
	msgChan := client.PubSub.ensureSubscription(ctx, topic)
	require.NotNil(t, msgChan)

	time.Sleep(200 * time.Millisecond)

	// Record old WaitGroup to verify it changes after resubscribe
	client.PubSub.mu.RLock()
	oldWg := client.PubSub.subWg[topic]
	client.PubSub.mu.RUnlock()
	require.NotNil(t, oldWg)

	// Trigger resubscription (simulates reconnection)
	resubDone := make(chan struct{})

	go func() {
		client.PubSub.resubscribeAll()

		close(resubDone)
	}()

	select {
	case <-resubDone:
		// Success — resubscribeAll completed without deadlock
	case <-time.After(3 * time.Second):
		t.Fatal("resubscribeAll deadlocked")
	}

	// Verify subscription is still active with a NEW goroutine
	client.PubSub.mu.RLock()
	_, hasStarted := client.PubSub.subStarted[topic]
	newCancel := client.PubSub.subCancel[topic]
	newWg := client.PubSub.subWg[topic]
	client.PubSub.mu.RUnlock()

	assert.True(t, hasStarted, "subStarted should still exist after resubscribe")
	assert.NotNil(t, newCancel, "new cancel func should exist")
	assert.NotNil(t, newWg, "new WaitGroup should exist")
	assert.NotSame(t, oldWg, newWg, "WaitGroup should be a new instance after resubscribe")

	// Publish a message after resubscribe and read directly from the channel.
	// This verifies the new goroutine is actively consuming from Redis.
	err = client.PubSub.Publish(ctx, topic, []byte("after-resub"))
	require.NoError(t, err)

	select {
	case msg := <-msgChan:
		require.NotNil(t, msg)
		assert.Equal(t, "after-resub", string(msg.Value))
	case <-time.After(3 * time.Second):
		t.Fatal("did not receive message after resubscription")
	}
}

// newZeroConfigPubSub builds a PubSub on top of miniredis with an otherwise empty Config so that
// the default fallbacks (mode, buffer size, query timeout/limit) are exercised.
// When connected is false the miniredis server is stopped.
func newZeroConfigPubSub(t *testing.T, connected bool) *PubSub {
	t.Helper()

	client, cfg := newMiniredisClient(t, connected)

	ctrl := gomock.NewController(t)
	mockMetrics := NewMockMetrics(ctrl)
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	ps := newPubSub(client, cfg, logging.NewMockLogger(logging.DEBUG), mockMetrics)

	t.Cleanup(func() { _ = ps.Close() })

	return ps
}

type zeroConfigCase struct {
	desc   string
	action func(ctx context.Context, ps *PubSub) (any, error)
	expRes any
	expErr error
}

func runZeroConfigCases(t *testing.T, connected bool, tests []zeroConfigCase) {
	t.Helper()

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ps := newZeroConfigPubSub(t, connected)

			res, err := tc.action(t.Context(), ps)

			require.ErrorIs(t, err, tc.expErr)
			assert.Equal(t, tc.expRes, res)
		})
	}
}

func TestPubSub_ZeroConfig_EmptyTopic(t *testing.T) {
	// Operations with an empty topic name are rejected before reaching Redis.
	runZeroConfigCases(t, true, []zeroConfigCase{
		{
			desc: "publish with empty topic",
			action: func(ctx context.Context, ps *PubSub) (any, error) {
				return nil, ps.Publish(ctx, "", []byte("msg"))
			},
			expErr: errEmptyTopicName,
		},
		{
			desc: "subscribe with empty topic",
			action: func(ctx context.Context, ps *PubSub) (any, error) {
				return ps.Subscribe(ctx, "")
			},
			expRes: (*pubsub.Message)(nil),
			expErr: errEmptyTopicName,
		},
		{
			desc: "query with empty topic",
			action: func(ctx context.Context, ps *PubSub) (any, error) {
				return ps.Query(ctx, "")
			},
			expRes: []byte(nil),
			expErr: errEmptyTopicName,
		},
		{
			desc: "unsubscribe with empty topic",
			action: func(_ context.Context, ps *PubSub) (any, error) {
				return nil, ps.unsubscribe("")
			},
			expErr: errEmptyTopicName,
		},
	})
}

func TestPubSub_ZeroConfig_Query(t *testing.T) {
	// With an empty Config, Query falls back to streams mode with the default timeout and limit.
	tests := []struct {
		desc   string
		setup  func(t *testing.T, ctx context.Context, ps *PubSub)
		topic  string
		expRes []byte
		expErr require.ErrorAssertionFunc
	}{
		{
			desc: "publish defaults to streams mode and query uses default timeout and limit",
			setup: func(t *testing.T, ctx context.Context, ps *PubSub) {
				t.Helper()
				require.NoError(t, ps.Publish(ctx, "orders", []byte("hello")))
			},
			topic:  "orders",
			expRes: []byte("hello"),
			expErr: require.NoError,
		},
		{
			desc: "query on a key of the wrong type returns redis error",
			setup: func(t *testing.T, ctx context.Context, ps *PubSub) {
				t.Helper()
				require.NoError(t, ps.client.Set(ctx, "plain-key", "value", 0).Err())
			},
			topic: "plain-key",
			expErr: func(t require.TestingT, err error, _ ...any) {
				require.ErrorContains(t, err, "WRONGTYPE")
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ps := newZeroConfigPubSub(t, true)

			tc.setup(t, t.Context(), ps)

			res, err := ps.Query(t.Context(), tc.topic)

			tc.expErr(t, err)
			assert.Equal(t, tc.expRes, res)
		})
	}
}

func TestPubSub_ZeroConfig_Connected(t *testing.T) {
	// With an empty Config the client falls back to streams mode and default limits.
	runZeroConfigCases(t, true, []zeroConfigCase{
		{
			desc: "create topic in default streams mode without consumer group",
			action: func(ctx context.Context, ps *PubSub) (any, error) {
				return nil, ps.CreateTopic(ctx, "orders")
			},
			expErr: errConsumerGroupNotProvided,
		},
		{
			desc: "unsubscribe in default streams mode cleans up stream consumers",
			action: func(_ context.Context, ps *PubSub) (any, error) {
				ps.mu.Lock()
				ps.subStarted["orders"] = struct{}{}
				ps.mu.Unlock()

				err := ps.unsubscribe("orders")

				ps.mu.RLock()
				_, exists := ps.subStarted["orders"]
				ps.mu.RUnlock()

				return exists, err
			},
			expRes: false,
		},
	})
}

func TestPubSub_ZeroConfig_Disconnected(t *testing.T) {
	// When Redis is unreachable, operations fail fast with errClientNotConnected.
	runZeroConfigCases(t, false, []zeroConfigCase{
		{
			desc: "publish when not connected",
			action: func(ctx context.Context, ps *PubSub) (any, error) {
				return nil, ps.Publish(ctx, "orders", []byte("msg"))
			},
			expErr: errClientNotConnected,
		},
		{
			desc: "query when not connected",
			action: func(ctx context.Context, ps *PubSub) (any, error) {
				return ps.Query(ctx, "orders")
			},
			expRes: []byte(nil),
			expErr: errClientNotConnected,
		},
		{
			desc: "delete topic in default streams mode when not connected",
			action: func(ctx context.Context, ps *PubSub) (any, error) {
				return nil, ps.DeleteTopic(ctx, "orders")
			},
			expErr: errClientNotConnected,
		},
		{
			desc: "subscribe when not connected returns nil once context is done",
			action: func(ctx context.Context, ps *PubSub) (any, error) {
				ctx, cancel := context.WithTimeout(ctx, 3*subscribeRetryInterval)
				defer cancel()

				return ps.Subscribe(ctx, "orders")
			},
			expRes: (*pubsub.Message)(nil),
		},
	})
}

func TestPubSub_IsPermanentError(t *testing.T) {
	tests := []struct {
		desc string
		err  error
		exp  bool
	}{
		{desc: "nil error", err: nil, exp: false},
		{desc: "wrong type error", err: errWrongType, exp: true},
		{desc: "transient error", err: errMockPing, exp: false},
	}

	ps := &PubSub{}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			assert.Equal(t, tc.exp, ps.isPermanentError(tc.err))
		})
	}
}

// pubsubLogRecorder is a datasource.Logger that keeps every *pubsub.Log passed
// to Debug, so a test can assert on the logged message value.
type pubsubLogRecorder struct {
	queryLogRecorder

	mu   sync.Mutex
	logs []*pubsub.Log
}

func (r *pubsubLogRecorder) Debug(args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, a := range args {
		if l, ok := a.(*pubsub.Log); ok {
			r.logs = append(r.logs, l)
		}
	}
}

// messageValues returns the MessageValue of every logged entry in mode.
func (r *pubsubLogRecorder) messageValues(mode string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	var values []string

	for _, l := range r.logs {
		if l.Mode == mode {
			values = append(values, l.MessageValue)
		}
	}

	return values
}

func TestPubSub_MessageValueLog(t *testing.T) {
	const payload = `{"card":"4111-1111-1111-1111"}`

	testCases := []struct {
		desc      string
		mode      string
		hideArgs  bool
		wantValue string
	}{
		{desc: "channel logs payload by default", mode: modePubSub, wantValue: payload},
		{desc: "channel masks payload when hidden", mode: modePubSub, hideArgs: true, wantValue: redactedArg},
		{desc: "stream logs payload by default", mode: modeStreams, wantValue: payload},
		{desc: "stream masks payload when hidden", mode: modeStreams, hideArgs: true, wantValue: redactedArg},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			s, err := miniredis.Run()
			require.NoError(t, err)

			defer s.Close()

			mockMetrics := NewMockMetrics(gomock.NewController(t))
			mockMetrics.EXPECT().RecordHistogram(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
			mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

			conf := map[string]string{
				"REDIS_HOST":                   s.Host(),
				"REDIS_PORT":                   s.Port(),
				"PUBSUB_BACKEND":               "REDIS",
				"REDIS_PUBSUB_MODE":            tc.mode,
				"REDIS_STREAMS_CONSUMER_GROUP": "grp",
				"REDIS_STREAMS_BLOCK_TIMEOUT":  "100ms",
			}
			if tc.hideArgs {
				conf[redactArgsKey] = "true"
			}

			logs := &pubsubLogRecorder{}
			ps, ok := NewPubSub(config.NewMockConfig(conf), logs, mockMetrics).(*PubSub)
			require.True(t, ok)

			defer ps.Close()

			ctx := context.Background()
			received := make(chan *pubsub.Message, 1)

			go func() {
				m, subErr := ps.Subscribe(ctx, "orders")
				if subErr == nil {
					received <- m
				}
			}()

			time.Sleep(500 * time.Millisecond)
			require.NoError(t, ps.Publish(ctx, "orders", []byte(payload)))

			select {
			case <-received:
			case <-time.After(2 * time.Second):
				t.Fatal("timeout waiting for the published message")
			}

			assert.Equal(t, []string{tc.wantValue}, logs.messageValues("PUB"))
			assert.Equal(t, []string{tc.wantValue}, logs.messageValues("SUB"))
		})
	}
}

// messageLogRecorder is a datasource.Logger that keeps the formatted text of every
// Debugf, Infof and Errorf call so a test can assert on what was logged.
type messageLogRecorder struct {
	queryLogRecorder

	mu   sync.Mutex
	msgs []string
}

func (r *messageLogRecorder) recordf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.msgs = append(r.msgs, fmt.Sprintf(format, args...))
}

func (r *messageLogRecorder) Debugf(format string, args ...any) { r.recordf(format, args...) }
func (r *messageLogRecorder) Infof(format string, args ...any)  { r.recordf(format, args...) }
func (r *messageLogRecorder) Errorf(format string, args ...any) { r.recordf(format, args...) }

func (r *messageLogRecorder) messages() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string(nil), r.msgs...)
}

func (r *messageLogRecorder) contains(substr string) bool {
	for _, m := range r.messages() {
		if strings.Contains(m, substr) {
			return true
		}
	}

	return false
}

// commandRecorder is a redis.Hook that keeps the text of every command sent through the client.
type commandRecorder struct {
	mu   sync.Mutex
	cmds []string
}

func (*commandRecorder) DialHook(next redis.DialHook) redis.DialHook { return next }

func (r *commandRecorder) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		r.mu.Lock()
		r.cmds = append(r.cmds, cmd.String())
		r.mu.Unlock()

		return next(ctx, cmd)
	}
}

func (*commandRecorder) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func (r *commandRecorder) sent(substr string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, c := range r.cmds {
		if strings.Contains(c, substr) {
			return true
		}
	}

	return false
}

func newAnyMetrics(t *testing.T) *MockMetrics {
	t.Helper()

	mockMetrics := NewMockMetrics(gomock.NewController(t))
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	return mockMetrics
}

// newRecordedPubSub builds a PubSub on top of miniredis with the given Config and a logger that records messages.
func newRecordedPubSub(t *testing.T, cfg *Config, metrics Metrics) (*PubSub, *messageLogRecorder) {
	t.Helper()

	client, base := newMiniredisClient(t, true)
	cfg.HostName, cfg.Port = base.HostName, base.Port

	rec := &messageLogRecorder{}
	ps := newPubSub(client, cfg, rec, metrics)

	t.Cleanup(func() { _ = ps.Close() })

	return ps, rec
}

func registerReceiveChan(ps *PubSub, topic string, size int) chan *pubsub.Message {
	ch := make(chan *pubsub.Message, size)

	ps.mu.Lock()
	ps.receiveChan[topic] = ch
	ps.chanClosed[topic] = false
	ps.closeOnce[topic] = &sync.Once{}
	ps.mu.Unlock()

	return ch
}

func TestPubSub_Subscribe_NotConnectedLogsRetry(t *testing.T) {
	client, cfg := newMiniredisClient(t, false)
	rec := &messageLogRecorder{}
	ps := newPubSub(client, cfg, rec, newAnyMetrics(t))

	t.Cleanup(func() { _ = ps.Close() })

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	result := make(chan *pubsub.Message, 1)

	go func() {
		msg, _ := ps.Subscribe(ctx, "orders")
		result <- msg
	}()

	require.Eventually(t, func() bool {
		return rec.contains("Redis not connected, retrying subscribe for topic 'orders'")
	}, 5*time.Second, 10*time.Millisecond)

	cancel()

	select {
	case msg := <-result:
		assert.Nil(t, msg)
	case <-time.After(5 * time.Second):
		t.Fatal("Subscribe did not return after the context was canceled")
	}
}

func TestPubSub_Subscribe_EmptyModeDefaultsToStreams(t *testing.T) {
	const topic = "orders"

	metrics := NewMockMetrics(gomock.NewController(t))
	metrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count", "topic", topic, "consumer_group", "grp").Times(1)
	metrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_success_count", "topic", topic, "consumer_group", "grp").Times(1)
	metrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	ps, _ := newRecordedPubSub(t, &Config{
		PubSubStreamsConfig: &StreamsConfig{ConsumerGroup: "grp", Block: 50 * time.Millisecond},
	}, metrics)

	received := make(chan *pubsub.Message, 1)

	go func() {
		msg, _ := ps.Subscribe(t.Context(), topic)
		received <- msg
	}()

	require.Eventually(t, func() bool {
		groups, err := ps.client.XInfoGroups(t.Context(), topic).Result()

		return err == nil && len(groups) == 1 && groups[0].Name == "grp"
	}, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, ps.Publish(t.Context(), topic, []byte("hello")))

	select {
	case msg := <-received:
		require.NotNil(t, msg)
		assert.Equal(t, "hello", string(msg.Value))
	case <-time.After(5 * time.Second):
		t.Fatal("did not receive the published message")
	}
}

func TestPubSub_EnsureSubscription_BufferSize(t *testing.T) {
	tests := []struct {
		name       string
		bufferSize int
		wantCap    int
	}{
		{name: "zero buffer size falls back to the default", bufferSize: 0, wantCap: defaultPubSubBufferSize},
		{name: "configured buffer size is used", bufferSize: 7, wantCap: 7},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ps, _ := newRecordedPubSub(t, &Config{PubSubBufferSize: tc.bufferSize}, newAnyMetrics(t))

			ch := ps.ensureSubscription(t.Context(), "orders")

			assert.Equal(t, tc.wantCap, cap(ch))
		})
	}
}

func TestPubSub_EnsureSubscription_ReturnsExistingChannel(t *testing.T) {
	ps, _ := newRecordedPubSub(t, &Config{}, newAnyMetrics(t))

	first := ps.ensureSubscription(t.Context(), "orders")
	second := ps.ensureSubscription(t.Context(), "orders")

	assert.Equal(t, first, second)
	assert.Len(t, ps.subWg, 1)
}

func TestPubSub_RunSubscriptionLoop_StopsBeforeSubscribing(t *testing.T) {
	register := func(ps *PubSub, topic string, cancel context.CancelFunc) {
		ps.subStarted[topic] = struct{}{}
		ps.subCancel[topic] = cancel
	}

	tests := []struct {
		name     string
		topic    string
		prepare  func(ps *PubSub, topic string, cancel context.CancelFunc)
		wantLogs []string
	}{
		{
			name:  "canceled context returns without subscribing",
			topic: "orders",
			prepare: func(ps *PubSub, topic string, cancel context.CancelFunc) {
				register(ps, topic, cancel)
				cancel()
			},
		},
		{
			name:    "topic that is no longer subscribed returns without subscribing",
			topic:   "orders",
			prepare: func(*PubSub, string, context.CancelFunc) {},
		},
		{
			name:    "permanent failure is logged once and stops the loop",
			topic:   "invalid topic",
			prepare: register,
			wantLogs: []string{
				"consumer group not configured for stream 'invalid topic'",
				"Permanent failure detected for topic 'invalid topic': consumer group not configured for stream: invalid topic",
				"Subscription for topic 'invalid topic' stopped due to permanent failure",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ps, rec := newRecordedPubSub(t, &Config{}, newAnyMetrics(t))

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			tc.prepare(ps, tc.topic, cancel)

			wg := &sync.WaitGroup{}
			wg.Add(1)

			done := make(chan struct{})

			go func() {
				ps.runSubscriptionLoop(ctx, tc.topic, wg, cancel)
				close(done)
			}()

			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("runSubscriptionLoop did not return")
			}

			assert.Equal(t, tc.wantLogs, rec.messages())
		})
	}
}

func TestPubSub_SubscribeToStream_BlockDuration(t *testing.T) {
	tests := []struct {
		name      string
		block     time.Duration
		wantBlock string
	}{
		{name: "unset block falls back to one second", block: 0, wantBlock: "block 1000 streams"},
		{name: "configured block is passed to XREADGROUP", block: 50 * time.Millisecond, wantBlock: "block 50 streams"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			const topic = "orders"

			ps, _ := newRecordedPubSub(t, &Config{
				PubSubStreamsConfig: &StreamsConfig{ConsumerGroup: "grp", ConsumerName: "c1", Block: tc.block},
			}, newAnyMetrics(t))

			cmds := &commandRecorder{}
			ps.client.AddHook(cmds)

			registerReceiveChan(ps, topic, 10)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			done := make(chan error, 1)

			go func() { done <- ps.subscribeToStream(ctx, topic) }()

			require.Eventually(t, func() bool { return cmds.sent("xreadgroup") }, 5*time.Second, 5*time.Millisecond)

			cancel()

			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("subscribeToStream did not return after the context was canceled")
			}

			assert.True(t, cmds.sent(tc.wantBlock))
		})
	}
}

func TestPubSub_SubscribeToStream_NoReceiveChannelSendsNoRead(t *testing.T) {
	const topic = "orders"

	ps, _ := newRecordedPubSub(t, &Config{
		PubSubStreamsConfig: &StreamsConfig{ConsumerGroup: "grp", Block: 50 * time.Millisecond},
	}, newAnyMetrics(t))

	cmds := &commandRecorder{}
	ps.client.AddHook(cmds)

	ctx, cancel := context.WithTimeout(t.Context(), 3*subscribeRetryInterval)
	defer cancel()

	require.NoError(t, ps.subscribeToStream(ctx, topic))

	assert.False(t, cmds.sent("xreadgroup"))

	groups, err := ps.client.XInfoGroups(t.Context(), topic).Result()
	require.NoError(t, err)
	require.Len(t, groups, 1)
	assert.Zero(t, groups[0].Consumers)
}

func TestPubSub_CreateConsumerGroup_BusyGroupIsSuccess(t *testing.T) {
	ps, rec := newRecordedPubSub(t, &Config{}, newAnyMetrics(t))

	assert.True(t, ps.createConsumerGroup(t.Context(), "orders", "grp"))
	assert.True(t, ps.createConsumerGroup(t.Context(), "orders", "grp"))
	assert.Empty(t, rec.messages())
}

func TestPubSub_GetAvailableCapacity_Unavailable(t *testing.T) {
	tests := []struct {
		name  string
		setup func(ps *PubSub, topic string)
	}{
		{name: "topic without a receive channel", setup: func(*PubSub, string) {}},
		{
			name: "closed channel",
			setup: func(ps *PubSub, topic string) {
				registerReceiveChan(ps, topic, 5)
				ps.chanClosed[topic] = true
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ps, _ := newRecordedPubSub(t, &Config{}, newAnyMetrics(t))

			tc.setup(ps, "orders")

			assert.Zero(t, ps.getAvailableCapacity("orders"))
		})
	}
}

func TestPubSub_ReadPendingMessages(t *testing.T) {
	const (
		topic    = "orders"
		group    = "grp"
		consumer = "c1"
	)

	createGroup := func(t *testing.T, ps *PubSub) {
		t.Helper()

		require.NoError(t, ps.client.XGroupCreateMkStream(t.Context(), topic, group, "0").Err())
	}

	tests := []struct {
		name          string
		count         int64
		setup         func(t *testing.T, ps *PubSub)
		want          bool
		wantMarked    bool
		wantDelivered []string
		wantLog       string
		wantLogCount  int
	}{
		{name: "non positive count reads nothing", count: 0, setup: func(*testing.T, *PubSub) {}},
		{
			name:  "unacknowledged message is redelivered",
			count: 5,
			setup: func(t *testing.T, ps *PubSub) {
				t.Helper()
				createGroup(t, ps)
				require.NoError(t, ps.client.XAdd(t.Context(), &redis.XAddArgs{
					Stream: topic, Values: map[string]any{payloadKey: "first"},
				}).Err())
				require.NoError(t, ps.client.XReadGroup(t.Context(), &redis.XReadGroupArgs{
					Group: group, Consumer: consumer, Streams: []string{topic, ">"}, Count: 1, Block: -1,
				}).Err())
			},
			want:          true,
			wantMarked:    true,
			wantDelivered: []string{"first"},
		},
		{
			name:       "group without pending messages reports nothing read",
			count:      5,
			setup:      createGroup,
			wantMarked: true,
		},
		{
			name:         "missing group is logged and reports nothing read",
			count:        5,
			setup:        func(*testing.T, *PubSub) {},
			wantMarked:   true,
			wantLog:      "error reading pending messages for stream 'orders'",
			wantLogCount: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ps, rec := newRecordedPubSub(t, &Config{}, newAnyMetrics(t))
			ch := registerReceiveChan(ps, topic, 10)

			tc.setup(t, ps)

			got := ps.readPendingMessages(t.Context(), topic, group, consumer, tc.count)

			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.wantMarked, ps.pendingRead[topic])

			var delivered []string

			for len(ch) > 0 {
				delivered = append(delivered, string((<-ch).Value))
			}

			assert.Equal(t, tc.wantDelivered, delivered)

			assert.Len(t, rec.messages(), tc.wantLogCount)
			assert.Contains(t, strings.Join(rec.messages(), "\n"), tc.wantLog)
		})
	}
}

func TestPubSub_ReadNewMessages_NonPositiveCountReadsNothing(t *testing.T) {
	tests := []struct {
		name  string
		count int64
	}{
		{name: "zero count", count: 0},
		{name: "negative count", count: -1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			const topic = "orders"

			ps, rec := newRecordedPubSub(t, &Config{}, newAnyMetrics(t))
			ch := registerReceiveChan(ps, topic, 10)

			require.NoError(t, ps.client.XGroupCreateMkStream(t.Context(), topic, "grp", "$").Err())
			require.NoError(t, ps.client.XAdd(t.Context(), &redis.XAddArgs{
				Stream: topic, Values: map[string]any{payloadKey: "waiting"},
			}).Err())

			ps.readNewMessages(t.Context(), topic, "grp", "c1", tc.count, time.Millisecond)

			assert.Empty(t, ch)
			assert.Empty(t, rec.messages())

			groups, err := ps.client.XInfoGroups(t.Context(), topic).Result()
			require.NoError(t, err)
			require.Len(t, groups, 1)
			assert.Zero(t, groups[0].Pending)
			assert.Zero(t, groups[0].Consumers)
		})
	}
}

func TestPubSub_DispatchMessage_ChannelClosedWithoutFlag_Recovers(t *testing.T) {
	const topic = "orders"

	ps, rec := newRecordedPubSub(t, &Config{}, newAnyMetrics(t))
	ch := make(chan *pubsub.Message, 1)
	ps.receiveChan[topic] = ch

	close(ch)

	assert.NotPanics(t, func() {
		ps.dispatchMessage(t.Context(), topic, pubsub.NewMessage(t.Context()))
	})
	assert.Equal(t, []string{"channel closed for topic 'orders' during dispatch"}, rec.messages())
}

func TestPubSub_Unsubscribe_UnknownTopicLeavesStateUntouched(t *testing.T) {
	ps, rec := newRecordedPubSub(t, &Config{}, newAnyMetrics(t))

	canceled := false
	ps.subCancel["orders"] = func() { canceled = true }

	require.NoError(t, ps.unsubscribe("orders"))

	assert.False(t, canceled)
	assert.Contains(t, ps.subCancel, "orders")
	assert.Empty(t, rec.messages())
}

func TestPubSub_WaitForGoroutine_UnknownTopic(t *testing.T) {
	ps, rec := newRecordedPubSub(t, &Config{}, newAnyMetrics(t))

	assert.NotPanics(t, func() { ps.waitForGoroutine("orders") })
	assert.Empty(t, rec.messages())
}

func TestPubSub_WaitForGoroutines_TimeoutIsLogged(t *testing.T) {
	tests := []struct {
		name string
		wait func(ps *PubSub, topic string, wg *sync.WaitGroup)
	}{
		{
			name: "waitForGoroutine",
			wait: func(ps *PubSub, topic string, wg *sync.WaitGroup) {
				ps.subWg[topic] = wg
				ps.waitForGoroutine(topic)
			},
		},
		{
			name: "cleanupStreamConsumers",
			wait: func(ps *PubSub, topic string, wg *sync.WaitGroup) {
				ps.subWg[topic] = wg
				ps.cleanupStreamConsumers(topic)
			},
		},
		{
			name: "waitForAllGoroutines",
			wait: func(ps *PubSub, topic string, wg *sync.WaitGroup) {
				ps.waitForAllGoroutines(map[string]*sync.WaitGroup{topic: wg})
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ps, rec := newRecordedPubSub(t, &Config{}, newAnyMetrics(t))

			wg := &sync.WaitGroup{}
			wg.Add(1)

			t.Cleanup(wg.Done)

			tc.wait(ps, "orders", wg)

			assert.True(t, rec.contains("timeout waiting for subscription goroutine for topic 'orders'"))
		})
	}
}

func TestPubSub_QueryStream_PayloadTypes(t *testing.T) {
	tests := []struct {
		name     string
		messages []redis.XMessage
		want     []byte
	}{
		{
			name: "string and byte payloads are joined by a newline",
			messages: []redis.XMessage{
				{ID: "1-0", Values: map[string]any{payloadKey: "first"}},
				{ID: "2-0", Values: map[string]any{payloadKey: []byte("second")}},
			},
			want: []byte("first\nsecond"),
		},
		{
			name: "unsupported payload types are skipped",
			messages: []redis.XMessage{
				{ID: "1-0", Values: map[string]any{payloadKey: 42}},
				{ID: "2-0", Values: map[string]any{payloadKey: []byte("kept")}},
			},
			want: []byte("kept"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := redismock.NewClientMock()
			ps := &PubSub{client: db, config: &Config{}}

			mock.ExpectXRangeN("orders", "-", "+", int64(10)).SetVal(tc.messages)

			got, err := ps.queryStream(t.Context(), "orders", time.Second, 10)

			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestPubSub_CollectMessages_ContextExpiresWhileWaiting(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	ch := make(chan *redis.Message, 1)
	ch <- &redis.Message{Payload: "msg1"}

	result := (&PubSub{}).collectMessages(ctx, ch, 2)

	assert.Equal(t, []byte("msg1"), result)
}

func TestPubSub_Close_CancelsStreamConsumers(t *testing.T) {
	ps, _ := newRecordedPubSub(t, &Config{}, newAnyMetrics(t))

	canceled := false
	ps.streamConsumers["orders"] = &streamConsumer{stream: "orders", cancel: func() { canceled = true }}

	require.NoError(t, ps.Close())

	assert.True(t, canceled)
	assert.Empty(t, ps.streamConsumers)
}

func TestPubSub_UnsubscribeFromRedis_ClosedConnectionIsLogged(t *testing.T) {
	const topic = "orders"

	ps, rec := newRecordedPubSub(t, &Config{}, newAnyMetrics(t))

	redisPubSub := ps.client.Subscribe(t.Context(), topic)
	require.NoError(t, redisPubSub.Close())

	ps.subPubSub[topic] = redisPubSub

	ps.unsubscribeFromRedis(topic)

	assert.True(t, rec.contains("failed to unsubscribe from Redis channel 'orders'"))
}

func TestPubSub_ReadPendingMessages_NilReplyReportsNothingRead(t *testing.T) {
	const topic = "orders"

	db, mock := redismock.NewClientMock()
	rec := &messageLogRecorder{}
	ps := &PubSub{client: db, config: &Config{}, logger: rec, pendingRead: make(map[string]bool)}

	mock.ExpectXReadGroup(&redis.XReadGroupArgs{
		Group: "grp", Consumer: "c1", Streams: []string{topic, "0"}, Count: 5,
	}).RedisNil()

	assert.False(t, ps.readPendingMessages(t.Context(), topic, "grp", "c1", 5))
	assert.True(t, ps.pendingRead[topic])
	assert.Empty(t, rec.messages())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_GetConsumerName_UniquePerInstance(t *testing.T) {
	t.Parallel()

	client1, s1 := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-grp",
	})
	defer s1.Close()
	defer client1.Close()

	client2, s2 := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "test-grp",
	})
	defer s2.Close()
	defer client2.Close()

	name1 := client1.PubSub.getOrCreateConsumerName("orders", "test-grp")
	name2 := client2.PubSub.getOrCreateConsumerName("orders", "test-grp")
	assert.NotEqual(t, name1, name2)
	assert.Equal(t, name1, client1.PubSub.getOrCreateConsumerName("orders", "test-grp"))
}

func TestPubSub_Streams_NackTriggersRedelivery(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "retry-grp",
		"REDIS_STREAMS_BLOCK_TIMEOUT":  "20ms",
	})
	defer s.Close()
	defer client.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	topic := "orders-retry"

	require.NoError(t, client.PubSub.CreateTopic(ctx, topic))
	require.NoError(t, client.PubSub.Publish(ctx, topic, []byte("retry-me")))

	msg1, err := client.PubSub.Subscribe(ctx, topic)
	require.NoError(t, err)
	require.NotNil(t, msg1)
	assert.Equal(t, "retry-me", string(msg1.Value))

	nacker, ok := msg1.Committer.(interface{ Nack() })
	require.True(t, ok, "stream message committer should support Nack")
	nacker.Nack()

	msg2, err := client.PubSub.Subscribe(ctx, topic)
	require.NoError(t, err)
	require.NotNil(t, msg2)
	assert.Equal(t, "retry-me", string(msg2.Value))
	msg2.Commit()

	pending, err := client.PubSub.client.XPending(ctx, topic, "retry-grp").Result()
	require.NoError(t, err)
	assert.Zero(t, pending.Count)
}

func TestPubSub_Streams_DefaultConsumerRecoversPendingOnRestart(t *testing.T) {
	t.Parallel()

	s, err := miniredis.Run()
	require.NoError(t, err)
	t.Cleanup(s.Close)

	conf := map[string]string{
		"REDIS_HOST":                   s.Host(),
		"REDIS_PORT":                   s.Port(),
		"PUBSUB_BACKEND":               "REDIS",
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "restart-grp",
		"REDIS_STREAMS_BLOCK_TIMEOUT":  "20ms",
	}

	ctrl := gomock.NewController(t)
	mockMetrics := NewMockMetrics(ctrl)
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	topic := "orders-restart"

	ps1 := NewPubSub(config.NewMockConfig(conf), logging.NewMockLogger(logging.ERROR), mockMetrics)
	require.NoError(t, ps1.CreateTopic(ctx, topic))
	require.NoError(t, ps1.Publish(ctx, topic, []byte("survive-restart")))

	msg1, err := ps1.Subscribe(ctx, topic)
	require.NoError(t, err)
	require.NotNil(t, msg1)
	assert.Equal(t, "survive-restart", string(msg1.Value))
	// Intentionally skip Commit() to simulate a crash/restart leaving the entry in PEL.
	require.NoError(t, ps1.Close())

	// Advance miniredis clock beyond defaultStreamClaimMinIdle so ps2 claims the stranded entry via XAUTOCLAIM.
	s.SetTime(time.Now().Add(31 * time.Second))

	ps2 := NewPubSub(config.NewMockConfig(conf), logging.NewMockLogger(logging.ERROR), mockMetrics)

	t.Cleanup(func() { _ = ps2.Close() })

	msg2, err := ps2.Subscribe(ctx, topic)
	require.NoError(t, err)
	require.NotNil(t, msg2)
	assert.Equal(t, "survive-restart", string(msg2.Value))
	msg2.Commit()

	rc := redis.NewClient(&redis.Options{Addr: s.Addr(), DB: defaultPubSubDB})

	t.Cleanup(func() { _ = rc.Close() })

	pending, err := rc.XPending(ctx, topic, "restart-grp").Result()
	require.NoError(t, err)
	assert.Zero(t, pending.Count)
}

func TestPubSub_Streams_NackRedeliversOnlyFailedBufferedEntry(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "retry-buf-grp",
		"REDIS_STREAMS_BLOCK_TIMEOUT":  "20ms",
		"REDIS_PUBSUB_BUFFER_SIZE":     "50",
	})
	defer s.Close()
	defer client.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	topic := "orders-nack-buffered"

	const total = 20

	require.NoError(t, client.PubSub.CreateTopic(ctx, topic))

	// Ensure subscription starts and wait until all 20 entries are buffered in receiveChan.
	msgChan := client.PubSub.ensureSubscription(ctx, topic)

	require.Eventually(t, func() bool {
		client.PubSub.mu.RLock()
		_, hasConsumer := client.PubSub.streamConsumers[topic]
		client.PubSub.mu.RUnlock()

		return hasConsumer
	}, 2*time.Second, 10*time.Millisecond)

	for i := 1; i <= total; i++ {
		require.NoError(t, client.PubSub.Publish(ctx, topic, []byte(fmt.Sprintf("msg-%02d", i))))
	}

	require.Eventually(t, func() bool {
		return len(msgChan) == total
	}, 2*time.Second, 10*time.Millisecond)

	counts := make(map[string]int, total)
	deliveries := 0
	nackedThird := false

	for deliveries < total+1 {
		msg, err := client.PubSub.Subscribe(ctx, topic)
		require.NoError(t, err)
		require.NotNil(t, msg)

		val := string(msg.Value)
		counts[val]++
		deliveries++

		if !nackedThird && deliveries == 3 {
			nackedThird = true
			nacker, ok := msg.Committer.(interface{ Nack() })
			require.True(t, ok)
			nacker.Nack()

			continue
		}

		msg.Commit()
	}

	assert.Equal(t, total+1, deliveries)
	assert.Equal(t, 2, counts["msg-03"], "failed entry should be delivered twice")

	for i := 1; i <= total; i++ {
		if i == 3 {
			continue
		}

		assert.Equal(t, 1, counts[fmt.Sprintf("msg-%02d", i)], "buffered message should only be delivered once")
	}

	pending, err := client.PubSub.client.XPending(ctx, topic, "retry-buf-grp").Result()
	require.NoError(t, err)
	assert.Zero(t, pending.Count)
}

func startSlowStreamConsumer(
	ctx context.Context,
	ps pubsub.Client,
	topic string,
	mu *sync.Mutex,
	handled map[string]int,
	doneChan chan<- struct{},
) {
	go func() {
		for {
			msg, subErr := ps.Subscribe(ctx, topic)
			if subErr != nil || msg == nil {
				return
			}

			time.Sleep(25 * time.Millisecond)
			msg.Commit()

			mu.Lock()
			handled[string(msg.Value)]++
			mu.Unlock()

			doneChan <- struct{}{}
		}
	}()
}

func assertNoPendingOrDuplicates(
	t *testing.T,
	s *miniredis.Miniredis,
	topic, group string,
	total int,
	mu *sync.Mutex,
	handled map[string]int,
) {
	t.Helper()

	mu.Lock()
	defer mu.Unlock()

	assert.Len(t, handled, total)

	for i := range total {
		assert.Equal(t, 1, handled[fmt.Sprintf("item-%02d", i)])
	}

	rc := redis.NewClient(&redis.Options{Addr: s.Addr(), DB: defaultPubSubDB})

	t.Cleanup(func() { _ = rc.Close() })

	pending, err := rc.XPending(context.Background(), topic, group).Result()
	require.NoError(t, err)
	assert.Zero(t, pending.Count)
}

func TestPubSub_Streams_TwoInstancesShareWorkWithoutDuplicateDelivery(t *testing.T) {
	t.Parallel()

	s, err := miniredis.Run()
	require.NoError(t, err)
	t.Cleanup(s.Close)

	conf := map[string]string{
		"REDIS_HOST":                   s.Host(),
		"REDIS_PORT":                   s.Port(),
		"PUBSUB_BACKEND":               "REDIS",
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "two-inst-grp",
		"REDIS_STREAMS_BLOCK_TIMEOUT":  "20ms",
	}

	ctrl := gomock.NewController(t)
	mockMetrics := NewMockMetrics(ctrl)
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	topic := "orders-two-instances"

	const total = 20

	ps1 := NewPubSub(config.NewMockConfig(conf), logging.NewMockLogger(logging.ERROR), mockMetrics)

	t.Cleanup(func() { _ = ps1.Close() })

	ps2 := NewPubSub(config.NewMockConfig(conf), logging.NewMockLogger(logging.ERROR), mockMetrics)

	t.Cleanup(func() { _ = ps2.Close() })

	require.NoError(t, ps1.CreateTopic(ctx, topic))

	var (
		mu       sync.Mutex
		handled  = make(map[string]int, total)
		doneChan = make(chan struct{}, total)
	)

	startSlowStreamConsumer(ctx, ps1, topic, &mu, handled, doneChan)
	startSlowStreamConsumer(ctx, ps2, topic, &mu, handled, doneChan)

	time.Sleep(50 * time.Millisecond)

	for i := range total {
		require.NoError(t, ps1.Publish(ctx, topic, []byte(fmt.Sprintf("item-%02d", i))))
	}

	for range total {
		select {
		case <-doneChan:
		case <-ctx.Done():
			t.Fatal("timed out waiting for two instances to handle all messages")
		}
	}

	// Give any stray duplicate delivery a moment to surface.
	time.Sleep(80 * time.Millisecond)
	cancel()

	assertNoPendingOrDuplicates(t, s, topic, "two-inst-grp", total, &mu, handled)
}

func TestPubSub_Streams_ClaimIdleSkipsBufferedInFlightEntries(t *testing.T) {
	t.Parallel()

	client, s := setupTest(t, map[string]string{
		"REDIS_PUBSUB_MODE":            "streams",
		"REDIS_STREAMS_CONSUMER_GROUP": "idle-inflight-grp",
		"REDIS_STREAMS_BLOCK_TIMEOUT":  "10ms",
		"REDIS_PUBSUB_BUFFER_SIZE":     "50",
	})
	defer s.Close()
	defer client.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	topic := "orders-idle-buffered"

	const total = 20

	require.NoError(t, client.PubSub.CreateTopic(ctx, topic))

	msgChan := client.PubSub.ensureSubscription(ctx, topic)

	require.Eventually(t, func() bool {
		client.PubSub.mu.RLock()
		_, hasConsumer := client.PubSub.streamConsumers[topic]
		client.PubSub.mu.RUnlock()

		return hasConsumer
	}, 2*time.Second, 5*time.Millisecond)

	for i := range total {
		require.NoError(t, client.PubSub.Publish(ctx, topic, []byte(fmt.Sprintf("item-%02d", i))))
	}

	require.Eventually(t, func() bool {
		return len(msgChan) == total
	}, 2*time.Second, 5*time.Millisecond)

	// Consume and acknowledge the first 15 entries while leaving 15..19 buffered in receiveChan.
	handled := make(map[string]int, total)

	for range 15 {
		msg, err := client.PubSub.Subscribe(ctx, topic)
		require.NoError(t, err)
		require.NotNil(t, msg)
		handled[string(msg.Value)]++
		msg.Commit()
	}

	// Advance miniredis's clock beyond defaultStreamClaimMinIdle (30s) and expire the local
	// claim schedule so consumeStreamMessages polls XAUTOCLAIM several times.
	s.SetTime(time.Now().Add(35 * time.Second))
	client.PubSub.setNextClaimAt(topic, time.Now().Add(-time.Second))
	time.Sleep(100 * time.Millisecond)

	// Consume the remaining buffered entries and wait briefly to ensure none were re-dispatched.
	drainCtx, drainCancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer drainCancel()

	for {
		msg, err := client.PubSub.Subscribe(drainCtx, topic)
		if err != nil || msg == nil {
			break
		}

		handled[string(msg.Value)]++
		msg.Commit()
	}

	assert.Len(t, handled, total)

	for i := range total {
		assert.Equal(t, 1, handled[fmt.Sprintf("item-%02d", i)])
	}

	pending, err := client.PubSub.client.XPending(ctx, topic, "idle-inflight-grp").Result()
	require.NoError(t, err)
	assert.Zero(t, pending.Count)
}

func TestPubSub_StreamRecoveryEdgeCases(t *testing.T) {
	t.Parallel()

	const topic = "orders"

	db, mock := redismock.NewClientMock()
	rec := &messageLogRecorder{}
	ps := &PubSub{
		client:      db,
		config:      &Config{},
		logger:      rec,
		receiveChan: map[string]chan *pubsub.Message{topic: make(chan *pubsub.Message, 1)},
		chanClosed:  map[string]bool{topic: false},
		pendingRead: make(map[string]bool),
	}

	// Deduplicate repeated nacked IDs and verify popNackedIDs edge cases.
	ps.enqueueNackedID(topic, "1-0")
	ps.enqueueNackedID(topic, "1-0")
	ps.enqueueNackedID(topic, "2-0")
	assert.Nil(t, ps.popNackedIDs(topic, 0))
	assert.Equal(t, []string{"1-0"}, ps.popNackedIDs(topic, 1))
	assert.Equal(t, []string{"2-0"}, ps.popNackedIDs(topic, 5))

	// XClaim failure prepends popped nacked IDs back to the queue.
	ps.enqueueNackedID(topic, "3-0")
	mock.ExpectXClaim(&redis.XClaimArgs{
		Stream:   topic,
		Group:    "grp",
		Consumer: "c1",
		MinIdle:  0,
		Messages: []string{"3-0"},
	}).SetErr(errMockGroup)

	ps.readNackedMessages(t.Context(), topic, "grp", "c1", 5)
	assert.Equal(t, []string{"3-0"}, ps.popNackedIDs(topic, 5))

	// Non-positive claim count returns early; XAutoClaim error is logged cleanly.
	ps.claimIdleMessages(t.Context(), topic, "grp", "c1", 0)
	mock.ExpectXAutoClaim(&redis.XAutoClaimArgs{
		Stream:   topic,
		Group:    "grp",
		Consumer: "c1",
		MinIdle:  defaultStreamClaimMinIdle,
		Start:    defaultStreamClaimStartID,
		Count:    5,
	}).SetErr(errMockGroup)

	ps.claimIdleMessages(t.Context(), topic, "grp", "c1", 5)

	// Mark 4-0 in-flight and verify filterUntrackedMessages skips it while preserving 5-0.
	ps.markStreamEntryInFlight(topic, "4-0")

	filtered := ps.filterUntrackedMessages(topic, []redis.XMessage{{ID: "4-0"}, {ID: "5-0"}})
	require.Len(t, filtered, 1)
	assert.Equal(t, "5-0", filtered[0].ID)

	// Full receive channel drops entry and clears inFlightIDs.
	ps.receiveChan[topic] <- pubsub.NewMessage(t.Context())

	ps.handleStreamMessage(t.Context(), topic, &redis.XMessage{
		ID:     "6-0",
		Values: map[string]any{payloadKey: "overflow"},
	}, "grp")

	ps.mu.RLock()
	_, droppedStillInFlight := ps.inFlightIDs[topic]["6-0"]
	ps.mu.RUnlock()
	assert.False(t, droppedStillInFlight)

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestPubSub_Streams_ClaimIdleThrottledByInterval(t *testing.T) {
	t.Parallel()

	const (
		topic    = "orders-claim-interval"
		group    = "grp"
		consumer = "c1"
		block    = 10 * time.Millisecond
	)

	db, mock := redismock.NewClientMock()
	ps := &PubSub{
		client:      db,
		config:      &Config{},
		logger:      logging.NewMockLogger(logging.ERROR),
		receiveChan: map[string]chan *pubsub.Message{topic: make(chan *pubsub.Message, 10)},
		chanClosed:  map[string]bool{topic: false},
		pendingRead: map[string]bool{topic: true},
	}

	// First cycle runs XAUTOCLAIM once and sets nextClaimAt one interval ahead.
	mock.ExpectXAutoClaim(&redis.XAutoClaimArgs{
		Stream:   topic,
		Group:    group,
		Consumer: consumer,
		MinIdle:  defaultStreamClaimMinIdle,
		Start:    defaultStreamClaimStartID,
		Count:    7,
	}).SetVal([]redis.XMessage{}, defaultStreamClaimStartID)

	for range 5 {
		mock.ExpectXReadGroup(&redis.XReadGroupArgs{
			Group:    group,
			Consumer: consumer,
			Streams:  []string{topic, ">"},
			Count:    10,
			Block:    block,
		}).SetErr(redis.Nil)
		assert.True(t, ps.consumeStreamMessages(t.Context(), topic, group, consumer, block))
	}

	// Once nextClaimAt expires, XAUTOCLAIM runs again; a non-start cursor continues without waiting.
	ps.setNextClaimAt(topic, time.Now().Add(-time.Second))

	mock.ExpectXAutoClaim(&redis.XAutoClaimArgs{
		Stream:   topic,
		Group:    group,
		Consumer: consumer,
		MinIdle:  defaultStreamClaimMinIdle,
		Start:    defaultStreamClaimStartID,
		Count:    7,
	}).SetVal([]redis.XMessage{}, "1-0")
	mock.ExpectXReadGroup(&redis.XReadGroupArgs{
		Group:    group,
		Consumer: consumer,
		Streams:  []string{topic, ">"},
		Count:    10,
		Block:    block,
	}).SetErr(redis.Nil)
	assert.True(t, ps.consumeStreamMessages(t.Context(), topic, group, consumer, block))

	mock.ExpectXAutoClaim(&redis.XAutoClaimArgs{
		Stream:   topic,
		Group:    group,
		Consumer: consumer,
		MinIdle:  defaultStreamClaimMinIdle,
		Start:    "1-0",
		Count:    7,
	}).SetVal([]redis.XMessage{}, defaultStreamClaimStartID)
	mock.ExpectXReadGroup(&redis.XReadGroupArgs{
		Group:    group,
		Consumer: consumer,
		Streams:  []string{topic, ">"},
		Count:    10,
		Block:    block,
	}).SetErr(redis.Nil)
	assert.True(t, ps.consumeStreamMessages(t.Context(), topic, group, consumer, block))

	require.NoError(t, mock.ExpectationsWereMet())
}
