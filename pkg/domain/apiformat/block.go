package apiformat

import (
	"encoding/json"
	"maps"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// BlockResponse is the response a client receives when a guardrail answers a request with a message
// instead of an error (LiteLLM's build_block_response / build_blocked_response): an assistant reply of
// the message, with the usage of the upstream call it replaced.
func BlockResponse(callType hook.CallType, e *hook.ModifyResponseError) map[string]any {
	in, out, total := blockedUsage(e.OriginalResponse)
	switch callType {
	case hook.CallTypeResponses:
		return map[string]any{
			"id":         "resp_" + ids.UUID(),
			"object":     "response",
			"created_at": time.Now().Unix(),
			"model":      e.Model,
			"status":     "completed",
			"output": []any{map[string]any{
				"type":    "message",
				"id":      "msg_" + ids.UUID(),
				"status":  "completed",
				"role":    "assistant",
				"content": []any{map[string]any{"type": "output_text", "text": e.Message, "annotations": []any{}}},
			}},
			"usage": map[string]any{"input_tokens": in, "output_tokens": out, "total_tokens": total},
		}
	default:
		return map[string]any{
			"id":            "msg_" + ids.UUID(),
			"type":          "message",
			"role":          "assistant",
			"model":         e.Model,
			"content":       []any{map[string]any{"type": "text", "text": e.Message}},
			"stop_reason":   "end_turn",
			"stop_sequence": nil,
			"usage":         map[string]any{"input_tokens": in, "output_tokens": out},
		}
	}
}

// blockedUsage is the usage of the response a block replaced (zero for a block before the call).
func blockedUsage(resp map[string]any) (in, out, total int) {
	usage, _ := asMap(resp["usage"])
	num := func(keys ...string) int {
		for _, k := range keys {
			switch v := usage[k].(type) {
			case float64:
				return int(v)
			case int:
				return v
			case json.Number:
				if i, err := v.Int64(); err == nil {
					return int(i)
				}
			}
		}
		return 0
	}
	in = num("input_tokens", "prompt_tokens")
	out = num("output_tokens", "completion_tokens")
	total = num("total_tokens")
	if total == 0 {
		total = in + out
	}
	return in, out, total
}

// BlockStream is resp (from BlockResponse) as a stream of events, for a client that asked for a stream.
func BlockStream(callType hook.CallType, resp map[string]any) []byte {
	var events []map[string]any
	if callType == hook.CallTypeResponses {
		events = responsesBlockEvents(resp)
	} else {
		events = anthropicBlockEvents(resp)
	}
	var b []byte
	for _, ev := range events {
		data, _ := json.Marshal(ev)
		b = append(b, sse.Encode(ev["type"].(string), data)...)
	}
	return b
}

func responsesBlockEvents(resp map[string]any) []map[string]any {
	item, _ := asMap(asList(resp["output"])[0])
	part, _ := asMap(asList(item["content"])[0])
	text, _ := part["text"].(string)
	itemID := item["id"]

	started := maps.Clone(resp)
	started["status"] = "in_progress"
	started["output"] = []any{}
	delete(started, "usage")
	openItem := map[string]any{"type": "message", "id": itemID, "status": "in_progress", "role": "assistant", "content": []any{}}
	emptyPart := map[string]any{"type": "output_text", "text": "", "annotations": []any{}}

	seq := 0
	ev := func(m map[string]any) map[string]any {
		m["sequence_number"] = seq
		seq++
		return m
	}
	return []map[string]any{
		ev(map[string]any{"type": "response.created", "response": started}),
		ev(map[string]any{"type": "response.in_progress", "response": started}),
		ev(map[string]any{"type": "response.output_item.added", "output_index": 0, "item": openItem}),
		ev(map[string]any{"type": "response.content_part.added", "item_id": itemID, "output_index": 0, "content_index": 0, "part": emptyPart}),
		ev(map[string]any{"type": "response.output_text.delta", "item_id": itemID, "output_index": 0, "content_index": 0, "delta": text}),
		ev(map[string]any{"type": "response.output_text.done", "item_id": itemID, "output_index": 0, "content_index": 0, "text": text}),
		ev(map[string]any{"type": "response.content_part.done", "item_id": itemID, "output_index": 0, "content_index": 0, "part": part}),
		ev(map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item}),
		ev(map[string]any{"type": "response.completed", "response": resp}),
	}
}

func anthropicBlockEvents(resp map[string]any) []map[string]any {
	usage, _ := asMap(resp["usage"])
	start := maps.Clone(resp)
	start["content"] = []any{}
	start["stop_reason"] = nil
	start["usage"] = map[string]any{"input_tokens": usage["input_tokens"], "output_tokens": 0}
	block, _ := asMap(asList(resp["content"])[0])
	return []map[string]any{
		{"type": "message_start", "message": start},
		{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}},
		{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": block["text"]}},
		{"type": "content_block_stop", "index": 0},
		{"type": "message_delta", "delta": map[string]any{"stop_reason": resp["stop_reason"], "stop_sequence": resp["stop_sequence"]}, "usage": map[string]any{"output_tokens": usage["output_tokens"]}},
		{"type": "message_stop"},
	}
}
