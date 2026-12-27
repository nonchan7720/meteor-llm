package apiformat

import (
	"encoding/base64"
	"maps"
	"slices"
	"sort"
	"time"
)

// The OpenAI Chat Completions API (POST /v1/chat/completions).

// chatRequestSlots: each message's string content and the texts of its content parts (a refusal's
// refusal), as LiteLLM's OpenAIChatCompletionsHandler reads them; the images of its image_url parts.
func chatRequestSlots(body map[string]any) ([]Slot, []string) {
	var slots []Slot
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
	// thinking is the text of the thinking block that has not ended
	thinking string
	// sound is the spoken answer so far
	sound []byte
	// citations are the citations of its provider_specific_fields
	citations []any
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
				ch.addField(k, v, delta)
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

// addField joins a field of delta that is neither text nor a call to the message, as LiteLLM's stream_chunk_builder
// does. A field it does not know is in no message.
func (ch *chatChoice) addField(k string, v any, delta map[string]any) {
	switch k {
	case "reasoning":
		if s, ok := v.(string); ok && delta["reasoning_content"] == nil {
			appendString(ch.message, "reasoning_content", s)
		}
	case "thinking_blocks":
		for _, b := range asList(v) {
			if block, ok := asMap(b); ok {
				ch.addThinking(block)
			}
		}
	case "images", "reasoning_items":
		ch.addEntries(ch.message, k, asList(v)...)
	case "annotations":
		for _, a := range asList(v) {
			if annotation, _ := asMap(a); annotation["type"] == nil || annotation["type"] == "url_citation" {
				ch.addEntries(ch.message, k, a)
			} else {
				ch.addEntries(ch.providerFields(), k, a)
			}
		}
	case "audio":
		if part, ok := asMap(v); ok {
			ch.addAudio(part)
		}
	case "provider_specific_fields":
		fields, _ := asMap(v)
		for name, value := range fields {
			switch {
			case name != "citation":
				ch.providerFields()[name] = value
			case value != nil:
				ch.addCitation(value)
			}
		}
	}
}

func (ch *chatChoice) addEntries(to map[string]any, k string, entries ...any) {
	if len(entries) > 0 {
		to[k] = append(asList(to[k]), entries...)
	}
}

// providerFields are the message's provider_specific_fields.
func (ch *chatChoice) providerFields() map[string]any {
	fields, ok := asMap(ch.message["provider_specific_fields"])
	if !ok {
		fields = map[string]any{}
		ch.message["provider_specific_fields"] = fields
	}
	return fields
}

// addCitation adds the citation of a provider_specific_fields: the citations are a list of lists.
func (ch *chatChoice) addCitation(v any) {
	ch.citations = append(ch.citations, v)
	joined := ch.citations
	if slices.ContainsFunc(joined, func(v any) bool { _, list := v.([]any); return !list }) {
		joined = []any{ch.citations}
	}
	ch.providerFields()["citations"] = joined
}

// addThinking adds a part of a thinking block, which ends with its signature. One that has none is no block: its text
// is the message's reasoning_content.
func (ch *chatChoice) addThinking(block map[string]any) {
	if block["type"] == "redacted_thinking" {
		ch.thinking = ""
		if data, _ := block["data"].(string); data != "" {
			ch.addEntries(ch.message, "thinking_blocks", map[string]any{"type": "redacted_thinking", "data": data})
		}
		return
	}
	text, _ := block["thinking"].(string)
	ch.thinking += text
	if signature, _ := block["signature"].(string); signature != "" {
		ch.addEntries(ch.message, "thinking_blocks", map[string]any{"type": "thinking", "thinking": ch.thinking, "signature": signature})
		ch.thinking = ""
	}
}

// addAudio adds a part of the spoken answer: its data are base64 of their own.
func (ch *chatChoice) addAudio(part map[string]any) {
	audio, ok := asMap(ch.message["audio"])
	if !ok {
		audio = map[string]any{"id": nil, "data": "", "transcript": "", "expires_at": float64(time.Now().Add(time.Hour).Unix())}
		ch.message["audio"] = audio
	}
	if s, ok := part["data"].(string); ok {
		b, err := base64.StdEncoding.DecodeString(s)
		if err == nil {
			ch.sound = append(ch.sound, b...)
			audio["data"] = base64.StdEncoding.EncodeToString(ch.sound)
		}
	}
	appendString(audio, "transcript", part["transcript"])
	for _, k := range []string{"id", "expires_at"} {
		if part[k] != nil {
			audio[k] = part[k]
		}
	}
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
