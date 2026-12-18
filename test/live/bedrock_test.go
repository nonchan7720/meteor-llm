//go:build live && unix

package live

import (
	"fmt"
	"strings"
	"testing"
)

// ministackReplied reports whether text is MiniStack's mock answer from model: "[ministack mock
// anthropic <model>] ..." for InvokeModel of Claude, "[ministack mock <family> <model>] ..." for
// Converse: a deterministic reply, so these tests are not retried.
func ministackReplied(text, model string) bool {
	return strings.HasPrefix(text, "[ministack mock ") && strings.Contains(text, " "+model+"]")
}

// bedrockMessagesModels are the Bedrock deployments the Messages API reaches: Claude through
// InvokeModel, Nova through Converse (as LiteLLM's Messages to Chat Completions adapter).
var bedrockMessagesModels = []struct{ name, model string }{
	{bedrockModelName, bedrockModel},
	{novaModelName, novaModel},
}

// TestBedrockMessages: a Messages request to a Bedrock deployment goes to InvokeModel (Claude) or
// Converse (Nova), signed, and its answer comes back as the Messages API's, logged as the key
// owner's call.
func TestBedrockMessages(t *testing.T) {
	for _, m := range bedrockMessagesModels {
		t.Run(m.name, func(t *testing.T) {
			mark := logs.mark()
			var got messagesReply
			r, err := post(meteorURL, virtualKey, "/v1/messages", map[string]any{
				"model": m.name, "max_tokens": 100,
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
			case len(got.Content) == 0 || !ministackReplied(got.Content[0].Text, m.model):
				t.Errorf("content %+v", got.Content)
			case got.Usage.InputTokens <= 0 || got.Usage.OutputTokens <= 0:
				t.Errorf("usage %+v", got.Usage)
			}
			if err := checkLogged(mark, "anthropic_messages"); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestBedrockMessagesStream: the event stream of InvokeModelWithResponseStream (Claude) or
// ConverseStream (Nova) comes back as the Messages API's server-sent events.
func TestBedrockMessagesStream(t *testing.T) {
	for _, m := range bedrockMessagesModels {
		t.Run(m.name, func(t *testing.T) {
			mark := logs.mark()
			r, err := post(meteorURL, virtualKey, "/v1/messages", map[string]any{
				"model": m.name, "max_tokens": 100, "stream": true,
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
			if !ministackReplied(text.String(), m.model) {
				t.Errorf("streamed text %q", text.String())
			}
			if err := checkLogged(mark, "anthropic_messages"); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestBedrockResponses: a Responses request to a Bedrock deployment goes to Converse (as LiteLLM's
// chat bridge), for Claude and for Nova alike, and comes back as the Responses API's.
func TestBedrockResponses(t *testing.T) {
	for _, m := range []struct{ name, model string }{{bedrockModelName, bedrockModel}, {novaModelName, novaModel}} {
		t.Run(m.name, func(t *testing.T) {
			mark := logs.mark()
			var got responsesReply
			r, err := post(meteorURL, virtualKey, "/v1/responses", map[string]any{
				"model": m.name, "instructions": "Be brief.", "input": "Say hello.", "max_output_tokens": 100,
			})
			if err == nil {
				err = r.decode(&got)
			}
			switch {
			case err != nil:
				t.Fatal(err)
			case got.Object != "response" || got.Status != "completed":
				t.Errorf("object %q, status %q", got.Object, got.Status)
			case !ministackReplied(got.text(), m.model):
				t.Errorf("text %q", got.text())
			case got.Usage.InputTokens <= 0 || got.Usage.OutputTokens <= 0:
				t.Errorf("usage %+v", got.Usage)
			}
			if err := checkLogged(mark, "aresponses"); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestBedrockResponsesStream: ConverseStream's events come back as the Responses API's events.
func TestBedrockResponsesStream(t *testing.T) {
	mark := logs.mark()
	r, err := post(meteorURL, virtualKey, "/v1/responses", map[string]any{"model": novaModelName, "input": "Say hello.", "stream": true})
	if err != nil {
		t.Fatal(err)
	}
	evs, err := events(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) < 3 || evs[0].data["type"] != "response.created" || evs[len(evs)-1].data["type"] != "response.completed" {
		t.Fatalf("events %v", types(evs))
	}
	var deltas strings.Builder
	var done string
	for _, e := range evs {
		switch e.data["type"] {
		case "response.output_text.delta":
			fmt.Fprint(&deltas, e.data["delta"])
		case "response.output_text.done":
			done = fmt.Sprint(e.data["text"])
		}
	}
	if deltas.String() != done || !ministackReplied(done, novaModel) {
		t.Errorf("deltas %q, done %q", deltas.String(), done)
	}
	if err := checkLogged(mark, "aresponses"); err != nil {
		t.Error(err)
	}
}
