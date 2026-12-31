package cost_test

import (
	"encoding/json"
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

// A base model is priced by the deployment's provider, else by its own; the costs are those LiteLLM's Router gives a
// call of 1000 and 100 tokens to an openai/ deployment.
func TestBaseModelOfAnotherProvider(t *testing.T) {
	t.Parallel()
	for base, want := range map[string]float64{
		"azure/gpt-4o":                  0.0035,
		"command-a-03-2025":             0.0035,
		"cohere_chat/command-a-03-2025": 0.0035,
		"cohere/command-a-03-2025":      0.0035,
		"azure_ai/cohere-command-a":     0.0035,
		"mistral/mistral-large-latest":  0.00091,
		"azure/mistral-large-2402":      0.0104,
		// called through OpenAI, which has no price for it, though the map has the row
		"azure/mistral-large-latest":                     0,
		"mistral-large-latest":                           0,
		"azure/command-r-plus-latest":                    0,
		"azure_ai/mistral-large-2407":                    0,
		"command-r-plus":                                 0,
		"claude-3-haiku-20240307":                        0,
		"anthropic/claude-3-haiku-20240307":              0,
		"bedrock/anthropic.claude-3-haiku-20240307-v1:0": 0,
	} {
		p, _ := cost.Default().Price(cost.Input{
			API: cost.ResponsesAPI, Provider: "openai", BaseModel: base, Models: []string{"x", "foo"},
			Response: map[string]any{"usage": map[string]any{"input_tokens": json.Number("1000"), "output_tokens": json.Number("100")}},
		})
		if math.Abs(p.Cost-want) > 1e-12 {
			t.Errorf("%s: %v, want %v", base, p.Cost, want)
		}
	}
}

// The azure/ names LiteLLM calls through its OpenAI provider (is_non_openai_azure_model).
func TestAzureThroughOpenAI(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"mistral-large-latest": true, "codestral-latest": true, "command-a-03-2025": true,
		"Mistral-Large-Latest": false, "mistral-large-2402": false, "command-r-plus": false, "gpt-4o": false,
		"mistral/mistral-large-latest": false, "responses/mistral-large-latest": false, "": false,
	} {
		if got := cost.Default().AzureThroughOpenAI(name); got != want {
			t.Errorf("%q: %v, want %v", name, got, want)
		}
	}
}
