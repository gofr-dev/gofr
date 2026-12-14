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

	nb, ok := c.cassandra.lookupBatch(name)
	if !ok {
		return errBatchNotInitialized
	}

	nb.mu.Lock()
	defer nb.mu.Unlock()

	nb.b.Query(stmt, values...)

	return nil
}

// ExecuteBatchWithCtx runs the named batch. The batch stays on the client after it runs, so it can be
// retried after an error; running it again re-runs every statement in it.
func (c *Client) ExecuteBatchWithCtx(ctx context.Context, name string) error {
	span := c.addTrace(ctx, "execute-batch", "batch")

	defer c.sendOperationStats(&QueryLog{
		Operation: "ExecuteBatchWithCtx",
		Query:     "batch",
		Keyspace:  c.config.Keyspace,
	}, time.Now(), "execute-batch", span)

	nb, ok := c.cassandra.lookupBatch(name)
	if !ok {
		return errBatchNotInitialized
	}

	nb.mu.Lock()
	defer nb.mu.Unlock()

	return c.cassandra.session.executeBatch(nb.b)
}

// ExecuteBatchCASWithCtx runs the named batch as a compare-and-set. Like ExecuteBatchWithCtx, it leaves
// the batch on the client whether the run succeeds or fails.
func (c *Client) ExecuteBatchCASWithCtx(ctx context.Context, name string, dest ...any) (bool, error) {
	span := c.addTrace(ctx, "execute-batch-cas", "batch")

	defer c.sendOperationStats(&QueryLog{
		Operation: "ExecuteBatchCASWithCtx",
		Query:     "batch",
		Keyspace:  c.config.Keyspace,
	}, time.Now(), "execute-batch-cas", span)

	nb, ok := c.cassandra.lookupBatch(name)
	if !ok {
		return false, errBatchNotInitialized
	}

	nb.mu.Lock()
	defer nb.mu.Unlock()

	return c.cassandra.session.executeBatchCAS(nb.b, dest...)
}
