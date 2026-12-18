package converse

import (
	"fmt"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// Stream is AWSEventStreamDecoder's Converse state for one streamed response: create one per
// response and feed it every event payload in order.
type Stream struct {
	model                 string
	jsonMode              bool
	names                 map[string]string
	responseID            string
	toolInputs            []string
	contentBlocksTool     bool
	toolCallsIndex        *int
	currentTool           *string
	thinkingRan           bool
	thinkingBlockIndex    int
	thinkingContentIndex  *int64
	providerReasoningToks *int64
}

// NewStream starts the decoder for one /converse-stream response. model is the Bedrock model id
// (see MapParams); optional is the request's optional params (json_mode and the tools whose names
// are restored are read from it).
func NewStream(model string, optional map[string]any) *Stream {
	return &Stream{model: model, jsonMode: optional["json_mode"] == true, names: toolNameMap(optional), thinkingBlockIndex: -1}
}

// Chunk is converse_chunk_parser for one event payload (the JSON of a messageStart,
// contentBlockStart, contentBlockDelta, contentBlockStop, messageStop or metadata event):
// ModelResponseStream.model_dump(exclude_none=True). Like LiteLLM's, the id is "chatcmpl-" plus
// messageStart's conversationId or a fresh uuid4, and created is the current Unix time.
func (s *Stream) Chunk(payload map[string]any) (map[string]any, error) {
	chunk, err := s.chunk(payload)
	if err != nil {
		return nil, translate.Internal("the Bedrock stream sent an unreadable event (" + err.Error() + ")")
	}
	return chunk, nil
}

func (s *Stream) chunk(payload map[string]any) (map[string]any, error) {
	if s.responseID == "" {
		if start, ok := payload["messageStart"]; ok {
			st, _ := jsonvalue.Object(start)
			if id := st["conversationId"]; jsonvalue.Truthy(id) {
				s.responseID = "chatcmpl-" + pytext.Str(id)
			}
		} else {
			s.responseID = newID()
		}
	}
	index, err := intField("contentBlockIndex", getOr(payload, "contentBlockIndex", int64(0)))
	if err != nil {
		return nil, err
	}
	delta := map[string]any{}
	var toolUse map[string]any
	var thinking []any
	var usage map[string]any
	finish := ""
	var reasoning *string
	psf := map[string]any{}
	text := ""
	if start, ok := payload["start"]; ok {
		st, _ := jsonvalue.Object(start)
		toolUse, psf, thinking = s.start(st, index)
	} else if d, ok := payload["delta"]; ok {
		dl, _ := jsonvalue.Object(d)
		text, toolUse, psf, reasoning, thinking = s.delta(dl, index)
	} else if _, ok := payload["contentBlockIndex"]; ok {
		toolUse = s.stop(index)
	} else if reason, ok := payload["stopReason"]; ok {
		finish = mapFinishReason(reason)
		s.providerReasoningToks = thinkingTokens(payload["additionalModelResponseFields"])
	} else if u, ok := payload["usage"]; ok {
		uo, _ := jsonvalue.Object(u)
		usage, err = chatUsage(uo, nil, s.thinkingRan, s.providerReasoningToks)
		if err != nil {
			return nil, err
		}
	}
	if len(thinking) > 0 {
		s.thinkingRan = true
	}
	trace := payload["trace"]
	carries := jsonvalue.Truthy(trace)
	for _, k := range []string{"start", "delta", "contentBlockIndex", "stopReason"} {
		if _, ok := payload[k]; ok {
			carries = true
		}
	}
	if carries {
		delta["content"] = text
		delta["role"] = "assistant"
	}
	if toolUse != nil {
		delta["tool_calls"] = []any{toolUse}
	}
	if len(psf) > 0 {
		delta["provider_specific_fields"] = psf
	}
	if thinking != nil {
		delta["thinking_blocks"] = thinking
	}
	if reasoning != nil {
		delta["reasoning_content"] = *reasoning
	}
	choice := map[string]any{"index": 0, "delta": delta}
	if finish != "" {
		choice["finish_reason"] = finish
	}
	top := map[string]any{}
	if jsonvalue.Truthy(trace) {
		top["trace"] = trace
	}
	out := map[string]any{
		"id":                       s.responseID,
		"created":                  now(),
		"model":                    s.model,
		"object":                   "chat.completion.chunk",
		"choices":                  []any{choice},
		"provider_specific_fields": top,
	}
	if usage != nil {
		out["usage"] = usage
	}
	if tier, ok := jsonvalue.Object(payload["serviceTier"]); ok {
		if t, ok := tier["type"].(string); ok && t != "" {
			out["service_tier"] = t
		}
	}
	return out, nil
}

// intField reads the integer field name of a stream event as LiteLLM does (int()): a number
// (truncated), a boolean or an integer string.
func intField(name string, v any) (int64, error) {
	switch x := v.(type) {
	case string:
		if n, ok := parseInt(x); ok {
			return n, nil
		}
		return 0, fmt.Errorf("%s %q is not an integer", name, x)
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	}
	if f, ok := jsonvalue.Float(v); ok {
		return int64(f), nil
	}
	return 0, fmt.Errorf("%s must be an integer, got %s", name, jsonvalue.JSONType(v))
}

func (s *Stream) thinkingIndex(contentIndex int64) int {
	if s.thinkingContentIndex == nil || *s.thinkingContentIndex != contentIndex {
		s.thinkingContentIndex = &contentIndex
		s.thinkingBlockIndex++
	}
	return s.thinkingBlockIndex
}

// thinkingBlocks is translate_thinking_blocks.
func (s *Stream) thinkingBlocks(block map[string]any, contentIndex int64) []any {
	index := s.thinkingIndex(contentIndex)
	var tb map[string]any
	if t, ok := block["text"]; ok {
		tb = map[string]any{"type": "thinking", "index": index, "thinking": t}
	} else if sig, ok := block["signature"]; ok {
		tb = map[string]any{"type": "thinking", "index": index, "signature": sig, "thinking": ""}
	} else if red, ok := block["redactedContent"]; ok {
		data, _ := red.(string)
		tb = map[string]any{"type": "redacted_thinking", "index": index, "data": nativeRedactedData(data)}
	}
	if tb == nil {
		return []any{}
	}
	return []any{tb}
}

func (s *Stream) restoredName(name string) string {
	if original, ok := s.names[name]; ok {
		return original
	}
	return name
}

// start is _handle_converse_start_event.
func (s *Stream) start(start map[string]any, index int64) (map[string]any, map[string]any, []any) {
	s.toolInputs = nil
	s.contentBlocksTool = false
	if tu, ok := jsonvalue.Object(start["toolUse"]); ok {
		name := s.restoredName(pytext.Str(tu["name"]))
		s.currentTool = &name
		if s.jsonMode && name == responseFormatToolName {
			return nil, map[string]any{}, nil
		}
		if s.toolCallsIndex == nil {
			zero := 0
			s.toolCallsIndex = &zero
		} else {
			*s.toolCallsIndex++
		}
		return map[string]any{
			"id": tu["toolUseId"], "type": "function", "index": *s.toolCallsIndex,
			"function": map[string]any{"name": name, "arguments": ""},
		}, map[string]any{}, nil
	}
	if rc, ok := start["reasoningContent"]; ok && rc != nil {
		block, _ := jsonvalue.Object(rc)
		return nil, map[string]any{"reasoningContent": rc}, s.thinkingBlocks(block, index)
	}
	return nil, map[string]any{}, nil
}

func (s *Stream) toolIndex(index int64) any {
	if s.toolCallsIndex != nil {
		return *s.toolCallsIndex
	}
	return index
}

// delta is _handle_converse_delta_event.
func (s *Stream) delta(d map[string]any, index int64) (string, map[string]any, map[string]any, *string, []any) {
	if t, ok := d["text"]; ok {
		text, _ := t.(string)
		return text, nil, map[string]any{}, nil, nil
	}
	if tu, ok := d["toolUse"]; ok {
		use, _ := jsonvalue.Object(tu)
		input, _ := use["input"].(string)
		if len(s.toolInputs) == 0 {
			s.contentBlocksTool = true
		}
		s.toolInputs = append(s.toolInputs, input)
		if s.jsonMode && s.currentTool != nil && *s.currentTool == responseFormatToolName {
			return input, nil, map[string]any{}, nil, nil
		}
		return "", map[string]any{
			"type": "function", "index": s.toolIndex(index), "function": map[string]any{"arguments": input},
		}, map[string]any{}, nil, nil
	}
	if rc, ok := d["reasoningContent"]; ok {
		block, _ := jsonvalue.Object(rc)
		var reasoning *string
		if t, ok := block["text"].(string); ok {
			reasoning = &t
		}
		thinking := s.thinkingBlocks(block, index)
		if len(thinking) > 0 && reasoning == nil {
			empty := ""
			reasoning = &empty
		}
		return "", nil, map[string]any{"reasoningContent": rc}, reasoning, thinking
	}
	if cc, ok := d["citationsContent"]; ok {
		return "", nil, map[string]any{"citationsContent": cc}, nil, nil
	}
	return "", nil, map[string]any{}, nil, nil
}

// stop is _handle_converse_stop_event.
func (s *Stream) stop(index int64) map[string]any {
	if s.jsonMode && s.currentTool != nil && *s.currentTool == responseFormatToolName {
		s.currentTool = nil
		return nil
	}
	s.currentTool = nil
	if !s.contentBlocksTool || strings.Join(s.toolInputs, "") != "" {
		if len(s.toolInputs) > 0 || !s.contentBlocksTool {
			return nil
		}
	}
	return map[string]any{"type": "function", "index": s.toolIndex(index), "function": map[string]any{"arguments": "{}"}}
}

// streamExceptionStatus is the httpStatusCode botocore's model gives each exception of a
// ConverseStream.
var streamExceptionStatus = map[string]int{
	"internalServerException":     500,
	"modelStreamErrorException":   424,
	"validationException":         400,
	"throttlingException":         429,
	"serviceUnavailableException": 503,
}

// StreamException is LiteLLM's build_bedrock_stream_error for an exception event of a ConverseStream
// (its type and payload): the status of the BedrockError it raises and its message. botocore reports
// 400 for every exception event, so a type its model does not name keeps 400.
func StreamException(exceptionType, body string) (int, string) {
	if exceptionType == "" {
		return 400, body
	}
	status, ok := streamExceptionStatus[exceptionType]
	if !ok {
		status = 400
	}
	return status, exceptionType + " " + body
}

// Relays is what LiteLLM's CustomStreamWrapper passes on of a chunk of Stream to the API the client
// called: a chunk with something in its delta (is_chunk_non_empty; the role counts until the stream
// has given it, roleGiven), its finish or its usage. An empty chunk, such as the one a
// contentBlockStop makes, is dropped.
func Relays(chunk map[string]any, roleGiven bool) bool {
	if _, ok := chunk["usage"]; ok {
		return true
	}
	choices, _ := jsonvalue.Array(chunk["choices"])
	if len(choices) == 0 {
		return false
	}
	choice, _ := jsonvalue.Object(choices[0])
	if choice["finish_reason"] != nil {
		return true
	}
	delta, _ := jsonvalue.Object(choice["delta"])
	if s, ok := delta["content"].(string); ok && s != "" {
		return true
	}
	if calls, ok := jsonvalue.Array(delta["tool_calls"]); ok && len(calls) > 0 {
		return true
	}
	for _, k := range []string{"function_call", "reasoning_content", "provider_specific_fields", "annotations", "reasoning_items"} {
		if delta[k] != nil {
			return true
		}
	}
	if !roleGiven && delta["role"] != nil {
		return true
	}
	return jsonvalue.Truthy(delta["thinking_blocks"]) || jsonvalue.Truthy(delta["reasoning_details"])
}
