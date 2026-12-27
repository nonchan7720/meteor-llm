// Package cost prices a call as LiteLLM's completion_cost does: the response's usage, billed at the
// prices of the model's row in LiteLLM's model cost map (or of the deployment's own prices), for the
// service tier the call was served at, the prompt band it reaches and the uplifts of a fast or
// regional answer. Web searches add their price per search; a cost the provider states on the usage
// (usage.cost) is billed instead. The cost is then discounted and marked up as litellm_settings'
// cost_discount_config and cost_margin_config say, and itemized as LiteLLM's cost_breakdown and
// x-litellm-response-cost* headers itemize it.
//
// Ported: token prices by modality (text, audio, image and video input and output, cache reads by
// modality, explicit cache reads, cache writes by lifetime, reasoning) by service tier and prompt
// band with LiteLLM's fallbacks between them, Anthropic's speed and geo and Bedrock's geo uplifts,
// OpenAI's data residency uplifts, and web searches (Anthropic's web_search_requests, the Responses
// API's web_search_call items) at the medium context size unless the request asks for another. Not
// ported: prices by unit other than the token and the search (characters, images, seconds of audio
// or video, which none of the APIs the proxy serves report), tiered (dashscope) pricing and off-peak
// prices.
package cost

import (
	"net/url"
	"strings"
)

// Input is a finished call to price.
type Input struct {
	API API
	// Provider is the deployment's provider (openai, anthropic, bedrock).
	Provider string
	// Models are the names the call is priced under, first first: the deployment's base model, the
	// model the provider's response names, the model the deployment sends.
	Models []string
	// Row is the deployment's own prices, when its config sets them: they price the call instead of
	// the cost map's.
	Row *Row
	// Request is the request body (its service_tier and web search tool are read), Response the
	// response in the API's format.
	Request  map[string]any
	Response map[string]any
	// APIBase is where the call went (OpenAI's regional endpoints cost more), Region the AWS region
	// of a Bedrock deployment (its regional row prices the call, and its discount may be keyed on it).
	APIBase string
	Region  string
	// Adjustments are the discounts and margins the cost takes.
	Adjustments Adjustments
}

// Priced is a call's cost and how LiteLLM itemizes it (its cost_breakdown).
type Priced struct {
	// Cost is what the call cost, discounted and marked up; Original before.
	Cost     float64
	Original float64
	// Input is what the prompt cost (its cache reads and writes included), Output the completion
	// (its reasoning included), ToolUsage the web searches.
	Input, Output, ToolUsage float64
	// CacheRead, CacheCreation and Reasoning are what the cache reads, the cache writes and the
	// reasoning tokens cost, within Input and Output; none for a cost the provider states.
	CacheRead, CacheCreation, Reasoning float64
	Adjusted                            Adjusted
	// Guardrails is what the call's guardrails cost, within Cost alone.
	Guardrails float64
	// unguarded is Cost without Guardrails (which a subtraction would not give back exactly).
	unguarded float64
	// ServiceTier is the tier the call was priced at, DataResidency the residency (empty: none).
	ServiceTier, DataResidency string
	// zeroed are the lines of a cache hit's breakdown the price it was charged nothing of had
	// (Charged(0)): LiteLLM itemizes them at 0.
	zeroed zeroedLines
}

// zeroedLines are the lines a breakdown itemizes at 0.
type zeroedLines struct{ cacheRead, cacheCreation, reasoning bool }

// Charged is the share of p a call is charged: every amount times share (the percentages kept). A
// share of 0 is LiteLLM's price of a cache hit (_cache_hit_cost_breakdown): every amount 0, the
// rates, tier and residency of the price kept, and its cache and reasoning lines itemized at 0.
func (p Priced) Charged(share float64) Priced {
	if share == 0 {
		return Priced{
			ServiceTier: p.ServiceTier, DataResidency: p.DataResidency,
			Adjusted: Adjusted{DiscountPercent: p.Adjusted.DiscountPercent, MarginPercent: p.Adjusted.MarginPercent},
			zeroed: zeroedLines{
				cacheRead: p.CacheRead > 0 || p.zeroed.cacheRead, cacheCreation: p.CacheCreation > 0 || p.zeroed.cacheCreation,
				reasoning: p.Reasoning > 0 || p.zeroed.reasoning,
			},
		}
	}
	p.Cost *= share
	p.Original *= share
	p.Input *= share
	p.Output *= share
	p.ToolUsage *= share
	p.CacheRead *= share
	p.CacheCreation *= share
	p.Reasoning *= share
	a := &p.Adjusted
	a.Cost *= share
	a.DiscountAmount *= share
	a.MarginFixed *= share
	a.MarginTotal *= share
	return p
}

// Guarded is p with what the call's guardrails cost, which takes neither discount nor margin.
func (p Priced) Guarded(guardrails float64) Priced {
	p.unguarded = p.Cost
	p.Cost += guardrails
	p.Guardrails = guardrails
	return p
}

// Unguarded is what the call cost without its guardrails.
func (p Priced) Unguarded() float64 {
	if p.Guardrails > 0 {
		return p.unguarded
	}
	return p.Cost
}

// Plus is p and q, two calls priced on their own, as one: every amount added; a percentage, tier
// or residency kept when both have it, else none.
func (p Priced) Plus(q Priced) Priced {
	same := func(a, b float64) float64 {
		if a == b {
			return a
		}
		return 0
	}
	if p.ServiceTier != q.ServiceTier {
		p.ServiceTier = ""
	}
	if p.DataResidency != q.DataResidency {
		p.DataResidency = ""
	}
	p.Cost += q.Cost
	p.Original += q.Original
	p.Input += q.Input
	p.Output += q.Output
	p.ToolUsage += q.ToolUsage
	p.CacheRead += q.CacheRead
	p.CacheCreation += q.CacheCreation
	p.Reasoning += q.Reasoning
	a, b := &p.Adjusted, q.Adjusted
	a.Cost += b.Cost
	a.DiscountAmount += b.DiscountAmount
	a.MarginFixed += b.MarginFixed
	a.MarginTotal += b.MarginTotal
	a.DiscountPercent = same(a.DiscountPercent, b.DiscountPercent)
	a.MarginPercent = same(a.MarginPercent, b.MarginPercent)
	return p
}

// providersBilledFromUsage are those whose usage.cost LiteLLM does not bill, pricing their usage
// instead (PROVIDERS_BILLED_FROM_THEIR_OWN_USAGE_FIELDS).
var providersBilledFromUsage = map[string]bool{"xai": true, "perplexity": true, "opencode_go": true}

// ResponseCost is the call's cost in USD: 0, false when the response reports no usage or no row
// prices the model.
func (m *Map) ResponseCost(in Input) (float64, bool) {
	p, ok := m.Price(in)
	return p.Cost, ok
}

// Price prices the call as LiteLLM's completion_cost does: false when the response reports no
// usage, or neither states its cost nor names a model a row prices.
func (m *Map) Price(in Input) (Priced, bool) {
	b, ok := Bill(in.API, in.Response)
	if !ok {
		return Priced{}, false
	}
	row, model := in.Row, firstName(in.Models)
	if row == nil {
		if r, name := m.lookup(in.Provider, in.Region, in.Models); r != nil {
			row, model = r, name
		}
	}
	requestedTier, _ := in.Request["service_tier"].(string)
	call := Call{Tier: BillableTier(requestedTier, b.ServedTier)}
	switch in.Provider {
	case "anthropic":
		call.Speed, call.InferenceGeo = b.Speed, b.Geo
	case "bedrock":
		call.InferenceGeo = b.Geo
	case "openai":
		call.Residency = residency(in.APIBase)
	}
	b.Usage.SearchContext = searchContextSize(in.Request)
	key := AdjustmentKey{Provider: in.Provider, Model: model, Region: in.Region}
	p := Priced{ServiceTier: billableTierName(requestedTier, b.ServedTier), DataResidency: call.Residency}

	if reported, ok := b.ReportedCost(); ok && in.Row == nil && !providersBilledFromUsage[in.Provider] {
		// the provider's own figure, split between input and output as the row would price them
		p.Adjusted = in.Adjustments.Adjust(reported, key)
		p.Cost, p.Original = p.Adjusted.Cost, reported
		p.Output = p.Cost
		if row != nil {
			c := row.Price(b.Usage, call)
			if total := c.Prompt + c.Completion; total > 0 {
				p.Input = p.Cost * (c.Prompt / total)
				p.Output = p.Cost - p.Input
			}
		}
		return p, true
	}
	if row == nil {
		return Priced{}, false
	}
	c := row.Price(b.Usage, call)
	p.Original = c.Total()
	p.Input, p.Output, p.ToolUsage = c.Prompt, c.Completion, c.WebSearch
	p.CacheRead, p.CacheCreation, p.Reasoning = c.CacheRead, c.CacheCreation, c.Reasoning
	p.Adjusted = in.Adjustments.Adjust(p.Original, key)
	p.Cost = p.Adjusted.Cost
	return p, true
}

func firstName(names []string) string {
	for _, n := range names {
		if n != "" {
			return n
		}
	}
	return ""
}

// residency is the data residency of an OpenAI endpoint (LiteLLM's infer_openai_data_residency).
func residency(apiBase string) string {
	u, err := url.Parse(apiBase)
	if err != nil {
		return ""
	}
	switch strings.ToLower(u.Hostname()) {
	case "eu.api.openai.com":
		return "eu"
	case "us.api.openai.com":
		return "us"
	case "gov.api.openai.com":
		return "fedramp"
	}
	return ""
}

// searchContextSize is the search_context_size the request's web search tool asks for.
func searchContextSize(req map[string]any) string {
	tools, _ := req["tools"].([]any)
	for _, t := range tools {
		tool, _ := t.(map[string]any)
		typ, _ := tool["type"].(string)
		if !strings.HasPrefix(typ, "web_search") {
			continue
		}
		if size, ok := tool["search_context_size"].(string); ok {
			return size
		}
	}
	if opts, ok := req["web_search_options"].(map[string]any); ok {
		size, _ := opts["search_context_size"].(string)
		return size
	}
	return ""
}
