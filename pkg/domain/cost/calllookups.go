package cost

import (
	"context"
	"encoding/json"
	"math"
	"math/big"
	"strings"
)

// The lookups LiteLLM's get_model_info makes for a call, beside the /v1/models listing's, through
// the same _cached_get_model_info (and so the same server requests, cache and failed-lookup
// retries): the router's group info for the zero-cost budget waiver (auth_checks.is_model_cost_zero)
// before the call is sent, and the base model's own row that completion_cost reads
// (_base_model_pricing_provider) once a response is in hand. At startup the router asks for the
// rates a custom-priced deployment inherits from its base model (deployment_model_cost_payload),
// before it registers the deployments: a registration changes the model cost map's version, which
// VersionCached keys its answers on, so what startup asked is asked again after it.

// RuntimeLookup is looks_up_model_info_at_runtime(model, None): whether get_model_info asks a
// provider's server about model, the provider being what model names before its first slash
// (ollama, ollama_chat or lemonade).
func RuntimeLookup(model string) bool {
	provider, _, _ := strings.Cut(model, "/")
	return provider == "ollama" || provider == "ollama_chat" || provider == "lemonade"
}

// Ask is get_model_info(model) for a call: the shared cache's answer, else a lookup (a server's,
// for a model RuntimeLookup says it asks one about) whose answer the cache keeps. It reports
// whether it answered, which get_model_info's callers keep: a lookup that raises (an unmapped
// model, a server's answer it cannot read) is asked again by the next. The call waits no longer than
// ctx for another's lookup of the model: then it asked nothing, and err is ctx's.
func (c *Catalog) Ask(ctx context.Context, model string) (answered bool, err error) {
	_, answered, err = c.cachedLookupFor(ctx, model, deploymentJSONDepth)
	return answered, err
}

// AskUncached is get_model_info(model) at the router's startup, under a model cost map version no
// later lookup has: nothing it answers is kept for them.
func (c *Catalog) AskUncached(model string) {
	unlock, err := c.cache.flight.Lock(context.Background(), model)
	if err != nil {
		return
	}
	defer unlock()
	c.lookup(model, false, deploymentJSONDepth)
}

// InheritsRates is whether deployment_model_cost_payload looks up the base model of a deployment
// whose model_info and litellm_params price it with prices (those of their settings PriceField
// says are prices) and model_info: _inherited_off_peak_base_rates for an off-peak-only entry,
// _inherited_cache_pricing, _inherited_service_tier_pricing and _inherited_clip_rates for one
// priced per token, _inherited_tiered_output_rate for a tier table without a flat output rate.
// Each asks get_model_info for the same model: what one asks, the next finds in the cache. A
// per-token price is enough: _inherited_service_tier_pricing asks for any but a PTU entry's, which
// this proxy does not price.
func InheritsRates(prices, modelInfo map[string]any) bool {
	if prices["input_cost_per_token"] != nil || prices["output_cost_per_token"] != nil {
		return true
	}
	if pyTruthy(modelInfo["off_peak_pricing"]) && prices["cost_per_second"] == nil &&
		prices["input_cost_per_second"] == nil && modelInfo["tiered_pricing"] == nil {
		return true
	}
	tiers, ok := modelInfo["tiered_pricing"].([]any)
	if !ok || len(tiers) == 0 {
		return false
	}
	for _, tier := range tiers {
		if t, ok := tier.(map[string]any); !ok || !hasKey(t, "output_cost_per_token") {
			return true
		}
	}
	return false
}

func hasKey(m map[string]any, k string) bool {
	_, ok := m[k]
	return ok
}

// pyTruthy is Python's truth of a configured (YAML) value.
func pyTruthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	case int:
		return v != 0
	case float64:
		return v != 0
	}
	return true
}

// SetOutputLimit is the max_output_tokens of the rows laid over the bundled map (With) for the
// provider's model; nil when none of them is the model's, or it has no limit. A row needs no prices
// to give one.
func (m *Map) SetOutputLimit(provider, model string) *int {
	if m == nil {
		return nil
	}
	for _, key := range candidates(provider, model) {
		r := m.rows[key]
		// a bundled row nothing was laid over is the bundled map's own
		if r == nil || r == Default().rows[key] || !ofProvider(provider, r.Provider) {
			continue
		}
		if r.MaxOutputTokens != nil {
			return r.MaxOutputTokens
		}
	}
	return nil
}

// IntLimit is a token limit of a model's info as an int, as a check of isinstance(limit, int)
// takes it: a number written as an integer; nil for any other value (a float, a string, none), or
// one past an int.
func IntLimit(v any) *int {
	var n *big.Int
	switch x := v.(type) {
	case int:
		return &x
	case int64:
		n = big.NewInt(x)
	case *big.Int:
		n = x
	case json.Number:
		if s := x.String(); !strings.ContainsAny(s, ".eE") {
			n, _ = new(big.Int).SetString(s, 10)
		}
	}
	if n == nil || !n.IsInt64() || n.Int64() > math.MaxInt || n.Int64() < math.MinInt {
		return nil
	}
	i := int(n.Int64())
	return &i
}
