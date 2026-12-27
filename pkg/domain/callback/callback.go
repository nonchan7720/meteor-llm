// Package callback is the logging side of LiteLLM's CustomLogger: callbacks that receive a
// StandardLoggingPayload when a call succeeds or fails, and the manager that dispatches to them.
//
// A callback may also implement the lifecycle hooks of package hook (PreCallHook, ...); the proxy
// finds them on the manager with HooksOf.
package callback

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/shared/safego"
)

// LogEvent is what a logging callback receives (LiteLLM passes kwargs, response_obj, start_time,
// end_time; kwargs["standard_logging_object"] is the payload).
type LogEvent struct {
	Payload  *StandardLoggingPayload
	Request  *hook.Request
	Response any
	Err      error
	// Reply is whether Response is what a guardrail answered in place of the model.
	Reply     bool
	StartTime time.Time
	EndTime   time.Time
}

// SuccessLogger receives successful calls (async_log_success_event).
type SuccessLogger interface {
	LogSuccessEvent(ctx context.Context, ev *LogEvent) error
}

// FailureLogger receives failed calls (async_log_failure_event).
type FailureLogger interface {
	LogFailureEvent(ctx context.Context, ev *LogEvent) error
}

// Event selects which events a callback was registered for: `callbacks` gets both,
// `success_callback` only successes and `failure_callback` only failures.
type Event int

const (
	EventSuccess Event = 1 << iota
	EventFailure
	EventBoth = EventSuccess | EventFailure
)

type entry struct {
	cb     any
	events Event
}

// Manager holds the callbacks and dispatches log events to them in the background; Close waits for
// the events in flight and closes the callbacks.
type Manager struct {
	mu      sync.RWMutex
	entries []entry
	wg      sync.WaitGroup
	logger  *slog.Logger
}

// NewManager returns an empty manager. logger may be nil.
func NewManager(logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{logger: logger}
}

// Add registers a callback for the events. A callback added twice is merged.
func (m *Manager) Add(cb any, events Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.entries {
		if m.entries[i].cb == cb {
			m.entries[i].events |= events
			return
		}
	}
	m.entries = append(m.entries, entry{cb: cb, events: events})
}

// Callbacks returns the registered callbacks in order.
func (m *Manager) Callbacks() []any {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]any, len(m.entries))
	for i, e := range m.entries {
		out[i] = e.cb
	}
	return out
}

// HooksOf returns the callbacks that implement T, in registration order.
func HooksOf[T any](m *Manager) []T {
	var out []T
	for _, cb := range m.Callbacks() {
		if h, ok := cb.(T); ok {
			out = append(out, h)
		}
	}
	return out
}

// LogSuccess sends ev to every success logger, without blocking the caller.
func (m *Manager) LogSuccess(ctx context.Context, ev *LogEvent) {
	m.dispatch(ctx, ev, EventSuccess)
}

// After runs log, which sends events, once complete added to them what it takes time to tell, without blocking the
// caller. Close waits for both. When complete did not come to its end, as it panicked, what the events must not say
// is not known, and log has to leave out all of it (see Withhold).
func (m *Manager) After(ctx context.Context, complete func(context.Context), log func(completed bool)) {
	ctx = context.WithoutCancel(ctx)
	m.wg.Go(safego.Guarded(func() {
		completed := m.Try(func() { complete(ctx) })
		m.Try(func() { log(completed) })
	}))
}

// Try runs f, which reads the texts of a call, and is whether it came to its end. That it panicked goes to the
// proxy's own log, without what may quote the call.
func (m *Manager) Try(f func()) (completed bool) {
	defer func() {
		if r := recover(); r != nil {
			m.logger.Error("checking a log failed", "error", guardrail.Panicked(r))
		}
	}()
	f()
	return true
}

// LogSuccessAfter is LogSuccess, once complete added to ev what it takes time to tell.
func (m *Manager) LogSuccessAfter(ctx context.Context, ev *LogEvent, complete func(context.Context)) {
	m.After(ctx, complete, func(completed bool) {
		if !completed {
			Withhold(ev)
		}
		m.dispatch(ctx, ev, EventSuccess)
	})
}

// LogFailure sends ev to every failure logger, without blocking the caller.
func (m *Manager) LogFailure(ctx context.Context, ev *LogEvent) {
	m.dispatch(ctx, ev, EventFailure)
}

func (m *Manager) dispatch(ctx context.Context, ev *LogEvent, event Event) {
	ctx = context.WithoutCancel(ctx)
	logged := redactedEvent(ev)
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, e := range m.entries {
		if e.events&event == 0 {
			continue
		}
		var send func() error
		switch event {
		case EventSuccess:
			l, ok := e.cb.(SuccessLogger)
			if !ok {
				continue
			}
			send = func() error { return l.LogSuccessEvent(ctx, logged) }
		case EventFailure:
			l, ok := e.cb.(FailureLogger)
			if !ok {
				continue
			}
			send = func() error { return l.LogFailureEvent(ctx, logged) }
		}
		name := fmt.Sprintf("%T", e.cb)
		m.wg.Go(safego.Guarded(func() { m.run(name, send) }))
	}
}

// run runs a callback, whose failure goes to the proxy's own log.
func (m *Manager) run(name string, send func() error) {
	defer func() {
		if r := recover(); r != nil {
			m.logger.Error("callback panicked", "callback", name, "panic", r)
		}
	}()
	if err := send(); err != nil {
		m.logger.Error("callback failed", "callback", name, "error", err)
	}
}

// Close waits for the events in flight, until ctx is done, then closes every callback that
// implements hook.Closer.
func (m *Manager) Close(ctx context.Context) error {
	var errs []error
	done := make(chan struct{})
	safego.Go(func() {
		m.wg.Wait()
		close(done)
	})
	select {
	case <-done:
	case <-ctx.Done():
		errs = append(errs, fmt.Errorf("callbacks still logging: %w", ctx.Err()))
	}
	for _, c := range HooksOf[hook.Closer](m) {
		if err := c.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// redactedEvent is ev as the callbacks get it: its request's headers are redactedHeader's, so no
// callback sees the key or another credential the caller sent. When a guardrail refused the call it has
// nothing of what was written in it (see withoutBlocked), and it is without what a guardrail masked of the
// call (see withoutMasked). The id of the call is one of the proxy's own when the client's may hold either (see CallID).
func redactedEvent(ev *LogEvent) *LogEvent {
	out := *ev
	if ev.Request == nil {
		return &out
	}
	req := *ev.Request
	req.Headers = redactedHeader(ev.Request.Headers)
	out.Request = &req
	if id := CallID(ev.Request); id != req.CallID {
		out = *renamed(&out, id)
	}
	if req.Block != nil {
		out = *withoutBlocked(&out)
	}
	if len(req.Masked) > 0 {
		out = *withoutMasked(&out)
	}
	return &out
}
