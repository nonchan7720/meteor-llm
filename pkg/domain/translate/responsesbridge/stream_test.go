package responsesbridge

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// Tests of the streaming direction, ported from LiteLLM's
// tests/unit/responses/litellm_completion_transformation/test_streaming_iterator_transformation.py,
// the stream cases of test_anthropic_responses_bridge.py and the chunk parser cases of
// tests/unit/llms/anthropic/chat/test_anthropic_chat_handler.py. LiteLLM's iterator tests feed chat
// chunks; here the same streams are written as the Anthropic events that produce them.

// testStreamEvent is one event the stream emitted.
type testStreamEvent struct {
	name string
	data map[string]any
}

func testJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %#v: %v", v, err)
	}
	return string(raw)
}

// testFeed sends Anthropic events (JSON documents, the SSE event name left empty) to the stream.
func testFeed(t *testing.T, stream translate.Stream, emit translate.Emit, events ...string) {
	t.Helper()
	for _, e := range events {
		if err := stream.Event("", []byte(e), emit); err != nil {
			t.Fatalf("Event(%s): %v", e, err)
		}
	}
}

// testCollector gathers emitted events, checking that each is named after its type.
func testCollector(t *testing.T, out *[]testStreamEvent) func(string, []byte) {
	t.Helper()
	return func(name string, data []byte) {
		event := testDecode(t, string(data))
		if event["type"] != name {
			t.Errorf("event %q carries type %v", name, event["type"])
		}
		*out = append(*out, testStreamEvent{name, event})
	}
}

// testCheckSequence fails unless the events are numbered 0, 1, 2, ... in the order emitted
// (test_every_event_serializes_its_position_in_the_stream_from_zero).
func testCheckSequence(t *testing.T, events []testStreamEvent) {
	t.Helper()
	for i, e := range events {
		if n, ok := jsonvalue.Integer(e.data["sequence_number"]); !ok || n != int64(i) {
			t.Errorf("event %d (%s) has sequence_number %v", i, e.name, e.data["sequence_number"])
		}
	}
}

// testRunStream streams the Anthropic events answering the Responses request req and closes the
// stream.
func testRunStream(t *testing.T, req string, events ...string) []testStreamEvent {
	t.Helper()
	stream := NewResponsesStream(testDecode(t, req), testModel, testModel)
	var out []testStreamEvent
	emit := testCollector(t, &out)
	for _, e := range events {
		if err := stream.Event("", []byte(e), emit); err != nil {
			t.Fatalf("Event(%s): %v", e, err)
		}
	}
	if err := stream.Close(emit); err != nil {
		t.Fatalf("Close: %v", err)
	}
	testCheckSequence(t, out)
	return out
}

func testTypes(events []testStreamEvent) []string {
	types := make([]string, len(events))
	for i, e := range events {
		types[i] = e.name
	}
	return types
}

func testOfType(events []testStreamEvent, eventType string) []map[string]any {
	var found []map[string]any
	for _, e := range events {
		if e.name == eventType {
			found = append(found, e.data)
		}
	}
	return found
}

func testEqualStrings(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// testItem is the item of an output_item event.
func testItem(event map[string]any) map[string]any {
	item, _ := jsonvalue.Object(event["item"])
	return item
}

// testItemEvents lists (event type, item type) of the output_item.added and .done events.
func testItemEvents(events []testStreamEvent) []string {
	var out []string
	for _, e := range events {
		if e.name == "response.output_item.added" || e.name == "response.output_item.done" {
			out = append(out, e.name+" "+jsonvalue.TextOr(testItem(e.data)["type"], ""))
		}
	}
	return out
}

// testFinal is the response of the stream's last event.
func testFinal(t *testing.T, events []testStreamEvent) map[string]any {
	t.Helper()
	if len(events) == 0 {
		t.Fatal("no events")
	}
	response, ok := jsonvalue.Object(events[len(events)-1].data["response"])
	if !ok {
		t.Fatalf("last event %s carries no response", events[len(events)-1].name)
	}
	return response
}

func testJoinedDeltas(events []testStreamEvent, eventType string) string {
	var b strings.Builder
	for _, e := range testOfType(events, eventType) {
		b.WriteString(jsonvalue.TextOr(e["delta"], ""))
	}
	return b.String()
}

// Anthropic events.

func testMessageStart(t *testing.T, model string, usage map[string]any) string {
	t.Helper()
	return testJSON(t, map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_stream", "type": "message", "role": "assistant", "model": model, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": usage,
	}})
}

func testBlock(t *testing.T, index int, block map[string]any, deltas ...map[string]any) []string {
	t.Helper()
	events := []string{testJSON(t, map[string]any{"type": "content_block_start", "index": index, "content_block": block})}
	for _, d := range deltas {
		events = append(events, testJSON(t, map[string]any{"type": "content_block_delta", "index": index, "delta": d}))
	}
	return append(events, testJSON(t, map[string]any{"type": "content_block_stop", "index": index}))
}

func testTextBlock(t *testing.T, index int, texts ...string) []string {
	t.Helper()
	deltas := make([]map[string]any, len(texts))
	for i, text := range texts {
		deltas[i] = map[string]any{"type": "text_delta", "text": text}
	}
	return testBlock(t, index, map[string]any{"type": "text", "text": ""}, deltas...)
}

func testToolBlock(t *testing.T, index int, blockType, id, name string, partials ...string) []string {
	t.Helper()
	deltas := make([]map[string]any, len(partials))
	for i, p := range partials {
		deltas[i] = map[string]any{"type": "input_json_delta", "partial_json": p}
	}
	block := map[string]any{"type": blockType, "id": id, "name": name}
	if blockType == "tool_use" {
		block["input"] = map[string]any{}
	}
	return testBlock(t, index, block, deltas...)
}

func testThinkingBlock(t *testing.T, index int, thinking, signature string) []string {
	t.Helper()
	return testBlock(t, index, map[string]any{"type": "thinking", "thinking": ""},
		map[string]any{"type": "thinking_delta", "thinking": thinking},
		map[string]any{"type": "signature_delta", "signature": signature})
}

func testMessageDelta(t *testing.T, delta map[string]any, outputTokens int) string {
	t.Helper()
	return testJSON(t, map[string]any{"type": "message_delta", "delta": delta, "usage": map[string]any{"output_tokens": outputTokens}})
}

const testMessageStop = `{"type": "message_stop"}`

func testEvents(groups ...any) []string {
	var out []string
	for _, g := range groups {
		switch v := g.(type) {
		case string:
			out = append(out, v)
		case []string:
			out = append(out, v...)
		}
	}
	return out
}

func testUsage(input, output int) map[string]any {
	return map[string]any{"input_tokens": input, "output_tokens": output}
}

const testTextRequest = `{"model": "claude-sonnet-5-5", "input": "Who won the World Cup in 2022?", "max_output_tokens": 100, "stream": true}`

func testArgentinaStream(t *testing.T) []string {
	t.Helper()
	return testEvents(
		testMessageStart(t, testModel, testUsage(9, 1)),
		testTextBlock(t, 0, "Argentina ", "won."),
		testMessageDelta(t, map[string]any{"stop_reason": "end_turn"}, 4),
		testMessageStop,
	)
}

// test_streamed_responses_over_anthropic_emit_the_responses_event_sequence, with every event written
// out as LiteLLM's iterator builds it.
func TestResponsesBridgeStreamTextEventSequence(t *testing.T) {
	testFixIDs(t)
	events := testRunStream(t, testTextRequest, testArgentinaStream(t)...)
	inProgress := `{"id": "chatcmpl-uuid-1", "object": "response", "created_at": 1700000000, "status": "in_progress",
		"error": null, "incomplete_details": null, "instructions": null, "max_output_tokens": null,
		"model": "claude-sonnet-5-5", "output": [], "parallel_tool_calls": true, "previous_response_id": null,
		"reasoning": {"effort": null, "summary": null}, "store": true, "tool_choice": "auto", "tools": [], "top_p": 1.0}`
	text := "Argentina won."
	testEqualJSON(t, func() []any {
		out := make([]any, len(events))
		for i, e := range events {
			out[i] = e.data
		}
		return out
	}(), `[
		{"type": "response.created", "sequence_number": 0, "response": `+inProgress+`},
		{"type": "response.in_progress", "sequence_number": 1, "response": `+inProgress+`},
		{"type": "response.output_item.added", "sequence_number": 2, "output_index": 0,
		 "item": {"id": "msg_uuid-2", "type": "message", "role": "assistant", "status": "in_progress", "content": []}},
		{"type": "response.content_part.added", "sequence_number": 3, "item_id": "msg_uuid-2", "output_index": 0,
		 "content_index": 0, "part": {"type": "output_text", "text": "", "annotations": []}},
		{"type": "response.output_text.delta", "sequence_number": 4, "item_id": "msg_uuid-2", "output_index": 0,
		 "content_index": 0, "delta": "Argentina "},
		{"type": "response.output_text.delta", "sequence_number": 5, "item_id": "msg_uuid-2", "output_index": 0,
		 "content_index": 0, "delta": "won."},
		{"type": "response.output_text.done", "sequence_number": 6, "item_id": "msg_uuid-2", "output_index": 0,
		 "content_index": 0, "text": "`+text+`"},
		{"type": "response.content_part.done", "sequence_number": 7, "item_id": "msg_uuid-2", "output_index": 0,
		 "content_index": 0, "part": {"type": "output_text", "text": "`+text+`", "annotations": [], "logprobs": null}},
		{"type": "response.output_item.done", "sequence_number": 8, "output_index": 0,
		 "item": {"id": "msg_uuid-2", "status": "completed", "type": "message", "role": "assistant",
		          "content": [{"type": "output_text", "text": "`+text+`", "annotations": []}]}},
		{"type": "response.completed", "sequence_number": 9, "response": {
		 "id": "chatcmpl-uuid-1", "created_at": 1700000000, "model": "claude-sonnet-5-5", "object": "response",
		 "error": null, "incomplete_details": null, "instructions": null, "metadata": {},
		 "output": [{"type": "message", "id": "msg_uuid-2", "status": "completed", "role": "assistant",
		             "content": [{"type": "output_text", "text": "`+text+`", "annotations": []}]}],
		 "parallel_tool_calls": false, "temperature": null, "tool_choice": "auto", "tools": [], "top_p": null,
		 "max_output_tokens": 100, "previous_response_id": null, "reasoning": null, "status": "completed",
		 "text": {}, "truncation": null, "user": null, "store": null,
		 "usage": {"input_tokens": 9, "output_tokens": 4, "total_tokens": 13,
		           "input_tokens_details": {"cached_tokens": 0, "text_tokens": 9, "cache_write_tokens": 0},
		           "output_tokens_details": {"reasoning_tokens": 0, "text_tokens": 4}}}}
	]`)
}

// The SSE event name, when given, is the event's type; ping events and events after message_stop
// change nothing, and Close after a finished stream emits nothing more.
func TestResponsesBridgeStreamNamedEventsAndCloseAfterStop(t *testing.T) {
	testFixIDs(t)
	stream := NewResponsesStream(testDecode(t, testTextRequest), testModel, testModel)
	var out []testStreamEvent
	emit := testCollector(t, &out)
	for _, e := range testArgentinaStream(t) {
		name := jsonvalue.TextOr(testDecode(t, e)["type"], "")
		if err := stream.Event(name, []byte(e), emit); err != nil {
			t.Fatal(err)
		}
		if name == "message_start" {
			if err := stream.Event("ping", []byte(`{"type": "ping"}`), emit); err != nil {
				t.Fatal(err)
			}
		}
	}
	// the response completes once the provider's stream ended
	if last := out[len(out)-1].name; last == "response.completed" {
		t.Errorf("completed before the end")
	}
	if err := stream.Close(emit); err != nil {
		t.Fatal(err)
	}
	finished := len(out)
	testFeed(t, stream, emit, testTextBlock(t, 1, "late")...)
	if err := stream.Close(emit); err != nil {
		t.Fatal(err)
	}
	if len(out) != finished || out[len(out)-1].name != "response.completed" {
		t.Errorf("events after the end: %q", testTypes(out[finished-1:]))
	}
	if got := testJoinedDeltas(out, "response.output_text.delta"); got != "Argentina won." {
		t.Errorf("text = %q", got)
	}
}

// test_streamed_responses_over_anthropic_skip_a_data_line_that_is_not_an_object.
func TestResponsesBridgeStreamSkipsDataThatIsNotAnObject(t *testing.T) {
	deep := strings.Repeat(`{"a": `, 100_000) + "1" + strings.Repeat("}", 100_000)
	for name, data := range map[string]string{"number": "5", "array": "[]", "string": `"x"`, "deep-object": deep} {
		t.Run(name, func(t *testing.T) {
			testFixIDs(t)
			events := testEvents(
				testMessageStart(t, testModel, testUsage(9, 1)),
				`{"type": "content_block_start", "index": 0, "content_block": {"type": "text", "text": ""}}`,
				data,
				`{"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": "Argentina won."}}`,
				`{"type": "content_block_stop", "index": 0}`,
				testMessageDelta(t, map[string]any{"stop_reason": "end_turn"}, 4),
				testMessageStop,
			)
			out := testRunStream(t, testTextRequest, events...)
			final := testFinal(t, out)
			if out[len(out)-1].name != "response.completed" {
				t.Fatalf("last event %s", out[len(out)-1].name)
			}
			testEqualJSON(t, final["output"], `[{"type": "message", "id": "msg_uuid-2", "status": "completed",
				"role": "assistant", "content": [{"type": "output_text", "text": "Argentina won.", "annotations": []}]}]`)
		})
	}
}

// Data that is no JSON by itself is joined with what comes after it until that reads
// (_handle_accumulated_json_chunk); what never reads is dropped.
func TestResponsesBridgeStreamJoinsFragments(t *testing.T) {
	testFixIDs(t)
	delta := `{"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": "Hi"}}`
	head := testEvents(testMessageStart(t, testModel, testUsage(9, 1)),
		`{"type": "content_block_start", "index": 0, "content_block": {"type": "text", "text": ""}}`)
	tail := testEvents(testMessageDelta(t, map[string]any{"stop_reason": "end_turn"}, 4), testMessageStop)
	out := testRunStream(t, testTextRequest, slices.Concat(head, []string{delta[:30], delta[30:], delta}, tail)...)
	if got := testJoinedDeltas(out, "response.output_text.delta"); got != "HiHi" || out[len(out)-1].name != "response.completed" {
		t.Errorf("text %q, last event %s", got, out[len(out)-1].name)
	}
	testFixIDs(t)
	out = testRunStream(t, testTextRequest, slices.Concat(head, []string{delta, `{bad`}, tail)...)
	if got := testJoinedDeltas(out, "response.output_text.delta"); got != "Hi" || out[len(out)-1].name != "response.failed" {
		t.Errorf("text %q, last event %s", got, out[len(out)-1].name)
	}
}

func testRefusalStream(t *testing.T, texts ...string) []string {
	t.Helper()
	groups := []any{testMessageStart(t, "claude-fable-5", testUsage(412, 0))}
	for i, text := range texts {
		groups = append(groups, testTextBlock(t, i, text))
	}
	groups = append(groups, testRefusalDelta(t, 0), testMessageStop)
	return testEvents(groups...)
}

func testRefusalDelta(t *testing.T, outputTokens int) string {
	t.Helper()
	return testMessageDelta(t, map[string]any{
		"stop_reason": "refusal", "stop_sequence": nil,
		"stop_details": map[string]any{"type": "refusal", "category": "cyber", "explanation": testRefusalExplain},
	}, outputTokens)
}

// testParts lists (type, text or refusal) of a message item's content.
func testParts(item map[string]any) []string {
	parts, _ := jsonvalue.Array(item["content"])
	var out []string
	for _, p := range parts {
		part, _ := jsonvalue.Object(p)
		text := jsonvalue.TextOr(part["text"], jsonvalue.TextOr(part["refusal"], ""))
		out = append(out, jsonvalue.TextOr(part["type"], "")+": "+text)
	}
	return out
}

// test_streamed_responses_over_anthropic_stream_the_refusal_explanation_as_a_refusal_part.
func TestResponsesBridgeStreamRefusalPart(t *testing.T) {
	refusalEvents := []string{"response.content_part.added", "response.refusal.delta", "response.refusal.done", "response.content_part.done"}
	textEvents := []string{"response.content_part.added", "response.output_text.delta", "response.output_text.done", "response.content_part.done"}
	for _, tc := range []struct {
		name   string
		texts  []string
		events []string
		parts  []string
	}{
		{"refusal_only", nil, refusalEvents, []string{"refusal: " + testRefusalExplain}},
		{"answer_then_refusal", []string{"Here is the start."}, append(append([]string{}, textEvents...), refusalEvents...),
			[]string{"output_text: Here is the start.", "refusal: " + testRefusalExplain}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testFixIDs(t)
			out := testRunStream(t, `{"input": "Write the exploit.", "stream": true}`, testRefusalStream(t, tc.texts...)...)
			want := append(append([]string{"response.created", "response.in_progress", "response.output_item.added"}, tc.events...),
				"response.output_item.done", "response.incomplete")
			testEqualStrings(t, testTypes(out), want)
			done := testOfType(out, "response.refusal.done")[0]
			if n, _ := jsonvalue.Integer(done["content_index"]); n != int64(len(tc.parts)-1) || done["refusal"] != testRefusalExplain {
				t.Errorf("refusal.done = %v", done)
			}
			testEqualStrings(t, testParts(testItem(testOfType(out, "response.output_item.done")[0])), tc.parts)
			final := testFinal(t, out)
			testEqualJSON(t, final["incomplete_details"], `{"reason": "content_filter"}`)
			output := testOutput(t, final)
			if len(output) != 1 {
				t.Fatalf("output = %v", output)
			}
			testEqualStrings(t, testParts(output[0]), tc.parts)
		})
	}
}

// test_streamed_responses_over_anthropic_give_a_refusal_after_thinking_its_own_message.
func TestResponsesBridgeStreamRefusalAfterThinking(t *testing.T) {
	testFixIDs(t)
	out := testRunStream(t, `{"input": "Write the exploit.", "reasoning": {"effort": "low"}, "stream": true}`, testEvents(
		testMessageStart(t, "claude-fable-5", testUsage(412, 0)),
		testThinkingBlock(t, 0, "Hmm.", "sig"),
		testRefusalDelta(t, 3),
		testMessageStop,
	)...)
	done := testOfType(out, "response.refusal.done")[0]
	testEqualJSON(t, []any{done["output_index"], done["content_index"], done["refusal"]}, `[1, 0, "`+testRefusalExplain+`"]`)
	output := testOutput(t, testFinal(t, out))
	if len(output) != 2 || output[0]["type"] != "reasoning" || output[1]["type"] != "message" {
		t.Fatalf("output = %v", output)
	}
	testEqualStrings(t, testParts(output[1]), []string{"refusal: " + testRefusalExplain})
}

// testSearchCalls lists (status, query) of the web_search_call items.
func testSearchCalls(output []map[string]any) []string {
	var out []string
	for _, item := range output {
		if item["type"] == "web_search_call" {
			action, _ := jsonvalue.Object(item["action"])
			out = append(out, jsonvalue.TextOr(item["status"], "")+" "+jsonvalue.TextOr(action["query"], ""))
		}
	}
	return out
}

func testStatusesOf(output []map[string]any, itemType string) []string {
	var out []string
	for _, item := range output {
		if item["type"] == itemType {
			out = append(out, jsonvalue.TextOr(item["status"], ""))
		}
	}
	return out
}

// testEventsAbout lists the types of the events about one output item.
func testEventsAbout(events []testStreamEvent, itemID string) []string {
	var out []string
	for _, e := range events {
		if e.data["item_id"] == itemID || testItem(e.data)["id"] == itemID {
			out = append(out, e.name)
		}
	}
	return out
}

// test_streamed_responses_over_anthropic_complete_a_paused_turn_with_its_pending_search_in_progress.
func TestResponsesBridgeStreamPausedTurnKeepsItsPendingSearch(t *testing.T) {
	for _, tc := range []struct {
		stopReason, status, incomplete string
	}{
		{"pause_turn", "completed", "null"},
		{"max_tokens", "incomplete", `{"reason": "max_output_tokens"}`},
	} {
		t.Run(tc.stopReason, func(t *testing.T) {
			testFixIDs(t)
			out := testRunStream(t, `{"input": "Chain sister cities.", "tools": [{"type": "web_search"}], "stream": true}`, testEvents(
				testMessageStart(t, "claude-fable-5", testUsage(412, 0)),
				testThinkingBlock(t, 0, "Find each sister city in turn.", "sig"),
				testToolBlock(t, 1, "server_tool_use", "srvtoolu_ran", "web_search", `{"query": "tokyo"}`),
				testBlock(t, 2, map[string]any{"type": "web_search_tool_result", "tool_use_id": "srvtoolu_ran", "content": []any{
					map[string]any{"type": "web_search_result", "url": "https://tokyo.example", "title": "Tokyo", "encrypted_content": "e"},
				}}),
				testTextBlock(t, 3, "Tokyo pairs with Paris. Checking Paris next."),
				testToolBlock(t, 4, "server_tool_use", "srvtoolu_pending", "web_search", `{"query": "next city"}`),
				testMessageDelta(t, map[string]any{"stop_reason": tc.stopReason, "stop_sequence": nil}, 5),
				testMessageStop,
			)...)
			testEqualStrings(t, testEventsAbout(out, "ws_srvtoolu_pending"),
				[]string{"response.output_item.added", "response.web_search_call.in_progress", "response.output_item.done"})
			testEqualStrings(t, testEventsAbout(out, "ws_srvtoolu_ran"), []string{
				"response.output_item.added", "response.web_search_call.in_progress", "response.web_search_call.searching",
				"response.web_search_call.completed", "response.output_item.done"})
			if last := out[len(out)-1].name; last != "response."+tc.status {
				t.Errorf("last event %s", last)
			}
			final := testFinal(t, out)
			if final["status"] != tc.status {
				t.Errorf("status = %v", final["status"])
			}
			testEqualJSON(t, final["incomplete_details"], tc.incomplete)
			output := testOutput(t, final)
			testEqualStrings(t, testSearchCalls(output), []string{"completed tokyo", "in_progress next city"})
			testEqualStrings(t, testStatusesOf(output, "reasoning"), []string{tc.status})
			testEqualStrings(t, testStatusesOf(output, "message"), []string{tc.status})
			last := output[len(output)-1]
			if last["type"] != "web_search_call" || last["status"] != "in_progress" {
				t.Errorf("last item = %v", last)
			}
			var types []string
			for _, item := range output {
				types = append(types, jsonvalue.TextOr(item["type"], ""))
			}
			testEqualStrings(t, types, []string{"reasoning", "web_search_call", "message", "web_search_call"})
		})
	}
}

// test_streamed_anthropic_web_fetch_is_a_hosted_open_page_call: a web_fetch server tool use is a
// web_search_call with an open_page action, never a function call.
func TestResponsesBridgeStreamWebFetchIsAnOpenPageCall(t *testing.T) {
	for _, tc := range []struct {
		name     string
		finished bool
		status   string
		events   []string
	}{
		{"fetch_finished_in_this_turn", true, "completed", []string{
			"response.output_item.added", "response.web_search_call.in_progress", "response.web_search_call.searching",
			"response.web_search_call.completed", "response.output_item.done"}},
		{"fetch_still_waiting_on_its_result", false, "in_progress", []string{
			"response.output_item.added", "response.web_search_call.in_progress", "response.output_item.done"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testFixIDs(t)
			groups := []any{
				testMessageStart(t, "claude-sonnet-5-5", testUsage(10, 1)),
				testBlock(t, 0, map[string]any{"type": "server_tool_use", "id": "srvtoolu_01Fetch", "name": "web_fetch"},
					map[string]any{"type": "input_json_delta", "partial_json": `{"url": "https://example.com/"}`}),
			}
			next := 1
			if tc.finished {
				groups = append(groups, testBlock(t, 1, map[string]any{"type": "web_fetch_tool_result", "tool_use_id": "srvtoolu_01Fetch",
					"content": map[string]any{"type": "web_fetch_result", "url": "https://example.com/"}}))
				next = 2
			}
			groups = append(groups,
				testTextBlock(t, next, "Fetched."),
				testToolBlock(t, next+1, "tool_use", "toolu_01Weather", "get_weather", `{"city": "Paris"}`),
				testMessageDelta(t, map[string]any{"stop_reason": "tool_use", "stop_sequence": nil}, 20),
			)
			out := testRunStream(t, `{"input": "Fetch example.com and check the weather in Paris.", "stream": true, "tools": [
				{"type": "web_fetch_20250910", "name": "web_fetch"},
				{"type": "function", "name": "get_weather", "parameters": {"type": "object"}}]}`, testEvents(groups...)...)
			output := testOutput(t, testFinal(t, out))
			var searches, functions []any
			for _, item := range output {
				switch item["type"] {
				case "web_search_call":
					searches = append(searches, []any{item["id"], item["status"], item["action"]})
				case "function_call":
					functions = append(functions, item["name"])
				}
			}
			testEqualJSON(t, searches, `[["ws_srvtoolu_01Fetch", "`+tc.status+`", {"type": "open_page", "url": "https://example.com/"}]]`)
			testEqualJSON(t, functions, `["get_weather"]`)
			testEqualStrings(t, testEventsAbout(out, "ws_srvtoolu_01Fetch"), tc.events)
			for _, added := range testOfType(out, "response.output_item.added") {
				if item := testItem(added); item["type"] == "function_call" && item["name"] == "web_fetch" {
					t.Errorf("web_fetch announced as a function call: %v", item)
				}
			}
		})
	}
}

// test_streamed_anthropic_code_execution_is_never_a_client_function_call.
func TestResponsesBridgeStreamCodeExecutionIsNoFunctionCall(t *testing.T) {
	testFixIDs(t)
	out := testRunStream(t, `{"input": "List the files, then check the weather in Paris.", "stream": true, "tools": [
		{"type": "code_execution_20250825", "name": "code_execution"},
		{"type": "function", "name": "get_weather", "parameters": {"type": "object"}}]}`, testEvents(
		testMessageStart(t, "claude-sonnet-5-5", testUsage(10, 1)),
		testToolBlock(t, 0, "server_tool_use", "srvtoolu_01Bash", "bash_code_execution", `{"command": "ls"}`),
		testTextBlock(t, 1, "Fetched."),
		testToolBlock(t, 2, "tool_use", "toolu_01Weather", "get_weather", `{"city": "Paris"}`),
		testMessageDelta(t, map[string]any{"stop_reason": "tool_use", "stop_sequence": nil}, 20),
	)...)
	for _, e := range out {
		if item := testItem(e.data); item["type"] == "function_call" && item["call_id"] != "toolu_01Weather" {
			t.Errorf("%s announces %v", e.name, item)
		}
	}
	var calls []any
	for _, item := range testOutput(t, testFinal(t, out)) {
		if item["type"] == "function_call" {
			calls = append(calls, item["call_id"])
		}
	}
	testEqualJSON(t, calls, `["toolu_01Weather"]`)
}

// test_tool_call_arguments_are_chunked_to_match_openai_behavior and
// test_streamed_anthropic_tool_call_events_correlate_on_normalized_item_id: arguments that arrive
// in one piece stream as deltas of at most ten characters, all on the fc_ item id.
func TestResponsesBridgeStreamToolArgumentsAreChunked(t *testing.T) {
	testFixIDs(t)
	arguments := `{"param1": "value1", "param2": "värde2", "param3": "value3"}`
	out := testRunStream(t, `{"input": "Test input", "stream": true, "tools": [{"type": "function", "name": "test_function", "parameters": {"type": "object"}}]}`, testEvents(
		testMessageStart(t, testModel, testUsage(10, 1)),
		testToolBlock(t, 0, "tool_use", "toolu_test", "test_function", arguments),
		testMessageDelta(t, map[string]any{"stop_reason": "tool_use"}, 20),
		testMessageStop,
	)...)
	added := testOfType(out, "response.output_item.added")
	if len(added) != 1 {
		t.Fatalf("added = %v", added)
	}
	testEqualJSON(t, added[0], `{"type": "response.output_item.added", "sequence_number": 2, "output_index": 0,
		"item": {"type": "function_call", "id": "fc_toolu_test", "call_id": "toolu_test", "name": "test_function",
		         "status": "in_progress", "arguments": ""}}`)
	deltas := testOfType(out, "response.function_call_arguments.delta")
	var joined strings.Builder
	for i, d := range deltas {
		delta := jsonvalue.TextOr(d["delta"], "")
		if n := utf8.RuneCountInString(delta); n > 10 || (i < len(deltas)-1 && n != 10) {
			t.Errorf("delta %q has %d characters", delta, n)
		}
		if index, _ := jsonvalue.Integer(d["output_index"]); d["item_id"] != "fc_toolu_test" || index != 0 {
			t.Errorf("delta %v", d)
		}
		joined.WriteString(delta)
	}
	if joined.String() != arguments {
		t.Errorf("deltas join to %q", joined.String())
	}
	testEqualJSON(t, testOfType(out, "response.function_call_arguments.done"), `[{
		"type": "response.function_call_arguments.done", "sequence_number": `+testJSON(t, 3+len(deltas))+`,
		"item_id": "fc_toolu_test", "output_index": 0, "arguments": `+testJSON(t, arguments)+`}]`)
	testEqualJSON(t, testItem(testOfType(out, "response.output_item.done")[0]), `{"type": "function_call",
		"id": "fc_toolu_test", "call_id": "toolu_test", "name": "test_function", "status": "completed",
		"arguments": `+testJSON(t, arguments)+`}`)
	if n := len(testOfType(out, "response.output_item.done")); n != 1 {
		t.Errorf("%d output_item.done events", n)
	}
}

// The request's tool-name reverse mapping and namespaces apply to the streamed items, as in the
// non-stream path; a tool with no arguments streams "{}".
func TestResponsesBridgeStreamToolNamesAndNamespaces(t *testing.T) {
	testFixIDs(t)
	req := `{"input": "fetch the logs", "stream": true, "tools": [
		{"type": "function", "name": "actions/download-job-logs-for-workflow-run", "parameters": {"type": "object", "properties": {"job_id": {"type": "integer"}}}},
		{"type": "namespace", "name": "crm", "description": "CRM", "tools": [{"type": "function", "name": "lookup", "parameters": {"type": "object"}}]}]}`
	out := testRunStream(t, req, testEvents(
		testMessageStart(t, testModel, testUsage(10, 1)),
		testToolBlock(t, 0, "tool_use", "toolu_1", "actions_download-job-logs-for-workflow-run", `{"job_id": 123}`),
		testToolBlock(t, 1, "tool_use", "toolu_2", "crm__lookup", ""),
		testMessageDelta(t, map[string]any{"stop_reason": "tool_use"}, 20),
		testMessageStop,
	)...)
	var added, done []any
	for _, e := range testOfType(out, "response.output_item.added") {
		added = append(added, testItem(e))
	}
	for _, e := range testOfType(out, "response.output_item.done") {
		done = append(done, testItem(e))
	}
	testEqualJSON(t, added, `[
		{"type": "function_call", "id": "fc_toolu_1", "call_id": "toolu_1", "name": "actions/download-job-logs-for-workflow-run", "status": "in_progress", "arguments": ""},
		{"type": "function_call", "id": "fc_toolu_2", "call_id": "toolu_2", "name": "lookup", "namespace": "crm", "status": "in_progress", "arguments": ""}]`)
	testEqualJSON(t, done, `[
		{"type": "function_call", "id": "fc_toolu_1", "call_id": "toolu_1", "name": "actions/download-job-logs-for-workflow-run", "status": "completed", "arguments": "{\"job_id\": 123}"},
		{"type": "function_call", "id": "fc_toolu_2", "call_id": "toolu_2", "name": "lookup", "namespace": "crm", "status": "completed", "arguments": "{}"}]`)
	testEqualJSON(t, testFinal(t, out)["output"], `[
		{"type": "function_call", "id": "fc_toolu_1", "call_id": "toolu_1", "name": "actions/download-job-logs-for-workflow-run", "status": "completed", "arguments": "{\"job_id\": 123}"},
		{"type": "function_call", "id": "fc_toolu_2", "call_id": "toolu_2", "name": "lookup", "namespace": "crm", "status": "completed", "arguments": "{}"}]`)
}

// test_reasoning_item_closes_before_message_item_opens,
// test_reasoning_item_keeps_one_id_across_bridged_events_and_completed_output and
// test_completed_output_follows_the_streamed_output_indexes: thinking streams as a reasoning item
// that closes before the message opens, and the completed output keeps the streamed ids, order and
// the signed thinking as encrypted_content.
func TestResponsesBridgeStreamReasoningThenText(t *testing.T) {
	testFixIDs(t)
	out := testRunStream(t, `{"input": "Hi", "reasoning": {"effort": "low"}, "stream": true}`, testEvents(
		testMessageStart(t, testModel, testUsage(10, 1)),
		testThinkingBlock(t, 0, "let me think", "sig_1"),
		testTextBlock(t, 1, "Hello", "!"),
		testMessageDelta(t, map[string]any{"stop_reason": "end_turn"}, 8),
		testMessageStop,
	)...)
	testEqualStrings(t, testItemEvents(out), []string{
		"response.output_item.added reasoning", "response.output_item.done reasoning",
		"response.output_item.added message", "response.output_item.done message"})
	testEqualStrings(t, testTypes(out)[:7], []string{
		"response.created", "response.in_progress", "response.output_item.added",
		"response.reasoning_summary_text.delta", "response.reasoning_summary_text.done",
		"response.reasoning_summary_part.done", "response.output_item.done"})
	if got := testJoinedDeltas(out, "response.output_text.delta"); got != "Hello!" {
		t.Errorf("text = %q", got)
	}
	if got := testJoinedDeltas(out, "response.reasoning_summary_text.delta"); got != "let me think" {
		t.Errorf("reasoning = %q", got)
	}
	testEqualJSON(t, out[4].data, `{"type": "response.reasoning_summary_text.done", "sequence_number": 4,
		"item_id": "rs_uuid-2", "output_index": 0, "summary_index": 0, "text": "let me think"}`)
	testEqualJSON(t, out[5].data, `{"type": "response.reasoning_summary_part.done", "sequence_number": 5,
		"item_id": "rs_uuid-2", "output_index": 0, "summary_index": 0, "part": {"type": "summary_text", "text": "let me think"}}`)
	testEqualJSON(t, out[6].data, `{"type": "response.output_item.done", "sequence_number": 6, "output_index": 0,
		"item": {"id": "rs_uuid-2", "type": "reasoning", "summary": [{"type": "summary_text", "text": "let me think"}]}}`)
	// the item opens without a summary (LiteLLM leaves the null out)
	testEqualJSON(t, testItem(out[2].data), `{"id": "rs_uuid-2", "type": "reasoning", "status": "in_progress"}`)

	var addedIDs, addedTypes []any
	for i, e := range testOfType(out, "response.output_item.added") {
		if n, _ := jsonvalue.Integer(e["output_index"]); n != int64(i) {
			t.Errorf("added %d at output_index %v", i, e["output_index"])
		}
		addedIDs = append(addedIDs, testItem(e)["id"])
		addedTypes = append(addedTypes, testItem(e)["type"])
	}
	output := testOutput(t, testFinal(t, out))
	var ids, types []any
	for _, item := range output {
		ids = append(ids, item["id"])
		types = append(types, item["type"])
	}
	testEqualJSON(t, ids, testJSON(t, addedIDs))
	testEqualJSON(t, types, testJSON(t, addedTypes))
	testEqualJSON(t, output[0], `{"type": "reasoning", "id": "rs_uuid-2", "status": "completed", "role": "assistant",
		"content": [{"type": "output_text", "text": "let me think", "annotations": []}],
		"encrypted_content": "[{\"type\":\"thinking\",\"thinking\":\"let me think\",\"signature\":\"sig_1\"}]"}`)
}

// test_tool_only_stream_puts_the_function_call_at_output_index_zero and
// test_tool_only_stream_emits_no_message_item_events.
func TestResponsesBridgeStreamToolOnly(t *testing.T) {
	testFixIDs(t)
	out := testRunStream(t, `{"input": "Run the command pwd.", "stream": true, "tools": [{"type": "function", "name": "run_command", "parameters": {"type": "object"}}]}`, testEvents(
		testMessageStart(t, testModel, testUsage(10, 1)),
		testToolBlock(t, 0, "tool_use", "call_pwd", "run_command", `{"command":"pwd"}`),
		testMessageDelta(t, map[string]any{"stop_reason": "tool_use"}, 20),
		testMessageStop,
	)...)
	for _, e := range out {
		if index, has := e.data["output_index"]; has {
			if n, _ := jsonvalue.Integer(index); n != 0 {
				t.Errorf("%s at output_index %v", e.name, index)
			}
		}
		if strings.HasPrefix(e.name, "response.output_text") || strings.HasPrefix(e.name, "response.content_part") ||
			testItem(e.data)["type"] == "message" {
			t.Errorf("message event %s", e.name)
		}
	}
	output := testOutput(t, testFinal(t, out))
	if len(output) != 1 || output[0]["type"] != "function_call" {
		t.Errorf("output = %v", output)
	}
}

// test_empty_answer_stream_keeps_the_message_item_it_announced.
func TestResponsesBridgeStreamEmptyAnswerKeepsItsMessage(t *testing.T) {
	testFixIDs(t)
	out := testRunStream(t, `{"input": "Hi", "stream": true}`,
		testMessageStart(t, testModel, testUsage(10, 1)),
		testMessageDelta(t, map[string]any{"stop_reason": "end_turn"}, 1),
		testMessageStop)
	added := testOfType(out, "response.output_item.added")
	if len(added) != 1 || testItem(added[0])["type"] != "message" {
		t.Fatalf("added = %v", added)
	}
	testEqualJSON(t, testFinal(t, out)["output"], `[{"type": "message", "id": "`+jsonvalue.TextOr(testItem(added[0])["id"], "")+`",
		"status": "completed", "role": "assistant", "content": [{"type": "output_text", "text": "", "annotations": []}]}]`)
}

// A stream that ends after message_delta without message_stop is finished by Close; one that ends
// before any finish reason fails ("Stream ended before a finish_reason was received"), with the
// stream's response id and the next sequence number; one without an event completes empty.
func TestResponsesBridgeStreamClose(t *testing.T) {
	t.Run("finish_reason_without_message_stop", func(t *testing.T) {
		testFixIDs(t)
		out := testRunStream(t, `{"input": "Write the exploit.", "stream": true}`,
			testRefusalStream(t, "Here is the start.")[:5]...)
		if last := out[len(out)-1].name; last != "response.incomplete" {
			t.Errorf("last event %s", last)
		}
		if n := len(testOfType(out, "response.refusal.done")); n != 1 {
			t.Errorf("%d refusal.done events", n)
		}
	})
	t.Run("cut_before_the_finish_reason", func(t *testing.T) {
		testFixIDs(t)
		out := testRunStream(t, testTextRequest, testArgentinaStream(t)[:4]...)
		testEqualStrings(t, testTypes(out), []string{"response.created", "response.in_progress",
			"response.output_item.added", "response.content_part.added", "response.output_text.delta",
			"response.output_text.delta", "response.failed"})
		testEqualJSON(t, out[len(out)-1].data, `{"type": "response.failed", "sequence_number": 6, "response": {
			"id": "chatcmpl-uuid-1", "object": "response", "created_at": 1700000000, "model": "claude-sonnet-5-5",
			"status": "failed", "output": [],
			"error": {"code": "server_error", "message": "Stream ended before a finish_reason was received"}}}`)
	})
	t.Run("nothing_received", func(t *testing.T) {
		testFixIDs(t)
		out := testRunStream(t, testTextRequest)
		testEqualStrings(t, testTypes(out), []string{"response.created", "response.in_progress",
			"response.output_item.added", "response.content_part.added", "response.output_text.done",
			"response.content_part.done", "response.output_item.done", "response.completed"})
	})
}

// An Anthropic error event fails the response with a server_error, as LiteLLM's proxy reports the
// exception the chunk parser raises (status 500), and nothing follows it. Without a message of its
// own the error quotes the event.
func TestResponsesBridgeStreamErrorEvent(t *testing.T) {
	for _, tc := range []struct {
		name, event, message string
	}{
		{"api_error", `{"type": "error", "error": {"details": null, "type": "api_error", "message": "Internal server error"}}`,
			"Anthropic stream error: Internal server error"},
		{"overloaded", `{"type": "error", "error": {"type": "overloaded_error", "message": "Overloaded"}}`,
			"Anthropic stream error: Overloaded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testFixIDs(t)
			events := append(testArgentinaStream(t)[:4], tc.event)
			events = append(events, testArgentinaStream(t)[4:]...)
			out := testRunStream(t, testTextRequest, events...)
			last := out[len(out)-1]
			if last.name != "response.failed" || len(testOfType(out, "response.failed")) != 1 {
				t.Fatalf("events = %q", testTypes(out))
			}
			testEqualJSON(t, last.data, `{"type": "response.failed", "sequence_number": 6, "response": {
				"id": "chatcmpl-uuid-1", "object": "response", "created_at": 1700000000, "model": "claude-sonnet-5-5",
				"status": "failed", "output": [], "error": {"code": "server_error", "message": `+testJSON(t, tc.message)+`}}}`)
		})
	}
	t.Run("before_any_output", func(t *testing.T) {
		testFixIDs(t)
		out := testRunStream(t, testTextRequest, testMessageStart(t, testModel, testUsage(9, 1)),
			`{"type": "error", "error": {"type": "api_error"}}`)
		testEqualStrings(t, testTypes(out), []string{"response.failed"})
		failed, _ := jsonvalue.Object(out[0].data["response"])
		testEqualJSON(t, failed["error"], `{"code": "server_error", "message": "Anthropic stream error: {\"type\": \"error\", \"error\": {\"type\": \"api_error\"}}"}`)
	})
}

// test_streamed_named_tool_choice_is_echoed_in_responses_api_shape,
// test_streamed_unrecognized_tool_choice_is_echoed_as_auto and
// test_streamed_response_events_echo_requested_reasoning_with_both_keys.
func TestResponsesBridgeStreamEchoesToolChoiceAndReasoning(t *testing.T) {
	stream := func(t *testing.T, req string) []map[string]any {
		t.Helper()
		testFixIDs(t)
		out := testRunStream(t, req, testEvents(
			testMessageStart(t, testModel, testUsage(10, 1)),
			testToolBlock(t, 0, "tool_use", "call_pwd", "run_command", `{"command":"pwd"}`),
			testMessageDelta(t, map[string]any{"stop_reason": "tool_use"}, 20),
			testMessageStop,
		)...)
		var responses []map[string]any
		for _, e := range out {
			if r, ok := jsonvalue.Object(e.data["response"]); ok {
				responses = append(responses, r)
			}
		}
		testEqualStrings(t, testTypes(out)[:2], []string{"response.created", "response.in_progress"})
		if len(responses) != 3 || out[len(out)-1].name != "response.completed" {
			t.Fatalf("events = %q", testTypes(out))
		}
		return responses
	}
	tools := `"tools": [{"type": "function", "name": "run_command", "parameters": {"type": "object"}}]`
	for choice, want := range map[string]string{
		`{"type": "function", "name": "run_command"}`: `{"type": "function", "name": "run_command"}`,
		`"auto"`: `"auto"`,
	} {
		for _, r := range stream(t, `{"input": "Run the command pwd.", "stream": true, `+tools+`, "tool_choice": `+choice+`}`) {
			testEqualJSON(t, r["tool_choice"], want)
		}
	}
	for requested, want := range map[string]string{
		`{"effort": "high"}`:  `{"effort": "high", "summary": null}`,
		`{"summary": "auto"}`: `{"effort": null, "summary": "auto"}`,
	} {
		for _, r := range stream(t, `{"input": "Run the command pwd.", "stream": true, `+tools+`, "reasoning": `+requested+`}`) {
			testEqualJSON(t, r["reasoning"], want)
		}
	}
}

// The completed response is the one ToResponsesResponse makes of the same content, apart from the
// ids the stream announced.
func TestResponsesBridgeStreamCompletedMatchesTheNonStreamResponse(t *testing.T) {
	req := `{"input": "Weather?", "instructions": "Be brief.", "temperature": 0.5, "metadata": {"k": "v"}, "stream": true,
		"reasoning": {"effort": "low"},
		"tools": [{"type": "function", "name": "get_weather", "parameters": {"type": "object"}},
		          {"type": "custom", "name": "apply_patch"}]}`
	testFixIDs(t)
	out := testRunStream(t, req, testEvents(
		testMessageStart(t, testModel, map[string]any{"input_tokens": 20, "output_tokens": 1, "cache_read_input_tokens": 5}),
		testThinkingBlock(t, 0, "Check Paris.", "sig"),
		testTextBlock(t, 1, "Checking."),
		testToolBlock(t, 2, "tool_use", "toolu_w", "get_weather", `{"city": `, `"Paris"}`),
		testToolBlock(t, 3, "tool_use", "toolu_p", "apply_patch", `{"content": "*** Begin Patch"}`),
		testMessageDelta(t, map[string]any{"stop_reason": "tool_use"}, 30),
		testMessageStop,
	)...)
	streamed := testFinal(t, out)
	// the stream's response also carries the chunks' provider_specific_fields: the last thinking
	// block chunk, its signature
	testEqualJSON(t, streamed["provider_specific_fields"],
		`{"thinking_blocks": [{"type": "thinking", "thinking": "", "signature": "sig", "index": 0}]}`)
	delete(streamed, "provider_specific_fields")

	testFixIDs(t)
	resp := testDecode(t, `{"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-sonnet-5-5",
		"stop_reason": "tool_use", "usage": {"input_tokens": 20, "output_tokens": 30, "cache_read_input_tokens": 5}, "content": [
		{"type": "thinking", "thinking": "Check Paris.", "signature": "sig"},
		{"type": "text", "text": "Checking."},
		{"type": "tool_use", "id": "toolu_w", "name": "get_weather", "input": {"city": "Paris"}},
		{"type": "tool_use", "id": "toolu_p", "name": "apply_patch", "input": {"content": "*** Begin Patch"}}]}`)
	direct, err := ToResponsesResponse(resp, testDecode(t, req), testModel)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []map[string]any{streamed, direct} {
		delete(r, "id")
		for _, item := range testOutput(t, r) {
			if item["type"] == "message" || item["type"] == "reasoning" {
				delete(item, "id")
			}
		}
	}
	testEqualJSON(t, streamed, testJSON(t, direct))
	var customDone []any
	for _, e := range testOfType(out, "response.output_item.done") {
		if item := testItem(e); item["type"] == "custom_tool_call" {
			customDone = append(customDone, item)
		}
	}
	testEqualJSON(t, customDone, `[{"type": "custom_tool_call", "id": "ctc_toolu_p", "call_id": "toolu_p",
		"name": "apply_patch", "status": "completed", "input": "*** Begin Patch"}]`)
}

// A json_schema text format answered through the json_tool_call tool streams as message text, not
// as a function call (the chunk parser's JSON mode).
func TestResponsesBridgeStreamJSONToolAnswerIsText(t *testing.T) {
	testFixIDs(t)
	stream := NewResponsesStream(testDecode(t, testJSONSchemaRequest), "claude-3-7-sonnet", "claude-3-7-sonnet")
	var out []testStreamEvent
	emit := testCollector(t, &out)
	testFeed(t, stream, emit, testEvents(
		testMessageStart(t, "claude-3-7-sonnet-20250219", testUsage(10, 1)),
		testTextBlock(t, 0, "Here you go: "),
		testToolBlock(t, 1, "tool_use", "toolu_1", "json_tool_call", `{"a": `, `"ü"}`),
		testMessageDelta(t, map[string]any{"stop_reason": "tool_use"}, 20),
		testMessageStop,
	)...)
	if err := stream.Close(emit); err != nil {
		t.Fatal(err)
	}
	testCheckSequence(t, out)
	if got := testJoinedDeltas(out, "response.output_text.delta"); got != `{"a": "ü"}` {
		t.Errorf("text = %q", got)
	}
	final := testFinal(t, out)
	if final["status"] != "completed" {
		t.Errorf("status = %v", final["status"])
	}
	testEqualJSON(t, final["output"], `[{"type": "message", "id": "msg_uuid-2", "status": "completed", "role": "assistant",
		"content": [{"type": "output_text", "text": "{\"a\": \"ü\"}", "annotations": []}]}]`)
}

// The stream reads the provider's events for the upstream model from the start: a message_start
// without a model leaves JSON mode as the deployment's model needs it, not as the client's model name
// (an alias of the deployment) would.
func TestResponsesBridgeStreamContextIsTheUpstreamModels(t *testing.T) {
	testFixIDs(t)
	req := `{"input": "Hi", "text": {"format": {"type": "json_schema", "name": "risk", "schema": ` + testRiskSchema + `}}}`
	stream := NewResponsesStream(testDecode(t, req), "claude-sonnet-4-5", "claude-3-7-sonnet")
	var out []testStreamEvent
	emit := testCollector(t, &out)
	testFeed(t, stream, emit, testEvents(
		testMessageStart(t, "", testUsage(10, 1)),
		testToolBlock(t, 0, "tool_use", "toolu_1", "json_tool_call", testRiskEnvelope),
		testMessageDelta(t, map[string]any{"stop_reason": "tool_use"}, 20),
		testMessageStop,
	)...)
	if err := stream.Close(emit); err != nil {
		t.Fatal(err)
	}
	// the answer out of its envelope
	testEqualJSON(t, testDecode(t, testJoinedDeltas(out, "response.output_text.delta")), testRiskAnswer)
}

// The chunk parser (LiteLLM's ModelResponseIterator.chunk_parser), JSON mode.

const (
	testRiskSchema = `{"type": "object", "properties": {"tier": {"type": "integer"}, "summary": {"type": "string"}},
		"required": ["tier", "summary"]}`
	testRiskAnswer    = `{"tier": 3, "summary": "Two-hour read-only window on the loyalty APIs"}`
	testRiskEnvelope  = `{"name": "json_tool_call", "parameters": {"tier": 3, "summary": "Two-hour read-only window on the loyalty APIs"}}`
	testContactSchema = `{"type": "object", "properties": {"name": {"type": "string"}, "email": {"type": "string"}},
		"additionalProperties": false}`
	testPersonSchema = `{"type": "object", "properties": {"name": {"type": "string"}, "age": {"type": "integer"}},
		"required": ["name", "age"]}`
	testPersonAnswer = `{"name": "Ada", "age": 36}`
)

// testParserContext is the response context of a JSON-mode request with the schema (none when
// empty).
func testParserContext(t *testing.T, schema string) responseContext {
	t.Helper()
	ctx := responseContext{jsonMode: true}
	if schema != "" {
		ctx.answerSchema = newAnswerSchema(testDecode(t, schema))
	}
	return ctx
}

func testParse(t *testing.T, ctx responseContext, events ...string) []*chatChunk {
	t.Helper()
	parser := newChunkParser(ctx)
	var chunks []*chatChunk
	for _, e := range events {
		chunk, err := parser.parse(testDecode(t, e))
		if err != nil {
			t.Fatalf("parse %s: %v", e, err)
		}
		chunks = append(chunks, chunk)
	}
	if cut := parser.cut(); cut != nil {
		chunks = append(chunks, cut)
	}
	return chunks
}

func testContents(chunks []*chatChunk) []string {
	out := make([]string, len(chunks))
	for i, c := range chunks {
		out[i] = c.content
	}
	return out
}

// testJSONToolEvents is _json_tool_events: the json tool streamed in the fragments.
func testJSONToolEvents(t *testing.T, fragments ...string) []string {
	t.Helper()
	return testEvents(
		testMessageStart(t, "claude-emulated-structured-output", testUsage(10, 1)),
		testToolBlock(t, 0, "tool_use", "toolu_1", "json_tool_call", fragments...),
		testMessageDelta(t, map[string]any{"stop_reason": "tool_use", "stop_sequence": nil}, 20),
	)
}

// testJSONModeContents is _streamed_json_mode_contents / _schemaless_streamed_json_mode_contents.
func testJSONModeContents(t *testing.T, schema string, fragments ...string) []string {
	t.Helper()
	chunks := testParse(t, testParserContext(t, schema), testJSONToolEvents(t, fragments...)...)
	for _, c := range chunks {
		if len(c.toolCalls) > 0 {
			t.Errorf("tool call %+v", c.toolCalls)
		}
	}
	if last := chunks[len(chunks)-1]; last.finishReason != "stop" {
		t.Errorf("finish_reason = %q", last.finishReason)
	}
	return testContents(chunks)
}

// test_streamed_json_mode_without_schema_preserves_argument_fragments.
func TestResponsesBridgeStreamSchemalessJSONKeepsFragments(t *testing.T) {
	for _, fragments := range [][]string{
		{`{"summary":"`, "48420083852775e76508", `"}`},
		{`{"summary":"`, "1e5", `"}`},
		{`{"outer":`, `{"values": [3, 5]}`, "}"},
	} {
		if got := strings.Join(testJSONModeContents(t, "", fragments...), ""); got != strings.Join(fragments, "") {
			t.Errorf("%q: got %q", fragments, got)
		}
	}
}

// test_streamed_json_mode_without_schema_unwraps_values_only_from_a_one_piece_input.
func TestResponsesBridgeStreamSchemalessJSONUnwrapsOnePieceValues(t *testing.T) {
	nested := strings.Repeat("[", 300) + strings.Repeat("]", 300)
	tooDeep := `{"values": ` + strings.Repeat("[", 100000) + strings.Repeat("]", 100000) + "}"
	for _, tc := range []struct {
		fragments []string
		want      string
	}{
		{[]string{`{"values": [3, 5]}`}, "[3, 5]"},
		{[]string{" ", `{"values": [3, 5]}`, " "}, " [3, 5] "},
		{[]string{`{"count": 1e400}`}, `{"count": 1e400}`},
		{[]string{`{"values": [1e400]}`}, "[1e400]"},
		{[]string{`{"n": 1e5}`}, `{"n": 1e5}`},
		{[]string{`{"values": false}`}, "false"},
		{[]string{`{"values": null}`}, `{"values": null}`},
		{[]string{"[1, 2]"}, "[1, 2]"},
		{[]string{`"x"`}, `"x"`},
		{[]string{"5"}, "5"},
		{[]string{`{"values": "é"}`}, `"\u00e9"`},
		{[]string{`{"values": ` + nested + "}"}, nested},
		{[]string{tooDeep}, tooDeep},
	} {
		if got := strings.Join(testJSONModeContents(t, "", tc.fragments...), ""); got != tc.want {
			t.Errorf("%.40q: got %.40q, want %.40q", tc.fragments, got, tc.want)
		}
	}
}

// test_streamed_json_mode_without_schema_unwraps_each_json_tool_blocks_one_piece_input.
func TestResponsesBridgeStreamSchemalessJSONUnwrapsEachBlock(t *testing.T) {
	chunks := testParse(t, testParserContext(t, ""), testEvents(
		testMessageStart(t, "claude-opus-5", testUsage(10, 1)),
		testToolBlock(t, 0, "tool_use", "toolu_1", "json_tool_call", `{"values": [1]}`),
		testToolBlock(t, 1, "tool_use", "toolu_2", "json_tool_call", `{"values": [2]}`),
		testMessageDelta(t, map[string]any{"stop_reason": "tool_use"}, 40),
	)...)
	if got := strings.Join(testContents(chunks), ""); got != "[1][2]" {
		t.Errorf("got %q", got)
	}
}

// test_streamed_json_mode_envelope_is_unwrapped_when_the_block_ends.
func TestResponsesBridgeStreamJSONEnvelopeUnwrappedAtBlockEnd(t *testing.T) {
	e := testRiskEnvelope
	contents := testJSONModeContents(t, testRiskSchema, e[:9], e[9:40], e[40:])
	testEqualJSON(t, testDecode(t, strings.Join(contents, "")), testRiskAnswer)
	for _, c := range contents[:len(contents)-2] {
		if c != "" {
			t.Errorf("contents = %q", contents)
		}
	}
}

// test_streamed_json_mode_schema_object_streams_as_it_arrives.
func TestResponsesBridgeStreamJSONSchemaObjectStreams(t *testing.T) {
	a := testRiskAnswer
	contents := testJSONModeContents(t, testRiskSchema, a[:4], a[4:12], a[12:])
	if strings.Join(contents, "") != a {
		t.Errorf("joined = %q", strings.Join(contents, ""))
	}
	testEqualStrings(t, contents[3:], []string{a[:12], a[12 : len(a)-1], "", "}"})
}

// test_streamed_json_mode_truncated_output_is_passed_through_untouched.
func TestResponsesBridgeStreamJSONTruncatedPassesThrough(t *testing.T) {
	contents := testJSONModeContents(t, testRiskSchema, `{"na`, `me": "json_tool_call", "parameters": {"tier": 3`)
	if got := strings.Join(contents, ""); got != `{"name": "json_tool_call", "parameters": {"tier": 3` {
		t.Errorf("got %q", got)
	}
}

// test_streamed_json_mode_name_property_answer_streams_once_its_name_value_is_known and
// test_streamed_json_mode_partial_name_value_waits_for_the_value_to_close.
func TestResponsesBridgeStreamJSONNamePropertyAnswer(t *testing.T) {
	a := `{"name": "Ada", "email": "ada@example.com"}`
	contents := testJSONModeContents(t, testContactSchema, a[:6], a[6:24], a[24:])
	testEqualStrings(t, contents[2:], []string{"", a[:24], a[24 : len(a)-1], "", "}"})

	a = `{"name": "Ada"}`
	contents = testJSONModeContents(t, testContactSchema, a[:11], a[11:])
	testEqualStrings(t, contents[2:], []string{"", a[:len(a)-1], "", "}"})
}

func testPreambleAndThinking(t *testing.T) []string {
	t.Helper()
	return testEvents(
		testBlock(t, 0, map[string]any{"type": "thinking", "thinking": "", "signature": ""},
			map[string]any{"type": "thinking_delta", "thinking": "7 * 142 = 994"},
			map[string]any{"type": "signature_delta", "signature": "sig"}),
		testTextBlock(t, 1, "**Working it out:** ", "the count is **120**"),
	)
}

// test_streamed_json_mode_drops_prose_written_before_the_json_tool and
// test_streamed_json_mode_returns_prose_when_claude_skips_the_json_tool.
func TestResponsesBridgeStreamJSONProseBeforeTheTool(t *testing.T) {
	p := testPersonAnswer
	chunks := testParse(t, testParserContext(t, testPersonSchema), testEvents(
		testMessageStart(t, "claude-opus-5", testUsage(10, 1)),
		testPreambleAndThinking(t),
		testToolBlock(t, 2, "tool_use", "toolu_1", "json_tool_call", p[:5], p[5:]),
		testMessageDelta(t, map[string]any{"stop_reason": "tool_use"}, 40),
	)...)
	testEqualJSON(t, testDecode(t, strings.Join(testContents(chunks), "")), p)
	var reasoning strings.Builder
	for _, c := range chunks {
		if len(c.toolCalls) > 0 {
			t.Errorf("tool call %+v", c.toolCalls)
		}
		if c.reasoningContent != nil {
			reasoning.WriteString(*c.reasoningContent)
		}
	}
	if reasoning.String() != "7 * 142 = 994" {
		t.Errorf("reasoning = %q", reasoning.String())
	}

	chunks = testParse(t, testParserContext(t, testPersonSchema), testEvents(
		testMessageStart(t, "claude-opus-5", testUsage(10, 1)),
		testPreambleAndThinking(t),
		testMessageDelta(t, map[string]any{"stop_reason": "end_turn"}, 40),
	)...)
	if got := strings.Join(testContents(chunks), ""); got != "**Working it out:** the count is **120**" {
		t.Errorf("got %q", got)
	}
}

// test_streamed_json_mode_sends_prose_ahead_of_a_caller_tool_call.
func TestResponsesBridgeStreamJSONProseAheadOfACallerTool(t *testing.T) {
	chunks := testParse(t, testParserContext(t, testPersonSchema), testEvents(
		testMessageStart(t, "claude-opus-5", testUsage(10, 1)),
		testTextBlock(t, 0, "**Working it out:** ", "the count is **120**"),
		testToolBlock(t, 1, "tool_use", "toolu_2", "get_weather", `{"city": "Paris"}`),
		testMessageDelta(t, map[string]any{"stop_reason": "tool_use"}, 40),
	)...)
	toolAt := -1
	for i, c := range chunks {
		if len(c.toolCalls) > 0 {
			toolAt = i
			break
		}
	}
	if toolAt < 0 {
		t.Fatal("no tool call")
	}
	if got := strings.Join(testContents(chunks[:toolAt+1]), ""); got != "**Working it out:** the count is **120**" {
		t.Errorf("text before the tool = %q", got)
	}
	if chunks[toolAt].toolCalls[0].name != "get_weather" {
		t.Errorf("tool = %+v", chunks[toolAt].toolCalls[0])
	}
}

// test_streamed_native_output_text_is_not_held_back.
func TestResponsesBridgeStreamNativeOutputIsNotHeld(t *testing.T) {
	p := testPersonAnswer
	chunks := testParse(t, testParserContext(t, ""), testEvents(
		testMessageStart(t, "claude-opus-5", testUsage(10, 1)),
		testTextBlock(t, 0, p[:6], p[6:]),
		testMessageDelta(t, map[string]any{"stop_reason": "end_turn"}, 40),
	)...)
	testEqualStrings(t, testContents(chunks)[2:4], []string{p[:6], p[6:]})
}

// test_streamed_json_mode_text_is_delivered_when_the_stream_ends_before_the_block_stops and
// test_streamed_json_mode_complete_envelope_is_unwrapped_when_the_stream_ends_before_the_block_stops.
func TestResponsesBridgeStreamJSONCutStreamDeliversItsText(t *testing.T) {
	for _, sent := range []string{testRiskEnvelope[:len(testRiskEnvelope)-1], testRiskAnswer} {
		events := testJSONToolEvents(t, sent[:9], sent[9:30], sent[30:])
		chunks := testParse(t, testParserContext(t, testRiskSchema), events[:len(events)-2]...)
		if got := strings.Join(testContents(chunks), ""); got != sent {
			t.Errorf("got %q, want %q", got, sent)
		}
	}
	events := testJSONToolEvents(t, testRiskEnvelope[:9], testRiskEnvelope[9:30], testRiskEnvelope[30:])
	chunks := testParse(t, testParserContext(t, testRiskSchema), events[:len(events)-2]...)
	testEqualJSON(t, testDecode(t, strings.Join(testContents(chunks), "")), testRiskAnswer)
}

// test_streamed_json_mode_answer_beside_a_client_tool_call_keeps_that_call_usable and
// test_streamed_json_mode_answer_cut_at_max_tokens_ends_with_length.
func TestResponsesBridgeStreamJSONAnswerBesideAClientTool(t *testing.T) {
	a := testRiskAnswer
	chunks := testParse(t, testParserContext(t, testRiskSchema), testEvents(
		testMessageStart(t, "claude-emulated-structured-output", testUsage(10, 1)),
		testToolBlock(t, 0, "tool_use", "toolu_1", "json_tool_call", a[:9], a[9:]),
		testToolBlock(t, 1, "tool_use", "toolu_weather", "get_weather", `{"city": "Paris"}`),
		testMessageDelta(t, map[string]any{"stop_reason": "tool_use", "stop_sequence": nil}, 20),
	)...)
	var arguments strings.Builder
	for _, c := range chunks {
		if len(c.toolCalls) > 0 {
			if c.toolCalls[0].index != 0 {
				t.Errorf("tool call index %d", c.toolCalls[0].index)
			}
			arguments.WriteString(c.toolCalls[0].arguments)
		}
	}
	if got := strings.Join(testContents(chunks), ""); got != a {
		t.Errorf("text = %q", got)
	}
	if arguments.String() != `{"city": "Paris"}` {
		t.Errorf("arguments = %q", arguments.String())
	}
	if last := chunks[len(chunks)-1]; last.finishReason != "tool_calls" {
		t.Errorf("finish_reason = %q", last.finishReason)
	}

	events := testJSONToolEvents(t, `{"tier": 3, "summ`)
	events[len(events)-1] = testMessageDelta(t, map[string]any{"stop_reason": "max_tokens", "stop_sequence": nil}, 20)
	chunks = testParse(t, testParserContext(t, testRiskSchema), events...)
	if got := strings.Join(testContents(chunks), ""); got != `{"tier": 3, "summ` {
		t.Errorf("text = %q", got)
	}
	if last := chunks[len(chunks)-1]; last.finishReason != "length" {
		t.Errorf("finish_reason = %q", last.finishReason)
	}
}

// Converse puts a guardrail's trace on the chunk itself, not on its delta: response.completed carries it
// (the delta's fields win), while the message of the stored chat response keeps the deltas' alone.
func TestChatStreamKeepsChunkProviderFields(t *testing.T) {
	stream := NewChatStream(testDecode(t, `{"input":"hi","stream":true}`), testModel)
	var events []testStreamEvent
	emit := testCollector(t, &events)
	for _, chunk := range []string{
		`{"choices":[{"delta":{"content":"Hi","provider_specific_fields":{"a":"delta"}}}],"provider_specific_fields":{"a":"chunk"}}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}],"provider_specific_fields":{}}`,
		`{"choices":[{"delta":{}}],"provider_specific_fields":{"trace":{"guardrail":"ok"}}}`,
	} {
		stream.Chunk(testDecode(t, chunk), emit)
	}
	if err := stream.Close(emit); err != nil {
		t.Fatal(err)
	}
	last := events[len(events)-1]
	if last.name != "response.completed" {
		t.Fatalf("last event = %s", last.name)
	}
	response, _ := jsonvalue.Object(last.data["response"])
	testEqualJSON(t, response["provider_specific_fields"], `{"a":"delta","trace":{"guardrail":"ok"}}`)
	choices, _ := jsonvalue.Array(stream.s.completion["choices"])
	choice, _ := jsonvalue.Object(choices[0])
	message, _ := jsonvalue.Object(choice["message"])
	testEqualJSON(t, message["provider_specific_fields"], `{"a":"delta"}`)
}
