package converse_test

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/converse"
)

func TestRelays(t *testing.T) {
	t.Parallel()
	chunk := func(choice map[string]any) map[string]any {
		return map[string]any{"choices": []any{choice}}
	}
	delta := func(d map[string]any) map[string]any { return chunk(map[string]any{"index": 0, "delta": d}) }
	tests := []struct {
		name      string
		chunk     map[string]any
		roleGiven bool
		want      bool
	}{
		{"text", delta(map[string]any{"content": "hi"}), true, true},
		{"empty text of a contentBlockStop", delta(map[string]any{"content": "", "role": "assistant"}), true, false},
		{"first role", delta(map[string]any{"content": "", "role": "assistant"}), false, true},
		{"tool call", delta(map[string]any{"content": "", "tool_calls": []any{map[string]any{}}}), true, true},
		{"reasoning", delta(map[string]any{"reasoning_content": "r"}), true, true},
		{"thinking blocks", delta(map[string]any{"thinking_blocks": []any{map[string]any{}}}), true, true},
		{"finish", chunk(map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}), true, true},
		{"usage", map[string]any{"choices": []any{map[string]any{"delta": map[string]any{}}}, "usage": map[string]any{}}, true, true},
		{"nothing", delta(map[string]any{}), false, false},
		{"no choices", map[string]any{"choices": []any{}}, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := converse.Relays(tt.chunk, tt.roleGiven); got != tt.want {
				t.Fatalf("Relays = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestStreamException(t *testing.T) {
	t.Parallel()
	tests := []struct {
		typ, body   string
		wantStatus  int
		wantMessage string
	}{
		{"throttlingException", `{"message":"slow down"}`, 429, `throttlingException {"message":"slow down"}`},
		{"modelStreamErrorException", `{}`, 424, `modelStreamErrorException {}`},
		{"unknownException", `{}`, 400, `unknownException {}`},
		{"", "raw", 400, "raw"},
	}
	for _, tt := range tests {
		status, message := converse.StreamException(tt.typ, tt.body)
		if status != tt.wantStatus || message != tt.wantMessage {
			t.Errorf("StreamException(%q, %q) = %d %q, want %d %q", tt.typ, tt.body, status, message, tt.wantStatus, tt.wantMessage)
		}
	}
}
