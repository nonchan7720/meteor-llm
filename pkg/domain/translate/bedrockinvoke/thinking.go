package bedrockinvoke

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// minThinkingBudget is the smallest thinking budget Anthropic and Bedrock take.
const minThinkingBudget = 1024

// effortBudgets are the thinking budgets of the reasoning efforts (DEFAULT_REASONING_EFFORT_*_THINKING_BUDGET),
// minimal raised to the smallest budget.
var effortBudgets = map[string]int64{
	"minimal": minThinkingBudget, "low": 1024, "medium": 2048, "high": 4096, "xhigh": 8192, "max": 16384,
}

// outputConfigEfforts are the output_config.effort of each reasoning effort.
var outputConfigEfforts = map[string]string{
	"minimal": "low", "low": "low", "medium": "medium", "high": "high", "xhigh": "xhigh", "max": "max",
}

// effortOrder ranks the efforts a Bedrock effort ceiling clamps (_BEDROCK_OUTPUT_CONFIG_EFFORT_ORDER).
var effortOrder = []string{"low", "medium", "high", "max", "xhigh"}

// clampEffort lowers output_config.effort to the model's Bedrock effort ceiling
// (normalize_bedrock_opus_output_config_effort).
func clampEffort(c capabilities, outputConfig map[string]any) {
	effort, _ := outputConfig["effort"].(string)
	rank := slices.Index(effortOrder, effort)
	if rank < 0 || c.ceiling == "" {
		return
	}
	if rank > slices.Index(effortOrder, c.ceiling) {
		outputConfig["effort"] = c.ceiling
	}
}

// clampReasoningEffort lowers the reasoning_effort of an adaptive-thinking model to its Bedrock effort ceiling.
func clampReasoningEffort(c capabilities, params map[string]any) {
	if !c.adaptive {
		return
	}
	if effort, ok := params["reasoning_effort"].(string); ok {
		clamped := map[string]any{"effort": effort}
		clampEffort(c, clamped)
		params["reasoning_effort"] = clamped["effort"]
	}
}

// translateThinking reshapes reasoning_effort, thinking and output_config.effort into what the model takes,
// in LiteLLM's order.
func translateThinking(model string, c capabilities, params map[string]any, maxTokens any, drop bool) error {
	if err := translateReasoningEffort(model, c, params, maxTokens); err != nil {
		return err
	}
	if th := pyvalue.Map(params["thinking"]); th["type"] == "disabled" && c.alwaysOn {
		// an always-on model refuses thinking disabled; left out, it thinks adaptively
		delete(params, "thinking")
	}
	if err := translateLegacyThinking(c, params, drop); err != nil {
		return err
	}
	if err := translateAdaptiveForNonAdaptive(model, c, params, maxTokens); err != nil {
		return err
	}
	if !c.adaptive {
		// Anthropic takes no temperature but 1 while thinking
		th, oc := pyvalue.Map(params["thinking"]), pyvalue.Map(params["output_config"])
		if t := params["temperature"]; t != nil && !isOne(t) && (th["type"] == "enabled" || oc["effort"] != nil) {
			delete(params, "temperature")
		}
	}
	return nil
}

// mapReasoningEffort is the thinking of a reasoning effort (AnthropicConfig._map_reasoning_effort), nil
// for none on a model that does not think by default.
func mapReasoningEffort(c capabilities, effort any) (map[string]any, error) {
	if effort == "none" {
		if c.onByDefault && !c.alwaysOn {
			return map[string]any{"type": "disabled"}, nil
		}
		return nil, nil
	}
	if c.adaptive {
		// without display, adaptive thinking answers a blank thinking block
		return map[string]any{"type": "adaptive", "display": "summarized"}, nil
	}
	if s, ok := effort.(string); ok {
		if budget, ok := effortBudgets[s]; ok {
			return map[string]any{"type": "enabled", "budget_tokens": budget}, nil
		}
	}
	return nil, badRequest("Unmapped reasoning effort: " + pyvalue.PyRepr(effort) +
		". Must be one of: 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'none'.")
}

// capThinkingBudget keeps a thinking budget below max_tokens, nil when max_tokens cannot fit the smallest
// budget (cap_thinking_budget_to_max_tokens).
func capThinkingBudget(thinking map[string]any, maxTokens any) map[string]any {
	budget, isInt := thinking["budget_tokens"]
	if !pyvalue.IsInt(maxTokens) || !isInt || !pyvalue.IsInt(budget) {
		return thinking
	}
	limit, _ := pyvalue.Trunc(maxTokens)
	b, _ := pyvalue.Trunc(budget)
	if limit <= minThinkingBudget {
		return nil
	}
	if b < limit {
		return thinking
	}
	typ := thinking["type"]
	if _, ok := thinking["type"]; !ok {
		typ = "enabled"
	}
	return map[string]any{"type": typ, "budget_tokens": limit - 1}
}

// effortError is LiteLLM's refusal of an effort level the model does not take, or "".
func effortError(model string, c capabilities, effort any) string {
	if effort == "max" && !c.adaptive && !c.supportsEffort("max") || effort == "xhigh" && !c.supportsEffort("xhigh") {
		return "effort=" + pyvalue.PyRepr(effort) + " is not supported by this model. Got model: " + model
	}
	return ""
}

// translateReasoningEffort maps OpenAI's reasoning_effort to thinking (and output_config.effort on an
// adaptive-thinking model); the client's own thinking and effort win.
func translateReasoningEffort(model string, c capabilities, params map[string]any, maxTokens any) error {
	effort, ok := params["reasoning_effort"].(string)
	delete(params, "reasoning_effort")
	if !ok {
		return nil
	}
	if effort == "none" {
		delete(params, "thinking")
		delete(params, "output_config")
	}
	mapped, err := mapReasoningEffort(c, effort)
	if mapped == nil || err != nil {
		return err
	}
	fitted := capThinkingBudget(mapped, maxTokens)
	if fitted == nil {
		return nil
	}
	if _, ok := params["thinking"]; !ok {
		params["thinking"] = fitted
	}
	if fitted["type"] == "disabled" || !c.adaptive {
		return nil
	}
	level, ok := outputConfigEfforts[effort]
	if !ok {
		return bedrockBadRequest("Invalid reasoning_effort: " + pyvalue.PyRepr(effort) +
			". Must be one of: 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'none'")
	}
	if msg := effortError(model, c, level); msg != "" {
		return bedrockBadRequest(msg)
	}
	oc := pyvalue.Map(params["output_config"])
	if oc == nil {
		oc = map[string]any{}
	}
	if _, ok := oc["effort"]; !ok {
		oc["effort"] = level
	}
	params["output_config"] = oc
	return nil
}

// numericBudget is a thinking budget as LiteLLM reads one: a number (truncated) or a numeric string.
func numericBudget(v any) (int64, bool) {
	switch x := v.(type) {
	case bool:
		return 0, false
	case string:
		i, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return i, err == nil
	}
	return pyvalue.Trunc(v)
}

// translateLegacyThinking turns thinking enabled into adaptive thinking on the adaptive-thinking models
// that refuse the legacy shape (4.7 and later), its budget becoming output_config.effort.
func translateLegacyThinking(c capabilities, params map[string]any, drop bool) error {
	th := pyvalue.Map(params["thinking"])
	if !c.adaptive || c.legacyThinking || th["type"] != "enabled" {
		return nil
	}
	raw, ok := th["budget_tokens"]
	if !ok {
		raw = 0
	}
	budget, ok := numericBudget(raw)
	if !ok && !drop {
		return unsupportedParams("thinking.budget_tokens must be a number, got " + pyvalue.PyTypeName(raw) +
			". To drop it, set `litellm.drop_params=True`, or `drop_params: true` under `litellm_settings` on the proxy")
	}
	adaptive := maps.Clone(th)
	delete(adaptive, "budget_tokens")
	delete(adaptive, "display")
	adaptive["type"] = "adaptive"
	if d := th["display"]; d == "summarized" || d == "omitted" {
		adaptive["display"] = d
	}
	params["thinking"] = adaptive
	if !ok {
		// the budget is dropped: the model picks the effort
		return nil
	}
	effort := "low"
	switch {
	case budget >= effortBudgets["xhigh"] && c.supportsEffort("xhigh"):
		effort = "xhigh"
	case budget >= effortBudgets["high"]:
		effort = "high"
	case budget >= effortBudgets["medium"]:
		effort = "medium"
	}
	oc := map[string]any{"effort": effort}
	maps.Copy(oc, pyvalue.Map(params["output_config"]))
	params["output_config"] = oc
	return nil
}

// translateAdaptiveForNonAdaptive reshapes adaptive thinking and output_config.effort for a model older than
// adaptive thinking: a model that takes the effort keeps it, another gets the legacy thinking budget of
// the effort, and a model without thinking loses both.
func translateAdaptiveForNonAdaptive(model string, c capabilities, params map[string]any, maxTokens any) error {
	if c.adaptive {
		return nil
	}
	oc := pyvalue.Map(params["output_config"])
	effort := oc["effort"]
	adaptive := pyvalue.Map(params["thinking"])["type"] == "adaptive"
	if effort == nil && !adaptive {
		return nil
	}
	if c.effortParam && (!adaptive || effortError(model, c, effort) == "") {
		if adaptive {
			delete(params, "thinking")
		}
		return nil
	}
	var legacy map[string]any
	if c.reasoning {
		if !pyvalue.Truthy(effort) {
			effort = "medium"
		}
		var err error
		if legacy, err = mapReasoningEffort(c, effort); err != nil {
			return err
		}
	}
	if legacy != nil {
		legacy = capThinkingBudget(legacy, maxTokens)
	}
	if legacy != nil {
		params["thinking"] = legacy
	} else {
		delete(params, "thinking")
	}
	if _, ok := oc["effort"]; ok {
		residual := maps.Clone(oc)
		delete(residual, "effort")
		if len(residual) > 0 {
			params["output_config"] = residual
		} else {
			delete(params, "output_config")
		}
	}
	return nil
}

// displayUpdates is whether thinking asks for display updates.
func displayUpdates(thinking any) bool {
	th := pyvalue.Map(thinking)
	return (th["type"] == "adaptive" || th["type"] == "enabled") && th["display"] == "updates"
}

// extendedThinkingModels are the names of the models older than adaptive thinking that take extended
// thinking on Bedrock (_supports_extended_thinking_on_bedrock).
var extendedThinkingModels = []string{
	"opus-4.5", "opus_4.5", "opus-4-5", "opus_4_5", "opus-4.1", "opus_4.1", "opus-4-1", "opus_4_1", "opus-4", "opus_4",
	"sonnet-4", "sonnet_4",
}

// ensureThinkingForClearThinking adds the thinking Bedrock requires next to the clear_thinking edit of
// context_management, which Claude Code sends without one.
func ensureThinkingForClearThinking(model string, c capabilities, req map[string]any) {
	edits, ok := pyvalue.Map(req["context_management"])["edits"].([]any)
	if !ok || !slices.ContainsFunc(pyvalue.Maps(edits), func(e map[string]any) bool { return e["type"] == "clear_thinking_20251015" }) {
		return
	}
	lower := strings.ToLower(model)
	if !c.adaptive && !slices.ContainsFunc(extendedThinkingModels, func(n string) bool { return strings.Contains(lower, n) }) {
		return
	}
	if th, ok := req["thinking"].(map[string]any); ok {
		switch {
		case th["type"] == "adaptive", th["type"] == "enabled" && !c.adaptive:
			return
		case th["type"] == "enabled":
			budget := int64(minThinkingBudget)
			if v := th["budget_tokens"]; v != nil {
				budget, _ = numericBudget(v)
			}
			injectAdaptiveThinking(req, budget)
			return
		}
	}
	if limit, ok := pyvalue.Trunc(req["max_tokens"]); ok && pyvalue.IsInt(req["max_tokens"]) && limit <= minThinkingBudget {
		return
	}
	if c.adaptive {
		injectAdaptiveThinking(req, minThinkingBudget)
		return
	}
	req["thinking"] = map[string]any{"type": "enabled", "budget_tokens": int64(minThinkingBudget)}
}

// injectAdaptiveThinking sets adaptive thinking with the effort of a thinking budget.
func injectAdaptiveThinking(req map[string]any, budget int64) {
	oc := pyvalue.Map(req["output_config"])
	if oc == nil {
		oc = map[string]any{}
	}
	if _, ok := oc["effort"]; !ok {
		effort := "low"
		switch {
		case budget >= effortBudgets["xhigh"]:
			effort = "xhigh"
		case budget >= effortBudgets["high"]:
			effort = "high"
		case budget >= effortBudgets["medium"]:
			effort = "medium"
		}
		oc["effort"] = effort
	}
	th := maps.Clone(pyvalue.Map(req["thinking"]))
	if th == nil {
		th = map[string]any{}
	}
	delete(th, "budget_tokens")
	th["type"] = "adaptive"
	req["output_config"] = oc
	req["thinking"] = th
}
