package bedrockinvoke

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
)

// With drop_params, what InvokeModel or the model cannot serve is left out instead of refusing the
// call. A thread to continue is still refused: dropping it would lose the conversation.
func TestInvokeRequestDropParams(t *testing.T) {
	t.Parallel()
	const model = "anthropic.claude-fable-5-1"
	base := `"max_tokens": 100, "messages": [{"role": "user", "content": "hi"}]`
	for _, tt := range []struct {
		name, body string
		absent     []string
		want       map[string]string
	}{
		{name: "thread", body: `{` + base + `, "thread": {"type": "new"}}`, absent: []string{"thread"}},
		{name: "diagnostics", body: `{` + base + `, "diagnostics": {"x": 1}}`, absent: []string{"diagnostics"}},
		{name: "speed", body: `{` + base + `, "speed": "fast"}`, absent: []string{"speed"}},
		{name: "sampling", body: `{` + base + `, "temperature": 0.5, "top_p": 0.9, "top_k": 5}`,
			absent: []string{"temperature", "top_p", "top_k"}},
		{name: "budget that is no number", body: `{` + base + `, "thinking": {"type": "enabled", "budget_tokens": "lots"}}`,
			absent: []string{"output_config"}, want: map[string]string{"thinking": `{"type":"adaptive"}`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var body map[string]any
			if err := json.Unmarshal([]byte(tt.body), &body); err != nil {
				t.Fatal(err)
			}
			if _, err := InvokeRequest(model, body, http.Header{}, translate.RequestOptions{}); err == nil {
				t.Fatal("no error without drop_params")
			}
			got, err := InvokeRequest(model, body, http.Header{}, translate.RequestOptions{DropParams: true})
			if err != nil {
				t.Fatal(err)
			}
			for _, k := range tt.absent {
				if _, ok := got.Body[k]; ok {
					t.Errorf("%s kept: %v", k, got.Body)
				}
				if _, ok := got.Logged[k]; ok {
					t.Errorf("%s logged: %v", k, got.Logged)
				}
			}
			for k, want := range tt.want {
				if b, _ := json.Marshal(got.Body[k]); string(b) != want {
					t.Errorf("%s = %s, want %s", k, b, want)
				}
			}
		})
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(`{`+base+`, "thread": {"type": "continue"}}`), &body)
	if _, err := InvokeRequest(model, body, http.Header{}, translate.RequestOptions{DropParams: true}); err == nil {
		t.Error("a thread to continue is served")
	}
}
