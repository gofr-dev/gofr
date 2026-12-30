package cassandra

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gocql/gocql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.uber.org/mock/gomock"
)

// fakeBatch is an in-memory batch. Its Query appends to a plain slice, just as gocql's Batch does,
// so two unsynchronized callers on the same batch are reported by the race detector.
type fakeBatch struct {
	stmts []string
}

func (f *fakeBatch) Query(stmt string, _ ...any) { f.stmts = append(f.stmts, stmt) }
func (*fakeBatch) getBatch() *gocql.Batch        { return nil }

// fakeSession hands out fakeBatch values and reports the configured execute results.
type fakeSession struct {
	execErr   error
	casErr    error
	casOK     bool
	execCalls atomic.Int32
	casCalls  atomic.Int32
}

func (*fakeSession) query(string, ...any) query { return nil }
func (*fakeSession) newBatch(gocql.BatchType) batch {
	return &fakeBatch{}
}
func (f *fakeSession) executeBatch(batch) error {
	f.execCalls.Add(1)

	return f.execErr
}
func (f *fakeSession) executeBatchCAS(batch, ...any) (bool, error) {
	f.casCalls.Add(1)

	return f.casOK, f.casErr
}

// newBatchTestClient builds a client that has no batches and uses a fakeSession. The logger and
// metrics mocks accept any number of calls from any goroutine.
func newBatchTestClient(t *testing.T) (*Client, *fakeSession) {
	t.Helper()

	ctrl := gomock.NewController(t)
	logger := NewMockLogger(ctrl)
	metrics := NewMockMetrics(ctrl)
	sess := &fakeSession{casOK: true}

	client := New(Config{Hosts: "host1", Port: 9042, Keyspace: "test_keyspace"})
	client.UseLogger(logger)
	client.UseMetrics(metrics)
	client.UseTracer(otel.GetTracerProvider().Tracer("gofr-cassandra"))
	client.cassandra.session = sess

	logger.EXPECT().Debug(gomock.Any()).AnyTimes()
	metrics.EXPECT().RecordHistogram(gomock.Any(), "app_cassandra_stats", gomock.Any(), gomock.Any(), gomock.Any(),
		gomock.Any(), gomock.Any()).AnyTimes()

	return client, sess
}

func Test_Batch_ConcurrentNewBatchQueryExecute(t *testing.T) {
	client, _ := newBatchTestClient(t)

	const workers = 50

	var wg sync.WaitGroup

	errs := make(chan error, workers)

	for i := range workers {
		wg.Add(1)

		go func() {
			defer wg.Done()

			name := fmt.Sprintf("batch-%d", i)
			ctx := context.Background()

			if err := client.NewBatchWithCtx(ctx, name, LoggedBatch); err != nil {
				errs <- err
				return
			}

			if err := client.BatchQueryWithCtx(ctx, name, "INSERT INTO t (id) VALUES (?)", i); err != nil {
				errs <- err
				return
			}

			errs <- client.ExecuteBatchWithCtx(ctx, name)
		}()
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	assert.Len(t, client.cassandra.batches, workers, "an executed batch stays on the client")
}

func Test_Batch_SameNameConcurrentQuery(t *testing.T) {
	client, _ := newBatchTestClient(t)

	const workers = 20

	require.NoError(t, client.NewBatchWithCtx(context.Background(), "shared", LoggedBatch))

	fb, ok := client.cassandra.batches["shared"].b.(*fakeBatch)
	require.True(t, ok)

	var wg sync.WaitGroup

	errs := make(chan error, workers)

	for range workers {
		wg.Add(1)

		go func() {
			defer wg.Done()

			errs <- client.BatchQueryWithCtx(context.Background(), "shared", "INSERT INTO t (id) VALUES (1)")
		}()
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	assert.Len(t, fb.stmts, workers)
}

func Test_ExecuteBatch_KeepsBatchAfterSuccess(t *testing.T) {
	client, sess := newBatchTestClient(t)

	require.NoError(t, client.NewBatch("b", LoggedBatch))
	require.NoError(t, client.ExecuteBatch("b"))

	// running it again re-runs the batch, as it did before batches were locked
	require.NoError(t, client.ExecuteBatch("b"))
	assert.EqualValues(t, 2, sess.execCalls.Load())
	assert.NoError(t, client.BatchQuery("b", "INSERT INTO t (id) VALUES (1)"))
}

func Test_ExecuteBatch_KeepsBatchAfterError(t *testing.T) {
	client, sess := newBatchTestClient(t)
	sess.execErr = errMock

	require.NoError(t, client.NewBatch("b", LoggedBatch))
	require.Equal(t, errMock, client.ExecuteBatch("b"))

	// the retry reaches the session again and surfaces the real error, not errBatchNotInitialized
	require.Equal(t, errMock, client.ExecuteBatch("b"))
	assert.EqualValues(t, 2, sess.execCalls.Load())
}

func Test_ExecuteBatchCAS_KeepsBatchAfterSuccess(t *testing.T) {
	client, sess := newBatchTestClient(t)

	require.NoError(t, client.NewBatch("b", LoggedBatch))

	for range 2 {
		applied, err := client.ExecuteBatchCAS("b")
		require.NoError(t, err)
		require.True(t, applied)
	}

	assert.EqualValues(t, 2, sess.casCalls.Load())
}

func Test_ExecuteBatchCAS_KeepsBatchAfterError(t *testing.T) {
	client, sess := newBatchTestClient(t)
	sess.casOK, sess.casErr = false, errMock

	require.NoError(t, client.NewBatch("b", LoggedBatch))

	for range 2 {
		applied, err := client.ExecuteBatchCAS("b")
		require.Equal(t, errMock, err)
		require.False(t, applied)
	}

	assert.EqualValues(t, 2, sess.casCalls.Load())
}
