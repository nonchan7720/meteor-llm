package router

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"sync"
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
// them (LiteLLM's {id}:{model}:rpm|tpm:{HH-MM} counters).
type usage struct {
	mu       sync.Mutex
	counters map[usageKey]*usageCounter
}

type usageKind int

const (
	requests usageKind = iota
	tokensUsed
)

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

func newUsage() *usage { return &usage{counters: map[usageKey]*usageCounter{}} }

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
func (u *usage) served(id string, tokens int, now time.Time, args StrategyArgs) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.add(id, tokensUsed, float64(tokens), now, args.usageTTL())
}

// admit counts a request to the deployment this minute, or refuses it when the deployment is at its
// rpm (LiteLLM's pre-call check, which runs once the deployment's slot is taken).
func (u *usage) admit(d llm.Deployment, now time.Time, args StrategyArgs) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	limit := d.Routing.RPM
	if n, ok := u.get(d.ID, requests, now); ok && limit != nil && n >= *limit {
		return overRPM(d, *limit, n)
	}
	n := u.add(d.ID, requests, 1, now, args.usageTTL())
	if limit != nil && n > *limit {
		return overRPM(d, *limit, n)
	}
	return nil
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
// fewest tokens this minute, of those whose rpm and tpm leave room for the call. With none, the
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
		if rpm, ok := u.get(d.ID, requests, now); ok && d.Routing.RPM != nil && rpm+1 > *d.Routing.RPM {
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
