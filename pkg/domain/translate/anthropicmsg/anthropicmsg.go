// Package anthropicmsg holds the checks LiteLLM applies to an Anthropic Messages request on every route, so
// the native relay (messagesbridge) and the Chat Completions adapter (messageschat) read a request alike.
package anthropicmsg

import (
	"maps"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// NonStringText reports whether block is a text block whose text is present but not a string (_non_str_text).
func NonStringText(block any) bool {
	m, ok := block.(map[string]any)
	if !ok || m["type"] != "text" {
		return false
	}
	text, present := m["text"]
	if !present {
		return false
	}
	_, isString := text.(string)
	return !isString
}

// billingHeaderPrefix starts the per-turn billing header Claude Code writes as the first system line.
const billingHeaderPrefix = "x-anthropic-billing-header:"

// IsClaudeCodeBillingHeader is LiteLLM's is_claude_code_billing_header.
func IsClaudeCodeBillingHeader(text any) bool {
	s, ok := text.(string)
	if !ok {
		return false
	}
	stripped := pytext.Strip(s)
	if strings.ContainsAny(stripped, "\n\r") || !strings.HasPrefix(stripped, billingHeaderPrefix) {
		return false
	}
	keys := map[string]bool{}
	fields := 0
	for raw := range strings.SplitSeq(strings.TrimPrefix(stripped, billingHeaderPrefix), ";") {
		field := pytext.Strip(raw)
		if field == "" {
			continue
		}
		fields++
		key, value, found := strings.Cut(field, "=")
		key, value = pytext.Strip(key), pytext.Strip(value)
		if !found || key == "" || value == "" {
			return false
		}
		keys[key] = true
	}
	return fields > 0 && keys["cc_version"] && keys["cc_entrypoint"]
}

// encryptedReasoningPrefix is LiteLLM's ENCRYPTED_REASONING_SIGNATURE_PREFIX.
const encryptedReasoningPrefix = "litellm_encrypted_reasoning:"

// IsEncryptedReasoning is LiteLLM's is_encrypted_reasoning_block: a thinking block whose signature, or
// a redacted_thinking block whose data, carries Responses API encrypted reasoning.
func IsEncryptedReasoning(block map[string]any) bool {
	var field any
	switch block["type"] {
	case "thinking":
		field = block["signature"]
	case "redacted_thinking":
		field = block["data"]
	}
	s, ok := field.(string)
	return ok && strings.HasPrefix(s, encryptedReasoningPrefix)
}

// MapOpenAIContextManagement is AnthropicConfig.map_openai_context_management_to_anthropic: OpenAI's
// context_management (a list of compaction entries) as Anthropic's, an Anthropic one (an object with edits) as it
// is, or nil when it is neither.
func MapOpenAIContextManagement(cm any) any {
	if m, ok := cm.(map[string]any); ok {
		if _, ok := m["edits"]; ok {
			return cm
		}
	}
	var edits []any
	for _, entry := range jsonvalue.Maps(cm) {
		if entry["type"] != "compaction" {
			continue
		}
		edit := map[string]any{"type": "compact_20260112"}
		if threshold := entry["compact_threshold"]; threshold != nil {
			if n, ok := jsonvalue.Trunc(threshold); ok {
				edit["trigger"] = map[string]any{"type": "input_tokens", "value": n}
			}
		}
		for k, v := range entry {
			if k != "type" && k != "compact_threshold" {
				edit[k] = v
			}
		}
		edits = append(edits, edit)
	}
	if len(edits) == 0 {
		return nil
	}
	return map[string]any{"edits": edits}
}

// SystemWithoutBillingHeader is LiteLLM's system_without_claude_code_billing_header: the system prompt without the
// billing line Claude Code starts it with.
func SystemWithoutBillingHeader(system any) any {
	switch s := system.(type) {
	case string:
		if first, rest, _ := strings.Cut(s, "\n"); IsClaudeCodeBillingHeader(first) {
			return rest
		}
	case []any:
		if len(s) > 0 {
			if first := jsonvalue.Map(s[0]); first["type"] == "text" && IsClaudeCodeBillingHeader(first["text"]) {
				return s[1:]
			}
		}
	}
	return system
}

// MinThinkingBudget is the smallest thinking budget Anthropic and Bedrock take.
const MinThinkingBudget = 1024

// effortBudgets are the thinking budgets of the reasoning efforts (DEFAULT_REASONING_EFFORT_*_THINKING_BUDGET),
// minimal raised to the smallest budget.
var effortBudgets = map[string]int64{
	"minimal": MinThinkingBudget, "low": 1024, "medium": 2048, "high": 4096, "xhigh": 8192, "max": 16384,
}

// ThinkingModel is what LiteLLM's model cost map says of the thinking of a Claude model.
type ThinkingModel struct {
	Reasoning      bool // supports_reasoning
	Adaptive       bool // supports_adaptive_thinking
	AlwaysOn       bool // thinking_always_on
	OnByDefault    bool // thinks_by_default: always on, or thinking_on_by_default
	LegacyThinking bool // supports_legacy_thinking
	EffortParam    bool // model_supports_effort_param
	// DisplayUpdates is whether the provider takes the display "updates" (LEGACY_THINKING_DISPLAY_UPDATES_PROVIDERS).
	DisplayUpdates bool
	// SupportsEffort is the supports_<level>_reasoning_effort flag.
	SupportsEffort func(level string) bool
}

// BudgetError is a thinking budget that is no number.
type BudgetError struct{ Budget any }

func (*BudgetError) Error() string { return "thinking.budget_tokens must be a number" }

// EffortError is an effort that is none of LiteLLM's levels.
type EffortError struct{ Effort any }

func (*EffortError) Error() string { return "unmapped reasoning effort" }

// Translate reshapes thinking and output_config.effort in params into what the model takes, in the order of
// LiteLLM's /v1/messages transform. It fails with a BudgetError (drop off) or an EffortError.
func (m ThinkingModel) Translate(params map[string]any, maxTokens any, drop bool) error {
	if th := jsonvalue.Map(params["thinking"]); th["type"] == "disabled" && m.AlwaysOn {
		// an always-on model refuses thinking disabled; left out, it thinks adaptively
		delete(params, "thinking")
	}
	if err := m.translateLegacyThinking(params, drop); err != nil {
		return err
	}
	return m.translateAdaptiveForNonAdaptive(params, maxTokens)
}

// MapReasoningEffort is the thinking of a reasoning effort (AnthropicConfig._map_reasoning_effort), nil
// for none on a model that does not think by default.
func (m ThinkingModel) MapReasoningEffort(effort any) (map[string]any, error) {
	if effort == "none" {
		if m.OnByDefault && !m.AlwaysOn {
			return map[string]any{"type": "disabled"}, nil
		}
		return nil, nil
	}
	if m.Adaptive {
		// without display, adaptive thinking answers a blank thinking block
		return map[string]any{"type": "adaptive", "display": "summarized"}, nil
	}
	if s, ok := effort.(string); ok {
		if budget, ok := effortBudgets[s]; ok {
			return map[string]any{"type": "enabled", "budget_tokens": budget}, nil
		}
	}
	return nil, &EffortError{Effort: effort}
}

// CapThinkingBudget keeps a thinking budget below max_tokens, nil when max_tokens cannot fit the smallest
// budget (cap_thinking_budget_to_max_tokens).
func CapThinkingBudget(thinking map[string]any, maxTokens any) map[string]any {
	budget, isInt := thinking["budget_tokens"]
	if !jsonvalue.IsInt(maxTokens) || !isInt || !jsonvalue.IsInt(budget) {
		return thinking
	}
	limit, _ := jsonvalue.Trunc(maxTokens)
	b, _ := jsonvalue.Trunc(budget)
	if limit <= MinThinkingBudget {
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

// TakesEffort is whether the model takes an effort level.
func (m ThinkingModel) TakesEffort(effort any) bool {
	return (effort != "max" || m.Adaptive || m.SupportsEffort("max")) && (effort != "xhigh" || m.SupportsEffort("xhigh"))
}

// NumericBudget is a thinking budget as LiteLLM reads one: a number (truncated) or a numeric string.
func NumericBudget(v any) (int64, bool) {
	switch x := v.(type) {
	case bool:
		return 0, false
	case string:
		i, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return i, err == nil
	}
	return jsonvalue.Trunc(v)
}

// EffortOfBudget is the effort of a thinking budget (_legacy_budget_to_effort), at most high without xhigh.
func EffortOfBudget(budget int64, xhigh bool) string {
	switch {
	case budget >= effortBudgets["xhigh"] && xhigh:
		return "xhigh"
	case budget >= effortBudgets["high"]:
		return "high"
	case budget >= effortBudgets["medium"]:
		return "medium"
	}
	return "low"
}

// translateLegacyThinking turns thinking enabled into adaptive thinking on the adaptive-thinking models
// that refuse the legacy shape (4.7 and later), its budget becoming output_config.effort.
func (m ThinkingModel) translateLegacyThinking(params map[string]any, drop bool) error {
	th := jsonvalue.Map(params["thinking"])
	if !m.Adaptive || m.LegacyThinking || th["type"] != "enabled" {
		return nil
	}
	raw, ok := th["budget_tokens"]
	if !ok {
		raw = 0
	}
	budget, ok := NumericBudget(raw)
	if !ok && !drop {
		return &BudgetError{Budget: raw}
	}
	adaptive := maps.Clone(th)
	delete(adaptive, "budget_tokens")
	delete(adaptive, "display")
	if drop {
		// the keys that are none of Anthropic's go too (carried_thinking_keys)
		maps.DeleteFunc(adaptive, func(k string, _ any) bool { return k != "type" && k != "block_binding" })
	}
	adaptive["type"] = "adaptive"
	if d := th["display"]; d == "summarized" || d == "omitted" || d == "updates" && m.DisplayUpdates {
		adaptive["display"] = d
	}
	params["thinking"] = adaptive
	if !ok {
		// the budget is dropped: the model picks the effort
		return nil
	}
	oc := map[string]any{"effort": EffortOfBudget(budget, m.SupportsEffort("xhigh"))}
	maps.Copy(oc, jsonvalue.Map(params["output_config"]))
	params["output_config"] = oc
	return nil
}

// translateAdaptiveForNonAdaptive reshapes adaptive thinking and output_config.effort for a model older than
// adaptive thinking: a model that takes the effort keeps it, another gets the legacy thinking budget of
// the effort, and a model without thinking loses both.
func (m ThinkingModel) translateAdaptiveForNonAdaptive(params map[string]any, maxTokens any) error {
	if m.Adaptive {
		return nil
	}
	oc := jsonvalue.Map(params["output_config"])
	effort := oc["effort"]
	adaptive := jsonvalue.Map(params["thinking"])["type"] == "adaptive"
	if effort == nil && !adaptive {
		return nil
	}
	if m.EffortParam && (!adaptive || m.TakesEffort(effort)) {
		if adaptive {
			delete(params, "thinking")
		}
		return nil
	}
	var legacy map[string]any
	if m.Reasoning {
		if !jsonvalue.Truthy(effort) {
			effort = "medium"
		}
		var err error
		if legacy, err = m.MapReasoningEffort(effort); err != nil {
			return err
		}
	}
	if legacy != nil {
		legacy = CapThinkingBudget(legacy, maxTokens)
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
