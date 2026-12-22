package cost

import (
	"maps"
	"slices"
)

// GuardrailCost is what a Bedrock guardrail's usage units cost in a region, by unit and in all: a
// unit without a price costs nil, and nothing of the total. byUnit is nil when no row prices
// guardrails (LiteLLM's bedrock_guardrail_cost_by_unit).
func (m *Map) GuardrailCost(region string, usage map[string]int64) (byUnit map[string]*float64, total float64) {
	var prices map[string]any
	for _, key := range []string{"bedrock/" + region + "/guardrails", "bedrock/guardrails"} {
		if p, ok := m.fields[key]["guardrail_cost_per_unit"].(map[string]any); ok {
			prices = p
			break
		}
	}
	if prices == nil {
		return nil, 0
	}
	byUnit = make(map[string]*float64, len(usage))
	for _, unit := range slices.Sorted(maps.Keys(usage)) {
		byUnit[unit] = nil
		if price, ok := unitPrice(prices[unit]); ok {
			cost := float64(usage[unit]) * price
			byUnit[unit] = &cost
			total += cost
		}
	}
	return byUnit, total
}
