package cost

import (
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// Breakdown is a priced call's cost_breakdown, as LiteLLM's logging payload carries it (its
// CostBreakdown, as set_cost_breakdown fills it): the cache, cache write and reasoning lines appear
// when they cost something (at 0 on a cache hit whose price had them), the service tier and data residency are null when the call names none,
// and vertex_location is always null.
type Breakdown struct {
	TotalCost         float64  `json:"total_cost"`
	ServiceTier       *string  `json:"service_tier"`
	DataResidency     *string  `json:"data_residency"`
	VertexLocation    *string  `json:"vertex_location"`
	InputCost         float64  `json:"input_cost"`
	OutputCost        float64  `json:"output_cost"`
	ToolUsageCost     float64  `json:"tool_usage_cost"`
	CacheReadCost     *float64 `json:"cache_read_cost,omitempty"`
	CacheCreationCost *float64 `json:"cache_creation_cost,omitempty"`
	ReasoningCost     *float64 `json:"reasoning_cost,omitempty"`
	OriginalCost      float64  `json:"original_cost"`
	DiscountPercent   float64  `json:"discount_percent"`
	DiscountAmount    float64  `json:"discount_amount"`
	MarginPercent     float64  `json:"margin_percent"`
	MarginFixedAmount float64  `json:"margin_fixed_amount"`
	MarginTotalAmount float64  `json:"margin_total_amount"`
	// GuardrailCost is what the call's guardrails cost, within TotalCost.
	GuardrailCost *float64 `json:"guardrail_cost,omitempty"`
	// lines are the names of the breakdown's lines, with spaces between, when it has not all of them.
	lines string
	// Unadjusted leaves the discount and the margin out, as LiteLLM logs a breakdown its
	// adjustments did not run on (a Responses API stream served from the cache).
	Unadjusted bool `json:"-"`
}

// MarshalJSON writes the breakdown, without the discount and the margin when it is Unadjusted.
func (b Breakdown) MarshalJSON() ([]byte, error) {
	type plain Breakdown
	if b.lines != "" {
		return b.marshalLines()
	}
	if !b.Unadjusted {
		return json.Marshal(plain(b))
	}
	return json.Marshal(struct {
		TotalCost         float64  `json:"total_cost"`
		ServiceTier       *string  `json:"service_tier"`
		DataResidency     *string  `json:"data_residency"`
		VertexLocation    *string  `json:"vertex_location"`
		InputCost         float64  `json:"input_cost"`
		OutputCost        float64  `json:"output_cost"`
		ToolUsageCost     float64  `json:"tool_usage_cost"`
		CacheReadCost     *float64 `json:"cache_read_cost,omitempty"`
		CacheCreationCost *float64 `json:"cache_creation_cost,omitempty"`
		ReasoningCost     *float64 `json:"reasoning_cost,omitempty"`
		OriginalCost      float64  `json:"original_cost"`
		GuardrailCost     *float64 `json:"guardrail_cost,omitempty"`
	}{b.TotalCost, b.ServiceTier, b.DataResidency, b.VertexLocation, b.InputCost, b.OutputCost, b.ToolUsageCost,
		b.CacheReadCost, b.CacheCreationCost, b.ReasoningCost, b.OriginalCost, b.GuardrailCost})
}

// Only is the breakdown with only the named lines, the total and what the guardrails cost.
func (b *Breakdown) Only(lines ...string) *Breakdown {
	only := *b
	only.lines = "total_cost guardrail_cost " + strings.Join(lines, " ")
	return &only
}

func (b Breakdown) marshalLines() ([]byte, error) {
	lines := strings.Fields(b.lines)
	b.lines = ""
	data, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	maps.DeleteFunc(all, func(line string, _ json.RawMessage) bool { return !slices.Contains(lines, line) })
	return json.Marshal(all)
}

// Guarded is b with what the call's guardrails cost; that alone when b is nil.
func (b *Breakdown) Guarded(guardrails float64) *Breakdown {
	if guardrails <= 0 {
		return b
	}
	if b == nil {
		// the call was refused before it cost anything
		return (&Breakdown{TotalCost: guardrails, GuardrailCost: &guardrails}).Only()
	}
	guarded := *b
	guarded.TotalCost += guardrails
	guarded.GuardrailCost = &guardrails
	return &guarded
}

// Breakdown is how LiteLLM logs the call's cost.
func (p Priced) Breakdown() *Breakdown {
	return &Breakdown{
		TotalCost:         p.Cost,
		ServiceTier:       nonEmpty(p.ServiceTier),
		DataResidency:     nonEmpty(p.DataResidency),
		InputCost:         p.Input,
		OutputCost:        p.Output,
		ToolUsageCost:     p.ToolUsage,
		CacheReadCost:     line(p.CacheRead, p.zeroed.cacheRead),
		CacheCreationCost: line(p.CacheCreation, p.zeroed.cacheCreation),
		ReasoningCost:     line(p.Reasoning, p.zeroed.reasoning),
		OriginalCost:      p.Original,
		DiscountPercent:   p.Adjusted.DiscountPercent,
		DiscountAmount:    p.Adjusted.DiscountAmount,
		MarginPercent:     p.Adjusted.MarginPercent,
		MarginFixedAmount: p.Adjusted.MarginFixed,
		MarginTotalAmount: p.Adjusted.MarginTotal,
		GuardrailCost:     positive(p.Guardrails),
	}
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// line is a breakdown's line of the amount: none when it costs nothing, unless it is zeroed (a
// cache hit's line of a price that had it).
func line(f float64, zeroed bool) *float64 {
	if zeroed && f == 0 {
		return &f
	}
	return positive(f)
}

func positive(f float64) *float64 {
	if f > 0 {
		return &f
	}
	return nil
}

// Header is a response header and its value.
type Header struct {
	Name, Value string
}

// Headers are the x-litellm-response-cost headers LiteLLM's proxy answers a priced call with
// (cost_headers): the cost, what it was before the discount and margin and what they were, and the
// cost split the way the headers split it, the input without the cache reads and writes (which have
// their own). A line the call has no figure for is left out; every figure is a Python float.
func (p Priced) Headers() []Header {
	b := p.Breakdown()
	cacheRead, cacheCreation := 0.0, 0.0
	if b.CacheReadCost != nil {
		cacheRead = *b.CacheReadCost
	}
	if b.CacheCreationCost != nil {
		cacheCreation = *b.CacheCreationCost
	}
	out := []Header{{"x-litellm-response-cost", pytext.FloatRepr(p.Cost)}}
	add := func(name string, f *float64) {
		if f != nil && !math.IsInf(*f, 0) && !math.IsNaN(*f) {
			out = append(out, Header{name, pytext.FloatRepr(*f)})
		}
	}
	add("x-litellm-response-cost-original", &b.OriginalCost)
	add("x-litellm-response-cost-discount-amount", &b.DiscountAmount)
	add("x-litellm-response-cost-margin-amount", &b.MarginTotalAmount)
	add("x-litellm-response-cost-margin-percent", &b.MarginPercent)
	input := b.InputCost - cacheRead - cacheCreation
	add("x-litellm-response-cost-input", &input)
	add("x-litellm-response-cost-output", &b.OutputCost)
	add("x-litellm-response-cost-cache-read", b.CacheReadCost)
	add("x-litellm-response-cost-cache-creation", b.CacheCreationCost)
	add("x-litellm-response-cost-reasoning", b.ReasoningCost)
	add("x-litellm-response-cost-tool-usage", &b.ToolUsageCost)
	return out
}

// UnpricedBreakdown is the cost_breakdown LiteLLM logs for a call it answered but could not price:
// every figure zero.
func UnpricedBreakdown() *Breakdown { return &Breakdown{} }

// FailedHeaders are the cost headers LiteLLM's proxy answers a failed call with: a cost of 0 (an
// integer), and no breakdown.
func FailedHeaders() []Header { return []Header{{"x-litellm-response-cost", "0"}} }

// StreamHeaders are the cost headers LiteLLM's proxy starts a stream with, before it knows what
// the stream costs: no cost, and the breakdown it gives a call priced at zero (_ZERO_COST_BREAKDOWN).
func StreamHeaders() []Header {
	names := []string{"original", "discount-amount", "margin-amount", "margin-percent", "input", "output", "tool-usage"}
	out := make([]Header, len(names))
	for i, n := range names {
		out[i] = Header{"x-litellm-response-cost-" + n, "0.0"}
	}
	return out
}
