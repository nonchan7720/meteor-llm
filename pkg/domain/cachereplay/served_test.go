package cachereplay_test

import (
	"encoding/json"
	"reflect"
	"strings"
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

// The models LiteLLM reads an output as depend on all of its items (the outputs of LiteLLM's
// ResponsesAPIResponse(**stored)).
func TestServedResponseModels(t *testing.T) {
	t.Parallel()
	const (
		text      = `"content":[{"type":"output_text","text":"hi","annotations":[]%s}]`
		message   = `{"type":"message","id":"m","status":"completed","role":"assistant",` + text + `%s}`
		reasoning = `{"type":"reasoning","id":"r","status":"completed","role":"assistant","content":[]%s}`
		summary   = `{"type":"reasoning","id":"r","status":"completed","summary":[]}`
		function  = `{"type":"function_call","id":"f","call_id":"c","name":"n","arguments":"{}","status":"completed"%s}`
		custom    = `{"type":"custom_tool_call","id":"u","call_id":"c","name":"n","input":"x","status":"completed"%s}`
		search    = `{"type":"web_search_call","id":"w","status":"completed","action":{"type":"search","query":"q"%s}}`
		noID      = `{"type":"message","status":"completed","role":"assistant",` + text + `}`
		noNotes   = `{"type":"message","id":"m","status":"completed","role":"assistant","content":[{"type":"output_text","text":"hi"%s}]}`
		phase     = `,"phase":null`
		namespace = `,"namespace":null`
		logprobs  = `,"logprobs":null`
		sources   = `,"queries":null,"sources":null`
	)
	fill := func(item string, nulls ...string) string {
		for _, n := range nulls {
			item = strings.Replace(item, "%s", n, 1)
		}
		return strings.ReplaceAll(item, "%s", "")
	}
	for _, tt := range []struct {
		name         string
		stored, want []string
	}{
		{"message and function", []string{message, function}, []string{fill(message, logprobs, phase), fill(function, namespace)}},
		{"reasoning and message", []string{reasoning, message}, []string{fill(reasoning, phase), fill(message, "", phase)}},
		{"reasoning, message and function", []string{reasoning, message, function},
			[]string{fill(reasoning, phase), fill(message, "", phase), fill(function, phase)}},
		{"reasoning, search and message", []string{reasoning, search, message},
			[]string{fill(reasoning, phase), fill(search, sources), fill(message, "", phase)}},
		{"message and custom", []string{message, custom}, []string{fill(message, "", phase), custom}},
		{"message and custom of a namespace", []string{message, fill(custom, `,"namespace":"x"`)},
			[]string{fill(message, logprobs, phase), fill(custom, `,"namespace":"x"`)}},
		{"summary, message and custom", []string{summary, message, custom},
			[]string{summary, fill(message, logprobs, phase), fill(custom, namespace)}},
		{"reasoning alone", []string{reasoning}, []string{reasoning}},
		{"a message without an id", []string{noID}, []string{noID}},
		{"a message without an id and reasoning", []string{reasoning, noID}, []string{reasoning, noID}},
		{"a text without annotations", []string{noNotes}, []string{noNotes}},
	} {
		decode := func(items []string) (body map[string]any) {
			if err := json.Unmarshal([]byte(fill(`{"output":[`+strings.Join(items, ",")+`]}`)), &body); err != nil {
				t.Fatal(err)
			}
			return body
		}
		got, want := decode(tt.stored), decode(tt.want)
		if changed := cachereplay.ServedResponse(got); !reflect.DeepEqual(got, want) || changed == reflect.DeepEqual(decode(tt.stored), want) {
			t.Errorf("%s: %v (changed %v), want %v", tt.name, got, changed, want)
		}
	}
}
