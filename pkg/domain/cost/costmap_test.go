package cost_test

import (
	"math"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
)

// Rows laid over the map replace the fields they set, keep the others, and add the models the map
// has not: as LiteLLM's register_model.
func TestMapWith(t *testing.T) {
	t.Parallel()
	base := cost.Default()
	rows, err := cost.ParseRows([]byte(`{
		"gpt-4o": {"input_cost_per_token": 0.000001},
		"my-model": {"litellm_provider": "openai", "input_cost_per_token": 0.000002, "output_cost_per_token": 0.000004}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	m := base.With(rows)
	baseIn, baseOut := price(t, base, "gpt-4o")
	if in, out := price(t, m, "gpt-4o"); !near(in, 0.001) || !near(out, baseOut) {
		t.Errorf("gpt-4o laid over: input %v, output %v (output was %v)", in, out, baseOut)
	}
	if near(baseIn, 0.001) {
		t.Error("the map laid over changed")
	}
	if in, out := price(t, m, "my-model"); !near(in, 0.002) || !near(out, 0.004) {
		t.Errorf("my-model: input %v, output %v", in, out)
	}
	if base.Lookup("openai", "my-model") != nil {
		t.Error("the map laid over has the row added")
	}
}

// price is what 1000 input tokens, and 1000 output tokens, cost a model of OpenAI in m.
func price(t *testing.T, m *cost.Map, model string) (in, out float64) {
	t.Helper()
	p := cost.Pricer{Map: m}
	of := func(input, output int) float64 {
		priced, ok := p.Price(cost.Record{API: cost.ResponsesAPI, Provider: "openai", Models: []string{model},
			Response: map[string]any{"model": model, "usage": map[string]any{"input_tokens": input, "output_tokens": output}}})
		if !ok {
			t.Fatalf("%s is not priced", model)
		}
		return priced.Cost
	}
	return of(1000, 0), of(0, 1000)
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-12 }
