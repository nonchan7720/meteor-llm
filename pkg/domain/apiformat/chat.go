package apiformat

import (
	"encoding/json"
	"maps"
	"sort"
)

// The OpenAI Chat Completions API (POST /v1/chat/completions).

// chatRequestSlots: `system` (see passedSystemSlots), then each message's string content and the texts of its content parts (a refusal's
// refusal), as LiteLLM's OpenAIChatCompletionsHandler reads them; the images of its image_url parts.
func chatRequestSlots(body map[string]any) ([]Slot, []string) {
	slots := passedSystemSlots(body)
	var images []string
	for _, m := range asList(body["messages"]) {
		msg, ok := asMap(m)
		if !ok {
			continue
		}
		if s, ok := fieldSlot(msg, "content"); ok {
			if s.Text != "" {
				slots = append(slots, s)
			}
			continue
		}
		for _, p := range asList(msg["content"]) {
			part, ok := asMap(p)
			if !ok {
				continue
			}
			switch part["type"] {
			case "text":
				if s, ok := fieldSlot(part, "text"); ok {
					slots = append(slots, s)
				}
			case "refusal":
				if s, ok := fieldSlot(part, "refusal"); ok {
					slots = append(slots, s)
				}
			case "image_url":
				if url := chatImageURL(part); url != "" {
					images = append(images, url)
				}
			}
		}
	}
	return slots, images
}

// chatImageURL is the URL of an image_url part: a string, or an object's url.
func chatImageURL(part map[string]any) string {
	switch v := part["image_url"].(type) {
	case string:
		return v
	case map[string]any:
		url, _ := v["url"].(string)
		return url
	}
	return ""
}

// chatAttachments names the content parts of the messages that are neither text nor an image given
// by URL: files, audio and video.
func chatAttachments(body map[string]any) []string {
	var out []string
	for _, m := range asList(body["messages"]) {
		msg, ok := asMap(m)
		if !ok {
			continue
		}
		for _, p := range asList(msg["content"]) {
			part, ok := asMap(p)
			if !ok {
				continue
			}
			t, _ := part["type"].(string)
			switch {
			case unreadableParts[t]:
				out = append(out, t)
			case t == "image_url" && chatImageURL(part) == "":
				out = append(out, t)
			}
		}
	}
	return out
}

// chatResponseSlots: the non-empty string content of each choice's message.
func chatResponseSlots(resp map[string]any) []Slot {
	var slots []Slot
	for _, c := range asList(resp["choices"]) {
		choice, ok := asMap(c)
		if !ok {
			continue
		}
		msg, ok := asMap(choice["message"])
		if !ok {
			continue
		}
		if s, ok := fieldSlot(msg, "content"); ok && s.Text != "" {
			slots = append(slots, s)
		}
	}
	return slots
}

// ChatUsage is the usage of a Chat Completions response as LiteLLM's Usage dumps it: its total, and
// every field of its details (null when the provider left it out; the details themselves null when
// it gave none). The tokens written to the cache go by both their names (PromptTokensDetailsWrapper).
func ChatUsage(usage map[string]any) map[string]any {
	out := maps.Clone(usage)
	if _, ok := out["total_tokens"]; !ok {
		out["total_tokens"] = floatOf(usage["prompt_tokens"]) + floatOf(usage["completion_tokens"])
	}
	details := func(key string, fields ...string) {
		d, ok := asMap(usage[key])
		if !ok {
			out[key] = nil
			return
		}
		filled := maps.Clone(d)
		for _, f := range fields {
			if _, ok := filled[f]; !ok {
				filled[f] = nil
			}
		}
		out[key] = filled
	}
	details("prompt_tokens_details", "audio_tokens", "cached_tokens", "image_tokens", "initial_prompt_tokens",
		"text_tokens", "video_tokens")
	details("completion_tokens_details", "accepted_prediction_tokens", "audio_tokens", "image_tokens",
		"reasoning_tokens", "rejected_prediction_tokens", "text_tokens", "video_tokens")
	if d, ok := asMap(out["prompt_tokens_details"]); ok {
		write := d["cache_write_tokens"]
		if write == nil {
			write = d["cache_creation_tokens"]
		}
		if write != nil {
			d["cache_write_tokens"], d["cache_creation_tokens"] = write, write
		}
	}
	return out
}

// floatOf is a decoded JSON number, 0 for any other value.
func floatOf(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case json.Number:
		f, _ := n.Float64()
		return f
	}
	return 0
}

// chatChoice is a choice being assembled from the deltas of a Chat Completions stream.
type chatChoice struct {
	message map[string]any
	finish  any
	// calls are the tool calls of the message by their index
	calls map[int]map[string]any
}

// addChat adds a chunk of a Chat Completions stream: the deltas of its choices are appended to the
// message of the choice with their index, as LiteLLM's stream_chunk_builder joins them; the last
// chunk's usage, id, model and created are the response's.
func (a *StreamAssembler) addChat(ev map[string]any) {
	if a.response == nil {
		a.response = map[string]any{"object": "chat.completion", "system_fingerprint": nil}
	}
	for _, k := range []string{"id", "created", "model", "system_fingerprint"} {
		if v, ok := ev[k]; ok && v != nil && v != "" {
			a.response[k] = v
		}
	}
	if u, ok := asMap(ev["usage"]); ok {
		a.response["usage"] = ChatUsage(u)
	}
	for _, c := range asList(ev["choices"]) {
		choice, ok := asMap(c)
		if !ok {
			continue
		}
		index := 0
		if f, ok := choice["index"].(float64); ok && f >= 0 {
			index = int(f)
		}
		ch := a.chatChoice(index)
		if f, ok := choice["finish_reason"]; ok && f != nil {
			ch.finish = f
		}
		delta, ok := asMap(choice["delta"])
		if !ok {
			continue
		}
		for k, v := range delta {
			switch k {
			case "content", "reasoning_content", "refusal":
				if s, ok := v.(string); ok {
					appendString(ch.message, k, s)
				}
			case "tool_calls":
				for _, t := range asList(v) {
					call, ok := asMap(t)
					if !ok {
						continue
					}
					i := len(ch.calls)
					if f, ok := call["index"].(float64); ok && f >= 0 {
						i = int(f)
					}
					ch.addToolCall(i, call)
				}
			case "role":
				if s, ok := v.(string); ok && s != "" {
					ch.message["role"] = s
				}
			default:
				if v != nil {
					ch.message[k] = v
				}
			}
		}
	}
	a.response["choices"] = a.chatChoices()
}

func (a *StreamAssembler) chatChoice(index int) *chatChoice {
	if a.chat == nil {
		a.chat = map[int]*chatChoice{}
	}
	ch, ok := a.chat[index]
	if !ok {
		ch = &chatChoice{message: map[string]any{"role": "assistant"}, calls: map[int]map[string]any{}}
		a.chat[index] = ch
	}
	return ch
}

func (ch *chatChoice) addToolCall(i int, delta map[string]any) {
	call, ok := ch.calls[i]
	if !ok {
		call = map[string]any{"type": "function", "function": map[string]any{}}
		ch.calls[i] = call
	}
	for k, v := range delta {
		switch k {
		case "index":
		case "function":
			fn, _ := asMap(v)
			dst, _ := asMap(call["function"])
			for fk, fv := range fn {
				if fk == "arguments" || fk == "name" {
					appendString(dst, fk, fv)
				} else if fv != nil {
					dst[fk] = fv
				}
			}
		default:
			if v != nil && v != "" {
				call[k] = v
			}
		}
	}
}

// chatChoices are the choices assembled so far, in the order of their index.
func (a *StreamAssembler) chatChoices() []any {
	indexes := make([]int, 0, len(a.chat))
	for i := range a.chat {
		indexes = append(indexes, i)
	}
	sort.Ints(indexes)
	out := make([]any, 0, len(indexes))
	for _, i := range indexes {
		ch := a.chat[i]
		msg := ch.message
		for _, k := range []string{"content", "function_call", "tool_calls"} {
			if _, ok := msg[k]; !ok {
				msg[k] = nil
			}
		}
		if len(ch.calls) > 0 {
			ci := make([]int, 0, len(ch.calls))
			for j := range ch.calls {
				ci = append(ci, j)
			}
			sort.Ints(ci)
			calls := make([]any, 0, len(ci))
			for _, j := range ci {
				calls = append(calls, ch.calls[j])
			}
			msg["tool_calls"] = calls
		}
		out = append(out, map[string]any{"index": i, "message": msg, "finish_reason": ch.finish})
	}
	return out
}
