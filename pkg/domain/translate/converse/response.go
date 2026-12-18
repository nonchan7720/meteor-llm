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
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// cvNewID returns a "chatcmpl-<uuid4>" id, as ModelResponse does; cvNow is the created timestamp.
// Both are variables so tests can pin them.
var (
	cvNewID = func() string { return "chatcmpl-" + cvUUID4() }
	cvNow   = func() int64 { return time.Now().Unix() }
)

func cvUUID4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// cvMissing is a Bedrock response without a field LiteLLM requires (which it fails as a KeyError).
func cvMissing(field string) error { return translate.Internal("the Bedrock response has no " + field) }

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
		return nil, cvMissing("output")
	}
	outputObj, _ := pyvalue.Object(output)
	message, ok := outputObj["message"]
	if !ok {
		return nil, cvMissing("output.message")
	}
	names := cvToolNameMap(optional)
	msg := map[string]any{"role": "assistant"}
	content := ""
	var tools []map[string]any
	var reasoningBlocks, citations []any
	if m, ok := pyvalue.Object(message); ok {
		blocks, ok := m["content"]
		if !ok {
			return nil, cvMissing("output.message.content")
		}
		list, _ := pyvalue.Array(blocks)
		var err error
		content, tools, reasoningBlocks, citations, err = cvTranslateContent(list, names)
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
	citationsText, annotations := cvCitationsToAnnotations(citations)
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
		text := cvReasoningText(reasoningBlocks)
		reasoningText = &text
		msg["reasoning_content"] = text
		msg["thinking_blocks"] = cvThinkingBlocks(reasoningBlocks)
	}
	msg["content"] = content
	filtered := cvFilterJSONModeTools(jsonMode, tools, msg)
	if len(filtered) > 0 {
		calls := make([]any, len(filtered))
		for i, t := range filtered {
			calls[i] = t
		}
		msg["tool_calls"] = calls
	}
	rawUsage, ok := body["usage"]
	if !ok {
		return nil, cvMissing("usage")
	}
	usageObj, _ := pyvalue.Object(rawUsage)
	usage, err := cvUsage(usageObj, reasoningText, reasoningBlocks != nil, cvThinkingTokens(body["additionalModelResponseFields"]))
	if err != nil {
		return nil, err
	}
	stop, ok := body["stopReason"]
	if !ok {
		return nil, cvMissing("stopReason")
	}
	finish := cvMapFinishReason(stop)
	if jsonMode && len(filtered) == 0 && len(tools) > 0 && finish == "tool_calls" {
		finish = "stop"
	}
	finish = cvToolCallInContent(msg, optional["tools"], finish)
	resp := map[string]any{
		"id":      cvNewID(),
		"created": cvNow(),
		"model":   model,
		"object":  "chat.completion",
		"choices": []any{map[string]any{"finish_reason": finish, "index": 0, "message": msg}},
		"usage":   usage,
	}
	if trace, ok := body["trace"]; ok && trace != nil {
		resp["trace"] = trace
	}
	if tier, ok := pyvalue.Object(body["serviceTier"]); ok {
		if t, ok := tier["type"]; ok && t != nil {
			resp["service_tier"] = t
		}
	}
	return resp, nil
}

var cvReasoningTag = regexp.MustCompile(`(?s)^<(?:think|thinking|budget:thinking)>(.*?)</(?:think|thinking|budget:thinking)>(.*)`)

// cvTranslateContent is _translate_message_content.
func cvTranslateContent(blocks []any, names map[string]string) (string, []map[string]any, []any, []any, error) {
	var content strings.Builder
	var tools []map[string]any
	var reasoning, citations []any
	for idx, b := range blocks {
		block, _ := pyvalue.Object(b)
		var extracted *string
		if t, ok := block["text"]; ok {
			text, _ := t.(string)
			if m := cvReasoningTag.FindStringSubmatch(text); text != "" && m != nil {
				extracted = &m[1]
				content.WriteString(m[2])
			} else {
				content.WriteString(text)
			}
		}
		if tu, ok := block["toolUse"]; ok {
			use, _ := pyvalue.Object(tu)
			name := pyvalue.PyStr(use["name"])
			if original, ok := names[name]; ok {
				name = original
			}
			input, ok := use["input"]
			if !ok {
				return "", nil, nil, nil, cvMissing("toolUse.input")
			}
			tools = append(tools, map[string]any{
				"id":       use["toolUseId"],
				"type":     "function",
				"function": map[string]any{"name": name, "arguments": pyvalue.PyDumps(input)},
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

// cvReasoningText is _transform_reasoning_content.
func cvReasoningText(blocks []any) string {
	var b strings.Builder
	for _, x := range blocks {
		block, _ := pyvalue.Object(x)
		if rt, ok := pyvalue.Object(block["reasoningText"]); ok {
			text, _ := rt["text"].(string)
			b.WriteString(text)
		}
	}
	return b.String()
}

// cvThinkingBlocks is _transform_thinking_blocks.
func cvThinkingBlocks(blocks []any) []any {
	var out []any
	for _, x := range blocks {
		block, _ := pyvalue.Object(x)
		if rt, ok := pyvalue.Object(block["reasoningText"]); ok {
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
			out = append(out, map[string]any{"type": "redacted_thinking", "data": cvNativeRedactedData(data)})
		}
	}
	if out == nil {
		out = []any{}
	}
	return out
}

// cvCitationsToAnnotations is _transform_citations_to_annotations.
func cvCitationsToAnnotations(blocks []any) (string, []any) {
	var texts []string
	var annotations []any
	offset := 0
	for _, b := range blocks {
		block, _ := pyvalue.Object(b)
		var text strings.Builder
		if parts, ok := pyvalue.Array(block["content"]); ok {
			for _, p := range parts {
				if part, ok := pyvalue.Object(p); ok {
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
		list, ok := pyvalue.Array(block["citations"])
		if !ok {
			continue
		}
		for _, c := range list {
			citation, ok := pyvalue.Object(c)
			if !ok {
				continue
			}
			location, _ := pyvalue.Object(citation["location"])
			search, ok := pyvalue.Object(location["searchResultLocation"])
			if !ok {
				continue
			}
			start, ok1 := pyvalue.PyInt(search["start"])
			end, ok2 := pyvalue.PyInt(search["end"])
			if !ok1 || !ok2 {
				continue
			}
			title := ""
			if pyvalue.Truthy(citation["title"]) {
				title = pyvalue.PyStr(citation["title"])
			}
			source := ""
			if pyvalue.Truthy(citation["source"]) {
				source = pyvalue.PyStr(citation["source"])
			}
			annotations = append(annotations, map[string]any{"type": "url_citation", "url_citation": map[string]any{
				"start_index": int64(blockOffset) + start, "end_index": int64(blockOffset) + end, "title": title, "url": source,
			}})
		}
	}
	return strings.Join(texts, ""), annotations
}

// cvUnwrapProperties is _unwrap_bedrock_properties.
func cvUnwrapProperties(s string) string {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return s
	}
	if obj, ok := v.(map[string]any); ok && len(obj) == 1 {
		if props, ok := obj["properties"]; ok {
			return pyvalue.PyDumps(props)
		}
	}
	return s
}

// cvFilterJSONModeTools is _filter_json_mode_tools.
func cvFilterJSONModeTools(jsonMode bool, tools []map[string]any, msg map[string]any) []map[string]any {
	if !jsonMode || len(tools) == 0 {
		return tools
	}
	var jsonIdx []int
	for i, t := range tools {
		fn, _ := pyvalue.Object(t["function"])
		if fn["name"] == cvResponseFormatToolName {
			jsonIdx = append(jsonIdx, i)
		}
	}
	if len(jsonIdx) == 0 {
		return tools
	}
	argsOf := func(i int) string {
		fn, _ := pyvalue.Object(tools[i]["function"])
		s, _ := fn["arguments"].(string)
		return cvUnwrapProperties(s)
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

// cvToolCallInContent is apply_tool_call_transformation_if_needed: a text reply that is a JSON
// {"type": "function", "name": <a request tool>} object becomes a tool call.
func cvToolCallInContent(msg map[string]any, tools any, finish string) string {
	list, ok := pyvalue.Array(tools)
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
		tool, _ := pyvalue.Object(t)
		for _, key := range []string{"toolSpec", "function"} {
			if inner, ok := pyvalue.Object(tool[key]); ok {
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
			args = pyvalue.PyDumps(a)
		}
	} else if p, ok := obj["parameters"]; ok {
		args = pyvalue.PyDumps(p)
	}
	msg["tool_calls"] = []any{map[string]any{
		"id": cvUUID4(), "type": "function", "function": map[string]any{"name": name, "arguments": args},
	}}
	delete(msg, "content")
	return "tool_calls"
}

// cvMapFinishReason is map_finish_reason.
func cvMapFinishReason(reason any) string {
	if s, ok := reason.(string); ok {
		if mapped, ok := cmFinishReasons[s]; ok {
			return mapped
		}
	}
	return "stop"
}

// cvThinkingTokens is thinking_tokens_from_additional_fields.
func cvThinkingTokens(fields any) *int64 {
	f, ok := pyvalue.Object(fields)
	if !ok {
		return nil
	}
	usage, ok := pyvalue.Object(f["usage"])
	if !ok {
		return nil
	}
	details, ok := pyvalue.Object(usage["output_tokens_details"])
	if !ok {
		return nil
	}
	n, ok := pyvalue.PyInt(details["thinking_tokens"])
	if !ok {
		return nil
	}
	return &n
}

func cvUsageCount(usage map[string]any, keys ...string) int64 {
	for _, k := range keys {
		if _, isBool := usage[k].(bool); isBool {
			continue
		}
		if f, ok := pyvalue.Float(usage[k]); ok {
			return int64(f)
		}
	}
	return 0
}

// cvUsage is transform_usage.
func cvUsage(usage map[string]any, reasoningText *string, thinkingRan bool, providerTokens *int64) (map[string]any, error) {
	rawInput, ok := usage["inputTokens"]
	if !ok {
		return nil, cvMissing("usage.inputTokens")
	}
	rawOutput, ok := usage["outputTokens"]
	if !ok {
		return nil, cvMissing("usage.outputTokens")
	}
	input, _ := pyvalue.PyInt(rawInput)
	output, _ := pyvalue.PyInt(rawOutput)
	cacheRead := cvUsageCount(usage, "cacheReadInputTokens", "cacheReadInputTokenCount")
	cacheWrite := cvUsageCount(usage, "cacheWriteInputTokens", "cacheWriteInputTokenCount")
	prompt := input + cacheRead + cacheWrite
	total := any(prompt + output)
	if t, ok := usage["totalTokens"]; ok {
		total = t
	}
	promptDetails := map[string]any{
		"cached_tokens": cacheRead, "cache_creation_tokens": cacheWrite, "cache_write_tokens": cacheWrite, "text_tokens": input,
	}
	if details := cvCacheDetails(usage, cacheWrite); details != nil {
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

// cvCacheDetails is _parse_cache_details.
func cvCacheDetails(usage map[string]any, cacheWrite int64) map[string]any {
	details, ok := pyvalue.Array(usage["cacheDetails"])
	if !ok || len(details) == 0 {
		return nil
	}
	var t5, t1 int64
	for _, d := range details {
		detail, _ := pyvalue.Object(d)
		n, _ := pyvalue.PyInt(detail["inputTokens"])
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
