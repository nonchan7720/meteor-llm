package router

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// Call is a call for the router to serve.
type Call struct {
	// Group is the model group the client asked for.
	Group string
	// NumRetries, when set, replaces the router's retries (the request's num_retries).
	NumRetries *int
	// MaxFallbacks, when set, replaces the router's bound on fallback hops.
	MaxFallbacks *int
	// Fallbacks are the request's own fallbacks, tried before the router's.
	Fallbacks []Target
	// DisableFallbacks keeps the call within its group.
	DisableFallbacks bool
	// Pinned is a deployment of the group the call must stay on, if any.
	Pinned string
}

// Attempt sends the call to a deployment; params are the request parameters a fallback hop
// overrides. A nil error is a call the deployment took.
type Attempt func(ctx context.Context, d llm.Deployment, params map[string]any) error

// Result is how the router served a call.
type Result struct {
	// Deployment served the call.
	Deployment llm.Deployment
	// Group is the model group that served it.
	Group string
	// Retries are the retries of the group that served it; MaxRetries the retries it was allowed.
	Retries, MaxRetries int
	// Fallbacks is how many fallback hops it took.
	Fallbacks int
}

// Run serves the call: within its group with retries, then along its fallbacks, each hop with its
// own retries. When every hop fails, it returns the first failure (of the group asked for).
func (r *Router) Run(ctx context.Context, call Call, attempt Attempt) (Result, error) {
	res, err := r.run(ctx, call, attempt)
	return res, unmarked(err)
}

// unmarked is err without the marks Final and Unsent put on it.
func unmarked(err error) error {
	for {
		switch e := err.(type) {
		case finalError:
			err = e.error
		case unsentError:
			err = e.error
		default:
			return err
		}
	}
}

func (r *Router) run(ctx context.Context, call Call, attempt Attempt) (Result, error) {
	res, err := r.withRetries(ctx, call, pickInput{group: call.Group, pinned: call.Pinned}, nil, attempt)
	if err == nil {
		return res, nil
	}
	f := FailureOf(err)
	if f.final || call.DisableFallbacks {
		return res, err
	}
	maxHops := r.settings.MaxFallbacks
	if call.MaxFallbacks != nil {
		maxHops = *call.MaxFallbacks
	}
	tried := map[string]bool{call.Group: true}
	tiers, chain := r.chain(ctx, call, f)
	var last error
	hops := 0
	for _, t := range append(tiers, chain...) {
		if hops >= maxHops {
			break
		}
		if t.order == nil && tried[t.Group] || !r.Has(t.Group) {
			continue
		}
		tried[t.Group] = true
		hops++
		res, last = r.withRetries(ctx, call, pickInput{group: t.Group, order: t.order}, t.Params, attempt)
		if last == nil {
			res.Fallbacks = hops
			return res, nil
		}
		if FailureOf(last).final {
			return res, last
		}
	}
	// the tiers of the group's own orders answer with their last failure, as LiteLLM's do
	if last != nil && len(tiers) > 0 && len(chain) == 0 && !f.is("ContextWindowExceededError") && !f.is("ContentPolicyViolationError") {
		return res, last
	}
	return res, err
}

// chain are where a failed call falls back to: the group's further orders, then its fallbacks.
func (r *Router) chain(ctx context.Context, call Call, f Failure) (tiers, chain []Target) {
	switch {
	case f.is("ContextWindowExceededError"):
		if t := lookup(r.settings.ContextWindowFallbacks, call.Group); t != nil {
			return nil, t
		}
	case f.is("ContentPolicyViolationError"):
		if t := lookup(r.settings.ContentPolicyFallbacks, call.Group); t != nil {
			return nil, t
		}
	}
	tiers = r.orderTiers(call.Group)
	if len(call.Fallbacks) > 0 {
		return tiers, call.Fallbacks
	}
	return tiers, lookup(r.settings.Fallbacks, call.Group)
}

// orderTiers are the group's priority tiers above the lowest, lowest first.
func (r *Router) orderTiers(group string) []Target {
	var orders []int
	for _, d := range r.groups[group] {
		if o := d.Routing.Order; o != nil && !slices.Contains(orders, *o) {
			orders = append(orders, *o)
		}
	}
	if len(orders) < 2 {
		return nil
	}
	slices.Sort(orders)
	var out []Target
	for _, o := range orders[1:] {
		out = append(out, Target{Group: group, order: &o})
	}
	return out
}

// lookup is the group's own chain, else the generic one.
func lookup(fb Fallbacks, group string) []Target {
	if t, ok := fb[group]; ok {
		return t
	}
	return fb[Generic]
}

// withRetries serves the call within one group (or one tier of it), retrying its failures.
func (r *Router) withRetries(ctx context.Context, call Call, in pickInput, params map[string]any, attempt Attempt) (Result, error) {
	in.skip = map[string]bool{}
	res := Result{Group: in.group}
	for retries := 0; ; retries++ {
		d, err := r.pick(ctx, in)
		if err != nil {
			return res, err
		}
		res.Deployment, res.Retries = d, retries
		err = attempt(ctx, d, params)
		if err == nil {
			r.succeeded(ctx, d)
			return res, nil
		}
		f := FailureOf(err)
		if f.final {
			return res, err
		}
		r.failed(ctx, d, f, err.Error())
		in.skip[d.ID] = true
		healthy, _ := r.candidates(ctx, pickInput{group: in.group, order: in.order})
		budget, ok := r.budget(call, d, f, in.group)
		res.MaxRetries = budget
		if !r.shouldRetry(f, in.group, len(healthy), ok, retries, budget) {
			return res, err
		}
		wait := r.backoff(f, retries, len(r.groups[in.group]), len(healthy))
		if retries >= budget {
			// LiteLLM waits once more before it gives up
			_ = r.sleep(ctx, wait)
			return res, err
		}
		if r.sleep(ctx, wait) != nil {
			return res, err
		}
	}
}

// budget is how many retries the failure allows, and whether a retry policy set it.
func (r *Router) budget(call Call, d llm.Deployment, f Failure, group string) (int, bool) {
	if call.NumRetries == nil || *call.NumRetries != 0 {
		if n, ok := r.settings.GroupRetryPolicy[group].retries(f); ok {
			return n, true
		}
		if n, ok := r.settings.RetryPolicy.retries(f); ok {
			return n, true
		}
	}
	switch {
	case call.NumRetries != nil:
		return *call.NumRetries, false
	case d.Routing.NumRetries != nil:
		return *d.Routing.NumRetries, false
	}
	return r.settings.NumRetries, false
}

// shouldRetry is LiteLLM's retry decision. It does not look at the budget, but for a policy's.
func (r *Router) shouldRetry(f Failure, group string, healthy int, policy bool, retries, budget int) bool {
	if policy {
		return retries < budget && healthy > 0
	}
	switch {
	case f.is("ContextWindowExceededError"):
		// another deployment of the group is no longer (LiteLLM counts the untried ones only with
		// its pre-call checks, which meteor-llm does not run)
		return false
	case f.is("ContentPolicyViolationError") && lookup(r.settings.ContentPolicyFallbacks, group) != nil:
		return false
	case !f.retryable(), f.Status == 404:
		return false
	case f.is("RateLimitError") && healthy == 0 && lookup(r.settings.Fallbacks, group) != nil:
		return false
	case (f.is("AuthenticationError") || f.is("PermissionDeniedError")) && len(r.groups[group]) <= 1:
		return false
	}
	return healthy > 0
}

// The bounds of the backoff.
const (
	maxProviderRetryAfter = 60 * time.Second
	backoffBase           = 500 * time.Millisecond
	maxBackoff            = 8 * time.Second
	jitter                = 750 * time.Millisecond
)

// backoff is how long to wait before the next try: none when another deployment can take it, else
// what the provider asked for (up to a minute), else an exponential backoff, with some jitter.
func (r *Router) backoff(f Failure, retries, size, healthy int) time.Duration {
	if size != 1 && healthy > 0 {
		return 0
	}
	j := time.Duration(r.random() * float64(jitter))
	if f.RetryAfter > 0 && f.RetryAfter <= maxProviderRetryAfter {
		return f.RetryAfter + j
	}
	d := time.Duration(float64(backoffBase) * math.Pow(2, float64(retries)))
	return min(max(d, r.settings.RetryAfter), maxBackoff) + j
}
