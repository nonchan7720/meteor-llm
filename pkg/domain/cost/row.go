package cost

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// Row is the prices of one model (a row of LiteLLM's model cost map, as its pricing core lowers it):
// the token prices by meter, service tier and prompt band, the multipliers the provider charges on
// top for a fast or regional answer, and the price of a web search.
type Row struct {
	// Key is the cost map key the row was read from; Provider its litellm_provider.
	Key      string
	Provider string
	prices   map[priceKey]float64
	// speed is the multiplier of a fast answer (provider_specific_entry.fast), geo those of each
	// inference geo; residency OpenAI's regional processing uplifts (eu, us) and fedramp its
	// FedRAMP endpoint's. A multiplier below 1 is none, as LiteLLM's.
	speed     float64
	geo       map[string]float64
	residency map[string]float64
	fedramp   float64
	// search is the price of a web search by context size (low, medium, high).
	search map[string]float64
	// MaxOutputTokens is the row's max_output_tokens, nil when it has none (or one that is no whole
	// number).
	MaxOutputTokens *int
}

// NewRow reads a row of the cost map: the fields of a LiteLLM model cost map entry (the prices this
// package bills; any other field is ignored).
func NewRow(key string, fields map[string]any) *Row {
	r := &Row{Key: key, prices: map[priceKey]float64{}, geo: map[string]float64{}, residency: map[string]float64{}}
	r.Provider, _ = fields["litellm_provider"].(string)
	for k, v := range fields {
		switch {
		case k == "provider_specific_entry":
			entry, _ := v.(map[string]any)
			for name, f := range entry {
				// a JSON number only, unlike a price
				m, ok := multiplier(f)
				if _, isString := f.(string); !ok || isString {
					continue
				}
				switch name {
				case "fast":
					r.speed = m
				case "global", "not_available":
				default:
					r.geo[strings.ToLower(name)] = m
				}
			}
		case k == "search_context_cost_per_query":
			sizes, _ := v.(map[string]any)
			r.search = map[string]float64{}
			for name, f := range sizes {
				if p, ok := unitPrice(f); ok {
					r.search[strings.TrimPrefix(name, "search_context_size_")] = p
				}
			}
		case k == "max_output_tokens":
			r.MaxOutputTokens = wholeNumber(v)
		case k == "fedramp_uplift_multiplier":
			r.fedramp, _ = multiplier(v)
		case strings.HasPrefix(k, "regional_processing_uplift_multiplier_"):
			if m, ok := multiplier(v); ok {
				r.residency[strings.TrimPrefix(k, "regional_processing_uplift_multiplier_")] = m
			}
		default:
			pk, ok := parseKey(k)
			if !ok {
				continue
			}
			if p, ok := unitPrice(v); ok {
				r.prices[pk] = p
			}
		}
	}
	return r
}

// wholeNumber is v, a JSON number with no fraction, nil for anything else.
func wholeNumber(v any) *int {
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return nil
		}
		f = float64(i)
	default:
		return nil
	}
	if f != math.Trunc(f) || math.Abs(f) > math.MaxInt32 {
		return nil
	}
	i := int(f)
	return &i
}

// Prices reports whether the row prices tokens at all.
func (r *Row) Prices() bool { return len(r.prices) > 0 }

// number reads a price as LiteLLM's cost map does: a JSON number, or a string holding one.
func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	}
	return 0, false
}

// unitPrice is a price: finite and not negative.
func unitPrice(v any) (float64, bool) {
	f, ok := number(v)
	return f, ok && !math.IsInf(f, 0) && !math.IsNaN(f) && f >= 0
}

// multiplier is an uplift: finite and at least 1.
func multiplier(v any) (float64, bool) {
	f, ok := number(v)
	return f, ok && !math.IsInf(f, 0) && !math.IsNaN(f) && f >= 1
}

// PriceField is whether a deployment's setting (litellm_params, model_info) is one of its prices,
// which LiteLLM registers as the deployment's own cost map row: input_cost_per_token,
// cache_read_input_token_cost, search_context_cost_per_query, ...
func PriceField(name string) bool {
	return strings.Contains(name, "_cost") || strings.HasPrefix(name, "cost_") || name == "provider_specific_entry" ||
		strings.HasSuffix(name, "_uplift_multiplier") || strings.HasPrefix(name, "regional_processing_uplift_multiplier")
}
