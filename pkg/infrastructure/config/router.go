package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

// responsesAPICheck is the pre-call check that keeps a previous_response_id on its deployment.
const responsesAPICheck = "responses_api_deployment_check"

// unsupportedChecks are the pre-call checks of the settings the proxy does not run.
func (rs RouterSettings) unsupportedChecks() []string {
	var out []string
	for _, c := range rs.OptionalPreCallChecks {
		if c != responsesAPICheck {
			out = append(out, "router_settings.optional_pre_call_checks."+c)
		}
	}
	for group, checks := range rs.ModelGroupAffinityConfig {
		for _, c := range checks {
			if c != responsesAPICheck {
				out = append(out, "router_settings.model_group_affinity_config."+group+"."+c)
			}
		}
	}
	return out
}

// RouterSettings are the settings of the router (router_settings), LiteLLM's names.
type RouterSettings struct {
	RoutingStrategy        string                    `yaml:"routing_strategy"`
	NumRetries             *int                      `yaml:"num_retries"`
	MaxFallbacks           *int                      `yaml:"max_fallbacks"`
	AllowedFails           *int                      `yaml:"allowed_fails"`
	CooldownTime           Number                    `yaml:"cooldown_time"`
	DisableCooldowns       Flag                      `yaml:"disable_cooldowns"`
	RetryAfter             Number                    `yaml:"retry_after"`
	Fallbacks              []any                     `yaml:"fallbacks"`
	DefaultFallbacks       []string                  `yaml:"default_fallbacks"`
	ContextWindowFallbacks []any                     `yaml:"context_window_fallbacks"`
	ContentPolicyFallbacks []any                     `yaml:"content_policy_fallbacks"`
	RetryPolicy            map[string]int            `yaml:"retry_policy"`
	ModelGroupRetryPolicy  map[string]map[string]int `yaml:"model_group_retry_policy"`
	AllowedFailsPolicy     map[string]int            `yaml:"allowed_fails_policy"`
	// RoutingStrategyArgs tune latency- and usage-based routing.
	RoutingStrategyArgs RoutingStrategyArgs `yaml:"routing_strategy_args"`
	// DefaultMaxParallelRequests bounds the calls in flight of a deployment with no limit of its own.
	DefaultMaxParallelRequests *int `yaml:"default_max_parallel_requests"`
	// FallbackOnUnsupportedParams is LiteLLM's fallback_on_unsupported_params (default true).
	FallbackOnUnsupportedParams *bool `yaml:"fallback_on_unsupported_params"`
	// OptionalPreCallChecks are the router's pre-call checks; of LiteLLM's, the proxy runs
	// responses_api_deployment_check (see router.Settings.ResponsesAffinity).
	OptionalPreCallChecks []string `yaml:"optional_pre_call_checks"`
	// ModelGroupAffinityConfig are the affinity checks of a model group, in the group's place of
	// the router's.
	ModelGroupAffinityConfig map[string][]string `yaml:"model_group_affinity_config"`
	// The Redis the router shares its state through (see Config.Redis).
	RedisURL      string         `yaml:"redis_url"`
	RedisHost     string         `yaml:"redis_host"`
	RedisPort     any            `yaml:"redis_port"`
	RedisPassword string         `yaml:"redis_password"`
	RedisDB       any            `yaml:"redis_db"`
	CacheKwargs   map[string]any `yaml:"cache_kwargs"`
	Unsupported   map[string]any `yaml:",inline"`
}

// RoutingStrategyArgs are LiteLLM's RoutingArgs. Like LiteLLM, the proxy ignores any other key.
type RoutingStrategyArgs struct {
	TTL                 Number         `yaml:"ttl"`
	LowestLatencyBuffer Number         `yaml:"lowest_latency_buffer"`
	MaxLatencyListSize  int            `yaml:"max_latency_list_size"`
	TTFTPercentile      *float64       `yaml:"ttft_percentile"`
	Ignored             map[string]any `yaml:",inline"`
}

// args are the routing_strategy_args as the router reads them.
func (a RoutingStrategyArgs) args() (router.StrategyArgs, error) {
	out := router.StrategyArgs{
		TTL: seconds(a.TTL), LowestLatencyBuffer: float64(a.LowestLatencyBuffer), MaxLatencyListSize: a.MaxLatencyListSize,
	}
	if p := a.TTFTPercentile; p != nil {
		if *p <= 0 || *p > 1 {
			return out, fmt.Errorf("router_settings.routing_strategy_args.ttft_percentile %v is not in (0, 1]", *p)
		}
		out.TTFTPercentile = *p
	}
	return out, nil
}

// Router are the router's settings: router_settings, then litellm_settings, then LiteLLM's defaults.
func (c *Config) Router() (router.Settings, error) {
	rs, ls := c.RouterSettings, c.LiteLLMSettings
	s := router.DefaultSettings()
	if rs.RoutingStrategy != "" {
		s.Strategy = rs.RoutingStrategy
	}
	if n := firstSet(rs.NumRetries, ls.NumRetries); n != nil {
		s.NumRetries = *n
	}
	if n := firstSet(rs.MaxFallbacks, ls.MaxFallbacks); n != nil {
		s.MaxFallbacks = *n
	}
	// LiteLLM copies litellm_settings.allowed_fails into the router, but counts failures by it only
	// when the router sets its own (_is_allowed_fails_set_on_router)
	if n := firstSet(rs.AllowedFails, ls.AllowedFails); n != nil {
		s.AllowedFails = *n
	}
	s.AllowedFailsSet = rs.AllowedFails != nil
	// a cooldown_time of 0 is LiteLLM's default, not none (disable_cooldowns turns them off)
	if rs.CooldownTime > 0 {
		s.CooldownTime = seconds(rs.CooldownTime)
	}
	s.DisableCooldowns = bool(rs.DisableCooldowns)
	if n := rs.DefaultMaxParallelRequests; n != nil {
		s.DefaultMaxParallelRequests = *n
	}
	s.RetryAfter = seconds(rs.RetryAfter)
	if rs.FallbackOnUnsupportedParams != nil {
		s.FallbackOnUnsupportedParams = *rs.FallbackOnUnsupportedParams
	}
	s.ResponsesAffinity = slices.Contains(rs.OptionalPreCallChecks, responsesAPICheck)
	for group, checks := range rs.ModelGroupAffinityConfig {
		if s.GroupResponsesAffinity == nil {
			s.GroupResponsesAffinity = map[string]bool{}
		}
		s.GroupResponsesAffinity[group] = slices.Contains(checks, responsesAPICheck)
	}
	var errs []error
	args, err := rs.RoutingStrategyArgs.args()
	if err != nil {
		errs = append(errs, err)
	}
	s.StrategyArgs = args
	list := func(name string, vs ...[]any) router.FallbackList {
		for _, v := range vs {
			if v == nil {
				continue
			}
			l, err := router.ParseFallbacks(v)
			if err != nil {
				errs = append(errs, fmt.Errorf("router_settings.%s: %w", name, err))
			}
			return l
		}
		return router.FallbackList{}
	}
	s.Fallbacks = list("fallbacks", rs.Fallbacks, ls.Fallbacks).WithDefaults(*firstSet(&rs.DefaultFallbacks, &ls.DefaultFallbacks))
	s.ContextWindowFallbacks = list("context_window_fallbacks", rs.ContextWindowFallbacks, ls.ContextWindowFallbacks)
	s.ContentPolicyFallbacks = list("content_policy_fallbacks", rs.ContentPolicyFallbacks, ls.ContentPolicyFallbacks)
	if s.AllowedFailsPolicy, err = countsOf("router_settings.allowed_fails_policy", rs.AllowedFailsPolicy, router.AllowedFailsFields()); err != nil {
		errs = append(errs, err)
	}
	if err := checkRetryPolicy("retry_policy", rs.RetryPolicy); err != nil {
		errs = append(errs, err)
	}
	s.RetryPolicy = router.RetryPolicy(rs.RetryPolicy)
	for g, p := range rs.ModelGroupRetryPolicy {
		if err := checkRetryPolicy("model_group_retry_policy."+g, p); err != nil {
			errs = append(errs, err)
		}
		if s.GroupRetryPolicy == nil {
			s.GroupRetryPolicy = map[string]router.RetryPolicy{}
		}
		s.GroupRetryPolicy[g] = router.RetryPolicy(p)
	}
	return s, errors.Join(errs...)
}

func firstSet[T any](vs ...*T) *T {
	for _, v := range vs {
		if v != nil {
			return v
		}
	}
	return nil
}

// checkRetryPolicy refuses a field a retry policy does not have.
func checkRetryPolicy(name string, p map[string]int) error {
	fields := router.RetryPolicyFields()
	for k := range p {
		known := false
		for _, f := range fields {
			known = known || f == k
		}
		if !known {
			return fmt.Errorf("router_settings.%s: %q is not a retry policy field (%s)", name, k, strings.Join(fields, ", "))
		}
	}
	return nil
}

// countsOf reads a policy of counts by field name (an allowed_fails_policy), refusing a field it
// does not have.
func countsOf(name string, v any, fields []string) (map[string]int, error) {
	if v == nil {
		return nil, nil
	}
	var m map[string]any
	switch x := v.(type) {
	case map[string]int:
		if len(x) == 0 {
			return nil, nil
		}
		m = map[string]any{}
		for k, n := range x {
			m[k] = n
		}
	case map[string]any:
		m = x
	default:
		return nil, fmt.Errorf("%s: expected a mapping of %s", name, strings.Join(fields, ", "))
	}
	out := map[string]int{}
	for k, raw := range m {
		if !slices.Contains(fields, k) {
			return nil, fmt.Errorf("%s: %q is not a field (%s)", name, k, strings.Join(fields, ", "))
		}
		n, ok := number(raw)
		if !ok || n != math.Trunc(n) {
			return nil, fmt.Errorf("%s.%s: %v is not a whole number", name, k, raw)
		}
		out[k] = int(n)
	}
	return out, nil
}

// routing reads the deployment's routing from litellm_params and model_info.
func (m ModelEntry) routing() (llm.Routing, error) {
	var r llm.Routing
	var errs []error
	num := func(name string, vs ...any) (float64, bool) {
		for _, v := range vs {
			if v == nil {
				continue
			}
			f, ok := number(v)
			if !ok {
				errs = append(errs, fmt.Errorf("%s %v: not a number", name, v))
			}
			return f, ok
		}
		return 0, false
	}
	p, info := m.LiteLLMParams, m.ModelInfo
	r.Weight, _ = num("weight", p.Weight)
	if n, ok := num("rpm", p.RPM, info["rpm"]); ok {
		r.RPM = &n
	}
	if n, ok := num("tpm", p.TPM, info["tpm"]); ok {
		r.TPM = &n
	}
	if o, ok := num("order", p.Order, info["order"]); ok {
		if o != math.Trunc(o) {
			errs = append(errs, fmt.Errorf("order %v: not a whole number", o))
		}
		n := int(o)
		r.Order = &n
	}
	seconds := func(v any) *time.Duration {
		c, ok := num("cooldown_time", v)
		if !ok || c < 0 {
			return nil
		}
		d := time.Duration(c * float64(time.Second))
		return &d
	}
	r.CooldownTime, r.ParamsCooldownTime = seconds(info["cooldown_time"]), seconds(p.CooldownTime)
	if n, ok := num("num_retries", p.NumRetries); ok {
		r.NumRetries = intOf(n)
	}
	maxParallel, set := num("max_parallel_requests", p.MaxParallelRequests)
	r.MaxParallelRequests = parallelLimit(maxParallel, set, p.RPM, p.TPM)
	if n, ok := num("allowed_fails", info["allowed_fails"]); ok {
		r.AllowedFails = intOf(n)
	}
	if v, ok := info["allowed_fails_policy"]; ok && v != nil {
		policy, err := countsOf("model_info.allowed_fails_policy", v, router.AllowedFailsFields())
		if err != nil {
			errs = append(errs, err)
		}
		r.AllowedFailsPolicy = policy
	}
	return r, errors.Join(errs...)
}

// parallelLimit is LiteLLM's calculate_max_parallel_requests of litellm_params: the
// max_parallel_requests, else the rpm, else the tpm as tpm/1000*6 (1 instead of 0); nil when none is
// set. A limit of n.5 lets n+1 calls in, and a negative one none, as LiteLLM's comparison does.
func parallelLimit(maxParallel float64, set bool, rpm, tpm any) *int {
	limit := func(f float64) *int {
		if f < 0 {
			return new(-1)
		}
		return new(int(math.Ceil(f)))
	}
	if set {
		return limit(maxParallel)
	}
	// a bad rpm or tpm was reported as the deployment's weight
	if n, ok := number(rpm); ok && rpm != nil {
		return limit(n)
	}
	if n, ok := number(tpm); ok && tpm != nil {
		if limit := int(n / 1000 * 6); limit != 0 {
			return new(limit)
		}
		return new(1)
	}
	return nil
}

func intOf(f float64) *int {
	n := int(f)
	return &n
}

// number is a number of the configuration: a number, a boolean (0 or 1), or a string holding one.
func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	case bool:
		if n {
			return 1, true
		}
		return 0, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	}
	return 0, false
}

// uniqueIDs gives each deployment without model_info.id an id of its own: the model group's name
// when it is the group's only deployment (as before), else a hash of its parameters.
func uniqueIDs(entries []ModelEntry, deps []llm.Deployment, from []int) {
	size := map[string]int{}
	for _, d := range deps {
		size[d.ModelName]++
	}
	seen := map[string]int{}
	for i := range deps {
		e := entries[from[i]]
		if explicit, _ := e.ModelInfo["id"].(string); explicit != "" || size[deps[i].ModelName] == 1 {
			continue
		}
		b, _ := json.Marshal(e.LiteLLMParams)
		sum := sha256.Sum256(append([]byte(deps[i].ModelName+"\x00"), b...))
		id := hex.EncodeToString(sum[:])
		if n := seen[id]; n > 0 {
			deps[i].ID = id + "-" + strconv.Itoa(n)
		} else {
			deps[i].ID = id
		}
		deps[i].NamedByGroup = false
		seen[id]++
	}
}
