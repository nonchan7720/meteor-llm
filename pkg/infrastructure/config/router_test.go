package config_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
)

func TestRouterSettings(t *testing.T) {
	t.Parallel()
	cfg := load(t, `
model_list:
  - model_name: g
    litellm_params: {model: openai/a, weight: 2, order: "1", num_retries: 4, cooldown_time: 0}
    model_info: {id: g-a, allowed_fails: 1}
  - model_name: g
    litellm_params: {model: openai/b, rpm: 60}
    model_info: {order: 2, tpm: 1000}
  - model_name: g
    litellm_params: {model: openai/b, rpm: 60}
litellm_settings:
  num_retries: 1
  default_fallbacks: ["backup"]
router_settings:
  num_retries: 3
  allowed_fails: 2
  cooldown_time: 30
  retry_after: 1.5
  fallbacks: [{"g": ["x", {"model": "y", "temperature": 0}]}, "any"]
  context_window_fallbacks: [{"g": ["big"]}]
  retry_policy: {RateLimitErrorRetries: 5}
  model_group_retry_policy: {g: {DefaultRetries: 0}}
`)
	s, err := cfg.Router()
	if err != nil {
		t.Fatal(err)
	}
	if s.NumRetries != 3 || s.AllowedFails != 2 || !s.AllowedFailsSet || s.CooldownTime != 30*time.Second || s.RetryAfter != 1500*time.Millisecond {
		t.Errorf("%+v", s)
	}
	if g, _ := s.Fallbacks.Lookup("g"); len(g) != 2 || g[0].Group != "x" || g[1].Group != "y" || g[1].Params["temperature"] != 0 {
		t.Errorf("fallbacks of g: %+v", g)
	}
	// a bare name is the chain of every group, before "*" (where default_fallbacks go)
	if other, _ := s.Fallbacks.Lookup("other"); len(other) != 1 || other[0].Group != "any" {
		t.Errorf("fallbacks of other: %+v", other)
	}
	if cw, _ := s.ContextWindowFallbacks.Lookup("g"); cw[0].Group != "big" || s.RetryPolicy["RateLimitErrorRetries"] != 5 || s.GroupRetryPolicy["g"]["DefaultRetries"] != 0 {
		t.Errorf("%+v", s)
	}
	deps, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := deps[0].Routing, deps[1].Routing, deps[2].Routing
	if a.Weight != 2 || *a.Order != 1 || *a.NumRetries != 4 || *a.ParamsCooldownTime != 0 || a.CooldownTime != nil || *a.AllowedFails != 1 {
		t.Errorf("a: %+v", a)
	}
	if *b.RPM != 60 || *b.TPM != 1000 || *b.Order != 2 || b.CooldownTime != nil {
		t.Errorf("b: %+v", b)
	}
	if *c.RPM != 60 || c.TPM != nil || c.Order != nil || c.NumRetries != nil {
		t.Errorf("c: %+v", c)
	}
	// deployments with the same parameters share the id their hash gives
	if deps[0].ID != "g-a" || deps[1].ID != deps[2].ID || deps[1].ID == "g" {
		t.Errorf("ids %q %q %q", deps[0].ID, deps[1].ID, deps[2].ID)
	}
}

func TestRouterSettingsDefaults(t *testing.T) {
	t.Parallel()
	cfg := load(t, "model_list: []\nrouter_settings: {cooldown_time: 0}\n")
	s, err := cfg.Router()
	if err != nil || s.NumRetries != 2 || s.MaxFallbacks != 5 || s.AllowedFails != 3 || s.AllowedFailsSet || s.CooldownTime != 5*time.Second {
		t.Errorf("%+v %v", s, err)
	}
}

// default_fallbacks replace a "*" entry, as LiteLLM folds them into fallbacks; litellm_settings
// lend allowed_fails and the error fallbacks, but only the router's allowed_fails counts failures.
func TestRouterSettingsFromLiteLLMSettings(t *testing.T) {
	t.Parallel()
	cfg := load(t, `
model_list: []
litellm_settings:
  allowed_fails: 5
  context_window_fallbacks: [{g: [big]}]
  content_policy_fallbacks: [{g: [safe]}]
router_settings:
  fallbacks: [{"*": [x]}]
  default_fallbacks: [y]
  allowed_fails_policy: {RateLimitErrorAllowedFails: 2}
  fallback_on_unsupported_params: false
`)
	s, err := cfg.Router()
	if err != nil {
		t.Fatal(err)
	}
	if any, _ := s.Fallbacks.Lookup("g"); len(any) != 1 || any[0].Group != "y" {
		t.Errorf("generic fallbacks %+v, want default_fallbacks only", any)
	}
	if s.AllowedFails != 5 || s.AllowedFailsSet {
		t.Errorf("allowed_fails %d set %v, want 5 not set", s.AllowedFails, s.AllowedFailsSet)
	}
	cw, _ := s.ContextWindowFallbacks.Lookup("g")
	cp, _ := s.ContentPolicyFallbacks.Lookup("g")
	if len(cw) != 1 || len(cp) != 1 || s.AllowedFailsPolicy["RateLimitErrorAllowedFails"] != 2 || s.FallbackOnUnsupportedParams {
		t.Errorf("%+v", s)
	}
}

// routing_strategy_args are read as LiteLLM's RoutingArgs, ignoring the keys they do not have.
func TestRoutingStrategyArgs(t *testing.T) {
	t.Parallel()
	cfg := load(t, `
model_list: []
router_settings:
  routing_strategy: latency-based-routing
  routing_strategy_args: {ttl: 30, lowest_latency_buffer: 0.5, max_latency_list_size: 4, ttft_percentile: 0.9, other: 1}
`)
	s, err := cfg.Router()
	if err != nil {
		t.Fatal(err)
	}
	want := router.StrategyArgs{TTL: 30 * time.Second, LowestLatencyBuffer: 0.5, MaxLatencyListSize: 4, TTFTPercentile: 0.9}
	if s.StrategyArgs != want {
		t.Errorf("%+v, want %+v", s.StrategyArgs, want)
	}
	if keys := cfg.UnsupportedKeys(); len(keys) != 0 {
		t.Errorf("unsupported %v", keys)
	}
	for _, p := range []string{"0", "1.5", "-1"} {
		_, err := load(t, "model_list: []\nrouter_settings: {routing_strategy_args: {ttft_percentile: "+p+"}}\n").Router()
		if err == nil || !strings.Contains(err.Error(), "ttft_percentile") {
			t.Errorf("ttft_percentile %s: %v", p, err)
		}
	}
}

func TestRouterSettingsErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ yaml, want string }{
		{"router_settings: {retry_policy: {Bogus: 1}}", "not a retry policy field"},
		{"router_settings: {fallbacks: [{g: x}]}", "expected a list"},
		{"router_settings: {fallbacks: [{g: [x], h: [y]}]}", "must map one model group"},
		{"router_settings: {allowed_fails_policy: {Bogus: 1}}", "not a field"},
	} {
		_, err := load(t, "model_list: []\n"+tc.yaml+"\n").Router()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.yaml, err, tc.want)
		}
	}
	cfg := load(t, "model_list: [{model_name: g, litellm_params: {model: openai/a, weight: heavy}}]\n")
	if _, err := cfg.Deployments(); err == nil || !strings.Contains(err.Error(), "weight") {
		t.Errorf("weight heavy: %v", err)
	}
}

func load(t *testing.T, body string) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// A deployment's limit of calls in flight is LiteLLM's: max_parallel_requests, else litellm_params'
// rpm, else its tpm as tpm/1000*6 (at least 1); model_info's rpm and tpm do not count.
func TestMaxParallelRequestsFromParams(t *testing.T) {
	t.Parallel()
	cfg := load(t, `
model_list:
  - {model_name: g, litellm_params: {model: openai/a, max_parallel_requests: 3, rpm: 10}}
  - {model_name: g, litellm_params: {model: openai/b, rpm: 2.5, tpm: 1000}}
  - {model_name: g, litellm_params: {model: openai/c, tpm: 100}}
  - {model_name: g, litellm_params: {model: openai/d, tpm: 2000}}
  - {model_name: g, litellm_params: {model: openai/e, rpm: 0}}
  - {model_name: g, litellm_params: {model: openai/f}, model_info: {rpm: 5}}
  - {model_name: g, litellm_params: {model: openai/g, max_parallel_requests: -2}}
  - {model_name: g, litellm_params: {model: openai/h, tpm: -2000}}
router_settings:
  default_max_parallel_requests: 4
`)
	s, err := cfg.Router()
	if err != nil || s.DefaultMaxParallelRequests != 4 {
		t.Fatalf("%+v %v", s, err)
	}
	deps, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []*int{new(3), new(3), new(1), new(12), new(0), nil, new(-1), new(-12)} {
		got := deps[i].Routing.MaxParallelRequests
		if (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Errorf("%s: %v, want %v", deps[i].UpstreamModel, got, want)
		}
	}
}

// The limits a model_info sets are those of every deployment of the same litellm_params.model that sets
// none, the last one that sets them winning, as LiteLLM registers model_info under the model's name.
func TestSharedLimits(t *testing.T) {
	t.Parallel()
	cfg := load(t, `
model_list:
  - {model_name: first, litellm_params: {model: openai/a}, model_info: {tpm: 1}}
  - {model_name: last, litellm_params: {model: openai/a}, model_info: {tpm: 2}}
  - {model_name: rpm, litellm_params: {model: openai/responses/a}, model_info: {rpm: 0, tpm: null}}
  - {model_name: none, litellm_params: {model: openai/a}}
  - {model_name: params, litellm_params: {model: openai/b, tpm: 5}}
  - {model_name: other, litellm_params: {model: openai/b}}
  - {model_name: azure, litellm_params: {model: azure/a, api_base: "https://a.example", api_key: k}}
`)
	deps, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	text := func(f *float64) string {
		if f == nil {
			return "-"
		}
		return fmt.Sprint(*f)
	}
	for i, want := range []string{"1 - 2 0", "2 - 2 0", "- 0 2 0", "- - 2 0", "5 - - -", "- - - -", "- - - -"} {
		r := deps[i].Routing
		if got := strings.Join([]string{text(r.TPM), text(r.RPM), text(r.SharedTPM), text(r.SharedRPM)}, " "); got != want {
			t.Errorf("%s: %s, want %s", deps[i].ModelName, got, want)
		}
	}
}
