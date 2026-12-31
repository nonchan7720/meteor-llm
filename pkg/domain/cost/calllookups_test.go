package cost

import (
	"encoding/json"
	"testing"
)

func TestRuntimeLookup(t *testing.T) {
	t.Parallel()
	for model, want := range map[string]bool{
		"ollama/llama3": true, "ollama_chat/x": true, "lemonade/x": true, "ollama": true,
		"openai/ollama/x": false, "llama3": false, "": false, "Ollama/x": false,
	} {
		if got := RuntimeLookup(model); got != want {
			t.Errorf("RuntimeLookup(%q) = %v", model, got)
		}
	}
}

func TestInheritsRates(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name              string
		prices, modelInfo map[string]any
		want              bool
	}{
		{"none", nil, nil, false},
		{"input", map[string]any{"input_cost_per_token": 0.0}, nil, true},
		{"output", map[string]any{"output_cost_per_token": 1e-6}, nil, true},
		{"cache only", map[string]any{"cache_read_input_token_cost": 1e-6}, nil, false},
		{"off-peak", nil, map[string]any{"off_peak_pricing": map[string]any{"x": 1}}, true},
		{"off-peak empty", nil, map[string]any{"off_peak_pricing": map[string]any{}}, false},
		{"off-peak per second", map[string]any{"input_cost_per_second": 1e-6}, map[string]any{"off_peak_pricing": map[string]any{"x": 1}}, false},
		{"off-peak tiers", nil, map[string]any{"off_peak_pricing": true, "tiered_pricing": []any{map[string]any{"output_cost_per_token": 1.0}}}, false},
		{"tiers without output", nil, map[string]any{"tiered_pricing": []any{map[string]any{"input_cost_per_token": 1.0}}}, true},
		{"tiers with output", nil, map[string]any{"tiered_pricing": []any{map[string]any{"output_cost_per_token": nil}}}, false},
		{"no tiers", nil, map[string]any{"tiered_pricing": []any{}}, false},
	}
	for _, c := range cases {
		if got := InheritsRates(c.prices, c.modelInfo); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestSetOutputLimit(t *testing.T) {
	t.Parallel()
	m := Default().With(map[string]map[string]any{
		"my-ft":              {"litellm_provider": "openai", "max_output_tokens": json.Number("4096")},
		"azure/my-deploy":    {"litellm_provider": "azure", "max_output_tokens": json.Number("100")},
		"no-limit":           {"litellm_provider": "openai"},
		"gpt-4o":             {"max_output_tokens": json.Number("50")},
		"anthropic.my-model": {"litellm_provider": "bedrock_converse", "max_output_tokens": json.Number("7")},
	})
	for _, c := range []struct {
		provider, model string
		want            int
	}{
		{"openai", "openai/my-ft", 4096}, {"openai", "my-ft", 4096}, {"openai", "openai/gpt-4o", 50},
		{"azure", "azure/my-deploy", 100}, {"bedrock", "bedrock/converse/us.anthropic.my-model", 7},
		{"azure", "azure/my-ft", 0}, {"openai", "openai/no-limit", 0}, {"openai", "openai/gpt-4o-mini", 0}, {"openai", "openai/none", 0},
	} {
		got := 0
		if n := m.SetOutputLimit(c.provider, c.model); n != nil {
			got = *n
		}
		if got != c.want {
			t.Errorf("%s %s: %d, want %d", c.provider, c.model, got, c.want)
		}
	}
	if n := (*Map)(nil).SetOutputLimit("openai", "gpt-4o"); n != nil {
		t.Errorf("no map: %d", *n)
	}
}
