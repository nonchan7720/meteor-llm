package callback_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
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
	t.Parallel()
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

type headerRecorder struct {
	mu      sync.Mutex
	headers http.Header
}

func (r *headerRecorder) LogSuccessEvent(_ context.Context, ev *callback.LogEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.headers = ev.Request.Headers
	return nil
}

func TestManagerHidesCredentialsFromCallbacks(t *testing.T) {
	t.Parallel()
	r := &headerRecorder{}
	m := callback.NewManager(nil)
	m.Add(r, callback.EventSuccess)
	sent := http.Header{
		"Authorization":  {"Bearer sk-secret"},
		"X-Api-Key":      {"provider-key"},
		"X-Mcp-Auth":     {"mcp-token"},
		"Cookie":         {"session=1"},
		"X-Pass-Api-Key": {"passed-key"},
		"X-Auth-Token":   {"auth-token"},
		"Traceparent":    {"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"},
		"X-Custom":       {"a", "b"},
	}
	req := &hook.Request{Headers: sent.Clone()}
	m.LogSuccess(context.Background(), &callback.LogEvent{Request: req, Payload: &callback.StandardLoggingPayload{}})
	if err := m.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := http.Header{
		"Cookie":         {"***REDACTED***"},
		"X-Pass-Api-Key": {"***REDACTED***"},
		"X-Auth-Token":   {"***REDACTED***"},
		"Traceparent":    {"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"},
		"X-Custom":       {"a", "b"},
	}
	if !reflect.DeepEqual(r.headers, want) {
		t.Errorf("callback headers = %v, want %v", r.headers, want)
	}
	if !reflect.DeepEqual(req.Headers, sent) {
		t.Errorf("the caller's request changed: %v", req.Headers)
	}
}

func TestManagerHooksOfType(t *testing.T) {
	t.Parallel()
	m := callback.NewManager(nil)
	m.Add(&recorder{}, callback.EventBoth)
	m.Add(preCall{}, callback.EventBoth)
	if got := len(callback.HooksOf[hook.PreCallHook](m)); got != 1 {
		t.Fatalf("pre-call hooks = %d, want 1", got)
	}
}

type preCall struct{}

func (preCall) PreCall(context.Context, *hook.Request) error { return nil }

// stuck is a callback that never returns from logging until released.
type stuck struct{ release chan struct{} }

func (s stuck) LogSuccessEvent(context.Context, *callback.LogEvent) error {
	<-s.release
	return nil
}

// TestManagerCloseStopsWaitingAtTheDeadline: a callback that hangs does not hang the shutdown.
func TestManagerCloseStopsWaitingAtTheDeadline(t *testing.T) {
	t.Parallel()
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
