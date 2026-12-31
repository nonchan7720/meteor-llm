package router

import (
	"context"
	"math"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// Router serves calls from the deployments of their model group.
type Router struct {
	settings Settings
	groups   map[string][]llm.Deployment
	// unserved are the model groups the model_list names whose deployments are all left out
	unserved map[string]bool
	state    State
	load     *load
	// latencies and usage are what latency- and usage-based routing learn of the calls served.
	latencies *latencies
	usage     *usage
	random    func() float64
	now       func() time.Time
	sleep     func(context.Context, time.Duration) error
}

// Option sets up a Router.
type Option func(*Router)

// WithRandom draws the router's random numbers (in [0, 1)) from f.
func WithRandom(f func() float64) Option { return func(r *Router) { r.random = f } }

// WithState keeps the deployments' health in state (by default in the process).
func WithState(state State) Option { return func(r *Router) { r.state = state } }

// WithUnserved makes known the model groups of entries no call reaches: a call to one that has no other
// deployment fails and may go to its fallbacks.
func WithUnserved(entries []llm.Unserved) Option {
	return func(r *Router) {
		for _, u := range entries {
			r.unserved[u.Group] = true
		}
	}
}

// WithClock makes the router read the time from now and wait with sleep.
func WithClock(now func() time.Time, sleep func(context.Context, time.Duration) error) Option {
	return func(r *Router) { r.now, r.sleep = now, sleep }
}

// New is a router of the deployments, by their model name.
func New(deployments []llm.Deployment, settings Settings, opts ...Option) (*Router, error) {
	if err := settings.validate(); err != nil {
		return nil, err
	}
	r := &Router{
		settings:  settings,
		groups:    map[string][]llm.Deployment{},
		unserved:  map[string]bool{},
		state:     NewMemoryState(),
		load:      newLoad(),
		latencies: newLatencies(),
		usage:     newUsage(),
		random:    rand.Float64,
		now:       time.Now,
		sleep:     sleepContext,
	}
	for _, d := range deployments {
		r.groups[d.ModelName] = append(r.groups[d.ModelName], d)
	}
	for _, o := range opts {
		o(r)
	}
	if shared, ok := r.state.(sharedUsage); ok {
		r.usage.shared = shared
	}
	if shared, ok := r.state.(sharedLatencies); ok {
		r.latencies.shared = shared
	}
	r.use(settings.Strategy)
	return r, nil
}

// use marks the strategy in use: latency- and usage-based routing share what they learn only
// from then on.
func (r *Router) use(strategy string) {
	switch strategy {
	case LatencyBased:
		r.latencies.inUse.Store(true)
	case UsageBasedV2:
		r.usage.inUse.Store(true)
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Has is whether a model group of this name exists.
func (r *Router) Has(group string) bool { return len(r.groups[group]) > 0 || r.unserved[group] }

// ids are the ids of the deployments.
func ids(deps []llm.Deployment) []string {
	out := make([]string, len(deps))
	for i, d := range deps {
		out[i] = d.ID
	}
	return out
}

// pickInput narrows the deployments a pick chooses from.
type pickInput struct {
	group string
	// order, when set, is the priority tier to pick from.
	order *int
	// skip are deployments already failed in this call, left out while others remain.
	skip map[string]bool
	// pinned is a deployment the call stays on while it is healthy (the one holding a previous response).
	pinned string
	// refused are the call's picks full deployments refused, by deployment id: least-busy counts
	// them in flight.
	refused map[string]int
	// stream is a streamed call; inputTokens estimates its input tokens.
	stream      bool
	inputTokens func() int
}

// PinsResponses is whether a call of the group that continues a previous response stays on the
// deployment holding it (responses_api_deployment_check, for the group or the router).
func (r *Router) PinsResponses(group string) bool {
	if on, ok := r.settings.GroupResponsesAffinity[group]; ok {
		return on
	}
	return r.settings.ResponsesAffinity
}

// candidates are the deployments of the group a call may go to, and the group's cooldowns.
func (r *Router) candidates(ctx context.Context, in pickInput) ([]llm.Deployment, map[string]Cooldown) {
	all := r.groups[in.group]
	cooling := r.state.Cooldowns(ctx, ids(all), r.now())
	var healthy []llm.Deployment
	for _, d := range all {
		if _, ok := cooling[d.ID]; !ok {
			healthy = append(healthy, d)
		}
	}
	// LiteLLM's deployment affinity check pins the call among the healthy deployments: one cooling
	// down is not kept, the call is routed as any other
	if in.pinned != "" && r.PinsResponses(in.group) {
		for _, d := range healthy {
			if d.ID == in.pinned {
				return []llm.Deployment{d}, nil
			}
		}
	}
	order := in.order
	if order == nil {
		for _, d := range healthy {
			if o := d.Routing.Order; o != nil && (order == nil || *o < *order) {
				order = o
			}
		}
	}
	if order != nil {
		healthy = slices.DeleteFunc(healthy, func(d llm.Deployment) bool {
			return d.Routing.Order == nil || *d.Routing.Order != *order
		})
	}
	if rest := slices.DeleteFunc(slices.Clone(healthy), func(d llm.Deployment) bool { return in.skip[d.ID] }); len(rest) > 0 {
		healthy = rest
	}
	return healthy, cooling
}

// pick chooses the deployment of the call by the strategy and counts the call in flight on it; it
// returns the function that ends the call there. It fails with the 429 of a group with no
// deployment left, of a deployment with no slot left, or of the limits of the strategy.
func (r *Router) pick(ctx context.Context, in pickInput, strategy string) (llm.Deployment, func(), error) {
	if len(r.groups[in.group]) == 0 {
		return llm.Deployment{}, nil, unservedError{NotServed(in.group)}
	}
	healthy, cooling := r.candidates(ctx, in)
	if len(healthy) == 0 {
		return llm.Deployment{}, nil, r.noDeployments(in.group, cooling)
	}
	// the estimate is made before the load's lock is taken: it encodes the whole request
	var tokens int
	if strategy == LatencyBased || strategy == UsageBasedV2 {
		tokens = in.tokens()
	}
	// least-busy also reads the calls other instances have in flight, usage-based routing the counts
	// it has none of, latency-based routing a group it has learned nothing of, before the lock
	shared, sharing := r.state.(sharedInFlight)
	var others map[string]int
	switch {
	case sharing && strategy == LeastBusy:
		others = shared.InFlight(ctx, in.group, ids(healthy))
	case strategy == UsageBasedV2:
		r.usage.refresh(ctx, healthy, r.now(), r.settings.StrategyArgs)
	case strategy == LatencyBased:
		r.latencies.load(ctx, in.group, r.now())
	}
	choose := func(inFlight []int) (int, error) {
		switch strategy {
		case LeastBusy:
			for i, d := range healthy {
				inFlight[i] = max(inFlight[i], others[d.ID]) + in.refused[d.ID]
			}
			return leastBusy(inFlight), nil
		case LatencyBased:
			i, ok := r.latencies.choose(in.group, healthy, in.stream, tokens, r.now(), r.settings.StrategyArgs, r.random)
			if !ok {
				return 0, r.noDeployments(in.group, nil)
			}
			return i, nil
		case UsageBasedV2:
			return r.usage.choose(in.group, healthy, r.groups[in.group], tokens, r.now(), r.random)
		}
		return r.shuffle(healthy), nil
	}
	d, done, err := r.load.start(in.group, healthy, choose, r.parallelLimit)
	if err != nil || !sharing || strategy != LeastBusy {
		return d, done, err
	}
	// like LiteLLM, only the calls least-busy picked are shared: counted now, and out of flight in
	// the background when the call ends
	shared.AddInFlight(ctx, in.group, d.ID, 1)
	return d, sync.OnceFunc(func() {
		done()
		shared.EndInFlight(in.group, d.ID)
	}), nil
}

// sharedInFlight is a state that shares least-busy's calls in flight with other instances.
type sharedInFlight interface {
	InFlight(ctx context.Context, group string, ids []string) map[string]int
	AddInFlight(ctx context.Context, group, id string, delta int)
	// EndInFlight counts a call out of flight in the background.
	EndInFlight(group, id string)
}

// tokens is the call's estimated input tokens; 0 when it has no estimate.
func (in pickInput) tokens() int {
	if in.inputTokens == nil {
		return 0
	}
	return in.inputTokens()
}

// shuffle is simple-shuffle: a random pick weighted by weight, else rpm, else tpm, else even.
func (r *Router) shuffle(deps []llm.Deployment) int {
	if len(deps) == 1 {
		return 0
	}
	for _, metric := range []func(llm.Routing) float64{
		func(x llm.Routing) float64 { return x.Weight },
		func(x llm.Routing) float64 { return valueOr(x.RPM, 0) },
		func(x llm.Routing) float64 { return valueOr(x.TPM, 0) },
	} {
		weights := make([]float64, len(deps))
		var top float64
		for i, d := range deps {
			weights[i] = max(metric(d.Routing), 0)
			top = max(top, weights[i])
		}
		if top <= 0 {
			continue
		}
		var total float64
		for i := range weights {
			weights[i] /= top
			total += weights[i]
		}
		target := r.random() * total
		var cum float64
		for i, w := range weights {
			cum += w
			if cum > target {
				return i
			}
		}
		return len(deps) - 1
	}
	return int(r.random() * float64(len(deps)))
}

// valueOr is *p, or def when p is nil.
func valueOr[T any](p *T, def T) T {
	if p == nil {
		return def
	}
	return *p
}

// NotServed is the failure of a call to a model group the model_list names and no deployment serves.
func NotServed(group string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "BadRequestError", Refused: hook.RefusedBeforeProvider,
		Detail: "litellm.BadRequestError: You passed in model=" + group + ". There are no healthy deployments for this model"}
}

// noDeployments is the 429 of a group none of whose deployments may take the call.
func (r *Router) noDeployments(group string, cooling map[string]Cooldown) error {
	wait := r.settings.CooldownTime
	now := r.now()
	first := true
	for _, c := range cooling {
		if rem := c.remaining(now); first || rem < wait {
			wait, first = rem, false
		}
	}
	all := len(cooling) == len(r.groups[group])
	typ := "rate_limit_error"
	msg := "No deployments available for model " + strconv.Quote(group) + ": none may take the call now."
	if all {
		typ = "all_deployments_in_cooldown"
		msg = "No deployments available for model " + strconv.Quote(group) + ": every deployment is cooling down after failures."
	}
	seconds := int(math.Ceil(wait.Seconds()))
	return &NoDeploymentsError{
		StatusCode: http.StatusTooManyRequests, Type: typ, Class: "RouterRateLimitError",
		Message:    msg + " Try again in " + strconv.Itoa(seconds) + " seconds.",
		RetryAfter: seconds,
	}
}

// NoDeploymentsError is a call no deployment of its group may take now.
type NoDeploymentsError struct {
	hook.ProxyError
	// RetryAfter is when one may, in whole seconds.
	RetryAfter int
}

func (e *NoDeploymentsError) Unwrap() error { return &e.ProxyError }
