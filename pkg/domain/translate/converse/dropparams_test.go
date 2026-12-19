package converse

import (
	"encoding/json"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
)

// With drop_params, what Converse or the model has no equivalent for is left out instead of
// refusing the call; a forced tool choice the model cannot honour becomes auto, and a thinking
// budget that is no number leaves the effort to the model.
func TestMapParamsDropParams(t *testing.T) {
	t.Parallel()
	const model = "anthropic.claude-fable-5-1"
	for _, tt := range []struct {
		name string
		chat map[string]any
		want string
	}{
		{"sampling", map[string]any{"temperature": 0.5, "top_p": 0.9}, `{}`},
		{"tool_choice none", map[string]any{"tool_choice": "none"}, `{}`},
		{"forced tool use", map[string]any{"tool_choice": "required"}, `{"tool_choice":{"auto":{}}}`},
		{"named tool", map[string]any{"tool_choice": map[string]any{"type": "function", "function": map[string]any{"name": "f"}}},
			`{"tool_choice":{"auto":{}}}`},
		{"service tier", map[string]any{"service_tier": "scale"}, `{}`},
		{"budget that is no number", map[string]any{"thinking": map[string]any{"type": "enabled", "budget_tokens": "lots"}},
			`{"thinking":{"type":"adaptive"}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := MapParams(model, tt.chat, translate.RequestOptions{}); err == nil {
				t.Fatal("no error without drop_params")
			}
			got, err := MapParams(model, tt.chat, translate.RequestOptions{DropParams: true})
			if err != nil {
				t.Fatal(err)
			}
			delete(got, "maxTokens")
			b, _ := json.Marshal(got)
			if string(b) != tt.want {
				t.Errorf("got %s, want %s", b, tt.want)
			}
		})
	}
}

func TestRequestDropsTopK(t *testing.T) {
	t.Parallel()
	const model = "anthropic.claude-fable-5-1"
	messages := []any{map[string]any{"role": "user", "content": "Hello"}}
	if _, err := Request(model, messages, map[string]any{"top_k": 5}, translate.RequestOptions{}); err == nil {
		t.Fatal("no error without drop_params")
	}
	got, err := Request(model, messages, map[string]any{"top_k": 5}, translate.RequestOptions{DropParams: true})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(got); json.Valid(b) && got["additionalModelRequestFields"] != nil {
		t.Errorf("top_k sent: %s", b)
	}
}
