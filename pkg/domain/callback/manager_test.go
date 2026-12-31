package callback_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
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

// slow logs the error of an event once it is released.
type slow struct {
	release map[string]chan struct{}
	mu      sync.Mutex
	logged  []string
}

func (s *slow) LogFailureEvent(_ context.Context, ev *callback.LogEvent) error {
	if c := s.release[ev.Err.Error()]; c != nil {
		<-c
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logged = append(s.logged, ev.Err.Error())
	return nil
}

// A callback gets the events of a call in their order, and one that takes long holds up no other call.
func TestManagerKeepsTheOrderOfACall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := &slow{release: map[string]chan struct{}{"a1": make(chan struct{})}}
		m := callback.NewManager(nil)
		m.Add(s, callback.EventBoth)
		for _, e := range []struct{ call, err string }{{"a", "a1"}, {"a", "a2"}, {"a", "a3"}, {"b", "b1"}, {"", "none"}} {
			m.LogFailure(t.Context(), &callback.LogEvent{Request: &hook.Request{CallID: e.call}, Err: errors.New(e.err)})
		}
		synctest.Wait()
		slices.Sort(s.logged)
		if want := []string{"b1", "none"}; !slices.Equal(s.logged, want) {
			t.Errorf("logged %v beside a slow call, want %v", s.logged, want)
		}
		s.logged = nil
		close(s.release["a1"])
		if err := m.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if want := []string{"a1", "a2", "a3"}; !slices.Equal(s.logged, want) {
			t.Errorf("logged %v, want %v", s.logged, want)
		}
	})
}

// closing keeps what it had logged when it was closed.
type closing struct {
	slow
	atClose []string
}

func (c *closing) Close(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.atClose = slices.Sorted(slices.Values(c.logged))
	return nil
}

// A shutdown that ends before the events did sends those that wait for a slow one before it closes the
// callback.
func TestManagerCloseSendsWhatWaits(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		ctx   func(context.Context) (context.Context, context.CancelFunc)
		hangs []string
		want  []string
		err   error
	}{
		"out of time": {
			ctx: func(ctx context.Context) (context.Context, context.CancelFunc) {
				return context.WithTimeout(ctx, time.Minute)
			},
			hangs: []string{"a1"}, want: []string{"a2", "a3"}, err: context.DeadlineExceeded,
		},
		"out of time before it starts": {
			ctx: func(ctx context.Context) (context.Context, context.CancelFunc) {
				return context.WithTimeout(ctx, -time.Second)
			},
			hangs: []string{"a1"}, want: []string{"a2", "a3"}, err: context.DeadlineExceeded,
		},
		"canceled early": {
			ctx: func(ctx context.Context) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithTimeout(ctx, time.Minute)
				time.AfterFunc(time.Second, cancel)
				return ctx, cancel
			},
			hangs: []string{"a1"}, want: []string{"a2", "a3"}, err: context.Canceled,
		},
		"canceled without a deadline": {
			ctx: func(ctx context.Context) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(ctx)
				time.AfterFunc(time.Second, cancel)
				return ctx, cancel
			},
			hangs: []string{"a1"}, want: []string{"a2", "a3"}, err: context.Canceled,
		},
		"the next one hangs too": {
			ctx: func(ctx context.Context) (context.Context, context.CancelFunc) {
				return context.WithTimeout(ctx, -time.Second)
			},
			hangs: []string{"a1", "a2"}, want: []string{"a3"}, err: context.DeadlineExceeded,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := &closing{release: map[string]chan struct{}{}}
				for _, e := range tt.hangs {
					c.release[e] = make(chan struct{})
					defer close(c.release[e])
				}
				m := callback.NewManager(nil)
				m.Add(c, callback.EventBoth)
				for _, e := range []string{"a1", "a2", "a3"} {
					m.LogFailure(t.Context(), &callback.LogEvent{Request: &hook.Request{CallID: "a"}, Err: errors.New(e)})
				}
				synctest.Wait()
				ctx, cancel := tt.ctx(t.Context())
				defer cancel()
				start := time.Now()
				if err := m.Close(ctx); !errors.Is(err, tt.err) {
					t.Errorf("closed with %v, want %v", err, tt.err)
				}
				if !slices.Equal(c.atClose, tt.want) {
					t.Errorf("closed after it logged %v, want %v", c.atClose, tt.want)
				}
				if took := time.Since(start); took > time.Minute+time.Second {
					t.Errorf("the shutdown took %s", took)
				}
			})
		})
	}
}

type exiting struct{ slow }

func (e *exiting) LogFailureEvent(ctx context.Context, ev *callback.LogEvent) error {
	if ev.Err.Error() == "exit" {
		runtime.Goexit()
	}
	return e.slow.LogFailureEvent(ctx, ev)
}

func TestManagerGoesOnAfterAnExit(t *testing.T) {
	t.Parallel()
	e := &exiting{}
	m := callback.NewManager(nil)
	m.Add(e, callback.EventBoth)
	for _, err := range []string{"a1", "exit", "a2", "a3"} {
		m.LogFailure(t.Context(), &callback.LogEvent{Request: &hook.Request{CallID: "a"}, Err: errors.New(err)})
	}
	if err := m.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"a1", "a2", "a3"}; !slices.Equal(e.logged, want) {
		t.Errorf("logged %v, want %v", e.logged, want)
	}
}
