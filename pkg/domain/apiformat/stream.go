package apiformat

import (
	"encoding/json"
	"maps"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// StreamAssembler rebuilds the whole response of a stream from its events, so a stream can be checked
// by a guardrail and logged like a response that was not streamed.
type StreamAssembler struct {
	callType hook.CallType
	response map[string]any
	// partialJSON is the input of a tool_use block being streamed, by block index.
	partialJSON map[int]string
}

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
		// every response.* lifecycle event carries the response as it stands; the last one is final
		if r, ok := asMap(ev["response"]); ok {
			a.response = r
		}
	case hook.CallTypeAnthropicMessages:
		a.addAnthropic(ev)
	}
}

// Response returns the response assembled so far, or nil if the stream carried none.
func (a *StreamAssembler) Response() map[string]any {
	return a.response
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
		return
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
