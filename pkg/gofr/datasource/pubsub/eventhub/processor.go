package eventhub

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azeventhubs"
)

var (
	errProcessorStopped = errors.New("eventhub processor is not running")
	errProcessorExited  = errors.New("eventhub processor returned without being stopped")
)

const (
	// minRestartBackoff and maxRestartBackoff bound the wait before a stopped processor is re-created.
	minRestartBackoff = time.Second
	maxRestartBackoff = 30 * time.Second

	// healthyRunDuration is how long a processor must run before its failure counts as a fresh one.
	// The SDK's partition ownership expires after a minute by default, so a run that long has
	// really been consuming.
	healthyRunDuration = time.Minute

	// processorStopWait is how long Close waits for the processor to wind down. The SDK's own
	// shutdown has a one-minute budget, which is longer than a typical shutdown grace period.
	processorStopWait = 3 * time.Second
)

// partitionReceiver is the part of *azeventhubs.ProcessorPartitionClient this package uses. It exists
// so the subscriber can be tested without a live namespace.
type partitionReceiver interface {
	ReceiveEvents(ctx context.Context, count int, options *azeventhubs.ReceiveEventsOptions) ([]*azeventhubs.ReceivedEventData, error)
	UpdateCheckpoint(ctx context.Context, event *azeventhubs.ReceivedEventData, options *azeventhubs.UpdateCheckpointOptions) error
	PartitionID() string
	Close(ctx context.Context) error
}

// eventProcessor is the part of *azeventhubs.Processor this package uses.
type eventProcessor interface {
	Run(ctx context.Context) error
	NextPartitionClient(ctx context.Context) partitionReceiver
}

// checkpointer records that an event was handled.
type checkpointer interface {
	UpdateCheckpoint(ctx context.Context, event *azeventhubs.ReceivedEventData, options *azeventhubs.UpdateCheckpointOptions) error
}

// sdkProcessor adapts *azeventhubs.Processor to eventProcessor.
type sdkProcessor struct {
	p *azeventhubs.Processor
}

func (s sdkProcessor) Run(ctx context.Context) error { return s.p.Run(ctx) }

// NextPartitionClient returns a nil interface, not an interface holding a nil pointer, when the
// SDK has no client to hand out; otherwise callers' "!= nil" checks would pass on it.
func (s sdkProcessor) NextPartitionClient(ctx context.Context) partitionReceiver {
	pc := s.p.NextPartitionClient(ctx)
	if pc == nil {
		return nil
	}

	return pc
}

// restartDelay returns how long to wait before re-creating the processor after the given number
// of consecutive failures (0 for the first): 1s, doubling, capped at 30s.
func restartDelay(failures int) time.Duration {
	delay := minRestartBackoff

	for i := 0; i < failures && delay < maxRestartBackoff; i++ {
		delay *= 2
	}

	return min(delay, maxRestartBackoff)
}

// sleepCtx waits for d and reports false if ctx ended first.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// startProcessor makes first the current processor and supervises it in the background until Close.
func (c *Client) startProcessor(first eventProcessor) {
	ctx, cancel := context.WithCancel(context.Background())

	if c.wait == nil {
		c.wait = sleepCtx
	}

	if c.now == nil {
		c.now = time.Now
	}

	if c.stopWait == 0 {
		c.stopWait = processorStopWait
	}

	done := make(chan struct{})

	c.processorMu.Lock()
	c.processor = first
	c.processorMu.Unlock()

	c.processorCtx = cancel
	c.processorDone = done

	go func() {
		defer close(done)

		c.superviseProcessor(ctx, first)
	}()
}

// superviseProcessor runs the processor and, whenever Run returns while ctx is live, replaces it with
// a new one after a backoff. The SDK stops a processor for good when one load-balance tick fails
// (for example a storage error), and a stopped Processor cannot be run again.
func (c *Client) superviseProcessor(ctx context.Context, proc eventProcessor) {
	failures := 0

	for proc != nil {
		c.setProcessorErr(nil)

		started := c.now()
		err := proc.Run(ctx)

		if ctx.Err() != nil {
			return
		}

		if err == nil {
			err = errProcessorExited
		}

		c.setProcessorErr(err)
		c.logger.Errorf("error occurred while running processor %v", err)

		// A processor that ran long enough was working; its failure starts the backoff over.
		if c.now().Sub(started) >= healthyRunDuration {
			failures = 0
		}

		proc = c.replaceProcessor(ctx, &failures)
	}
}

// replaceProcessor waits out the backoff and builds a new processor, retrying a failing factory with
// the same backoff. It returns nil only when ctx ended.
func (c *Client) replaceProcessor(ctx context.Context, failures *int) eventProcessor {
	for {
		delay := restartDelay(*failures)
		*failures++

		c.logger.Debugf("Event Hub processor will be re-created in %v", delay)

		if !c.wait(ctx, delay) {
			return nil
		}

		proc, err := c.newProcessor()
		if err != nil {
			c.setProcessorErr(err)
			c.logger.Errorf("error occurred while creating processor %v", err)

			continue
		}

		c.processorMu.Lock()
		c.processor = proc
		c.processorMu.Unlock()

		return proc
	}
}

func (c *Client) currentProcessor() eventProcessor {
	c.processorMu.RLock()
	defer c.processorMu.RUnlock()

	return c.processor
}

func (c *Client) setProcessorErr(err error) {
	c.processorMu.Lock()
	c.processorErr = err
	c.processorMu.Unlock()
}

// processorFailure is why the processor is stopped, or nil while it is running.
func (c *Client) processorFailure() error {
	c.processorMu.RLock()
	defer c.processorMu.RUnlock()

	return c.processorErr
}

// processorStoppedError is what Subscribe returns while there is no running processor.
func (c *Client) processorStoppedError() error {
	if err := c.processorFailure(); err != nil {
		return fmt.Errorf("%w: %w", errProcessorStopped, err)
	}

	return errProcessorStopped
}

// awaitProcessorStop waits for the supervisor to return, for at most stopWait.
func (c *Client) awaitProcessorStop() {
	if c.processorDone == nil {
		return
	}

	timer := time.NewTimer(c.stopWait)
	defer timer.Stop()

	select {
	case <-c.processorDone:
	case <-timer.C:
		c.logger.Errorf("Event Hub processor did not stop within %v", c.stopWait)
	}
}
