package config

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"

	"go.yaml.in/yaml/v3"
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
	RoutingStrategy string `yaml:"routing_strategy"`
	// The numbers are kept as written, as LiteLLM's router keeps them (see lenient and strict).
	NumRetries             yaml.Node                       `yaml:"num_retries"`
	MaxFallbacks           yaml.Node                       `yaml:"max_fallbacks"`
	AllowedFails           yaml.Node                       `yaml:"allowed_fails"`
	CooldownTime           yaml.Node                       `yaml:"cooldown_time"`
	DisableCooldowns       Flag                            `yaml:"disable_cooldowns"`
	RetryAfter             yaml.Node                       `yaml:"retry_after"`
	Fallbacks              []any                           `yaml:"fallbacks"`
	DefaultFallbacks       []string                        `yaml:"default_fallbacks"`
	ContextWindowFallbacks []any                           `yaml:"context_window_fallbacks"`
	ContentPolicyFallbacks []any                           `yaml:"content_policy_fallbacks"`
	RetryPolicy            map[string]yaml.Node            `yaml:"retry_policy"`
	ModelGroupRetryPolicy  map[string]map[string]yaml.Node `yaml:"model_group_retry_policy"`
	AllowedFailsPolicy     map[string]yaml.Node            `yaml:"allowed_fails_policy"`
	// RoutingStrategyArgs tune latency- and usage-based routing.
	RoutingStrategyArgs RoutingStrategyArgs `yaml:"routing_strategy_args"`
	// DefaultMaxParallelRequests bounds the calls in flight of a deployment with no limit of its own.
	DefaultMaxParallelRequests yaml.Node `yaml:"default_max_parallel_requests"`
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
	TTL                 yaml.Node      `yaml:"ttl"`
	LowestLatencyBuffer yaml.Node      `yaml:"lowest_latency_buffer"`
	MaxLatencyListSize  yaml.Node      `yaml:"max_latency_list_size"`
	TTFTPercentile      yaml.Node      `yaml:"ttft_percentile"`
	Ignored             map[string]any `yaml:",inline"`
}

// args are the routing_strategy_args as the router's strategy reads them. A strategy refuses what it reads
// and cannot use; what it does not read it leaves out.
func (a RoutingStrategyArgs) args(strategy string) (router.StrategyArgs, error) {
	var out router.StrategyArgs
	var errs []error
	read := func(name string, n yaml.Node, whole, reads bool) (float64, bool) {
		if n.IsZero() {
			return 0, false
		}
		f, ok := strictFloat(&n)
		what := " is not a number"
		if whole {
			var i int
			i, ok = strictInt(&n)
			f, what = float64(i), " is not a whole number"
		}
		if !ok && reads {
			errs = append(errs, errors.New("router_settings.routing_strategy_args."+name+what))
		}
		return f, ok
	}
	latency, usage := strategy == router.LatencyBased, strategy == router.UsageBasedV2
	if f, ok := read("ttl", a.TTL, usage, latency || usage); ok {
		switch {
		case f >= 0:
			out.TTL = seconds(f)
		case latency || usage:
			errs = append(errs, errors.New("router_settings.routing_strategy_args.ttl is negative or not a number"))
		}
	}
	if f, ok := read("lowest_latency_buffer", a.LowestLatencyBuffer, false, latency); ok {
		out.LowestLatencyBuffer = f
	}
	if f, ok := read("max_latency_list_size", a.MaxLatencyListSize, true, latency); ok && (f >= 0 || latency) {
		out.MaxLatencyListSize = int(f)
	}
	if a.TTFTPercentile.Tag == "!!null" {
		return out, errors.Join(errs...)
	}
	if f, ok := read("ttft_percentile", a.TTFTPercentile, false, latency); ok {
		if f > 0 && f <= 1 {
			out.TTFTPercentile = f
		} else if latency {
			errs = append(errs, errors.New("router_settings.routing_strategy_args.ttft_percentile is not in (0, 1]"))
		}
	}
	return out, errors.Join(errs...)
}

// isSet reports whether a setting is written, and not as null.
func isSet(n *yaml.Node) bool { return !n.IsZero() && n.Tag != "!!null" }

// strictFloat is n as a pydantic float field reads it: a number, a boolean or a text that holds a number.
func strictFloat(n *yaml.Node) (float64, bool) {
	if n.Kind != yaml.ScalarNode {
		return 0, false
	}
	switch n.Tag {
	case "!!bool", "!!int", "!!float":
		var v any
		if n.Decode(&v) != nil {
			return 0, false
		}
		return number(v)
	case "!!str":
		return cost.PythonFloat(n.Value)
	}
	return 0, false
}

// wholeText is a text a pydantic int field reads: no exponent, and no fraction but zeros.
var wholeText = regexp.MustCompile(`^[+-]?[0-9]+(_[0-9]+)*(\.0+)?$`)

// strictInt is n as a pydantic int field reads it.
func strictInt(n *yaml.Node) (int, bool) {
	f, ok := strictFloat(n)
	if n.Tag == "!!str" && !wholeText.MatchString(strings.TrimSpace(n.Value)) {
		return 0, false
	}
	// up to 2^53 every whole number is a float64
	return int(f), ok && f == math.Trunc(f) && math.Abs(f) <= 1<<53
}

// lenient is n as LiteLLM's router reads the numbers it keeps as written: also a text that holds one.
func lenient(n *yaml.Node) (float64, bool) {
	if n.Tag == "!!binary" {
		b, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(n.Value), ""))
		if err != nil {
			return 0, false
		}
		return cost.PythonFloat(string(b))
	}
	return strictFloat(n)
}

// finite is lenient without nan and the infinities, which the router counts with no more than with a text.
func finite(n *yaml.Node) (float64, bool) {
	f, ok := lenient(n)
	return f, ok && !math.IsNaN(f) && !math.IsInf(f, 0)
}

// count is the first of the settings that is written, as a count; def when none is, or it is no number.
func count(name string, def int, settings ...*yaml.Node) int {
	for _, n := range settings {
		if isSet(n) {
			if f, ok := finite(n); ok {
				return clampCount(f)
			}
			notNumber(name)
			break
		}
	}
	return def
}

// notNumber says that a setting is not used. Its value is not shown: it may be a key written at the wrong place.
func notNumber(name string) {
	slog.Warn("a setting of the router is not a number: the default is used", "setting", name)
}

// clampCount is the whole part of f, from 0 to the most the router counts to.
func clampCount(f float64) int { return int(min(max(math.Trunc(f), 0), math.MaxUint32)) }

// Router are the router's settings: router_settings, then litellm_settings, then LiteLLM's defaults.
func (c *Config) Router() (router.Settings, error) {
	rs, ls := c.RouterSettings, c.LiteLLMSettings
	s := router.DefaultSettings()
	if rs.RoutingStrategy != "" {
		s.Strategy = rs.RoutingStrategy
	}
	s.NumRetries = count("num_retries", s.NumRetries, &rs.NumRetries, &ls.NumRetries)
	s.MaxFallbacks = count("max_fallbacks", s.MaxFallbacks, &rs.MaxFallbacks, &ls.MaxFallbacks)
	var errs []error
	if err := allowedFails(&s, &rs.AllowedFails, &ls.AllowedFails); err != nil {
		errs = append(errs, err)
	}
	if n := &rs.CooldownTime; n.Tag == "!!bool" {
		errs = append(errs, errors.New("router_settings.cooldown_time is not a number of seconds"))
	} else if f, ok := finite(n); ok && (f != 0 || n.Tag == "!!str") {
		// 0 is LiteLLM's default, not none (disable_cooldowns turns them off); a text of 0 is none
		s.CooldownTime = seconds(max(f, 0))
	} else if !ok && isSet(n) {
		notNumber("cooldown_time")
	}
	s.DisableCooldowns = bool(rs.DisableCooldowns)
	if n := &rs.DefaultMaxParallelRequests; isSet(n) {
		f, ok := strictFloat(n)
		if !ok || n.Tag == "!!str" {
			errs = append(errs, errors.New("router_settings.default_max_parallel_requests is not a number"))
		}
		// a limit of n.5 lets n+1 calls in, a negative one none, and 0, nan and inf are no limit
		if f < 0 {
			s.DefaultMaxParallelRequests = -1
		} else if !math.IsNaN(f) && !math.IsInf(f, 0) {
			s.DefaultMaxParallelRequests = clampCount(math.Ceil(f))
		}
	}
	if f, ok := finite(&rs.RetryAfter); ok {
		s.RetryAfter = seconds(f)
	} else if isSet(&rs.RetryAfter) {
		notNumber("retry_after")
	}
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
	args, err := rs.RoutingStrategyArgs.args(s.Strategy)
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
	if s.AllowedFailsPolicy, err = policy("allowed_fails_policy", rs.AllowedFailsPolicy, router.AllowedFailsFields()); err != nil {
		errs = append(errs, err)
	}
	p, err := policy("retry_policy", rs.RetryPolicy, router.RetryPolicyFields())
	if err != nil {
		errs = append(errs, err)
	}
	s.RetryPolicy = p
	for g, group := range rs.ModelGroupRetryPolicy {
		p, err := policy("model_group_retry_policy."+g, group, router.RetryPolicyFields())
		if err != nil {
			errs = append(errs, err)
		}
		if s.GroupRetryPolicy == nil {
			s.GroupRetryPolicy = map[string]router.RetryPolicy{}
		}
		s.GroupRetryPolicy[g] = p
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

// allowedFails sets the failures a deployment is allowed: router_settings', else litellm_settings'. LiteLLM
// counts failures by them when the router sets its own, and by litellm_settings' when what the router makes of
// it is not equal to it (_is_allowed_fails_set_on_router): 2 of 2.5, or 3 of "3".
func allowedFails(s *router.Settings, own, common *yaml.Node) error {
	s.AllowedFailsSet = isSet(own)
	if f, ok := finite(own); ok && isSet(own) {
		s.AllowedFails = clampCount(f)
		return nil
	}
	if s.AllowedFailsSet {
		notNumber("allowed_fails")
	}
	if !isSet(common) {
		return nil
	}
	f, ok := lenient(common)
	if text := common.Tag == "!!str"; !ok || text && (s.AllowedFailsSet || math.IsNaN(f) || math.IsInf(f, 0)) {
		return errors.New("litellm_settings.allowed_fails is not a number")
	} else if !math.IsNaN(f) {
		s.AllowedFails = clampCount(f)
		s.AllowedFailsSet = s.AllowedFailsSet || text || f != math.Trunc(f)
	}
	return nil
}

// policy reads a policy of counts by the names of its fields; a null one is not set.
func policy(name string, p map[string]yaml.Node, fields []string) (map[string]int, error) {
	if p == nil {
		return nil, nil
	}
	out := map[string]int{}
	for k, v := range p {
		if !slices.Contains(fields, k) {
			return nil, fmt.Errorf("router_settings.%s: a name%s is not a field of it (%s)", name, shown(k), strings.Join(fields, ", "))
		}
		if v.Tag == "!!null" {
			continue
		}
		n, ok := strictInt(&v)
		if !ok || n < 0 || n > math.MaxUint32 {
			return nil, fmt.Errorf("router_settings.%s.%s is not a count", name, k)
		}
		out[k] = n
	}
	return out, nil
}

// countsOf reads a policy of counts by field name (an allowed_fails_policy), refusing a field it
// does not have.
func countsOf(name string, v any, fields []string) (map[string]int, error) {
	if v == nil {
		return nil, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: expected a mapping of %s", name, strings.Join(fields, ", "))
	}
	out := map[string]int{}
	for k, raw := range m {
		if !slices.Contains(fields, k) {
			return nil, fmt.Errorf("%s: a name%s is not a field (%s)", name, shown(k), strings.Join(fields, ", "))
		}
		n, ok := number(raw)
		if !ok || n != math.Trunc(n) {
			return nil, fmt.Errorf("%s.%s is not a whole number", name, k)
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
				errs = append(errs, fmt.Errorf("%s is not a number", name))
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
			errs = append(errs, errors.New("order is not a whole number"))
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
		return cost.PythonFloat(n)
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
