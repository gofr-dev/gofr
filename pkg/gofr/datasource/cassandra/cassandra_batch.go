package cassandra

import (
	"context"
	"time"
)

func (c *Client) BatchQuery(name, stmt string, values ...any) error {
	return c.BatchQueryWithCtx(context.Background(), name, stmt, values...)
}

func (c *Client) ExecuteBatch(name string) error {
	return c.ExecuteBatchWithCtx(context.Background(), name)
}

func (c *Client) ExecuteBatchCAS(name string, dest ...any) (bool, error) {
	return c.ExecuteBatchCASWithCtx(context.Background(), name, dest...)
}

// BatchQueryWithCtx adds a statement to the named batch, which must have been created with NewBatchWithCtx.
func (c *Client) BatchQueryWithCtx(ctx context.Context, name, stmt string, values ...any) error {
	span := c.addTrace(ctx, "batch-query", stmt)

	defer c.sendOperationStats(&QueryLog{
		Operation: "BatchQueryWithCtx",
		Query:     stmt,
		Keyspace:  c.config.Keyspace,
	}, time.Now(), "batch-query", span)

	c.cassandra.batchMu.Lock()
	defer c.cassandra.batchMu.Unlock()

	b, ok := c.cassandra.batches[name]
	if !ok {
		return errBatchNotInitialized
	}

	// b.Query appends to the batch, so it runs under the lock to keep two callers off one batch.
	b.Query(stmt, values...)

	return nil
}

// ExecuteBatchWithCtx runs the named batch. The batch is used up whether the run succeeds or fails,
// so a second call with the same name returns errBatchNotInitialized and a retry must build the batch again.
func (c *Client) ExecuteBatchWithCtx(ctx context.Context, name string) error {
	span := c.addTrace(ctx, "execute-batch", "batch")

	defer c.sendOperationStats(&QueryLog{
		Operation: "ExecuteBatchWithCtx",
		Query:     "batch",
		Keyspace:  c.config.Keyspace,
	}, time.Now(), "execute-batch", span)

	b, ok := c.cassandra.takeBatch(name)
	if !ok {
		return errBatchNotInitialized
	}

	return c.cassandra.session.executeBatch(b)
}

// ExecuteBatchCASWithCtx runs the named batch as a compare-and-set. Like ExecuteBatchWithCtx, it uses the
// batch up whether the run succeeds or fails.
func (c *Client) ExecuteBatchCASWithCtx(ctx context.Context, name string, dest ...any) (bool, error) {
	span := c.addTrace(ctx, "execute-batch-cas", "batch")

	defer c.sendOperationStats(&QueryLog{
		Operation: "ExecuteBatchCASWithCtx",
		Query:     "batch",
		Keyspace:  c.config.Keyspace,
	}, time.Now(), "execute-batch-cas", span)

	b, ok := c.cassandra.takeBatch(name)
	if !ok {
		return false, errBatchNotInitialized
	}

	return c.cassandra.session.executeBatchCAS(b, dest...)
}
