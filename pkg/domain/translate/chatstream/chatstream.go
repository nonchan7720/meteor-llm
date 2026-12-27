// Package chatstream shapes the chunks of a Chat Completions stream as LiteLLM's CustomStreamWrapper
// and its proxy (async_data_generator) hand them to the client, whatever provider the chunks were
// translated from.
package chatstream

import (
	"encoding/json"
	"maps"
	"strconv"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/converse"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
)

// Wrapper shapes the chunks of one stream. Its zero value is not usable: see New.
type Wrapper struct {
	// model is the model every chunk names: the one the client asked for, or the group a fallback served
	// it from (_restamp_streaming_chunk_model)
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
	// id is the id of the last chunk, which the usage chunk is given, as it is its system_fingerprint and
	// service_tier when they are set; created is when LiteLLM made the first chunk, which every chunk is
	// given in place of the provider's
	id                any
	created           int64
	fingerprint, tier any
	// finish is the finish_reason that came, finished whether the chunk that gives it went out, and
	// calledTool whether a tool call came before it
	finish     any
	finished   bool
	calledTool bool
}

// New is a Wrapper of a stream whose chunks name model; usage is whether it asked for the
// stream's usage.
func New(model string, usage bool) *Wrapper {
	return &Wrapper{model: model, usage: usage, roles: map[int]bool{}}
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

// Delivery is what becomes of a chunk.
type Delivery int

const (
	// Dropped: LiteLLM's wrapper gives nothing for the chunk.
	Dropped Delivery = iota
	// Held: the wrapper gives the chunk, which the proxy keeps from the client.
	Held
	// Sent: the client gets the chunk.
	Sent
)

// Chunk is chunk as the wrapper gives it, and what becomes of it: the usage of a chunk is kept for the
// usage chunk that ends the stream, and a chunk with nothing else is dropped; a chunk without choices
// before the first with some goes to a client that asked for the usage (a provider's prompt
// filtering results), and is held for the next otherwise. A chunk that carries nothing is dropped. Each
// choice names its finish_reason, null until the one chunk that finishes the stream, which carries
// nothing else: a finish_reason on a chunk that carries something waits for the next that does not (or
// Finish), and a further one is dropped. A choice's role is given once.
func (w *Wrapper) Chunk(chunk map[string]any) (map[string]any, Delivery) {
	w.id = cmpOr(chunk["id"], w.id)
	chunk["created"] = w.createdAt()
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
			return nil, Dropped
		case w.usage:
			return chunk, Sent
		}
		for k, v := range chunk {
			if !openAIChunkKeys[k] && v != nil {
				if w.held == nil {
					w.held = map[string]any{}
				}
				w.held[k] = v
			}
		}
		return chunk, Held
	}
	first, _ := jsonvalue.Object(choices[0])
	if jsonvalue.Truthy(first["finish_reason"]) {
		w.finish = first["finish_reason"]
	}
	delta, _ := jsonvalue.Object(first["delta"])
	if calls, _ := jsonvalue.Array(delta["tool_calls"]); len(calls) > 0 {
		w.calledTool = true
	}
	carries := w.carries(first)
	if !carries && (w.finish == nil || w.finished) {
		return nil, Dropped
	}
	w.choiceGiven = true
	for k, v := range w.held {
		if _, ok := chunk[k]; !ok {
			chunk[k] = v
		}
	}
	w.held = nil
	if !carries {
		w.finished = true
		first["index"], first["finish_reason"], first["delta"] = json.Number("0"), w.finishReason(), map[string]any{}
		chunk["choices"] = []any{first}
		return chunk, Sent
	}
	for _, c := range choices {
		if choice, ok := jsonvalue.Object(c); ok {
			w.shape(choice)
		}
	}
	return chunk, Sent
}

// carries is whether a choice's delta carries anything (is_chunk_non_empty): its finish_reason aside.
func (w *Wrapper) carries(choice map[string]any) bool {
	c := maps.Clone(choice)
	delete(c, "finish_reason")
	delta, _ := jsonvalue.Object(c["delta"])
	for _, k := range []string{"audio", "images"} {
		if delta[k] != nil {
			return true
		}
	}
	return converse.Relays(map[string]any{"choices": []any{c}}, w.roles[indexOf(c["index"])])
}

// shape is a choice that carries something as the client gets it.
func (w *Wrapper) shape(choice map[string]any) {
	choice["finish_reason"] = nil
	delta, ok := jsonvalue.Object(choice["delta"])
	if !ok {
		return
	}
	index := indexOf(choice["index"])
	if w.roles[index] {
		delete(delta, "role")
	} else {
		w.roles[index] = true
		delta["role"] = "assistant"
	}
	calls, _ := jsonvalue.Array(delta["tool_calls"])
	for _, c := range calls {
		call, _ := jsonvalue.Object(c)
		if _, ok := jsonvalue.Object(call["function"]); ok && call["type"] == nil {
			call["type"] = "function"
		}
	}
}

// finishReason is the finish_reason the client gets (map_finish_reason,
// _normalize_tool_call_finish_reason).
func (w *Wrapper) finishReason() string {
	reason := converse.MapFinishReason(w.finish)
	if reason == "stop" && w.calledTool {
		return "tool_calls"
	}
	return reason
}

// Finish is the chunk that finishes a stream whose provider ended it without one that did
// (finish_reason_handler), false once the client has it.
func (w *Wrapper) Finish() (map[string]any, bool) {
	if w.finished {
		return nil, false
	}
	w.finished = true
	return w.last(map[string]any{
		"choices": []any{map[string]any{"index": json.Number("0"), "delta": map[string]any{}, "finish_reason": w.finishReason()}},
	}), true
}

// last is chunk, one of LiteLLM's own that end the stream, with what its chunks said of themselves; a
// stream without one is given an id.
func (w *Wrapper) last(chunk map[string]any) map[string]any {
	if w.id == nil {
		w.id = "chatcmpl-" + ids.UUID()
	}
	chunk["id"], chunk["created"], chunk["model"], chunk["object"] = w.id, w.createdAt(), w.model, "chat.completion.chunk"
	if w.fingerprint != nil {
		chunk["system_fingerprint"] = w.fingerprint
	}
	if w.tier != nil {
		chunk["service_tier"] = w.tier
	}
	return chunk
}

func (w *Wrapper) createdAt() json.Number {
	if w.created == 0 {
		w.created = time.Now().Unix()
	}
	return json.Number(itoa(w.created))
}

// Combined is the usage u of the usage chunk of a stream that took over from another, as LiteLLM's router
// rebuilds it (combine_usage_objects): the counts, and of the details, if u has them, every count LiteLLM
// knows, 0 where u has none.
func Combined(u map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"prompt_tokens", "completion_tokens", "total_tokens"} {
		out[k] = u[k]
	}
	for k, known := range map[string][]string{
		"completion_tokens_details": {
			"accepted_prediction_tokens", "audio_tokens", "image_tokens", "reasoning_tokens", "rejected_prediction_tokens",
			"text_tokens", "video_tokens",
		},
		"prompt_tokens_details": {
			"audio_tokens", "cached_tokens", "image_tokens", "initial_prompt_tokens", "text_tokens", "video_tokens",
		},
	} {
		of, ok := jsonvalue.Object(u[k])
		if !ok || len(of) == 0 {
			continue
		}
		details := map[string]any{}
		for _, n := range known {
			details[n] = json.Number("0")
		}
		for n, v := range of {
			if _, count := v.(json.Number); count {
				details[n] = v
			}
		}
		out[k] = details
	}
	return out
}

// Count joins LiteLLM's own count of the stream's usage (nil: none) into what the provider reported: the
// counts it did not, and the details of the completion, if LiteLLM splits it and the provider did not.
func (w *Wrapper) Count(prompt, completion int64, details map[string]any) {
	if w.reported == nil {
		w.reported = map[string]any{}
	}
	for k, n := range map[string]int64{"prompt_tokens": prompt, "completion_tokens": completion} {
		if _, ok := w.reported[k]; !ok {
			w.reported[k] = json.Number(itoa(n))
		}
	}
	if _, ok := w.reported["completion_tokens_details"]; !ok && details != nil {
		w.reported["completion_tokens_details"] = details
	}
}

// Usage is the chunk that ends the stream with its usage (_new_usage_chunk), and whether the client
// gets it (it asked for the usage); a stream without any has none.
func (w *Wrapper) Usage() (chunk map[string]any, sent bool) {
	chunk = map[string]any{"choices": []any{}}
	if w.reported != nil {
		chunk["usage"] = w.final()
	}
	return w.last(chunk), w.usage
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

// final is the usage of the stream (calculate_usage): the counts reported and their total.
func (w *Wrapper) final() map[string]any {
	u := maps.Clone(w.reported)
	prompt, completion := number(u["prompt_tokens"]), number(u["completion_tokens"])
	u["prompt_tokens"], u["completion_tokens"] = json.Number(itoa(prompt)), json.Number(itoa(completion))
	u["total_tokens"] = json.Number(itoa(prompt + completion))
	return u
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
