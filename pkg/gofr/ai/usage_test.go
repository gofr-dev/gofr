package ai

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingObserver collects every usage event, with the context it was called with.
type recordingObserver struct {
	events []UsageEvent
	ctxs   []context.Context
}

func (r *recordingObserver) ObserveUsage(ctx context.Context, e *UsageEvent) {
	r.events = append(r.events, *e)
	r.ctxs = append(r.ctxs, ctx)
}

func observedDeps() (Deps, *recordingObserver, *fakeLogger) {
	deps, _, l, _ := testDeps()
	o := &recordingObserver{}
	deps.Observer = o

	return deps, o, l
}

// logEntry returns the Log record among a logger call's args.
func logEntry(t *testing.T, args []any) Log {
	t.Helper()

	for _, a := range args {
		if entry, ok := a.(Log); ok {
			return entry
		}
	}

	require.Fail(t, "no ai.Log entry among the logged args")

	return Log{}
}

func TestUsageObserver_Success(t *testing.T) {
	deps, o, _ := observedDeps()
	info := &CallInfo{Deps: deps, Provider: "groq", Model: "llama", Op: opChat}
	usage := Usage{PromptTokens: 10, CompletionTokens: 4, TotalTokens: 14, CachedTokens: 2, ReasoningTokens: 1}

	resp, err := Instrument(t.Context(), info, func(context.Context) (*Response, error) {
		time.Sleep(time.Millisecond)
		return &Response{Content: "secret completion", Usage: usage}, nil
	})

	require.NoError(t, err)
	require.NotNil(t, resp)
	require.Len(t, o.events, 1, "one event per call")

	e := o.events[0]
	assert.NotEmpty(t, e.CallID)
	assert.Equal(t, "groq", e.Provider)
	assert.Equal(t, "llama", e.Model)
	assert.Equal(t, opChat, e.Op)
	assert.Equal(t, statusSuccess, e.Status)
	assert.Equal(t, usage, e.Usage)
	require.NoError(t, e.Err)
	assert.GreaterOrEqual(t, e.Duration, time.Millisecond, "duration spans the provider call")
	assert.NotContains(t, fmt.Sprintf("%+v", e), "secret completion", "the event never carries content")
}

func TestUsageObserver_ErrorWithUsage(t *testing.T) {
	deps, o, _ := observedDeps()
	info := &CallInfo{Deps: deps, Provider: "p", Model: "m", Op: opChat}

	_, err := Instrument(t.Context(), info, func(context.Context) (*Response, error) {
		return &Response{Usage: Usage{PromptTokens: 7}}, errCall
	})

	require.ErrorIs(t, err, errCall)
	require.Len(t, o.events, 1)
	assert.Equal(t, statusError, o.events[0].Status)
	require.ErrorIs(t, o.events[0].Err, errCall)
	assert.Equal(t, 7, o.events[0].Usage.PromptTokens, "billed-but-failed usage reaches the observer")
}

func TestUsageObserver_ErrorWithoutUsage(t *testing.T) {
	deps, o, _ := observedDeps()
	info := &CallInfo{Deps: deps, Provider: "p", Model: "m", Op: opGenerate}

	_, err := Instrument(t.Context(), info, func(context.Context) (*Response, error) { return nil, errCall })

	require.ErrorIs(t, err, errCall)
	require.Len(t, o.events, 1)
	assert.Equal(t, statusError, o.events[0].Status)
	assert.Equal(t, Usage{}, o.events[0].Usage)
}

func TestUsageObserver_StreamExhaustedThenClosedObservedOnce(t *testing.T) {
	deps, o, _ := observedDeps()
	fs := &fakeStreamer{items: []any{"a", "b"}, usage: Usage{PromptTokens: 3, CompletionTokens: 5}}
	l := NewLLM(streamModel{&fakeModel{stream: fs}}, deps)

	s, err := l.Stream(t.Context(), nil)
	require.NoError(t, err)

	for {
		if _, ok := s.Next(); !ok {
			break
		}
	}

	require.Len(t, o.events, 1, "observed when the stream is read to the end")
	require.NoError(t, s.Close())
	require.Len(t, o.events, 1, "Close after exhaustion does not observe again")

	assert.Equal(t, opStream, o.events[0].Op)
	assert.Equal(t, statusSuccess, o.events[0].Status)
	assert.Equal(t, 5, o.events[0].Usage.CompletionTokens)
}

func TestUsageObserver_StreamClosedEarlyObservedOnce(t *testing.T) {
	deps, o, _ := observedDeps()
	fs := &fakeStreamer{items: []any{"a", "b", "c"}, usage: Usage{PromptTokens: 3}}
	l := NewLLM(streamModel{&fakeModel{stream: fs}}, deps)

	s, err := l.Stream(t.Context(), nil)
	require.NoError(t, err)

	_, _ = s.Next()

	require.Empty(t, o.events, "not observed while the stream is still being read")

	require.NoError(t, s.Close())
	require.NoError(t, s.Close())

	require.Len(t, o.events, 1)
	assert.Equal(t, 3, o.events[0].Usage.PromptTokens)
}

func TestUsageObserver_StreamNotSupported(t *testing.T) {
	deps, o, _ := observedDeps()
	l := NewLLM(&fakeModel{}, deps)

	_, err := l.Stream(t.Context(), nil)

	require.ErrorIs(t, err, ErrStreamNotSupported)
	require.Len(t, o.events, 1)
	assert.Equal(t, statusError, o.events[0].Status)
	require.ErrorIs(t, o.events[0].Err, ErrStreamNotSupported)
	assert.Equal(t, Usage{}, o.events[0].Usage)
}

func TestUsageObserver_Embed(t *testing.T) {
	deps, o, _ := observedDeps()
	em := &embedModel{fakeModel: &fakeModel{}, embResp: &EmbeddingResponse{Usage: Usage{PromptTokens: 9}}}
	l := NewLLM(em, deps)

	_, err := l.Embed(t.Context(), []string{"x"})

	require.NoError(t, err)
	require.Len(t, o.events, 1)
	assert.Equal(t, opEmbed, o.events[0].Op)
	assert.Equal(t, statusSuccess, o.events[0].Status)
	assert.Equal(t, 9, o.events[0].Usage.PromptTokens)
}

func TestUsageObserver_EmbedNotSupported(t *testing.T) {
	deps, o, _ := observedDeps()
	l := NewLLM(&fakeModel{}, deps)

	_, err := l.Embed(t.Context(), []string{"x"})

	require.ErrorIs(t, err, ErrEmbedNotSupported)
	require.Len(t, o.events, 1)
	assert.Equal(t, statusError, o.events[0].Status)
	require.ErrorIs(t, o.events[0].Err, ErrEmbedNotSupported)
}

func TestUsageObserver_NilObserverUnchanged(t *testing.T) {
	deps, m, _, _ := testDeps()
	info := &CallInfo{Deps: deps, Provider: "p", Model: "m", Op: opChat}

	resp, err := Instrument(t.Context(), info, func(context.Context) (*Response, error) {
		return &Response{Content: "ok"}, nil
	})

	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Content)
	assert.Len(t, m.counters, 1)
}

func TestUsageObserver_PanicRecoveredAndLogged(t *testing.T) {
	deps, _, l, _ := testDeps()
	deps.Observer = UsageObserverFunc(func(context.Context, *UsageEvent) { panic("observer bug") })
	info := &CallInfo{Deps: deps, Provider: "p", Model: "m", Op: opChat}

	var (
		resp *Response
		err  error
	)

	require.NotPanics(t, func() {
		resp, err = Instrument(t.Context(), info, func(context.Context) (*Response, error) {
			return &Response{Content: "ok"}, nil
		})
	})

	require.NoError(t, err, "a panicking observer does not change the call's result")
	require.NotNil(t, resp)
	assert.Equal(t, "ok", resp.Content)
	assert.Contains(t, fmt.Sprint(l.errs...), "observer bug", "the panic is logged")
}

func TestUsageObserver_PanicWithoutLoggerDoesNotPanic(t *testing.T) {
	info := &CallInfo{
		Deps: Deps{Observer: UsageObserverFunc(func(context.Context, *UsageEvent) { panic("boom") })},
		Op:   opChat,
	}

	assert.NotPanics(t, func() {
		_, _ = Instrument(t.Context(), info, func(context.Context) (*Response, error) { return &Response{}, nil })
	})
}

func TestUsageObserver_LabelsReachEventOnly(t *testing.T) {
	deps, m, l, sr := testDeps()
	o := &recordingObserver{}
	deps.Observer = o

	ctx := WithLabels(t.Context(), "tenant", "acme-tenant-42")
	ctx = WithLabels(ctx, "job", "job-7")

	_, err := Instrument(ctx, &CallInfo{Deps: deps, Provider: "p", Model: "m", Op: opChat},
		func(context.Context) (*Response, error) {
			return &Response{Usage: Usage{PromptTokens: 1}}, nil
		})
	require.NoError(t, err)

	require.Len(t, o.events, 1)
	assert.Equal(t, map[string]string{"tenant": "acme-tenant-42", "job": "job-7"}, o.events[0].Labels)

	for _, c := range append(m.counters, m.histograms...) {
		assert.NotContains(t, c.labels, "acme-tenant-42", "labels never reach metric labels")
	}

	for _, s := range sr.Ended() {
		for _, kv := range s.Attributes() {
			assert.NotEqual(t, "acme-tenant-42", kv.Value.String(), "labels never reach span attributes")
		}
	}

	assert.NotContains(t, fmt.Sprintf("%+v", l.debug), "acme-tenant-42", "labels never reach the log line")
}

func TestUsageObserver_EventLabelsAreACopy(t *testing.T) {
	deps, o, _ := observedDeps()
	ctx := WithLabels(t.Context(), "tenant", "a")

	call := func() {
		_, _ = Instrument(ctx, &CallInfo{Deps: deps, Op: opChat},
			func(context.Context) (*Response, error) { return &Response{}, nil })
	}

	call()

	o.events[0].Labels["tenant"] = "mutated"

	call()

	assert.Equal(t, "a", o.events[1].Labels["tenant"], "an observer mutating its event cannot change the ctx labels")
}

func TestUsageObserver_CallIDMatchesLogLine(t *testing.T) {
	deps, o, l := observedDeps()

	_, err := Instrument(t.Context(), &CallInfo{Deps: deps, Provider: "p", Model: "m", Op: opChat},
		func(context.Context) (*Response, error) { return &Response{}, nil })
	require.NoError(t, err)

	require.Len(t, o.events, 1)
	assert.Equal(t, o.events[0].CallID, logEntry(t, l.debug).CallID)
}

func TestUsageObserver_CallIDOnErrorLogLine(t *testing.T) {
	deps, o, l := observedDeps()

	_, _ = Instrument(t.Context(), &CallInfo{Deps: deps, Op: opChat},
		func(context.Context) (*Response, error) { return nil, errCall })

	require.Len(t, o.events, 1)
	assert.Equal(t, o.events[0].CallID, logEntry(t, l.errs).CallID)
}

func TestUsageObserver_CallIDUniquePerCall(t *testing.T) {
	deps, o, _ := observedDeps()

	for range 2 {
		_, _ = Instrument(t.Context(), &CallInfo{Deps: deps, Op: opChat},
			func(context.Context) (*Response, error) { return &Response{}, nil })
	}

	require.Len(t, o.events, 2)
	assert.NotEqual(t, o.events[0].CallID, o.events[1].CallID)
}

func TestUsageObserver_ProviderSetCallIDKept(t *testing.T) {
	deps, o, l := observedDeps()
	info := &CallInfo{Deps: deps, Op: opChat, CallID: "provider-call-1"}

	_, _ = Instrument(t.Context(), info, func(context.Context) (*Response, error) { return &Response{}, nil })

	rec := StartCall(t.Context(), &CallInfo{Deps: deps, Op: opStream, CallID: "provider-call-2"})
	rec.Finish(Usage{}, nil)

	require.Len(t, o.events, 2)
	assert.Equal(t, "provider-call-1", o.events[0].CallID)
	assert.Equal(t, "provider-call-2", o.events[1].CallID)
	assert.Equal(t, "provider-call-1", logEntry(t, l.debug).CallID)
}

func TestUsageObserver_StartCallFinish(t *testing.T) {
	deps, o, _ := observedDeps()
	rec := StartCall(WithLabels(t.Context(), "tenant", "t1"), &CallInfo{Deps: deps, Provider: "p", Model: "m", Op: opStream})

	time.Sleep(time.Millisecond)
	rec.Finish(Usage{CompletionTokens: 2}, nil)

	require.Len(t, o.events, 1)
	assert.NotEmpty(t, o.events[0].CallID)
	assert.Equal(t, "t1", o.events[0].Labels["tenant"])
	assert.GreaterOrEqual(t, o.events[0].Duration, time.Millisecond)
}

func TestUsageObserverFunc(t *testing.T) {
	var got UsageEvent

	var o UsageObserver = UsageObserverFunc(func(_ context.Context, e *UsageEvent) { got = *e })
	o.ObserveUsage(t.Context(), &UsageEvent{CallID: "x"})

	assert.Equal(t, "x", got.CallID)
}

func TestWithLabels_DoesNotMutateParent(t *testing.T) {
	parent := WithLabels(t.Context(), "tenant", "a")
	child := WithLabels(parent, "tenant", "b")
	sibling := WithLabels(parent, "job", "j")

	assert.Equal(t, map[string]string{"tenant": "a"}, LabelsFromContext(parent))
	assert.Equal(t, map[string]string{"tenant": "b"}, LabelsFromContext(child), "a later value wins")
	assert.Equal(t, map[string]string{"tenant": "a", "job": "j"}, LabelsFromContext(sibling))
}

func TestLabelsFromContext_ReturnsCopy(t *testing.T) {
	ctx := WithLabels(t.Context(), "tenant", "a")

	LabelsFromContext(ctx)["tenant"] = "mutated"

	assert.Equal(t, "a", LabelsFromContext(ctx)["tenant"])
}

func TestLabelsFromContext_NoneIsNil(t *testing.T) {
	assert.Nil(t, LabelsFromContext(t.Context()))
}
