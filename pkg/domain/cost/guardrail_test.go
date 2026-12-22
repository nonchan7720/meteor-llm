package cost_test

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
)

// The units of a Bedrock guardrail are priced by the row of the region, else by the one of every
// region; a unit neither prices has no cost.
func TestGuardrailCost(t *testing.T) {
	t.Parallel()
	usage := map[string]int64{"contentPolicyUnits": 2, "wordPolicyUnits": 3, "newPolicyUnits": 4}
	byUnit, total := cost.Default().GuardrailCost("us-east-1", usage)
	if total != 0.0003 || *byUnit["contentPolicyUnits"] != 0.0003 || *byUnit["wordPolicyUnits"] != 0 {
		t.Errorf("total %v, by unit %v", total, byUnit)
	}
	if c, ok := byUnit["newPolicyUnits"]; !ok || c != nil {
		t.Errorf("a unit without a price costs %v", c)
	}
	regional := cost.Default().With(map[string]map[string]any{
		"bedrock/eu-west-1/guardrails": {"guardrail_cost_per_unit": map[string]any{"contentPolicyUnits": 1.0}},
	})
	if _, total := regional.GuardrailCost("eu-west-1", usage); total != 2 {
		t.Errorf("regional total %v", total)
	}
	empty, err := cost.ParseMap([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if byUnit, total := empty.GuardrailCost("us-east-1", usage); byUnit != nil || total != 0 {
		t.Errorf("without prices: %v, %v", byUnit, total)
	}
}
