package ai

import (
	"context"
	"fmt"
	"maps"
	"time"
)

// UsageObserver receives the token usage of every LLM call, so an app can attribute spend per tenant
// or job, enforce a budget, or keep a durable usage record without scraping metrics or logs.
//
// ObserveUsage is called exactly once per call (Generate, Chat, Stream, Embed), after the call's
// metrics, span attributes and log line are recorded: for failed calls too, and for a stream when it
// is read to the end or closed. It runs synchronously on the goroutine that made the call, before the
// call returns, so it must be fast: buffer the event and do slow work elsewhere. A panic in it is
// recovered and logged and never changes the call's result. ctx is the call's context, carrying the
// labels set with WithLabels and the call's span. Each call gets a new event, so the observer may
// keep or modify it.
type UsageObserver interface {
	ObserveUsage(ctx context.Context, e *UsageEvent)
}

// UsageObserverFunc adapts a function to a UsageObserver.
type UsageObserverFunc func(ctx context.Context, e *UsageEvent)

// ObserveUsage calls f.
func (f UsageObserverFunc) ObserveUsage(ctx context.Context, e *UsageEvent) { f(ctx, e) }

// UsageEvent describes one finished LLM call. It never carries prompt or completion text.
type UsageEvent struct {
	// CallID uniquely identifies the call; the call's log line carries the same value as callId.
	CallID string
	// Provider and Model are the same labels the LLM metrics carry.
	Provider string
	Model    string
	// Op is the operation: generate, chat, stream or embed.
	Op string
	// Status is success or error.
	Status string
	// Usage is the token usage the provider reported, zero when it reported none (including on error).
	Usage Usage
	// Err is the call's error, or nil on success.
	Err error
	// Duration is the time from the start of the call to its end.
	Duration time.Duration
	// Labels are the labels attached to the call's context with WithLabels, or nil. The map is the
	// observer's own copy.
	Labels map[string]string
}

type labelsKey struct{}

// WithLabels returns a copy of ctx carrying the label key=value, for attributing the usage of the LLM
// calls made with it (for example, a tenant or job ID set by a middleware). A later value for the
// same key wins. The parent context's labels are never changed.
//
// Labels reach only the UsageEvent passed to a UsageObserver, never metric labels, span attributes
// or log lines, so high-cardinality values are safe.
func WithLabels(ctx context.Context, key, value string) context.Context {
	parent, _ := ctx.Value(labelsKey{}).(map[string]string)

	labels := make(map[string]string, len(parent)+1)
	maps.Copy(labels, parent)
	labels[key] = value

	return context.WithValue(ctx, labelsKey{}, labels)
}

// LabelsFromContext returns a copy of the labels attached to ctx with WithLabels, or nil if none.
func LabelsFromContext(ctx context.Context) map[string]string {
	labels, _ := ctx.Value(labelsKey{}).(map[string]string)
	if labels == nil {
		return nil
	}

	return maps.Clone(labels)
}

// notifyObserver hands the finished call to the observer, if one is set. A panic in the observer is
// recovered and logged so it cannot change the call's result or crash the caller.
func notifyObserver(ctx context.Context, info *CallInfo, u Usage, err error, status string) {
	o := info.Deps.Observer
	if o == nil {
		return
	}

	defer func() {
		if r := recover(); r != nil && info.Deps.Logger != nil {
			info.Deps.Logger.Error(fmt.Sprintf("LLM usage observer panicked for call %s: %v", info.CallID, r))
		}
	}()

	o.ObserveUsage(ctx, &UsageEvent{
		CallID:   info.CallID,
		Provider: info.Provider,
		Model:    info.Model,
		Op:       info.Op,
		Status:   status,
		Usage:    u,
		Err:      err,
		Duration: time.Since(info.start),
		Labels:   LabelsFromContext(ctx),
	})
}
