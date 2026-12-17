package router

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// LiteLLM's defaults.
const (
	DefaultNumRetries   = 2
	DefaultMaxFallbacks = 5
	DefaultAllowedFails = 3
	DefaultCooldownTime = 5 * time.Second
)

// Strategies are the routing strategies a configuration may name.
const (
	SimpleShuffle = "simple-shuffle"
)

// implemented are the strategies this router runs.
var implemented = []string{SimpleShuffle}

// litellmStrategies are the strategies LiteLLM knows.
var litellmStrategies = []string{
	"simple-shuffle", "least-busy", "latency-based-routing", "cost-based-routing",
	"usage-based-routing-v2", "usage-based-routing", "provider-budget-routing", "lar1",
}

// Target is where a fallback goes: a model group, and the request parameters the hop overrides.
type Target struct {
	Group  string
	Params map[string]any
	// order, when set, is a priority tier of the failed group itself.
	order *int
}

// Fallbacks are fallback chains by model group; "*" is the chain of any group without its own.
type Fallbacks map[string][]Target

// Generic is the key of the fallbacks of every group.
const Generic = "*"

// RetryPolicy is the number of retries by the class of the failure (LiteLLM's RetryPolicy, keyed by
// its field names: BadRequestErrorRetries, ..., DefaultRetries).
type RetryPolicy map[string]int

// Settings are the router's settings (router_settings, and litellm_settings where LiteLLM reads them).
type Settings struct {
	// Strategy is the routing strategy; empty for simple-shuffle.
	Strategy string
	// NumRetries is how many times a failed call is retried within its group.
	NumRetries int
	// MaxFallbacks bounds the fallback hops of a call.
	MaxFallbacks int
	// AllowedFails is how many failures a deployment takes before it is cooled down. Only when
	// AllowedFailsSet does a deployment count them: LiteLLM otherwise cools down by failure ratio.
	AllowedFails    int
	AllowedFailsSet bool
	// CooldownTime is how long a deployment sits out after it is cooled down.
	CooldownTime time.Duration
	// DisableCooldowns turns cooldowns off.
	DisableCooldowns bool
	// RetryAfter is the least backoff before a retry on the same deployment.
	RetryAfter time.Duration
	// Fallbacks are the chains a failed call goes on to; ContextWindowFallbacks and
	// ContentPolicyFallbacks serve a request too long for the model and a refusal by its policy.
	Fallbacks, ContextWindowFallbacks, ContentPolicyFallbacks Fallbacks
	// RetryPolicy and GroupRetryPolicy (by model group, which wins) set the retries by failure class.
	RetryPolicy      RetryPolicy
	GroupRetryPolicy map[string]RetryPolicy
}

// DefaultSettings are LiteLLM's defaults.
func DefaultSettings() Settings {
	return Settings{
		Strategy:     SimpleShuffle,
		NumRetries:   DefaultNumRetries,
		MaxFallbacks: DefaultMaxFallbacks,
		AllowedFails: DefaultAllowedFails,
		CooldownTime: DefaultCooldownTime,
	}
}

// validate refuses a strategy this router does not run.
func (s Settings) validate() error {
	switch {
	case s.Strategy == "" || slices.Contains(implemented, s.Strategy):
		return nil
	case slices.Contains(litellmStrategies, s.Strategy):
		return fmt.Errorf("router_settings.routing_strategy %q is not supported; use one of %v", s.Strategy, implemented)
	default:
		return fmt.Errorf("router_settings.routing_strategy %q is not a routing strategy; use one of %v", s.Strategy, implemented)
	}
}

// retryPolicyFields are RetryPolicy's fields by the failure classes they cover, in LiteLLM's order of
// precedence.
var retryPolicyFields = []struct{ field, class string }{
	{"AuthenticationErrorRetries", "AuthenticationError"},
	{"TimeoutErrorRetries", "Timeout"},
	{"RateLimitErrorRetries", "RateLimitError"},
	{"ContentPolicyViolationErrorRetries", "ContentPolicyViolationError"},
	{"BadRequestErrorRetries", "BadRequestError"},
	{"ServiceUnavailableErrorRetries", "ServiceUnavailableError"},
	{"InternalServerErrorRetries", "InternalServerError"},
}

// retries is the policy's retries for f, ok false when the policy says nothing about it.
func (p RetryPolicy) retries(f Failure) (int, bool) {
	if p == nil {
		return 0, false
	}
	if f.Status == 404 {
		n, ok := p["NotFoundErrorRetries"]
		return n, ok
	}
	for _, rf := range retryPolicyFields {
		if f.is(rf.class) {
			if n, ok := p[rf.field]; ok {
				return n, true
			}
			break
		}
	}
	n, ok := p["DefaultRetries"]
	return n, ok
}

// RetryPolicyFields are the field names a retry policy may set.
func RetryPolicyFields() []string {
	out := []string{"NotFoundErrorRetries", "DefaultRetries"}
	for _, rf := range retryPolicyFields {
		out = append(out, rf.field)
	}
	return out
}

// ParseTarget reads a fallback target as LiteLLM writes one: a model group, or {"model": group,
// ...the request parameters the hop overrides}.
func ParseTarget(t any) (Target, error) {
	switch v := t.(type) {
	case string:
		return Target{Group: v}, nil
	case map[string]any:
		group, _ := v["model"].(string)
		if group == "" {
			return Target{}, errors.New("a fallback given as an object needs model")
		}
		params := map[string]any{}
		for k, x := range v {
			if k != "model" {
				params[k] = x
			}
		}
		return Target{Group: group, Params: params}, nil
	}
	return Target{}, errors.New("expected a model group or {model: ..., parameters}")
}
