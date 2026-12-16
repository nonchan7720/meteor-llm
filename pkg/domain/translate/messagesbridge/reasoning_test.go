package messagesbridge_test

import (
	"testing"
)

const (
	mbFreshTurn    = `{"role": "user", "content": "What is the weather in Denver?"}`
	mbToolCallTurn = mbFreshTurn + `,
	  {"role": "assistant", "content": [{"type": "tool_use", "id": "toolu_1", "name": "weather", "input": {"city": "Denver"}}]}`
	mbToolCallTurns = mbToolCallTurn + `,
	  {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_1", "content": "Sunny"}, {"type": "text", "text": "Keep it short."}]}`
	mbNewQuestionAfterToolCalls = mbToolCallTurns + `,
	  {"role": "assistant", "content": "It is sunny."}, {"role": "user", "content": [{"type": "text", "text": "And tomorrow?"}]}`
	mbToolResultSplitFromText = mbToolCallTurn + `,
	  {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_1", "content": "Sunny"}]}, {"role": "user", "content": "Keep it short."}`
	mbLowBudget    = `{"type": "enabled", "budget_tokens": 1024}`
	mbMediumBudget = `{"type": "enabled", "budget_tokens": 2048}`
)

// mbReasoning is the reasoning the thinking and output_config (JSON, empty for unset) translate to.
func mbReasoning(t *testing.T, messages, thinking, outputConfig string) map[string]any {
	t.Helper()
	fields := `{"messages": [` + messages + `]`
	if thinking != "" {
		fields += `, "thinking": ` + thinking
	}
	if outputConfig != "" {
		fields += `, "output_config": ` + outputConfig
	}
	return mbTranslate(t, mbRequest(t, fields+`}`))
}

// Ported from TestTranslateThinkingToReasoning (with reasoning_auto_summary off, LiteLLM's default).
func TestMessagesBridgeThinkingBudgetToEffort(t *testing.T) {
	cases := []struct{ name, thinking, want string }{
		{"budget_high_effort", `{"type": "enabled", "budget_tokens": 10000}`, `{"effort": "high"}`},
		{"budget_above_threshold_high_effort", `{"type": "enabled", "budget_tokens": 50000}`, `{"effort": "high"}`},
		{"budget_medium_effort", mbMediumBudget, `{"effort": "medium"}`},
		{"budget_low_effort", mbLowBudget, `{"effort": "low"}`},
		{"budget_minimal_effort", `{"type": "enabled", "budget_tokens": 500}`, `{"effort": "minimal"}`},
		{"budget_at_exact_threshold_high", `{"type": "enabled", "budget_tokens": 4096}`, `{"effort": "high"}`},
		{"budget_just_below_high", `{"type": "enabled", "budget_tokens": 4095}`, `{"effort": "medium"}`},
		{"float_budget", `{"type": "enabled", "budget_tokens": 1024.5}`, `{"effort": "low"}`},
		{"non_dict_returns_none", `"enabled"`, mbAbsent},
		{"missing_budget_defaults_to_minimal", `{"type": "enabled"}`, `{"effort": "minimal"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mbField(t, mbReasoning(t, mbFreshTurn, tc.thinking, ""), "reasoning", tc.want)
		})
	}
}

// Ported from test_translate_request_turns_thinking_and_output_effort_into_reasoning.
func TestMessagesBridgeThinkingAndOutputEffortIntoReasoning(t *testing.T) {
	cases := []struct{ name, thinking, outputConfig, messages, want string }{
		{"disabled", `{"type": "disabled"}`, `{"effort": "high"}`, mbFreshTurn, `{"effort": "none"}`},
		{"between-fresh", `{"type": "between_tools"}`, `{"effort": "high"}`, mbFreshTurn, `{"effort": "none"}`},
		{"between-new-question-after-tool-calls", `{"type": "between_tools"}`, `{"effort": "high"}`, mbNewQuestionAfterToolCalls, `{"effort": "none"}`},
		{"between-tool-result", `{"type": "between_tools"}`, `{"effort": "high"}`, mbToolCallTurns, `{"effort": "high", "summary": "auto"}`},
		{"between-tool-result-split-from-text", `{"type": "between_tools"}`, `{"effort": "high"}`, mbToolResultSplitFromText,
			`{"effort": "high", "summary": "auto"}`},
		{"between-default", `{"type": "between_tools"}`, ``, mbToolCallTurns, `{"effort": "high", "summary": "auto"}`},
		{"between-tool-result-own-summary", `{"type": "between_tools", "summary": "concise"}`, `{"effort": "high"}`, mbToolCallTurns,
			`{"effort": "high", "summary": "concise"}`},
		{"between-tool-result-omitted", `{"type": "between_tools", "display": "omitted"}`, `{"effort": "high"}`, mbToolCallTurns, `{"effort": "high"}`},
		{"output-effort-alone", ``, `{"effort": "low"}`, mbFreshTurn, `{"effort": "low"}`},
		{"unknown-type-effort", `{"type": "future"}`, `{"effort": "low"}`, mbFreshTurn, `{"effort": "low"}`},
		{"adaptive-effort", `{"type": "adaptive"}`, `{"effort": "xhigh"}`, mbFreshTurn, `{"effort": "xhigh"}`},
		{"adaptive-default", `{"type": "adaptive"}`, ``, mbFreshTurn, `{"effort": "high"}`},
		{"enabled-stronger-effort-wins", mbLowBudget, `{"effort": "high"}`, mbFreshTurn, `{"effort": "high"}`},
		{"enabled-lower-effort-wins", mbMediumBudget, `{"effort": "low"}`, mbFreshTurn, `{"effort": "low"}`},
		{"enabled-unknown-effort-goes-to-the-target", mbMediumBudget, `{"effort": "turbo"}`, mbFreshTurn, `{"effort": "turbo"}`},
		{"nothing-set", ``, ``, mbFreshTurn, mbAbsent},
		{"unknown-type-alone", `{"type": "future"}`, ``, mbFreshTurn, mbAbsent},
		{"null-thinking-and-output-config", `null`, `null`, mbFreshTurn, mbAbsent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mbField(t, mbReasoning(t, tc.messages, tc.thinking, tc.outputConfig), "reasoning", tc.want)
		})
	}
}

// Ported from test_translate_thinking_to_reasoning_asks_for_the_summary_the_client_shows: the cases whose
// expectation does not depend on reasoning_auto_summary being on.
func TestMessagesBridgeReasoningSummaryTheClientShows(t *testing.T) {
	cases := []struct{ name, thinking, outputConfig, want string }{
		{"summarized", `{"type": "adaptive", "display": "summarized"}`, ``, `{"effort": "high", "summary": "auto"}`},
		{"updates", `{"type": "adaptive", "display": "updates"}`, ``, `{"effort": "high", "summary": "auto"}`},
		{"enabled", `{"type": "enabled", "budget_tokens": 1024, "display": "summarized"}`, ``, `{"effort": "low", "summary": "auto"}`},
		{"omitted", `{"type": "adaptive", "display": "omitted"}`, ``, `{"effort": "high"}`},
		{"summary-beats-display", `{"type": "adaptive", "summary": "detailed", "display": "summarized"}`, ``,
			`{"effort": "high", "summary": "detailed"}`},
		{"no-summary-asked", `{"type": "adaptive"}`, ``, `{"effort": "high"}`},
		{"disabled", `{"type": "disabled", "display": "summarized"}`, ``, `{"effort": "none"}`},
		{"between-fresh", `{"type": "between_tools", "display": "summarized"}`, ``, `{"effort": "none"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mbField(t, mbReasoning(t, mbFreshTurn, tc.thinking, tc.outputConfig), "reasoning", tc.want)
		})
	}
}

// Ported from the non-numeric budget tests of LiteLLM's reasoning_effort_utils (drop_params off).
func TestMessagesBridgeNonNumericThinkingBudgetAnswers400(t *testing.T) {
	for budget, typeName := range map[string]string{
		`"4096"`: "str", `null`: "NoneType", `true`: "bool", `{}`: "dict", `[1]`: "list",
	} {
		t.Run(budget, func(t *testing.T) {
			msg := mbRejected(t, mbRequest(t, `{"thinking": {"type": "enabled", "budget_tokens": `+budget+`}}`))
			want := "litellm.UnsupportedParamsError: thinking.budget_tokens must be a number, got " + typeName +
				". To drop it, set `litellm.drop_params=True`, or `drop_params: true` under `litellm_settings` on the proxy"
			if msg != want {
				t.Errorf("got  %q\nwant %q", msg, want)
			}
		})
	}
}
