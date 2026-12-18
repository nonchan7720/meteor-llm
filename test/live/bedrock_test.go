//go:build live && unix

package live

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// MiniStack answers InvokeModel of a Claude model with "[ministack mock anthropic <model>] ...":
// a deterministic reply, so these tests are not retried.
const ministackReply = "[ministack mock anthropic"

// TestBedrockMessages: a Messages request to a Bedrock deployment goes to InvokeModel, signed, and
// its answer comes back as the Messages API's, logged as the key owner's call.
func TestBedrockMessages(t *testing.T) {
	mark := logs.mark()
	var got messagesReply
	r, err := post(meteorURL, virtualKey, "/v1/messages", map[string]any{
		"model": bedrockModelName, "max_tokens": 100,
		"system":   []any{map[string]any{"type": "text", "text": "Be brief.", "cache_control": map[string]any{"type": "ephemeral", "scope": "global"}}},
		"messages": []any{map[string]any{"role": "user", "content": "Say hello."}},
	})
	if err == nil {
		err = r.decode(&got)
	}
	switch {
	case err != nil:
		t.Fatal(err)
	case got.Type != "message" || got.Role != "assistant":
		t.Errorf("type %q, role %q", got.Type, got.Role)
	case len(got.Content) == 0 || !strings.Contains(got.Content[0].Text, ministackReply+" "+bedrockModel):
		t.Errorf("content %+v", got.Content)
	case got.Usage.InputTokens <= 0 || got.Usage.OutputTokens <= 0:
		t.Errorf("usage %+v", got.Usage)
	}
	if err := checkLogged(mark, "anthropic_messages"); err != nil {
		t.Error(err)
	}
}

// TestBedrockMessagesStream: InvokeModelWithResponseStream's event stream comes back as the
// Messages API's server-sent events.
func TestBedrockMessagesStream(t *testing.T) {
	mark := logs.mark()
	r, err := post(meteorURL, virtualKey, "/v1/messages", map[string]any{
		"model": bedrockModelName, "max_tokens": 100, "stream": true,
		"messages": []any{map[string]any{"role": "user", "content": "Say hello."}},
	})
	if err != nil {
		t.Fatal(err)
	}
	evs, err := events(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) < 4 || evs[0].name != "message_start" || evs[len(evs)-1].name != "message_stop" {
		t.Fatalf("events %v", types(evs))
	}
	var text strings.Builder
	for _, e := range evs {
		if typ, _ := e.data["type"].(string); typ != e.name {
			t.Errorf("event %q has type %q", e.name, typ)
		}
		if d, ok := e.data["delta"].(map[string]any); ok && d["type"] == "text_delta" {
			fmt.Fprint(&text, d["text"])
		}
	}
	if !strings.Contains(text.String(), ministackReply) {
		t.Errorf("streamed text %q", text.String())
	}
	if err := checkLogged(mark, "anthropic_messages"); err != nil {
		t.Error(err)
	}
}

// TestBedrockResponses: the Responses API is not sent to a Bedrock deployment of Claude yet (LiteLLM
// sends it through Converse), so it is refused before anything is sent.
func TestBedrockResponses(t *testing.T) {
	r, err := post(meteorURL, virtualKey, "/v1/responses", map[string]any{"model": bedrockModelName, "input": "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if r.status != http.StatusBadRequest || !strings.Contains(string(r.body), "Converse") {
		t.Errorf("HTTP %d: %s", r.status, truncate(r.body))
	}
}
