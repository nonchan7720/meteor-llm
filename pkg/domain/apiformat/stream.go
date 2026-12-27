package apiformat

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// StreamAssembler rebuilds the whole response of a stream from its events, so a stream can be checked
// by a guardrail and logged like a response that was not streamed.
type StreamAssembler struct {
	callType hook.CallType
	response map[string]any
	// partialJSON is the input of a tool_use block being streamed, by block index.
	partialJSON map[int]string
	// output is the output of a Responses stream as its items streamed, by output_index; final is
	// whether the stream sent its final response, which then has the whole output.
	output []any
	final  bool
	// chat are the choices of a Chat Completions stream, by their index
	chat map[int]*chatChoice
}

// maxParts bounds the index of a part an event may name.
const maxParts = 1 << 16

// NewStreamAssembler returns an assembler of a stream of callType.
func NewStreamAssembler(callType hook.CallType) *StreamAssembler {
	return &StreamAssembler{callType: callType, partialJSON: map[int]string{}}
}

// Add adds the data of one event. Data that is not a JSON object (such as [DONE]) is ignored.
func (a *StreamAssembler) Add(data []byte) {
	var ev map[string]any
	if json.Unmarshal(data, &ev) != nil || ev == nil {
		return
	}
	switch a.callType {
	case hook.CallTypeResponses:
		a.addResponses(ev)
	case hook.CallTypeAnthropicMessages:
		a.addAnthropic(ev)
	case hook.CallTypeCompletion:
		a.addChat(ev)
	}
}

// Response returns the response assembled so far, or nil if the stream carried none. A Responses
// stream that ended before its final event has the output it streamed.
func (a *StreamAssembler) Response() map[string]any {
	if a.callType != hook.CallTypeResponses || a.final || len(a.output) == 0 {
		return a.response
	}
	r := maps.Clone(a.response)
	if r == nil {
		r = map[string]any{"object": "response"}
	}
	r["output"] = slices.DeleteFunc(slices.Clone(a.output), func(item any) bool { return item == nil })
	return r
}

// addResponses adds an event of a Responses stream. Every response.* lifecycle event carries the
// response as it stands, the last one with the whole output; the item events build the output
// until then.
func (a *StreamAssembler) addResponses(ev map[string]any) {
	if r, ok := asMap(ev["response"]); ok {
		a.response = r
		switch ev["type"] {
		case "response.completed", "response.incomplete", "response.failed":
			a.final = true
		}
		return
	}
	index, ok := ev["output_index"].(float64)
	if !ok || index < 0 || index > maxParts {
		return
	}
	i := int(index)
	switch ev["type"] {
	case "response.output_item.added", "response.output_item.done":
		if item, ok := asMap(ev["item"]); ok {
			a.setItem(i, item)
		}
	case "response.content_part.added", "response.content_part.done":
		if part, ok := asMap(ev["part"]); ok {
			a.setPart(i, ev["content_index"], part)
		}
	case "response.output_text.delta":
		appendString(a.part(i, ev["content_index"], "output_text"), "text", ev["delta"])
	case "response.refusal.delta":
		appendString(a.part(i, ev["content_index"], "refusal"), "refusal", ev["delta"])
	case "response.reasoning_text.delta":
		appendString(a.reasoningPart(i, "content", ev["content_index"], "reasoning_text"), "text", ev["delta"])
	case "response.reasoning_text.done":
		a.reasoningPart(i, "content", ev["content_index"], "reasoning_text")["text"] = ev["text"]
	case "response.reasoning_summary_part.added", "response.reasoning_summary_part.done":
		if part, ok := asMap(ev["part"]); ok {
			maps.Copy(a.reasoningPart(i, "summary", summaryIndex(ev), "summary_text"), part)
		}
	case "response.reasoning_summary_text.delta":
		appendString(a.reasoningPart(i, "summary", summaryIndex(ev), "summary_text"), "text", ev["delta"])
	case "response.reasoning_summary_text.done":
		a.reasoningPart(i, "summary", summaryIndex(ev), "summary_text")["text"] = ev["text"]
	case "response.function_call_arguments.delta":
		appendString(a.item(i), "arguments", ev["delta"])
	}
}

// position is the index of a part an event names; the first when it names none.
func position(v any) (float64, bool) {
	if v == nil {
		return 0, true
	}
	f, ok := v.(float64)
	return f, ok
}

// summaryIndex is the part of a reasoning item's summary ev is of: the first when it names none.
func summaryIndex(ev map[string]any) any {
	if i, ok := ev["summary_index"].(float64); ok {
		return i
	}
	return 0.0
}

// reasoningPart is the part at index of the field (summary or content) of the reasoning item i, a new
// part of type typ when there was none.
func (a *StreamAssembler) reasoningPart(i int, field string, index any, typ string) map[string]any {
	n, ok := position(index)
	if !ok || n < 0 || n > maxParts {
		return map[string]any{}
	}
	if i >= len(a.output) || a.output[i] == nil {
		a.setItem(i, map[string]any{"type": "reasoning"})
	}
	item := a.item(i)
	parts := asList(item[field])
	for len(parts) <= int(n) {
		parts = append(parts, map[string]any{"type": typ, "text": ""})
	}
	item[field] = parts
	part, ok := asMap(parts[int(n)])
	if !ok {
		part = map[string]any{"type": typ, "text": ""}
		parts[int(n)] = part
	}
	return part
}

func (a *StreamAssembler) setItem(i int, item map[string]any) {
	for len(a.output) <= i {
		a.output = append(a.output, nil)
	}
	a.output[i] = item
}

// item is the output item at i; a message when the stream never announced it.
func (a *StreamAssembler) item(i int) map[string]any {
	if i < len(a.output) {
		if item, ok := asMap(a.output[i]); ok {
			return item
		}
	}
	item := map[string]any{"type": "message", "role": "assistant", "content": []any{}}
	a.setItem(i, item)
	return item
}

func (a *StreamAssembler) setPart(i int, contentIndex any, part map[string]any) {
	ci, ok := position(contentIndex)
	if !ok || ci < 0 || ci > maxParts {
		return
	}
	item := a.item(i)
	content := asList(item["content"])
	for len(content) <= int(ci) {
		content = append(content, nil)
	}
	content[int(ci)] = part
	item["content"] = content
}

// part is the content part of item i at contentIndex, a new part of type typ when there was none.
func (a *StreamAssembler) part(i int, contentIndex any, typ string) map[string]any {
	ci, ok := position(contentIndex)
	if !ok || ci < 0 {
		return map[string]any{}
	}
	content := asList(a.item(i)["content"])
	if int(ci) < len(content) {
		if p, ok := asMap(content[int(ci)]); ok {
			return p
		}
	}
	p := map[string]any{"type": typ}
	a.setPart(i, contentIndex, p)
	return p
}

func (a *StreamAssembler) addAnthropic(ev map[string]any) {
	switch ev["type"] {
	case "message_start":
		if m, ok := asMap(ev["message"]); ok {
			a.response = m
			if _, ok := m["content"].([]any); !ok {
				m["content"] = []any{}
			}
		}
		return
	}
	if a.response == nil {
		if ev["type"] != "content_block_start" {
			return
		}
		// a stream without message_start still has its content checked and logged
		a.response = map[string]any{"type": "message", "role": "assistant", "content": []any{}}
	}
	index := -1
	if f, ok := ev["index"].(float64); ok {
		index = int(f)
	}
	content := asList(a.response["content"])
	block := func() map[string]any {
		if index < 0 || index >= len(content) {
			return nil
		}
		b, _ := asMap(content[index])
		return b
	}
	switch ev["type"] {
	case "content_block_start":
		cb, ok := asMap(ev["content_block"])
		if !ok || index < 0 {
			return
		}
		for len(content) <= index {
			content = append(content, nil)
		}
		content[index] = cb
		a.response["content"] = content
	case "content_block_delta":
		b := block()
		delta, ok := asMap(ev["delta"])
		if b == nil || !ok {
			return
		}
		switch delta["type"] {
		case "text_delta":
			appendString(b, "text", delta["text"])
		case "thinking_delta":
			appendString(b, "thinking", delta["thinking"])
		case "signature_delta":
			appendString(b, "signature", delta["signature"])
		case "input_json_delta":
			s, _ := delta["partial_json"].(string)
			a.partialJSON[index] += s
		case "citations_delta":
			if c, ok := delta["citation"]; ok {
				b["citations"] = append(asList(b["citations"]), c)
			}
		}
	case "content_block_stop":
		b := block()
		if b == nil {
			return
		}
		if s, ok := a.partialJSON[index]; ok {
			var input any
			if json.Unmarshal([]byte(s), &input) == nil {
				b["input"] = input
			}
			delete(a.partialJSON, index)
		}
	case "message_delta":
		if d, ok := asMap(ev["delta"]); ok {
			maps.Copy(a.response, d)
		}
		if u, ok := asMap(ev["usage"]); ok {
			usage, ok := asMap(a.response["usage"])
			if !ok {
				usage = map[string]any{}
				a.response["usage"] = usage
			}
			for k, v := range u {
				if v != nil {
					usage[k] = v
				}
			}
		}
	}
}

func appendString(m map[string]any, key string, v any) {
	s, _ := v.(string)
	prev, _ := m[key].(string)
	m[key] = prev + s
}
