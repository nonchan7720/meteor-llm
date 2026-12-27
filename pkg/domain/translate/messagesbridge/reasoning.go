package messagesbridge

import (
	"maps"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

const (
	// reasoningOff is the effort that turns reasoning off.
	reasoningOff = "none"
	// unsetEffort is the effort adaptive thinking asks for when the client sets none.
	unsetEffort = "medium"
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

// strengths are the reasoning efforts by their strength (REASONING_EFFORT_STRENGTH_ORDER).
var strengths = []any{"minimal", "low", "medium", "high", "xhigh", "max"}

// withinBudget is the effort an output_config asks for beside the one its thinking's budget buckets into, which
// it can lower but not raise (reasoning_effort_within_thinking_budget); budget is nil for one that was dropped.
func withinBudget(configured, budget any) any {
	budgetRank := slices.Index(strengths, budget)
	s, ok := configured.(string)
	if budgetRank < 0 || !ok || s == "" || s == "default" || slices.Index(strengths, configured) > budgetRank {
		return budget
	}
	return configured
}

// requestedEffort is the adapter's _requested_effort. With dropParams, a budget that is not a number is dropped
// rather than refused.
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
		return withinBudget(configured, effort), nil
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

// translateThinking is the adapter's translate_thinking_to_reasoning with reasoning_auto_summary off (LiteLLM's
// default): the Responses reasoning param, or nil.
func translateThinking(thinking map[string]any, configured any, between, dropParams bool) (map[string]any, error) {
	effort, err := requestedEffort(thinking, configured, between, dropParams)
	if err != nil || effort == nil {
		return nil, err
	}
	out := map[string]any{"effort": jsonvalue.Clone(effort)}
	if effort == reasoningOff {
		return out, nil
	}
	if summary := requestedSummary(thinking); jsonvalue.Truthy(summary) {
		out["summary"] = summary
	}
	return out, nil
}

// reasoning is the Responses reasoning param of a Messages request, nil for none: what its thinking and
// output_config ask for, as far as the model takes it, else its own reasoning, else its reasoning_effort
// (_build_responses_kwargs, then litellm.responses()).
func reasoning(body map[string]any, opts translate.RequestOptions) (any, error) {
	thinking := jsonvalue.Map(body["thinking"])
	var configured any
	if output := jsonvalue.Map(body["output_config"]); output != nil {
		configured = output["effort"]
	}
	between := betweenToolCalls(jsonvalue.List(body["messages"]))
	bridged, err := translateThinking(thinking, configured, between, opts.DropParams)
	if err != nil {
		return nil, err
	}
	target := target{ModelEfforts: opts.Efforts, drop: opts.DropParams, off: thinking["type"] == "disabled",
		betweenTools: thinking["type"] == "between_tools" && !between}
	requested, dropped := map[string]any(nil), false
	if len(thinking) > 0 || body["reasoning_effort"] == nil && (opts.Efforts == nil || opts.Efforts.MapsBare()) {
		requested, dropped = target.reasoning(bridged)
	}
	if thinking["type"] == "enabled" && (requested != nil || dropped) {
		// the budget speaks for an effort that the model does not take, or that is raised above it
		budget, err := translateThinking(thinking, nil, between, opts.DropParams)
		if err != nil {
			return nil, err
		}
		if budget != nil && budget["effort"] != bridged["effort"] && (dropped || raised(requested["effort"], budget["effort"])) {
			requested, dropped = target.reasoning(budget)
		}
	}
	if requested != nil {
		return requested, nil
	}
	if own := body["reasoning"]; own != nil {
		return own, nil
	}
	effort := body["reasoning_effort"]
	if effort == nil || dropped {
		return nil, nil
	}
	if _, ok := effort.(map[string]any); ok {
		return effort, nil
	}
	return map[string]any{"effort": effort}, nil
}

// raised is whether effort is stronger than budget, both known ones.
func raised(effort, budget any) bool {
	return slices.Contains(strengths, budget) && slices.Index(strengths, effort) > slices.Index(strengths, budget)
}

// target is the model a reasoning is for: what is known of its efforts, nil for nothing.
type target struct {
	translate.ModelEfforts
	drop bool
	// off and betweenTools are whether the thinking turns reasoning off, or does so until the model has tool
	// results to read
	off, betweenTools bool
}

// reasoning is r with an effort the model takes, nil for none; dropped is whether a call that drops parameters
// leaves its effort out (_reasoning_for_target).
func (t target) reasoning(r map[string]any) (out map[string]any, dropped bool) {
	effort, ok := r["effort"].(string)
	if !ok || t.ModelEfforts == nil {
		return r, false
	}
	var level string
	if effort == reasoningOff && (t.off || t.betweenTools) {
		if level, dropped = t.Off(t.drop, t.betweenTools); level == "" {
			return nil, dropped
		}
	} else {
		if t.drop && !t.Known(effort) {
			return nil, true
		}
		if level = t.Lower(effort); t.drop && t.Excludes(level) {
			return nil, true
		}
	}
	r = maps.Clone(r)
	r["effort"] = level
	return r, false
}
