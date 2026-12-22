package cachereplay

import (
	"bytes"
	"encoding/json"
	"slices"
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
// function or custom tool call's namespace, a web search's queries and sources). LiteLLM's own
// models, which it reads some outputs as (see ownModels), have a phase and none of the others but a
// web search's. changed reports whether it added any.
func ServedResponse(body map[string]any) (changed bool) {
	output, _ := body["output"].([]any)
	items := make([]map[string]any, 0, len(output))
	for _, it := range output {
		if item, ok := it.(map[string]any); ok {
			items = append(items, item)
		}
	}
	own := ownModels(items)
	if own && !slices.ContainsFunc(items, func(item map[string]any) bool { return item["type"] != "reasoning" }) ||
		own && slices.ContainsFunc(items, func(item map[string]any) bool { return item["type"] == "message" && !isMessage(item) }) {
		// what neither takes stays the dicts it is
		return false
	}
	for _, item := range items {
		switch item["type"] {
		case "message":
			if !isMessage(item) {
				continue
			}
			changed = addNull(item, "phase") || changed
			if own {
				continue
			}
			content, _ := item["content"].([]any)
			for _, p := range content {
				if part, ok := p.(map[string]any); ok && part["type"] == "output_text" {
					changed = addNull(part, "logprobs") || changed
				}
			}
		case "reasoning":
			if own {
				changed = addNull(item, "phase") || changed
			}
		case "function_call":
			field := "namespace"
			if own && item["status"] != nil && item["namespace"] == nil {
				field = "phase"
			}
			changed = addNull(item, field) || changed
		case "custom_tool_call":
			if !own {
				changed = addNull(item, "namespace") || changed
			}
		case "web_search_call":
			if action, ok := item["action"].(map[string]any); ok && action["type"] == "search" {
				changed = addNull(action, "queries") || changed
				changed = addNull(action, "sources") || changed
			}
		}
	}
	return changed
}

// ownModels is whether LiteLLM reads an output as its own models rather than as the OpenAI SDK's: when
// an item is one the SDK's do not take as it is, the reasoning LiteLLM's bridge makes of a chat
// completion (it has no summary) or its custom tool call (no namespace), and none is a reasoning with a
// summary, which LiteLLM's own do not take.
func ownModels(items []map[string]any) bool {
	own := false
	for _, item := range items {
		switch item["type"] {
		case "reasoning":
			if _, ok := item["summary"]; ok {
				return false
			}
			own = true
		case "custom_tool_call":
			own = own || item["namespace"] == nil
		}
	}
	return own
}

// isMessage is whether an item is a message as the models take it.
func isMessage(item map[string]any) bool {
	_, id := item["id"].(string)
	status := item["status"]
	if !id || item["role"] != "assistant" || status != "completed" && status != "incomplete" && status != "in_progress" {
		return false
	}
	content, ok := item["content"].([]any)
	return ok && !slices.ContainsFunc(content, func(p any) bool {
		part, _ := p.(map[string]any)
		_, annotated := part["annotations"].([]any)
		return part["type"] == "output_text" && !annotated
	})
}

// addNull sets the key to null when the object does not have it, and reports whether it did.
func addNull(o map[string]any, key string) bool {
	if _, ok := o[key]; ok {
		return false
	}
	o[key] = nil
	return true
}
