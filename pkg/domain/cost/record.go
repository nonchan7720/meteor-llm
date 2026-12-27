package cost

import (
	"fmt"
	"strings"
)

// Record is a finished call as it is priced: what it was (the API, the deployment that answered and
// its own prices, where it went) and what the provider answered (the response, its usage). It holds
// no price: Pricer prices it, in the proxy for its answer and log, and where the spends are written
// (see spend.Call) — so a record a queue carries is priced by its consumer. Its JSON is the record's
// wire form.
type Record struct {
	API API `json:"api"`
	// Provider is the deployment's provider (openai, anthropic, bedrock).
	Provider string `json:"provider"`
	// Models are the names the call is priced under, first first (see Input).
	Models []string `json:"models,omitempty"`
	// Deployment is the deployment's id, Prices its own prices (litellm_params / model_info), when its
	// config sets any.
	Deployment string         `json:"deployment,omitempty"`
	Prices     map[string]any `json:"prices,omitempty"`
	// Request is the request body, Response the response in the API's format (see Input).
	Request  map[string]any `json:"request,omitempty"`
	Response map[string]any `json:"response,omitempty"`
	APIBase  string         `json:"api_base,omitempty"`
	Region   string         `json:"region,omitempty"`
	// Charge, when set, is the share of its price the call is charged: a response served from the
	// cache, which no provider was paid for (see Priced.Charged).
	Charge *float64 `json:"charge,omitempty"`
	// Settled, when set, is what other calls made for the call cost, priced already on their own
	// deployments (with their discounts and margins): it is added to the record's own price, and
	// is the price of a record that has none (a LocalJev call's, whose chat calls answered it).
	Settled *Priced `json:"settled,omitempty"`
	// Guardrails is what the call's guardrails cost (see Map.GuardrailCost), which it is charged
	// whether it was answered or not, and whatever its share.
	Guardrails float64 `json:"guardrails,omitempty"`
}

// Input is the record to price, with the discounts and margins its cost takes.
func (r Record) Input(a Adjustments) Input {
	in := Input{
		API: r.API, Provider: r.Provider, Models: r.Models, Request: r.Request, Response: r.Response,
		APIBase: r.APIBase, Region: r.Region, Adjustments: a,
	}
	if len(r.Prices) > 0 {
		if row := NewRow(r.Deployment, r.Prices); row.Prices() {
			in.Row = row
		}
	}
	return in
}

// Strip is the record without what pricing does not read: of the request its service tier and the
// search context size of its web search; of the response its model, service tier, usage and the
// web searches it made. The prompt and the answer are not kept, nor a word of the client's that has no price, and it
// prices as the record does.
func (r Record) Strip() Record {
	r.Request = stripRequest(r.Request)
	r.Response = stripResponse(r.Response)
	return r
}

func stripRequest(req map[string]any) map[string]any {
	out := map[string]any{}
	if v, ok := req["service_tier"].(string); ok && KnownTier(v) {
		out["service_tier"] = v
	}
	if tools, ok := req["tools"].([]any); ok {
		var kept []any
		for _, t := range tools {
			tool, _ := t.(map[string]any)
			typ, _ := tool["type"].(string)
			if !strings.HasPrefix(typ, "web_search") {
				continue
			}
			k := searchSize(tool)
			k["type"] = "web_search"
			kept = append(kept, k)
		}
		if kept != nil {
			out["tools"] = kept
		}
	}
	if opts, ok := req["web_search_options"].(map[string]any); ok {
		out["web_search_options"] = searchSize(opts)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// KnownTier is whether name is a service tier of a provider's: a request may name any.
func KnownTier(name string) bool {
	switch strings.ToLower(name) {
	case "auto", "balanced", "default", "fast", "flex", "priority", "reserved", "scale", "standard", "standard_only", "ultrafast":
		return true
	}
	return false
}

// searchSize is the search context size of a web search's options, if it is one with a price.
func searchSize(opts map[string]any) map[string]any {
	switch size := opts["search_context_size"]; size {
	case "low", "medium", "high":
		return map[string]any{"search_context_size": size}
	}
	return map[string]any{}
}

func stripResponse(resp map[string]any) map[string]any {
	if resp == nil {
		return nil
	}
	out := map[string]any{}
	for _, k := range []string{"model", "service_tier", "usage"} {
		if v, ok := resp[k]; ok {
			out[k] = v
		}
	}
	if output, ok := resp["output"].([]any); ok {
		var kept []any
		for _, it := range output {
			if item, _ := it.(map[string]any); item["type"] == "web_search_call" {
				kept = append(kept, map[string]any{"type": "web_search_call"})
			}
		}
		if kept != nil {
			out["output"] = kept
		}
	}
	return out
}

// Pricer prices records: at the cost map's prices, with litellm_settings' discounts and margins.
type Pricer struct {
	Map         *Map
	Adjustments Adjustments
}

// DefaultPricer prices at the bundled cost map's prices, with neither discount nor margin.
func DefaultPricer() Pricer { return Pricer{Map: Default()} }

// Price prices r (see Map.Price).
func (p Pricer) Price(r Record) (Priced, bool) {
	m := p.Map
	if m == nil {
		m = Default()
	}
	priced, ok := m.Price(r.Input(p.Adjustments))
	if r.Settled != nil {
		if ok {
			priced = priced.Plus(*r.Settled)
		} else {
			priced, ok = *r.Settled, true
		}
	}
	if ok && r.Charge != nil {
		priced = priced.Charged(*r.Charge)
	}
	if r.Guardrails > 0 {
		priced, ok = priced.Guarded(r.Guardrails), true
	}
	return priced, ok
}

// MarshalText names the API: responses, messages or chat.
func (a API) MarshalText() ([]byte, error) {
	switch a {
	case ResponsesAPI:
		return []byte("responses"), nil
	case MessagesAPI:
		return []byte("messages"), nil
	case ChatAPI:
		return []byte("chat"), nil
	}
	return nil, fmt.Errorf("cost: unknown API %d", int(a))
}

// UnmarshalText reads the name MarshalText writes.
func (a *API) UnmarshalText(b []byte) error {
	switch string(b) {
	case "responses":
		*a = ResponsesAPI
	case "messages":
		*a = MessagesAPI
	case "chat":
		*a = ChatAPI
	default:
		return fmt.Errorf("cost: unknown API %q", b)
	}
	return nil
}
