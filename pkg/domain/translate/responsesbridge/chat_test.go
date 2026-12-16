package responsesbridge_test

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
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
	}
	_, chat, err := responsesbridge.ToChatRequest(body, "bedrock", "amazon.nova-lite-v1:0")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"top_p":        0.5,
		"top_k":        5,
		"max_tokens":   7,
		"custom_field": map[string]any{"a": 1},
	}
	if !reflect.DeepEqual(chat, want) {
		t.Errorf("chat = %#v, want %#v", chat, want)
	}

	// The translation wins over a field of the same name.
	_, chat, err = responsesbridge.ToChatRequest(map[string]any{"input": "hi", "max_output_tokens": 9, "max_tokens": 7}, "bedrock", "m")
	if err != nil {
		t.Fatal(err)
	}
	if chat["max_tokens"] != 9 {
		t.Errorf("max_tokens = %v, want 9", chat["max_tokens"])
	}
}

func TestToChatRequestRefusesUntranslatableFields(t *testing.T) {
	body := map[string]any{"input": "hi", "partial_images": 2, "max_tool_calls": 3}
	_, _, err := responsesbridge.ToChatRequest(body, "bedrock", "amazon.nova-lite-v1:0")
	httpErr, ok := errors.AsType[*hook.HTTPError](err)
	if !ok || httpErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("err = %v, want a 400", err)
	}
	msg := httpErr.Detail.(map[string]any)["error"].(map[string]any)["message"].(string)
	want := "bedrock does not support parameters: ['max_tool_calls', 'partial_images'], for model=amazon.nova-lite-v1:0. " +
		"The Responses API to chat completions bridge cannot translate them."
	if !strings.HasPrefix(msg, want) {
		t.Errorf("message = %q, want it to start with %q", msg, want)
	}
}
