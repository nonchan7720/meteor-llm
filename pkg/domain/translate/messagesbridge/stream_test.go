package messagesbridge_test

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messagesbridge"
)

// The expected values below are LiteLLM's, from
// tests/unit/llms/anthropic/messages/responses_adapters/test_responses_adapters_streaming_iterator.py and the
// stream cases of test_responses_adapters_handler.py. LiteLLM's _process_all feeds events without the message_start
// its iterator sends before reading the upstream; here every stream starts with it, so those tests skip it.

// streamIncomplete is LiteLLM's INCOMPLETE_STREAM_ERROR_MESSAGE.
const streamIncomplete = "Provider stream ended before emitting a message_stop event; the response is incomplete " +
	"and any partial content (e.g. tool_use input JSON) may be truncated."

// streamEvent is one event the stream emitted: its SSE event name and its data.
type streamEvent struct {
	name string
	data map[string]any
}

// streamFeed sends each upstream event (JSON data, its event name taken from its type) to s and returns what s
// emitted, closing the stream when closing is set.
func streamFeed(t *testing.T, s translate.Stream, closing bool, events ...string) []streamEvent {
	t.Helper()
	var out []streamEvent
	emit := func(name string, data []byte) {
		m := object(t, string(data))
		if m["type"] != name {
			t.Errorf("event %q carries data of type %v", name, m["type"])
		}
		out = append(out, streamEvent{name: name, data: m})
	}
	for _, e := range events {
		name, _ := object(t, e)["type"].(string)
		if err := s.Event(name, []byte(e), emit); err != nil {
			t.Fatalf("Event %s: %v", e, err)
		}
	}
	if closing {
		if err := s.Close(emit); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
	return out
}

// streamDrain is LiteLLM's _drain_async: the whole stream, closed once the upstream ends.
func streamDrain(t *testing.T, events ...string) []streamEvent {
	t.Helper()
	return streamFeed(t, messagesbridge.NewMessagesStream(nil, "m"), true, events...)
}

// streamProcess is LiteLLM's _process_all: the events the upstream events make, the stream left open, without
// the leading message_start.
func streamProcess(t *testing.T, events ...string) []streamEvent {
	t.Helper()
	out := streamFeed(t, messagesbridge.NewMessagesStream(nil, "m"), false, events...)
	if len(out) == 0 || out[0].name != "message_start" {
		t.Fatalf("the stream does not start with message_start: %v", streamShape(out))
	}
	return out[1:]
}

// streamShape is each event's type, with its index when it has one.
func streamShape(events []streamEvent) []string {
	out := make([]string, 0, len(events))
	for _, e := range events {
		if index, ok := e.data["index"]; ok {
			out = append(out, fmt.Sprintf("%s %v", e.name, index))
			continue
		}
		out = append(out, e.name)
	}
	return out
}

// streamData is the data of the events.
func streamData(events []streamEvent) []any {
	out := make([]any, 0, len(events))
	for _, e := range events {
		out = append(out, e.data)
	}
	return out
}

// streamSameShape fails the test unless the events have the shape want.
func streamSameShape(t *testing.T, events []streamEvent, want ...string) {
	t.Helper()
	if got := streamShape(events); strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// streamOfType is the events whose type is name.
func streamOfType(events []streamEvent, name string) []streamEvent {
	var out []streamEvent
	for _, e := range events {
		if e.name == name {
			out = append(out, e)
		}
	}
	return out
}

// streamDeltas is the delta field key of the content_block_delta events whose delta type is deltaType.
func streamDeltas(events []streamEvent, deltaType, key string) []any {
	var out []any
	for _, e := range streamOfType(events, "content_block_delta") {
		if delta := e.data["delta"].(map[string]any); delta["type"] == deltaType {
			out = append(out, delta[key])
		}
	}
	return out
}

// streamJoin is the strings joined.
func streamJoin(values []any) string {
	var b strings.Builder
	for _, v := range values {
		s, _ := v.(string)
		b.WriteString(s)
	}
	return b.String()
}

// streamMarshal is v as JSON.
func streamMarshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

var streamMessageID = regexp.MustCompile(`^msg_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestMessagesBridgeStreamMessageStartEmittedExactlyOnce(t *testing.T) {
	t.Parallel()
	// TestMessageStartEmittedExactlyOnce, TestProcessEventResponseCreatedGuard
	events := streamDrain(t,
		`{"type": "response.created"}`,
		`{"type": "response.created"}`,
		`{"type": "response.output_text.delta", "item_id": "m1", "delta": "hi"}`)
	if got := len(streamOfType(events, "message_start")); got != 1 {
		t.Errorf("%d message_start events, want 1", got)
	}
	if events[0].name != "message_start" {
		t.Fatalf("first event %s, want message_start", events[0].name)
	}
	if got := streamDeltas(events, "text_delta", "text"); streamJoin(got) != "hi" {
		t.Errorf("text %v, want hi", got)
	}
	start := events[0].data
	message := start["message"].(map[string]any)
	id, _ := message["id"].(string)
	if !streamMessageID.MatchString(id) {
		t.Errorf("message id %q is not msg_ and a UUID4", id)
	}
	delete(message, "id")
	sameJSON(t, start, `{"type": "message_start", "message": {"type": "message", "role": "assistant", "content": [],
	  "model": "m", "stop_reason": null, "stop_sequence": null,
	  "usage": {"input_tokens": 0, "output_tokens": 0, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0}}}`)
}

func TestMessagesBridgeStreamMessageIDsDiffer(t *testing.T) {
	t.Parallel()
	first := streamDrain(t, `{"type": "response.created"}`)[0].data["message"].(map[string]any)["id"]
	second := streamDrain(t, `{"type": "response.created"}`)[0].data["message"].(map[string]any)["id"]
	if first == second {
		t.Errorf("two streams share the message id %v", first)
	}
}

// streamGptTurn is TestReasoningItemWithoutSummaryText._gpt_turn.
func streamGptTurn(t *testing.T, deltas []string, encrypted any) []string {
	t.Helper()
	events := []string{
		`{"type": "response.created"}`,
		`{"type": "response.output_item.added", "item": {"type": "reasoning", "id": "rs_1"}}`,
	}
	for _, d := range deltas {
		events = append(events, streamMarshal(t, map[string]any{
			"type": "response.reasoning_summary_text.delta", "item_id": "rs_1", "delta": d,
		}))
	}
	return append(events,
		streamMarshal(t, map[string]any{
			"type": "response.output_item.done",
			"item": map[string]any{"type": "reasoning", "id": "rs_1", "encrypted_content": encrypted},
		}),
		`{"type": "response.output_item.added", "item": {"type": "message", "id": "msg_1"}}`,
		`{"type": "response.output_text.delta", "item_id": "msg_1", "delta": "Hello"}`,
		`{"type": "response.output_item.done", "item": {"type": "message", "id": "msg_1"}}`,
		`{"type": "response.completed"}`)
}

func TestMessagesBridgeStreamReasoningWithoutSummaryText(t *testing.T) {
	t.Parallel()
	t.Run("no summary emits no thinking block", func(t *testing.T) {
		events := streamDrain(t, streamGptTurn(t, nil, nil)...)
		streamSameShape(t, events[1:], "content_block_start 0", "content_block_delta 0", "content_block_stop 0",
			"message_delta", "message_stop")
		sameJSON(t, events[1].data["content_block"], `{"type": "text", "text": ""}`)
	})
	t.Run("only empty summary deltas emit no thinking block", func(t *testing.T) {
		events := streamDrain(t, streamGptTurn(t, []string{"", ""}, nil)...)
		if got := streamDeltas(events, "thinking_delta", "thinking"); len(got) != 0 {
			t.Errorf("thinking deltas %v, want none", got)
		}
		for _, e := range streamOfType(events, "content_block_start") {
			if e.data["content_block"].(map[string]any)["type"] == "thinking" {
				t.Errorf("a thinking block was opened: %v", e.data)
			}
		}
	})
	t.Run("summary text still emits a thinking block", func(t *testing.T) {
		events := streamDrain(t, streamGptTurn(t, []string{"Weigh", "ing options"}, nil)...)
		streamSameShape(t, events[1:], "content_block_start 0", "content_block_delta 0", "content_block_delta 0",
			"content_block_delta 0", "content_block_stop 0", "content_block_start 1", "content_block_delta 1",
			"content_block_stop 1", "message_delta", "message_stop")
		sameJSON(t, events[1].data["content_block"], `{"type": "thinking", "thinking": "", "signature": ""}`)
		if got := streamJoin(streamDeltas(events, "thinking_delta", "thinking")); got != "Weighing options" {
			t.Errorf("thinking %q", got)
		}
	})
	t.Run("the reasoning item id is never streamed as a signature", func(t *testing.T) {
		events := streamDrain(t, streamGptTurn(t, []string{"Weighing options"}, nil)...)
		for i, e := range events {
			delta, _ := e.data["delta"].(map[string]any)
			if delta["type"] != "signature_delta" {
				continue
			}
			sameJSON(t, e.data, `{"type": "content_block_delta", "index": 0, "delta": {"type": "signature_delta", "signature": ""}}`)
			sameJSON(t, events[i+1].data, `{"type": "content_block_stop", "index": 0}`)
		}
		if got := streamDeltas(events, "signature_delta", "signature"); len(got) != 1 {
			t.Errorf("signature deltas %v, want one", got)
		}
	})
}

func TestMessagesBridgeStreamRawReasoningTextIsThinking(t *testing.T) {
	t.Parallel()
	t.Run("reasoning text deltas become one closed thinking block", func(t *testing.T) {
		events := streamDrain(t,
			`{"type": "response.created"}`,
			`{"type": "response.output_item.added", "item": {"type": "reasoning", "id": "rs_1"}}`,
			`{"type": "response.reasoning_text.delta", "item_id": "rs_1", "content_index": 0, "delta": "17*23"}`,
			`{"type": "response.reasoning_text.delta", "item_id": "rs_1", "content_index": 0, "delta": " is 391."}`,
			`{"type": "response.output_item.done", "item": {"type": "reasoning", "id": "rs_1"}}`,
			`{"type": "response.output_item.added", "item": {"type": "message", "id": "msg_1"}}`,
			`{"type": "response.output_text.delta", "item_id": "msg_1", "delta": "391"}`,
			`{"type": "response.output_item.done", "item": {"type": "message", "id": "msg_1"}}`,
			`{"type": "response.completed"}`)
		sameJSON(t, streamData(events[1:len(events)-2]), `[
		  {"type": "content_block_start", "index": 0, "content_block": {"type": "thinking", "thinking": "", "signature": ""}},
		  {"type": "content_block_delta", "index": 0, "delta": {"type": "thinking_delta", "thinking": "17*23"}},
		  {"type": "content_block_delta", "index": 0, "delta": {"type": "thinking_delta", "thinking": " is 391."}},
		  {"type": "content_block_delta", "index": 0, "delta": {"type": "signature_delta", "signature": ""}},
		  {"type": "content_block_stop", "index": 0},
		  {"type": "content_block_start", "index": 1, "content_block": {"type": "text", "text": ""}},
		  {"type": "content_block_delta", "index": 1, "delta": {"type": "text_delta", "text": "391"}},
		  {"type": "content_block_stop", "index": 1}]`)
	})
	t.Run("a whole reasoning item without deltas becomes one closed thinking block", func(t *testing.T) {
		item := `{"type": "reasoning", "id": "rs_1", "summary": [],
		  "content": [{"type": "reasoning_text", "text": "Just answer 391."}], "encrypted_content": null}`
		events := streamDrain(t,
			`{"type": "response.created"}`,
			`{"type": "response.output_item.added", "item": `+item+`}`,
			`{"type": "response.output_item.done", "item": `+item+`}`,
			`{"type": "response.output_item.added", "item": {"type": "message", "id": "msg_1"}}`,
			`{"type": "response.output_text.delta", "item_id": "msg_1", "delta": "391"}`,
			`{"type": "response.output_item.done", "item": {"type": "message", "id": "msg_1"}}`,
			`{"type": "response.completed"}`)
		sameJSON(t, streamData(events[1:len(events)-2]), `[
		  {"type": "content_block_start", "index": 0, "content_block": {"type": "thinking", "thinking": "", "signature": ""}},
		  {"type": "content_block_delta", "index": 0, "delta": {"type": "thinking_delta", "thinking": "Just answer 391."}},
		  {"type": "content_block_delta", "index": 0, "delta": {"type": "signature_delta", "signature": ""}},
		  {"type": "content_block_stop", "index": 0},
		  {"type": "content_block_start", "index": 1, "content_block": {"type": "text", "text": ""}},
		  {"type": "content_block_delta", "index": 1, "delta": {"type": "text_delta", "text": "391"}},
		  {"type": "content_block_stop", "index": 1}]`)
	})
}

func TestMessagesBridgeStreamEncryptedReasoningIsStreamedForReplay(t *testing.T) {
	t.Parallel()
	signature := "litellm_encrypted_reasoning:" + encryptedReasoning
	t.Run("encrypted content is the signature streamed before the block closes", func(t *testing.T) {
		events := streamDrain(t, streamGptTurn(t, []string{"Weighing options"}, encryptedReasoning)...)
		sameJSON(t, streamData(events[1:5]), `[
		  {"type": "content_block_start", "index": 0, "content_block": {"type": "thinking", "thinking": "", "signature": ""}},
		  {"type": "content_block_delta", "index": 0, "delta": {"type": "thinking_delta", "thinking": "Weighing options"}},
		  {"type": "content_block_delta", "index": 0, "delta": {"type": "signature_delta", "signature": "`+signature+`"}},
		  {"type": "content_block_stop", "index": 0}]`)
	})
	t.Run("reasoning without summary streams a redacted thinking block", func(t *testing.T) {
		events := streamDrain(t, streamGptTurn(t, nil, encryptedReasoning)...)
		streamSameShape(t, events[1:], "content_block_start 0", "content_block_stop 0", "content_block_start 1",
			"content_block_delta 1", "content_block_stop 1", "message_delta", "message_stop")
		sameJSON(t, events[1].data["content_block"], `{"type": "redacted_thinking", "data": "`+signature+`"}`)
	})
	t.Run("summary parts are separated inside the one thinking block", func(t *testing.T) {
		events := streamProcess(t,
			`{"type": "response.created"}`,
			`{"type": "response.output_item.added", "item": {"type": "reasoning", "id": "rs_1"}}`,
			`{"type": "response.reasoning_summary_part.added", "item_id": "rs_1", "summary_index": 0}`,
			`{"type": "response.reasoning_summary_text.delta", "item_id": "rs_1", "delta": "First."}`,
			`{"type": "response.reasoning_summary_part.added", "item_id": "rs_1", "summary_index": 1}`,
			`{"type": "response.reasoning_summary_text.delta", "item_id": "rs_1", "delta": "Second."}`,
			`{"type": "response.output_item.done", "item": {"type": "reasoning", "id": "rs_1"}}`)
		if got := streamJoin(streamDeltas(events, "thinking_delta", "thinking")); got != "First.\n\nSecond." {
			t.Errorf("thinking %q", got)
		}
		if got := len(streamOfType(events, "content_block_start")); got != 1 {
			t.Errorf("%d blocks, want 1", got)
		}
	})
}

// streamChatCompletionsToolTurn is TestToolUseBlockClosedExactlyOnce._chat_completions_bridge_tool_turn.
var streamChatCompletionsToolTurn = []string{
	`{"type": "response.created"}`,
	`{"type": "response.output_item.added", "item": {"type": "function_call", "id": "call_1", "call_id": "call_1", "name": "get_weather"}}`,
	`{"type": "response.function_call_arguments.delta", "item_id": "call_1", "delta": "{\"city\": \""}`,
	`{"type": "response.function_call_arguments.delta", "item_id": "call_1", "delta": "Tokyo\"}"}`,
	`{"type": "response.function_call_arguments.done", "item_id": "call_1", "arguments": "{\"city\": \"Tokyo\"}"}`,
	`{"type": "response.output_item.done", "item": {"type": "function_call", "id": "call_1", "call_id": "call_1", "status": "completed"}}`,
	`{"type": "response.output_item.done", "item": {"type": "message", "id": "chatcmpl-123", "status": "completed"}}`,
	`{"type": "response.completed"}`,
}

func TestMessagesBridgeStreamToolUseBlockClosedExactlyOnce(t *testing.T) {
	t.Parallel()
	events := streamDrain(t, streamChatCompletionsToolTurn...)
	streamSameShape(t, events, "message_start", "content_block_start 0", "content_block_delta 0",
		"content_block_delta 0", "content_block_stop 0", "message_delta", "message_stop")
	sameJSON(t, events[1].data["content_block"], `{"type": "tool_use", "id": "call_1", "name": "get_weather", "input": {}}`)
	if got := streamJoin(streamDeltas(events, "input_json_delta", "partial_json")); got != `{"city": "Tokyo"}` {
		t.Errorf("input %q", got)
	}
}

func TestMessagesBridgeStreamTextDeltaWithoutOutputItemAdded(t *testing.T) {
	t.Parallel()
	t.Run("a content_block_start is synthesized before the delta", func(t *testing.T) {
		events := streamProcess(t,
			`{"type": "response.output_text.delta", "item_id": "i1", "delta": "Hel"}`,
			`{"type": "response.output_text.delta", "item_id": "i1", "delta": "lo"}`)
		sameJSON(t, streamData(events), `[
		  {"type": "content_block_start", "index": 0, "content_block": {"type": "text", "text": ""}},
		  {"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": "Hel"}},
		  {"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": "lo"}}]`)
	})
	t.Run("a delta without item id never yields a negative index", func(t *testing.T) {
		events := streamProcess(t, `{"type": "response.output_text.delta", "delta": "Hi"}`)
		streamSameShape(t, events, "content_block_start 0", "content_block_delta 0")
	})
	t.Run("an unregistered item id opens a new text block", func(t *testing.T) {
		events := streamProcess(t,
			`{"type": "response.output_item.added", "item": {"type": "reasoning", "id": "rs_1"}}`,
			`{"type": "response.reasoning_summary_text.delta", "item_id": "rs_1", "delta": "hm"}`,
			`{"type": "response.output_text.delta", "item_id": "m1", "delta": "Hi"}`)
		sameJSON(t, events[2].data, `{"type": "content_block_start", "index": 1, "content_block": {"type": "text", "text": ""}}`)
		streamSameShape(t, events[2:], "content_block_start 1", "content_block_delta 1")
	})
	t.Run("a registered item id does not synthesize a start", func(t *testing.T) {
		events := streamProcess(t,
			`{"type": "response.output_item.added", "item": {"type": "message", "id": "m1"}}`,
			`{"type": "response.output_text.delta", "item_id": "m1", "delta": "Hi"}`)
		streamSameShape(t, events, "content_block_start 0", "content_block_delta 0")
	})
}

func TestMessagesBridgeStreamCompletedUsageCarriesCacheTokens(t *testing.T) {
	t.Parallel()
	events := streamProcess(t, `{"type": "response.completed", "response": {"status": "completed", "output": [],
	  "usage": {"input_tokens": 4017, "input_tokens_details": {"cached_tokens": 4004, "cache_write_tokens": 10},
	    "output_tokens": 5, "total_tokens": 4022}}}`)
	sameJSON(t, streamData(events), `[
	  {"type": "message_delta", "delta": {"stop_reason": "end_turn", "stop_sequence": null},
	   "usage": {"input_tokens": 3, "output_tokens": 5, "cache_creation_input_tokens": 10, "cache_read_input_tokens": 4004}},
	  {"type": "message_stop"}]`)
}

func TestMessagesBridgeStreamRefusal(t *testing.T) {
	t.Parallel()
	t.Run("refusal deltas stream as text and stop with refusal details", func(t *testing.T) {
		events := streamProcess(t,
			`{"type": "response.created"}`,
			`{"type": "response.output_item.added", "item": {"type": "message", "id": "msg_1"}}`,
			`{"type": "response.refusal.delta", "item_id": "msg_1", "delta": "I cannot fulfill this."}`,
			`{"type": "response.output_item.done", "item": {"type": "message", "id": "msg_1"}}`,
			`{"type": "response.completed", "response": {"status": "completed",
			  "output": [{"type": "message", "content": [{"type": "refusal", "refusal": "I cannot fulfill this."}]}], "usage": null}}`)
		streamSameShape(t, events, "content_block_start 0", "content_block_delta 0", "content_block_stop 0",
			"message_delta", "message_stop")
		sameJSON(t, events[1].data["delta"], `{"type": "text_delta", "text": "I cannot fulfill this."}`)
		sameJSON(t, events[3].data["delta"], `{"stop_reason": "refusal", "stop_sequence": null,
		  "stop_details": {"type": "refusal", "category": null, "explanation": "I cannot fulfill this."}}`)
	})
	t.Run("a refusal in the completed response sets stop_reason refusal", func(t *testing.T) {
		events := streamProcess(t, `{"type": "response.completed", "response": {"status": "completed",
		  "output": [{"type": "message", "content": [{"type": "refusal", "refusal": "Policy violation"}]}], "usage": null}}`)
		sameJSON(t, events[0].data["delta"], `{"stop_reason": "refusal", "stop_sequence": null,
		  "stop_details": {"type": "refusal", "category": null, "explanation": "Policy violation"}}`)
	})
	t.Run("streamed refusal text alone sets stop_reason refusal", func(t *testing.T) {
		events := streamProcess(t,
			`{"type": "response.refusal.delta", "item_id": "msg_1", "delta": "I can"}`,
			`{"type": "response.refusal.delta", "item_id": "msg_1", "delta": "not."}`,
			`{"type": "response.completed", "response": {"status": "completed", "output": []}}`)
		streamSameShape(t, events, "content_block_start 0", "content_block_delta 0", "content_block_delta 0",
			"message_delta", "message_stop")
		sameJSON(t, events[3].data["delta"], `{"stop_reason": "refusal", "stop_sequence": null,
		  "stop_details": {"type": "refusal", "category": null, "explanation": "I cannot."}}`)
	})
	t.Run("incomplete status takes precedence over refusal", func(t *testing.T) {
		events := streamProcess(t, `{"type": "response.incomplete", "response": {"status": "incomplete",
		  "output": [{"type": "message", "content": [{"type": "refusal", "refusal": "Partial refusal"}]}], "usage": null}}`)
		sameJSON(t, events[0].data["delta"], `{"stop_reason": "max_tokens", "stop_sequence": null}`)
	})
}

func TestMessagesBridgeStreamStopReason(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, response, want string }{
		{"function call", `{"status": "completed", "output": [{"type": "function_call", "call_id": "c"}]}`, "tool_use"},
		{"text", `{"status": "completed", "output": [{"type": "message", "content": [{"type": "output_text", "text": "hi"}]}]}`, "end_turn"},
		{"incomplete", `{"status": "incomplete", "output": [{"type": "function_call", "call_id": "c"}]}`, "max_tokens"},
		{"no response", `null`, "end_turn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := streamProcess(t, `{"type": "response.completed", "response": `+tc.response+`}`)
			sameJSON(t, events[0].data["delta"], `{"stop_reason": "`+tc.want+`", "stop_sequence": null}`)
			sameJSON(t, events[0].data["usage"], `{"input_tokens": 0, "output_tokens": 0}`)
		})
	}
}

func TestMessagesBridgeStreamUpstreamFailureEndsWithErrorEvent(t *testing.T) {
	t.Parallel()
	t.Run("response.failed emits an error event and ends the stream", func(t *testing.T) {
		events := streamDrain(t,
			`{"type": "response.created"}`,
			`{"type": "response.failed", "response": {"status": "failed", "output": [], "usage": null,
			  "error": {"code": "rate_limit_exceeded", "message": "Rate limit reached for gpt-5.5, try again in 20s."}}}`,
			`{"type": "response.output_text.delta", "item_id": "m1", "delta": "pulled again after the failure"}`,
			`{"type": "response.completed"}`)
		streamSameShape(t, events, "message_start", "error")
		sameJSON(t, events[1].data, `{"type": "error",
		  "error": {"type": "rate_limit_error", "message": "Rate limit reached for gpt-5.5, try again in 20s."}}`)
	})
	t.Run("a server error is an api_error", func(t *testing.T) {
		events := streamDrain(t,
			`{"type": "response.created"}`,
			`{"type": "response.failed", "response": {"id": "resp_1", "created_at": 1, "status": "failed", "output": [],
			  "model": "m", "object": "response", "parallel_tool_calls": false, "tool_choice": "auto", "tools": [],
			  "error": {"code": "server_error", "message": "The server had an error while processing your request."}}}`)
		streamSameShape(t, events, "message_start", "error")
		sameJSON(t, events[1].data["error"], `{"type": "api_error", "message": "The server had an error while processing your request."}`)
	})
	t.Run("ending without a terminal event is an error, not a silent close", func(t *testing.T) {
		events := streamDrain(t,
			`{"type": "response.created"}`,
			`{"type": "response.output_item.added", "item": {"type": "message", "id": "msg_1"}}`,
			`{"type": "response.output_text.delta", "item_id": "msg_1", "delta": "Hi"}`)
		streamSameShape(t, events, "message_start", "content_block_start 0", "content_block_delta 0", "error")
		sameJSON(t, events[3].data, `{"type": "error", "error": {"type": "api_error", "message": "`+streamIncomplete+`"}}`)
	})
	t.Run("ending before any event is an error, not a silent close", func(t *testing.T) {
		events := streamDrain(t)
		streamSameShape(t, events, "message_start", "error")
		sameJSON(t, events[1].data["error"], `{"type": "api_error", "message": "`+streamIncomplete+`"}`)
	})
}

func TestMessagesBridgeStreamLastEvent(t *testing.T) {
	t.Parallel()
	// test_a_for_loop_gets_the_events_an_async_caller_gets, its cases a Go stream can be fed
	text := []string{
		`{"type": "response.created"}`,
		`{"type": "response.output_item.added", "item": {"type": "message", "id": "msg_1"}}`,
		`{"type": "response.output_text.delta", "item_id": "msg_1", "delta": "Hi"}`,
	}
	for _, tc := range []struct {
		name   string
		events []string
		want   string
	}{
		{"completed", append(append([]string{}, text...),
			`{"type": "response.output_item.done", "item": {"type": "message", "id": "msg_1"}}`,
			`{"type": "response.completed"}`), "message_stop"},
		{"no terminal event", text, "error"},
		{"response failed", []string{
			`{"type": "response.created"}`,
			`{"type": "response.failed", "response": {"status": "failed", "output": [], "error": {"code": "server_error", "message": "boom"}}}`,
		}, "error"},
		{"no events", nil, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := messagesbridge.NewMessagesStream(nil, "m")
			events := streamFeed(t, s, true, tc.events...)
			if events[0].name != "message_start" || events[len(events)-1].name != tc.want {
				t.Errorf("events %v, want message_start first and %s last", streamShape(events), tc.want)
			}
			if again := streamFeed(t, s, true); len(again) != 0 {
				t.Errorf("closing again emitted %v", streamShape(again))
			}
		})
	}
}

// streamParallelCalls is LiteLLM's _PARALLEL_CALLS: item id, call id, name and arguments.
var streamParallelCalls = [][4]string{
	{"fc_a", "call_98145f1b9bdb40fc82c5b2415ed291a5", "read_file", `{"path": "notes/a.md"}`},
	{"fc_b", "call_0c8a1d2e3f4b5a6978695a4b3c2d1e0f", "run_command", `{"cmd": ["ls", "-la"]}`},
}

// streamToolCallShape is LiteLLM's _ToolCallStreamShape and the way the arguments are split into deltas.
type streamToolCallShape struct {
	split                          func(string) []string
	deltasCarryItemID              bool
	sendsArgumentsDone             bool
	outputItemDoneCarriesArguments bool
}

// streamToolCallEvents is _ToolCallProviderStream: the parallel calls streamed in the shape, then completed.
func streamToolCallEvents(t *testing.T, shape streamToolCallShape) []string {
	t.Helper()
	events := []string{`{"type": "response.created", "response": {"id": "resp_1", "status": "in_progress", "output": []}}`}
	for i, call := range streamParallelCalls {
		itemID, callID, name, arguments := call[0], call[1], call[2], call[3]
		item := func(arguments, status string) map[string]any {
			return map[string]any{"type": "function_call", "id": itemID, "call_id": callID, "name": name, "arguments": arguments, "status": status}
		}
		events = append(events, streamMarshal(t, map[string]any{"type": "response.output_item.added", "output_index": i, "item": item("", "in_progress")}))
		for _, piece := range shape.split(arguments) {
			delta := map[string]any{"type": "response.function_call_arguments.delta", "output_index": i, "delta": piece}
			if shape.deltasCarryItemID {
				delta["item_id"] = itemID
			}
			events = append(events, streamMarshal(t, delta))
		}
		if shape.sendsArgumentsDone {
			events = append(events, streamMarshal(t, map[string]any{
				"type": "response.function_call_arguments.done", "output_index": i, "item_id": itemID, "arguments": arguments,
			}))
		}
		doneArguments := ""
		if shape.outputItemDoneCarriesArguments {
			doneArguments = arguments
		}
		events = append(events, streamMarshal(t, map[string]any{"type": "response.output_item.done", "output_index": i, "item": item(doneArguments, "completed")}))
	}
	return append(events, `{"type": "response.completed", "response": {"id": "resp_1", "status": "completed", "output": []}}`)
}

func streamNoDeltas(string) []string      { return nil }
func streamOneEmptyDelta(string) []string { return []string{""} }
func streamHalves(s string) []string      { return []string{s[:len(s)/2], s[len(s)/2:]} }

func TestMessagesBridgeStreamEachParallelToolUseStreamsItsArgumentsOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		shape streamToolCallShape
	}{
		{"done_events_only", streamToolCallShape{streamNoDeltas, true, true, true}},
		{"output_item_done_only", streamToolCallShape{streamNoDeltas, true, false, true}},
		{"arguments_done_only", streamToolCallShape{streamNoDeltas, true, true, false}},
		{"empty_delta_then_arguments_done", streamToolCallShape{streamOneEmptyDelta, true, true, false}},
		{"deltas_then_done_events", streamToolCallShape{streamHalves, true, true, true}},
		{"deltas_then_output_item_done", streamToolCallShape{streamHalves, true, false, true}},
		{"deltas_without_item_id", streamToolCallShape{streamHalves, false, true, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := streamDrain(t, streamToolCallEvents(t, tc.shape)...)
			var got []string
			for _, start := range streamOfType(events, "content_block_start") {
				block := start.data["content_block"].(map[string]any)
				var input strings.Builder
				for _, e := range events {
					if e.data["index"] != start.data["index"] {
						continue
					}
					if e.name == "content_block_stop" {
						break
					}
					if e.name == "content_block_delta" {
						input.WriteString(e.data["delta"].(map[string]any)["partial_json"].(string))
					}
				}
				got = append(got, fmt.Sprintf("%v %v %s", block["id"], block["name"], input.String()))
			}
			var want []string
			for _, call := range streamParallelCalls {
				want = append(want, call[1]+" "+call[2]+" "+call[3])
			}
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("got  %q\nwant %q", got, want)
			}
			if events[len(events)-1].name != "message_stop" {
				t.Errorf("the stream ends with %s", events[len(events)-1].name)
			}
		})
	}
}

// streamDeltasThenWholeItem is _ProviderStreamThatSendsDeltasWithoutAnItemIdThenAWholeReasoningItem.
func streamDeltasThenWholeItem(t *testing.T, deltaType, streamed string, parts ...string) []string {
	t.Helper()
	summary := make([]any, 0, len(parts))
	for _, p := range parts {
		summary = append(summary, map[string]any{"type": "summary_text", "text": p})
	}
	return []string{
		`{"type": "response.created", "sequence_number": 0, "response": {"id": "resp_tools", "status": "in_progress", "output": []}}`,
		streamMarshal(t, map[string]any{"type": deltaType, "sequence_number": 1, "delta": streamed}),
		streamMarshal(t, map[string]any{"type": "response.output_item.done", "sequence_number": 2, "output_index": 0,
			"item": map[string]any{"type": "reasoning", "id": "rs_whole", "summary": summary, "encrypted_content": nil}}),
	}
}

// streamBlocks is the content_block_start and content_block_stop events.
func streamBlocks(events []streamEvent) []string {
	var out []string
	for _, s := range streamShape(events) {
		if strings.HasPrefix(s, "content_block_start") || strings.HasPrefix(s, "content_block_stop") {
			out = append(out, s)
		}
	}
	return out
}

func TestMessagesBridgeStreamThinkingWithoutItemIDIsSentOnceWhenItsWholeItemFollows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, streamed string
		parts          []string
		want           string
	}{
		{"whole_item_repeats_the_deltas", "Weighing which fox story fits best.",
			[]string{"Weighing which fox story fits best."}, "Weighing which fox story fits best."},
		{"whole_item_repeats_the_deltas_as_two_summary_parts", "Weighing which fox story fits best.Picking the river one.",
			[]string{"Weighing which fox story fits best.", "Picking the river one."},
			"Weighing which fox story fits best.Picking the river one."},
		{"whole_item_carries_more_than_the_deltas", "Weighing which",
			[]string{"Weighing which fox story fits best."}, "Weighing which fox story fits best."},
		{"whole_item_carries_more_in_its_second_summary_part", "Weighing which fox story fits best.Picking",
			[]string{"Weighing which fox story fits best.", "Picking the river one."},
			"Weighing which fox story fits best.Picking the river one."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := streamProcess(t, streamDeltasThenWholeItem(t, "response.reasoning_summary_text.delta", tc.streamed, tc.parts...)...)
			if got := streamBlocks(events); strings.Join(got, ", ") != "content_block_start 0, content_block_stop 0" {
				t.Errorf("blocks %q", got)
			}
			if got := streamJoin(streamDeltas(events, "thinking_delta", "thinking")); got != tc.want {
				t.Errorf("thinking %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMessagesBridgeStreamWholeReasoningItemNotContinuingTheDeltasIsSentWhole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, deltaType, streamed, whole string }{
		{"summary_of_raw_reasoning_the_client_already_has", "response.reasoning_text.delta",
			"Foxes like rivers, so the river story fits.", "Weighing which fox story fits best."},
		{"summary_reworded_since_it_was_streamed", "response.reasoning_summary_text.delta",
			"Weighing which fox story fits best.", "Picked the river story after all."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := streamProcess(t, streamDeltasThenWholeItem(t, tc.deltaType, tc.streamed, tc.whole)...)
			if got := streamBlocks(events); strings.Join(got, ", ") !=
				"content_block_start 0, content_block_stop 0, content_block_start 1, content_block_stop 1" {
				t.Errorf("blocks %q", got)
			}
			sameJSON(t, streamDeltas(events, "thinking_delta", "thinking"), streamMarshal(t, []string{tc.streamed, tc.whole}))
		})
	}
}

func TestMessagesBridgeStreamWholeReasoningItemIsRelayedAsThinking(t *testing.T) {
	t.Parallel()
	// test_a_whole_reasoning_item_from_the_mcp_tool_loop_is_relayed_as_thinking_and_billed_on_disconnect
	events := streamProcess(t,
		`{"type": "response.created", "sequence_number": 0, "response": {"id": "resp_tools", "status": "in_progress", "output": []}}`,
		`{"type": "response.output_item.done", "sequence_number": 1, "output_index": 0, "item": {"type": "reasoning",
		  "id": "rs_whole", "summary": [{"type": "summary_text", "text": "Weighing which fox story fits best."}], "encrypted_content": null}}`)
	sameJSON(t, events[1].data["delta"], `{"type": "thinking_delta", "thinking": "Weighing which fox story fits best."}`)
	streamSameShape(t, events, "content_block_start 0", "content_block_delta 0", "content_block_delta 0", "content_block_stop 0")
}

func TestMessagesBridgeStreamMcpCallStreamsAsItsToolUseAndResultBlocks(t *testing.T) {
	t.Parallel()
	call := `{"type": "mcp_call", "id": "mcp_0abc", "server_label": "docs", "name": "read_wiki_structure",
	  "arguments": "{\"repoName\": \"BerriAI/litellm\"}", "output": "1 Overview", "error": null}`
	added := `{"type": "mcp_call", "id": "mcp_0abc", "server_label": "docs", "name": "read_wiki_structure",
	  "arguments": "", "output": null, "error": null}`
	events := streamProcess(t,
		`{"type": "response.output_item.added", "item": `+added+`}`,
		`{"type": "response.mcp_call_arguments.delta", "item_id": "mcp_0abc", "delta": "{\"repoName\""}`,
		`{"type": "response.output_item.done", "item": `+call+`}`,
		`{"type": "response.output_item.added", "item": {"type": "message", "id": "msg_1"}}`,
		`{"type": "response.output_text.delta", "item_id": "msg_1", "delta": "Overview"}`,
		`{"type": "response.output_item.done", "item": {"type": "message", "id": "msg_1"}}`)
	sameJSON(t, streamData(events), `[
	  {"type": "content_block_start", "index": 0, "content_block": {"type": "mcp_tool_use", "id": "mcp_0abc",
	    "name": "read_wiki_structure", "server_name": "docs", "input": {}}},
	  {"type": "content_block_delta", "index": 0, "delta": {"type": "input_json_delta", "partial_json": "{\"repoName\": \"BerriAI/litellm\"}"}},
	  {"type": "content_block_stop", "index": 0},
	  {"type": "content_block_start", "index": 1, "content_block": {"type": "mcp_tool_result", "tool_use_id": "mcp_0abc",
	    "is_error": false, "content": [{"type": "text", "text": "1 Overview"}]}},
	  {"type": "content_block_stop", "index": 1},
	  {"type": "content_block_start", "index": 2, "content_block": {"type": "text", "text": ""}},
	  {"type": "content_block_delta", "index": 2, "delta": {"type": "text_delta", "text": "Overview"}},
	  {"type": "content_block_stop", "index": 2}]`)
}

func TestMessagesBridgeStreamSearchCallIsNotAToolUseWithoutAClientSearchTool(t *testing.T) {
	t.Parallel()
	// TestClientToolSearchStream.test_search_call_is_not_a_tool_use_without_a_client_search_tool
	done := `{"type": "tool_search_call", "id": "tsc_1", "call_id": "call_search", "execution": "client",
	  "arguments": {"query": "weather forecast"}, "status": "completed"}`
	events := streamDrain(t,
		`{"type": "response.created"}`,
		`{"type": "response.output_item.added", "item": {"type": "tool_search_call", "id": "tsc_1", "call_id": "call_search",
		  "execution": "client", "arguments": {}, "status": "in_progress"}}`,
		`{"type": "response.output_item.done", "item": `+done+`}`,
		`{"type": "response.completed", "response": {"output": [`+done+`], "status": "completed"}}`)
	streamSameShape(t, events, "message_start", "message_delta", "message_stop")
	sameJSON(t, events[1].data["delta"], `{"stop_reason": "end_turn", "stop_sequence": null}`)
}

func TestMessagesBridgeStreamHandlerSSEBody(t *testing.T) {
	t.Parallel()
	// test_responses_adapters_handler.py's RESPONSES_SSE_BODY, as the handler streams it
	s := messagesbridge.NewMessagesStream(request(t, `{"stream": true}`), "gpt-5.6-luna")
	var events []streamEvent
	emit := func(name string, data []byte) {
		events = append(events, streamEvent{name: name, data: object(t, string(data))})
	}
	for _, e := range []struct{ name, data string }{
		{"response.created", `{"type":"response.created","sequence_number":0,"response":{"id":"resp_lit6825",` +
			`"object":"response","created_at":1,"status":"in_progress","model":"gpt-5.6-luna","output":[],` +
			`"parallel_tool_calls":true,"tool_choice":"auto","tools":[]}}`},
		{"response.completed", `{"type":"response.completed","sequence_number":1,"response":{"id":"resp_lit6825",` +
			`"object":"response","created_at":1,"status":"completed","model":"gpt-5.6-luna","output":[],` +
			`"parallel_tool_calls":true,"tool_choice":"auto","tools":[],` +
			`"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7}}}`},
		{"", "[DONE]"},
		{"", ""},
	} {
		if err := s.Event(e.name, []byte(e.data), emit); err != nil {
			t.Fatalf("Event %s: %v", e.data, err)
		}
	}
	if err := s.Close(emit); err != nil {
		t.Fatalf("Close: %v", err)
	}
	streamSameShape(t, events, "message_start", "message_delta", "message_stop")
	message := events[0].data["message"].(map[string]any)
	if id, _ := message["id"].(string); !strings.HasPrefix(id, "msg_") || message["model"] != "gpt-5.6-luna" {
		t.Errorf("message_start %v", message)
	}
	sameJSON(t, streamData(events[1:]), `[
	  {"type": "message_delta", "delta": {"stop_reason": "end_turn", "stop_sequence": null}, "usage": {"input_tokens": 3, "output_tokens": 4}},
	  {"type": "message_stop"}]`)
}

func TestMessagesBridgeStreamSkipsDataThatIsNotJSON(t *testing.T) {
	t.Parallel()
	for _, data := range []string{`{"type": "response.output_text.delta", `, `{"type": "response.output_text.delta", "delta": "x"} {}`} {
		s := messagesbridge.NewMessagesStream(nil, "m")
		var got []string
		if err := s.Event("response.output_text.delta", []byte(data), func(name string, _ []byte) { got = append(got, name) }); err != nil {
			t.Errorf("%s: %v", data, err)
		}
		if len(got) != 1 || got[0] != "message_start" {
			t.Errorf("%s: events %v", data, got)
		}
	}
}

func TestMessagesBridgeStreamIgnoresDataThatIsNotAnObject(t *testing.T) {
	t.Parallel()
	// LiteLLM's iterator sends message_start before it reads the upstream, whatever comes.
	var names []string
	s := messagesbridge.NewMessagesStream(nil, "m")
	for _, data := range []string{`[1, 2]`, `"text"`, `42`, `{"sequence_number": 3}`, `{"type": "response.in_progress"}`} {
		if err := s.Event("", []byte(data), func(name string, _ []byte) { names = append(names, name) }); err != nil {
			t.Errorf("Event %s: %v", data, err)
		}
	}
	if strings.Join(names, ", ") != "message_start" {
		t.Errorf("emitted %q, want only message_start", names)
	}
}

func TestMessagesBridgeStreamErrorEvent(t *testing.T) {
	t.Parallel()
	// The Responses API's error event, which LiteLLM's Responses stream raises on (_error_event_error_object):
	// its nested error, or its own message, code and param.
	for _, tc := range []struct{ name, event, want string }{
		{"nested error", `{"type": "error", "error": {"type": "invalid_request_error", "code": "context_length_exceeded",
		  "message": "Your input exceeds the context window of this model."}}`,
			`{"type": "invalid_request_error", "message": "Your input exceeds the context window of this model."}`},
		{"top-level fields", `{"type": "error", "sequence_number": 4, "code": "insufficient_quota", "message": "You exceeded your current quota.", "param": null}`,
			`{"type": "rate_limit_error", "message": "You exceeded your current quota."}`},
		{"an error object without a type", `{"error": {"code": "invalid_api_key", "message": "Incorrect API key provided."}}`,
			`{"type": "authentication_error", "message": "Incorrect API key provided."}`},
		{"no message", `{"type": "error"}`, `{"type": "api_error", "message": "Response API in-stream error"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := streamDrain(t, `{"type": "response.created"}`, tc.event,
				`{"type": "response.output_text.delta", "delta": "after the error"}`)
			streamSameShape(t, events, "message_start", "error")
			sameJSON(t, events[1].data["error"], tc.want)
		})
	}
}

func TestMessagesBridgeStreamFailureStatus(t *testing.T) {
	t.Parallel()
	// _status_code_for_error_fields: the code, then the type, mapped to an HTTP status and that to Anthropic's type.
	for _, tc := range []struct{ code, errType, want string }{
		{`"rate_limit_exceeded"`, `null`, "rate_limit_error"},
		{`"rate_limit_whatever"`, `null`, "rate_limit_error"},
		{`null`, `"insufficient_quota"`, "rate_limit_error"},
		{`"invalid_prompt"`, `null`, "invalid_request_error"},
		{`"invalid_api_key"`, `null`, "authentication_error"},
		{`"403"`, `null`, "permission_error"},
		{`404`, `null`, "not_found_error"},
		{`"413"`, `null`, "request_too_large"},
		{`"529"`, `null`, "overloaded_error"},
		{`"503"`, `null`, "api_error"},
		{`"200"`, `null`, "api_error"},
		{`true`, `"invalid_request_error"`, "invalid_request_error"},
		{`"unknown"`, `"model_not_found"`, "invalid_request_error"},
		{`"vector_store_timeout"`, `null`, "api_error"},
	} {
		t.Run(tc.code+" "+tc.errType, func(t *testing.T) {
			events := streamProcess(t, `{"type": "response.failed", "response": {"status": "failed",
			  "error": {"code": `+tc.code+`, "type": `+tc.errType+`, "message": "failed"}}}`)
			sameJSON(t, events[0].data, `{"type": "error", "error": {"type": "`+tc.want+`", "message": "failed"}}`)
		})
	}
}

func TestMessagesBridgeStreamFailureMessage(t *testing.T) {
	t.Parallel()
	// tests/unit/anthropic_interface/exceptions/test_exception_mapping_utils.py: transform_to_anthropic_error
	threadNotFound := `{"type": "error", "error": {"type": "not_found_error", "message": "No thread state was found for the requested ` +
		"`previous_message_id`" + `.", "details": {"error_code": "thread_not_found"}}, "request_id": "req_upstream"}`
	wrapped := "litellm.NotFoundError: AnthropicException - " + threadNotFound + "\n\nLiteLLM: model group 'haiku' failed with the error above. No fallback was attempted."
	deep := "BadRequestError - " + strings.Repeat(`{"error":`, 20000) + "1" + strings.Repeat("}", 20000)
	for _, tc := range []struct {
		name, code, message string
		want                any
	}{
		{"passthrough anthropic error", "429", `{"type": "error", "error": {"type": "rate_limit_error", "message": "Rate limited"}, "request_id": "req_existing"}`,
			`{"type": "error", "error": {"type": "rate_limit_error", "message": "Rate limited"}, "request_id": "req_existing"}`},
		{"bedrock error", "403", `{"detail": {"message": "Access denied"}}`,
			`{"type": "error", "error": {"type": "permission_error", "message": "Access denied"}}`},
		{"aws error", "404", `{"Message": "Resource not found"}`,
			`{"type": "error", "error": {"type": "not_found_error", "message": "Resource not found"}}`},
		{"plain string", "400", "Invalid request parameters",
			`{"type": "error", "error": {"type": "invalid_request_error", "message": "Invalid request parameters"}}`},
		{"generic message json", "500", `{"message": "Something went wrong"}`,
			`{"type": "error", "error": {"type": "api_error", "message": "Something went wrong"}}`},
		{"non-dict json", "400", `["error1", "error2"]`,
			`{"type": "error", "error": {"type": "invalid_request_error", "message": "[\"error1\", \"error2\"]"}}`},
		{"empty dict", "400", `{}`, `{"type": "error", "error": {"type": "invalid_request_error", "message": "{}"}}`},
		{"wrapped upstream error keeps its details", "404", wrapped, map[string]any{"type": "error", "error": map[string]any{
			"type": "not_found_error", "message": wrapped, "details": map[string]any{"error_code": "thread_not_found"}}}},
		{"no json", "400", "plain text with a { brace and no json",
			`{"type": "error", "error": {"type": "invalid_request_error", "message": "plain text with a { brace and no json"}}`},
		{"openai shape", "400", `litellm.BadRequestError: OpenAIException - {"error": {"message": "bad", "type": "invalid_request_error"}}`,
			map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error",
				"message": `litellm.BadRequestError: OpenAIException - {"error": {"message": "bad", "type": "invalid_request_error"}}`}}},
		{"anthropic without details", "400", `AnthropicException - {"type": "error", "error": {"type": "api_error", "message": "no details here"}}`,
			map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error",
				"message": `AnthropicException - {"type": "error", "error": {"type": "api_error", "message": "no details here"}}`}}},
		{"deeply nested", "400", deep, map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": deep}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := streamProcess(t, streamMarshal(t, map[string]any{"type": "response.failed",
				"response": map[string]any{"status": "failed", "error": map[string]any{"code": tc.code, "message": tc.message}}}))
			want, ok := tc.want.(string)
			if !ok {
				want = streamMarshal(t, tc.want)
			}
			sameJSON(t, events[0].data, want)
		})
	}
}
