package router

import (
	"context"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// Usage-based routing's defaults (LiteLLM's): how long a minute's counts are kept from their first
// call, and the wait its refusals ask for.
const (
	defaultUsageTTL = time.Minute
	usageRetryAfter = time.Minute
)

// usage are the requests and tokens of the deployments by minute, as usage-based routing counts
// them (LiteLLM's {id}:{model}:rpm|tpm:{HH-MM} counters). With a shared state it shares them with
// the proxy's other instances as LiteLLM does: the requests it counts are added to the shared
// counts in the background, whose totals then replace its own; the tokens are added and not read
// back; and the counts of the deployments it has none of this minute are read when it picks.
type usage struct {
	mu       sync.Mutex
	counters map[usageKey]*usageCounter
	// shared are the counts of every instance; nil for none. Counts are added to them only once
	// usage-based routing is in use, as LiteLLM counts only for the strategies it built.
	shared sharedUsage
	inUse  atomic.Bool
	// queued are the counts made since they were last added to the shared counts, by their shared
	// key; flushing is set while they are being added.
	queued   map[string]queuedCount
	queueTTL time.Duration
	flushing bool
	// background runs the adds to the shared counts.
	background func(func())
}

// sharedUsage is a state that shares usage-based routing's counts with the proxy's other instances.
type sharedUsage interface {
	// ReadUsage reads the counts of those of the keys it has not read lately: the ones present.
	ReadUsage(ctx context.Context, keys []string, now time.Time) map[string]float64
	// AddUsage adds to the counts, giving each the ttl again, and returns their totals; nil when
	// they cannot be added.
	AddUsage(ctx context.Context, by map[string]float64, ttl time.Duration) map[string]float64
}

type usageKind int

const (
	requests usageKind = iota
	tokensUsed
)

func (k usageKind) String() string {
	if k == requests {
		return "rpm"
	}
	return "tpm"
}

type usageKey struct {
	id     string
	kind   usageKind
	minute int64
}

type usageCounter struct {
	n float64
	// expires is ttl after the counter's first count.
	expires time.Time
}

type queuedCount struct {
	key usageKey
	n   float64
	// merge takes the total that comes back as the instance's count (requests, not tokens).
	merge bool
}

func newUsage() *usage {
	return &usage{counters: map[usageKey]*usageCounter{}, queued: map[string]queuedCount{}, background: func(f func()) { go f() }}
}

// sharedUsageKey is the counter's key in the shared state: the minute in UTC.
func sharedUsageKey(d llm.Deployment, kind usageKind, now time.Time) string {
	return d.ID + ":" + d.Model() + ":" + kind.String() + ":" + now.UTC().Format("15-04")
}

// routerUsage is a state that shares the router-wide usage: the requests and tokens of every
// deployment by minute, which LiteLLM counts whatever strategy picks (its router core's
// global_router:... counters). What a group has left of its limits is reckoned by them (see Remaining).
type routerUsage interface {
	// AddServed and AddFailed return the totals they made; nil when they cannot be added.
	AddServed(ctx context.Context, d llm.Deployment, tokens, calls int, now time.Time) (tpm, rpm *float64)
	AddFailed(ctx context.Context, d llm.Deployment, now time.Time) (rpm *float64)
	ReadUsage(ctx context.Context, keys []string, now time.Time) map[string]float64
}

// inOrder runs its writes to the shared state in the background, one after another in the order they
// were added: a call's failure is counted after the stream it ends was, as LiteLLM's are.
type inOrder struct {
	mu      sync.Mutex
	pending []func()
	running bool
}

func (q *inOrder) add(background func(func()), write func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pending = append(q.pending, write)
	if q.running {
		return
	}
	q.running = true
	background(q.run)
}

func (q *inOrder) run() {
	for {
		q.mu.Lock()
		if len(q.pending) == 0 {
			q.running = false
			q.mu.Unlock()
			return
		}
		next := q.pending[0]
		q.pending = q.pending[1:]
		q.mu.Unlock()
		next()
	}
}

// countServed counts a call the deployment served on the router-wide usage: only a deployment with a
// limit of requests or tokens has its calls counted (_deployment_tracks_usage).
func (r *Router) countServed(ctx context.Context, q *inOrder, d llm.Deployment, tokens, calls int) {
	if limitOf(d, requests) == nil && limitOf(d, tokensUsed) == nil && !d.Routing.TokenLimits || tokens == 0 && calls == 0 {
		return
	}
	now := r.now()
	tpm, rpm := usageKey{d.ID, tokensUsed, unixMinute(now)}, usageKey{d.ID, requests, unixMinute(now)}
	r.counts.add(tpm, float64(tokens))
	r.counts.add(rpm, float64(calls))
	r.share(q, func(shared routerUsage) {
		var allTokens, allCalls *float64
		if shared != nil {
			allTokens, allCalls = shared.AddServed(context.WithoutCancel(ctx), d, tokens, calls, now)
		}
		r.counts.settle(tpm, float64(tokens), allTokens)
		r.counts.settle(rpm, float64(calls), allCalls)
	})
}

// countFailed counts a call the deployment failed on the router-wide usage: a request, whether the
// deployment has limits or not (async_deployment_callback_on_failure).
func (r *Router) countFailed(ctx context.Context, q *inOrder, d llm.Deployment) {
	now := r.now()
	rpm := usageKey{d.ID, requests, unixMinute(now)}
	r.counts.add(rpm, 1)
	r.share(q, func(shared routerUsage) {
		var all *float64
		if shared != nil {
			all = shared.AddFailed(context.WithoutCancel(ctx), d, now)
		}
		r.counts.settle(rpm, 1, all)
	})
}

// share runs write in the background, in the order of the call's writes; at once, with nil, when the
// state is this instance's alone.
func (r *Router) share(q *inOrder, write func(shared routerUsage)) {
	if shared, ok := r.state.(routerUsage); ok {
		q.add(r.usage.background, func() { write(shared) })
		return
	}
	write(nil)
}

// CountAside counts on the router-wide usage a call LiteLLM's router serves and this one does not
// pick for: a hit of the response cache, or an operation on a stored response. tokens are its
// answer's (see Outcome.Counted), a stream's counted once it ends (see Aside.End), and err its failure.
func (r *Router) CountAside(ctx context.Context, d llm.Deployment, stream bool, tokens int, err error) Aside {
	a := Aside{r: r, d: d, counts: &inOrder{}, tokens: tokens, stream: stream && err == nil}
	switch {
	case err != nil:
		r.countFailed(ctx, a.counts, d)
	case stream:
		r.countServed(ctx, a.counts, d, 0, 1)
	default:
		r.countServed(ctx, a.counts, d, tokens, 1)
	}
	return a
}

// attemptUsage counts one attempt on the router-wide usage at the moments LiteLLM does: a response at
// once, a stream's request when LiteLLM's attempt returns it and its tokens when it ends, a failure as
// one more request.
type attemptUsage struct {
	r *Router
	d llm.Deployment
	w *walk
	// after is whether an attempt of the call failed before this one: LiteLLM logs a call's failure
	// once, so it does not record that of a stream it returned after that.
	after  bool
	opened atomic.Bool
}

// open counts the request of a stream.
func (a *attemptUsage) open(ctx context.Context) {
	if !a.opened.Swap(true) {
		a.r.countServed(ctx, &a.w.counts, a.d, 0, 1)
	}
}

func (a *attemptUsage) fail(ctx context.Context) {
	a.w.failureLogged = true
	if !a.opened.Load() || !a.after {
		a.r.countFailed(ctx, &a.w.counts, a.d)
	}
}

// end counts how the response ended. A stream whose client went away is closed there, and counts
// nothing more; any other response is read, and is a failure when it was no answer.
func (a *attemptUsage) end(ctx context.Context, o Outcome) {
	failed := o.Unfinished || o.Err != nil && !o.PassedOn
	switch opened := a.opened.Load(); {
	case opened && ctx.Err() != nil:
	case failed:
		a.fail(ctx)
	case opened && (o.Answered || o.PassedOn):
		a.r.countServed(ctx, &a.w.counts, a.d, o.Counted, 0)
	case opened:
	case o.Answered:
		a.r.countServed(ctx, &a.w.counts, a.d, o.Counted, 1)
	default:
		a.fail(ctx)
	}
}

func (a StrategyArgs) usageTTL() time.Duration {
	if a.TTL > 0 {
		return a.TTL
	}
	return defaultUsageTTL
}

// get is the counter's count this minute; ok false when it has none.
func (u *usage) get(id string, kind usageKind, now time.Time) (float64, bool) {
	c := u.counters[usageKey{id, kind, unixMinute(now)}]
	if c == nil || !now.Before(c.expires) {
		return 0, false
	}
	return c.n, true
}

// add counts n on the counter this minute and returns its count.
func (u *usage) add(id string, kind usageKind, n float64, now time.Time, ttl time.Duration) float64 {
	key := usageKey{id, kind, unixMinute(now)}
	c := u.counters[key]
	if c == nil || !now.Before(c.expires) {
		u.sweep(now)
		c = &usageCounter{expires: now.Add(ttl)}
		u.counters[key] = c
	}
	c.n += n
	return c.n
}

// sweep forgets the counters that expired.
func (u *usage) sweep(now time.Time) {
	for k, c := range u.counters {
		if !now.Before(c.expires) {
			delete(u.counters, k)
		}
	}
}

// served counts the tokens of a call the deployment served.
func (u *usage) served(ctx context.Context, d llm.Deployment, tokens int, now time.Time, args StrategyArgs) {
	u.mu.Lock()
	u.add(d.ID, tokensUsed, float64(tokens), now, args.usageTTL())
	flush := u.enqueue(sharedUsageKey(d, tokensUsed, now), usageKey{d.ID, tokensUsed, unixMinute(now)}, float64(tokens), false, args.usageTTL())
	u.mu.Unlock()
	if flush {
		u.background(func() { u.flush(context.WithoutCancel(ctx)) })
	}
}

// admit counts a request to the deployment this minute, or refuses it when the deployment is at its
// rpm (LiteLLM's pre-call check, which runs once the deployment's slot is taken). Like LiteLLM it
// goes by the instance's count, which holds the shared total as of the last add.
func (u *usage) admit(ctx context.Context, d llm.Deployment, now time.Time, args StrategyArgs) error {
	u.mu.Lock()
	limit := d.Routing.RPM
	if n, ok := u.get(d.ID, requests, now); ok && limit != nil && n >= *limit {
		u.mu.Unlock()
		return overRPM(d, *limit, n)
	}
	n := u.add(d.ID, requests, 1, now, args.usageTTL())
	flush := u.enqueue(sharedUsageKey(d, requests, now), usageKey{d.ID, requests, unixMinute(now)}, 1, true, args.usageTTL())
	u.mu.Unlock()
	if flush {
		u.background(func() { u.flush(context.WithoutCancel(ctx)) })
	}
	if limit != nil && n > *limit {
		return overRPM(d, *limit, n)
	}
	return nil
}

// enqueue queues a count for the shared counts; true when no flush is under way to add it.
func (u *usage) enqueue(shared string, key usageKey, n float64, merge bool, ttl time.Duration) bool {
	if u.shared == nil || !u.inUse.Load() {
		return false
	}
	q := u.queued[shared]
	q.key, q.merge = key, merge
	q.n += n
	u.queued[shared], u.queueTTL = q, ttl
	if u.flushing {
		return false
	}
	u.flushing = true
	return true
}

// flush adds the queued counts to the shared counts until none are left. Each total of requests
// that comes back replaces the instance's count, plus the requests it counted meanwhile (LiteLLM's
// _sync_in_memory_spend_with_redis); a count above the total is kept. Tokens are not read back.
func (u *usage) flush(ctx context.Context) {
	for {
		u.mu.Lock()
		queued, ttl := u.queued, u.queueTTL
		if len(queued) == 0 {
			u.flushing = false
			u.mu.Unlock()
			return
		}
		u.queued = map[string]queuedCount{}
		by := make(map[string]float64, len(queued))
		before := make(map[string]float64, len(queued))
		for k, q := range queued {
			by[k] = q.n
			if c := u.counters[q.key]; c != nil {
				before[k] = c.n
			}
		}
		u.mu.Unlock()
		totals := u.shared.AddUsage(ctx, by, ttl)
		u.mu.Lock()
		for k, q := range queued {
			total, ok := totals[k]
			c := u.counters[q.key]
			if q.merge && ok && c != nil && c.n <= total {
				c.n = total + c.n - before[k]
			}
		}
		u.mu.Unlock()
	}
}

// refresh reads the shared counts of the deployments the instance has none of this minute, at most
// as often as the shared state reads them (LiteLLM's batch read of the counters it misses).
func (u *usage) refresh(ctx context.Context, deployments []llm.Deployment, now time.Time, args StrategyArgs) {
	if u.shared == nil {
		return
	}
	missing := map[string]usageKey{}
	u.mu.Lock()
	for _, d := range deployments {
		for _, kind := range []usageKind{requests, tokensUsed} {
			if _, ok := u.get(d.ID, kind, now); !ok {
				missing[sharedUsageKey(d, kind, now)] = usageKey{d.ID, kind, unixMinute(now)}
			}
		}
	}
	u.mu.Unlock()
	if len(missing) == 0 {
		return
	}
	counts := u.shared.ReadUsage(ctx, slices.Sorted(maps.Keys(missing)), now)
	u.mu.Lock()
	defer u.mu.Unlock()
	for k, n := range counts {
		key, ok := missing[k]
		if !ok {
			continue
		}
		// one counted since the read is the instance's own, and stays
		if _, held := u.get(key.id, key.kind, now); !held {
			u.add(key.id, key.kind, n, now, args.usageTTL())
		}
	}
}

func overRPM(d llm.Deployment, limit, n float64) error {
	return &LimitError{
		StatusCode: http.StatusTooManyRequests, Type: "throttling_error",
		Message: fmt.Sprintf("Deployment %s of model group %s is at its rpm limit of %s requests this minute (%s counted).",
			d.ID, d.ModelName, number(limit), number(n)),
		RetryAfter: usageRetryAfter,
		cools:      true,
	}
}

// choose is usage-based routing's pick among the candidates: at random among those with the
// fewest tokens this minute, of those whose rpm and tpm leave room for the call. As LiteLLM filters
// (rpm + 1 >= limit), a deployment is left out one call short of its rpm: one of rpm N is picked N-1
// times a minute, or once with rpm 1, as it has no count before its first call. With none left, the
// call is refused for now, or for good when it alone is over every tpm limit of the group (all
// its deployments, the cooling ones included).
func (u *usage) choose(group string, candidates, all []llm.Deployment, inputTokens int, now time.Time, random func() float64) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	var lowest []int
	low := math.Inf(1)
	for i, d := range candidates {
		tpm, _ := u.get(d.ID, tokensUsed, now)
		if tpm+float64(inputTokens) > tpmLimit(d) {
			continue
		}
		if rpm, ok := u.get(d.ID, requests, now); ok && d.Routing.RPM != nil && rpm+1 >= *d.Routing.RPM {
			continue
		}
		switch {
		case tpm < low:
			low, lowest = tpm, []int{i}
		case tpm == low:
			lowest = append(lowest, i)
		}
	}
	if len(lowest) > 0 {
		return lowest[int(random()*float64(len(lowest)))], nil
	}
	largest := math.Inf(-1)
	for _, d := range all {
		largest = max(largest, tpmLimit(d))
	}
	if float64(inputTokens) > largest {
		return 0, &LimitError{
			StatusCode: http.StatusTooManyRequests, Type: "throttling_error",
			Message: fmt.Sprintf("No deployment of model group %s can take the request: it alone is estimated at %d input tokens, "+
				"over the largest tpm limit of %s in the group, so retrying cannot help. Send a smaller request or raise the deployment's tpm.",
				group, inputTokens, number(largest)),
			hopeless: true,
		}
	}
	return 0, &LimitError{
		StatusCode: http.StatusTooManyRequests, Type: "throttling_error",
		Message:    fmt.Sprintf("No deployment of model group %s has room for the request under its rpm and tpm limits this minute.", group),
		RetryAfter: usageRetryAfter,
	}
}

// tpmLimit is the deployment's tpm limit for usage-based routing: unset is none, 0 refuses
// everything.
func tpmLimit(d llm.Deployment) float64 {
	if d.Routing.TPM == nil {
		return math.Inf(1)
	}
	return *d.Routing.TPM
}

func number(f float64) string {
	if math.IsInf(f, 1) {
		return "inf"
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// LimitError is a 429 the router raises itself for usage-based routing's rpm and tpm limits.
type LimitError struct {
	hook.ProxyError
	// RetryAfter is the wait it asks the caller for; 0 for none.
	RetryAfter time.Duration
	// hopeless is a request over every tpm limit of its group: no retry serves it, a fallback may.
	hopeless bool
	// cools is a deployment's refusal at its rpm limit: it cools the deployment down as a
	// provider's 429 does, for the router's cooldown_time rather than the wait it asks for.
	cools bool
}

func (e *LimitError) Unwrap() error { return &e.ProxyError }

// RetryAfterHeader is the value of the wait it asks for, in whole seconds; "" for none.
func (e *LimitError) RetryAfterHeader() string {
	if e.RetryAfter <= 0 {
		return ""
	}
	return strconv.Itoa(int(math.Ceil(e.RetryAfter.Seconds())))
}
