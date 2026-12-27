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
			"usage": responsesUsage(e.OriginalResponse, map[string]any{"input_tokens": in, "output_tokens": out, "total_tokens": total}),
		}
	case hook.CallTypeCompletion:
		return map[string]any{
			"id":      "chatcmpl-" + ids.UUID(),
			"object":  "chat.completion",
			"created": time.Now().Unix(),
			"model":   e.Model,
			"choices": []any{map[string]any{
				"index": 0, "finish_reason": "content_filter",
				"message": map[string]any{"role": "assistant", "content": e.Message},
			}},
			"usage": chatUsage(e.OriginalResponse, map[string]any{"prompt_tokens": in, "completion_tokens": out, "total_tokens": total}),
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

// responsesUsage is usage with the details of the usage of the response it is of.
func responsesUsage(original, usage map[string]any) map[string]any {
	from, _ := asMap(original["usage"])
	for _, k := range []string{"input_tokens_details", "output_tokens_details"} {
		if d, ok := asMap(from[k]); ok {
			usage[k] = d
		}
	}
	return usage
}

// chatUsage is responsesUsage of a chat completion.
func chatUsage(original, usage map[string]any) map[string]any {
	from, _ := asMap(original["usage"])
	for _, k := range []string{"prompt_tokens_details", "completion_tokens_details"} {
		if d, ok := asMap(from[k]); ok {
			usage[k] = d
		}
	}
	return usage
}

// BlockAnswer is resp (from BlockResponse) as the body of an answer that is not streamed: with every
// field LiteLLM's response object has, null when it is not set.
func BlockAnswer(callType hook.CallType, resp map[string]any) map[string]any {
	out := maps.Clone(resp)
	usage, _ := asMap(resp["usage"])
	switch callType {
	case hook.CallTypeResponses:
		for _, k := range []string{"error", "incomplete_details", "instructions", "metadata", "parallel_tool_calls", "temperature",
			"tool_choice", "tools", "top_p", "max_output_tokens", "previous_response_id", "reasoning", "text", "truncation", "user", "store"} {
			out[k] = nil
		}
		item, _ := asMap(asList(resp["output"])[0])
		item = maps.Clone(item)
		item["phase"] = nil
		out["output"] = []any{item}
		usage = maps.Clone(usage)
		usage["cost"] = nil
		usage["input_tokens_details"] = withNulls(usage["input_tokens_details"],
			"audio_tokens", "cached_tokens", "cached_tokens_details", "image_tokens", "text_tokens", "video_tokens")
		usage["output_tokens_details"] = withNulls(usage["output_tokens_details"], "audio_tokens", "reasoning_tokens", "text_tokens")
		out["usage"] = usage
	case hook.CallTypeCompletion:
		choice, _ := asMap(asList(resp["choices"])[0])
		msg, _ := asMap(choice["message"])
		choice = maps.Clone(choice)
		choice["message"] = withNulls(msg, "tool_calls", "function_call", "provider_specific_fields")
		out["choices"] = []any{choice}
		out["system_fingerprint"] = nil
		out["usage"] = ChatUsage(usage)
	default:
		delete(out, "stop_sequence")
	}
	return out
}

// withNulls is the object v with the fields keys it has not set to null, nil when v is no object.
func withNulls(v any, keys ...string) any {
	m, ok := asMap(v)
	if !ok {
		return nil
	}
	m = maps.Clone(m)
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			m[k] = nil
		}
	}
	return m
}

// blockedUsage is the usage of the response a block replaced (zero for a block before the call).
func blockedUsage(resp map[string]any) (in, out, total int) {
	usage, _ := asMap(resp["usage"])
	num := func(keys ...string) int {
		for _, k := range keys {
			if n := tokens(usage[k]); n != 0 {
				return n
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

// tokens is the count v of a usage, 0 when it is none.
func tokens(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

// BlockStream is resp (from BlockResponse) as a stream of events, for a client that asked for a stream.
// replaces is whether it replaces the provider's stream, not a call that got none.
func BlockStream(callType hook.CallType, resp map[string]any, replaces bool) []byte {
	var events []map[string]any
	switch callType {
	case hook.CallTypeResponses:
		events = responsesBlockEvents(resp)
	case hook.CallTypeCompletion:
		return chatBlockStream(resp, replaces)
	default:
		events = anthropicBlockEvents(resp)
	}
	var b []byte
	for _, ev := range events {
		data, _ := json.Marshal(ev)
		b = append(b, sse.Encode(ev["type"].(string), data)...)
	}
	return b
}

// chatBlockStream is a chat completion as a Chat Completions stream: a chunk with the message, its
// finish reason and usage, then [DONE]. Where it replaces no stream, the finish reason has a chunk of
// its own, and there is no usage.
func chatBlockStream(resp map[string]any, replaces bool) []byte {
	events := chatAsChunk(resp)
	if !replaces {
		choice, _ := asMap(asList(resp["choices"])[0])
		part := func(choice map[string]any) sse.Event {
			chunk := maps.Clone(resp)
			chunk["choices"] = []any{choice}
			delete(chunk, "usage")
			return chatAsChunk(chunk)[0]
		}
		events = []sse.Event{
			part(map[string]any{"index": 0, "message": choice["message"]}),
			part(map[string]any{"index": 0, "finish_reason": choice["finish_reason"]}),
			events[1],
		}
	}
	var b []byte
	for _, ev := range events {
		b = append(b, ev.Raw...)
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
		{"type": "message_delta", "delta": map[string]any{"stop_reason": resp["stop_reason"], "stop_sequence": resp["stop_sequence"]}, "usage": usage},
		{"type": "message_stop", "usage": usage},
	}
}
