package responsesbridge

import (
	"encoding/json"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cachereplay"
)

// A completed stream keeps the chat response it assembled (stream_chunk_builder's ModelResponse),
// which a replay of its chunks through the chat stream answers with the same output and usage: every
// tool call, though the replay's delta carries them all.
func TestResponsesBridgeStreamChatCompletion(t *testing.T) {
	testFixIDs(t)
	req := `{"model": "claude-sonnet-5-5", "input": "Weather?", "stream": true, "tools": [{"type": "function",
		"name": "get_weather", "parameters": {"type": "object", "properties": {"city": {"type": "string"}}}}]}`
	stream := NewResponsesStream(testDecode(t, req), testModel, "claude-upstream", answeredRequest).(*responsesStream)
	if stream.ChatCompletion() != nil {
		t.Fatal("a stream that has not completed has a chat response")
	}
	var first []testStreamEvent
	emit := testCollector(t, &first)
	for _, e := range testEvents(
		testMessageStart(t, "claude-upstream", testUsage(9, 1)),
		testTextBlock(t, 0, "Let me ", "check."),
		testToolBlock(t, 1, "tool_use", "toolu_01Weather", "get_weather", `{"city": `, `"Paris"}`),
		testToolBlock(t, 2, "tool_use", "toolu_02Weather", "get_weather", `{"city": `, `"Rome"}`),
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
			"function": {"name": "get_weather", "arguments": "{\"city\": \"Paris\"}"}},
			{"id": "toolu_02Weather", "type": "function",
			"function": {"name": "get_weather", "arguments": "{\"city\": \"Rome\"}"}}]}}],
		"usage": {"completion_tokens": 7, "prompt_tokens": 9, "total_tokens": 16,
			"completion_tokens_details": {"reasoning_tokens": 0, "text_tokens": 7},
			"prompt_tokens_details": {"cached_tokens": 0, "cache_creation_tokens": 0},
			"cache_read_input_tokens": 0, "cache_creation_input_tokens": 0}}`)

	// the chunks a cache hit replays the chat response as
	raw, err := json.Marshal(chat)
	if err != nil {
		t.Fatal(err)
	}
	chunks, err := cachereplay.Chat(raw, cachereplay.ChatOptions{IncludeUsage: true, Created: 1700000000})
	if err != nil {
		t.Fatal(err)
	}
	replay := NewChatStream(testDecode(t, req), testModel)
	var second []testStreamEvent
	emit = testCollector(t, &second)
	for _, ev := range chunks {
		var chunk map[string]any
		if json.Unmarshal([]byte(ev.Data), &chunk) != nil {
			// [DONE]
			continue
		}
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
	if output := completed(first)["output"].([]any); len(output) != 3 {
		t.Fatalf("the stream's output is %v", output)
	}
	want, _ := json.Marshal(completed(first))
	testEqualJSON(t, completed(second), string(want))
	if replay.ChatCompletion() == nil {
		t.Error("the replay keeps no chat response")
	}
}

// The chat response keeps every provider_specific_fields key the chunks carried, and the citations of
// all of them, as stream_chunk_builder joins them.
func TestResponsesBridgeStreamKeepsProviderFields(t *testing.T) {
	first, second := map[string]any{"type": "page_location", "cited_text": "a"}, map[string]any{"type": "page_location", "cited_text": "b"}
	stream := NewResponsesStream(testDecode(t, `{"model": "claude-sonnet-5-5", "input": "hi", "stream": true}`), testModel, "claude-upstream", answeredRequest).(*responsesStream)
	var events []testStreamEvent
	emit := testCollector(t, &events)
	for _, e := range testEvents(
		testMessageStart(t, "claude-upstream", testUsage(9, 1)),
		testThinkingBlock(t, 0, "hm", "sig"),
		testBlock(t, 1, map[string]any{"type": "text", "text": ""}, map[string]any{"type": "text_delta", "text": "cited"},
			map[string]any{"type": "citations_delta", "citation": first}, map[string]any{"type": "citations_delta", "citation": second}),
		testMessageDelta(t, map[string]any{"stop_reason": "end_turn"}, 7),
		testMessageStop,
	) {
		if err := stream.Event("", []byte(e), emit); err != nil {
			t.Fatal(err)
		}
	}
	if err := stream.Close(emit); err != nil {
		t.Fatal(err)
	}
	message := stream.ChatCompletion()["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	testEqualJSON(t, message["provider_specific_fields"], `{
		"citations": [[{"type": "page_location", "cited_text": "a"}, {"type": "page_location", "cited_text": "b"}]],
		"thinking_blocks": [{"type": "thinking", "thinking": "", "signature": "sig", "index": 0}]}`)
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
