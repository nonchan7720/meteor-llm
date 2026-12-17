package responsesbridge

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
)

// With drop_params, what Anthropic has no equivalent for is left out instead of refusing the call:
// a parameter the model does not take, sampling it removed, a tier it does not serve; a forced tool
// choice the model cannot honour becomes auto.
func TestRbDropParams(t *testing.T) {
	const model = "claude-opus-5-5"
	for _, tt := range []struct {
		name, body, want string
	}{
		{"verbosity", `{"input": "Hi", "text": {"verbosity": "low"}}`, `{}`},
		{"sampling", `{"input": "Hi", "temperature": 0.5, "top_p": 0.9}`, `{}`},
		{"service tier", `{"input": "Hi", "service_tier": "flex"}`, `{}`},
		{"forced tool use", `{"input": "Hi", "tool_choice": "required", "parallel_tool_calls": false,
			"tools": [{"type": "function", "name": "f", "parameters": {"type": "object"}}]}`,
			`{"tool_choice": {"type": "auto", "disable_parallel_tool_use": true}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := rbTestDecode(t, tt.body)
			if _, err := ToAnthropicRequest(body, model, translate.RequestOptions{}); err == nil {
				t.Fatal("refused without drop_params: no error")
			}
			got, err := ToAnthropicRequest(body, model, translate.RequestOptions{DropParams: true})
			if err != nil {
				t.Fatal(err)
			}
			picked := map[string]any{}
			for _, k := range []string{"temperature", "top_p", "service_tier", "tool_choice", "verbosity", "output_config"} {
				if v, ok := got[k]; ok {
					picked[k] = v
				}
			}
			rbTestEqualJSON(t, picked, tt.want)
		})
	}
}
