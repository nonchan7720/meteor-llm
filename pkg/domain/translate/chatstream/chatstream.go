// Package chatstream shapes the chunks of a Chat Completions stream as LiteLLM's CustomStreamWrapper
// and its proxy (async_data_generator) hand them to the client, whatever provider the chunks were
// translated from.
package chatstream

import (
	"cmp"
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
	// Called is the model LiteLLM calls the provider with (CustomStreamWrapper.model): what a stream
	// that is not restamped names where LiteLLM makes the chunk itself, or the provider named none yet
	Called string
	// named is the model the provider's chunks named last, nil for none, which those without one name too
	named any
	// usage is whether the client asked for the stream's usage (stream_options.include_usage)
	usage bool
	// roles are the choices whose role was given
	roles map[int]bool
	// choiceGiven is whether a chunk with choices was given
	choiceGiven bool
	// held are the fields of the chunks without choices before the first that has some, which go
	// with it (_hold_attributes_before_first_choice)
	held map[string]any
	// reported is the usage the chunks reported
	reported Usage
	// id, created and fingerprint are the last chunk's, and tier the service_tier of the last chunk the
	// client got with one: the usage chunk is given them when they are set
	id, created       any
	fingerprint, tier any
	// first is the model the provider named in the first chunk LiteLLM keeps, nil before it; other is the
	// first model another chunk named (see Answered)
	first *string
	other string
}

// New is a Wrapper of a stream of the model the client asked for, "" for one that is not restamped; usage is whether it asked for the
// stream's usage.
func New(model string, usage bool) *Wrapper {
	return &Wrapper{model: model, usage: usage, roles: map[int]bool{}}
}

// AskedUsage is whether a Chat Completions body asks its stream for its usage.
func AskedUsage(body map[string]any) bool {
	opts, _ := jsonvalue.Object(body["stream_options"])
	return opts["include_usage"] == true
}

// openAIChunkKeys are the fields LiteLLM's chunk declares, service_tier not among them; the others of a provider's chunk without
// choices are held for the first chunk with some.
var openAIChunkKeys = map[string]bool{
	"id": true, "object": true, "created": true, "model": true, "choices": true, "usage": true,
	"system_fingerprint": true, "provider_specific_fields": true,
}

// Chunk is chunk as the client gets it, false for none: the usage of a chunk is kept for the usage
// chunk that ends the stream, and a chunk with nothing else is dropped. A chunk without choices goes to a
// client that asked for the usage (see withoutChoices); for another client, those before the first
// choice are held for it (a provider's prompt filtering results) and the later ones dropped. Each choice names its finish_reason (null
// until it finishes); its role is given once; a finishing choice's empty content is left out.
func (w *Wrapper) Chunk(chunk map[string]any) (map[string]any, bool) {
	w.id, w.created = cmpOr(chunk["id"], w.id), cmpOr(chunk["created"], w.created)
	w.fingerprint = chunk["system_fingerprint"]
	usage, hadUsage := jsonvalue.Object(chunk["usage"])
	if m := chunk["model"]; m != nil {
		w.named = m
	}
	out, ok := w.chunk(chunk, usage, hadUsage)
	if ok || hadUsage {
		named, isNamed := w.named.(string)
		if !isNamed {
			named = w.Called
		}
		w.keep(named)
	}
	w.tier = cmpOr(out["service_tier"], w.tier)
	return out, ok
}

// keep notes the model of a chunk LiteLLM keeps to assemble the response from: one the client gets, or one
// with a usage, whose model it keeps apart from what the client gets.
func (w *Wrapper) keep(model string) {
	switch {
	case w.first == nil:
		w.first = &model
	case w.other == "" && model != *w.first:
		w.other = model
	}
}

// Answered is the model the response LiteLLM assembles of a stream that is not restamped names
// (_get_model_from_chunks): the first that differs from the first chunk's, else that one.
func (w *Wrapper) Answered() string {
	if w.model != "" || w.first == nil {
		return ""
	}
	return cmp.Or(w.other, *w.first)
}

func (w *Wrapper) chunk(chunk, usage map[string]any, hadUsage bool) (map[string]any, bool) {
	switch {
	case w.model != "":
		chunk["model"] = w.model
	case !hadUsage && w.named != nil:
		chunk["model"] = w.named
	default:
		// _record_and_strip_usage_chunk makes a chunk with a usage anew, without the provider's model
		chunk["model"] = w.Called
	}
	chunk["object"] = "chat.completion.chunk"
	if hadUsage {
		w.reported.Add(usage)
	}
	delete(chunk, "usage")
	choices, _ := jsonvalue.Array(chunk["choices"])
	if len(choices) == 0 {
		chunk["choices"] = []any{}
		switch {
		case hadUsage:
			return nil, false
		case w.usage:
			return w.withoutChoices(chunk), true
		case w.choiceGiven:
			return nil, false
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
		delta, ok := jsonvalue.Object(choice["delta"])
		if !ok {
			continue
		}
		index := indexOf(choice["index"])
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

// withoutChoices is a chunk without choices as a client that asked for the usage gets it: whole before the
// first choice, and with the fields LiteLLM's chunk declares after it. Its provider_specific_fields are
// fields of its own too.
func (w *Wrapper) withoutChoices(chunk map[string]any) map[string]any {
	if w.choiceGiven {
		maps.DeleteFunc(chunk, func(k string, _ any) bool { return !openAIChunkKeys[k] })
	}
	fields, _ := jsonvalue.Object(chunk["provider_specific_fields"])
	maps.Copy(chunk, fields)
	return chunk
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
// gets it (it asked for the usage); false for a stream that reported none.
func (w *Wrapper) Usage() (chunk map[string]any, sent, ok bool) {
	usage, ok := w.reported.Final()
	if !ok {
		return nil, false, false
	}
	chunk = map[string]any{
		"id": w.id, "created": w.created, "model": cmp.Or(w.model, w.Called), "object": "chat.completion.chunk",
		"choices": []any{}, "usage": usage,
	}
	if w.fingerprint != nil {
		chunk["system_fingerprint"] = w.fingerprint
	}
	if w.tier != nil {
		chunk["service_tier"] = w.tier
	}
	return chunk, w.usage, true
}

// Usage is the usage the chunks of a stream reported, as LiteLLM's stream_chunk_builder joins it. Its
// zero value is that of a stream that reported none.
type Usage struct{ reported map[string]any }

// Add joins a chunk's usage into what the stream reported (_calculate_usage_per_chunk): a token count
// replaces the one before unless it is 0, the details and cache counts replace theirs.
func (r *Usage) Add(u map[string]any) {
	if r.reported == nil {
		r.reported = map[string]any{}
	}
	for _, k := range []string{"prompt_tokens", "completion_tokens"} {
		v, ok := u[k]
		if !ok || v == nil {
			continue
		}
		if _, seen := r.reported[k]; !seen || number(v) > 0 {
			r.reported[k] = v
		}
	}
	for _, k := range []string{"cache_creation_input_tokens", "cache_read_input_tokens", "completion_tokens_details",
		"prompt_tokens_details", "server_tool_use", "cost"} {
		if v, ok := u[k]; ok && v != nil {
			r.reported[k] = v
		}
	}
}

// Final is the usage of the stream (calculate_usage), false when it reported none: the counts reported,
// their total, and the completion's details, which count its reasoning and text tokens when the provider
// did not count its reasoning.
func (r *Usage) Final() (map[string]any, bool) {
	if r.reported == nil {
		return nil, false
	}
	u := maps.Clone(r.reported)
	prompt, completion := number(u["prompt_tokens"]), number(u["completion_tokens"])
	u["prompt_tokens"], u["completion_tokens"] = json.Number(itoa(prompt)), json.Number(itoa(completion))
	u["total_tokens"] = json.Number(itoa(prompt + completion))
	details, _ := jsonvalue.Object(u["completion_tokens_details"])
	if details["reasoning_tokens"] == nil {
		// the stream's reasoning counts no tokens, as there is no reasoning content
		details = maps.Clone(details)
		if details == nil {
			details = map[string]any{}
		}
		details["reasoning_tokens"] = json.Number("0")
		if details["text_tokens"] == nil {
			details["text_tokens"] = json.Number(itoa(completion))
		}
		u["completion_tokens_details"] = details
	}
	return u, true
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
