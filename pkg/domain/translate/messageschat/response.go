package messageschat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// ResponseFromChat translates a Chat Completions response (LiteLLM's ModelResponse as
// model_dump(exclude_none=True) gives it) into the Anthropic Messages response LiteLLM's proxy answers for the
// request body: translate_openai_response_to_anthropic, with the client's requestModel reported as the proxy
// restamps it (the chat response's own model, else "unknown-model", for "").
func ResponseFromChat(chat map[string]any, body map[string]any, requestModel string) (map[string]any, error) {
	mapping := toolNameMapping(body["tools"])
	choices := list(chat["choices"])
	content := []any{}
	refusalText, refusalFound := "", false
	var claudeStopDetails map[string]any
	for _, raw := range choices {
		message := asMap(asMap(raw)["message"])
		blocks, err := choiceContent(message, mapping)
		if err != nil {
			return nil, err
		}
		content = append(content, blocks...)
		if text, ok := refusalReplyText(message); ok && !refusalFound {
			refusalText, refusalFound = text, true
		}
		if details := anthropicRefusalStopDetails(message); details != nil && claudeStopDetails == nil {
			claudeStopDetails = details
		}
	}

	var finishReason any = "stop"
	stopReason := ""
	if len(choices) > 0 {
		first := asMap(choices[0])
		finishReason = first["finish_reason"]
		if anthropicStopReason(asMap(first["message"])) == "pause_turn" {
			stopReason = "pause_turn"
		}
	}
	if stopReason == "" {
		stopReason = finishReasonToStopReason(finishReason)
	}
	if len(content) == 1 && asMap(content[0])["type"] == "compaction" {
		stopReason = "compaction"
	} else if refusalFound && stopReason != "max_tokens" {
		stopReason = "refusal"
	}

	usage, ok := chat["usage"].(map[string]any)
	if !ok {
		return nil, translate.BadRequest("the model's response has no usage")
	}
	var stopDetails any
	if stopReason == "refusal" {
		if claudeStopDetails != nil {
			stopDetails = claudeStopDetails
		} else {
			stopDetails = refusalStopDetails(refusalText, refusalFound)
		}
	}
	model := requestModel
	if model == "" {
		// translate_openai_response_to_anthropic: the chat response's model
		model = pytext.Str(or(chat["model"], "unknown-model"))
	}
	return map[string]any{
		"id":            chat["id"],
		"type":          "message",
		"role":          "assistant",
		"model":         model,
		"stop_sequence": nil,
		"usage":         usageDelta(usage),
		"content":       content,
		"stop_reason":   stopReason,
		"stop_details":  stopDetails,
	}, nil
}

// finishReasonToStopReason is _translate_openai_finish_reason_to_anthropic.
func finishReasonToStopReason(finishReason any) string {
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

// nonEmptyStr is _mapping_str_field: a non-empty string, else nothing.
func nonEmptyStr(m map[string]any, key string) (string, bool) {
	s, ok := m[key].(string)
	return s, ok && s != ""
}

// anthropicStopReason is anthropic_stop_reason: the stop reason a provider parked in provider_specific_fields.
func anthropicStopReason(message map[string]any) string {
	s, _ := nonEmptyStr(asMap(message["provider_specific_fields"]), "stop_reason")
	return s
}

// openAIChatRefusalText is openai_chat_refusal_text.
func openAIChatRefusalText(message map[string]any) (string, bool) {
	if s, ok := nonEmptyStr(message, "refusal"); ok {
		return s, true
	}
	return nonEmptyStr(asMap(message["provider_specific_fields"]), "refusal")
}

// refusalReplyText is refusal_reply_text.
func refusalReplyText(message map[string]any) (string, bool) {
	if anthropicStopReason(message) == "refusal" {
		return "", false
	}
	return openAIChatRefusalText(message)
}

// refusalStopDetails is refusal_stop_details.
func refusalStopDetails(explanation string, present bool) map[string]any {
	var e any
	if present {
		e = explanation
	}
	return map[string]any{"type": "refusal", "category": nil, "explanation": e}
}

// anthropicRefusalStopDetails is anthropic_refusal_stop_details: the stop_details of a refusal a Claude provider
// parked in provider_specific_fields.
func anthropicRefusalStopDetails(message map[string]any) map[string]any {
	if anthropicStopReason(message) != "refusal" {
		return nil
	}
	if details, ok := asMap(message["provider_specific_fields"])["stop_details"].(map[string]any); ok && validStopDetails(details) {
		return jsonvalue.Clone(details).(map[string]any)
	}
	text, found := openAIChatRefusalText(message)
	return refusalStopDetails(text, found)
}

// validStopDetails validates AnthropicStopDetails (extra keys allowed).
func validStopDetails(details map[string]any) bool {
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

// compactionBlocks is _compaction_blocks.
func compactionBlocks(message map[string]any) []any {
	var out []any
	for _, raw := range list(asMap(message["provider_specific_fields"])["compaction_blocks"]) {
		if b, ok := raw.(map[string]any); ok && b["type"] == "compaction" {
			out = append(out, jsonvalue.Clone(b))
		}
	}
	return out
}

// pyStrOrEmpty is str(value) if value is not None else "".
func pyStrOrEmpty(value any) string {
	if value == nil {
		return ""
	}
	return pytext.Str(value)
}

// choiceContent is _translate_openai_content_to_anthropic for one choice.
func choiceContent(message map[string]any, mapping map[string]string) ([]any, error) {
	compaction := compactionBlocks(message)
	out := append([]any{}, compaction...)
	var thinkingBlocks []map[string]any
	for _, raw := range list(message["thinking_blocks"]) {
		if b, ok := raw.(map[string]any); ok {
			thinkingBlocks = append(thinkingBlocks, b)
		}
	}
	if len(thinkingBlocks) > 0 {
		for _, b := range thinkingBlocks {
			switch b["type"] {
			case "thinking":
				if isEmptyUnsignedThinkingBlock(b) {
					continue
				}
				out = append(out, map[string]any{
					"type":      "thinking",
					"thinking":  pyStrOrEmpty(get(b, "thinking", "")),
					"signature": pyStrOrEmpty(get(b, "signature", "")),
				})
			case "redacted_thinking":
				out = append(out, map[string]any{"type": "redacted_thinking", "data": pyStrOrEmpty(get(b, "data", ""))})
			}
		}
	} else if reasoning := message["reasoning_content"]; jsonvalue.Truthy(reasoning) {
		out = append(out, map[string]any{"type": "thinking", "thinking": pytext.Str(reasoning), "signature": ""})
	}
	if text, present := message["content"]; present && text != nil && (text != "" || len(compaction) == 0) {
		out = append(out, map[string]any{"type": "text", "text": text})
	}
	if refusal, ok := refusalReplyText(message); ok {
		out = append(out, map[string]any{"type": "text", "text": refusal})
	}
	for _, raw := range list(message["tool_calls"]) {
		block, err := toolUseBlock(asMap(raw), mapping)
		if err != nil {
			return nil, err
		}
		out = append(out, block)
	}
	return out, nil
}

// toolCallSignature is _extract_signature_from_tool_call.
func toolCallSignature(call map[string]any) string {
	fields := call["provider_specific_fields"]
	if !jsonvalue.Truthy(fields) {
		fields = asMap(call["function"])["provider_specific_fields"]
		if !jsonvalue.Truthy(fields) {
			return ""
		}
	}
	s, _ := asMap(fields)["thought_signature"].(string)
	return s
}

// toolUseID is _tool_use_id: the call id without a thought signature, or a fresh uuid4.
func toolUseID(id any) string {
	s, _ := id.(string)
	base, _, _ := strings.Cut(s, thoughtSignatureSeparator)
	if base == "" {
		return ids.UUID()
	}
	return base
}

// toolUseBlock is one tool call as a tool_use block (AnthropicResponseContentBlockToolUse).
func toolUseBlock(call map[string]any, mapping map[string]string) (map[string]any, error) {
	function := asMap(call["function"])
	name, _ := or(function["name"], "").(string)
	if original, ok := mapping[name]; ok {
		name = original
	}
	arguments, _ := function["arguments"].(string)
	input, err := parseToolCallArguments(arguments, name)
	if err != nil {
		return nil, err
	}
	if _, ok := input.(map[string]any); !ok {
		return nil, translate.ServerError(fmt.Sprintf("the arguments of the call of tool %q must be a JSON object, got %s", name, jsonvalue.JSONType(input)))
	}
	block := map[string]any{"type": "tool_use", "id": toolUseID(call["id"]), "name": name, "input": input}
	if signature := toolCallSignature(call); signature != "" {
		block["provider_specific_fields"] = map[string]any{"signature": signature}
	}
	return block, nil
}

// decodeJSON is Python's json.loads of a whole string (numbers kept as written).
func decodeJSON(s string) (any, error) {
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

// parseToolCallArguments is parse_tool_call_arguments: JSON, repaired when it was cut short.
func parseToolCallArguments(arguments, toolName string) (any, error) {
	if pytext.Strip(arguments) == "" {
		return map[string]any{}, nil
	}
	v, err := decodeJSON(arguments)
	if err == nil {
		return v, nil
	}
	if repaired, ok := repairJSON(arguments); ok {
		return repaired, nil
	}
	return nil, translate.ServerError(fmt.Sprintf("the arguments of the call of tool %q are not valid JSON (%v): %s", toolName, err, arguments))
}

// repairJSON is _attempt_json_repair: the brackets and braces left open closed, a trailing comma dropped.
func repairJSON(s string) (any, bool) {
	stripped := pytext.RStrip(s)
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
	v, err := decodeJSON(b.String())
	return v, err == nil
}

// positiveInt is _positive_int: a positive integer (or integral float), else 0.
func positiveInt(value any) int64 {
	if _, isBool := value.(bool); isBool {
		return 0
	}
	if i, ok := pytext.Int(value); ok {
		return max(i, 0)
	}
	if f, ok := jsonvalue.Float(value); ok && f > 0 && f == math.Trunc(f) && f < math.MaxInt64 {
		return int64(f)
	}
	return 0
}

func firstPositive(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		if v := positiveInt(m[k]); v > 0 {
			return v
		}
	}
	return 0
}

// usageDelta is translate_openai_usage_to_anthropic_usage_delta.
func usageDelta(usage map[string]any) map[string]any {
	details := asMap(usage["prompt_tokens_details"])
	cacheRead := firstPositive(usage, "cache_read_input_tokens", "_cache_read_input_tokens")
	if cacheRead == 0 {
		cacheRead = firstPositive(details, "cached_tokens")
	}
	cacheCreation := firstPositive(usage, "cache_creation_input_tokens", "_cache_creation_input_tokens")
	if cacheCreation == 0 {
		cacheCreation = firstPositive(details, "cache_creation_tokens", "cache_write_tokens")
	}
	webSearch := positiveInt(asMap(usage["server_tool_use"])["web_search_requests"])
	if webSearch == 0 {
		webSearch = firstPositive(details, "web_search_requests")
	}
	out := map[string]any{
		"input_tokens":  tokensMinus(or(usage["prompt_tokens"], 0), cacheRead+cacheCreation),
		"output_tokens": or(usage["completion_tokens"], 0),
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

// tokensMinus is max(prompt_tokens - cached, 0).
func tokensMinus(prompt any, cached int64) any {
	if i, ok := pytext.Int(prompt); ok {
		return max(i-cached, 0)
	}
	if f, ok := jsonvalue.Float(prompt); ok {
		return math.Max(f-float64(cached), 0)
	}
	return 0
}
