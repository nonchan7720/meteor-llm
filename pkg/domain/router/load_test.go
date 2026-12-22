package router_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

// served runs a call that succeeds and returns its result, still in flight until Done.
func served(t *testing.T, r *router.Router, call router.Call) router.Result {
	t.Helper()
	res, err := r.Run(context.Background(), call, (&script{}).attempt)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func leastBusy() router.Settings {
	s := router.DefaultSettings()
	s.Strategy = router.LeastBusy
	return s
}

// With no call in flight, least-busy picks the group's first deployment, whatever the dice say.
func TestLeastBusyPicksTheFirstIdle(t *testing.T) {
	t.Parallel()
	r, c := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, leastBusy())
	c.random = 0.99
	for range 3 {
		res := served(t, r, router.Call{Group: "g"})
		if res.Deployment.ID != "a" {
			t.Fatalf("picked %s, want a", res.Deployment.ID)
		}
		res.Done(router.Outcome{})
	}
}

// A deployment with calls in flight is passed over for one with fewer; a tie goes to the first.
func TestLeastBusyPassesOverTheBusy(t *testing.T) {
	t.Parallel()
	r, _ := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, leastBusy())
	var picked []string
	var first router.Result
	for i := range 3 {
		res := served(t, r, router.Call{Group: "g"})
		picked = append(picked, res.Deployment.ID)
		if i == 0 {
			first = res
		}
	}
	first.Done(router.Outcome{})
	first.Done(router.Outcome{}) // a second Done changes nothing
	picked = append(picked, served(t, r, router.Call{Group: "g"}).Deployment.ID)
	// a has 2 in flight and b 1, then a's first is done: a tie, which goes to a
	if !slices.Equal(picked, []string{"a", "b", "a", "a"}) {
		t.Errorf("picked %v, want a, b, a, a", picked)
	}
}

// A failed attempt is no longer in flight: its retry may pick the same deployment.
func TestLeastBusyFailedAttemptIsDone(t *testing.T) {
	t.Parallel()
	s := leastBusy()
	s.DisableCooldowns = true
	r, _ := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, s)
	sc := &script{errs: []error{fail(500)}}
	if _, err := r.Run(context.Background(), router.Call{Group: "g"}, sc.attempt); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sc.got, []string{"a", "a"}) {
		t.Errorf("went to %v, want a twice", sc.got)
	}
}

// A request may name the strategy, among those LiteLLM lets a request override.
func TestRequestStrategy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, strategy string
		want           string
		err            bool
	}{
		{"least-busy", router.LeastBusy, router.LeastBusy, false},
		{"simple-shuffle", router.SimpleShuffle, router.SimpleShuffle, false},
		{"not one a request may name", "lar1", "", false},
		{"unknown", "fastest", "", false},
		{"not run by this router", "cost-based-routing", "", true},
	} {
		got, err := router.RequestStrategy(tc.strategy)
		if got != tc.want || (err != nil) != tc.err {
			t.Errorf("%s: %q %v", tc.name, got, err)
		}
	}
	r, c := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, router.DefaultSettings())
	c.random = 0.99
	if res := served(t, r, router.Call{Group: "g", Strategy: router.LeastBusy}); res.Deployment.ID != "a" {
		t.Errorf("picked %s, want a", res.Deployment.ID)
	}
}

func limited(group, id string, limit int) llm.Deployment {
	d := dep(group, id)
	d.Routing.MaxParallelRequests = &limit
	return d
}

// A deployment with all its max_parallel_requests slots in use refuses the call with a 429 at once;
// the refusal does not cool it down.
func TestMaxParallelRequests(t *testing.T) {
	t.Parallel()
	r, c := newRouter(t, []llm.Deployment{limited("g", "a", 1)}, router.DefaultSettings())
	first := served(t, r, router.Call{Group: "g"})
	sc := &script{}
	_, err := r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0)}, sc.attempt)
	pe, ok := errors.AsType[*hook.ProxyError](err)
	if !ok || pe.StatusCode != 429 || pe.Type != "throttling_error" || len(sc.got) != 0 {
		t.Fatalf("%v (sent to %v), want a 429 throttling_error before any call", err, sc.got)
	}
	if len(c.slept) != 0 {
		t.Errorf("slept %v", c.slept)
	}
	first.Done(router.Outcome{})
	if res := served(t, r, router.Call{Group: "g"}); res.Deployment.ID != "a" {
		t.Errorf("picked %q after the first call was done", res.Deployment.ID)
	}
}

// A call may give its slot back while it goes on, from its attempt or once served: another then gets
// it, and the end of the first does not give it back again. Least-busy counts the first until its end.
func TestFreeSlot(t *testing.T) {
	t.Parallel()
	r, _ := newRouter(t, []llm.Deployment{limited("g", "a", 1), limited("g", "b", 1)}, leastBusy())
	first, err := r.Run(context.Background(), router.Call{Group: "g"}, func(ctx context.Context, _ llm.Deployment, _ map[string]any) error {
		at, _ := router.AttemptingOf(ctx)
		at.Result.FreeSlot()
		return nil
	})
	if err != nil || first.Deployment.ID != "a" {
		t.Fatalf("picked %q: %v", first.Deployment.ID, err)
	}
	if res := served(t, r, router.Call{Group: "g"}); res.Deployment.ID != "b" {
		t.Errorf("picked %q, want b: a's call goes on", res.Deployment.ID)
	}
	third := served(t, r, router.Call{Group: "g"})
	if third.Deployment.ID != "a" {
		t.Fatalf("picked %q, want a: its slot is free", third.Deployment.ID)
	}
	first.FreeSlot()
	first.Done(router.Outcome{})
	if _, err := r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0)}, (&script{}).attempt); err == nil {
		t.Error("a slot was given back twice")
	}
	third.FreeSlot()
	third.Done(router.Outcome{})
	if res := served(t, r, router.Call{Group: "g", NumRetries: new(0)}); res.Deployment.ID != "a" {
		t.Errorf("picked %q, want a", res.Deployment.ID)
	}
}

// A full deployment's 429 is retried as any rate limit: at once, picking again from the group.
func TestMaxParallelRequestsRetry(t *testing.T) {
	t.Parallel()
	draws := []float64{0, 0, 0.99}
	r, err := router.New([]llm.Deployment{limited("g", "a", 1), dep("g", "b")}, router.DefaultSettings(),
		router.WithRandom(func() float64 { d := draws[0]; draws = draws[1:]; return d }),
		router.WithClock(time.Now, func(_ context.Context, d time.Duration) error {
			if d > 0 {
				t.Errorf("slept %v", d)
			}
			return nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	served(t, r, router.Call{Group: "g"})
	sc := &script{}
	res, err := r.Run(context.Background(), router.Call{Group: "g"}, sc.attempt)
	if err != nil || res.Deployment.ID != "b" || res.Retries != 1 || !slices.Equal(sc.got, []string{"b"}) {
		t.Fatalf("%+v %v %v, want b on the retry", res, err, sc.got)
	}
}

// The limit of a deployment without its own is the router's default_max_parallel_requests; 0 is no
// limit, and a negative one refuses every call.
func TestMaxParallelRequestsLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		own      *int
		fallback int
		calls    int
	}{
		{"its own", new(2), 1, 2},
		{"the router's", nil, 1, 1},
		{"none", nil, 0, 5},
		{"0 is none", new(0), 1, 5},
		{"negative", new(-1), 0, 0},
	} {
		s := router.DefaultSettings()
		s.DefaultMaxParallelRequests = tc.fallback
		d := dep("g", "a")
		d.Routing.MaxParallelRequests = tc.own
		r, _ := newRouter(t, []llm.Deployment{d}, s)
		n := 0
		for range 5 {
			if _, err := r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0)}, (&script{}).attempt); err == nil {
				n++
			}
		}
		if n != tc.calls {
			t.Errorf("%s: %d calls in flight, want %d", tc.name, n, tc.calls)
		}
	}
}

// Least-busy counts a pick a full deployment refused as busy for the rest of the call, so the retry
// goes to the deployment with room; the refusal does not cool the full deployment down.
func TestLeastBusyRetriesAFullDeploymentElsewhere(t *testing.T) {
	t.Parallel()
	r, c := newRouter(t, []llm.Deployment{limited("g", "a", 1), dep("g", "b")}, leastBusy())
	first, second := served(t, r, router.Call{Group: "g"}), served(t, r, router.Call{Group: "g"})
	sc := &script{}
	res, err := r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(3)}, sc.attempt)
	if err != nil || !slices.Equal(sc.got, []string{"b"}) || res.Retries != 1 {
		t.Fatalf("%+v %v %v, want b on the first retry", res, err, sc.got)
	}
	if len(c.slept) != 1 || c.slept[0] != 0 {
		t.Errorf("slept %v, want one retry at once", c.slept)
	}
	res.Done(router.Outcome{})
	first.Done(router.Outcome{})
	second.Done(router.Outcome{})
	if res := served(t, r, router.Call{Group: "g"}); res.Deployment.ID != "a" {
		t.Errorf("picked %s once idle, want a: it is not cooling down", res.Deployment.ID)
	}
}

// An attempt that panics ends the call on its deployment all the same.
func TestPanicEndsTheCall(t *testing.T) {
	t.Parallel()
	r, _ := newRouter(t, []llm.Deployment{limited("g", "a", 1)}, router.DefaultSettings())
	func() {
		defer func() { _ = recover() }()
		_, _ = r.Run(context.Background(), router.Call{Group: "g"}, func(context.Context, llm.Deployment, map[string]any) error {
			panic("boom")
		})
	}()
	served(t, r, router.Call{Group: "g", NumRetries: new(0)})
}
