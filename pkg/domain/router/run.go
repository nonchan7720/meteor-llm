package router

import (
	"cmp"
	"context"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// Call is a call for the router to serve.
type Call struct {
	// Group is the model group the client asked for.
	Group string
	// NumRetries, when set, replaces the router's retries (the request's num_retries).
	NumRetries *int
	// RetryCountError is the error LiteLLM's retry loop raises reading a request num_retries that is
	// no count of retries (a string, a list, a positive fraction, ...); empty for none. A level's
	// first failure that would be retried ends with it, unless a retry policy sets the count; the
	// call's fallbacks still serve it.
	RetryCountError string
	// MaxFallbacks, when set, replaces the router's bound on how deep the fallbacks go.
	MaxFallbacks *int
	// Fallbacks, ContextWindowFallbacks and ContentPolicyFallbacks, when set, replace the router's
	// lists (the request's own).
	Fallbacks, ContextWindowFallbacks, ContentPolicyFallbacks *FallbackList
	// DisableFallbacks keeps the call within its group.
	DisableFallbacks bool
	// Unretried leaves the group the call asked for without retries, whatever allows them: only
	// the groups it falls back to are retried, as LiteLLM retries an auto router's routed group.
	Unretried bool
	// CooldownTime, when set, is how long a deployment the call fails sits out, unless the
	// deployment's model_info sets its own.
	CooldownTime *time.Duration
	// Pinned is a deployment of the group the call must stay on, if any.
	Pinned string
	// Strategy, when set, replaces the router's routing strategy (the request's routing_strategy,
	// see RequestStrategy).
	Strategy string
	// Stream is a streamed call: latency-based routing ranks deployments by their time to first
	// token for it.
	Stream bool
	// InputTokens estimates the request's input tokens, which latency- and usage-based routing
	// hold against the deployments' tpm; nil for 0. It is called once at most.
	InputTokens func() int
	// Refused, if set, is told the failure of a pick that found the call no deployment, or one at its
	// rpm limit, before the call goes on to a retry or a fallback: LiteLLM logs it as it logs an
	// attempt's (_log_refused_pick), unlike a full deployment's.
	Refused func(ctx context.Context, err error)
}

// Attempt sends the call to a deployment; params are the request parameters the fallback targets
// override. A nil error is a call the deployment took.
type Attempt func(ctx context.Context, d llm.Deployment, params map[string]any) error

// Result is how the router served a call.
type Result struct {
	// Deployment served the call.
	Deployment llm.Deployment
	// Group is the model group that served it.
	Group string
	// Retries are the retries of the group that served it; MaxRetries the retries it was allowed.
	Retries, MaxRetries int
	// Fallbacks is how many fallbacks the call went through.
	Fallbacks int
	// done ends the call on its deployment; freeSlot gives back the deployment's slot before, opened
	// counts a stream, sending counts the call in flight for the proxy's other instances.
	done                      func(Outcome)
	freeSlot, opened, sending func()
	// where the call was served, for a response that fails under way to fall back from
	router *Router
	walk   *walk
	level  level
}

// Outcome is how the deployment's response to a call ended.
type Outcome struct {
	// Answered is a response read to its end; a call given up or cut short teaches the router
	// nothing of the deployment.
	Answered bool
	// FirstByte is when the response's first byte arrived; zero for unknown.
	FirstByte time.Time
	// OutputTokens and TotalTokens are the tokens the response reported; 0 when it reported none.
	OutputTokens, TotalTokens int
	// NoLatencyTokens is an answer latency-based routing counts none of the tokens of this minute, as
	// LiteLLM counts none of a Responses one's.
	NoLatencyTokens bool
	// Counted are the tokens LiteLLM's router-wide usage counts for the response, which are not always
	// those it reported.
	Counted int
	// PassedOn is an Err the response only told the client of: LiteLLM relays such a stream without
	// noticing, and its router-wide usage counts an answer.
	PassedOn bool
	// Unfinished is an answer whose stream closed before its end, though without an error: LiteLLM's
	// router-wide usage counts a failure.
	Unfinished bool
	// Hit is set for an answer out of the response cache, which counts as LiteLLM counts one.
	Hit *Hit
	// Err is the failure that cut the response short once under way (a stream that failed): it
	// counts as the deployment's failure, as a failed attempt does.
	Err error
}

// Hit is how a call answered out of the response cache counts for the routing strategies.
type Hit struct {
	// Latency is whether latency-based routing learns from it.
	Latency bool
	// TokensOf is the deployment usage-based routing counts the answer's tokens on; nil for none.
	TokensOf *llm.Deployment
}

// Done tells the router the deployment is done with the call, and how: its response was read to
// the end, or given up. A call counts in flight, for least-busy and max_parallel_requests (see
// FreeSlot), until then; latency- and usage-based routing learn from an answered one. Only the first
// Done counts.
func (r Result) Done(o Outcome) {
	if r.done != nil {
		r.done(o)
	}
}

// FreeSlot gives back the deployment's max_parallel_requests slot while the call goes on: LiteLLM
// holds it around the attempt, which ends once a Responses or Messages stream opened, and only a chat
// stream takes it along (router_rust/invoke/slots.py). Done gives it back otherwise. An attempt may
// call it on the Result it is told of.
func (r Result) FreeSlot() {
	if r.freeSlot != nil {
		r.freeSlot()
	}
}

// Opened tells the router the attempt has a stream LiteLLM's attempt would return, though the call may
// still be retried: its router-wide usage counts the request then. It acts once, and only on the
// Result an attempt is told of.
func (r Result) Opened() {
	if r.opened != nil {
		r.opened()
	}
}

// Sending tells the router the attempt sends the call to its deployment: least-busy counts it in
// flight for the proxy's other instances from then on. It acts once, and only on the Result an
// attempt is told of.
func (r Result) Sending() {
	if r.sending != nil {
		r.sending()
	}
}

// FallBack serves the call again after its response failed under way with cause (a stream cut
// after it started): the deployment that served it counts the failure, and the call goes on along
// the fallbacks of the level that served it, the targets already tried left out, as LiteLLM falls
// back from a stream cut after output. Its group's retries do not run again. attempt sends the call
// from now on (a request that continues the response). It returns cause when no fallback served the
// call.
func (r Result) FallBack(ctx context.Context, cause error, attempt Attempt) (Result, error) {
	r.Done(Outcome{Err: cause})
	if r.router == nil {
		return Result{}, cause
	}
	r.walk.attempt = attempt
	res, err := r.router.fallBack(ctx, r.walk, r.level, cause)
	return res, unmarked(err)
}

// Attempting is what an attempt is told of itself (see AttemptingOf).
type Attempting struct {
	// Result is how the router answers if the attempt serves the call (Done does nothing; FreeSlot,
	// Opened and Sending do).
	Result Result
	// Recoverable is whether a retry or a fallback may still take over if the attempt fails:
	// LiteLLM holds back a stream's events until its output only then.
	Recoverable bool
	// RetryOnly is whether only a retry within the level may take over, no fallback of any kind
	// (LiteLLM's stream policy: can_retry, and neither can_fall_back nor a content policy or context
	// window fallback): a Messages stream then sends its message_start at once.
	RetryOnly bool
}

type attemptingKey struct{}

// AttemptingOf is what the attempt running with ctx is told of itself; ok is false outside an
// attempt.
func AttemptingOf(ctx context.Context) (Attempting, bool) {
	at, ok := ctx.Value(attemptingKey{}).(Attempting)
	return at, ok
}

// Run serves the call as LiteLLM's Router does: within its group with retries, then along its
// fallbacks, each target with its own retries and fallbacks. When every target fails, it returns
// the failure of the group asked for, except along the group's own order tiers, which return the
// last one.
func (r *Router) Run(ctx context.Context, call Call, attempt Attempt) (Result, error) {
	w := &walk{call: call, attempt: attempt, tried: map[string]bool{}, refused: map[string]int{}}
	if call.InputTokens != nil {
		w.inputTokens = sync.OnceValue(call.InputTokens)
	}
	res, err := r.withFallbacks(ctx, w, level{group: call.Group, pinned: call.Pinned})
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

// walk is a call on its way through its fallbacks: what every level of it shares.
type walk struct {
	call    Call
	attempt Attempt
	// tried are the fallback targets already attempted, by id
	tried map[string]bool
	// refused are the picks of the call a full deployment refused, by deployment id
	refused map[string]int
	// inputTokens is the call's estimate of its input tokens, made once
	inputTokens func() int
	// failed is set once a deployment failed the call: latency-based routing learns from the
	// first failure only, as LiteLLM logs one failure per request
	failed bool
	// failureLogged is set once LiteLLM logged a failure of the call (see attemptUsage)
	failureLogged bool
	// counts are the call's writes to the router-wide usage
	counts inOrder
}

// level is one level of the walk: the group it serves (or an order tier of it), the request
// parameters the targets merged so far, and how many fallbacks deep it is.
type level struct {
	group  string
	order  *int
	params map[string]any
	depth  int
	pinned string
}

// refuse notes a pick that failed with err as LiteLLM logs it (see Call.Refused).
func (w *walk) refuse(ctx context.Context, err error) {
	w.failureLogged = true
	if w.call.Refused != nil {
		w.call.Refused(ctx, err)
	}
}

// lists are the fallback lists the call reads: the request's own where it gave them.
func (w *walk) lists(s Settings) (fallbacks, contextWindow, contentPolicy FallbackList) {
	pick := func(own *FallbackList, router FallbackList) FallbackList {
		if own != nil {
			return *own
		}
		return router
	}
	return pick(w.call.Fallbacks, s.Fallbacks), pick(w.call.ContextWindowFallbacks, s.ContextWindowFallbacks),
		pick(w.call.ContentPolicyFallbacks, s.ContentPolicyFallbacks)
}

// lookup are the groups a level's fallbacks are looked up by: its own, then the one asked for.
func (w *walk) lookup(lv level) []string {
	if lv.group == w.call.Group {
		return []string{lv.group}
	}
	return []string{lv.group, w.call.Group}
}

func (r *Router) maxFallbacks(w *walk) int {
	if w.call.MaxFallbacks != nil {
		return *w.call.MaxFallbacks
	}
	return r.settings.MaxFallbacks
}

// withFallbacks serves one level: its retries, then its fallbacks if every attempt failed.
func (r *Router) withFallbacks(ctx context.Context, w *walk, lv level) (Result, error) {
	res, err := r.withRetries(ctx, w, lv)
	if err == nil {
		return res, nil
	}
	return r.fallBack(ctx, w, lv, err)
}

// fallBack walks the level's fallbacks after its failure err.
func (r *Router) fallBack(ctx context.Context, w *walk, lv level, err error) (Result, error) {
	f := FailureOf(err)
	if w.call.DisableFallbacks || f.final || r.badRequestWithoutFallback(f) {
		return Result{}, err
	}
	steps, orderPath := r.fallbackSteps(w, lv, f)
	res, last, ok := r.runFallbacks(ctx, w, lv, steps)
	switch {
	case ok:
		return res, nil
	case last != nil && FailureOf(last).final:
		return Result{}, last
	case orderPath && last != nil && !f.is("ContextWindowExceededError") && !f.is("ContentPolicyViolationError"):
		// the group's own order tiers answer with their last failure
		return Result{}, last
	}
	return Result{}, err
}

// badRequestWithoutFallback is a bad request that stays one without fallback_on_unsupported_params:
// a parameter the provider does not take, or the provider's own 400, 413 or 422.
func (r *Router) badRequestWithoutFallback(f Failure) bool {
	if r.settings.FallbackOnUnsupportedParams || !f.is("BadRequestError") {
		return false
	}
	if f.is("UnsupportedParamsError") {
		return true
	}
	if f.is("ContextWindowExceededError") || f.is("ContentPolicyViolationError") {
		return false
	}
	switch f.Status {
	case 400, 413, 422:
		return true
	}
	return false
}

// step is one step of a level's fallbacks: a target, or an order tier of the level's group.
type step struct {
	Target
	order *int
}

func (s step) id() string {
	if s.order != nil {
		return "order:" + s.Group + ":" + strconv.Itoa(*s.order)
	}
	return s.Target.id()
}

// fallbackSteps are where the level goes after failure f, and whether they start with the group's
// own order tiers: the context window or content policy chain the group has for such a failure,
// else the group's further order tiers and its fallbacks, else its fallbacks.
func (r *Router) fallbackSteps(w *walk, lv level, f Failure) ([]step, bool) {
	fallbacks, contextWindow, contentPolicy := w.lists(r.settings)
	lookup := w.lookup(lv)
	var special []Target
	hasSpecial := false
	switch {
	case f.is("ContextWindowExceededError"):
		special, hasSpecial = contextWindow.Lookup(lookup...)
	case f.is("ContentPolicyViolationError"):
		special, hasSpecial = contentPolicy.Lookup(lookup...)
	}
	if hasSpecial {
		return steps(special), false
	}
	chain, _ := fallbacks.Lookup(lookup...)
	if orders := r.orders(lv.group); len(orders) > 1 {
		current := orders[0]
		if lv.order != nil {
			current = *lv.order
		}
		var out []step
		for _, o := range orders {
			if o > current {
				out = append(out, step{Group: lv.group, order: &o})
			}
		}
		out = append(out, steps(chain)...)
		if len(out) > 0 {
			return out, true
		}
	}
	return steps(chain), false
}

func steps(chain []Target) []step {
	out := make([]step, 0, len(chain))
	for _, t := range chain {
		out = append(out, step{Target: t})
	}
	return out
}

// orders are the order tiers of the group's deployments, lowest first.
func (r *Router) orders(group string) []int {
	var out []int
	for _, d := range r.groups[group] {
		if o := d.Routing.Order; o != nil && !slices.Contains(out, *o) {
			out = append(out, *o)
		}
	}
	slices.Sort(out)
	return out
}

// runFallbacks tries the steps in turn, each with its own retries and fallbacks, skipping a target
// the walk already tried. The depth is checked once, on entry: every step is a fallback deeper.
// ok is a step that served the call; else last is the failure of the last step tried, if any.
func (r *Router) runFallbacks(ctx context.Context, w *walk, lv level, steps []step) (res Result, last error, ok bool) {
	if lv.depth >= r.maxFallbacks(w) {
		return Result{}, nil, false
	}
	w.tried[Target{Group: lv.group}.id()] = true
	params := lv.params
	hop := lv.depth
	for _, s := range steps {
		group := s.Group
		if s.order == nil {
			if group == lv.group && len(s.Params) == 0 {
				continue
			}
			if group == "" {
				group = lv.group
			}
			if !r.Has(group) {
				continue
			}
		}
		id := s.id()
		if w.tried[id] {
			continue
		}
		w.tried[id] = true
		if len(s.Params) > 0 {
			merged := maps.Clone(params)
			if merged == nil {
				merged = map[string]any{}
			}
			maps.Copy(merged, s.Params)
			params = merged
		}
		hop++
		res, err := r.withFallbacks(ctx, w, level{group: group, order: s.order, params: params, depth: hop})
		if err == nil {
			res.Fallbacks = hop
			return res, nil, true
		}
		if FailureOf(err).final {
			return Result{}, err, false
		}
		last = err
	}
	return Result{}, last, false
}

// withRetries serves one level within its group (or order tier), retrying its failures.
func (r *Router) withRetries(ctx context.Context, w *walk, lv level) (Result, error) {
	in := pickInput{group: lv.group, order: lv.order, pinned: lv.pinned, skip: map[string]bool{}}
	res := Result{Group: lv.group, Fallbacks: lv.depth, router: r, walk: w, level: lv}
	served, d, err := r.try(ctx, w, lv, in, res)
	if err == nil {
		return served, nil
	}
	f := FailureOf(err)
	if f.final || f.hopeless {
		return res, err
	}
	// the budget is the first failure's
	budget, policy := r.budget(w.call, d, f, lv)
	size := len(r.groups[lv.group])
	for retry := 0; retry <= budget; retry++ {
		healthy, _ := r.candidates(ctx, pickInput{group: lv.group, order: lv.order})
		// a deployment whose failure no retry clears is not picked again, while others remain
		if d.ID != "" && !f.retryStatus() {
			in.skip[d.ID] = true
		}
		if !policy && !r.shouldRetry(w, f, len(healthy), size) {
			return res, err
		}
		if retry == 0 && !policy && w.call.RetryCountError != "" && !f.beforeOutput {
			// LiteLLM's `if num_retries > 0:` (or `range(num_retries)`) raises in the failure's place;
			// it reads the count once, on the failure that set the budget
			return res, &hook.ProxyError{StatusCode: http.StatusInternalServerError,
				Type: "internal_server_error", Message: w.call.RetryCountError}
		}
		if budget == 0 {
			return res, err
		}
		// LiteLLM waits once more after its last retry failed
		if r.sleep(ctx, r.backoff(f, retry, size, len(healthy))) != nil || retry == budget {
			return res, err
		}
		res.Retries, res.MaxRetries = retry+1, budget
		served, d, err = r.try(ctx, w, lv, in, res)
		if err == nil {
			return served, nil
		}
		if f = FailureOf(err); f.final || f.hopeless {
			return res, err
		}
	}
	return res, err
}

// try picks a deployment and sends the call to it, recording how it went. It returns res served by
// the deployment, in flight until done, and the deployment picked: a zero one for a pick that failed
// for want of one.
func (r *Router) try(ctx context.Context, w *walk, lv level, in pickInput, res Result) (Result, llm.Deployment, error) {
	in.refused, in.stream, in.inputTokens = w.refused, w.call.Stream, w.inputTokens
	strategy := cmp.Or(w.call.Strategy, r.settings.Strategy)
	r.use(strategy)
	d, fl, err := r.pick(ctx, in, strategy)
	if err != nil {
		if d.ID != "" {
			// a full deployment: least-busy counts it busy for the rest of the call, as LiteLLM's
			// reservation of a pick that never started does
			w.refused[d.ID]++
		} else {
			w.refuse(ctx, err)
		}
		return Result{}, d, err
	}
	served := false
	// the call ends on the deployment however the attempt does, a panic included, unless it served
	defer func() {
		if !served {
			fl.end()
		}
	}()
	if strategy == UsageBasedV2 {
		// within the deployment's slot, as LiteLLM's pre-call check runs
		if err := r.usage.admit(ctx, d, r.now(), r.settings.StrategyArgs); err != nil {
			w.refuse(ctx, err)
			r.failed(ctx, d, FailureOf(err), err.Error(), w.call.CooldownTime)
			return Result{}, d, err
		}
	}
	start := r.now()
	counts := &attemptUsage{r: r, d: d, w: w, after: w.failureLogged}
	res.Deployment, res.freeSlot, res.opened, res.sending = d, fl.freeSlot, func() { counts.open(ctx) }, fl.sending
	at := Attempting{Result: res, Recoverable: r.recoverable(w, lv, d, res), RetryOnly: r.retryOnly(w, lv, d, res)}
	if err := w.attempt(context.WithValue(ctx, attemptingKey{}, at), d, lv.params); err != nil {
		f := FailureOf(err)
		r.failed(ctx, d, f, err.Error(), w.call.CooldownTime)
		switch {
		case f.unsent:
			// not counted, though LiteLLM logs it as the call's failure
			w.failureLogged = true
		case !f.final:
			counts.fail(ctx)
		}
		if !f.unsent && !f.final && !w.failed {
			w.failed = true
			if f.is("Timeout") {
				r.latencies.timedOut(ctx, in.group, d.ID, r.now(), r.settings.StrategyArgs)
			}
		}
		return Result{}, d, err
	}
	r.succeeded(ctx, d)
	served = true
	var once sync.Once
	res.done = func(o Outcome) {
		once.Do(func() {
			fl.end()
			counts.end(ctx, o)
			if o.Err != nil {
				r.failed(ctx, d, FailureOf(o.Err), o.Err.Error(), w.call.CooldownTime)
				return
			}
			if o.Answered {
				r.learn(ctx, in.group, d, w.call.Stream, start, o)
			}
		})
	}
	return res, d, nil
}

// learn records a call the deployment answered for latency- and usage-based routing: its seconds
// per output token (seconds when it reported none), its time to first token if it was streamed, and
// its tokens.
func (r *Router) learn(ctx context.Context, group string, d llm.Deployment, stream bool, start time.Time, o Outcome) {
	end := r.now()
	seconds := end.Sub(start).Seconds()
	latency := seconds
	if o.OutputTokens > 0 {
		latency = seconds / float64(o.OutputTokens)
	}
	var ttft *float64
	if stream {
		first := o.FirstByte
		if first.IsZero() {
			first = end
		}
		ttft = new(first.Sub(start).Seconds())
	}
	args := r.settings.StrategyArgs
	if o.Hit == nil || o.Hit.Latency {
		tokens := o.TotalTokens
		if o.NoLatencyTokens {
			tokens = 0
		}
		r.latencies.served(ctx, group, d.ID, latency, ttft, tokens, end, args)
	}
	if o.Hit == nil {
		r.usage.served(ctx, d, o.TotalTokens, end, args)
	} else if o.Hit.TokensOf != nil {
		r.usage.served(ctx, *o.Hit.TokensOf, o.TotalTokens, end, args)
	}
}

// budget is how many retries the level's first failure allows, and whether a retry policy set it:
// none for the group a call of Unretried asked for; else the group's retry policy (else the
// router's) for the failure, unless the request turned retries off; else the request's num_retries,
// the deployment's, the router's. A num_retries that is no count allows none, except to a stream that
// failed before its output, which counts as none was given.
func (r *Router) budget(call Call, d llm.Deployment, f Failure, lv level) (int, bool) {
	if call.Unretried && lv.depth == 0 {
		return 0, false
	}
	group := lv.group
	if call.NumRetries == nil || *call.NumRetries != 0 {
		policy, ok := r.settings.GroupRetryPolicy[group]
		if !ok {
			policy = r.settings.RetryPolicy
		}
		if n, ok := policy.retries(f); ok {
			return max(n, 0), true
		}
	}
	switch {
	case call.RetryCountError != "" && !f.beforeOutput:
		return 0, false
	case call.NumRetries != nil:
		return max(*call.NumRetries, 0), false
	case d.Routing.NumRetries != nil:
		return max(*d.Routing.NumRetries, 0), false
	}
	return max(r.settings.NumRetries, 0), false
}

// shouldRetry is LiteLLM's should_retry_this_error, for a budget no retry policy set.
func (r *Router) shouldRetry(w *walk, f Failure, healthy, size int) bool {
	fallbacks, _, contentPolicy := w.lists(r.settings)
	switch {
	case f.is("ContextWindowExceededError"):
		// only a deployment of the group not yet tried could take it, which LiteLLM knows from its
		// pre-call checks; meteor-llm runs none
		return false
	case f.is("ContentPolicyViolationError") && !contentPolicy.Empty():
		return false
	case !f.retryable():
		return false
	case f.is("NotFoundError"):
		return false
	case f.is("RateLimitError") && healthy == 0 && !fallbacks.Empty():
		return false
	case (f.is("AuthenticationError") || f.is("PermissionDeniedError")) && size <= 1:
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
