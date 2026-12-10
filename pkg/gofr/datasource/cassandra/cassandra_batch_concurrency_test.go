package cassandra

import (
	"context"
	"fmt"
	"sync"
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
	execErr error
	casErr  error
	casOK   bool
}

func (*fakeSession) query(string, ...any) query { return nil }
func (*fakeSession) newBatch(gocql.BatchType) batch {
	return &fakeBatch{}
}
func (f *fakeSession) executeBatch(batch) error { return f.execErr }
func (f *fakeSession) executeBatchCAS(batch, ...any) (bool, error) {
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

	assert.Empty(t, client.cassandra.batches, "every executed batch must leave the map")
}

func Test_Batch_SameNameConcurrentQuery(t *testing.T) {
	client, _ := newBatchTestClient(t)

	const workers = 20

	require.NoError(t, client.NewBatchWithCtx(context.Background(), "shared", LoggedBatch))

	fb, ok := client.cassandra.batches["shared"].(*fakeBatch)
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

func Test_ExecuteBatch_RemovesBatch(t *testing.T) {
	client, _ := newBatchTestClient(t)

	require.NoError(t, client.NewBatch("b", LoggedBatch))
	require.NoError(t, client.ExecuteBatch("b"))

	assert.Equal(t, errBatchNotInitialized, client.BatchQuery("b", "INSERT INTO t (id) VALUES (1)"))
	assert.Equal(t, errBatchNotInitialized, client.ExecuteBatch("b"))
}

func Test_ExecuteBatch_RemovesBatchOnError(t *testing.T) {
	client, sess := newBatchTestClient(t)
	sess.execErr = errMock

	require.NoError(t, client.NewBatch("b", LoggedBatch))
	require.Equal(t, errMock, client.ExecuteBatch("b"))

	assert.Equal(t, errBatchNotInitialized, client.BatchQuery("b", "INSERT INTO t (id) VALUES (1)"))
}

func Test_ExecuteBatchCAS_RemovesBatch(t *testing.T) {
	client, _ := newBatchTestClient(t)

	require.NoError(t, client.NewBatch("b", LoggedBatch))

	applied, err := client.ExecuteBatchCAS("b")
	require.NoError(t, err)
	require.True(t, applied)

	assert.Equal(t, errBatchNotInitialized, client.BatchQuery("b", "INSERT INTO t (id) VALUES (1)"))
}

func Test_ExecuteBatchCAS_RemovesBatchOnError(t *testing.T) {
	client, sess := newBatchTestClient(t)
	sess.casOK, sess.casErr = false, errMock

	require.NoError(t, client.NewBatch("b", LoggedBatch))

	applied, err := client.ExecuteBatchCAS("b")
	require.Equal(t, errMock, err)
	require.False(t, applied)

	assert.Equal(t, errBatchNotInitialized, client.BatchQuery("b", "INSERT INTO t (id) VALUES (1)"))
}
