package messagesbridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// mbReasoningSummarySeparator joins the summary parts of one reasoning item into one thinking block.
const mbReasoningSummarySeparator = "\n\n"

// ToMessagesResponse translates an OpenAI Responses API response body into an Anthropic Messages
// response body. requestModel is the model name the client sent.
func ToMessagesResponse(resp map[string]any, requestModel string) (map[string]any, error) {
	if resp == nil {
		return nil, errors.New("messagesbridge: no Responses API response to translate")
	}
	output := pyvalue.List(resp["output"])
	content := []any{}
	stopReason := "end_turn"
	refusal, refused := mbRefusalText(output)
	for _, raw := range output {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch item["type"] {
		case "message":
			for _, part := range pyvalue.Maps(mbOr(item["content"], []any{})) {
				switch part["type"] {
				case "output_text":
					content = append(content, map[string]any{"type": "text", "text": pyvalue.PyStr(mbOr(part["text"], ""))})
				case "refusal":
					content = append(content, map[string]any{"type": "text", "text": pyvalue.PyStr(mbOr(part["refusal"], ""))})
				}
			}
		case "reasoning":
			summary := item["summary"]
			if !pyvalue.Truthy(summary) {
				summary = item["content"]
			}
			if block := mbThinkingBlock(pyvalue.List(summary), item["encrypted_content"]); block != nil {
				content = append(content, block)
			}
		case "function_call":
			input := mbToolInput(item["arguments"])
			if _, isObject := input.(map[string]any); !isObject {
				return nil, fmt.Errorf("messagesbridge: the arguments of function_call %s are not a JSON object", mbDescribe(item["call_id"]))
			}
			content = append(content, map[string]any{
				"type":  "tool_use",
				"id":    pyvalue.PyStr(mbOr(item["call_id"], mbOr(item["id"], ""))),
				"name":  pyvalue.PyStr(mbOr(item["name"], "")),
				"input": input,
			})
			stopReason = "tool_use"
		case "mcp_call":
			content = append(content, mbMcpBlocks(item)...)
		}
	}
	var stopDetails any
	switch {
	case resp["status"] == "incomplete":
		stopReason = "max_tokens"
	case refused:
		stopReason = "refusal"
		stopDetails = map[string]any{"type": "refusal", "category": nil, "explanation": refusal}
	}
	model := requestModel
	if model == "" {
		model = pyvalue.PyStr(mbOr(resp["model"], "unknown-model"))
	}
	return map[string]any{
		"id":            pyvalue.Clone(resp["id"]),
		"type":          "message",
		"role":          "assistant",
		"model":         model,
		"stop_sequence": nil,
		"usage":         mbUsage(pyvalue.Map(resp["usage"])),
		"content":       content,
		"stop_reason":   stopReason,
		"stop_details":  stopDetails,
	}, nil
}

// mbOr is Python's `v or fallback`.
func mbOr(v, fallback any) any {
	if pyvalue.Truthy(v) {
		return v
	}
	return fallback
}

// mbRefusalText is the first non-empty refusal of the output messages.
func mbRefusalText(output []any) (string, bool) {
	for _, raw := range output {
		item, ok := raw.(map[string]any)
		if !ok || item["type"] != "message" {
			continue
		}
		for _, part := range pyvalue.Maps(item["content"]) {
			if text, ok := part["refusal"].(string); ok && part["type"] == "refusal" && text != "" {
				return text, true
			}
		}
	}
	return "", false
}

// mbThinkingBlock is LiteLLM's thinking_block_from_reasoning_item: the summary as a thinking block whose signature
// carries the encrypted reasoning, a redacted_thinking block when there is no summary text, or nil.
func mbThinkingBlock(summary []any, encrypted any) map[string]any {
	var texts []string
	for _, part := range summary {
		m, ok := part.(map[string]any)
		if !ok {
			continue
		}
		if text := pyvalue.PyStr(mbOr(m["text"], "")); text != "" {
			texts = append(texts, text)
		}
	}
	text := strings.Join(texts, mbReasoningSummarySeparator)
	enc, ok := encrypted.(string)
	if !ok || enc == "" {
		if text == "" {
			return nil
		}
		return map[string]any{"type": "thinking", "thinking": text, "signature": ""}
	}
	signature := mbEncryptedReasoningPrefix + enc
	if text == "" {
		return map[string]any{"type": "redacted_thinking", "data": signature}
	}
	return map[string]any{"type": "thinking", "thinking": text, "signature": signature}
}

// mbToolInput is LiteLLM's _tool_input: the decoded arguments, {} when they are not JSON.
func mbToolInput(arguments any) any {
	d := json.NewDecoder(strings.NewReader(pyvalue.PyStr(mbOr(arguments, "{}"))))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil || d.More() {
		return map[string]any{}
	}
	return v
}

// mbMcpBlocks is LiteLLM's mcp_blocks_from_call: the mcp_tool_use and mcp_tool_result blocks Anthropic returns
// for a call its MCP connector made.
func mbMcpBlocks(call map[string]any) []any {
	input := mbToolInput(call["arguments"])
	id := pyvalue.PyStr(mbOr(call["id"], ""))
	errValue := call["error"]
	text := pyvalue.PyStr(errValue)
	if errValue == nil {
		text = pyvalue.PyStr(mbOr(call["output"], ""))
	}
	return []any{
		map[string]any{
			"type":        "mcp_tool_use",
			"id":          id,
			"name":        pyvalue.PyStr(mbOr(call["name"], "")),
			"server_name": pyvalue.PyStr(mbOr(call["server_label"], "")),
			"input":       input,
		},
		map[string]any{
			"type":        "mcp_tool_result",
			"tool_use_id": id,
			"is_error":    errValue != nil,
			"content":     []any{map[string]any{"type": "text", "text": text}},
		},
	}
}

// mbPositiveTokens is a token count when it is a number above zero.
func mbPositiveTokens(v any) (int64, bool) {
	if _, isBool := v.(bool); isBool {
		return 0, false
	}
	n, ok := pyvalue.Trunc(v)
	return n, ok && n > 0
}

// mbFirstPositive is the first value that is a positive token count, or 0.
func mbFirstPositive(values ...any) int64 {
	for _, v := range values {
		if n, ok := mbPositiveTokens(v); ok {
			return n
		}
	}
	return 0
}

// mbUsage maps Responses usage onto Anthropic usage, where input_tokens excludes the cache reads and writes reported
// beside it. Reasoning tokens stay inside output_tokens, as Anthropic reports them.
func mbUsage(usage map[string]any) map[string]any {
	if usage == nil {
		return map[string]any{"input_tokens": 0, "output_tokens": 0}
	}
	details := pyvalue.Map(usage["input_tokens_details"])
	if usage["input_tokens_details"] == nil {
		details = pyvalue.Map(usage["input_token_details"])
	}
	if details == nil {
		details = map[string]any{}
	}
	prompt, _ := pyvalue.Trunc(usage["input_tokens"])
	completion, _ := pyvalue.Trunc(usage["output_tokens"])
	cacheRead := mbFirstPositive(usage["cache_read_input_tokens"], usage["prompt_cache_hit_tokens"], details["cached_tokens"])
	cacheCreation := mbFirstPositive(usage["cache_creation_input_tokens"], details["cache_creation_tokens"], details["cache_write_tokens"])
	var webSearch int64
	if serverToolUse := pyvalue.Map(usage["server_tool_use"]); serverToolUse != nil {
		webSearch = mbFirstPositive(serverToolUse["web_search_requests"])
	}
	if webSearch == 0 {
		webSearch = mbFirstPositive(details["web_search_requests"])
	}
	out := map[string]any{"input_tokens": max(prompt-cacheRead-cacheCreation, 0), "output_tokens": completion}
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
