package config

import (
	"strconv"

	"go.yaml.in/yaml/v3"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
)

// CostAdjustments are litellm_settings.cost_discount_config and cost_margin_config, read as LiteLLM
// reads them, in the order they are written:
//
//	cost_discount_config:        # a fraction off, by provider or <provider>/<model pattern>
//	  openai: 0.05
//	  openai/gpt-5*: 0.1
//	cost_margin_config:          # a margin by provider, or global for the others
//	  anthropic: 0.1             # a fraction of the cost
//	  global: {percentage: 0.05, fixed_amount: 0.0001}
//
// A discount or a field of a margin may be a string that holds a number, as 1e-1 is in YAML 1.1; a margin
// itself may not. A discount that is not a number is left out; a margin that is neither a number nor an
// object adds nothing but still counts as its provider's.
func (c *Config) CostAdjustments() cost.Adjustments {
	var a cost.Adjustments
	eachEntry(&c.LiteLLMSettings.CostDiscountConfig, func(key string, v *yaml.Node) {
		if f, ok := numberOrText(v); ok {
			a.Discounts = append(a.Discounts, cost.Discount{Key: key, Fraction: f})
		}
	})
	eachEntry(&c.LiteLLMSettings.CostMarginConfig, func(key string, v *yaml.Node) {
		m := cost.Margin{Key: key}
		switch v.Kind {
		case yaml.MappingNode:
			eachEntry(v, func(field string, fv *yaml.Node) {
				f, ok := numberOrText(fv)
				if !ok {
					return
				}
				switch field {
				case "percentage":
					m.Percentage = &f
				case "fixed_amount":
					m.Fixed = &f
				}
			})
		default:
			if f, ok := yamlFloat(v); ok {
				m.Percentage = &f
			}
		}
		a.Margins = append(a.Margins, m)
	})
	return a
}

// eachEntry calls f with each key and value of a mapping node, in order; the last of repeated keys
// is kept where it was first written, as a Python dict keeps it.
func eachEntry(n *yaml.Node, f func(string, *yaml.Node)) {
	if n.Kind == yaml.DocumentNode && len(n.Content) == 1 {
		n = n.Content[0]
	}
	if n.Kind != yaml.MappingNode {
		return
	}
	var keys []string
	values := map[string]*yaml.Node{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i].Value
		if _, seen := values[k]; !seen {
			keys = append(keys, k)
		}
		values[k] = n.Content[i+1]
	}
	for _, k := range keys {
		f(k, values[k])
	}
}

// numberOrText is a number, or the one a string holds.
func numberOrText(n *yaml.Node) (float64, bool) {
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!str" {
		return number(n.Value)
	}
	return yamlFloat(n)
}

// yamlFloat is a number (or a boolean, which Python multiplies as 1 or 0).
func yamlFloat(n *yaml.Node) (float64, bool) {
	if n.Kind != yaml.ScalarNode {
		return 0, false
	}
	switch n.ShortTag() {
	case "!!int", "!!float":
		f, err := strconv.ParseFloat(n.Value, 64)
		if err != nil {
			var v float64
			if n.Decode(&v) != nil {
				return 0, false
			}
			f = v
		}
		return f, true
	case "!!bool":
		var b bool
		if n.Decode(&b) != nil {
			return 0, false
		}
		if b {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}
