package cost_test

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
)

// goldenCase is a case of testdata/golden.json, which testdata/gen/golden.py writes with the cost
// LiteLLM's completion_cost computes for it.
type goldenCase struct {
	Name     string         `json:"name"`
	API      string         `json:"api"`
	Provider string         `json:"provider"`
	Model    string         `json:"model"`
	Request  map[string]any `json:"request"`
	Response map[string]any `json:"response"`
	APIBase  *string        `json:"api_base"`
	Cost     float64        `json:"cost"`
}

func loadGolden(t *testing.T) []goldenCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var cases []goldenCase
	if err := dec.Decode(&cases); err != nil || len(cases) == 0 {
		t.Fatalf("testdata/golden.json: %d cases, %v", len(cases), err)
	}
	return cases
}

// TestResponseCostMatchesLiteLLM prices each golden case as the proxy does and expects LiteLLM's
// cost to the last bit.
func TestResponseCostMatchesLiteLLM(t *testing.T) {
	m := cost.Default()
	for _, c := range loadGolden(t) {
		t.Run(c.Name, func(t *testing.T) {
			api := cost.ResponsesAPI
			if c.API == "messages" {
				api = cost.MessagesAPI
			}
			in := cost.Input{
				API: api, Provider: c.Provider, Request: c.Request, Response: c.Response,
				Models: []string{str(c.Response["model"]), c.Model},
			}
			if c.APIBase != nil {
				in.APIBase = *c.APIBase
			}
			got, _ := m.ResponseCost(in)
			if got != c.Cost {
				t.Errorf("cost %v, LiteLLM's %v (diff %g)", got, c.Cost, math.Abs(got-c.Cost))
			}
		})
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}
