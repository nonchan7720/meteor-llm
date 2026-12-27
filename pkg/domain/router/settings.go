package router

import (
	"fmt"
	"net/http"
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
	LeastBusy     = "least-busy"
	LatencyBased  = "latency-based-routing"
	UsageBasedV2  = "usage-based-routing-v2"
)

// implemented are the strategies this router runs.
var implemented = []string{SimpleShuffle, LeastBusy, LatencyBased, UsageBasedV2}

// overridable are the strategies a request may name (LiteLLM's _OVERRIDABLE_ROUTING_STRATEGIES).
var overridable = []string{
	"simple-shuffle", "least-busy", "usage-based-routing", "usage-based-routing-v2", "latency-based-routing",
	"cost-based-routing",
}

// RequestStrategy is the strategy a request's routing_strategy picks its deployment by: "" for the
// router's own when the name is not one a request may override it with, as LiteLLM ignores it. A
// name LiteLLM would honour that this router does not run is an error.
func RequestStrategy(name string) (string, error) {
	switch {
	case !slices.Contains(overridable, name):
		return "", nil
	case !slices.Contains(implemented, name):
		return "", fmt.Errorf("routing_strategy %q is not supported; use one of %v", name, implemented)
	}
	return name, nil
}

// litellmStrategies are the strategies LiteLLM knows.
var litellmStrategies = []string{
	"simple-shuffle", "least-busy", "latency-based-routing", "cost-based-routing",
	"usage-based-routing-v2", "usage-based-routing", "provider-budget-routing", "lar1",
}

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
	// AllowedFails is how many failures a deployment takes in a cooldown window before it is
	// cooled down. LiteLLM counts them only when the router sets it (AllowedFailsSet) or an
	// allowed_fails_policy applies; else it cools down by the share of a minute's calls that failed.
	AllowedFails    int
	AllowedFailsSet bool
	// AllowedFailsPolicy is the allowed fails by the class of the failure (LiteLLM's
	// AllowedFailsPolicy, keyed by its field names: RateLimitErrorAllowedFails, ...).
	AllowedFailsPolicy map[string]int
	// CooldownTime is how long a deployment sits out after it is cooled down.
	CooldownTime time.Duration
	// DisableCooldowns turns cooldowns off.
	DisableCooldowns bool
	// RetryAfter is the least backoff before a retry on the same deployment.
	RetryAfter time.Duration
	// Fallbacks are the chains a failed call goes on to; ContextWindowFallbacks and
	// ContentPolicyFallbacks serve a request too long for the model and a refusal by its policy.
	Fallbacks, ContextWindowFallbacks, ContentPolicyFallbacks FallbackList
	// FallbackOnUnsupportedParams sends a provider's bad request (400, 413, 422) and a parameter the
	// provider does not take to the fallbacks; LiteLLM's default is true.
	FallbackOnUnsupportedParams bool
	// StrategyArgs tune latency- and usage-based routing (routing_strategy_args).
	StrategyArgs StrategyArgs
	// DefaultMaxParallelRequests bounds the calls in flight of a deployment that sets no limit of its
	// own; 0 for none.
	DefaultMaxParallelRequests int
	// RetryPolicy and GroupRetryPolicy (by model group, which replaces it) set the retries by
	// failure class.
	RetryPolicy      RetryPolicy
	GroupRetryPolicy map[string]RetryPolicy
	// ResponsesAffinity is LiteLLM's responses_api_deployment_check: a call that continues a
	// previous response stays on the deployment holding it while that is healthy. Without it the
	// call is routed as any other. GroupResponsesAffinity (model_group_affinity_config) sets it for a
	// group in the router's place.
	ResponsesAffinity      bool
	GroupResponsesAffinity map[string]bool
}

// StrategyArgs are routing_strategy_args: what latency- and usage-based routing read of them.
type StrategyArgs struct {
	// TTL is how long a group's latencies are kept, from their first sample (latency-based, an
	// hour by default), and how long a minute's usage counts are (usage-based, a minute by default).
	// 0 for the strategy's default.
	TTL time.Duration
	// LowestLatencyBuffer widens the band latency-based routing picks from at random: the
	// deployments within lowest*(1+buffer) of the lowest latency.
	LowestLatencyBuffer float64
	// MaxLatencyListSize is how many latest samples a deployment's latency averages; 0 for 10.
	MaxLatencyListSize int
	// TTFTPercentile, in (0, 1], ranks a streamed call's deployments by that percentile of their
	// times to first token instead of the mean; 0 for the mean.
	TTFTPercentile float64
}

// DefaultSettings are LiteLLM's defaults.
func DefaultSettings() Settings {
	return Settings{
		Strategy:     SimpleShuffle,
		NumRetries:   DefaultNumRetries,
		MaxFallbacks: DefaultMaxFallbacks,
		AllowedFails: DefaultAllowedFails,
		CooldownTime: DefaultCooldownTime,

		FallbackOnUnsupportedParams: true,
	}
}

// validate refuses a strategy this router does not run, and arguments out of range.
func (s Settings) validate() error {
	a := s.StrategyArgs
	switch {
	case a.TTL < 0:
		return fmt.Errorf("routing_strategy_args.ttl %v is negative", a.TTL)
	case a.MaxLatencyListSize < 0:
		return fmt.Errorf("routing_strategy_args.max_latency_list_size %d is negative", a.MaxLatencyListSize)
	case a.TTFTPercentile < 0 || a.TTFTPercentile > 1:
		return fmt.Errorf("routing_strategy_args.ttft_percentile %v is not in (0, 1]", a.TTFTPercentile)
	}
	switch {
	case s.Strategy == "" || slices.Contains(implemented, s.Strategy):
		return nil
	case slices.Contains(litellmStrategies, s.Strategy):
		return fmt.Errorf("router_settings.routing_strategy %q is not supported; use one of %v", s.Strategy, implemented)
	default:
		return fmt.Errorf("router_settings.routing_strategy %q is not a routing strategy; use one of %v", s.Strategy, implemented)
	}
}

// retryPolicyFields are RetryPolicy's fields by the failure class each covers.
var retryPolicyFields = map[string]string{
	"AuthenticationError":         "AuthenticationErrorRetries",
	"Timeout":                     "TimeoutErrorRetries",
	"RateLimitError":              "RateLimitErrorRetries",
	"ContentPolicyViolationError": "ContentPolicyViolationErrorRetries",
	"BadRequestError":             "BadRequestErrorRetries",
	"ServiceUnavailableError":     "ServiceUnavailableErrorRetries",
	"InternalServerError":         "InternalServerErrorRetries",
}

// retries is the policy's retries for f (get_num_retries_from_retry_policy): NotFoundErrorRetries
// for a 404, else the field of f's most specific class the policy sets, else DefaultRetries; ok
// false when the policy says nothing about f.
func (p RetryPolicy) retries(f Failure) (int, bool) {
	if p == nil {
		return 0, false
	}
	if n, ok := p["NotFoundErrorRetries"]; ok && f.Status == http.StatusNotFound {
		return n, true
	}
	for _, c := range f.classes() {
		if n, ok := p[retryPolicyFields[c]]; ok {
			return n, true
		}
	}
	n, ok := p["DefaultRetries"]
	return n, ok
}

// RetryPolicyFields are the field names a retry policy may set.
func RetryPolicyFields() []string {
	out := []string{"NotFoundErrorRetries", "DefaultRetries"}
	for _, f := range retryPolicyFields {
		out = append(out, f)
	}
	slices.Sort(out)
	return out
}

// allowedFailsFields are AllowedFailsPolicy's fields by the failure class each covers, in the order
// LiteLLM matches them (_core_get_allowed_fails_from_policy).
var allowedFailsFields = []struct{ class, field string }{
	{"AuthenticationError", "AuthenticationErrorAllowedFails"},
	{"Timeout", "TimeoutErrorAllowedFails"},
	{"RateLimitError", "RateLimitErrorAllowedFails"},
	{"ContentPolicyViolationError", "ContentPolicyViolationErrorAllowedFails"},
	{"BadRequestError", "BadRequestErrorAllowedFails"},
	{"InternalServerError", "InternalServerErrorAllowedFails"},
	{"ServiceUnavailableError", "ServiceUnavailableErrorAllowedFails"},
	{"BadGatewayError", "BadGatewayErrorAllowedFails"},
	{"NotFoundError", "NotFoundErrorAllowedFails"},
}

// deploymentAllowedFailsFields are the same fields in the order LiteLLM matches a deployment's own
// policy (_resolve_allowed_fails_from_policy): a content policy violation is a bad request, so it
// comes first.
var deploymentAllowedFailsFields = []struct{ class, field string }{
	{"ContentPolicyViolationError", "ContentPolicyViolationErrorAllowedFails"},
	{"BadRequestError", "BadRequestErrorAllowedFails"},
	{"AuthenticationError", "AuthenticationErrorAllowedFails"},
	{"Timeout", "TimeoutErrorAllowedFails"},
	{"RateLimitError", "RateLimitErrorAllowedFails"},
	{"InternalServerError", "InternalServerErrorAllowedFails"},
	{"ServiceUnavailableError", "ServiceUnavailableErrorAllowedFails"},
	{"BadGatewayError", "BadGatewayErrorAllowedFails"},
	{"NotFoundError", "NotFoundErrorAllowedFails"},
}

// allowedFails is the first field of fields the policy sets whose class f is of.
func allowedFails(policy map[string]int, fields []struct{ class, field string }, f Failure) (int, bool) {
	for _, x := range fields {
		if n, ok := policy[x.field]; ok && f.is(x.class) {
			return n, true
		}
	}
	return 0, false
}

// AllowedFailsFields are the field names an allowed_fails_policy may set.
func AllowedFailsFields() []string {
	out := make([]string, 0, len(allowedFailsFields))
	for _, x := range allowedFailsFields {
		out = append(out, x.field)
	}
	return out
}
