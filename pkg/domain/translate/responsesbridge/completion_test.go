package responsesbridge

import (
	"encoding/json"
	"testing"
)

// A completed stream keeps the chat response it assembled (stream_chunk_builder's ModelResponse),
// which a replay of its chunks through the chat stream answers with the same output and usage.
func TestResponsesBridgeStreamChatCompletion(t *testing.T) {
	testFixIDs(t)
	req := `{"model": "claude-sonnet-5-5", "input": "Weather?", "stream": true, "tools": [{"type": "function",
		"name": "get_weather", "parameters": {"type": "object", "properties": {"city": {"type": "string"}}}}]}`
	stream := NewResponsesStream(testDecode(t, req), testModel, "claude-upstream").(*responsesStream)
	if stream.ChatCompletion() != nil {
		t.Fatal("a stream that has not completed has a chat response")
	}
	var first []testStreamEvent
	emit := testCollector(t, &first)
	for _, e := range testEvents(
		testMessageStart(t, "claude-upstream", testUsage(9, 1)),
		testTextBlock(t, 0, "Let me ", "check."),
		testToolBlock(t, 1, "tool_use", "toolu_01Weather", "get_weather", `{"city": `, `"Paris"}`),
		testMessageDelta(t, map[string]any{"stop_reason": "tool_use"}, 7),
		testMessageStop,
	) {
		if err := stream.Event("", []byte(e), emit); err != nil {
			t.Fatal(err)
		}
	}
	if err := stream.Close(emit); err != nil {
		t.Fatal(err)
	}
	chat := stream.ChatCompletion()
	testEqualJSON(t, chat, `{"id": "chatcmpl-uuid-1", "created": 1700000000, "model": "claude-upstream",
		"object": "chat.completion", "system_fingerprint": null,
		"choices": [{"finish_reason": "tool_calls", "index": 0, "message": {"content": "Let me check.",
			"role": "assistant", "function_call": null, "tool_calls": [{"id": "toolu_01Weather", "type": "function",
			"function": {"name": "get_weather", "arguments": "{\"city\": \"Paris\"}"}}]}}],
		"usage": {"completion_tokens": 7, "prompt_tokens": 9, "total_tokens": 16,
			"completion_tokens_details": {"reasoning_tokens": 0, "text_tokens": 7},
			"prompt_tokens_details": {"cached_tokens": 0, "cache_creation_tokens": 0},
			"cache_read_input_tokens": 0, "cache_creation_input_tokens": 0}}`)

	// the chat response's message and usage, as the chunks of a replay give them
	raw, err := json.Marshal(chat)
	if err != nil {
		t.Fatal(err)
	}
	stored := testDecode(t, string(raw))
	choice := stored["choices"].([]any)[0].(map[string]any)
	replay := NewChatStream(testDecode(t, req), testModel)
	var second []testStreamEvent
	emit = testCollector(t, &second)
	for _, chunk := range []map[string]any{
		{"id": stored["id"], "model": stored["model"], "choices": []any{map[string]any{"index": 0, "delta": choice["message"]}}},
		{"id": stored["id"], "model": stored["model"], "choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": choice["finish_reason"]}}},
		{"id": stored["id"], "model": stored["model"], "choices": []any{}, "usage": stored["usage"]},
	} {
		replay.Chunk(chunk, emit)
	}
	if err := replay.Close(emit); err != nil {
		t.Fatal(err)
	}
	completed := func(events []testStreamEvent) map[string]any {
		t.Helper()
		last := events[len(events)-1]
		if last.data["type"] != "response.completed" {
			t.Fatalf("the last event is %v", last.data["type"])
		}
		resp := last.data["response"].(map[string]any)
		return map[string]any{"output": withoutIDs(resp["output"]), "usage": resp["usage"], "status": resp["status"]}
	}
	want, _ := json.Marshal(completed(first))
	testEqualJSON(t, completed(second), string(want))
	if replay.ChatCompletion() == nil {
		t.Error("the replay keeps no chat response")
	}
}

// withoutIDs is the output items without the ids each stream makes up.
func withoutIDs(v any) any {
	items, _ := v.([]any)
	out := make([]any, 0, len(items))
	for _, it := range items {
		item := map[string]any{}
		for k, val := range it.(map[string]any) {
			if k != "id" {
				item[k] = val
			}
		}
		out = append(out, item)
	}
	return out
}
