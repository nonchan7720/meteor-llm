// Package cost prices a call as LiteLLM's completion_cost does: the response's usage, billed at the
// prices of the model's row in LiteLLM's model cost map (or of the deployment's own prices), for the
// service tier the call was served at, the prompt band it reaches and the uplifts of a fast or
// regional answer. Web searches add their price per search.
//
// Ported: token prices (text input, cache reads and writes by lifetime, output, reasoning) by
// service tier and prompt band with LiteLLM's fallbacks between them, Anthropic's speed and geo and
// Bedrock's geo uplifts, OpenAI's data residency uplifts, and web searches (Anthropic's
// web_search_requests, the Responses API's web_search_call items) at the medium context size unless
// the request asks for another. Not ported: audio, image and video tokens (billed as text), tiered
// (dashscope) pricing, off-peak prices, discounts and margins, a cost the provider states itself.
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
	// APIBase is where the call went (OpenAI's regional endpoints cost more).
	APIBase string
}

// ResponseCost is the call's cost in USD: 0, false when the response reports no usage or no row
// prices the model.
func (m *Map) ResponseCost(in Input) (float64, bool) {
	b, ok := Bill(in.API, in.Response)
	if !ok {
		return 0, false
	}
	row := in.Row
	if row == nil {
		models := append([]string{}, in.Models...)
		row = m.Lookup(in.Provider, models...)
	}
	if row == nil {
		return 0, false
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
	return row.Price(b.Usage, call).Total(), true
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
