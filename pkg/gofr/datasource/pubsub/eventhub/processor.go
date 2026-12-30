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
	// After storage comes back, reading resumes only when the current wait ends: up to 30s.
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
	c.swapped = make(chan struct{})
	c.supervised = true
	c.processorMu.Unlock()

	c.processorCtx = cancel
	c.processorDone = done

	go func() {
		defer close(done)
		defer c.endSupervisor()

		c.superviseProcessor(ctx, first)
	}()
}

// superviseProcessor runs the processor and, whenever Run returns while ctx is live, replaces it with
// a new one after a backoff. The SDK stops a processor for good when one load-balance tick fails
// (for example a storage error), and a stopped Processor cannot be run again.
func (c *Client) superviseProcessor(ctx context.Context, proc eventProcessor) {
	failures := 0

	for proc != nil {
		// The stopped state is not cleared here: a new Run spends its first seconds retrying
		// storage. It clears when a partition is handed out or the run lasts healthyRunDuration.
		started := c.now()
		c.markRunStart(started)

		err := proc.Run(ctx)

		if ctx.Err() != nil {
			return
		}

		if err == nil {
			err = errProcessorExited
		}

		c.resolveRecovery()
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
		close(c.swapped)
		c.swapped = make(chan struct{})
		c.processorMu.Unlock()

		return proc
	}
}

// endSupervisor marks that no restart will come and wakes every Subscribe waiting for one.
func (c *Client) endSupervisor() {
	c.processorMu.Lock()
	defer c.processorMu.Unlock()

	c.supervisorEnded = true
	close(c.swapped)
}

// processorAndSignal returns the current processor with the channel that closes when it is replaced.
func (c *Client) processorAndSignal() (proc eventProcessor, swapped <-chan struct{}) {
	c.processorMu.RLock()
	defer c.processorMu.RUnlock()

	return c.processor, c.swapped
}

// restartComing reports whether the supervisor is still going to replace a stopped processor.
func (c *Client) restartComing() bool {
	c.processorMu.RLock()
	defer c.processorMu.RUnlock()

	return c.supervised && !c.supervisorEnded
}

// setProcessorErr records why the processor stopped; the run it ended no longer counts.
func (c *Client) setProcessorErr(err error) {
	c.processorMu.Lock()
	c.processorErr = err
	c.runStarted = time.Time{}
	c.processorMu.Unlock()
}

// markRunStart notes when the current processor's Run began.
func (c *Client) markRunStart(at time.Time) {
	c.processorMu.Lock()
	c.runStarted = at
	c.processorMu.Unlock()
}

// processorFailure is why the processor is stopped, or nil while it is running. A failure stays
// until the new processor hands out a partition or has run for healthyRunDuration.
func (c *Client) processorFailure() error {
	c.processorMu.RLock()
	defer c.processorMu.RUnlock()

	if c.processorErr == nil {
		return nil
	}

	if !c.runStarted.IsZero() && c.now().Sub(c.runStarted) >= healthyRunDuration {
		return nil
	}

	return c.processorErr
}

// processorRunning is called once a partition has been handed out: the processor is consuming, so
// a recorded failure is over.
func (c *Client) processorRunning() {
	c.processorMu.Lock()
	c.processorErr = nil
	c.processorMu.Unlock()

	c.logRecovered()
}

func (c *Client) logRecovered() {
	if c.stoppedLogged.CompareAndSwap(true, false) {
		c.logger.Logf("Event Hub processor is running again")
	}
}

// resolveRecovery logs the recovery when a recorded failure ended by a run of healthyRunDuration
// rather than a partition (an instance with no partitions never gets one). Health, Subscribe and
// the next failure call it, so the recovery is logged before the next outage and that outage is
// logged again. A failure not yet recorded is left alone.
func (c *Client) resolveRecovery() {
	if !c.stoppedLogged.Load() {
		return
	}

	c.processorMu.RLock()
	recorded := c.processorErr != nil
	c.processorMu.RUnlock()

	if !recorded || c.processorFailure() != nil {
		return
	}

	c.processorMu.Lock()
	c.processorErr = nil
	c.processorMu.Unlock()

	c.logRecovered()
}

// logStopped logs the stopped state once per outage; Subscribe is called every couple of seconds.
// Warnf is optional on the Logger interface, so a logger without it gets the line as an error.
func (c *Client) logStopped(err error) {
	if !c.stoppedLogged.CompareAndSwap(false, true) {
		return
	}

	if w, ok := c.logger.(interface{ Warnf(string, ...any) }); ok {
		w.Warnf("%v", err)

		return
	}

	c.logger.Errorf("%v", err)
}

// processorStoppedError is what Subscribe returns while there is no running processor.
func (c *Client) processorStoppedError() error {
	err := errProcessorStopped

	if cause := c.processorFailure(); cause != nil {
		err = fmt.Errorf("%w: %w", errProcessorStopped, cause)
	}

	c.logStopped(err)

	return err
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
