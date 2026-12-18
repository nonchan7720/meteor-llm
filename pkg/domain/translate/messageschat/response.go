package messageschat

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// ResponseFromChat translates a Chat Completions response (LiteLLM's ModelResponse as
// model_dump(exclude_none=True) gives it) into the Anthropic Messages response LiteLLM's proxy answers for the
// request body: translate_openai_response_to_anthropic, with the client's requestModel reported as the proxy
// restamps it.
func ResponseFromChat(chat map[string]any, body map[string]any, requestModel string) (map[string]any, error) {
	mapping := mcToolNameMapping(body["tools"])
	choices := mcList(chat["choices"])
	content := []any{}
	refusalText, refusalFound := "", false
	var claudeStopDetails map[string]any
	for _, raw := range choices {
		message := mcMap(mcMap(raw)["message"])
		blocks, err := mcChoiceContent(message, mapping)
		if err != nil {
			return nil, err
		}
		content = append(content, blocks...)
		if text, ok := mcRefusalReplyText(message); ok && !refusalFound {
			refusalText, refusalFound = text, true
		}
		if details := mcAnthropicRefusalStopDetails(message); details != nil && claudeStopDetails == nil {
			claudeStopDetails = details
		}
	}

	var finishReason any = "stop"
	stopReason := ""
	if len(choices) > 0 {
		first := mcMap(choices[0])
		finishReason = first["finish_reason"]
		if mcAnthropicStopReason(mcMap(first["message"])) == "pause_turn" {
			stopReason = "pause_turn"
		}
	}
	if stopReason == "" {
		stopReason = mcFinishReasonToStopReason(finishReason)
	}
	if len(content) == 1 && mcMap(content[0])["type"] == "compaction" {
		stopReason = "compaction"
	} else if refusalFound && stopReason != "max_tokens" {
		stopReason = "refusal"
	}

	usage, ok := chat["usage"].(map[string]any)
	if !ok {
		return nil, mcError(http.StatusBadRequest, "Invalid request format: 'ModelResponse' object has no attribute 'usage'")
	}
	var stopDetails any
	if stopReason == "refusal" {
		if claudeStopDetails != nil {
			stopDetails = claudeStopDetails
		} else {
			stopDetails = mcRefusalStopDetails(refusalText, refusalFound)
		}
	}
	return map[string]any{
		"id":            chat["id"],
		"type":          "message",
		"role":          "assistant",
		"model":         requestModel,
		"stop_sequence": nil,
		"usage":         mcUsage(usage),
		"content":       content,
		"stop_reason":   stopReason,
		"stop_details":  stopDetails,
	}, nil
}

// mcFinishReasonToStopReason is _translate_openai_finish_reason_to_anthropic.
func mcFinishReasonToStopReason(finishReason any) string {
	switch finishReason {
	case "stop":
		return "end_turn"
	case "length":
		return "max_tokens"
	case "tool_calls":
		return "tool_use"
	case "content_filter", "refusal":
		return "refusal"
	}
	return "end_turn"
}

// mcNonEmptyStr is _mapping_str_field: a non-empty string, else nothing.
func mcNonEmptyStr(m map[string]any, key string) (string, bool) {
	s, ok := m[key].(string)
	return s, ok && s != ""
}

// mcAnthropicStopReason is anthropic_stop_reason: the stop reason a provider parked in provider_specific_fields.
func mcAnthropicStopReason(message map[string]any) string {
	s, _ := mcNonEmptyStr(mcMap(message["provider_specific_fields"]), "stop_reason")
	return s
}

// mcOpenAIChatRefusalText is openai_chat_refusal_text.
func mcOpenAIChatRefusalText(message map[string]any) (string, bool) {
	if s, ok := mcNonEmptyStr(message, "refusal"); ok {
		return s, true
	}
	return mcNonEmptyStr(mcMap(message["provider_specific_fields"]), "refusal")
}

// mcRefusalReplyText is refusal_reply_text.
func mcRefusalReplyText(message map[string]any) (string, bool) {
	if mcAnthropicStopReason(message) == "refusal" {
		return "", false
	}
	return mcOpenAIChatRefusalText(message)
}

// mcRefusalStopDetails is refusal_stop_details.
func mcRefusalStopDetails(explanation string, present bool) map[string]any {
	var e any
	if present {
		e = explanation
	}
	return map[string]any{"type": "refusal", "category": nil, "explanation": e}
}

// mcAnthropicRefusalStopDetails is anthropic_refusal_stop_details: the stop_details of a refusal a Claude provider
// parked in provider_specific_fields.
func mcAnthropicRefusalStopDetails(message map[string]any) map[string]any {
	if mcAnthropicStopReason(message) != "refusal" {
		return nil
	}
	if details, ok := mcMap(message["provider_specific_fields"])["stop_details"].(map[string]any); ok && mcValidStopDetails(details) {
		return pyvalue.Clone(details).(map[string]any)
	}
	text, found := mcOpenAIChatRefusalText(message)
	return mcRefusalStopDetails(text, found)
}

// mcValidStopDetails validates AnthropicStopDetails (extra keys allowed).
func mcValidStopDetails(details map[string]any) bool {
	if t, present := details["type"]; present && t != "refusal" {
		return false
	}
	for _, k := range []string{"category", "explanation"} {
		if v, present := details[k]; present && v != nil {
			if _, ok := v.(string); !ok {
				return false
			}
		}
	}
	return true
}

// mcCompactionBlocks is _compaction_blocks.
func mcCompactionBlocks(message map[string]any) []any {
	var out []any
	for _, raw := range mcList(mcMap(message["provider_specific_fields"])["compaction_blocks"]) {
		if b, ok := raw.(map[string]any); ok && b["type"] == "compaction" {
			out = append(out, pyvalue.Clone(b))
		}
	}
	return out
}

// mcPyStrOrEmpty is str(value) if value is not None else "".
func mcPyStrOrEmpty(value any) string {
	if value == nil {
		return ""
	}
	return pyvalue.PyStr(value)
}

// mcChoiceContent is _translate_openai_content_to_anthropic for one choice.
func mcChoiceContent(message map[string]any, mapping map[string]string) ([]any, error) {
	compaction := mcCompactionBlocks(message)
	out := append([]any{}, compaction...)
	var thinkingBlocks []map[string]any
	for _, raw := range mcList(message["thinking_blocks"]) {
		if b, ok := raw.(map[string]any); ok {
			thinkingBlocks = append(thinkingBlocks, b)
		}
	}
	if len(thinkingBlocks) > 0 {
		for _, b := range thinkingBlocks {
			switch b["type"] {
			case "thinking":
				if mcIsEmptyUnsignedThinkingBlock(b) {
					continue
				}
				out = append(out, map[string]any{
					"type":      "thinking",
					"thinking":  mcPyStrOrEmpty(mcGet(b, "thinking", "")),
					"signature": mcPyStrOrEmpty(mcGet(b, "signature", "")),
				})
			case "redacted_thinking":
				out = append(out, map[string]any{"type": "redacted_thinking", "data": mcPyStrOrEmpty(mcGet(b, "data", ""))})
			}
		}
	} else if reasoning := message["reasoning_content"]; pyvalue.Truthy(reasoning) {
		out = append(out, map[string]any{"type": "thinking", "thinking": pyvalue.PyStr(reasoning), "signature": ""})
	}
	if text, present := message["content"]; present && text != nil && (text != "" || len(compaction) == 0) {
		out = append(out, map[string]any{"type": "text", "text": text})
	}
	if refusal, ok := mcRefusalReplyText(message); ok {
		out = append(out, map[string]any{"type": "text", "text": refusal})
	}
	for _, raw := range mcList(message["tool_calls"]) {
		block, err := mcToolUseBlock(mcMap(raw), mapping)
		if err != nil {
			return nil, err
		}
		out = append(out, block)
	}
	return out, nil
}

// mcToolCallSignature is _extract_signature_from_tool_call.
func mcToolCallSignature(call map[string]any) string {
	fields := call["provider_specific_fields"]
	if !pyvalue.Truthy(fields) {
		fields = mcMap(call["function"])["provider_specific_fields"]
		if !pyvalue.Truthy(fields) {
			return ""
		}
	}
	s, _ := mcMap(fields)["thought_signature"].(string)
	return s
}

// mcToolUseID is _tool_use_id: the call id without a thought signature, or a fresh uuid4.
func mcToolUseID(id any) string {
	s, _ := id.(string)
	base, _, _ := strings.Cut(s, mcThoughtSignatureSeparator)
	if base == "" {
		return ids.UUID()
	}
	return base
}

// mcToolUseBlock is one tool call as a tool_use block (AnthropicResponseContentBlockToolUse).
func mcToolUseBlock(call map[string]any, mapping map[string]string) (map[string]any, error) {
	function := mcMap(call["function"])
	name, _ := mcOr(function["name"], "").(string)
	if original, ok := mapping[name]; ok {
		name = original
	}
	arguments, _ := function["arguments"].(string)
	input, err := mcParseToolCallArguments(arguments, name)
	if err != nil {
		return nil, err
	}
	if _, ok := input.(map[string]any); !ok {
		return nil, mcPydanticError("AnthropicResponseContentBlockToolUse", "input", "Input should be a valid dictionary", "dict_type", input)
	}
	block := map[string]any{"type": "tool_use", "id": mcToolUseID(call["id"]), "name": name, "input": input}
	if signature := mcToolCallSignature(call); signature != "" {
		block["provider_specific_fields"] = map[string]any{"signature": signature}
	}
	return block, nil
}

// mcDecodeJSON is Python's json.loads of a whole string (numbers kept as written).
func mcDecodeJSON(s string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err == nil {
		return nil, &json.SyntaxError{Offset: dec.InputOffset()}
	}
	return v, nil
}

// mcParseToolCallArguments is parse_tool_call_arguments: JSON, repaired when it was cut short.
func mcParseToolCallArguments(arguments, toolName string) (any, error) {
	if pyvalue.PyStrip(arguments) == "" {
		return map[string]any{}, nil
	}
	v, err := mcDecodeJSON(arguments)
	if err == nil {
		return v, nil
	}
	if repaired, ok := mcRepairJSON(arguments); ok {
		return repaired, nil
	}
	parts := []string{"Failed to parse tool call arguments"}
	if toolName != "" {
		parts = append(parts, "for tool '"+toolName+"'")
	}
	parts = append(parts, "(Anthropic pass-through adapter)")
	return nil, mcServerError(strings.Join(parts, " ") + ". Error: " + err.Error() + ". Arguments: " + arguments)
}

// mcRepairJSON is _attempt_json_repair: the brackets and braces left open closed, a trailing comma dropped.
func mcRepairJSON(s string) (any, bool) {
	stripped := pyvalue.PyRStrip(s)
	if stripped == "" {
		return nil, false
	}
	var stack []rune
	inString, escape := false, false
	for _, ch := range stripped {
		switch {
		case escape:
			escape = false
		case ch == '\\':
			escape = inString
		case ch == '"':
			inString = !inString
		case inString:
		case ch == '{':
			stack = append(stack, '}')
		case ch == '[':
			stack = append(stack, ']')
		case ch == '}' || ch == ']':
			if len(stack) > 0 && stack[len(stack)-1] == ch {
				stack = stack[:len(stack)-1]
			}
		}
	}
	if len(stack) == 0 {
		return nil, false
	}
	var b bytes.Buffer
	b.WriteString(strings.TrimRight(stripped, ","))
	for _, closer := range slices.Backward(stack) {
		b.WriteRune(closer)
	}
	v, err := mcDecodeJSON(b.String())
	return v, err == nil
}

// mcPositiveInt is _positive_int: a positive integer (or integral float), else 0.
func mcPositiveInt(value any) int64 {
	if _, isBool := value.(bool); isBool {
		return 0
	}
	if i, ok := pyvalue.PyInt(value); ok {
		return max(i, 0)
	}
	if f, ok := pyvalue.Float(value); ok && f > 0 && f == math.Trunc(f) && f < math.MaxInt64 {
		return int64(f)
	}
	return 0
}

func mcFirstPositive(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		if v := mcPositiveInt(m[k]); v > 0 {
			return v
		}
	}
	return 0
}

// mcUsage is translate_openai_usage_to_anthropic_usage_delta.
func mcUsage(usage map[string]any) map[string]any {
	details := mcMap(usage["prompt_tokens_details"])
	cacheRead := mcFirstPositive(usage, "cache_read_input_tokens", "_cache_read_input_tokens")
	if cacheRead == 0 {
		cacheRead = mcFirstPositive(details, "cached_tokens")
	}
	cacheCreation := mcFirstPositive(usage, "cache_creation_input_tokens", "_cache_creation_input_tokens")
	if cacheCreation == 0 {
		cacheCreation = mcFirstPositive(details, "cache_creation_tokens", "cache_write_tokens")
	}
	webSearch := mcPositiveInt(mcMap(usage["server_tool_use"])["web_search_requests"])
	if webSearch == 0 {
		webSearch = mcFirstPositive(details, "web_search_requests")
	}
	out := map[string]any{
		"input_tokens":  mcTokensMinus(mcOr(usage["prompt_tokens"], 0), cacheRead+cacheCreation),
		"output_tokens": mcOr(usage["completion_tokens"], 0),
	}
	if cacheCreation > 0 {
		out["cache_creation_input_tokens"] = cacheCreation
	}
	if cacheRead > 0 {
		out["cache_read_input_tokens"] = cacheRead
	}
	if webSearch > 0 {
		out["server_tool_use"] = map[string]any{"web_search_requests": webSearch}
	}
	return out
}

// mcTokensMinus is max(prompt_tokens - cached, 0).
func mcTokensMinus(prompt any, cached int64) any {
	if i, ok := pyvalue.PyInt(prompt); ok {
		return max(i-cached, 0)
	}
	if f, ok := pyvalue.Float(prompt); ok {
		return math.Max(f-float64(cached), 0)
	}
	return 0
}
