package tokens_test

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
)

// A block LiteLLM cannot count makes its whole estimate fail, which its router reads as 0.
func TestInputOfAnUnknownBlock(t *testing.T) {
	t.Parallel()
	body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "text", "text": "hi"}, map[string]any{"type": "hologram"},
	}}}}
	if got := tokens.NewCounter(runes).Input(hook.CallTypeAnthropicMessages, body); got != 0 {
		t.Errorf("%d, want 0", got)
	}
}

// A tool added by its definition is not counted (LiteLLM renders it as OpenAI's function namespace):
// the request is estimated at 0.
func TestInputOfAToolDefinition(t *testing.T) {
	t.Parallel()
	body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "text", "text": "hi"},
		map[string]any{"type": "tool_addition", "tool": map[string]any{"type": "tool_definition", "definition": map[string]any{"name": "f"}}},
	}}}}
	if got := tokens.NewCounter(runes).Input(hook.CallTypeAnthropicMessages, body); got != 0 {
		t.Errorf("%d, want 0", got)
	}
}

// runes counts a character a token.
func runes(text string) int { return utf8.RuneCountInString(text) }

// A text is encoded 1024 characters at a time, as LiteLLM encodes it.
func TestCountInChunks(t *testing.T) {
	t.Parallel()
	var chunks []int
	c := tokens.NewCounter(func(text string) int {
		chunks = append(chunks, utf8.RuneCountInString(text))
		return 1
	})
	if got := c.Count(strings.Repeat("あ", 3000)); got != 3 || !slices.Equal(chunks, []int{1024, 1024, 952}) {
		t.Errorf("%d from chunks %v, want 3 from 1024, 1024, 952", got, chunks)
	}
}

// A text over 4 million characters is counted from 16 evenly spaced samples of 250 000 and scaled
// to its length.
func TestCountExtrapolates(t *testing.T) {
	t.Parallel()
	sampled := 0
	c := tokens.NewCounter(func(text string) int {
		sampled += utf8.RuneCountInString(text)
		return utf8.RuneCountInString(text) / 2
	})
	if got := c.Count(strings.Repeat("a", 5_000_000)); got != 2_500_000 || sampled != 4_000_000 {
		t.Errorf("%d from %d characters, want 2500000 from 4000000", got, sampled)
	}
}

// An inline image is counted by its size: 85 plus 170 for each 512-pixel tile of the image scaled
// to fit 768 pixels on its short side and 2000 on its long one.
func TestImageTokens(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ w, h, want int }{
		{512, 512, 85 + 170},
		{1024, 1024, 85 + 170*4}, // 768x768: 2x2 tiles
		{4000, 1000, 85 + 170*4}, // 3072x768, then 2000x500 for the long side: 4x1
		{100, 3000, 85 + 170*4},  // 768x23040, then 66x2000: 1x4
	} {
		if got := tokens.ImageTokens(tc.w, tc.h); got != tc.want {
			t.Errorf("%dx%d: %d, want %d", tc.w, tc.h, got, tc.want)
		}
	}
}

// The prompt of a Responses request, counted as LiteLLM estimates a cut stream's usage: its
// instructions and input as chat messages, each with its overhead, and the reply's.
func TestResponsesPrompt(t *testing.T) {
	t.Parallel()
	c := tokens.NewCounter(runes)
	for _, tt := range []struct {
		name string
		body map[string]any
		want int
	}{
		// 3 + "user" + "hi" + 3
		{"string", map[string]any{"input": "hi"}, 3 + 4 + 2 + 3},
		{"instructions", map[string]any{"instructions": "be", "input": "hi"}, 3 + 6 + 2 + 3 + 4 + 2 + 3},
		{"items", map[string]any{"input": []any{
			map[string]any{"role": "user", "content": "hi"},
			map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "yo"}}},
			map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "go"}}},
		}}, 3 + 4 + 2 + 3 + 9 + 2 + 3 + 4 + 2 + 3},
		{"tool output", map[string]any{"input": []any{
			map[string]any{"type": "function_call_output", "call_id": "c", "output": "42"},
		}}, 3 + 4 + 2 + 1 + 3},
	} {
		if got := c.ResponsesPrompt(tt.body); got != tt.want {
			t.Errorf("%s: %d, want %d", tt.name, got, tt.want)
		}
	}
}

// The prompt of chat messages, counted as LiteLLM's chat stream estimates the usage of a stream
// that failed: each message with its overhead, and the reply's; messages it cannot count are 0.
func TestChatPrompt(t *testing.T) {
	t.Parallel()
	c := tokens.NewCounter(runes)
	for _, tt := range []struct {
		name     string
		messages []any
		want     int
	}{
		{"one", []any{map[string]any{"role": "user", "content": "hi"}}, 3 + 4 + 2 + 3},
		{"blocks", []any{
			map[string]any{"role": "system", "content": "be"},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "hi"}}},
		}, 3 + 6 + 2 + 3 + 4 + 2 + 3},
		{"none", nil, 3},
	} {
		if got := c.ChatPrompt(tt.messages); got != tt.want {
			t.Errorf("%s: %d, want %d", tt.name, got, tt.want)
		}
	}
}

// A model since gpt-4o has the newer encoding, whatever names its provider; a deployment says its base model.
func TestCounterFor(t *testing.T) {
	t.Parallel()
	c := tokens.NewCounter(func(string) int { return 1 }).WithNewer(func(string) int { return 2 })
	for model, want := range map[string]int{
		"gpt-4o-mini": 2, "openai/gpt-4o": 2, "azure/eu/gpt-4.1": 2, "gpt-5.2": 2, "gpt-41": 2, "o3": 2, "o4-mini-x": 2, "gpt-10": 2, "gpt-chat-latest": 2, "ft:gpt-4o:x": 2,
		"gpt-4": 1, "gpt-4-turbo": 1, "gpt-35-turbo": 1, "gpt-3.5-turbo": 1, "gpt-upstream": 1, "o1x": 1, "openai/gpt-oss-20b": 1, "anthropic.claude-3": 1, "": 1,
	} {
		if got := c.For(model).Count("a"); got != want {
			t.Errorf("%s: %d", model, got)
		}
	}
	if c.ForDeployment("mine", "azure/gpt-4o").Count("a") != 2 || c.ForDeployment("mine", "").Count("a") != 1 || c.ForDeployment("gpt-4o", "").Count("a") != 2 {
		t.Error("the base model does not count")
	}
}
