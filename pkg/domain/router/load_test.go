package router_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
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

// writes is a store that notes what is written of LiteLLM's router-wide usage, in order.
type writes struct {
	*store
	got []string
}

func (w *writes) IncrBy(ctx context.Context, key string, by float64, ttl time.Duration) (float64, error) {
	w.note(map[string]float64{key: by}, "keep ttl")
	return w.store.IncrBy(ctx, key, by, ttl)
}

func (w *writes) IncrMany(ctx context.Context, by map[string]float64, ttl time.Duration) (map[string]float64, error) {
	w.note(by, "ttl "+ttl.String())
	return w.store.IncrMany(ctx, by, ttl)
}

func (w *writes) note(by map[string]float64, ttl string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, key := range slices.Backward(slices.Sorted(maps.Keys(by))) {
		if name, ok := strings.CutPrefix(key, "global_router:"); ok {
			w.got = append(w.got, fmt.Sprintf("%s +%v %s", name, by[key], ttl))
		}
	}
}

// The usage LiteLLM's router shares of every deployment by minute: a plain answer when it arrives, a
// stream's request when it opens and its tokens when it ends, a failure as a request.
func TestRouterWideUsage(t *testing.T) {
	t.Parallel()
	counted := func(d llm.Deployment) llm.Deployment {
		d.Routing.RPM = new(100.0)
		return d
	}
	tokens := dep("tokens", "t")
	tokens.Routing.TokenLimits = true
	full, none, refused := dep("full", "x"), dep("none", "y"), dep("refused", "z")
	full.Routing.MaxParallelRequests = new(1)
	none.Routing.TPM, refused.Routing.RPM = new(0.0), new(0.0)
	deps := []llm.Deployment{counted(dep("g", "a")), counted(dep("other", "b")), dep("free", "f"), tokens, full, none, refused}
	const (
		opened   = "+0 ttl 1m0s"
		request  = "+1 ttl 1m0s"
		failed   = "+1 keep ttl"
		a, b     = "a:openai/a:", "b:openai/b:"
		minute   = ":05-46"
		aTPM     = a + "tpm" + minute + " "
		aRPM     = a + "rpm" + minute + " "
		bTPM     = b + "tpm" + minute + " "
		bRPM     = b + "rpm" + minute + " "
		aTokens  = aTPM + "+17 ttl 1m0s"
		aNothing = aRPM + opened
	)
	answered := router.Outcome{Answered: true, Counted: 17}
	cut := router.Outcome{Err: fail(500)}
	for _, tc := range []struct {
		name  string
		group string
		// attempts are the failures of the attempts in turn, nil for one that serves the call; opens
		// are the attempts whose stream opens
		attempts []error
		opens    []bool
		fallback bool
		strategy string
		chat     bool
		left     bool
		end      router.Outcome
		want     []string
	}{
		{name: "answer", group: "g", end: answered, want: []string{aTPM + "+17 ttl 1m0s", aRPM + request}},
		{name: "stream", group: "g", opens: []bool{true}, end: answered, want: []string{aTPM + opened, aRPM + request, aTokens, aNothing}},
		{name: "stream without tokens", group: "g", opens: []bool{true}, end: router.Outcome{Answered: true}, want: []string{aTPM + opened, aRPM + request}},
		{name: "stream cut", group: "g", opens: []bool{true}, end: cut, want: []string{aTPM + opened, aRPM + request, aRPM + failed}},
		{name: "stream that ended early", group: "g", opens: []bool{true}, end: router.Outcome{Answered: true, Unfinished: true}, want: []string{aTPM + opened, aRPM + request, aRPM + failed}},
		{name: "failure LiteLLM passes on", group: "g", opens: []bool{true}, end: router.Outcome{Err: fail(500), PassedOn: true, Counted: 17}, want: []string{aTPM + opened, aRPM + request, aTokens, aNothing}},
		{name: "client left", group: "g", opens: []bool{true}, left: true, end: router.Outcome{}, want: []string{aTPM + opened, aRPM + request}},
		{name: "failure", group: "g", attempts: []error{fail(500)}, want: []string{aRPM + failed}},
		{name: "refused before it was sent", group: "g", attempts: []error{router.Unsent(fail(400))}},
		{name: "stream cut after one refused before it was sent", group: "g", attempts: []error{router.Unsent(fail(400)), nil}, opens: []bool{false, true}, fallback: true, end: cut,
			want: []string{bTPM + opened, bRPM + request}},
		{name: "stream that failed, then a fallback", group: "g", attempts: []error{fail(500), nil}, opens: []bool{true, true}, fallback: true, end: answered,
			want: []string{aTPM + opened, aRPM + request, aRPM + failed, bTPM + opened, bRPM + request, bTPM + "+17 ttl 1m0s", bRPM + opened}},
		// LiteLLM logs one failure a call, and records no stream's after it
		{name: "stream cut after a failure", group: "g", attempts: []error{fail(500), nil}, opens: []bool{false, true}, fallback: true, end: cut,
			want: []string{aRPM + failed, bTPM + opened, bRPM + request}},
		{name: "stream cut after a full deployment", group: "full", attempts: []error{nil}, opens: []bool{true}, fallback: true, end: cut,
			want: []string{bTPM + opened, bRPM + request, bRPM + failed}},
		{name: "stream cut after no deployment", group: "none", strategy: router.UsageBasedV2, attempts: []error{nil}, opens: []bool{true}, fallback: true, end: cut,
			want: []string{bTPM + opened, bRPM + request}},
		{name: "stream cut after a deployment its rpm refused", group: "refused", strategy: router.UsageBasedV2, attempts: []error{nil}, opens: []bool{true}, fallback: true, end: cut,
			want: []string{bTPM + opened, bRPM + request, bRPM + failed}},
		{name: "chat stream cut after a deployment its rpm refused", group: "refused", strategy: router.UsageBasedV2, chat: true, attempts: []error{nil}, opens: []bool{true}, fallback: true, end: cut,
			want: []string{bTPM + opened, bRPM + request}},
		{name: "no limits", group: "free", end: answered},
		{name: "no limits, failure", group: "free", attempts: []error{fail(500)}, want: []string{"f:openai/f:rpm" + minute + " " + failed}},
		{name: "limits of input tokens", group: "tokens", end: answered, want: []string{"t:openai/t:tpm" + minute + " +17 ttl 1m0s", "t:openai/t:rpm" + minute + " " + request}},
	} {
		synctest.Test(t, func(t *testing.T) {
			w := &writes{store: newStore()}
			c := &clock{at: time.Unix(1_765_000_000, 0)}
			r, err := router.New(deps, router.DefaultSettings(), router.WithClock(c.now, c.sleep), router.WithState(router.NewSharedState(w)))
			if err != nil {
				t.Fatal(err)
			}
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			call := router.Call{Group: tc.group, NumRetries: new(0), Strategy: tc.strategy, Chat: tc.chat, InputTokens: func() int { return 1 }}
			if tc.fallback {
				call.Fallbacks = new(list(t, `["other"]`))
			}
			// the only slot of the group full
			_, _ = r.Run(ctx, router.Call{Group: "full"}, func(context.Context, llm.Deployment, map[string]any) error { return nil })
			n := 0
			res, err := r.Run(ctx, call, func(ctx context.Context, _ llm.Deployment, _ map[string]any) error {
				at, _ := router.AttemptingOf(ctx)
				if n < len(tc.opens) && tc.opens[n] {
					at.Result.Opened()
					at.Result.Opened() // once
				}
				n++
				if n <= len(tc.attempts) {
					return tc.attempts[n-1]
				}
				return nil
			})
			if tc.left {
				leave()
			}
			if err == nil {
				res.Done(tc.end)
			}
			synctest.Wait()
			if !slices.Equal(w.got, tc.want) {
				t.Errorf("%s: wrote %q, want %q", tc.name, w.got, tc.want)
			}
		})
	}
}
