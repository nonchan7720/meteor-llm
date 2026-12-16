package responsesbridge

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// Ported from LiteLLM tests/unit/llms/anthropic/chat/test_anthropic_chat_transformation.py
// (test_calculate_usage_*).
func TestRbCalculateUsage(t *testing.T) {
	ptr := func(s string) *string { return &s }
	tests := []struct {
		name          string
		usage         string
		reasoning     *string
		content       string
		wantPrompt    int64
		wantComplete  int64
		wantReasoning *int64
		wantText      *int64
	}{
		{
			name:      "clamps text tokens when the reasoning estimate exceeds the output",
			usage:     `{"input_tokens": 10, "output_tokens": 1}`,
			reasoning: ptr("This reasoning text intentionally tokenizes above one output token."),
			content:   `[]`, wantPrompt: 10, wantComplete: 1, wantReasoning: new(int64(1)), wantText: new(int64(0)),
		},
		{
			name:       "prefers provider reported thinking tokens",
			usage:      `{"input_tokens": 32, "output_tokens": 421, "output_tokens_details": {"thinking_tokens": 372}}`,
			reasoning:  ptr(""),
			content:    `[{"type": "thinking", "thinking": "", "signature": "sig"}, {"type": "text", "text": "10"}]`,
			wantPrompt: 32, wantComplete: 421, wantReasoning: new(int64(372)), wantText: new(int64(49)),
		},
		{
			name:      "provider thinking tokens win over the visible reasoning estimate",
			usage:     `{"input_tokens": 50, "output_tokens": 811, "output_tokens_details": {"thinking_tokens": 747}}`,
			reasoning: ptr("short visible reasoning that tokenizes to far fewer than 747 tokens"),
			content:   `[]`, wantPrompt: 50, wantComplete: 811, wantReasoning: new(int64(747)), wantText: new(int64(64)),
		},
		{
			name: "sums provider thinking tokens across iterations",
			usage: `{"input_tokens": 10, "output_tokens": 300, "iterations": [
				{"input_tokens": 5, "output_tokens": 100, "output_tokens_details": {"thinking_tokens": 60}},
				{"input_tokens": 5, "output_tokens": 200, "output_tokens_details": {"thinking_tokens": 90}}]}`,
			content: `[]`, wantPrompt: 10, wantComplete: 300, wantReasoning: new(int64(150)), wantText: new(int64(150)),
		},
		{
			name: "falls back when only some iterations report thinking tokens",
			usage: `{"input_tokens": 10, "output_tokens": 300, "output_tokens_details": {"thinking_tokens": 240}, "iterations": [
				{"input_tokens": 5, "output_tokens": 100, "output_tokens_details": {"thinking_tokens": 60}},
				{"input_tokens": 5, "output_tokens": 200}]}`,
			content: `[]`, wantPrompt: 10, wantComplete: 300, wantReasoning: new(int64(240)), wantText: new(int64(60)),
		},
		{
			name: "unknown split when only some iterations report thinking tokens",
			usage: `{"input_tokens": 10, "output_tokens": 300, "iterations": [
				{"input_tokens": 5, "output_tokens": 100, "output_tokens_details": {"thinking_tokens": 60}},
				{"input_tokens": 5, "output_tokens": 200}]}`,
			reasoning:  ptr(""),
			content:    `[{"type": "thinking", "thinking": "", "signature": "sig"}]`,
			wantPrompt: 10, wantComplete: 300,
		},
		{
			name:       "unknown split when thinking ran without a count",
			usage:      `{"input_tokens": 32, "output_tokens": 580}`,
			reasoning:  ptr(""),
			content:    `[{"type": "redacted_thinking", "data": "encrypted"}, {"type": "text", "text": "10"}]`,
			wantPrompt: 32, wantComplete: 580,
		},
		{
			name:    "without thinking all output is text",
			usage:   `{"input_tokens": 32, "output_tokens": 171}`,
			content: `[{"type": "text", "text": "10"}]`, wantPrompt: 32, wantComplete: 171,
			wantReasoning: new(int64(0)), wantText: new(int64(171)),
		},
		{
			name:    "ignores malformed provider thinking tokens",
			usage:   `{"input_tokens": 32, "output_tokens": 100, "output_tokens_details": {"thinking_tokens": "not-a-number"}}`,
			content: `[]`, wantPrompt: 32, wantComplete: 100, wantReasoning: new(int64(0)), wantText: new(int64(100)),
		},
		{
			name: "cache creation and cache reads count as prompt tokens",
			usage: `{"input_tokens": 3, "output_tokens": 550, "cache_creation_input_tokens": 12304,
				"cache_read_input_tokens": 0}`,
			content: `[]`, wantPrompt: 12307, wantComplete: 550, wantReasoning: new(int64(0)), wantText: new(int64(550)),
		},
		{
			name:    "null counts are zero",
			usage:   `{"input_tokens": null, "output_tokens": 43, "cache_creation_input_tokens": null, "cache_read_input_tokens": null}`,
			content: `[]`, wantPrompt: 0, wantComplete: 43, wantReasoning: new(int64(0)), wantText: new(int64(43)),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wrapper := rbTestDecode(t, `{"usage": `+tt.usage+`, "content": `+tt.content+`}`)
			usage, _ := pyvalue.Object(wrapper["usage"])
			content, _ := pyvalue.Array(wrapper["content"])
			got := rbCalculateUsage(usage, tt.reasoning, content)
			if got.promptTokens != tt.wantPrompt || got.completionTokens != tt.wantComplete {
				t.Errorf("prompt/completion = %d/%d, want %d/%d", got.promptTokens, got.completionTokens, tt.wantPrompt, tt.wantComplete)
			}
			rbTestEqualPtr(t, "reasoning_tokens", got.reasoningTokens, tt.wantReasoning)
			rbTestEqualPtr(t, "text_tokens", got.textTokens, tt.wantText)
		})
	}
}

func rbTestEqualPtr(t *testing.T, name string, got, want *int64) {
	t.Helper()
	switch {
	case got == nil && want == nil:
	case got == nil || want == nil:
		t.Errorf("%s = %v, want %v", name, got, want)
	case *got != *want:
		t.Errorf("%s = %d, want %d", name, *got, *want)
	}
}

// The Responses usage of a chat usage (transform_chat_completion_usage_to_responses_usage): an
// unknown thinking/text split reports zero reasoning tokens and no text tokens.
func TestRbResponsesUsage(t *testing.T) {
	known := rbCalculateUsage(map[string]any{
		"input_tokens": int64(3), "output_tokens": int64(10), "cache_creation_input_tokens": int64(5),
		"cache_read_input_tokens": int64(7),
	}, nil, nil)
	rbTestEqualJSON(t, rbResponsesUsage(&known), `{"input_tokens": 15, "output_tokens": 10, "total_tokens": 25,
		"input_tokens_details": {"cached_tokens": 7, "text_tokens": 3, "cache_write_tokens": 5},
		"output_tokens_details": {"reasoning_tokens": 0, "text_tokens": 10}}`)

	unknown := rbCalculateUsage(map[string]any{"input_tokens": int64(32), "output_tokens": int64(580)}, nil,
		[]any{map[string]any{"type": "redacted_thinking", "data": "x"}})
	rbTestEqualJSON(t, rbResponsesUsage(&unknown), `{"input_tokens": 32, "output_tokens": 580, "total_tokens": 612,
		"input_tokens_details": {"cached_tokens": 0, "text_tokens": 32, "cache_write_tokens": 0},
		"output_tokens_details": {"reasoning_tokens": 0}}`)

	rbTestEqualJSON(t, rbResponsesUsage(nil), `{"input_tokens": 0, "output_tokens": 0, "total_tokens": 0}`)
}
