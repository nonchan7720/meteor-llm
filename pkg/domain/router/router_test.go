package router_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

// clock is a fake time: sleeping moves it on, and is recorded.
type clock struct {
	at     time.Time
	slept  []time.Duration
	random float64
}

func (c *clock) now() time.Time { return c.at }

func (c *clock) sleep(_ context.Context, d time.Duration) error {
	c.slept = append(c.slept, d)
	c.at = c.at.Add(d)
	return nil
}

func newRouter(t *testing.T, deps []llm.Deployment, s router.Settings) (*router.Router, *clock) {
	t.Helper()
	c := &clock{at: time.Unix(1_765_000_000, 0)}
	r, err := router.New(deps, s, router.WithClock(c.now, c.sleep), router.WithRandom(func() float64 { return c.random }))
	if err != nil {
		t.Fatal(err)
	}
	return r, c
}

// list is a fallback list written as JSON.
func list(t *testing.T, s string) router.FallbackList {
	t.Helper()
	var v []any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	l, err := router.ParseFallbacks(v)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func dep(group, id string) llm.Deployment {
	return llm.Deployment{ModelName: group, ID: id, Provider: llm.ProviderOpenAI, UpstreamModel: id}
}

func fail(status int) error {
	return &hook.ServiceError{Service: "openai", StatusCode: status, Message: http.StatusText(status)}
}

func failClass(status int, class string) error {
	return &hook.ServiceError{Service: "openai", StatusCode: status, Class: class, Message: class}
}

// script answers the attempts with errs in order (nil for success) and records which deployments
// they went to.
type script struct {
	errs []error
	got  []string
}

func (s *script) attempt(_ context.Context, d llm.Deployment, _ map[string]any) error {
	s.got = append(s.got, d.ID)
	if len(s.errs) == 0 {
		return nil
	}
	err := s.errs[0]
	s.errs = s.errs[1:]
	return err
}

func TestPickWeights(t *testing.T) {
	t.Parallel()
	light, heavy := dep("g", "light"), dep("g", "heavy")
	light.Routing.Weight, heavy.Routing.Weight = 0, 3
	r, c := newRouter(t, []llm.Deployment{light, heavy}, router.DefaultSettings())
	for _, x := range []float64{0, 0.5, 0.99} {
		c.random = x
		s := &script{}
		if _, err := r.Run(context.Background(), router.Call{Group: "g"}, s.attempt); err != nil || s.got[0] != "heavy" {
			t.Fatalf("random %v: %v %v, want heavy (weight 0 is never picked)", x, s.got, err)
		}
	}
	// rpm weighs when no weight is set: 1:3
	a, b := dep("h", "a"), dep("h", "b")
	a.Routing.RPM, b.Routing.RPM = new(10.0), new(30.0)
	r, c = newRouter(t, []llm.Deployment{a, b}, router.DefaultSettings())
	for x, want := range map[float64]string{0.2: "a", 0.3: "b"} {
		c.random = x
		s := &script{}
		_, _ = r.Run(context.Background(), router.Call{Group: "h"}, s.attempt)
		if s.got[0] != want {
			t.Errorf("rpm 10:30, random %v: %s, want %s", x, s.got[0], want)
		}
	}
}

func TestPickOrder(t *testing.T) {
	t.Parallel()
	first, second, none := dep("g", "first"), dep("g", "second"), dep("g", "none")
	first.Routing.Order, second.Routing.Order = new(1), new(2)
	r, _ := newRouter(t, []llm.Deployment{none, second, first}, router.DefaultSettings())
	s := &script{}
	if _, err := r.Run(context.Background(), router.Call{Group: "g"}, s.attempt); err != nil || !slices.Equal(s.got, []string{"first"}) {
		t.Fatalf("%v %v, want the lowest order", s.got, err)
	}
	// the next order serves as a fallback once the first fails
	s = &script{errs: []error{fail(500)}}
	res, err := r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0)}, s.attempt)
	if err != nil || !slices.Equal(s.got, []string{"first", "second"}) || res.Fallbacks != 1 {
		t.Fatalf("%v %+v %v, want first then second as fallback 1", s.got, res, err)
	}
}

// A group with another healthy deployment retries at once; the pick is random again (LiteLLM skips
// the failed deployment only for a failure no retry clears).
func TestRetryAtOnceInAGroup(t *testing.T) {
	t.Parallel()
	r, c := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, router.DefaultSettings())
	s := &script{errs: []error{fail(500)}}
	res, err := r.Run(context.Background(), router.Call{Group: "g"}, s.attempt)
	if err != nil || len(s.got) != 2 {
		t.Fatalf("%v %v, want one retry", s.got, err)
	}
	if res.Retries != 1 || res.MaxRetries != 2 || res.Fallbacks != 0 {
		t.Errorf("%+v, want 1 retry of 2", res)
	}
	if !slices.Equal(c.slept, []time.Duration{0}) {
		t.Errorf("slept %v, want no wait", c.slept)
	}
	// a 401 is retried on the other deployment
	r, _ = newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, router.DefaultSettings())
	s = &script{errs: []error{fail(401)}}
	if _, err := r.Run(context.Background(), router.Call{Group: "g"}, s.attempt); err != nil || !slices.Equal(s.got, []string{"a", "b"}) {
		t.Errorf("%v %v, want the other deployment after a 401", s.got, err)
	}
}

func TestRetriesThenFallback(t *testing.T) {
	t.Parallel()
	s := router.DefaultSettings()
	s.Fallbacks = list(t, `[{"solo": ["backup"]}]`)
	r, c := newRouter(t, []llm.Deployment{dep("solo", "solo"), dep("backup", "backup")}, s)
	sc := &script{errs: []error{fail(500), fail(500), fail(500)}}
	res, err := r.Run(context.Background(), router.Call{Group: "solo"}, sc.attempt)
	if err != nil || !slices.Equal(sc.got, []string{"solo", "solo", "solo", "backup"}) {
		t.Fatalf("%v %v, want 3 tries of solo then backup", sc.got, err)
	}
	if res.Group != "backup" || res.Fallbacks != 1 || res.Retries != 0 {
		t.Errorf("%+v, want served by backup after 1 fallback", res)
	}
	// exponential backoff on the one deployment, and once more before giving up
	if want := []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second}; !slices.Equal(c.slept, want) {
		t.Errorf("slept %v, want %v", c.slept, want)
	}
}

func TestNotRetried(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"bad request", fail(400)},
		{"not found", fail(404)},
		{"auth on a lone deployment", fail(401)},
		{"guardrail", router.Final(fail(500))},
		{"guardrail raised", &hook.GuardrailRaisedError{Message: "no", StatusCode: 400}},
	} {
		r, _ := newRouter(t, []llm.Deployment{dep("g", "a")}, router.DefaultSettings())
		s := &script{errs: []error{tc.err}}
		if _, err := r.Run(context.Background(), router.Call{Group: "g"}, s.attempt); err == nil || len(s.got) != 1 {
			t.Errorf("%s: %v %v, want one try", tc.name, s.got, err)
		}
	}
}

func TestProviderRetryAfter(t *testing.T) {
	t.Parallel()
	r, c := newRouter(t, []llm.Deployment{dep("g", "a")}, router.DefaultSettings())
	err429 := &hook.ServiceError{StatusCode: 429, Header: http.Header{"Retry-After": {"3"}}}
	s := &script{errs: []error{err429}}
	if _, err := r.Run(context.Background(), router.Call{Group: "g"}, s.attempt); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.slept, []time.Duration{3 * time.Second}) {
		t.Errorf("slept %v, want the provider's 3s", c.slept)
	}
}

func TestContextWindowFallback(t *testing.T) {
	t.Parallel()
	s := router.DefaultSettings()
	s.ContextWindowFallbacks = list(t, `[{"g": ["big"]}]`)
	s.Fallbacks = list(t, `[{"g": ["other"]}]`)
	r, _ := newRouter(t, []llm.Deployment{dep("g", "a"), dep("big", "big"), dep("other", "other")}, s)
	sc := &script{errs: []error{failClass(400, "ContextWindowExceededError")}}
	res, err := r.Run(context.Background(), router.Call{Group: "g"}, sc.attempt)
	if err != nil || !slices.Equal(sc.got, []string{"a", "big"}) || res.Group != "big" {
		t.Fatalf("%v %+v %v, want the context-window fallback at once", sc.got, res, err)
	}
}

func TestClientFallbacksAndFirstFailure(t *testing.T) {
	t.Parallel()
	r, _ := newRouter(t, []llm.Deployment{dep("g", "a"), dep("x", "x"), dep("y", "y")}, router.DefaultSettings())
	first := fail(500)
	sc := &script{errs: []error{first, fail(503), fail(502)}}
	call := router.Call{Group: "g", NumRetries: new(0), Fallbacks: new(list(t, `["x", "y"]`))}
	res, err := r.Run(context.Background(), call, sc.attempt)
	if !errors.Is(err, first) || !slices.Equal(sc.got, []string{"a", "x", "y"}) {
		t.Fatalf("%v %v, want every hop tried and the group's own failure", sc.got, err)
	}
	_ = res
	// max_fallbacks bounds how deep the fallbacks go: every target of the first level is tried
	sc = &script{errs: []error{fail(500), fail(500), fail(500)}}
	call.MaxFallbacks = new(1)
	if _, err := r.Run(context.Background(), call, sc.attempt); err == nil || !slices.Equal(sc.got, []string{"a", "x", "y"}) {
		t.Errorf("%v %v, want both targets of the first level", sc.got, err)
	}
	sc = &script{errs: []error{fail(500)}}
	call.MaxFallbacks = new(0)
	if _, err := r.Run(context.Background(), call, sc.attempt); err == nil || len(sc.got) != 1 {
		t.Errorf("%v %v, want no fallback", sc.got, err)
	}
}

func TestCooldown(t *testing.T) {
	t.Parallel()
	r, c := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, router.DefaultSettings())
	err429 := &hook.ServiceError{StatusCode: 429, Header: http.Header{"Retry-After": {"30"}}}
	s := &script{errs: []error{err429, err429}}
	if _, err := r.Run(context.Background(), router.Call{Group: "g"}, s.attempt); err == nil || len(s.got) != 2 {
		t.Fatalf("%v %v, want both tried, then the failure (both cooling down)", s.got, err)
	}
	// what the client is told is how long the cooldown was set for, not what is left of it
	c.at = c.at.Add(10 * time.Second)
	s = &script{}
	_, err := r.Run(context.Background(), router.Call{Group: "g"}, s.attempt)
	nd, ok := errors.AsType[*router.NoDeploymentsError](err)
	if !ok || nd.StatusCode != 429 || nd.Type != "all_deployments_in_cooldown" || nd.RetryAfter != 30 || len(s.got) != 0 {
		t.Fatalf("%v %#v, want a 429 all_deployments_in_cooldown, retry after 30s", s.got, err)
	}
	// it is over after the cooldown
	c.at = c.at.Add(31 * time.Second)
	if _, err := r.Run(context.Background(), router.Call{Group: "g"}, s.attempt); err != nil {
		t.Fatalf("after the cooldown: %v", err)
	}
}

func TestCooldownRule(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		group []llm.Deployment
		err   error
		calls int
		cools bool
	}{
		{"a 500 of a group of two once", []llm.Deployment{dep("g", "a"), dep("g", "b")}, fail(500), 1, false},
		{"most of five calls fail", []llm.Deployment{dep("g", "a"), dep("g", "b")}, fail(500), 5, true},
		{"a lone deployment's 429", []llm.Deployment{dep("g", "a")}, fail(429), 1, false},
		{"a lone deployment's 401", []llm.Deployment{dep("g", "a")}, fail(401), 1, true},
		{"a 400 never", []llm.Deployment{dep("g", "a"), dep("g", "b")}, fail(400), 10, false},
		{"no answer never", []llm.Deployment{dep("g", "a"), dep("g", "b")}, failClass(500, "APIConnectionError"), 10, false},
		{"a lone deployment's 404", []llm.Deployment{dep("g", "a")}, fail(404), 1, true},
		{"a refusal before the call never", []llm.Deployment{dep("g", "a")}, router.Unsent(fail(404)), 1, false},
		{"refusals do not count to the ratio", []llm.Deployment{dep("g", "a"), dep("g", "b")}, router.Unsent(fail(500)), 10, false},
	} {
		r, _ := newRouter(t, tc.group, router.DefaultSettings())
		for range tc.calls {
			s := &script{errs: []error{tc.err}}
			_, _ = r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0), Pinned: "a"}, s.attempt)
		}
		// random 0 picks a, the first, unless it is cooling down
		s := &script{}
		_, err := r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0)}, s.attempt)
		if cooled := err != nil || s.got[0] != "a"; cooled != tc.cools {
			t.Errorf("%s: cooled down %v, want %v", tc.name, cooled, tc.cools)
		}
	}
}

// TestCooldownRatioWindow: the calls the ratio rule counts are those of a minute from the first success,
// and from the first failure, whenever the minute of the clock ends.
func TestCooldownRatioWindow(t *testing.T) {
	t.Parallel()
	const ok, failed = false, true
	type call struct {
		after  time.Duration // since the call before
		failed bool
	}
	for _, tc := range []struct {
		name  string
		calls []call
		cools bool
	}{
		{"across the clock's minute", []call{{0, failed}, {0, ok}, {10 * time.Second, failed}, {0, ok}, {10 * time.Second, failed}}, true},
		{"the first failures are over", []call{{0, failed}, {0, failed}, {50 * time.Second, ok}, {0, ok}, {11 * time.Second, failed}}, false},
		{"the first successes are over", []call{{0, ok}, {0, ok}, {0, ok}, {0, ok}, {50 * time.Second, failed}, {0, failed}, {0, failed}, {0, failed}, {11 * time.Second, failed}}, true},
	} {
		r, c := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, router.DefaultSettings())
		c.at = time.Unix(1_765_000_000/60*60+55, 0) // five seconds before the clock's minute ends
		for _, call := range tc.calls {
			c.at = c.at.Add(call.after)
			s := &script{}
			if call.failed {
				s.errs = []error{fail(500)}
			}
			_, _ = r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0), Pinned: "a"}, s.attempt)
		}
		s := &script{}
		_, err := r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0)}, s.attempt)
		if cooled := err != nil || s.got[0] != "a"; cooled != tc.cools {
			t.Errorf("%s: cooled down %v, want %v", tc.name, cooled, tc.cools)
		}
	}
}

func TestUnknownStrategy(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"bogus", "cost-based-routing"} {
		set := router.DefaultSettings()
		set.Strategy = s
		if _, err := router.New(nil, set); err == nil {
			t.Errorf("%s: no error", s)
		}
	}
}
