package eventhub

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azeventhubs"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"gofr.dev/pkg/gofr/datasource"
	"gofr.dev/pkg/gofr/datasource/pubsub"
)

var (
	errListOwnership = errors.New("list ownership: checkpoint container not found")
	errFactory       = errors.New("create processor failed")
)

// discardLogger is a Logger that ignores everything, so the supervisor's goroutine can log freely.
type discardLogger struct{}

func (discardLogger) Debug(...any)          {}
func (discardLogger) Debugf(string, ...any) {}
func (discardLogger) Log(...any)            {}
func (discardLogger) Logf(string, ...any)   {}
func (discardLogger) Error(...any)          {}
func (discardLogger) Fatal(...any)          {}
func (discardLogger) Errorf(string, ...any) {}

// fakeProcessor is an eventProcessor whose behavior each test scripts.
type fakeProcessor struct {
	run  func(ctx context.Context) error
	next func(ctx context.Context) partitionReceiver
}

func (f *fakeProcessor) Run(ctx context.Context) error {
	if f.run == nil {
		<-ctx.Done()

		return nil
	}

	return f.run(ctx)
}

func (f *fakeProcessor) NextPartitionClient(ctx context.Context) partitionReceiver {
	if f.next == nil {
		return nil
	}

	return f.next(ctx)
}

// fakePartition is a partitionReceiver that serves one scripted batch.
type fakePartition struct {
	id            string
	events        []*azeventhubs.ReceivedEventData
	receiveErr    error
	checkpointErr error

	mu           sync.Mutex
	checkpointed []*azeventhubs.ReceivedEventData
	closed       int
}

func (f *fakePartition) ReceiveEvents(context.Context, int, *azeventhubs.ReceiveEventsOptions) ([]*azeventhubs.ReceivedEventData, error) {
	return f.events, f.receiveErr
}

func (f *fakePartition) UpdateCheckpoint(_ context.Context, event *azeventhubs.ReceivedEventData,
	_ *azeventhubs.UpdateCheckpointOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.checkpointed = append(f.checkpointed, event)

	return f.checkpointErr
}

func (f *fakePartition) PartitionID() string { return f.id }

func (f *fakePartition) Close(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.closed++

	return nil
}

// orderConsumer is a consumer that notes whether the processor had stopped when it was closed.
type orderConsumer struct {
	mockConsumerClient
	runReturned *atomic.Bool
	sawReturned atomic.Bool
}

func (o *orderConsumer) Close(context.Context) error {
	o.sawReturned.Store(o.runReturned.Load())

	return nil
}

// supervisedClient builds a client that looks connected and whose supervisor uses a fake clock:
// wait records the requested delay and returns at once, so no test sleeps.
type supervisedClient struct {
	*Client

	mu     sync.Mutex
	delays []time.Duration
	clock  time.Time
}

func (s *supervisedClient) recordedDelays() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]time.Duration(nil), s.delays...)
}

func (s *supervisedClient) advance(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.clock = s.clock.Add(d)
}

func newSupervisedClient(t *testing.T, factory func() (eventProcessor, error)) *supervisedClient {
	t.Helper()

	s := &supervisedClient{Client: New(getTestConfigs()), clock: time.Unix(1_000_000, 0)}
	s.UseLogger(discardLogger{})
	s.UseMetrics(NewMockMetrics(gomock.NewController(t)))
	s.consumer = &mockConsumerClient{getPropsFunc: propsFunc([]string{"0", "1"}, nil)}
	s.newProcessor = factory
	s.wait = func(ctx context.Context, d time.Duration) bool {
		s.mu.Lock()
		s.delays = append(s.delays, d)
		s.mu.Unlock()

		return ctx.Err() == nil
	}
	s.now = func() time.Time {
		s.mu.Lock()
		defer s.mu.Unlock()

		return s.clock
	}

	return s
}

// scriptedFactory hands out the given processors in order and counts the calls.
func scriptedFactory(calls *atomic.Int32, procs ...*fakeProcessor) func() (eventProcessor, error) {
	return func() (eventProcessor, error) {
		i := int(calls.Add(1)) - 1
		if i >= len(procs) {
			return nil, errFactory
		}

		return procs[i], nil
	}
}

// awaitRunning waits until the processor reports it is running or the supervisor has exited.
func awaitRunning(t *testing.T, running, supervisorDone <-chan struct{}) {
	t.Helper()

	select {
	case <-running:
	case <-supervisorDone:
	}
}

func TestSubscribe_ProcessorStopped_NeverReadsFromLatest(t *testing.T) {
	consumer := &mockConsumerClient{getPropsFunc: propsFunc([]string{"0", "1"}, nil)}

	client := New(getTestConfigs())
	client.UseLogger(discardLogger{})
	client.producer = &azeventhubs.ProducerClient{}
	client.consumer = consumer
	client.processor = &fakeProcessor{next: func(context.Context) partitionReceiver { return nil }}

	msg, err := client.Subscribe(t.Context(), client.cfg.EventhubName)

	require.Nil(t, msg)
	require.ErrorIs(t, err, errProcessorStopped, "a stopped processor must surface as an error, not as an empty read")
	require.Empty(t, consumer.partitionCalls, "no partition may be read outside the processor")
}

func TestSubscribe_CanceledContextIsNotAnError(t *testing.T) {
	client := New(getTestConfigs())
	client.UseLogger(discardLogger{})
	client.producer = &azeventhubs.ProducerClient{}
	client.consumer = &mockConsumerClient{}
	client.processor = &fakeProcessor{next: func(context.Context) partitionReceiver { return nil }}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	msg, err := client.Subscribe(ctx, client.cfg.EventhubName)

	require.NoError(t, err)
	require.Nil(t, msg)
}

func TestSubscribe_DeliversEventAndCommitsIt(t *testing.T) {
	event := &azeventhubs.ReceivedEventData{EventData: azeventhubs.EventData{Body: []byte("hello")}}
	partition := &fakePartition{id: "3", events: []*azeventhubs.ReceivedEventData{event}}

	ctrl := gomock.NewController(t)
	metrics := NewMockMetrics(ctrl)
	metrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count", "topic", "t", "subscription_name", "3")
	metrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_success_count", "topic", "t", "subscription_name", "3")

	client := New(getTestConfigs())
	client.UseLogger(discardLogger{})
	client.UseMetrics(metrics)
	client.producer = &azeventhubs.ProducerClient{}
	client.consumer = &mockConsumerClient{}
	client.processor = &fakeProcessor{next: func(context.Context) partitionReceiver { return partition }}

	msg, err := client.Subscribe(t.Context(), "t")

	require.NoError(t, err)
	require.NotNil(t, msg)
	require.Equal(t, []byte("hello"), msg.Value)
	require.Equal(t, "t", msg.Topic)

	msg.Commit()

	require.Equal(t, []*azeventhubs.ReceivedEventData{event}, partition.checkpointed, "Commit must checkpoint the delivered event")
}

func TestSubscribe_NothingToDeliver(t *testing.T) {
	testCases := []struct {
		name      string
		partition *fakePartition
	}{
		{name: "receive_error", partition: &fakePartition{id: "0", receiveErr: errHealthProbe}},
		{name: "deadline_exceeded", partition: &fakePartition{id: "0", receiveErr: context.DeadlineExceeded}},
		{name: "no_events", partition: &fakePartition{id: "0"}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			metrics := NewMockMetrics(gomock.NewController(t))
			metrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count", "topic", "t", "subscription_name", "0")

			client := New(getTestConfigs())
			client.UseLogger(discardLogger{})
			client.UseMetrics(metrics)
			client.producer = &azeventhubs.ProducerClient{}
			client.consumer = &mockConsumerClient{}
			client.processor = &fakeProcessor{next: func(context.Context) partitionReceiver { return tc.partition }}

			msg, err := client.Subscribe(t.Context(), "t")

			require.NoError(t, err)
			require.Nil(t, msg)
			require.Equal(t, 1, tc.partition.closed, "the partition client must be released")
		})
	}
}

func TestHealth_DownWhileProcessorStopped(t *testing.T) {
	var calls atomic.Int32

	stopped := make(chan struct{})

	client := newSupervisedClient(t, scriptedFactory(&calls))
	// The restart wait parks until Close, so the "stopped" state is observed deterministically.
	client.wait = func(ctx context.Context, _ time.Duration) bool {
		close(stopped)
		<-ctx.Done()

		return false
	}

	client.startProcessor(&fakeProcessor{run: func(context.Context) error { return errListOwnership }})
	t.Cleanup(func() { _ = client.Close() })

	select {
	case <-stopped:
	case <-client.processorDone:
	}

	health := client.Health()

	require.Equal(t, datasource.StatusDown, health.Status, "Health must be down while the processor is stopped")
	require.Equal(t, "stopped", health.Details["processor"])
	require.Contains(t, health.Details["error"], errListOwnership.Error())
}

func TestProcessorSupervisor_RestartsAfterRunError(t *testing.T) {
	var calls atomic.Int32

	running := make(chan struct{})

	first := &fakeProcessor{run: func(context.Context) error { return errListOwnership }}
	second := &fakeProcessor{run: func(ctx context.Context) error {
		close(running)
		<-ctx.Done()

		return nil
	}}

	client := newSupervisedClient(t, scriptedFactory(&calls, second))
	client.startProcessor(first)
	t.Cleanup(func() { _ = client.Close() })

	awaitRunning(t, running, client.processorDone)

	require.EqualValues(t, 1, calls.Load(), "the stopped processor must be replaced by a new one")
	require.Equal(t, []time.Duration{time.Second}, client.recordedDelays())

	require.Equal(t, datasource.StatusDown, client.Health().Status,
		"a new processor that has not handed out a partition yet must not clear the stopped state")

	client.processorMu.RLock()
	current := client.processor
	client.processorMu.RUnlock()

	require.Same(t, second, current, "Subscribe must read from the new processor")
}

func TestProcessorSupervisor_RetriesWhenCreatingFails(t *testing.T) {
	var calls atomic.Int32

	running := make(chan struct{})

	third := &fakeProcessor{run: func(ctx context.Context) error {
		close(running)
		<-ctx.Done()

		return nil
	}}

	// The first two calls to the factory fail, the third succeeds.
	attempts := 0
	factory := func() (eventProcessor, error) {
		attempts++

		calls.Add(1)

		if attempts <= 2 {
			return nil, errFactory
		}

		return third, nil
	}

	client := newSupervisedClient(t, factory)
	client.startProcessor(&fakeProcessor{run: func(context.Context) error { return errListOwnership }})
	t.Cleanup(func() { _ = client.Close() })

	awaitRunning(t, running, client.processorDone)

	require.EqualValues(t, 3, calls.Load())
	require.Equal(t, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}, client.recordedDelays(),
		"a failing factory must back off like a failing Run")
}

func TestProcessorSupervisor_BackoffResetsAfterHealthyRun(t *testing.T) {
	var calls atomic.Int32

	running := make(chan struct{})

	var client *supervisedClient

	failAfter := func(d time.Duration) *fakeProcessor {
		return &fakeProcessor{run: func(context.Context) error {
			client.advance(d)

			return errListOwnership
		}}
	}

	last := &fakeProcessor{run: func(ctx context.Context) error {
		close(running)
		<-ctx.Done()

		return nil
	}}

	client = newSupervisedClient(t, scriptedFactory(&calls,
		failAfter(time.Second), failAfter(time.Second), failAfter(healthyRunDuration), failAfter(time.Second), last))
	client.startProcessor(failAfter(time.Second))
	t.Cleanup(func() { _ = client.Close() })

	awaitRunning(t, running, client.processorDone)

	require.Equal(t,
		[]time.Duration{time.Second, 2 * time.Second, 4 * time.Second, time.Second, 2 * time.Second},
		client.recordedDelays(), "a run that lasted healthyRunDuration must reset the backoff")
}

func TestRestartDelay(t *testing.T) {
	testCases := []struct {
		failures int
		expected time.Duration
	}{
		{0, time.Second},
		{1, 2 * time.Second},
		{2, 4 * time.Second},
		{3, 8 * time.Second},
		{4, 16 * time.Second},
		{5, 30 * time.Second},
		{6, 30 * time.Second},
		{1000, 30 * time.Second},
		{-1, time.Second},
	}

	for _, tc := range testCases {
		require.Equal(t, tc.expected, restartDelay(tc.failures), "failures=%d", tc.failures)
	}
}

func TestProcessorSupervisor_NoRestartAfterClose(t *testing.T) {
	var calls atomic.Int32

	var runReturned atomic.Bool

	started := make(chan struct{})

	proc := &fakeProcessor{run: func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		runReturned.Store(true)

		return nil
	}}

	consumer := &orderConsumer{runReturned: &runReturned}

	client := newSupervisedClient(t, scriptedFactory(&calls))
	client.consumer = consumer
	client.startProcessor(proc)

	<-started

	require.NoError(t, client.Close())

	require.True(t, consumer.sawReturned.Load(), "Close must stop the processor before it closes the consumer")
	require.EqualValues(t, 0, calls.Load(), "a processor stopped by Close must not be re-created")
	require.Empty(t, client.recordedDelays())

	<-client.processorDone
}

func TestClose_GivesUpWaitingForAStuckProcessor(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})

	t.Cleanup(func() { close(release) })

	// Run ignores its context, like an SDK call parked on a dead connection.
	proc := &fakeProcessor{run: func(context.Context) error {
		close(started)
		<-release

		return nil
	}}

	client := newSupervisedClient(t, scriptedFactory(&atomic.Int32{}))
	client.stopWait = time.Millisecond
	client.startProcessor(proc)

	<-started

	require.NoError(t, client.Close(), "Close must return once its wait for the processor runs out")
}

// A zero-value SDK processor never has a partition client ready, so with a canceled context its
// NextPartitionClient returns a nil pointer. The adapter must turn that into a nil interface.
func TestSDKProcessor_NilPartitionClientIsNilInterface(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	require.Nil(t, sdkProcessor{p: &azeventhubs.Processor{}}.NextPartitionClient(ctx), "no client must read as a nil interface")
}

func TestSubscribe_StoppedErrorCarriesTheCause(t *testing.T) {
	client := New(getTestConfigs())
	client.UseLogger(discardLogger{})
	client.producer = &azeventhubs.ProducerClient{}
	client.consumer = &mockConsumerClient{}
	client.processor = &fakeProcessor{}
	client.processorErr = errListOwnership

	_, err := client.Subscribe(t.Context(), client.cfg.EventhubName)

	require.ErrorIs(t, err, errProcessorStopped)
	require.ErrorIs(t, err, errListOwnership)
}

// countingLogger counts the warnings and info lines the client logs.
type countingLogger struct {
	discardLogger
	warns atomic.Int32
	infos atomic.Int32
}

func (l *countingLogger) Warnf(string, ...any) { l.warns.Add(1) }
func (l *countingLogger) Logf(string, ...any)  { l.infos.Add(1) }

// restartedClient has a stopped processor replaced by one that runs until Close and, when asked
// for a partition, serves the given one.
func restartedClient(t *testing.T, partition *fakePartition, loggers ...Logger) *supervisedClient {
	t.Helper()

	var calls atomic.Int32

	running := make(chan struct{})

	second := &fakeProcessor{
		run: func(ctx context.Context) error {
			close(running)
			<-ctx.Done()

			return nil
		},
		next: func(context.Context) partitionReceiver { return partition },
	}

	metrics := NewMockMetrics(gomock.NewController(t))
	metrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count", "topic", "t", "subscription_name", "0").AnyTimes()

	client := newSupervisedClient(t, scriptedFactory(&calls, second))
	client.UseMetrics(metrics)

	for _, l := range loggers {
		client.UseLogger(l)
	}

	client.producer = &azeventhubs.ProducerClient{}
	client.startProcessor(&fakeProcessor{run: func(context.Context) error { return errListOwnership }})
	t.Cleanup(func() { _ = client.Close() })

	awaitRunning(t, running, client.processorDone)

	return client
}

func TestHealth_DownUntilNewProcessorHandsOutPartitions(t *testing.T) {
	client := restartedClient(t, &fakePartition{id: "0"})

	health := client.Health()
	require.Equal(t, datasource.StatusDown, health.Status, "a processor that is only retrying storage must read as down")
	require.Equal(t, "stopped", health.Details["processor"])

	_, err := client.Subscribe(t.Context(), "t")
	require.NoError(t, err)

	health = client.Health()
	require.Equal(t, datasource.StatusUp, health.Status, "handing out a partition proves the processor is running")
	require.NotContains(t, health.Details, "processor")
}

func TestHealth_UpOnceProcessorHasRunHealthyRunDuration(t *testing.T) {
	client := restartedClient(t, &fakePartition{id: "0"})

	client.advance(healthyRunDuration - time.Second)
	require.Equal(t, datasource.StatusDown, client.Health().Status)

	client.advance(time.Second)
	require.Equal(t, datasource.StatusUp, client.Health().Status, "a run of healthyRunDuration counts as healthy")
}

func TestHealth_FreshStartIsUpBeforeAnyPartition(t *testing.T) {
	client := newSupervisedClient(t, scriptedFactory(new(atomic.Int32)))
	client.startProcessor(&fakeProcessor{})
	t.Cleanup(func() { _ = client.Close() })

	require.Equal(t, datasource.StatusUp, client.Health().Status, "a first start with no failure must read as up, as before")
}

func TestSubscribe_LogsStoppedAndRecoveryOnce(t *testing.T) {
	logger := &countingLogger{}

	partition := &fakePartition{id: "0"}
	served := false

	client := New(getTestConfigs())
	client.UseLogger(logger)
	client.producer = &azeventhubs.ProducerClient{}
	client.consumer = &mockConsumerClient{}
	client.processorErr = errListOwnership
	client.processor = &fakeProcessor{next: func(context.Context) partitionReceiver {
		if served {
			return partition
		}

		return nil
	}}

	metrics := NewMockMetrics(gomock.NewController(t))
	metrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count", "topic", "t", "subscription_name", "0").AnyTimes()
	client.UseMetrics(metrics)

	for range 3 {
		_, err := client.Subscribe(t.Context(), "t")
		require.ErrorIs(t, err, errProcessorStopped, "Subscribe must keep returning the error")
	}

	require.EqualValues(t, 1, logger.warns.Load(), "the stopped state must be logged once, not on every call")
	require.EqualValues(t, 0, logger.infos.Load())

	served = true

	for range 3 {
		_, err := client.Subscribe(t.Context(), "t")
		require.NoError(t, err)
	}

	require.EqualValues(t, 1, logger.warns.Load())
	require.EqualValues(t, 1, logger.infos.Load(), "recovery must be logged once")
	require.NoError(t, client.processorFailure())
}

// errorOnlyLogger has no Warnf, like an app logger written against the Logger interface.
type errorOnlyLogger struct {
	discardLogger
	errors atomic.Int32
}

func (l *errorOnlyLogger) Errorf(string, ...any) { l.errors.Add(1) }

func TestLogStopped_FallsBackWhenLoggerHasNoWarnf(t *testing.T) {
	logger := &errorOnlyLogger{}

	client := New(getTestConfigs())
	client.UseLogger(logger)
	require.NotNil(t, client.logger, "a logger without Warnf must still be accepted")

	client.logStopped(errProcessorStopped)
	client.logStopped(errProcessorStopped)

	require.EqualValues(t, 1, logger.errors.Load(), "the stopped state is logged once through an existing method")
}

func TestHealth_TimeBasedRecoveryIsLoggedOnce(t *testing.T) {
	logger := &countingLogger{}
	client := restartedClient(t, &fakePartition{id: "0"}, logger)

	client.logStopped(errProcessorStopped)
	client.advance(healthyRunDuration)

	require.Equal(t, datasource.StatusUp, client.Health().Status)
	require.Equal(t, datasource.StatusUp, client.Health().Status)
	require.EqualValues(t, 1, logger.infos.Load(), "health turning up without a partition must log the recovery too")

	client.logStopped(errProcessorStopped)
	require.EqualValues(t, 2, logger.warns.Load(), "the next outage must be logged again")
}

// signalLogger tells the test when the stopped state has been logged.
type signalLogger struct {
	countingLogger
	warned chan struct{}
}

func (l *signalLogger) Warnf(string, ...any) {
	if l.warns.Add(1) == 1 {
		close(l.warned)
	}
}

// waitingClient has a stopped processor that the supervisor replaces only when release is closed.
func waitingClient(t *testing.T, partition *fakePartition, release chan struct{}) (*supervisedClient, *signalLogger) {
	t.Helper()

	var calls atomic.Int32

	logger := &signalLogger{warned: make(chan struct{})}
	second := &fakeProcessor{next: func(context.Context) partitionReceiver { return partition }}

	metrics := NewMockMetrics(gomock.NewController(t))
	metrics.EXPECT().IncrementCounter(gomock.Any(), "app_pubsub_subscribe_total_count", "topic", "t", "subscription_name", "0").AnyTimes()

	client := newSupervisedClient(t, scriptedFactory(&calls, second))
	client.UseLogger(logger)
	client.UseMetrics(metrics)
	client.producer = &azeventhubs.ProducerClient{}
	client.wait = func(ctx context.Context, _ time.Duration) bool {
		select {
		case <-release:
			return true
		case <-ctx.Done():
			return false
		}
	}

	client.startProcessor(&fakeProcessor{run: func(context.Context) error { return errListOwnership }})

	return client, logger
}

func TestSubscribe_WaitsForTheRestartedProcessor(t *testing.T) {
	release := make(chan struct{})
	partition := &fakePartition{id: "0"}
	client, logger := waitingClient(t, partition, release)
	t.Cleanup(func() { _ = client.Close() })

	const subscribers = 3

	results := make(chan error, subscribers)

	for range subscribers {
		go func() {
			_, err := client.Subscribe(t.Context(), "t")
			results <- err
		}()
	}

	<-logger.warned

	select {
	case err := <-results:
		t.Fatalf("Subscribe must wait while a restart is coming, returned %v", err)
	default:
	}

	close(release)

	for range subscribers {
		require.NoError(t, <-results, "Subscribe must carry on with the new processor")
	}

	partition.mu.Lock()
	defer partition.mu.Unlock()

	require.Equal(t, subscribers, partition.closed, "every subscriber must read from the new processor")
	require.EqualValues(t, 1, logger.warns.Load(), "the stopped state is logged once")
}

func TestSubscribe_WaitEndsWithContext(t *testing.T) {
	client, logger := waitingClient(t, &fakePartition{id: "0"}, make(chan struct{}))
	t.Cleanup(func() { _ = client.Close() })

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	type result struct {
		msg *pubsub.Message
		err error
	}

	results := make(chan result, 1)

	go func() {
		msg, err := client.Subscribe(ctx, "t")
		results <- result{msg, err}
	}()

	<-logger.warned
	cancel()

	r := <-results
	require.NoError(t, r.err)
	require.Nil(t, r.msg)
}

func TestSubscribe_ReturnsErrorWhenNoRestartWillCome(t *testing.T) {
	client, logger := waitingClient(t, &fakePartition{id: "0"}, make(chan struct{}))

	results := make(chan error, 1)

	go func() {
		_, err := client.Subscribe(t.Context(), "t")
		results <- err
	}()

	<-logger.warned

	require.NoError(t, client.Close())
	require.ErrorIs(t, <-results, errProcessorStopped, "after Close no restart comes, so Subscribe must return the error")

	_, err := client.Subscribe(t.Context(), "t")
	require.ErrorIs(t, err, errProcessorStopped)
}
