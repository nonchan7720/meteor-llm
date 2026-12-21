package cachereplay

import (
	"bytes"
	"encoding/json"
	"strings"
)

// IsChatCompletion reports whether a cache entry holds a chat response
// (_is_chat_completion_cached_dict): LiteLLM replays such an entry of a Responses API call, which it
// stored for a stream its Responses bridge served from Chat Completions, as Chat Completions chunks
// through the bridge, not as a Responses API response.
func IsChatCompletion(stored []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(stored))
	dec.UseNumber()
	var resp map[string]any
	if dec.Decode(&resp) != nil || resp == nil {
		return false
	}
	obj, isText := resp["object"].(string)
	if obj == "response" {
		return false
	}
	if id, ok := resp["id"].(string); ok && strings.HasPrefix(id, "chatcmpl") {
		return true
	}
	if isText {
		return strings.HasPrefix(obj, "chat.completion")
	}
	_, ok := resp["choices"]
	return ok
}

// ServedResponse fills in a stored Responses API response as LiteLLM serves it on a hit of a call
// that does not stream: it validates the entry as a ResponsesAPIResponse, whose output models dump
// the fields the stored items leave out as null (a message's phase, an output_text's logprobs, a
// function or custom tool call's namespace, a web search's queries and sources). changed reports
// whether it added any.
func ServedResponse(body map[string]any) (changed bool) {
	output, _ := body["output"].([]any)
	for _, it := range output {
		item, ok := it.(map[string]any)
		if !ok {
			continue
		}
		switch item["type"] {
		case "message":
			changed = addNull(item, "phase") || changed
			content, _ := item["content"].([]any)
			for _, p := range content {
				if part, ok := p.(map[string]any); ok && part["type"] == "output_text" {
					changed = addNull(part, "logprobs") || changed
				}
			}
		case "function_call", "custom_tool_call":
			changed = addNull(item, "namespace") || changed
		case "web_search_call":
			if action, ok := item["action"].(map[string]any); ok && action["type"] == "search" {
				changed = addNull(action, "queries") || changed
				changed = addNull(action, "sources") || changed
			}
		}
	}
	return changed
}

// addNull sets the key to null when the object does not have it, and reports whether it did.
func addNull(o map[string]any, key string) bool {
	if _, ok := o[key]; ok {
		return false
	}
	o[key] = nil
	return true
}
