package messagesbridge

import (
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

const (
	// mbReasoningOff is the effort that turns reasoning off.
	mbReasoningOff = "none"
	// mbUnsetEffort is the effort adaptive thinking asks for when the client sets none (Anthropic's default).
	mbUnsetEffort = "high"
	// The thinking budgets at which an Anthropic budget becomes each OpenAI effort.
	mbHighThinkingBudget   = 4096
	mbMediumThinkingBudget = 2048
	mbLowThinkingBudget    = 1024
)

// mbBudgetEffort is LiteLLM's reasoning_effort_from_thinking for an "enabled" thinking block with drop_params off:
// the effort its budget buckets into, or an error when the budget is not a number.
func mbBudgetEffort(thinking map[string]any) (string, error) {
	budget, present := thinking["budget_tokens"]
	if !present {
		budget = 0
	}
	if _, isBool := budget.(bool); !isBool {
		if f, ok := pyvalue.Float(budget); ok {
			switch {
			case f >= mbHighThinkingBudget:
				return "high", nil
			case f >= mbMediumThinkingBudget:
				return "medium", nil
			case f >= mbLowThinkingBudget:
				return "low", nil
			default:
				return "minimal", nil
			}
		}
	}
	return "", mbUnsupportedParams("thinking.budget_tokens must be a number, got " + pyvalue.PyTypeName(budget) +
		". To drop it, set `litellm.drop_params=True`, or `drop_params: true` under `litellm_settings` on the proxy")
}

// mbBetweenToolCalls is LiteLLM's is_between_tool_calls: the trailing user messages hold a tool result.
func mbBetweenToolCalls(messages []any) bool {
	for _, message := range slices.Backward(messages) {
		m, ok := message.(map[string]any)
		if !ok || m["role"] != "user" {
			return false
		}
		for _, block := range pyvalue.Maps(m["content"]) {
			if block["type"] == "tool_result" {
				return true
			}
		}
	}
	return false
}

// mbRequestedEffort is the adapter's _requested_effort, with no deployment default effort. With
// dropParams, a budget that is not a number is dropped rather than refused.
func mbRequestedEffort(thinking map[string]any, configured any, between, dropParams bool) (any, error) {
	switch thinking["type"] {
	case "adaptive":
		if pyvalue.Truthy(configured) {
			return configured, nil
		}
		return mbUnsetEffort, nil
	case "enabled":
		var effort any
		budgetEffort, err := mbBudgetEffort(thinking)
		switch {
		case err == nil:
			effort = budgetEffort
		case !dropParams:
			return nil, err
		}
		if s, ok := configured.(string); ok && s != "" && s != "default" {
			return s, nil
		}
		return effort, nil
	case "disabled":
		return mbReasoningOff, nil
	case "between_tools":
		if !between {
			return mbReasoningOff, nil
		}
		if pyvalue.Truthy(configured) {
			return configured, nil
		}
		return mbUnsetEffort, nil
	default:
		if pyvalue.Truthy(configured) {
			return configured, nil
		}
		return nil, nil
	}
}

// mbRequestedSummary is LiteLLM's requested_reasoning_summary: the summary the client shows, if any.
func mbRequestedSummary(thinking map[string]any) any {
	if thinking["type"] == "disabled" {
		return nil
	}
	if summary, ok := thinking["summary"].(string); ok {
		return summary
	}
	if display, present := thinking["display"]; present && display != nil {
		if display == "omitted" {
			return nil
		}
		return "auto"
	}
	if thinking["type"] == "between_tools" {
		return "auto"
	}
	return nil
}

// mbReasoning is the adapter's translate_thinking_to_reasoning with reasoning_auto_summary off (LiteLLM's default):
// the Responses reasoning param, or nil.
func mbReasoning(body map[string]any, dropParams bool) (map[string]any, error) {
	thinking := pyvalue.Map(body["thinking"])
	if thinking == nil {
		thinking = map[string]any{}
	}
	var configured any
	if output := pyvalue.Map(body["output_config"]); output != nil {
		configured = output["effort"]
	}
	between := mbBetweenToolCalls(pyvalue.List(body["messages"]))
	effort, err := mbRequestedEffort(thinking, configured, between, dropParams)
	if err != nil {
		return nil, err
	}
	if effort == mbReasoningOff {
		return map[string]any{"effort": mbReasoningOff}, nil
	}
	thinkingType := thinking["type"]
	takesDeploymentEffort := !pyvalue.Truthy(configured) && (thinkingType == "adaptive" || (thinkingType == "between_tools" && between))
	if effort == nil && !takesDeploymentEffort {
		return nil, nil
	}
	reasoning := map[string]any{}
	if effort != nil {
		reasoning["effort"] = pyvalue.Clone(effort)
	}
	if summary := mbRequestedSummary(thinking); pyvalue.Truthy(summary) {
		reasoning["summary"] = summary
	}
	if len(reasoning) == 0 {
		return nil, nil
	}
	return reasoning, nil
}
