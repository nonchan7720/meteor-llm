package router_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

func strategy(name string) router.Settings {
	s := router.DefaultSettings()
	s.Strategy = name
	return s
}

// answer serves a call that takes took on the clock and reports o.
func answer(t *testing.T, r *router.Router, c *clock, call router.Call, took time.Duration, o router.Outcome) string {
	t.Helper()
	res := served(t, r, call)
	c.at = c.at.Add(took)
	o.Answered = true
	res.Done(o)
	return res.Deployment.ID
}

// Latency-based routing tries each deployment it has not measured before the measured ones, then
// keeps to the fastest: by seconds per output token.
func TestLatencyKeepsToTheFastest(t *testing.T) {
	t.Parallel()
	r, c := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, strategy(router.LatencyBased))
	call := router.Call{Group: "g"}
	got := []string{
		answer(t, r, c, call, 4*time.Second, router.Outcome{OutputTokens: 4}), // a: 1 s a token
		answer(t, r, c, call, 2*time.Second, router.Outcome{OutputTokens: 1}), // b: 2 s a token
	}
	c.random = 0.99
	for range 2 {
		got = append(got, answer(t, r, c, call, time.Second, router.Outcome{OutputTokens: 1}))
	}
	if want := []string{"a", "b", "a", "a"}; !equal(got, want) {
		t.Errorf("picked %v, want %v", got, want)
	}
}

// The buffer widens the band picked from at random: within lowest*(1+buffer).
func TestLatencyBuffer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		buffer float64
		want   string
	}{{0, "a"}, {0.5, "b"}, {-0.5, "b"}} { // a negative buffer leaves the band empty: any deployment
		s := strategy(router.LatencyBased)
		s.StrategyArgs.LowestLatencyBuffer = tc.buffer
		r, c := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, s)
		call := router.Call{Group: "g"}
		answer(t, r, c, call, time.Second, router.Outcome{})
		answer(t, r, c, call, 1400*time.Millisecond, router.Outcome{})
		c.random = 0.99
		if got := answer(t, r, c, call, 0, router.Outcome{}); got != tc.want {
			t.Errorf("buffer %v: picked %s, want %s", tc.buffer, got, tc.want)
		}
	}
}

// A streamed call ranks deployments by their time to first token; one with none yet by its latency.
func TestLatencyStreamByTimeToFirstToken(t *testing.T) {
	t.Parallel()
	r, c := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, strategy(router.LatencyBased))
	stream := router.Call{Group: "g", Stream: true}
	// a answers its first token late, b early; a is faster over the whole response
	start := c.at
	answer(t, r, c, stream, 2*time.Second, router.Outcome{FirstByte: start.Add(1900 * time.Millisecond), OutputTokens: 100})
	start = c.at
	answer(t, r, c, stream, 5*time.Second, router.Outcome{FirstByte: start.Add(100 * time.Millisecond), OutputTokens: 100})
	if got := answer(t, r, c, stream, 0, router.Outcome{}); got != "b" {
		t.Errorf("stream picked %s, want b (first token sooner)", got)
	}
	if got := answer(t, r, c, router.Call{Group: "g"}, 0, router.Outcome{}); got != "a" {
		t.Errorf("non-stream picked %s, want a (less time a token)", got)
	}
}

// A timeout sets the deployment back as if it took 1000 seconds.
func TestLatencyTimeout(t *testing.T) {
	t.Parallel()
	s := strategy(router.LatencyBased)
	s.DisableCooldowns = true
	r, c := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, s)
	call := router.Call{Group: "g"}
	answer(t, r, c, call, time.Second, router.Outcome{})
	answer(t, r, c, call, 2*time.Second, router.Outcome{})
	sc := &script{errs: []error{failClass(408, "Timeout")}}
	if _, err := r.Run(context.Background(), call, sc.attempt); err != nil || !equal(sc.got, []string{"a", "b"}) {
		t.Fatalf("%v, went to %v", err, sc.got)
	}
	if got := answer(t, r, c, call, 0, router.Outcome{}); got != "b" {
		t.Errorf("after a's timeout picked %s, want b", got)
	}
}

// Latency-based routing skips a deployment whose tpm (with the request's estimate) or rpm the
// minute's answered calls leave no room for; with none left the call is refused for the router's
// cooldown time. 0 is no limit.
func TestLatencyLimits(t *testing.T) {
	t.Parallel()
	a, b := dep("g", "a"), dep("g", "b")
	a.Routing.TPM, b.Routing.RPM = new(100.0), new(1.0)
	r, c := newRouter(t, []llm.Deployment{a, b}, strategy(router.LatencyBased))
	call := router.Call{Group: "g", NumRetries: new(0), InputTokens: func() int { return 50 }}
	answer(t, r, c, call, time.Second, router.Outcome{TotalTokens: 60}) // a: 60 + 50 > 100 from now
	answer(t, r, c, call, time.Second, router.Outcome{})                // b: its 1 call this minute
	_, err := r.Run(context.Background(), call, (&script{}).attempt)
	nd, ok := errors.AsType[*router.NoDeploymentsError](err)
	if !ok || nd.StatusCode != 429 || nd.Type != "rate_limit_error" || nd.RetryAfter != 5 {
		t.Fatalf("%v, want a 429 rate_limit_error for 5 seconds", err)
	}
	c.at = c.at.Add(time.Minute)
	if got := answer(t, r, c, call, 0, router.Outcome{}); got != "a" {
		t.Errorf("next minute picked %s, want a", got)
	}
	zero := dep("h", "z")
	zero.Routing.TPM, zero.Routing.RPM = new(0.0), new(0.0)
	r, c = newRouter(t, []llm.Deployment{zero}, strategy(router.LatencyBased))
	if got := answer(t, r, c, router.Call{Group: "h", InputTokens: func() int { return 50 }}, 0, router.Outcome{}); got != "z" {
		t.Errorf("tpm and rpm 0 picked %s", got)
	}
}

// The samples of a group are forgotten ttl after the first.
func TestLatencyTTL(t *testing.T) {
	t.Parallel()
	s := strategy(router.LatencyBased)
	s.StrategyArgs.TTL = 10 * time.Second
	r, c := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, s)
	call := router.Call{Group: "g"}
	answer(t, r, c, call, 3*time.Second, router.Outcome{})
	answer(t, r, c, call, time.Second, router.Outcome{})
	if got := answer(t, r, c, call, 0, router.Outcome{}); got != "b" {
		t.Fatalf("picked %s, want b", got)
	}
	c.at = c.at.Add(10 * time.Second)
	if got := answer(t, r, c, call, 0, router.Outcome{}); got != "a" {
		t.Errorf("after the ttl picked %s, want a (unmeasured again)", got)
	}
}

// Usage-based routing picks at random among the deployments with the fewest tokens this minute.
func TestUsagePicksTheFewestTokens(t *testing.T) {
	t.Parallel()
	r, c := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b"), dep("g", "c")}, strategy(router.UsageBasedV2))
	call := router.Call{Group: "g"}
	got := []string{answer(t, r, c, call, 0, router.Outcome{TotalTokens: 100})}
	c.random = 0.99
	got = append(got, answer(t, r, c, call, 0, router.Outcome{TotalTokens: 50}))
	got = append(got, answer(t, r, c, call, 0, router.Outcome{TotalTokens: 10}))
	got = append(got, answer(t, r, c, call, 0, router.Outcome{}))
	if want := []string{"a", "c", "b", "b"}; !equal(got, want) {
		t.Errorf("picked %v, want %v", got, want)
	}
	c.at = c.at.Add(time.Minute)
	if got := answer(t, r, c, call, 0, router.Outcome{}); got != "c" {
		t.Errorf("next minute picked %s, want c (all at 0)", got)
	}
}

// A deployment one call short of its rpm (as LiteLLM filters it), or with no room for the request's tokens, is not picked; with none left
// the call is refused with a 429 that asks for a minute, retried as a provider's would be and not
// cooled down.
func TestUsageNoRoom(t *testing.T) {
	t.Parallel()
	a, b := dep("g", "a"), dep("g", "b")
	a.Routing.RPM, b.Routing.RPM = new(3.0), new(3.0)
	s := strategy(router.UsageBasedV2)
	s.CooldownTime = time.Hour
	r, c := newRouter(t, []llm.Deployment{a, b}, s)
	call := router.Call{Group: "g"}
	for range 4 {
		answer(t, r, c, call, 0, router.Outcome{})
	}
	sc := &script{}
	_, err := r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(0)}, sc.attempt)
	le, ok := errors.AsType[*router.LimitError](err)
	if !ok || le.StatusCode != 429 || le.Type != "throttling_error" || le.RetryAfterHeader() != "60" || len(sc.got) != 0 {
		t.Fatalf("%v (sent to %v), want a 429 throttling_error asking for 60 seconds", err, sc.got)
	}
	// the next minute has room for 2 calls on each: neither deployment was cooled down for the hour
	c.at = c.at.Add(time.Minute)
	served := map[string]int{}
	for range 4 {
		served[answer(t, r, c, router.Call{Group: "g", NumRetries: new(0)}, 0, router.Outcome{})]++
	}
	if served["a"] != 2 || served["b"] != 2 {
		t.Errorf("the next minute served %v, want 2 calls on each", served)
	}
}

// With one deployment, a retry waits the minute out.
func TestUsageNoRoomRetry(t *testing.T) {
	t.Parallel()
	a := dep("g", "a")
	a.Routing.RPM = new(1.0)
	r, c := newRouter(t, []llm.Deployment{a}, strategy(router.UsageBasedV2))
	answer(t, r, c, router.Call{Group: "g"}, 0, router.Outcome{})
	res, err := r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(1)}, (&script{}).attempt)
	if err != nil || res.Retries != 1 || len(c.slept) != 1 || c.slept[0] < time.Minute {
		t.Errorf("%v: retries %d, slept %v, want one retry after a minute", err, res.Retries, c.slept)
	}
}

// A request alone over the tpm of every deployment of its group, the cooling ones included, is not
// retried: it goes to the fallbacks.
func TestUsageRequestOverEveryTPM(t *testing.T) {
	t.Parallel()
	a, big := dep("g", "a"), dep("h", "big")
	a.Routing.TPM, big.Routing.TPM = new(10.0), new(1000.0)
	s := strategy(router.UsageBasedV2)
	s.Fallbacks = list(t, `[{"g": ["h"]}]`)
	r, c := newRouter(t, []llm.Deployment{a, big}, s)
	sc := &script{}
	res, err := r.Run(context.Background(), router.Call{Group: "g", NumRetries: new(3), InputTokens: func() int { return 20 }}, sc.attempt)
	if err != nil || res.Deployment.ID != "big" || len(c.slept) != 0 || res.Fallbacks != 1 {
		t.Fatalf("%v: served by %q, slept %v", err, res.Deployment.ID, c.slept)
	}
	s.Fallbacks = router.FallbackList{}
	r, _ = newRouter(t, []llm.Deployment{a}, s)
	_, err = r.Run(context.Background(), router.Call{Group: "g", InputTokens: func() int { return 20 }}, sc.attempt)
	le, ok := errors.AsType[*router.LimitError](err)
	if !ok || le.StatusCode != 429 || le.RetryAfterHeader() != "" {
		t.Errorf("%v, want a 429 that asks for no wait", err)
	}
}

// Usage-based routing counts the tokens of calls answered under any strategy, so a request that
// names it picks by them.
func TestUsageOverride(t *testing.T) {
	t.Parallel()
	r, c := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, router.DefaultSettings())
	answer(t, r, c, router.Call{Group: "g"}, 0, router.Outcome{TotalTokens: 100})
	if got := answer(t, r, c, router.Call{Group: "g", Strategy: router.UsageBasedV2}, 0, router.Outcome{}); got != "b" {
		t.Errorf("picked %s, want b", got)
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A call given up before its response ended teaches latency-based routing nothing.
func TestLatencyGivenUpTeachesNothing(t *testing.T) {
	t.Parallel()
	r, c := newRouter(t, []llm.Deployment{dep("g", "a"), dep("g", "b")}, strategy(router.LatencyBased))
	res := served(t, r, router.Call{Group: "g"})
	c.at = c.at.Add(5 * time.Second)
	res.Done(router.Outcome{})
	if got := answer(t, r, c, router.Call{Group: "g"}, 0, router.Outcome{}); got != "a" {
		t.Errorf("picked %s, want a (still unmeasured)", got)
	}
}

// The input estimate is made outside the router's locks: an estimate that itself routes a call
// does not deadlock.
func TestEstimateOutsideTheLock(t *testing.T) {
	t.Parallel()
	for _, name := range []string{router.LatencyBased, router.UsageBasedV2} {
		r, _ := newRouter(t, []llm.Deployment{dep("g", "a"), dep("h", "b")}, strategy(name))
		done := make(chan error, 1)
		go func() {
			call := router.Call{Group: "g", InputTokens: func() int {
				res, err := r.Run(context.Background(), router.Call{Group: "h"}, (&script{}).attempt)
				if err == nil {
					res.Done(router.Outcome{})
				}
				return 1
			}}
			res, err := r.Run(context.Background(), call, (&script{}).attempt)
			if err == nil {
				res.Done(router.Outcome{})
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the estimate waited for the router's lock", name)
		}
	}
}

// An answer out of the response cache counts for usage-based routing on the deployment it is logged as,
// if any, and teaches latency-based routing only where its API's log lets it.
func TestHit(t *testing.T) {
	t.Parallel()
	a, b := dep("g", "a"), dep("g", "b")
	for _, tc := range []struct {
		name     string
		strategy string
		hit      *router.Hit
		tokens   int
		want     string
	}{
		{"usage, no hit", router.UsageBasedV2, nil, 100, "b"},
		{"usage, on no deployment", router.UsageBasedV2, &router.Hit{}, 100, "a"},
		{"usage, on its own", router.UsageBasedV2, &router.Hit{TokensOf: &a}, 100, "b"},
		{"usage, on another", router.UsageBasedV2, &router.Hit{TokensOf: &b}, 100, "a"},
		{"latency, no hit", router.LatencyBased, nil, 1, "b"},
		{"latency, learned", router.LatencyBased, &router.Hit{Latency: true}, 1, "b"},
		{"latency, not learned", router.LatencyBased, &router.Hit{}, 1, "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, c := newRouter(t, []llm.Deployment{a, b}, strategy(tc.strategy))
			call := router.Call{Group: "g"}
			// a takes the first call, slowly; a deployment nothing is known of comes first
			got := answer(t, r, c, call, 4*time.Second, router.Outcome{OutputTokens: 1, TotalTokens: tc.tokens, Hit: tc.hit})
			if got != "a" {
				t.Fatalf("picked %s first, want a", got)
			}
			if got := answer(t, r, c, call, time.Second, router.Outcome{}); got != tc.want {
				t.Errorf("picked %s, want %s", got, tc.want)
			}
		})
	}
}

// A pick that finds no deployment is told as it fails, before the fallback serves the call; a full
// deployment's is not.
func TestRefusedPick(t *testing.T) {
	t.Parallel()
	none, one := 0.0, 1
	limited, full := dep("limited", "limited"), dep("full", "full")
	limited.Routing.TPM, full.Routing.MaxParallelRequests = &none, &one
	r, _ := newRouter(t, []llm.Deployment{limited, full, dep("g", "a")}, strategy(router.UsageBasedV2))
	fallbacks, err := router.ParseFallbacks([]any{"g"})
	if err != nil {
		t.Fatal(err)
	}
	zero := 0
	for group, want := range map[string]int{"limited": 1, "full": 0} {
		refused := 0
		call := router.Call{Group: group, Fallbacks: &fallbacks, NumRetries: &zero, InputTokens: func() int { return 1 }, Refused: func(_ context.Context, err error) {
			refused++
			if !router.Refused(err) {
				t.Errorf("%s refused with %v", group, err)
			}
		}}
		if group == "full" {
			busy, err := r.Run(context.Background(), router.Call{Group: "full"}, (&script{}).attempt)
			if err != nil {
				t.Fatal(err)
			}
			defer busy.Done(router.Outcome{})
		}
		res, err := r.Run(context.Background(), call, (&script{}).attempt)
		if err != nil || res.Deployment.ID != "a" {
			t.Fatalf("%s served by %s, %v", group, res.Deployment.ID, err)
		}
		res.Done(router.Outcome{})
		if refused != want {
			t.Errorf("%s: told of %d refused picks, want %d", group, refused, want)
		}
	}
}
