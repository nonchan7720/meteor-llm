package converse

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// newID returns a "chatcmpl-<uuid4>" id, as ModelResponse does; now is the created timestamp.
// Both are variables so tests can pin them.
var (
	newID = func() string { return "chatcmpl-" + uuid4() }
	now   = func() int64 { return time.Now().Unix() }
)

func uuid4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// missing is a Bedrock response without a field LiteLLM requires (which it fails as a KeyError).
func missing(field string) error { return translate.Internal("the Bedrock response has no " + field) }

// Response is AmazonConverseConfig.transform_response for a Converse response body:
// ModelResponse.model_dump(exclude_none=True). The id is a fresh "chatcmpl-<uuid4>" and created the
// current Unix time, as LiteLLM's. optional is the request's optional params (MapParams' result):
// json_mode and tools are read from it; tool names Bedrock could not take are restored from its
// tools. messages is unused (LiteLLM only logs them) and kept for the signature.
func Response(model string, body map[string]any, messages []any, optional map[string]any) (map[string]any, error) {
	_ = messages
	jsonMode := optional["json_mode"] == true
	output, ok := body["output"]
	if !ok {
		return nil, missing("output")
	}
	outputObj, _ := jsonvalue.Object(output)
	message, ok := outputObj["message"]
	if !ok {
		return nil, missing("output.message")
	}
	names := toolNameMap(optional)
	msg := map[string]any{"role": "assistant"}
	content := ""
	var tools []map[string]any
	var reasoningBlocks, citations []any
	if m, ok := jsonvalue.Object(message); ok {
		blocks, ok := m["content"]
		if !ok {
			return nil, missing("output.message.content")
		}
		list, _ := jsonvalue.Array(blocks)
		var err error
		content, tools, reasoningBlocks, citations, err = translateContent(list, names)
		if err != nil {
			return nil, err
		}
	}
	psf := map[string]any{}
	if reasoningBlocks != nil {
		psf["reasoningContentBlocks"] = reasoningBlocks
	}
	if citations != nil {
		psf["citationsContent"] = citations
	}
	if len(psf) > 0 {
		msg["provider_specific_fields"] = psf
	}
	citationsText, annotations := citationsToAnnotations(citations)
	included := false
	if citationsText != "" {
		stripped := strings.TrimSpace(content)
		switch {
		case stripped == "":
			content = citationsText
			included = true
		case !strings.ContainsFunc(stripped, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }):
			content = citationsText + content
			included = true
		}
	}
	if len(annotations) > 0 && included {
		msg["annotations"] = annotations
	}
	var reasoningText *string
	if reasoningBlocks != nil {
		text := joinReasoningText(reasoningBlocks)
		reasoningText = &text
		msg["reasoning_content"] = text
		msg["thinking_blocks"] = thinkingBlocks(reasoningBlocks)
	}
	msg["content"] = content
	filtered := filterJSONModeTools(jsonMode, tools, msg)
	if len(filtered) > 0 {
		calls := make([]any, len(filtered))
		for i, t := range filtered {
			calls[i] = t
		}
		msg["tool_calls"] = calls
	}
	rawUsage, ok := body["usage"]
	if !ok {
		return nil, missing("usage")
	}
	usageObj, _ := jsonvalue.Object(rawUsage)
	usage, err := chatUsage(usageObj, reasoningText, reasoningBlocks != nil, thinkingTokens(body["additionalModelResponseFields"]))
	if err != nil {
		return nil, err
	}
	stop, ok := body["stopReason"]
	if !ok {
		return nil, missing("stopReason")
	}
	finish := mapFinishReason(stop)
	if jsonMode && len(filtered) == 0 && len(tools) > 0 && finish == "tool_calls" {
		finish = "stop"
	}
	finish = toolCallInContent(msg, optional["tools"], finish)
	resp := map[string]any{
		"id":      newID(),
		"created": now(),
		"model":   model,
		"object":  "chat.completion",
		"choices": []any{map[string]any{"finish_reason": finish, "index": 0, "message": msg}},
		"usage":   usage,
	}
	if trace, ok := body["trace"]; ok && trace != nil {
		resp["trace"] = trace
	}
	if tier, ok := jsonvalue.Object(body["serviceTier"]); ok {
		if t, ok := tier["type"]; ok && t != nil {
			resp["service_tier"] = t
		}
	}
	return resp, nil
}

var reasoningTag = regexp.MustCompile(`(?s)^<(?:think|thinking|budget:thinking)>(.*?)</(?:think|thinking|budget:thinking)>(.*)`)

// translateContent is _translate_message_content.
func translateContent(blocks []any, names map[string]string) (string, []map[string]any, []any, []any, error) {
	var content strings.Builder
	var tools []map[string]any
	var reasoning, citations []any
	for idx, b := range blocks {
		block, _ := jsonvalue.Object(b)
		var extracted *string
		if t, ok := block["text"]; ok {
			text, _ := t.(string)
			if m := reasoningTag.FindStringSubmatch(text); text != "" && m != nil {
				extracted = &m[1]
				content.WriteString(m[2])
			} else {
				content.WriteString(text)
			}
		}
		if tu, ok := block["toolUse"]; ok {
			use, _ := jsonvalue.Object(tu)
			name := pytext.Str(use["name"])
			if original, ok := names[name]; ok {
				name = original
			}
			input, ok := use["input"]
			if !ok {
				return "", nil, nil, nil, missing("toolUse.input")
			}
			tools = append(tools, map[string]any{
				"id":       use["toolUseId"],
				"type":     "function",
				"function": map[string]any{"name": name, "arguments": pytext.Dumps(input)},
				"index":    idx,
			})
		}
		if extracted != nil {
			reasoning = append(reasoning, map[string]any{"reasoningText": map[string]any{"text": *extracted}})
		}
		if rc, ok := block["reasoningContent"]; ok {
			reasoning = append(reasoning, rc)
		}
		if cc, ok := block["citationsContent"]; ok {
			citations = append(citations, cc)
		}
	}
	return content.String(), tools, reasoning, citations, nil
}

// joinReasoningText is _transform_reasoning_content.
func joinReasoningText(blocks []any) string {
	var b strings.Builder
	for _, x := range blocks {
		block, _ := jsonvalue.Object(x)
		if rt, ok := jsonvalue.Object(block["reasoningText"]); ok {
			text, _ := rt["text"].(string)
			b.WriteString(text)
		}
	}
	return b.String()
}

// thinkingBlocks is _transform_thinking_blocks.
func thinkingBlocks(blocks []any) []any {
	var out []any
	for _, x := range blocks {
		block, _ := jsonvalue.Object(x)
		if rt, ok := jsonvalue.Object(block["reasoningText"]); ok {
			tb := map[string]any{"type": "thinking"}
			if t, ok := rt["text"]; ok && t != nil {
				tb["thinking"] = t
			}
			if s, ok := rt["signature"]; ok && s != nil {
				tb["signature"] = s
			}
			out = append(out, tb)
		} else if red, ok := block["redactedContent"]; ok {
			data, _ := red.(string)
			out = append(out, map[string]any{"type": "redacted_thinking", "data": nativeRedactedData(data)})
		}
	}
	if out == nil {
		out = []any{}
	}
	return out
}

// citationsToAnnotations is _transform_citations_to_annotations.
func citationsToAnnotations(blocks []any) (string, []any) {
	var texts []string
	var annotations []any
	offset := 0
	for _, b := range blocks {
		block, _ := jsonvalue.Object(b)
		var text strings.Builder
		if parts, ok := jsonvalue.Array(block["content"]); ok {
			for _, p := range parts {
				if part, ok := jsonvalue.Object(p); ok {
					if t, ok := part["text"].(string); ok {
						text.WriteString(t)
					}
				}
			}
		}
		blockText := text.String()
		blockOffset := offset
		if blockText != "" {
			texts = append(texts, blockText)
			offset += utf8.RuneCountInString(blockText)
		}
		list, ok := jsonvalue.Array(block["citations"])
		if !ok {
			continue
		}
		for _, c := range list {
			citation, ok := jsonvalue.Object(c)
			if !ok {
				continue
			}
			location, _ := jsonvalue.Object(citation["location"])
			search, ok := jsonvalue.Object(location["searchResultLocation"])
			if !ok {
				continue
			}
			start, ok1 := pytext.Int(search["start"])
			end, ok2 := pytext.Int(search["end"])
			if !ok1 || !ok2 {
				continue
			}
			title := ""
			if jsonvalue.Truthy(citation["title"]) {
				title = pytext.Str(citation["title"])
			}
			source := ""
			if jsonvalue.Truthy(citation["source"]) {
				source = pytext.Str(citation["source"])
			}
			annotations = append(annotations, map[string]any{"type": "url_citation", "url_citation": map[string]any{
				"start_index": int64(blockOffset) + start, "end_index": int64(blockOffset) + end, "title": title, "url": source,
			}})
		}
	}
	return strings.Join(texts, ""), annotations
}

// unwrapProperties is _unwrap_bedrock_properties.
func unwrapProperties(s string) string {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return s
	}
	if obj, ok := v.(map[string]any); ok && len(obj) == 1 {
		if props, ok := obj["properties"]; ok {
			return pytext.Dumps(props)
		}
	}
	return s
}

// filterJSONModeTools is _filter_json_mode_tools.
func filterJSONModeTools(jsonMode bool, tools []map[string]any, msg map[string]any) []map[string]any {
	if !jsonMode || len(tools) == 0 {
		return tools
	}
	var jsonIdx []int
	for i, t := range tools {
		fn, _ := jsonvalue.Object(t["function"])
		if fn["name"] == responseFormatToolName {
			jsonIdx = append(jsonIdx, i)
		}
	}
	if len(jsonIdx) == 0 {
		return tools
	}
	argsOf := func(i int) string {
		fn, _ := jsonvalue.Object(tools[i]["function"])
		s, _ := fn["arguments"].(string)
		return unwrapProperties(s)
	}
	if len(jsonIdx) == len(tools) {
		msg["content"] = argsOf(0)
		return nil
	}
	args := argsOf(jsonIdx[0])
	if existing, _ := msg["content"].(string); existing != "" {
		msg["content"] = existing + args
	} else {
		msg["content"] = args
	}
	var real []map[string]any
	for i, t := range tools {
		if !slices.Contains(jsonIdx, i) {
			real = append(real, t)
		}
	}
	return real
}

// toolCallInContent is apply_tool_call_transformation_if_needed: a text reply that is a JSON
// {"type": "function", "name": <a request tool>} object becomes a tool call.
func toolCallInContent(msg map[string]any, tools any, finish string) string {
	list, ok := jsonvalue.Array(tools)
	if !ok || tools == nil {
		return finish
	}
	content, ok := msg["content"].(string)
	if !ok {
		return finish
	}
	dec := json.NewDecoder(strings.NewReader(content))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil || dec.More() {
		return finish
	}
	obj, ok := v.(map[string]any)
	if !ok || obj["type"] != "function" {
		return finish
	}
	names := map[string]bool{}
	for _, t := range list {
		tool, _ := jsonvalue.Object(t)
		for _, key := range []string{"toolSpec", "function"} {
			if inner, ok := jsonvalue.Object(tool[key]); ok {
				if n, ok := inner["name"].(string); ok {
					names[n] = true
				}
			}
		}
	}
	name, ok := obj["name"].(string)
	if !ok || !names[name] {
		return finish
	}
	args := "{}"
	if a, ok := obj["arguments"]; ok {
		if s, ok := a.(string); ok {
			args = s
		} else {
			args = pytext.Dumps(a)
		}
	} else if p, ok := obj["parameters"]; ok {
		args = pytext.Dumps(p)
	}
	msg["tool_calls"] = []any{map[string]any{
		"id": uuid4(), "type": "function", "function": map[string]any{"name": name, "arguments": args},
	}}
	delete(msg, "content")
	return "tool_calls"
}

// mapFinishReason is map_finish_reason.
func mapFinishReason(reason any) string {
	if s, ok := reason.(string); ok {
		if mapped, ok := cmFinishReasons[s]; ok {
			return mapped
		}
	}
	return "stop"
}

// thinkingTokens is thinking_tokens_from_additional_fields.
func thinkingTokens(fields any) *int64 {
	f, ok := jsonvalue.Object(fields)
	if !ok {
		return nil
	}
	usage, ok := jsonvalue.Object(f["usage"])
	if !ok {
		return nil
	}
	details, ok := jsonvalue.Object(usage["output_tokens_details"])
	if !ok {
		return nil
	}
	n, ok := pytext.Int(details["thinking_tokens"])
	if !ok {
		return nil
	}
	return &n
}

func usageCount(usage map[string]any, keys ...string) int64 {
	for _, k := range keys {
		if _, isBool := usage[k].(bool); isBool {
			continue
		}
		if f, ok := jsonvalue.Float(usage[k]); ok {
			return int64(f)
		}
	}
	return 0
}

// chatUsage is transform_usage.
func chatUsage(usage map[string]any, reasoningText *string, thinkingRan bool, providerTokens *int64) (map[string]any, error) {
	rawInput, ok := usage["inputTokens"]
	if !ok {
		return nil, missing("usage.inputTokens")
	}
	rawOutput, ok := usage["outputTokens"]
	if !ok {
		return nil, missing("usage.outputTokens")
	}
	input, _ := pytext.Int(rawInput)
	output, _ := pytext.Int(rawOutput)
	cacheRead := usageCount(usage, "cacheReadInputTokens", "cacheReadInputTokenCount")
	cacheWrite := usageCount(usage, "cacheWriteInputTokens", "cacheWriteInputTokenCount")
	prompt := input + cacheRead + cacheWrite
	total := any(prompt + output)
	if t, ok := usage["totalTokens"]; ok {
		total = t
	}
	promptDetails := map[string]any{
		"cached_tokens": cacheRead, "cache_creation_tokens": cacheWrite, "cache_write_tokens": cacheWrite, "text_tokens": input,
	}
	if details := cacheDetails(usage, cacheWrite); details != nil {
		promptDetails["cache_creation_token_details"] = details
	}
	var reasoning int64
	switch {
	case providerTokens != nil:
		reasoning = min(max(0, *providerTokens), output)
	case reasoningText != nil && *reasoningText != "":
		reasoning = int64((utf8.RuneCountInString(*reasoningText) + 3) / 4)
	}
	completionDetails := map[string]any{}
	switch {
	case reasoning > 0:
		completionDetails["reasoning_tokens"] = reasoning
		completionDetails["text_tokens"] = output - reasoning
	case !thinkingRan:
		completionDetails["reasoning_tokens"] = int64(0)
		completionDetails["text_tokens"] = output
	}
	return map[string]any{
		"prompt_tokens":               prompt,
		"completion_tokens":           output,
		"total_tokens":                total,
		"prompt_tokens_details":       promptDetails,
		"completion_tokens_details":   completionDetails,
		"cache_creation_input_tokens": cacheWrite,
		"cache_read_input_tokens":     cacheRead,
	}, nil
}

// cacheDetails is _parse_cache_details.
func cacheDetails(usage map[string]any, cacheWrite int64) map[string]any {
	details, ok := jsonvalue.Array(usage["cacheDetails"])
	if !ok || len(details) == 0 {
		return nil
	}
	var t5, t1 int64
	for _, d := range details {
		detail, _ := jsonvalue.Object(d)
		n, _ := pytext.Int(detail["inputTokens"])
		switch detail["ttl"] {
		case "5m":
			t5 += n
		case "1h":
			t1 += n
		}
	}
	if t5+t1 != cacheWrite {
		return nil
	}
	return map[string]any{"ephemeral_5m_input_tokens": t5, "ephemeral_1h_input_tokens": t1}
}

// ReportedTotal is the total of tokens a Converse response reports (usage.totalTokens), which the chat
// usage LiteLLM logs keeps; 0 when it reports none.
func ReportedTotal(resp map[string]any) int {
	usage, _ := resp["usage"].(map[string]any)
	return int(usageCount(usage, "totalTokens"))
}
