package messagesbridge_test

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
)

const (
	freshTurn    = `{"role": "user", "content": "What is the weather in Denver?"}`
	toolCallTurn = freshTurn + `,
	  {"role": "assistant", "content": [{"type": "tool_use", "id": "toolu_1", "name": "weather", "input": {"city": "Denver"}}]}`
	toolCallTurns = toolCallTurn + `,
	  {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_1", "content": "Sunny"}, {"type": "text", "text": "Keep it short."}]}`
	newQuestionAfterToolCalls = toolCallTurns + `,
	  {"role": "assistant", "content": "It is sunny."}, {"role": "user", "content": [{"type": "text", "text": "And tomorrow?"}]}`
	toolResultSplitFromText = toolCallTurn + `,
	  {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_1", "content": "Sunny"}]}, {"role": "user", "content": "Keep it short."}`
	lowBudget    = `{"type": "enabled", "budget_tokens": 1024}`
	mediumBudget = `{"type": "enabled", "budget_tokens": 2048}`
)

// reasoning is the reasoning the thinking and output_config (JSON, empty for unset) translate to.
func reasoning(t *testing.T, messages, thinking, outputConfig string) map[string]any {
	t.Helper()
	fields := `{"messages": [` + messages + `]`
	if thinking != "" {
		fields += `, "thinking": ` + thinking
	}
	if outputConfig != "" {
		fields += `, "output_config": ` + outputConfig
	}
	return mustTranslate(t, request(t, fields+`}`))
}

// Ported from TestTranslateThinkingToReasoning (with reasoning_auto_summary off, LiteLLM's default).
func TestMessagesBridgeThinkingBudgetToEffort(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, thinking, want string }{
		{"budget_high_effort", `{"type": "enabled", "budget_tokens": 10000}`, `{"effort": "high"}`},
		{"budget_above_threshold_high_effort", `{"type": "enabled", "budget_tokens": 50000}`, `{"effort": "high"}`},
		{"budget_medium_effort", mediumBudget, `{"effort": "medium"}`},
		{"budget_low_effort", lowBudget, `{"effort": "low"}`},
		{"budget_minimal_effort", `{"type": "enabled", "budget_tokens": 500}`, `{"effort": "minimal"}`},
		{"budget_at_exact_threshold_high", `{"type": "enabled", "budget_tokens": 4096}`, `{"effort": "high"}`},
		{"budget_just_below_high", `{"type": "enabled", "budget_tokens": 4095}`, `{"effort": "medium"}`},
		{"float_budget", `{"type": "enabled", "budget_tokens": 1024.5}`, `{"effort": "low"}`},
		{"non_dict_returns_none", `"enabled"`, absent},
		{"missing_budget_defaults_to_minimal", `{"type": "enabled"}`, `{"effort": "minimal"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			field(t, reasoning(t, freshTurn, tc.thinking, ""), "reasoning", tc.want)
		})
	}
}

// Ported from test_translate_request_turns_thinking_and_output_effort_into_reasoning.
func TestMessagesBridgeThinkingAndOutputEffortIntoReasoning(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, thinking, outputConfig, messages, want string }{
		{"disabled", `{"type": "disabled"}`, `{"effort": "high"}`, freshTurn, `{"effort": "none"}`},
		{"between-fresh", `{"type": "between_tools"}`, `{"effort": "high"}`, freshTurn, `{"effort": "none"}`},
		{"between-new-question-after-tool-calls", `{"type": "between_tools"}`, `{"effort": "high"}`, newQuestionAfterToolCalls, `{"effort": "none"}`},
		{"between-tool-result", `{"type": "between_tools"}`, `{"effort": "high"}`, toolCallTurns, `{"effort": "high", "summary": "auto"}`},
		{"between-tool-result-split-from-text", `{"type": "between_tools"}`, `{"effort": "high"}`, toolResultSplitFromText,
			`{"effort": "high", "summary": "auto"}`},
		{"between-default", `{"type": "between_tools"}`, ``, toolCallTurns, `{"effort": "medium", "summary": "auto"}`},
		{"between-tool-result-own-summary", `{"type": "between_tools", "summary": "concise"}`, `{"effort": "high"}`, toolCallTurns,
			`{"effort": "high", "summary": "concise"}`},
		{"between-tool-result-omitted", `{"type": "between_tools", "display": "omitted"}`, `{"effort": "high"}`, toolCallTurns, `{"effort": "high"}`},
		{"output-effort-alone", ``, `{"effort": "low"}`, freshTurn, `{"effort": "low"}`},
		{"unknown-type-effort", `{"type": "future"}`, `{"effort": "low"}`, freshTurn, `{"effort": "low"}`},
		{"adaptive-effort", `{"type": "adaptive"}`, `{"effort": "xhigh"}`, freshTurn, `{"effort": "xhigh"}`},
		{"adaptive-default", `{"type": "adaptive"}`, ``, freshTurn, `{"effort": "medium"}`},
		{"enabled-stronger-effort-is-the-budget's", lowBudget, `{"effort": "high"}`, freshTurn, `{"effort": "low"}`},
		{"enabled-lower-effort-wins", mediumBudget, `{"effort": "low"}`, freshTurn, `{"effort": "low"}`},
		{"enabled-unknown-effort-goes-to-the-target", mediumBudget, `{"effort": "turbo"}`, freshTurn, `{"effort": "turbo"}`},
		{"nothing-set", ``, ``, freshTurn, absent},
		{"unknown-type-alone", `{"type": "future"}`, ``, freshTurn, absent},
		{"null-thinking-and-output-config", `null`, `null`, freshTurn, absent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			field(t, reasoning(t, tc.messages, tc.thinking, tc.outputConfig), "reasoning", tc.want)
		})
	}
}

// Ported from test_translate_thinking_to_reasoning_asks_for_the_summary_the_client_shows: the cases whose
// expectation does not depend on reasoning_auto_summary being on.
func TestMessagesBridgeReasoningSummaryTheClientShows(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, thinking, outputConfig, want string }{
		{"summarized", `{"type": "adaptive", "display": "summarized"}`, ``, `{"effort": "medium", "summary": "auto"}`},
		{"updates", `{"type": "adaptive", "display": "updates"}`, ``, `{"effort": "medium", "summary": "auto"}`},
		{"enabled", `{"type": "enabled", "budget_tokens": 1024, "display": "summarized"}`, ``, `{"effort": "low", "summary": "auto"}`},
		{"omitted", `{"type": "adaptive", "display": "omitted"}`, ``, `{"effort": "medium"}`},
		{"summary-beats-display", `{"type": "adaptive", "summary": "detailed", "display": "summarized"}`, ``,
			`{"effort": "medium", "summary": "detailed"}`},
		{"no-summary-asked", `{"type": "adaptive"}`, ``, `{"effort": "medium"}`},
		{"disabled", `{"type": "disabled", "display": "summarized"}`, ``, `{"effort": "none"}`},
		{"between-fresh", `{"type": "between_tools", "display": "summarized"}`, ``, `{"effort": "none"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			field(t, reasoning(t, freshTurn, tc.thinking, tc.outputConfig), "reasoning", tc.want)
		})
	}
}

// Ported from the non-numeric budget tests of LiteLLM's reasoning_effort_utils (drop_params off).
func TestMessagesBridgeNonNumericThinkingBudgetAnswers400(t *testing.T) {
	t.Parallel()
	for budget, typeName := range map[string]string{
		`"4096"`: "string", `null`: "null", `true`: "boolean", `{}`: "object", `[1]`: "array",
	} {
		t.Run(budget, func(t *testing.T) {
			msg := rejected(t, request(t, `{"thinking": {"type": "enabled", "budget_tokens": `+budget+`}}`))
			want := "thinking.budget_tokens must be a number, got " + typeName + ". " + translate.DropParamsHint
			if msg != want {
				t.Errorf("got  %q\nwant %q", msg, want)
			}
		})
	}
}
