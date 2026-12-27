package router_test

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

func withLimits(d llm.Deployment, tpm, rpm float64) llm.Deployment {
	d.Routing.TPM, d.Routing.RPM = &tpm, &rpm
	return d
}

// left is what is left of the limits, as "<tokens>/<limit> <requests>/<limit>", - for none.
func left(r router.Remaining) string {
	part := func(l *router.Limit) string {
		if l == nil {
			return "-"
		}
		return fmt.Sprintf("%v/%v", l.Left, l.Limit)
	}
	return part(r.Tokens) + " " + part(r.Requests)
}

func answers(context.Context, llm.Deployment, map[string]any) error { return nil }

func limitsRouter(t *testing.T, state router.State, deps ...llm.Deployment) (*router.Router, *clock) {
	t.Helper()
	c := &clock{at: time.Unix(1_765_000_000, 0)}
	r, err := router.New(deps, router.DefaultSettings(), router.WithClock(c.now, c.sleep), router.WithState(state))
	if err != nil {
		t.Fatal(err)
	}
	return r, c
}

// A group's limits are those of all its deployments, and each call counts as LiteLLM's router-wide
// usage counts it: an answer at once, a stream's request before its tokens, a failure as a request.
func TestRemaining(t *testing.T) {
	t.Parallel()
	first, second := withLimits(dep("tiers", "one"), 1000, 50), withLimits(dep("tiers", "two"), 100, 5)
	first.Routing.Order, second.Routing.Order = new(1), new(2)
	requestsOnly := dep("requests", "r")
	requestsOnly.Routing.RPM = new(2.0)
	shares := dep("shares", "s")
	shares.Routing.SharedTPM = new(500.0)
	r, c := limitsRouter(t, router.NewMemoryState(), withLimits(dep("g", "a"), 1000, 50), first, second, requestsOnly, shares, dep("free", "f"))
	ctx := t.Context()
	call := func(group string) router.Result {
		t.Helper()
		res, err := r.Run(ctx, router.Call{Group: group, NumRetries: new(0)}, answers)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	expect := func(name string, got router.Remaining, want string) {
		t.Helper()
		if left(got) != want {
			t.Errorf("%s: %s left, want %s", name, left(got), want)
		}
	}
	answered := router.Outcome{Answered: true, Counted: 15}
	res := call("g")
	res.Done(answered)
	expect("an answer", res.Remaining(ctx, "g"), "985/1000 49/50")

	var opened router.Remaining
	res, err := r.Run(ctx, router.Call{Group: "g"}, func(ctx context.Context, _ llm.Deployment, _ map[string]any) error {
		at, _ := router.AttemptingOf(ctx)
		at.Result.Opened()
		opened = at.Result.Remaining(ctx, "g")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	expect("a stream that opened", opened, "985/1000 48/50")
	res.Done(answered)
	expect("a stream that ended", res.Remaining(ctx, "g"), "970/1000 48/50")

	_, _ = r.Run(ctx, router.Call{Group: "g", NumRetries: new(0)}, func(context.Context, llm.Deployment, map[string]any) error { return fail(400) })
	expect("after a failure", res.Remaining(ctx, "g"), "970/1000 47/50")
	aside := r.CountAside(ctx, withLimits(dep("g", "a"), 1000, 50), true, 15, nil)
	expect("a cached stream", aside.Remaining(ctx, "g"), "970/1000 46/50")
	aside.End(ctx)
	expect("a cached stream that ended", aside.Remaining(ctx, "g"), "955/1000 46/50")

	res = call("tiers")
	res.Done(answered)
	expect("order tiers", res.Remaining(ctx, "tiers"), "1085/1100 54/55")
	for _, want := range []string{"- 1/2", "- 0/2", "- -1/2"} {
		res = call("requests")
		res.Done(answered)
		expect("past a limit", res.Remaining(ctx, "requests"), want)
	}
	res = call("shares")
	res.Done(answered)
	expect("a limit of the model's", res.Remaining(ctx, "shares"), "485/500 -")
	res = call("free")
	res.Done(answered)
	expect("no limits", res.Remaining(ctx, "free"), "- -")
	expect("another group", res.Remaining(ctx, "g"), "955/1000 46/50")

	c.at = c.at.Add(time.Minute)
	expect("the next minute", res.Remaining(ctx, "g"), "1000/1000 50/50")
}

// With a shared state what is left is what every instance has left: the call's own count brings the
// shared total back, and the counts of the deployments this instance has none of are read.
func TestRemainingShared(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		first, second := withLimits(dep("g", "a"), 1000, 50), withLimits(dep("g", "b"), 1000, 50)
		first.Routing.Order, second.Routing.Order = new(1), new(2)
		r, c := limitsRouter(t, router.NewSharedState(s), first, second)
		other, _ := limitsRouter(t, router.NewSharedState(s), first)
		ctx := t.Context()
		call := func(r *router.Router) string {
			t.Helper()
			res, err := r.Run(ctx, router.Call{Group: "g"}, answers)
			if err != nil {
				t.Fatal(err)
			}
			res.Done(router.Outcome{Answered: true, Counted: 15})
			return left(res.Remaining(ctx, "g"))
		}
		expect := func(name, got, want string) {
			t.Helper()
			if got != want {
				t.Errorf("%s: %s left, want %s", name, got, want)
			}
		}
		expect("the first call", call(r), "1985/2000 99/100")
		expect("another instance", call(other), "970/1000 48/50")
		expect("after another instance's", call(r), "1955/2000 97/100")

		minute := c.at.UTC().Format("15-04")
		s.mu.Lock()
		s.values["global_router:b:openai/b:tpm:"+minute], s.values["global_router:b:openai/b:rpm:"+minute] = "100", "10"
		s.mu.Unlock()
		expect("a deployment read a moment ago", call(r), "1940/2000 96/100")
		c.at = c.at.Add(10 * time.Second)
		expect("a deployment read again", call(r), "1825/2000 85/100")

		s.mu.Lock()
		s.down = true
		s.mu.Unlock()
		expect("a store that is down", call(r), "1810/2000 84/100")
	})
}
