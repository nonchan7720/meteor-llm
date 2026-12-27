package apiformat

import (
	"maps"
	"sort"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
)

// The OpenAI Chat Completions API (POST /v1/chat/completions).

// chatRequestSlots: the content of each message (see contentSlots), what an assistant refused with and what a
// tool's searches found, then the answer the client predicts.
func chatRequestSlots(body map[string]any) ([]Slot, []string) {
	var slots []Slot
	var images []string
	for i, m := range asList(body["messages"]) {
		msg, ok := asMap(m)
		if !ok {
			continue
		}
		texts, pictures := contentSlots(msg, "content")
		texts = append(append(texts, nonEmpty(msg, "refusal")...), stringSlots(msg["search_results"])...)
		slots, images = append(slots, ofMessage(i, msg, texts)...), append(images, pictures...)
	}
	if prediction, ok := asMap(body["prediction"]); ok {
		texts, _ := contentSlots(prediction, "content")
		slots = append(slots, ofMessage(noMessage, nil, texts)...)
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

// chatResponseSlots: each choice's message: its non-empty content (a string, or the texts of its
// parts) and its refusal.
func chatResponseSlots(resp map[string]any) []Slot {
	var slots []Slot
	for _, c := range asList(resp["choices"]) {
		choice, ok := asMap(c)
		if !ok {
			continue
		}
		add := func(s Slot) {
			set := s.Set
			s.Set = func(v string) {
				set(v)
				if choice["logprobs"] != nil {
					// they name the tokens of the original
					choice["logprobs"] = nil
				}
			}
			slots = append(slots, s)
		}
		msg, ok := asMap(choice["message"])
		if !ok {
			continue
		}
		if s, ok := fieldSlot(msg, "content"); ok && s.Text != "" {
			add(s)
		} else if !ok {
			for _, p := range asList(msg["content"]) {
				if part, ok := asMap(p); ok {
					if s, ok := fieldSlot(part, "text"); ok && s.Text != "" {
						add(s)
					}
				}
			}
		}
		if s, ok := fieldSlot(msg, "refusal"); ok && s.Text != "" {
			add(s)
		}
	}
	return slots
}

// ChatUsage is the usage of a Chat Completions response as LiteLLM's Usage dumps it: its total, and
// every field of its details (null when the provider left it out; the details themselves null when
// it gave none).
func ChatUsage(usage map[string]any) map[string]any {
	out := maps.Clone(usage)
	if _, ok := out["total_tokens"]; !ok {
		p, _ := usage["prompt_tokens"].(float64)
		c, _ := usage["completion_tokens"].(float64)
		out["total_tokens"] = p + c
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
	return out
}

// chatChoice is a choice being assembled from the deltas of a Chat Completions stream.
type chatChoice struct {
	message map[string]any
	finish  any
	// calls are the tool calls of the message by their index
	calls map[int]map[string]any
}

// ChatText is the text of a Chat Completions answer whose tokens are its completion's when the provider counted none:
// each choice's content and its calls as JSON (LiteLLM's get_content_from_model_response).
func ChatText(response map[string]any) string {
	var b strings.Builder
	write := func(call map[string]any, keys ...string) {
		sep := "{"
		for _, k := range keys {
			b.WriteString(sep + `"` + k + `":`)
			sep = ","
			v, _ := translate.Marshal(call[k])
			b.Write(v)
		}
		b.WriteString("}")
	}
	for _, c := range asList(response["choices"]) {
		choice, _ := asMap(c)
		message, _ := asMap(choice["message"])
		content, _ := message["content"].(string)
		b.WriteString(content)
		if call, ok := asMap(message["function_call"]); ok {
			write(call, "arguments", "name")
		}
		for _, t := range asList(message["tool_calls"]) {
			call, _ := asMap(t)
			switch _, custom := asMap(call["custom"]); {
			case call["id"] == nil:
				// LiteLLM's answer has no call without an id
			case custom:
				write(call, "id", "type", "custom")
			default:
				write(call, "function", "id", "type")
			}
		}
	}
	return b.String()
}

// addChat adds a chunk of a Chat Completions stream: the deltas of its choices are appended to the
// message of the choice with their index, as LiteLLM's stream_chunk_builder joins them; the last
// chunk's usage, id, model and created are the response's.
func (a *StreamAssembler) addChat(ev map[string]any) {
	if a.response == nil {
		a.response = map[string]any{"object": "chat.completion", "system_fingerprint": nil}
	}
	for _, k := range []string{"id", "created", "model", "system_fingerprint", "service_tier"} {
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
		delta, _ := asMap(choice["delta"])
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
			case "function_call":
				if f, ok := asMap(v); ok {
					called, ok := asMap(ch.message[k])
					if !ok {
						called = map[string]any{"name": f["name"], "arguments": ""}
						ch.message[k] = called
					}
					appendString(called, "arguments", f["arguments"])
				}
			default:
				if v != nil {
					ch.message[k] = v
				}
			}
		}
		if f := choice["finish_reason"]; f == "stop" && len(ch.calls) > 0 {
			// some providers do not tell that the model stopped to call a tool
			ch.finish = "tool_calls"
		} else if f != nil {
			ch.finish = f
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
		call = map[string]any{"type": "function"}
		ch.calls[i] = call
	}
	for k, v := range delta {
		switch k {
		case "index":
		case "function", "custom":
			fn, ok := asMap(v)
			if !ok {
				continue
			}
			dst, ok := asMap(call[k])
			if !ok {
				dst = map[string]any{}
				call[k] = dst
			}
			for fk, fv := range fn {
				if fk == "arguments" || fk == "name" || fk == "input" {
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
				call := ch.calls[j]
				if fn, _ := asMap(call["function"]); fn["name"] != nil && (fn["arguments"] == nil || fn["arguments"] == "") {
					// LiteLLM joins no arguments to an empty object
					fn = maps.Clone(fn)
					fn["arguments"] = "{}"
					call = maps.Clone(call)
					call["function"] = fn
				}
				calls = append(calls, call)
			}
			msg["tool_calls"] = calls
		}
		out = append(out, map[string]any{"index": i, "message": msg, "finish_reason": ch.finish})
	}
	return out
}
