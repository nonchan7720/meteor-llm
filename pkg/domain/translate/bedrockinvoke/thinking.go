package bedrockinvoke

import (
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/anthropicmsg"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// minThinkingBudget is the smallest thinking budget Anthropic and Bedrock take.
const minThinkingBudget = anthropicmsg.MinThinkingBudget

// outputConfigEfforts are the output_config.effort of each reasoning effort.
var outputConfigEfforts = map[string]string{
	"minimal": "low", "low": "low", "medium": "medium", "high": "high", "xhigh": "xhigh", "max": "max",
}

// thinkingModel is what the translation of thinking asks of the model. Bedrock takes no display updates.
func (c capabilities) thinkingModel() anthropicmsg.ThinkingModel {
	return anthropicmsg.ThinkingModel{
		Reasoning: c.reasoning, Adaptive: c.adaptive, AlwaysOn: c.alwaysOn, OnByDefault: c.onByDefault,
		LegacyThinking: c.legacyThinking, EffortParam: c.effortParam, SupportsEffort: c.supportsEffort,
	}
}

// thinkingError is the refusal of a thinking budget or an effort.
func thinkingError(err error) error {
	if e, ok := errors.AsType[*anthropicmsg.BudgetError](err); ok {
		return translate.UnsupportedParams("thinking.budget_tokens must be a number, got " + jsonvalue.JSONType(e.Budget) +
			". " + translate.DropParamsHint)
	}
	if e, ok := errors.AsType[*anthropicmsg.EffortError](err); ok {
		return translate.InvalidReasoningEffort(e.Effort)
	}
	return err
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
	if err := c.thinkingModel().Translate(params, maxTokens, drop); err != nil {
		return thinkingError(err)
	}
	if !c.adaptive {
		// Anthropic takes no temperature but 1 while thinking
		th, oc := jsonvalue.Map(params["thinking"]), jsonvalue.Map(params["output_config"])
		if t := params["temperature"]; t != nil && !isOne(t) && (th["type"] == "enabled" || oc["effort"] != nil) {
			delete(params, "temperature")
		}
	}
	return nil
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
	mapped, err := c.thinkingModel().MapReasoningEffort(effort)
	if mapped == nil || err != nil {
		return thinkingError(err)
	}
	fitted := anthropicmsg.CapThinkingBudget(mapped, maxTokens)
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
		return translate.InvalidReasoningEffort(effort)
	}
	if !c.thinkingModel().TakesEffort(level) {
		return translate.BadRequest(model + " does not support effort=" + jsonText(level) + ".")
	}
	oc := jsonvalue.Map(params["output_config"])
	if oc == nil {
		oc = map[string]any{}
	}
	if _, ok := oc["effort"]; !ok {
		oc["effort"] = level
	}
	params["output_config"] = oc
	return nil
}

// displayUpdates is whether thinking asks for display updates.
func displayUpdates(thinking any) bool {
	th := jsonvalue.Map(thinking)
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
	edits, ok := jsonvalue.Map(req["context_management"])["edits"].([]any)
	if !ok || !slices.ContainsFunc(jsonvalue.Maps(edits), func(e map[string]any) bool { return e["type"] == "clear_thinking_20251015" }) {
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
				budget, _ = anthropicmsg.NumericBudget(v)
			}
			injectAdaptiveThinking(req, budget)
			return
		}
	}
	if limit, ok := jsonvalue.Trunc(req["max_tokens"]); ok && jsonvalue.IsInt(req["max_tokens"]) && limit <= minThinkingBudget {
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
	oc := jsonvalue.Map(req["output_config"])
	if oc == nil {
		oc = map[string]any{}
	}
	if _, ok := oc["effort"]; !ok {
		oc["effort"] = anthropicmsg.EffortOfBudget(budget, true)
	}
	th := maps.Clone(jsonvalue.Map(req["thinking"]))
	if th == nil {
		th = map[string]any{}
	}
	delete(th, "budget_tokens")
	th["type"] = "adaptive"
	req["output_config"] = oc
	req["thinking"] = th
}
