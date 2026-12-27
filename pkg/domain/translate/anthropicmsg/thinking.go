package anthropicmsg

import (
	"maps"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

const (
	// the DEFAULT_REASONING_EFFORT_*_THINKING_BUDGET values
	mediumBudget = 2048
	highBudget   = 4096
	xhighBudget  = 8192
	// minThinkingBudget is ANTHROPIC_MIN_THINKING_BUDGET_TOKENS.
	minThinkingBudget = 1024
)

// AdaptThinking is translate_legacy_thinking_for_adaptive_model for a model that takes adaptive thinking alone:
// the enabled thinking of params becomes adaptive, and its budget the effort of their output_config, unless that
// has one. xhigh is whether the model takes that effort, updates whether the provider takes the display of that
// name. A budget that is no number is refused, or with drop left out, as are the keys LiteLLM does not know.
func AdaptThinking(params map[string]any, xhigh, updates, drop bool) error {
	thinking := jsonvalue.Map(params["thinking"])
	if thinking["type"] != "enabled" {
		return nil
	}
	budget, ok := int64(0), true
	if v, set := thinking["budget_tokens"]; set {
		if budget, ok = budgetTokens(v); !ok && !drop {
			return translate.UnsupportedParams("thinking.budget_tokens must be a number, got " + jsonvalue.JSONType(v) + ". " + translate.DropParamsHint)
		}
	}
	adaptive := map[string]any{}
	for k, v := range thinking {
		if k != "budget_tokens" && k != "display" && (k == "block_binding" || !drop) {
			adaptive[k] = v
		}
	}
	adaptive["type"] = "adaptive"
	if d := thinking["display"]; d == "summarized" || d == "omitted" || d == "updates" && updates {
		adaptive["display"] = d
	}
	params["thinking"] = adaptive
	if !ok {
		return nil // the model picks the effort
	}
	effort := "low"
	switch {
	case budget >= xhighBudget && xhigh:
		effort = "xhigh"
	case budget >= highBudget:
		effort = "high"
	case budget >= mediumBudget:
		effort = "medium"
	}
	config := map[string]any{"effort": effort}
	maps.Copy(config, jsonvalue.Map(params["output_config"]))
	params["output_config"] = config
	return nil
}

// budgetTokens is _numeric_budget_tokens.
func budgetTokens(v any) (int64, bool) {
	switch b := v.(type) {
	case bool:
		return 0, false
	case string:
		n, err := strconv.ParseInt(strings.ReplaceAll(strings.TrimSpace(b), "_", ""), 10, 64)
		return n, err == nil
	}
	f, ok := jsonvalue.Float(v)
	return int64(f), ok
}

// LegacyThinking is the enabled thinking a model older than adaptive thinking is sent for adaptive thinking: a
// medium effort's budget, below the token limit of chat (cap_thinking_budget_to_max_tokens), or nil when that
// leaves no room for the smallest budget.
func LegacyThinking(chat map[string]any) map[string]any {
	limit := chat["max_completion_tokens"]
	if !jsonvalue.Truthy(limit) {
		limit = chat["max_tokens"]
	}
	budget := int64(mediumBudget)
	if n, ok := pytext.Int(limit); ok {
		if n <= minThinkingBudget {
			return nil
		}
		budget = min(budget, n-1)
	}
	return map[string]any{"type": "enabled", "budget_tokens": budget}
}
