package router

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// Remaining is what a model group has left of its limits this minute, which LiteLLM's proxy answers
// with as x-ratelimit-* headers (its router core's remaining usage); a limit the group has none of is
// nil.
type Remaining struct {
	Tokens, Requests *Limit
}

// Limit is a group's limit, the sum of its deployments', and what is left of it: less than nothing
// once it is passed, which a deployment's limits alone do not prevent.
type Limit struct {
	Limit, Left float64
}

// Aside is a call counted aside of the router's own (see CountAside).
type Aside struct {
	r      *Router
	d      llm.Deployment
	counts *inOrder
	// tokens are those of a stream, to count when it ends
	tokens int
	stream bool
}

// Remaining is what the group has left, this call counted.
func (a Aside) Remaining(ctx context.Context, group string) Remaining {
	return a.r.remaining(ctx, group, a.counts)
}

// End counts the tokens of a stream; nothing more of any other call.
func (a Aside) End(ctx context.Context) {
	if a.stream {
		a.r.countServed(ctx, a.counts, a.d, a.tokens, 0)
	}
}

// Remaining is what the group has left, with what was counted of the call so far.
func (r Result) Remaining(ctx context.Context, group string) Remaining {
	if r.router == nil {
		return Remaining{}
	}
	return r.router.remaining(ctx, group, &r.walk.counts)
}

func (r *Router) remaining(ctx context.Context, group string, counts *inOrder) Remaining {
	deployments := r.groups[group]
	out := Remaining{Tokens: groupLimit(deployments, tokensUsed), Requests: groupLimit(deployments, requests)}
	if out.Tokens == nil && out.Requests == nil {
		return Remaining{}
	}
	shared, _ := r.state.(routerUsage)
	if shared != nil {
		// the shared total the call's own counts bring back is part of what is left
		counts.wait(ctx, r.usage.background)
	}
	now := r.now()
	r.counts.refresh(ctx, shared, deployments, now)
	for kind, l := range map[usageKind]*Limit{tokensUsed: out.Tokens, requests: out.Requests} {
		if l != nil {
			l.Left = l.Limit - r.counts.used(deployments, kind, now)
		}
	}
	return out
}

// groupLimit is the sum of the deployments' limits, those that have none left out; nil when none has.
func groupLimit(deployments []llm.Deployment, kind usageKind) *Limit {
	var out *Limit
	for _, d := range deployments {
		if limit := limitOf(d, kind); limit != nil {
			if out == nil {
				out = &Limit{}
			}
			out.Limit += *limit
		}
	}
	return out
}

// limitOf is the limit LiteLLM reports of the deployment: its own, else the one it shares.
func limitOf(d llm.Deployment, kind usageKind) *float64 {
	own, shared := d.Routing.RPM, d.Routing.SharedRPM
	if kind == tokensUsed {
		own, shared = d.Routing.TPM, d.Routing.SharedTPM
	}
	if own != nil {
		return own
	}
	return shared
}

// minuteCounts are the router-wide usage of the deployments this minute, as this instance knows it:
// the shared total as of its last count, or as it once read it, and what it counted since. LiteLLM
// reads its process's count first too, and the shared one of a deployment it has counted nothing of.
type minuteCounts struct {
	mu     sync.Mutex
	counts map[usageKey]*minuteCount
	minute int64
}

type minuteCount struct {
	total float64
	// pending is what is on its way to the shared count
	pending float64
}

func newMinuteCounts() *minuteCounts { return &minuteCounts{counts: map[usageKey]*minuteCount{}} }

// of is the count of the key, a new one when there is none; the caller holds mu.
func (m *minuteCounts) of(key usageKey) *minuteCount {
	if key.minute > m.minute {
		// a count of the last minute may still be on its way
		m.minute = key.minute
		maps.DeleteFunc(m.counts, func(k usageKey, _ *minuteCount) bool { return k.minute < key.minute-1 })
	}
	c := m.counts[key]
	if c == nil {
		c = &minuteCount{}
		m.counts[key] = c
	}
	return c
}

// add counts n.
func (m *minuteCounts) add(key usageKey, n float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.of(key).pending += n
}

// settle takes the shared total that n was added to, in place of what was known as LiteLLM does;
// without one, n stays this instance's own.
func (m *minuteCounts) settle(key usageKey, n float64, total *float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.of(key)
	c.pending -= n
	if total == nil {
		c.total += n
		return
	}
	c.total = *total
}

// refresh reads the shared counts of the deployments this instance has none of.
func (m *minuteCounts) refresh(ctx context.Context, shared routerUsage, deployments []llm.Deployment, now time.Time) {
	if shared == nil {
		return
	}
	missing := map[string]usageKey{}
	m.mu.Lock()
	for _, d := range deployments {
		for _, kind := range []usageKind{requests, tokensUsed} {
			key := usageKey{d.ID, kind, unixMinute(now)}
			if m.counts[key] == nil {
				missing[routerUsageKey(d, kind, now)] = key
			}
		}
	}
	m.mu.Unlock()
	if len(missing) == 0 {
		return
	}
	read := shared.ReadUsage(ctx, slices.Sorted(maps.Keys(missing)), now)
	m.mu.Lock()
	defer m.mu.Unlock()
	for name, n := range read {
		if key, ok := missing[name]; ok && m.counts[key] == nil {
			m.of(key).total = n
		}
	}
}

func (m *minuteCounts) used(deployments []llm.Deployment, kind usageKind, now time.Time) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var sum float64
	for _, d := range deployments {
		if c := m.counts[usageKey{d.ID, kind, unixMinute(now)}]; c != nil {
			sum += c.total + c.pending
		}
	}
	return sum
}

// wait returns once what was added so far is written, or ctx ends.
func (q *inOrder) wait(ctx context.Context, background func(func())) {
	q.mu.Lock()
	idle := !q.running
	q.mu.Unlock()
	if idle {
		return
	}
	done := make(chan struct{})
	q.add(background, func() { close(done) })
	select {
	case <-done:
	case <-ctx.Done():
	}
}
