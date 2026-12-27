// Package chatstream shapes the chunks of a Chat Completions stream as LiteLLM's CustomStreamWrapper
// and its proxy (async_data_generator) hand them to the client, whatever provider the chunks were
// translated from.
package chatstream

import (
	"encoding/json"
	"maps"
	"strconv"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// Wrapper shapes the chunks of one stream. Its zero value is not usable: see New.
type Wrapper struct {
	// model is the model the client asked for, which every chunk names
	// (_restamp_streaming_chunk_model)
	model string
	// usage is whether the client asked for the stream's usage (stream_options.include_usage)
	usage bool
	// roles are the choices whose role was given
	roles map[int]bool
	// choiceGiven is whether a chunk with choices was given
	choiceGiven bool
	// held are the fields of the chunks without choices before the first that has some, which go
	// with it (_hold_attributes_before_first_choice)
	held map[string]any
	// reported is the usage the chunks reported, as stream_chunk_builder joins it
	reported map[string]any
	// last are the id and created of the last chunk, which the usage chunk is given, and its
	// system_fingerprint and service_tier, which it is given when they are set
	id, created       any
	fingerprint, tier any
	// called is whether a delta called a tool; reasoning is the reasoning content of each choice
	called    bool
	reasoning map[int]string
	// callers are the choices that called a tool; finished is whether a choice finished
	callers  map[int]bool
	finished bool
	// Count counts the tokens of a text; nil counts none.
	Count func(text string) int
	// Estimate counts the tokens of the prompt and of the stream's answer without its reasoning, for a provider
	// that reports none; nil leaves such a stream without usage.
	Estimate func() (prompt, completion int)
}

// New is a Wrapper of a stream of the model the client asked for; usage is whether it asked for the
// stream's usage.
func New(model string, usage bool) *Wrapper {
	return &Wrapper{model: model, usage: usage, roles: map[int]bool{}, reasoning: map[int]string{}, callers: map[int]bool{}}
}

// AskedUsage is whether a Chat Completions body asks its stream for its usage.
func AskedUsage(body map[string]any) bool {
	opts, _ := jsonvalue.Object(body["stream_options"])
	return opts["include_usage"] == true
}

// openAIChunkKeys are the fields of an OpenAI chunk; the others of a provider's chunk without
// choices are held for the first chunk with some.
var openAIChunkKeys = map[string]bool{
	"id": true, "object": true, "created": true, "model": true, "choices": true, "usage": true,
	"system_fingerprint": true, "provider_specific_fields": true, "service_tier": true,
}

// Chunk is chunk as the client gets it, false for none: the usage of a chunk is kept for the usage
// chunk that ends the stream, and a chunk with nothing else is dropped; a chunk without choices
// before the first with some goes to a client that asked for the usage (a provider's prompt
// filtering results) and is held for the next otherwise. Each choice names its finish_reason (null
// until it finishes); its role is given once; a finishing choice's empty content is left out. A choice that
// stopped to call a tool finishes with tool_calls, whatever the provider says, and so does the first to
// finish once any choice called one.
func (w *Wrapper) Chunk(chunk map[string]any) (map[string]any, bool) {
	w.id, w.created = cmpOr(chunk["id"], w.id), cmpOr(chunk["created"], w.created)
	w.fingerprint, w.tier = cmpOr(chunk["system_fingerprint"], w.fingerprint), cmpOr(chunk["service_tier"], w.tier)
	if _, ok := chunk["model"]; ok && w.model != "" {
		chunk["model"] = w.model
	}
	chunk["object"] = "chat.completion.chunk"
	usage, hadUsage := jsonvalue.Object(chunk["usage"])
	if hadUsage {
		w.report(usage)
	}
	delete(chunk, "usage")
	choices, _ := jsonvalue.Array(chunk["choices"])
	if len(choices) == 0 {
		chunk["choices"] = []any{}
		switch {
		case hadUsage, w.choiceGiven:
			return nil, false
		case w.usage:
			return chunk, true
		}
		for k, v := range chunk {
			if !openAIChunkKeys[k] && v != nil {
				if w.held == nil {
					w.held = map[string]any{}
				}
				w.held[k] = v
			}
		}
		return nil, false
	}
	if hadUsage && !carriesPayload(choices) {
		// a usage chunk whose choices carry nothing (Bedrock's metadata event): its usage alone counts
		return nil, false
	}
	w.choiceGiven = true
	for k, v := range w.held {
		if _, ok := chunk[k]; !ok {
			chunk[k] = v
		}
	}
	w.held = nil
	for _, c := range choices {
		choice, ok := jsonvalue.Object(c)
		if !ok {
			continue
		}
		if _, ok := choice["finish_reason"]; !ok {
			choice["finish_reason"] = nil
		}
		index := indexOf(choice["index"])
		delta, ok := jsonvalue.Object(choice["delta"])
		if calls, _ := jsonvalue.Array(delta["tool_calls"]); len(calls) > 0 {
			w.callers[index] = true
		}
		if choice["finish_reason"] != nil {
			if choice["finish_reason"] == "stop" && (w.callers[index] || !w.finished && len(w.callers) > 0) {
				choice["finish_reason"] = "tool_calls"
			}
			w.finished = true
		}
		if !ok {
			continue
		}
		w.called = w.called || delta["tool_calls"] != nil || delta["function_call"] != nil
		if s, _ := delta["reasoning_content"].(string); s != "" {
			w.reasoning[index] += s
		}
		if w.roles[index] {
			delete(delta, "role")
		} else if delta["role"] != nil {
			w.roles[index] = true
		}
		if choice["finish_reason"] != nil && delta["content"] == "" {
			delete(delta, "content")
		}
	}
	return chunk, true
}

// carriesPayload is whether a choice of choices has a delta or a finish (_carries_payload).
func carriesPayload(choices []any) bool {
	for _, c := range choices {
		choice, _ := jsonvalue.Object(c)
		if choice["finish_reason"] != nil {
			return true
		}
		if delta, _ := jsonvalue.Object(choice["delta"]); len(delta) > 0 {
			return true
		}
	}
	return false
}

// Usage is the chunk that ends the stream with its usage (_new_usage_chunk), and whether the client
// gets it (it asked for the usage); false for a stream that reported none and cannot be estimated.
func (w *Wrapper) Usage() (chunk map[string]any, sent, ok bool) {
	if w.reported == nil && (w.Estimate == nil || !w.choiceGiven) {
		return nil, false, false
	}
	chunk = map[string]any{
		"id": w.id, "created": w.created, "model": w.model, "object": "chat.completion.chunk",
		"choices": []any{}, "usage": w.final(),
	}
	if w.fingerprint != nil {
		chunk["system_fingerprint"] = w.fingerprint
	}
	if w.tier != nil {
		chunk["service_tier"] = w.tier
	}
	return chunk, w.usage, true
}

// report joins a chunk's usage into what the stream reported (_calculate_usage_per_chunk): a token
// count replaces the one before unless it is 0, the details and cache counts replace theirs.
func (w *Wrapper) report(u map[string]any) {
	if w.reported == nil {
		w.reported = map[string]any{}
	}
	for _, k := range []string{"prompt_tokens", "completion_tokens"} {
		v, ok := u[k]
		if !ok || v == nil {
			continue
		}
		if _, seen := w.reported[k]; !seen || number(v) > 0 {
			w.reported[k] = v
		}
	}
	for _, k := range []string{"cache_creation_input_tokens", "cache_read_input_tokens", "completion_tokens_details",
		"prompt_tokens_details", "server_tool_use", "cost"} {
		if v, ok := u[k]; ok && v != nil {
			w.reported[k] = v
		}
	}
}

// final is the usage of the stream (calculate_usage): the counts reported, or estimated, their total, and the
// completion's details, which give its text tokens when the provider gave none and the stream was not
// of tool calls without reasoning.
func (w *Wrapper) final() map[string]any {
	u := maps.Clone(w.reported)
	if u == nil {
		u = map[string]any{}
	}
	prompt, completion := number(u["prompt_tokens"]), number(u["completion_tokens"])
	if (u["prompt_tokens"] == nil || u["completion_tokens"] == nil) && w.Estimate != nil {
		p, c := w.Estimate()
		if u["prompt_tokens"] == nil {
			prompt = int64(p)
		}
		if u["completion_tokens"] == nil {
			completion = int64(c) + w.reasoningTokens()
		}
	}
	u["prompt_tokens"], u["completion_tokens"] = json.Number(itoa(prompt)), json.Number(itoa(completion))
	u["total_tokens"] = json.Number(itoa(prompt + completion))
	if _, ok := u["completion_tokens_details"]; !ok && (len(w.reasoning) > 0 || !w.called) {
		reasoning := min(w.reasoningTokens(), completion)
		u["completion_tokens_details"] = map[string]any{"reasoning_tokens": json.Number(itoa(reasoning)), "text_tokens": json.Number(itoa(completion - reasoning))}
	}
	return u
}

// reasoningTokens is how many tokens the stream's reasoning content has (count_reasoning_tokens).
func (w *Wrapper) reasoningTokens() int64 {
	n := 0
	if w.Count != nil {
		for _, text := range w.reasoning {
			n += w.Count(text)
		}
	}
	return int64(n)
}

func cmpOr(v, old any) any {
	if v == nil || v == "" {
		return old
	}
	return v
}

func indexOf(v any) int {
	return int(number(v))
}

func number(v any) int64 {
	n, _ := jsonvalue.Trunc(v)
	return n
}

func itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}
