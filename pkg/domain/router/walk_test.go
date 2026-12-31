package router_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

// A fallback target walks its own fallbacks, and every target the walk tried is skipped after.
func TestFallbackChainsNest(t *testing.T) {
	t.Parallel()
	s := router.DefaultSettings()
	s.Fallbacks = list(t, `[{"a": ["b"]}, {"b": ["c", "a"]}]`)
	r, _ := newRouter(t, []llm.Deployment{dep("a", "a"), dep("b", "b"), dep("c", "c")}, s)
	sc := &script{errs: []error{fail(500), fail(500)}}
	res, err := r.Run(context.Background(), router.Call{Group: "a", NumRetries: new(0)}, sc.attempt)
	if err != nil || !slices.Equal(sc.got, []string{"a", "b", "c"}) {
		t.Fatalf("%v %v, want a, then b, then b's fallback c", sc.got, err)
	}
	// each level reports its own hop: a's walk went one deep
	if res.Group != "c" || res.Fallbacks != 1 {
		t.Errorf("%+v", res)
	}
}

// A level that answered with a stream ends the walk with that stream's failure: its own retries and
// fallbacks are tried, the levels above go on no further. A refusal goes on as ever.
func TestAnsweredStreamEndsTheWalk(t *testing.T) {
	t.Parallel()
	stream := router.AnsweredStream(router.BeforeOutput(fail(500)))
	for _, tt := range []struct {
		name      string
		fallbacks string
		retries   int
		errs      []error
		want      []string
	}{
		{"a fallback's stream", `[{"a": ["b", "c"]}, {"b": ["a"]}]`, 0, []error{fail(500), stream}, []string{"a", "b"}},
		{"its retry refused", `[{"a": ["b", "c"]}, {"b": ["a"]}]`, 1, []error{fail(500), fail(500), stream, fail(500)}, []string{"a", "a", "b", "b"}},
		{"its retry a stream", `[{"a": ["b", "c"]}, {"b": ["a"]}]`, 1, []error{fail(500), fail(500), fail(500), stream}, []string{"a", "a", "b", "b"}},
		{"its own fallback", `[{"a": ["b", "c"]}, {"b": ["d"]}, {"d": ["a"]}]`, 0, []error{fail(500), stream, fail(500)}, []string{"a", "b", "d"}},
		// a group without fallbacks of its own goes on along those of the group asked for
		{"the call's fallbacks", `[{"a": ["b", "c"]}]`, 0, []error{fail(500), stream}, []string{"a", "b", "c"}},
		{"the first level's", `[{"a": ["b", "c"]}]`, 0, []error{stream, fail(500)}, []string{"a", "b", "c"}},
		{"refused", `[{"a": ["b", "c"]}]`, 0, []error{fail(500), fail(500)}, []string{"a", "b", "c"}},
		{"before the answer", `[{"a": ["b", "c"]}]`, 0, []error{fail(500), router.BeforeOutput(fail(500))}, []string{"a", "b", "c"}},
	} {
		s := router.DefaultSettings()
		s.DisableCooldowns = true
		s.Fallbacks = list(t, tt.fallbacks)
		r, _ := newRouter(t, []llm.Deployment{dep("a", "a"), dep("b", "b"), dep("c", "c"), dep("d", "d")}, s)
		sc := &script{errs: tt.errs}
		_, err := r.Run(context.Background(), router.Call{Group: "a", NumRetries: new(tt.retries)}, sc.attempt)
		if !slices.Equal(sc.got, tt.want) || (err == nil) != (len(tt.errs) < len(tt.want)) {
			t.Errorf("%s: %v, %v; want the attempts %v", tt.name, sc.got, err, tt.want)
		}
	}
}

// The request's num_retries of 0 returns the failure at once, without the last wait.
func TestNoRetriesNoWait(t *testing.T) {
	t.Parallel()
	r, c := newRouter(t, []llm.Deployment{dep("g", "a")}, router.DefaultSettings())
	err429 := &hook.ServiceError{StatusCode: 429, Header: http.Header{"Retry-After": {"30"}}}
	sc := &script{errs: []error{err429}}
	if _, err := r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0)}, sc.attempt); err == nil {
		t.Fatal("no error")
	}
	if len(c.slept) != 0 {
		t.Errorf("slept %v, want none", c.slept)
	}
}

// The retry budget is the first failure's, whatever the later ones are.
func TestBudgetOfTheFirstFailure(t *testing.T) {
	t.Parallel()
	s := router.DefaultSettings()
	s.DisableCooldowns = true
	s.RetryPolicy = router.RetryPolicy{"RateLimitErrorRetries": 3, "InternalServerErrorRetries": 0}
	r, _ := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, s)
	sc := &script{errs: []error{fail(429), fail(500), fail(500), fail(500)}}
	if _, err := r.Run(context.Background(), router.Call{Group: "g"}, sc.attempt); err == nil || len(sc.got) != 4 {
		t.Errorf("%v %v, want 1 call and 3 retries", sc.got, err)
	}
}

// A retry policy's lookup: the group's replaces the router's; a 404 reads NotFoundErrorRetries, then
// DefaultRetries; a class reads the field of its most specific class the policy sets.
func TestRetryPolicyLookup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		router router.RetryPolicy
		group  router.RetryPolicy
		err    error
		calls  int
	}{
		{"the group's policy replaces the router's", router.RetryPolicy{"RateLimitErrorRetries": 5},
			router.RetryPolicy{"InternalServerErrorRetries": 1}, fail(429), 3},
		{"a 404 falls to DefaultRetries", router.RetryPolicy{"DefaultRetries": 1}, nil, fail(404), 2},
		{"a 404 reads NotFoundErrorRetries first", router.RetryPolicy{"DefaultRetries": 1, "NotFoundErrorRetries": 3}, nil, fail(404), 4},
		{"a content policy violation is a bad request", router.RetryPolicy{"BadRequestErrorRetries": 1}, nil,
			failClass(400, "ContentPolicyViolationError"), 2},
		{"a bad gateway is not an internal server error", router.RetryPolicy{"InternalServerErrorRetries": 0, "DefaultRetries": 1}, nil,
			failClass(502, "BadGatewayError"), 2},
	} {
		s := router.DefaultSettings()
		s.DisableCooldowns = true
		s.RetryPolicy = tc.router
		if tc.group != nil {
			s.GroupRetryPolicy = map[string]router.RetryPolicy{"g": tc.group}
		}
		r, _ := newRouter(t, []llm.Deployment{dep("g", "a")}, s)
		sc := &script{errs: []error{tc.err, tc.err, tc.err, tc.err, tc.err, tc.err}}
		_, _ = r.Run(context.Background(), router.Call{Group: "g"}, sc.attempt)
		if len(sc.got) != tc.calls {
			t.Errorf("%s: %d calls, want %d", tc.name, len(sc.got), tc.calls)
		}
	}
}

// Along a group's order tiers, the call answers with the last failure, its fallbacks' included.
func TestOrderTiersAnswerTheLastFailure(t *testing.T) {
	t.Parallel()
	s := router.DefaultSettings()
	s.Fallbacks = list(t, `[{"g": ["x"]}]`)
	primary, secondary := dep("g", "primary"), dep("g", "secondary")
	primary.Routing.Order, secondary.Routing.Order = new(1), new(2)
	r, _ := newRouter(t, []llm.Deployment{primary, secondary, dep("x", "x")}, s)
	last := fail(429)
	sc := &script{errs: []error{fail(500), fail(503), last}}
	_, err := r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0)}, sc.attempt)
	if !errors.Is(err, last) || !slices.Equal(sc.got, []string{"primary", "secondary", "x"}) {
		t.Errorf("%v %v, want the fallback's 429", sc.got, err)
	}
}

// A request's keyed list is looked up by group; a target's parameters carry over to the later ones.
func TestRequestFallbackLists(t *testing.T) {
	t.Parallel()
	r, _ := newRouter(t, []llm.Deployment{dep("g", "a"), dep("x", "x"), dep("y", "y")}, router.DefaultSettings())
	sc := &script{errs: []error{fail(500)}}
	call := router.Call{Group: "g", NumRetries: new(0), Fallbacks: new(list(t, `[{"other": ["x"]}, {"g": ["y"]}]`))}
	if _, err := r.Run(context.Background(), call, sc.attempt); err != nil || !slices.Equal(sc.got, []string{"a", "y"}) {
		t.Errorf("%v %v, want g's own chain", sc.got, err)
	}
	var params []map[string]any
	attempt := func(_ context.Context, d llm.Deployment, p map[string]any) error {
		params = append(params, p)
		if d.ID == "y" {
			return nil
		}
		return fail(500)
	}
	call.Fallbacks = new(list(t, `[{"model": "x", "temperature": 0}, {"model": "y", "top_p": 1}]`))
	if _, err := r.Run(context.Background(), call, attempt); err != nil || len(params) != 3 {
		t.Fatalf("%v %v", params, err)
	}
	if params[2]["temperature"] != float64(0) || params[2]["top_p"] != float64(1) {
		t.Errorf("params of the last target %v, want both targets'", params[2])
	}
}

// disable_fallbacks keeps the call within its group.
func TestDisableFallbacks(t *testing.T) {
	t.Parallel()
	s := router.DefaultSettings()
	s.Fallbacks = list(t, `["x"]`)
	r, _ := newRouter(t, []llm.Deployment{dep("g", "a"), dep("x", "x")}, s)
	sc := &script{errs: []error{fail(500)}}
	if _, err := r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0), DisableFallbacks: true}, sc.attempt); err == nil || len(sc.got) != 1 {
		t.Errorf("%v %v", sc.got, err)
	}
}

func TestFallbackOnUnsupportedParams(t *testing.T) {
	t.Parallel()
	s := router.DefaultSettings()
	s.Fallbacks = list(t, `["x"]`)
	s.FallbackOnUnsupportedParams = false
	r, _ := newRouter(t, []llm.Deployment{dep("g", "a"), dep("x", "x")}, s)
	sc := &script{errs: []error{fail(400)}}
	if _, err := r.Run(context.Background(), router.Call{Group: "g"}, sc.attempt); err == nil || len(sc.got) != 1 {
		t.Errorf("%v %v, want the provider's bad request as is", sc.got, err)
	}
	// a context window error still falls back
	sc = &script{errs: []error{failClass(400, "ContextWindowExceededError")}}
	if _, err := r.Run(context.Background(), router.Call{Group: "g"}, sc.attempt); err != nil || len(sc.got) != 2 {
		t.Errorf("%v %v, want the fallback", sc.got, err)
	}
}

func TestAllowedFails(t *testing.T) {
	t.Parallel()
	cooled := func(r *router.Router) bool { return cooling(r, "a") }
	// a group's only deployment without fallbacks never cools down by its own allowed_fails
	a := dep("g", "a")
	a.Routing.AllowedFails = new(0)
	r, _ := newRouter(t, []llm.Deployment{a}, router.DefaultSettings())
	s := &script{errs: []error{fail(500)}}
	_, _ = r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0)}, s.attempt)
	if cooled(r) {
		t.Error("a lone deployment cooled down by its allowed_fails")
	}
	// failures of any class count together towards the deployment's allowed_fails
	a.Routing.AllowedFails = new(1)
	r, _ = newRouter(t, []llm.Deployment{a, dep("g", "b")}, router.DefaultSettings())
	for _, err := range []error{fail(500), fail(503)} {
		s := &script{errs: []error{err}}
		_, _ = r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0), Pinned: "a"}, s.attempt)
	}
	if !cooled(r) {
		t.Error("a 500 and a 503 did not pass allowed_fails 1")
	}
	// the router's allowed_fails_policy counts the failure's class
	set := router.DefaultSettings()
	set.AllowedFailsPolicy = map[string]int{"RateLimitErrorAllowedFails": 1}
	r, _ = newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, set)
	for range 2 {
		s := &script{errs: []error{fail(429)}}
		_, _ = r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0), Pinned: "a"}, s.attempt)
	}
	if !cooled(r) {
		t.Error("two 429s did not pass RateLimitErrorAllowedFails 1")
	}
}

// A provider's retry-after under a second still cools the deployment down for that long.
func TestFractionalRetryAfter(t *testing.T) {
	t.Parallel()
	r, c := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, router.DefaultSettings())
	err429 := &hook.ServiceError{StatusCode: 429, Header: http.Header{"Retry-After": {"0.5"}}}
	s := &script{errs: []error{err429}}
	_, _ = r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0), Pinned: "a"}, s.attempt)
	if !cooling(r, "a") {
		t.Error("a 429 with retry-after 0.5 did not cool the deployment down")
	}
	c.at = c.at.Add(time.Second)
	if cooling(r, "a") {
		t.Error("still cooling down after a second")
	}
}

// The request's cooldown_time replaces the router's, but not the deployment's model_info.
func TestRequestCooldownTime(t *testing.T) {
	t.Parallel()
	r, c := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, router.DefaultSettings())
	s := &script{errs: []error{fail(429)}}
	_, _ = r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0), Pinned: "a", CooldownTime: new(60 * time.Second)}, s.attempt)
	c.at = c.at.Add(30 * time.Second)
	if !cooling(r, "a") {
		t.Error("the request's cooldown_time of 60s ended within 30s")
	}
}

// A call is kept on the deployment of a previous response only while that one is healthy: cooling
// down, the call is routed to another deployment of the group, as LiteLLM's affinity check pins
// among the healthy deployments alone.
func TestPinnedDeploymentCoolingDown(t *testing.T) {
	t.Parallel()
	settings := router.DefaultSettings()
	settings.ResponsesAffinity = true
	r, _ := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, settings)
	s := &script{errs: []error{fail(429)}}
	_, _ = r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0), Pinned: "b"}, s.attempt)
	s = &script{}
	if _, err := r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0), Pinned: "b"}, s.attempt); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.got, []string{"a"}) {
		t.Errorf("called %v, want the healthy a", s.got)
	}
}

// cooling is whether the deployment id of group g, the one random 0 picks first, is cooling down.
func cooling(r *router.Router, id string) bool {
	s := &script{}
	_, err := r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0)}, s.attempt)
	return err != nil || s.got[0] != id
}

// A call is kept on the deployment of a previous response only with responses_api_deployment_check,
// the router's or its group's (model_group_affinity_config, which replaces the router's).
func TestPinnedDeploymentNeedsTheCheck(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		router bool
		group  map[string]bool
		want   string
	}{
		{"no check", false, nil, "a"},
		{"router", true, nil, "b"},
		{"group", false, map[string]bool{"g": true}, "b"},
		{"group off", true, map[string]bool{"g": false}, "a"},
		{"another group", false, map[string]bool{"h": true}, "a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			settings := router.DefaultSettings()
			settings.ResponsesAffinity, settings.GroupResponsesAffinity = tt.router, tt.group
			r, _ := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, settings)
			s := &script{}
			if _, err := r.Run(context.Background(), router.Call{Group: "g", Pinned: "b"}, s.attempt); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(s.got, []string{tt.want}) || r.PinsResponses("g") != (tt.want == "b") {
				t.Errorf("called %v, want %s", s.got, tt.want)
			}
		})
	}
}

// A request num_retries that is no count: a call answered at once never reads it; a failure ends
// with the error reading it raises, unless a retry policy sets the count, and the fallbacks still
// serve the call.
func TestRetryCountError(t *testing.T) {
	t.Parallel()
	const raised = "'>' not supported between instances of 'str' and 'int'"
	call := router.Call{Group: "g", RetryCountError: raised}
	r, _ := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, router.DefaultSettings())
	sc := &script{}
	if _, err := r.Run(context.Background(), call, sc.attempt); err != nil {
		t.Fatalf("answered: %v", err)
	}
	sc = &script{errs: []error{fail(500)}}
	_, err := r.Run(context.Background(), call, sc.attempt)
	if pe, ok := errors.AsType[*hook.ProxyError](err); !ok || pe.Message != raised || pe.StatusCode != 500 ||
		pe.Type != "internal_server_error" || len(sc.got) != 1 {
		t.Errorf("%v %v, want one try and the error reading the count raised", sc.got, err)
	}
	// a stream that failed before its output is retried as if no num_retries was given
	sc = &script{errs: []error{router.BeforeOutput(fail(500))}}
	res, err := r.Run(context.Background(), call, sc.attempt)
	if err != nil || len(sc.got) != 2 || res.Retries != 1 || res.MaxRetries != router.DefaultSettings().NumRetries {
		t.Errorf("%v %v %d/%d, want the stream retried with the router's retries", sc.got, err, res.Retries, res.MaxRetries)
	}
	// a failure no retry serves answers as it is
	bad := fail(400)
	sc = &script{errs: []error{bad}}
	if _, err := r.Run(context.Background(), call, sc.attempt); !errors.Is(err, bad) {
		t.Errorf("%v, want the 400", err)
	}
	s := router.DefaultSettings()
	s.DisableCooldowns = true
	s.RetryPolicy = router.RetryPolicy{"InternalServerErrorRetries": 1}
	r, _ = newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, s)
	sc = &script{errs: []error{fail(500)}}
	if _, err := r.Run(context.Background(), call, sc.attempt); err != nil || len(sc.got) != 2 {
		t.Errorf("%v %v, want the policy's retry", sc.got, err)
	}
	s = router.DefaultSettings()
	s.DisableCooldowns = true
	r, _ = newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, s)
	// the count is read once: a retry of a stream that failed before its output does not read it when it
	// fails before its stream starts
	sc = &script{errs: []error{router.BeforeOutput(fail(500)), fail(500)}}
	res, err = r.Run(context.Background(), call, sc.attempt)
	if err != nil || len(sc.got) != 3 || res.Retries != 2 {
		t.Errorf("%v %v %d, want the router's second retry", sc.got, err, res.Retries)
	}
	last := fail(500)
	sc = &script{errs: []error{router.BeforeOutput(fail(500)), fail(500), last}}
	if _, err := r.Run(context.Background(), call, sc.attempt); !errors.Is(err, last) || len(sc.got) != 3 {
		t.Errorf("%v %v, want the last failure once the router's retries are spent", sc.got, err)
	}
	s = router.DefaultSettings()
	s.Fallbacks = list(t, `[{"g": ["backup"]}]`)
	r, _ = newRouter(t, []llm.Deployment{dep("g", "a"), dep("backup", "backup")}, s)
	sc = &script{errs: []error{fail(500)}}
	res, err = r.Run(context.Background(), call, sc.attempt)
	if err != nil || !slices.Equal(sc.got, []string{"a", "backup"}) || res.Group != "backup" {
		t.Errorf("%v %v, want the fallback to serve it", sc.got, err)
	}
}
