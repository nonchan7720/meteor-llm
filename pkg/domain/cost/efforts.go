package cost

import (
	"maps"
	"slices"
	"strings"
)

// ModelEfforts is what LiteLLM reads of a deployment's reasoning efforts when it sends a Messages API call to
// the Responses API: from the cost map, and the deployment's own model_info over it
// (llms/anthropic/messages/utils.py).
type ModelEfforts struct {
	caps            *Capabilities
	provider, model string
	info            map[string]any
	// row is the model the map is asked for: the deployment's base_model, if it has one
	row string
}

// Efforts are the reasoning efforts of the deployment of a provider's model with this model_info, and the base
// model that stands for it.
func (c *Capabilities) Efforts(provider, model, baseModel string, info map[string]any) *ModelEfforts {
	if baseModel == "" {
		baseModel = model
	}
	return &ModelEfforts{caps: c, provider: provider, model: model, info: info, row: baseModel}
}

// catalogEntry is the map's own row of the model, nil when it has none (catalog_entry).
func (e *ModelEfforts) catalogEntry(model string) map[string]any {
	key, info, ruled := e.caps.info(model, e.provider)
	if info == nil || ruled {
		return nil
	}
	return e.caps.catalog[key]
}

// entry is the map's row of the model with the deployment's fields over it (_deployment_model_info).
func (e *ModelEfforts) entry(model string) map[string]any {
	out := maps.Clone(e.catalogEntry(model))
	if out == nil {
		out = map[string]any{}
	}
	for k, v := range e.info {
		if v != nil {
			out[k] = v
		}
	}
	return out
}

// supportedEfforts are the efforts a row says its model takes, nil when it does not say; bare is the row of the
// model without its provider, which the row's own fields go before (resolve_supported_reasoning_efforts).
func supportedEfforts(info, bare map[string]any, mapped bool) []string {
	reasons := info[reasoningField]
	if reasons == false {
		return []string{}
	}
	field := func(name string) any {
		if v := info[name]; v != nil {
			return v
		}
		return bare[name]
	}
	flagged := false
	flags := map[string]any{}
	for _, level := range []string{"none", "minimal", "low", "xhigh", "max"} {
		flags[level] = field(effortField(level))
		flagged = flagged || flags[level] != nil
	}
	if reasons != true && !flagged {
		if mapped {
			return []string{}
		}
		return nil
	}
	if declared, ok := EffortLevels(field(levelsField)); ok {
		return declared
	}
	if !flagged {
		return nil
	}
	levels := []string{}
	for _, level := range efforts {
		switch level {
		case "medium", "high":
		case "xhigh", "max":
			if flags[level] != true {
				continue
			}
		default:
			if flags[level] == false {
				continue
			}
		}
		levels = append(levels, level)
	}
	return levels
}

// deployment are the efforts the deployment takes when the map is asked for the model
// (deployment_reasoning_efforts).
func (e *ModelEfforts) deployment(model string) []string {
	return supportedEfforts(e.entry(model), nil, e.catalogEntry(model) != nil)
}

// rounds is whether the deployment declares the levels a reasoning effort is rounded to, which the call then
// is (deployment_rounds_reasoning_effort).
func (e *ModelEfforts) rounds() bool {
	levels, _ := EffortLevels(e.info[levelsField])
	return slices.ContainsFunc(levels, func(level string) bool { return level != "none" })
}

// MapsBare is whether an output_config.effort counts without a thinking: the model reasons, and does so unless
// it is asked not to (maps_bare_output_effort).
func (e *ModelEfforts) MapsBare() bool {
	entry := e.entry(e.model)
	levels := supportedEfforts(entry, nil, true)
	return entry[defaultField] != "none" && (levels == nil || len(levels) > 0)
}

// Off is the effort that turns the model's reasoning off, or its lowest when nothing does; "" for a model that
// is asked for nothing. With drop, dropped is whether the map does not say that the model takes none
// (reasoning_off_level).
func (e *ModelEfforts) Off(drop, betweenTools bool) (level string, dropped bool) {
	entry := e.entry(e.model)
	levels := e.deployment(e.model)
	if levels == nil && betweenTools || levels != nil && len(levels) == 0 {
		return "", false
	}
	level = "none"
	if len(levels) > 0 && !slices.Contains(levels, "none") {
		_, declared := EffortLevels(entry[levelsField])
		if slices.Contains(levels, "minimal") && (declared || entry[effortField("minimal")] == true) {
			level = "minimal"
		} else if slices.Contains(levels, "low") {
			level = "low"
		}
	}
	if level == "none" && drop && unconfirmedNone(entry) {
		return "", true
	}
	if e.provider == "openai" && !e.caps.AcceptsReasoning(e.model) {
		return "", false
	}
	return level, false
}

// unconfirmedNone is whether the row says that the model reasons, and not that it takes none
// (_reasons_without_confirming_none).
func unconfirmedNone(entry map[string]any) bool {
	return entry[reasoningField] == true && entry[effortField("none")] != true
}

// lowered are the efforts tried in the place of one the model does not take (_EFFORT_DEGRADATION_CHAIN).
var lowered = map[string][]string{
	"max":     {"max", "xhigh", "high"},
	"xhigh":   {"xhigh", "high"},
	"minimal": {"minimal", "low"},
}

// Lower is the effort, or the nearest one the model takes for one that not every model does; a deployment that
// declares its levels rounds it to them later (normalize_reasoning_effort_value).
func (e *ModelEfforts) Lower(effort string) string {
	chain := lowered[effort]
	if chain == nil || e.rounds() {
		return effort
	}
	last := chain[len(chain)-1]
	key, info, _ := e.caps.info(e.row, e.provider)
	if info == nil {
		return last
	}
	var bare map[string]any
	if p, _ := info[providerField].(string); strings.HasPrefix(key, p+"/") {
		bare = e.caps.rows[key[len(p)+1:]]
	}
	supported := supportedEfforts(info, bare, e.catalogEntry(e.row) != nil)
	for _, level := range slices.Concat(chain, supported) {
		if level != "none" && slices.Contains(supported, level) {
			return level
		}
	}
	return last
}

// Known is whether effort is one of OpenAI's reasoning effort levels (KNOWN_REASONING_EFFORTS).
func (e *ModelEfforts) Known(effort string) bool { return slices.Contains(efforts, effort) }

// Excludes is whether the map or the deployment says that the model does not take the effort
// (model_excludes_effort).
func (e *ModelEfforts) Excludes(effort string) bool {
	if e.rounds() {
		return false
	}
	levels := e.deployment(e.row)
	return len(levels) > 0 && !slices.Contains(levels, effort) ||
		effort == "none" && levels == nil && unconfirmedNone(e.entry(e.row))
}
