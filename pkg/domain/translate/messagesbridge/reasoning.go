package messagesbridge

import (
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

const (
	// reasoningOff is the effort that turns reasoning off.
	reasoningOff = "none"
	// unsetEffort is the effort adaptive thinking asks for when the client sets none (Anthropic's default).
	unsetEffort = "high"
	// The thinking budgets at which an Anthropic budget becomes each OpenAI effort.
	highThinkingBudget   = 4096
	mediumThinkingBudget = 2048
	lowThinkingBudget    = 1024
)

// budgetEffort is LiteLLM's reasoning_effort_from_thinking for an "enabled" thinking block with drop_params off:
// the effort its budget buckets into, or an error when the budget is not a number.
func budgetEffort(thinking map[string]any) (string, error) {
	budget, present := thinking["budget_tokens"]
	if !present {
		budget = 0
	}
	if _, isBool := budget.(bool); !isBool {
		if f, ok := jsonvalue.Float(budget); ok {
			switch {
			case f >= highThinkingBudget:
				return "high", nil
			case f >= mediumThinkingBudget:
				return "medium", nil
			case f >= lowThinkingBudget:
				return "low", nil
			default:
				return "minimal", nil
			}
		}
	}
	return "", translate.UnsupportedParams("thinking.budget_tokens must be a number, got " + jsonvalue.JSONType(budget) +
		". " + translate.DropParamsHint)
}

// betweenToolCalls is LiteLLM's is_between_tool_calls: the trailing user messages hold a tool result.
func betweenToolCalls(messages []any) bool {
	for _, message := range slices.Backward(messages) {
		m, ok := message.(map[string]any)
		if !ok || m["role"] != "user" {
			return false
		}
		for _, block := range jsonvalue.Maps(m["content"]) {
			if block["type"] == "tool_result" {
				return true
			}
		}
	}
	return false
}

// requestedEffort is the adapter's _requested_effort, with no deployment default effort. With
// dropParams, a budget that is not a number is dropped rather than refused.
func requestedEffort(thinking map[string]any, configured any, between, dropParams bool) (any, error) {
	switch thinking["type"] {
	case "adaptive":
		if jsonvalue.Truthy(configured) {
			return configured, nil
		}
		return unsetEffort, nil
	case "enabled":
		var effort any
		budgetEffort, err := budgetEffort(thinking)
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
		return reasoningOff, nil
	case "between_tools":
		if !between {
			return reasoningOff, nil
		}
		if jsonvalue.Truthy(configured) {
			return configured, nil
		}
		return unsetEffort, nil
	default:
		if jsonvalue.Truthy(configured) {
			return configured, nil
		}
		return nil, nil
	}
}

// requestedSummary is LiteLLM's requested_reasoning_summary: the summary the client shows, if any.
func requestedSummary(thinking map[string]any) any {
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

// reasoning is the adapter's translate_thinking_to_reasoning with reasoning_auto_summary off (LiteLLM's default):
// the Responses reasoning param, or nil.
func reasoning(body map[string]any, dropParams bool) (map[string]any, error) {
	thinking := jsonvalue.Map(body["thinking"])
	if thinking == nil {
		thinking = map[string]any{}
	}
	var configured any
	if output := jsonvalue.Map(body["output_config"]); output != nil {
		configured = output["effort"]
	}
	between := betweenToolCalls(jsonvalue.List(body["messages"]))
	effort, err := requestedEffort(thinking, configured, between, dropParams)
	if err != nil {
		return nil, err
	}
	if effort == reasoningOff {
		return map[string]any{"effort": reasoningOff}, nil
	}
	thinkingType := thinking["type"]
	takesDeploymentEffort := !jsonvalue.Truthy(configured) && (thinkingType == "adaptive" || (thinkingType == "between_tools" && between))
	if effort == nil && !takesDeploymentEffort {
		return nil, nil
	}
	reasoning := map[string]any{}
	if effort != nil {
		reasoning["effort"] = jsonvalue.Clone(effort)
	}
	if summary := requestedSummary(thinking); jsonvalue.Truthy(summary) {
		reasoning["summary"] = summary
	}
	if len(reasoning) == 0 {
		return nil, nil
	}
	return reasoning, nil
}
