package apiformat_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

func jsonMap(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func assemble(t *testing.T, ct hook.CallType, events ...string) map[string]any {
	t.Helper()
	a := apiformat.NewStreamAssembler(ct)
	for _, e := range events {
		a.Add([]byte(e))
	}
	return a.Response()
}

func TestAssembleResponsesStream(t *testing.T) {
	t.Parallel()
	got := assemble(t, hook.CallTypeResponses,
		`{"type":"response.created","response":{"id":"resp_1","status":"in_progress","output":[]}}`,
		`{"type":"response.output_text.delta","delta":"Hel"}`,
		`not json`,
		`[DONE]`,
		`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"Hello"}]}],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}}`,
	)
	want := jsonMap(t, `{"id":"resp_1","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"Hello"}]}],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}`)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
}

func TestAssembleAnthropicStream(t *testing.T) {
	t.Parallel()
	got := assemble(t, hook.CallTypeAnthropicMessages,
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude","content":[],"stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`{"type":"ping"}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hel"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"lo"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"tu","name":"f","input":{}}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"a\":"}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"1}"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":7}}`,
		`{"type":"message_stop"}`,
	)
	want := jsonMap(t, `{"id":"msg_1","type":"message","role":"assistant","model":"claude",
		"content":[{"type":"thinking","thinking":"hmm","signature":"sig"},{"type":"text","text":"Hello"},{"type":"tool_use","id":"tu","name":"f","input":{"a":1}}],
		"stop_reason":"tool_use","stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":7}}`)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
}

func TestAssembleEmptyStream(t *testing.T) {
	t.Parallel()
	if got := assemble(t, hook.CallTypeAnthropicMessages); got != nil {
		t.Errorf("empty stream assembled to %v", got)
	}
	if got := assemble(t, hook.CallTypeResponses, `{"type":"response.output_text.delta"}`); got != nil {
		t.Errorf("stream without a response assembled to %v", got)
	}
}

// A Responses stream that ends before its final event is assembled from the items it streamed, so
// what reached the client is what a post_call guardrail checks.
func TestAssembleResponsesStreamWithoutTheFinalEvent(t *testing.T) {
	t.Parallel()
	got := assemble(t, hook.CallTypeResponses,
		`{"type":"response.created","response":{"id":"resp_1","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`,
		`{"type":"response.content_part.added","output_index":0,"content_index":0,"part":{"type":"output_text","text":""}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"my card is "}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"4111"}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","name":"f","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","output_index":1,"delta":"{\"a\":"}`,
		`{"type":"response.function_call_arguments.delta","output_index":1,"delta":"1}"}`,
		`{"type":"response.output_text.delta","output_index":2,"content_index":0,"delta":"no item"}`,
	)
	want := jsonMap(t, `{"id":"resp_1","status":"in_progress","output":[
		{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"my card is 4111"}]},
		{"type":"function_call","name":"f","arguments":"{\"a\":1}"},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"no item"}]}]}`)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}

	// without even response.created
	got = assemble(t, hook.CallTypeResponses,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"hi"}`)
	if out, _ := got["output"].([]any); len(out) != 1 {
		t.Errorf("got %v", got)
	}
}

// An Anthropic stream without message_start is still assembled from its content blocks.
func TestAssembleAnthropicStreamWithoutMessageStart(t *testing.T) {
	t.Parallel()
	got := assemble(t, hook.CallTypeAnthropicMessages,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"secret"}}`,
	)
	want := jsonMap(t, `{"type":"message","role":"assistant","content":[{"type":"text","text":"secret"}]}`)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
}

// The calls of tools are joined from their deltas, of each kind, and one without arguments has none of them.
func TestAssembleChatStreamCalls(t *testing.T) {
	t.Parallel()
	chunk := func(delta, finish string) string {
		return `{"id":"c","choices":[{"index":0,"delta":` + delta + `,"finish_reason":` + finish + `}]}`
	}
	got := assemble(t, hook.CallTypeCompletion,
		chunk(`{"role":"assistant","function_call":{"name":"old","arguments":""}}`, `null`), chunk(`{"function_call":{"arguments":"{\"a\":"}}`, `null`), chunk(`{"function_call":{"arguments":"1}"}}`, `null`),
		chunk(`{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"f","arguments":""}}]}`, `null`),
		chunk(`{"tool_calls":[{"index":1,"id":"b","type":"custom","custom":{"name":"cu","input":"fr"}}]}`, `null`), chunk(`{"tool_calls":[{"index":1,"custom":{"input":"ee"}}]}`, `"stop"`))
	want := jsonMap(t, `{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"function_call":{"name":"old","arguments":"{\"a\":1}"},
		"tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}},{"id":"b","type":"custom","custom":{"name":"cu","input":"free"}}]}}`)
	want["index"] = 0
	if choices := got["choices"].([]any); !reflect.DeepEqual(choices[0], any(want)) {
		t.Errorf("got %v", choices[0])
	}
	if text := apiformat.ChatText(got); text != `{"arguments":"{\"a\":1}","name":"old"}{"function":{"arguments":"{}","name":"f"},"id":"a","type":"function"}`+
		`{"id":"b","type":"custom","custom":{"input":"free","name":"cu"}}` {
		t.Errorf("text %s", text)
	}

	// a choice without calls stopped, whatever another did
	got = assemble(t, hook.CallTypeCompletion, chunk(`{"content":"é<"}`, `null`),
		`{"choices":[{"index":1,"delta":{"tool_calls":[{"index":0,"function":{"name":"f","arguments":"1"}}]}}]}`, chunk(`{}`, `"stop"`))
	if choices := got["choices"].([]any); choices[0].(map[string]any)["finish_reason"] != "stop" {
		t.Errorf("finish of %v", choices[0])
	}
	if text := apiformat.ChatText(got); text != "é<" {
		t.Errorf("text with a call that has no id: %s", text)
	}
}
