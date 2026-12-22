package cost

import "testing"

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
