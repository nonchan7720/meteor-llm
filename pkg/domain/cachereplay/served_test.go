package cachereplay_test

import (
	"encoding/json"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cachereplay"
)

// A Responses API entry holds a chat response when it looks like one
// (_is_chat_completion_cached_dict).
func TestIsChatCompletion(t *testing.T) {
	t.Parallel()
	for stored, want := range map[string]bool{
		`{"id":"resp_1","object":"response","output":[]}`:        false,
		`{"id":"chatcmpl-1","object":"response","choices":[]}`:   false,
		`{"id":"chatcmpl-1","choices":[]}`:                       true,
		`{"id":"msg_1","object":"chat.completion","choices":[]}`: true,
		`{"id":"msg_1","object":"text_completion","choices":[]}`: false,
		`{"id":"msg_1","choices":[]}`:                            true,
		`{"id":"msg_1","output":[]}`:                             false,
		`not json`:                                               false,
	} {
		if got := cachereplay.IsChatCompletion([]byte(stored)); got != want {
			t.Errorf("IsChatCompletion(%s) = %v, want %v", stored, got, want)
		}
	}
}

// A stored Responses API response is served with the null fields LiteLLM's output models dump,
// and its own fields as they are (the outputs of LiteLLM's ResponsesAPIResponse(**stored)).
func TestServedResponse(t *testing.T) {
	t.Parallel()
	var body map[string]any
	if err := json.Unmarshal([]byte(`{"output":[
		{"type":"message","id":"m","role":"assistant","status":"completed","content":[
			{"type":"output_text","text":"t","annotations":[]},{"type":"refusal","refusal":"no"}]},
		{"type":"message","id":"m2","phase":"final","content":[{"type":"output_text","text":"t","logprobs":[]}]},
		{"type":"function_call","id":"fc_1","call_id":"c","name":"get","arguments":"{}"},
		{"type":"custom_tool_call","id":"ct_1","call_id":"c","name":"n","input":"i","namespace":"ns"},
		{"type":"web_search_call","id":"ws_1","status":"completed","action":{"type":"search","query":"q"}},
		{"type":"reasoning","id":"rs_1","summary":[]}]}`), &body); err != nil {
		t.Fatal(err)
	}
	if !cachereplay.ServedResponse(body) {
		t.Fatal("ServedResponse added nothing")
	}
	got, _ := json.Marshal(body)
	want := `{"output":[` +
		`{"content":[{"annotations":[],"logprobs":null,"text":"t","type":"output_text"},{"refusal":"no","type":"refusal"}],"id":"m","phase":null,"role":"assistant","status":"completed","type":"message"},` +
		`{"content":[{"logprobs":[],"text":"t","type":"output_text"}],"id":"m2","phase":"final","type":"message"},` +
		`{"arguments":"{}","call_id":"c","id":"fc_1","name":"get","namespace":null,"type":"function_call"},` +
		`{"call_id":"c","id":"ct_1","input":"i","name":"n","namespace":"ns","type":"custom_tool_call"},` +
		`{"action":{"queries":null,"query":"q","sources":null,"type":"search"},"id":"ws_1","status":"completed","type":"web_search_call"},` +
		`{"id":"rs_1","summary":[],"type":"reasoning"}]}`
	if string(got) != want {
		t.Errorf("served\n%s\nwant\n%s", got, want)
	}
	if cachereplay.ServedResponse(body) {
		t.Error("ServedResponse changed a response it had filled in")
	}
}
