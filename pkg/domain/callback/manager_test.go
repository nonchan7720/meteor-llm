package callback_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

type recorder struct {
	mu        sync.Mutex
	successes int
	failures  int
	closed    bool
}

func (r *recorder) LogSuccessEvent(context.Context, *callback.LogEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.successes++
	return nil
}

func (r *recorder) LogFailureEvent(context.Context, *callback.LogEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures++
	return nil
}

func (r *recorder) Close(context.Context) error {
	r.closed = true
	return nil
}

type panicker struct{}

func (panicker) LogSuccessEvent(context.Context, *callback.LogEvent) error { panic("boom") }

func TestManagerDispatchesByEvent(t *testing.T) {
	both, successOnly, failureOnly := &recorder{}, &recorder{}, &recorder{}
	m := callback.NewManager(nil)
	m.Add(both, callback.EventBoth)
	m.Add(successOnly, callback.EventSuccess)
	m.Add(failureOnly, callback.EventFailure)
	m.Add(panicker{}, callback.EventBoth)

	ctx := context.Background()
	m.LogSuccess(ctx, &callback.LogEvent{Payload: &callback.StandardLoggingPayload{}})
	m.LogFailure(ctx, &callback.LogEvent{Payload: &callback.StandardLoggingPayload{}})
	if err := m.Close(ctx); err != nil {
		t.Fatal(err)
	}

	check := func(name string, r *recorder, s, f int) {
		t.Helper()
		if r.successes != s || r.failures != f || !r.closed {
			t.Errorf("%s: successes=%d failures=%d closed=%v, want %d %d true", name, r.successes, r.failures, r.closed, s, f)
		}
	}
	check("both", both, 1, 1)
	check("success", successOnly, 1, 0)
	check("failure", failureOnly, 0, 1)
}

func TestManagerHooksOfType(t *testing.T) {
	m := callback.NewManager(nil)
	m.Add(&recorder{}, callback.EventBoth)
	m.Add(preCall{}, callback.EventBoth)
	if got := len(callback.HooksOf[hook.PreCallHook](m)); got != 1 {
		t.Fatalf("pre-call hooks = %d, want 1", got)
	}
}

type preCall struct{}

func (preCall) PreCall(context.Context, *hook.Request) error { return nil }

func TestAggregateGuardrailStatus(t *testing.T) {
	infos := []hook.GuardrailInformation{
		{GuardrailStatus: hook.GuardrailSuccess},
		{GuardrailStatus: hook.GuardrailIntervened},
	}
	if got := callback.AggregateGuardrailStatus(infos); got != hook.GuardrailIntervened {
		t.Fatalf("got %v", got)
	}
	if got := callback.AggregateGuardrailStatus(nil); got != hook.GuardrailNotRun {
		t.Fatalf("got %v", got)
	}
}

// stuck is a callback that never returns from logging until released.
type stuck struct{ release chan struct{} }

func (s stuck) LogSuccessEvent(context.Context, *callback.LogEvent) error {
	<-s.release
	return nil
}

// TestManagerCloseStopsWaitingAtTheDeadline: a callback that hangs does not hang the shutdown.
func TestManagerCloseStopsWaitingAtTheDeadline(t *testing.T) {
	s := stuck{release: make(chan struct{})}
	defer close(s.release)
	m := callback.NewManager(nil)
	m.Add(s, callback.EventSuccess)
	m.LogSuccess(context.Background(), &callback.LogEvent{Payload: &callback.StandardLoggingPayload{}})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := m.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
	if time.Since(start) > time.Second {
		t.Errorf("Close took %s", time.Since(start))
	}
}
