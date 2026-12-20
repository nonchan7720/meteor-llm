package cachereplay

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"

	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// ResponsesOptions are what a Responses API replay takes from the request it answers.
type ResponsesOptions struct {
	// Model is the model the client asked for (its model group): every event names it, and so does
	// the response the events carry in place of the stored model (_restamp_streaming_chunk_model);
	// empty keeps the stored one.
	Model string
	// Cost, if set, is the bill LiteLLM writes into the response's usage (usage.cost, as
	// stamp_responses_usage_cost does after pricing the stored usage); nil keeps the stored usage as
	// it is.
	Cost *float64
}

// chunkSize is how many characters each delta of a replayed text carries
// (MockResponsesAPIStreamingIterator.CHUNK_SIZE).
const chunkSize = 5

// Responses is the stream LiteLLM's proxy sends for a stream=true Responses API request that hits
// the cache: stored is the response the cache holds (the response of the response.completed event
// LiteLLM stored, as JSON), and the events are the synthetic events the client gets. It ports
// CachedResponsesAPIStreamingIterator (build_synthetic_response_events) as the proxy hands its
// events to the client.
//
// The events are response.created and response.in_progress (the response in progress, without its
// output, with its usage), then for each output item its output_item.added, the events of its
// content (a message's content parts and their text in deltas of five characters, a function or
// custom tool call's arguments or input, a reasoning item's summaries), its output_item.done, and
// response.completed (response.incomplete for an incomplete response), numbered from 0.
func Responses(stored []byte, opts ResponsesOptions) ([]sse.Event, error) {
	resp, err := decodeObject(stored)
	if err != nil {
		return nil, err
	}
	if _, ok := asArray(resp.value("output")); !ok && resp.has("output") && resp.value("output") != nil {
		return nil, errors.New("the stored response's output is not a list")
	}
	if usage, ok := asObject(resp.value("usage")); ok && opts.Cost != nil {
		resp = resp.with("usage", usageWithCost(usage, *opts.Cost))
	}
	if opts.Model != "" && resp.value("model") != nil {
		resp = resp.with("model", opts.Model)
	}
	r := &responsesReplay{id: text(resp.value("id"))}
	pending := resp.with("status", "in_progress").with("output", []any{})
	r.add("response.created", object{{"response", responseDump(pending)}})
	r.add("response.in_progress", object{{"response", responseDump(pending)}})
	items, _ := asArray(resp.value("output"))
	for i, it := range items {
		item, _ := asObject(it)
		r.item(i, item)
	}
	terminal := "response.completed"
	if resp.value("status") == "incomplete" {
		terminal = "response.incomplete"
	}
	r.add(terminal, object{{"response", responseDump(resp)}})
	return r.numbered(opts.Model), nil
}

// responsesReplay builds the events of a replayed response.
type responsesReplay struct {
	// id is the response's id, which an item without one is named by
	id     string
	events []replayEvent
}

// replayEvent is one event before it is numbered: its fields after its type, and the place of
// its sequence_number among them (-1 for last).
type replayEvent struct {
	typ    string
	fields object
	seqAt  int
}

// add adds an event whose sequence_number comes last.
func (r *responsesReplay) add(typ string, fields object) {
	r.events = append(r.events, replayEvent{typ: typ, fields: fields, seqAt: -1})
}

// addAt adds an event whose sequence_number comes after its first n fields (an event LiteLLM
// builds with its sequence_number given).
func (r *responsesReplay) addAt(typ string, n int, fields object) {
	r.events = append(r.events, replayEvent{typ: typ, fields: fields, seqAt: n})
}

// numbered is the events numbered from 0, each naming model (the proxy's restamp) when it is set.
func (r *responsesReplay) numbered(model string) []sse.Event {
	out := make([]sse.Event, 0, len(r.events))
	for i, ev := range r.events {
		seq := member{"sequence_number", json.Number(strconv.Itoa(i))}
		data := object{{"type", ev.typ}}
		if ev.seqAt < 0 {
			data = append(append(data, ev.fields...), seq)
		} else {
			data = append(append(append(data, ev.fields[:ev.seqAt]...), seq), ev.fields[ev.seqAt:]...)
		}
		if model != "" {
			data = data.with("model", model)
		}
		raw := pydantic.encode(data)
		out = append(out, sse.Event{Name: ev.typ, Data: string(raw), Raw: sse.Encode(ev.typ, raw)})
	}
	return out
}

// item adds the events of the output item at index.
func (r *responsesReplay) item(index int, item object) {
	itemID := text(item.value("id"))
	if itemID == "" {
		itemID = r.id
	}
	at := member{"output_index", json.Number(strconv.Itoa(index))}
	r.add("response.output_item.added", object{at, {"item", dropTopNulls(openingItem(item))}})
	switch item.value("type") {
	case "message":
		parts, _ := asArray(item.value("content"))
		for ci, p := range parts {
			part, _ := asObject(p)
			r.part(itemID, at, member{"content_index", json.Number(strconv.Itoa(ci))}, part)
		}
	case "function_call":
		arguments := text(item.value("arguments"))
		id := member{"item_id", itemID}
		for _, d := range slices5(arguments) {
			r.add("response.function_call_arguments.delta", object{id, at, {"delta", d}})
		}
		r.add("response.function_call_arguments.done", object{id, at, {"arguments", arguments}})
	case "custom_tool_call":
		input := text(item.value("input"))
		id := member{"item_id", itemID}
		for _, d := range slices5(input) {
			r.add("response.custom_tool_call_input.delta", object{id, at, {"delta", d}})
		}
		r.add("response.custom_tool_call_input.done", object{id, at, {"input", input}})
	case "reasoning":
		summaries, _ := asArray(item.value("summary"))
		for si, s := range summaries {
			summary, _ := asObject(s)
			r.summary(itemID, at, member{"summary_index", json.Number(strconv.Itoa(si))}, summary)
		}
	}
	r.addAt("response.output_item.done", 1, object{at, {"item", dropTopNulls(item)}})
}

// part adds the events of a message's content part.
func (r *responsesReplay) part(itemID string, at, ci member, part object) {
	id := member{"item_id", itemID}
	r.add("response.content_part.added", object{id, at, ci, {"part", dropTopNulls(openingPart(part))}})
	switch part.value("type") {
	case "output_text":
		txt := text(part.value("text"))
		for _, d := range slices5(txt) {
			r.add("response.output_text.delta", object{id, at, ci, {"delta", d}})
		}
		annotations, _ := asArray(part.value("annotations"))
		for ai, a := range annotations {
			r.add("response.output_text.annotation.added", object{id, at, ci,
				{"annotation_index", json.Number(strconv.Itoa(ai))}, {"annotation", a}})
		}
		r.add("response.output_text.done", object{id, at, ci, {"text", txt}})
	case "refusal":
		refusal := text(part.value("refusal"))
		for _, d := range slices5(refusal) {
			r.add("response.refusal.delta", object{id, at, ci, {"delta", d}})
		}
		r.add("response.refusal.done", object{id, at, ci, {"refusal", refusal}})
	}
	if done := donePart(part); done != nil {
		r.add("response.content_part.done", object{id, at, ci, {"part", done}})
	}
}

// summary adds the events of a reasoning item's summary.
func (r *responsesReplay) summary(itemID string, at, si member, summary object) {
	id := member{"item_id", itemID}
	txt := text(summary.value("text"))
	r.add("response.reasoning_summary_part.added", object{id, at, si, {"part", summary.with("text", "")}})
	for _, d := range slices5(txt) {
		r.add("response.reasoning_summary_text.delta", object{id, at, si, {"delta", d}})
	}
	r.addAt("response.reasoning_summary_text.done", 2, object{id, at, si, {"text", txt}})
	r.addAt("response.reasoning_summary_part.done", 2, object{id, at, si, {"part", dropTopNulls(summary)}})
}

// openingItem is an output item as output_item.added gives it (opening_item_payload): before its
// content, arguments, input or summary.
func openingItem(item object) object {
	switch item.value("type") {
	case "message":
		return item.with("content", []any{}).with("status", "in_progress")
	case "function_call":
		return item.with("arguments", "").with("status", "in_progress")
	case "custom_tool_call":
		return item.with("input", "")
	case "reasoning":
		return item.with("summary", []any{})
	}
	return item
}

// openingPart is a content part as content_part.added gives it (opening_part_payload): before its
// text.
func openingPart(part object) object {
	switch part.value("type") {
	case "output_text":
		return part.with("text", "")
	case "refusal":
		return part.with("refusal", "")
	}
	return part
}

// donePart is a content part as content_part.done gives it (_build_content_part_done_event), nil
// for a part of another type.
func donePart(part object) object {
	switch part.value("type") {
	case "output_text":
		annotations := part.value("annotations")
		if a, ok := asArray(annotations); !ok || len(a) == 0 {
			annotations = []any{}
		}
		done := object{{"type", "output_text"}, {"text", text(part.value("text"))}, {"annotations", dropNulls(annotations, nil)}}
		if logprobs := part.value("logprobs"); logprobs != nil {
			done = append(done, member{"logprobs", dropNulls(logprobs, nil)})
		}
		return done
	case "refusal":
		return object{{"type", "refusal"}, {"refusal", text(part.value("refusal"))}}
	case "reasoning_text":
		return object{{"type", "reasoning_text"}, {"reasoning", text(part.value("reasoning"))}}
	}
	return nil
}

// responseFreeFields are the fields of a response that are dicts, whose nulls are kept
// (ResponsesAPIResponse: error, metadata, reasoning), and the free-form fields within its tools and
// text format (a function's parameters, a JSON schema).
var responseFreeFields = []string{"error", "metadata", "reasoning", "parameters", "schema"}

// responseDump is a response as its events carry it (a ResponsesAPIResponse dumped without its null
// fields): the nulls of its models go, those of its dicts stay.
func responseDump(resp object) object {
	out := make(object, 0, len(resp))
	for _, m := range resp {
		switch {
		case m.val == nil:
		case slices.Contains(responseFreeFields, m.key):
			out = append(out, m)
		default:
			out = append(out, member{m.key, dropNulls(m.val, func(k string) bool { return slices.Contains(responseFreeFields, k) })})
		}
	}
	return out
}

// usageWithCost is a response's usage with the bill in its cost (stamp_litellm_bill_on_usage):
// in its place, or after total_tokens.
func usageWithCost(usage object, cost float64) object {
	if usage.has("cost") {
		return usage.with("cost", cost)
	}
	for i, m := range usage {
		if m.key == "total_tokens" {
			return slices.Insert(slices.Clone(usage), i+1, member{"cost", cost})
		}
	}
	return usage.with("cost", cost)
}

// slices5 is s in slices of chunkSize characters (s[i:i+chunk_size]).
func slices5(s string) []string {
	runes := []rune(s)
	var out []string
	for i := 0; i < len(runes); i += chunkSize {
		out = append(out, string(runes[i:min(i+chunkSize, len(runes))]))
	}
	return out
}
