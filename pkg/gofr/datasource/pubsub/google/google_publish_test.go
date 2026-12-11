package google

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	gcPubSub "cloud.google.com/go/pubsub" //nolint:staticcheck // the package under test is still on pubsub v1; the v2 migration is a separate change
	"cloud.google.com/go/pubsub/pstest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"gofr.dev/pkg/gofr/logging"
)

// countingReactor counts every call to the RPC it is registered for and, once armed, fails it with err.
type countingReactor struct {
	calls atomic.Int32
	armed atomic.Bool
	err   error
}

func (r *countingReactor) React(_ any) (handled bool, ret any, err error) {
	r.calls.Add(1)

	if r.armed.Load() && r.err != nil {
		return true, nil, r.err
	}

	return false, nil, nil
}

type publishEnv struct {
	g         *googleClient
	srv       *pstest.Server
	getTopic  *countingReactor
	createTop *countingReactor
}

// newPublishEnv builds a googleClient on a pstest server whose GetTopic and CreateTopic calls are counted
// and can be made to fail with err once armed.
func newPublishEnv(t *testing.T, err error, metrics Metrics) *publishEnv {
	t.Helper()

	env := &publishEnv{
		getTopic:  &countingReactor{err: err},
		createTop: &countingReactor{err: err},
	}

	env.srv = newTestServer(t,
		pstest.ServerReactorOption{FuncName: "GetTopic", Reactor: env.getTopic},
		pstest.ServerReactorOption{FuncName: "CreateTopic", Reactor: env.createTop})

	client := newClientForServer(t, env.srv)

	t.Cleanup(func() { _ = client.Close() })

	env.g = &googleClient{
		client:  client,
		logger:  logging.NewMockLogger(logging.DEBUG),
		metrics: metrics,
		Config:  Config{ProjectID: "test-project", SubscriptionName: "sub"},
	}

	return env
}

func (e *publishEnv) precreateTopic(t *testing.T, name string) {
	t.Helper()

	_, err := e.g.client.CreateTopic(t.Context(), name)
	require.NoError(t, err)

	e.getTopic.calls.Store(0)
	e.createTop.calls.Store(0)
}

func (e *publishEnv) arm() {
	e.getTopic.armed.Store(true)
	e.createTop.armed.Store(true)
}

func TestGoogleClient_Publish_PublisherOnlyRole(t *testing.T) {
	ctrl := gomock.NewController(t)
	metrics := NewMockMetrics(ctrl)

	metrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_publish_total_count", "topic", "pub-only")
	metrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_publish_success_count", "topic", "pub-only")

	env := newPublishEnv(t, grpcstatus.Error(codes.PermissionDenied, "denied"), metrics)
	env.precreateTopic(t, "pub-only")
	env.arm()

	require.NoError(t, env.g.Publish(t.Context(), "pub-only", []byte("hello")))
	assert.Len(t, env.srv.Messages(), 1)
}

func TestGoogleClient_Publish_NoAdminRPCPerMessage(t *testing.T) {
	ctrl := gomock.NewController(t)
	metrics := NewMockMetrics(ctrl)

	metrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), "topic", "no-admin").Times(6)

	env := newPublishEnv(t, nil, metrics)
	env.precreateTopic(t, "no-admin")

	for range 3 {
		require.NoError(t, env.g.Publish(t.Context(), "no-admin", []byte("m")))
	}

	assert.Zero(t, env.getTopic.calls.Load(), "GetTopic must not be called by Publish")
	assert.Zero(t, env.createTop.calls.Load(), "CreateTopic must not be called by Publish")
	assert.Len(t, env.srv.Messages(), 3)
}

func TestGoogleClient_Publish_CreatesMissingTopicOnce(t *testing.T) {
	ctrl := gomock.NewController(t)
	metrics := NewMockMetrics(ctrl)

	metrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), "topic", "missing").Times(4)

	env := newPublishEnv(t, nil, metrics)

	for range 2 {
		require.NoError(t, env.g.Publish(t.Context(), "missing", []byte("m")))
	}

	assert.Equal(t, int32(1), env.createTop.calls.Load())
	assert.Zero(t, env.getTopic.calls.Load())
	assert.Len(t, env.srv.Messages(), 2)
}

func TestGoogleClient_Publish_CreateTopicDenied(t *testing.T) {
	ctrl := gomock.NewController(t)
	metrics := NewMockMetrics(ctrl)

	// only the total count is expected: a success count would fail the strict mock
	metrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_publish_total_count", "topic", "denied-create")

	env := newPublishEnv(t, grpcstatus.Error(codes.PermissionDenied, "denied"), metrics)
	env.arm()

	err := env.g.Publish(t.Context(), "denied-create", []byte("m"))

	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, grpcstatus.Code(err))
	assert.Empty(t, env.srv.Messages())
}

func TestGoogleClient_getTopic_ExistsErrorDoesNotCreate(t *testing.T) {
	env := newPublishEnv(t, grpcstatus.Error(codes.PermissionDenied, "denied"), nil)
	env.precreateTopic(t, "exists-err")
	env.getTopic.armed.Store(true)

	_, err := env.g.getTopic(t.Context(), "exists-err")

	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, grpcstatus.Code(err))
	assert.Zero(t, env.createTop.calls.Load(), "an Exists error must not turn into CreateTopic")
}

func TestGoogleClient_getTopic_CreateRaceAlreadyExists(t *testing.T) {
	env := newPublishEnv(t, grpcstatus.Error(codes.NotFound, "not found"), nil)
	env.precreateTopic(t, "race")
	env.getTopic.armed.Store(true)

	_, err := env.g.getTopic(t.Context(), "race")

	require.NoError(t, err, "AlreadyExists from CreateTopic means the topic is there")
}

func TestGoogleClient_Close_StopsCachedTopics(t *testing.T) {
	ctrl := gomock.NewController(t)
	metrics := NewMockMetrics(ctrl)

	metrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), "topic", "to-close").Times(2)

	env := newPublishEnv(t, nil, metrics)
	env.precreateTopic(t, "to-close")

	require.NoError(t, env.g.Publish(t.Context(), "to-close", []byte("m")))
	require.NotEmpty(t, env.g.topics)

	require.NoError(t, env.g.Close())
	assert.Empty(t, env.g.topics)
}

// Close must flush: a message queued without waiting for its result reaches the server.
// Old code: no Stop on the cached handle, so the queued message is dropped (google.go Close).
func TestGoogleClient_Close_FlushesPendingMessages(t *testing.T) {
	env := newPublishEnv(t, nil, nil)
	env.precreateTopic(t, "flush")

	topic, err := env.g.publisherTopic("flush")
	require.NoError(t, err)

	_ = topic.Publish(t.Context(), &gcPubSub.Message{Data: []byte("pending")})

	require.NoError(t, env.g.Close())

	msgs := env.srv.Messages()
	require.Len(t, msgs, 1)
	assert.Equal(t, "pending", string(msgs[0].Data))
}

// Publish after Close fails at once. Without the closed flag it blocks on SDK retries of the
// closed connection (Canceled is retried) until the ctx deadline.
func TestGoogleClient_Publish_AfterCloseFailsFast(t *testing.T) {
	ctrl := gomock.NewController(t)
	metrics := NewMockMetrics(ctrl)

	metrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_publish_total_count", "topic", "late")

	env := newPublishEnv(t, nil, metrics)

	require.NoError(t, env.g.Close())

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	start := time.Now()
	err := env.g.Publish(ctx, "late", []byte("m"))

	require.ErrorIs(t, err, errClientNotConnected)
	assert.Less(t, time.Since(start), 2*time.Second)
	assert.Empty(t, env.g.topics, "a closed client must not cache new handles")
}

// An already-canceled ctx must not queue a message that is then reported as failed.
// Old code: Publish queued the message regardless of ctx (google.go Publish), so it reached the server.
func TestGoogleClient_Publish_CanceledCtxSendsNothing(t *testing.T) {
	ctrl := gomock.NewController(t)
	metrics := NewMockMetrics(ctrl)

	metrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_publish_total_count", "topic", "gone")

	env := newPublishEnv(t, nil, metrics)
	env.precreateTopic(t, "gone")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	require.ErrorIs(t, env.g.Publish(ctx, "gone", []byte("m")), context.Canceled)
	require.NoError(t, env.g.Close())
	assert.Empty(t, env.srv.Messages())
}
