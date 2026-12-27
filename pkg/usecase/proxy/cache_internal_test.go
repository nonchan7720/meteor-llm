package proxy

import (
	"encoding/json"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// TestHasOutput: what LiteLLM's is_response_without_output takes for an answer to keep in the cache.
func TestHasOutput(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		ct   hook.CallType
		body string
		want bool
	}{
		{hook.CallTypeCompletion, `{"choices":[{"message":{"role":"assistant","content":"x"}}]}`, true},
		{hook.CallTypeCompletion, `{"choices":[{"message":{"role":"assistant","content":""}}]}`, false},
		{hook.CallTypeCompletion, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[],"function_call":{}}}]}`, false},
		{hook.CallTypeCompletion, `{"choices":[{"message":{"role":"assistant","content":null,"reasoning_content":"hm"}}]}`, true},
		{hook.CallTypeCompletion, `{"choices":[{"message":{"role":"assistant","provider_specific_fields":{"thought_signatures":["a"],"citations":[]}}}]}`, false},
		{hook.CallTypeCompletion, `{"choices":[{"message":{"role":"assistant","provider_specific_fields":{"citations":["a"]}}}]}`, true},
		{hook.CallTypeCompletion, `{"choices":[{"text":""}]}`, true},
		{hook.CallTypeCompletion, `{"choices":[]}`, false},
		{hook.CallTypeResponses, `{"output":[{"type":"message","content":[]}]}`, true},
		{hook.CallTypeResponses, `{"output":[]}`, false},
		{hook.CallTypeAnthropicMessages, `{"content":[{"type":"text","text":""}]}`, false},
		{hook.CallTypeAnthropicMessages, `{"content":[{"type":"text","text":""},{"type":"thinking","thinking":"","signature":"s"}]}`, true},
		{hook.CallTypeAnthropicMessages, `{"content":[{"type":"tool_use","id":"t","name":"f","input":{}}]}`, true},
		{hook.CallTypeAnthropicMessages, `{"content":[]}`, false},
	} {
		var body map[string]any
		if err := json.Unmarshal([]byte(tt.body), &body); err != nil {
			t.Fatal(err)
		}
		if got := hasOutput(tt.ct, body); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.body, got, tt.want)
		}
	}
}
