// Package callback is the logging side of LiteLLM's CustomLogger: callbacks that receive a
// StandardLoggingPayload when a call succeeds or fails, and the manager that dispatches to them.
//
// A callback may also implement the lifecycle hooks of package hook (PreCallHook, ...); the proxy
// finds them on the manager with HooksOf.
package callback

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/hook"
)

// LogEvent is what a logging callback receives (LiteLLM passes kwargs, response_obj, start_time,
// end_time; kwargs["standard_logging_object"] is the payload).
type LogEvent struct {
	Payload   *StandardLoggingPayload
	Request   *hook.Request
	Response  any
	Err       error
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

// LogFailure sends ev to every failure logger, without blocking the caller.
func (m *Manager) LogFailure(ctx context.Context, ev *LogEvent) {
	m.dispatch(ctx, ev, EventFailure)
}

func (m *Manager) dispatch(ctx context.Context, ev *LogEvent, event Event) {
	ctx = context.WithoutCancel(ctx)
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
			send = func() error { return l.LogSuccessEvent(ctx, ev) }
		case EventFailure:
			l, ok := e.cb.(FailureLogger)
			if !ok {
				continue
			}
			send = func() error { return l.LogFailureEvent(ctx, ev) }
		}
		name := fmt.Sprintf("%T", e.cb)
		m.wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					m.logger.Error("callback panicked", "callback", name, "panic", r)
				}
			}()
			if err := send(); err != nil {
				m.logger.Error("callback failed", "callback", name, "error", err)
			}
		})
	}
}

// Close waits for the events in flight, then closes every callback that implements hook.Closer.
func (m *Manager) Close(ctx context.Context) error {
	m.wg.Wait()
	var errs []error
	for _, c := range HooksOf[hook.Closer](m) {
		if err := c.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Settings are the init params of a callback (`callback_settings.<name>` in the config).
type Settings map[string]any

// Decode decodes the settings into out (a struct with json tags).
func (s Settings) Decode(out any) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// Factory builds the callback registered under a name.
type Factory func(settings Settings) (any, error)

// Registry maps callback names ("generic_api", "otel", ...) to their factories
// (LiteLLM's CustomLoggerRegistry).
type Registry struct {
	mu        sync.RWMutex
	factories map[string]Factory
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{factories: map[string]Factory{}}
}

// Register adds a factory under one or more names.
func (r *Registry) Register(f Factory, names ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range names {
		r.factories[n] = f
	}
}

// Names lists the registered names.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.factories))
	for n := range r.factories {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// New builds the callback registered under name.
func (r *Registry) New(name string, settings Settings) (any, error) {
	r.mu.RLock()
	f, ok := r.factories[name]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unsupported callback %q (supported: %v)", name, r.Names())
	}
	return f(settings)
}
