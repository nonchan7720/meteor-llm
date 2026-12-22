package config_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
)

// An auto_router/complexity_router deployment keeps its router's config, numbers as JSON reads
// them, with the classifier's TypeSafe connection resolved from the environment.
func TestComplexityRouterDeployment(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "ts-env")
	t.Setenv("TYPESAFE_API_BASE", "https://jev.example")
	cfg, err := config.Parse([]byte(`model_list:
  - {model_name: small, litellm_params: {model: openai/gpt-4o-mini, api_key: k}, model_info: {max_output_tokens: 2048, max_input_tokens: 9000}}
  - model_name: smart
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_default_model: small
      complexity_router_config:
        classifier_type: jev
        opensource_classifier_config: {timeout_ms: 1500}
        context_compaction: false
        tiers: {SIMPLE: small, MEDIUM: small}
`))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	if d := ds[0]; *d.MaxOutputTokens != 2048 || *d.MaxInputTokens != 9000 {
		t.Errorf("limits %v %v", d.MaxInputTokens, d.MaxOutputTokens)
	}
	d := ds[1]
	if d.Provider != llm.ProviderAutoRouter || d.UpstreamModel != "complexity_router" || d.ComplexityRouter == nil ||
		d.ComplexityRouter.DefaultModel != "small" {
		t.Fatalf("deployment %+v", d)
	}
	jev, _ := d.ComplexityRouter.Config["opensource_classifier_config"].(map[string]any)
	if jev["api_key"] != "ts-env" || jev["api_base"] != "https://jev.example" || jev["timeout_ms"] != json.Number("1500") {
		t.Errorf("classifier config %v", jev)
	}
	if d.Serves("acompletion") {
		t.Error("the router's deployment takes calls")
	}
}

// A router LiteLLM would not build is refused when the config is loaded.
func TestComplexityRouterDeploymentRefused(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "")
	for name, tc := range map[string]struct{ params, want string }{
		"no key":        {`{classifier_type: jev, opensource_classifier_config: {}, context_compaction: false, tiers: {SIMPLE: a}}`, "TYPESAFE_API_KEY is required"},
		"compaction":    {`{classifier_type: jev, opensource_classifier_config: {api_key: k}, tiers: {SIMPLE: a}, context_compaction: true}`, "context_compaction"},
		"bad threshold": {`{tiers: {SIMPLE: a}, tier_boundaries: {simple_medium: "x"}}`, "tier_boundaries"},
	} {
		cfg, err := config.Parse([]byte("model_list:\n  - {model_name: a, litellm_params: {model: openai/x, api_key: k}}\n" +
			"  - {model_name: s, litellm_params: {model: auto_router/complexity_router, complexity_router_config: " + tc.params + "}}\n"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cfg.Deployments(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	cfg, err := config.Parse([]byte("model_list:\n  - {model_name: s, litellm_params: {model: auto_router/semantic_router}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Deployments(); err == nil || !strings.Contains(err.Error(), "auto_router/complexity_router") {
		t.Errorf("semantic router: %v", err)
	}
}
