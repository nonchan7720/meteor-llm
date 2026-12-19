package messageschat

import (
	"encoding/json"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
)

// With drop_params, what a Bedrock model reached through Chat Completions cannot serve is left out
// instead of refusing the call. A thread to continue is still refused: dropping it would lose the
// conversation.
func TestRequestToChatDropParams(t *testing.T) {
	t.Parallel()
	const model = "bedrock/amazon.nova-pro-v1:0"
	base := `"model": "m", "max_tokens": 10, "messages": [{"role": "user", "content": "hi"}]`
	for _, tt := range []struct {
		name, body string
		absent     []string
		want       map[string]any
	}{
		{name: "thread", body: `{` + base + `, "thread": {"type": "new"}}`, absent: []string{"thread"}},
		{name: "audio", body: `{` + base + `, "audio": {"voice": "x"}, "modalities": ["text", "audio"]}`,
			absent: []string{"audio"}, want: map[string]any{"modalities": []any{"text"}}},
		{name: "mcp servers", body: `{` + base + `, "mcp_servers": [{"name": "s", "type": "url", "url": "https://x"}]}`,
			absent: []string{"mcp_servers"}},
		{name: "budget that is no number", body: `{` + base + `, "thinking": {"type": "enabled", "budget_tokens": "lots"}}`,
			absent: []string{"reasoning_effort"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var body map[string]any
			if err := json.Unmarshal([]byte(tt.body), &body); err != nil {
				t.Fatal(err)
			}
			if _, _, err := RequestToChat(body, model, translate.RequestOptions{}); err == nil {
				t.Fatal("no error without drop_params")
			}
			_, chat, err := RequestToChat(body, model, translate.RequestOptions{DropParams: true})
			if err != nil {
				t.Fatal(err)
			}
			for _, k := range tt.absent {
				if _, ok := chat[k]; ok {
					t.Errorf("%s kept: %v", k, chat)
				}
			}
			for k, v := range tt.want {
				got, _ := json.Marshal(chat[k])
				want, _ := json.Marshal(v)
				if string(got) != string(want) {
					t.Errorf("%s = %s, want %s", k, got, want)
				}
			}
		})
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(`{`+base+`, "thread": {"type": "continue", "previous_message_id": "m1"}}`), &body)
	if _, _, err := RequestToChat(body, model, translate.RequestOptions{DropParams: true}); err == nil {
		t.Error("a thread to continue is served")
	}
}
