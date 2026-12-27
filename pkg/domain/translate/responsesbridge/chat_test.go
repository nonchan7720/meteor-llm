package responsesbridge_test

import (
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
)

// The fields of a Responses request that litellm.responses() does not name reach the Chat Completions
// call of the bridge as they are (_bridge_kwargs): the provider then maps them, or refuses them, as for
// a Chat Completions request.
func TestToChatRequestBridgesKwargs(t *testing.T) {
	body := map[string]any{
		"model":           "nova",
		"input":           "hi",
		"top_p":           0.5,
		"top_k":           5,
		"max_tokens":      7,
		"custom_field":    map[string]any{"a": 1},
		"client_metadata": map[string]any{"k": "v"},
		"moderation":      nil,
		"extra_body":      map[string]any{"b": 2},
	}
	_, chat, err := responsesbridge.ToChatRequest(body, "bedrock", "amazon.nova-lite-v1:0", translate.RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"top_p":        0.5,
		"top_k":        5,
		"max_tokens":   7,
		"custom_field": map[string]any{"a": 1},
		"extra_body":   map[string]any{"b": 2},
	}
	if !reflect.DeepEqual(chat, want) {
		t.Errorf("chat = %#v, want %#v", chat, want)
	}

	// The translation wins over a field of the same name.
	_, chat, err = responsesbridge.ToChatRequest(map[string]any{"input": "hi", "max_output_tokens": 9, "max_tokens": 7}, "bedrock", "m", translate.RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if chat["max_tokens"] != 9 {
		t.Errorf("max_tokens = %v, want 9", chat["max_tokens"])
	}
}

func TestToChatRequestRefusesUntranslatableFields(t *testing.T) {
	body := map[string]any{"input": "hi", "partial_images": 2, "max_tool_calls": 3}
	_, _, err := responsesbridge.ToChatRequest(body, "bedrock", "amazon.nova-lite-v1:0", translate.RequestOptions{})
	httpErr, ok := errors.AsType[*hook.HTTPError](err)
	if !ok || httpErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("err = %v, want a 400", err)
	}
	msg := httpErr.Detail.(string)
	// drop_params does not lift this refusal, so the message does not suggest it
	want := "the Responses API to Chat Completions bridge cannot translate max_tool_calls, partial_images for bedrock model amazon.nova-lite-v1:0"
	if msg != want {
		t.Errorf("message = %q, want %q", msg, want)
	}
}
