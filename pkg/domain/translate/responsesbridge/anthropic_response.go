package responsesbridge

import (
	"net/http"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// The response direction, first half: an Anthropic Messages response into the Chat Completions
// pivot (AnthropicConfig.transform_parsed_response and extract_response_content).

// rbFinishReasons is the Anthropic part of map_finish_reason; anything else is "stop".
var rbFinishReasons = map[string]string{
	"stop_sequence": "stop", "end_turn": "stop", "max_tokens": "length", "tool_use": "tool_calls",
	"refusal": "content_filter", "compaction": "length", "pause_turn": "length", "model_context_window_exceeded": "length",
}

// rbChatResult is the pivot response: one choice's message, its finish reason, and the usage.
type rbChatResult struct {
	id               string
	content          *string
	refusal          string
	toolCalls        []map[string]any
	serverToolCalls  []map[string]any
	thinkingBlocks   []any
	reasoningContent *string
	webSearchCalls   []map[string]any
	finishReason     string
	stopReason       string
	usage            *rbChatUsage
}

// rbResponseContext is what the response conversion needs to know about the request.
type rbResponseContext struct {
	// reverseToolNames maps a sanitized tool name back to the client's name.
	reverseToolNames map[string]string
	jsonMode         bool
	answerSchema     *rbAnswerSchema
}

func rbUpstreamError(resp map[string]any) error {
	return &hook.HTTPError{
		StatusCode: http.StatusBadGateway,
		Detail: map[string]any{"error": map[string]any{
			"message": rbPyStr(resp["error"]),
			"type":    "api_error",
			"param":   nil,
			"code":    nil,
		}},
	}
}

// rbFromAnthropicResponse converts the Anthropic response body.
func rbFromAnthropicResponse(resp map[string]any, ctx rbResponseContext) (*rbChatResult, error) {
	if _, failed := resp["error"]; failed {
		return nil, rbUpstreamError(resp)
	}
	content, _ := rbArray(resp["content"])
	var text strings.Builder
	var calls []map[string]any
	var thinking []any
	var webResults []map[string]any
	serverIDs := map[string]bool{}
	for idx, b := range content {
		block, ok := rbObject(b)
		if !ok {
			continue
		}
		blockType, _ := rbText(block["type"])
		switch blockType {
		case "text":
			t, _ := rbText(block["text"])
			text.WriteString(t)
		case "tool_use", "server_tool_use":
			call := map[string]any{
				"id":   block["id"],
				"type": "function",
				"function": map[string]any{
					"name":      block["name"],
					"arguments": rbPyDumps(block["input"]),
				},
				"index": int64(idx),
			}
			if caller, ok := block["caller"]; ok {
				call["caller"] = caller
			}
			calls = append(calls, call)
			if id, ok := rbText(block["id"]); ok && blockType == "server_tool_use" {
				serverIDs[id] = true
			}
		case "web_search_tool_result", "web_fetch_tool_result":
			webResults = append(webResults, block)
		case "thinking", "redacted_thinking":
			thinking = append(thinking, block)
		}
	}
	result := &rbChatResult{
		id:             rbTextOr(resp["id"], ""),
		thinkingBlocks: thinking,
		webSearchCalls: rbWebSearchCalls(content, webResults),
	}
	if thinking != nil {
		reasoning := ""
		for _, b := range thinking {
			block, _ := rbObject(b)
			if t, ok := rbText(block["thinking"]); ok {
				reasoning += t
			}
		}
		result.reasoningContent = &reasoning
	}
	for _, call := range calls {
		function, _ := rbObject(call["function"])
		if name, ok := rbText(function["name"]); ok {
			if original, ok := ctx.reverseToolNames[name]; ok {
				function["name"] = original
			}
		}
	}
	var clientCalls []map[string]any
	for _, call := range calls {
		if id, _ := rbText(call["id"]); serverIDs[id] {
			result.serverToolCalls = append(result.serverToolCalls, call)
		} else {
			clientCalls = append(clientCalls, call)
		}
	}
	stopReason, _ := rbText(resp["stop_reason"])
	result.stopReason = stopReason
	if stopReason == "refusal" {
		if details, ok := rbObject(resp["stop_details"]); ok {
			result.refusal, _ = rbText(details["explanation"])
		}
	}

	merged := text.String()
	jsonAnswer, answered := "", false
	if ctx.jsonMode && len(clientCalls) > 0 {
		var jsonCalls, others []map[string]any
		for _, call := range clientCalls {
			function, _ := rbObject(call["function"])
			if function["name"] == rbResponseFormatToolName {
				jsonCalls = append(jsonCalls, call)
			} else {
				others = append(others, call)
			}
		}
		switch {
		case len(jsonCalls) == 0:
		case len(others) == 0:
			jsonAnswer, answered = rbJSONModeContent(jsonCalls, ctx.answerSchema)
			if answered {
				clientCalls = nil
			}
		default:
			if extra, ok := rbJSONModeContent(jsonCalls, ctx.answerSchema); ok && extra != "" {
				merged += extra
			}
			clientCalls = others
		}
	}
	result.toolCalls = clientCalls
	if answered {
		result.content = &jsonAnswer
		stopReason = "stop"
	} else if merged != "" {
		result.content = &merged
	}
	if mapped, ok := rbFinishReasons[stopReason]; ok {
		result.finishReason = mapped
	} else {
		result.finishReason = "stop"
	}
	if usage, ok := rbObject(resp["usage"]); ok {
		u := rbCalculateUsage(usage, result.reasoningContent, content)
		result.usage = &u
	}
	return result, nil
}

// rbWebSearchCalls is _build_web_search_calls: a web_search_call item for every web_search and
// web_fetch server tool use, with its result when the response holds one.
func rbWebSearchCalls(content []any, results []map[string]any) []map[string]any {
	type resultKey struct{ id, kind string }
	byCall := map[resultKey]map[string]any{}
	for _, r := range results {
		if id, ok := rbText(r["tool_use_id"]); ok {
			kind, _ := rbText(r["type"])
			byCall[resultKey{id, kind}] = r
		}
	}
	var calls []map[string]any
	for _, b := range content {
		block, ok := rbObject(b)
		if !ok || block["type"] != "server_tool_use" {
			continue
		}
		name, okName := rbText(block["name"])
		id, okID := rbText(block["id"])
		input, hasInput := block["input"]
		if !okName || !okID || !hasInput || (name != "web_search" && name != "web_fetch") {
			continue
		}
		calls = append(calls, rbWebSearchCall(id, name, input, byCall[resultKey{id, name + "_tool_result"}]))
	}
	return calls
}

// rbWebSearchCall is build_web_search_call.
func rbWebSearchCall(id, toolName string, input any, result map[string]any) map[string]any {
	status := "in_progress"
	var resultContent any
	if result != nil {
		resultContent = result["content"]
		status = "completed"
		if c, ok := rbObject(resultContent); ok && c["type"] == toolName+"_tool_result_error" {
			status = "failed"
		}
	}
	var action map[string]any
	if toolName == "web_fetch" {
		fields, _ := rbObject(input)
		url, ok := rbText(fields["url"])
		action = map[string]any{"type": "open_page", "url": nil}
		if ok {
			action["url"] = url
		}
	} else {
		fields, _ := rbObject(input)
		query, _ := rbText(fields["query"])
		queries := []any{}
		if query != "" {
			queries = append(queries, query)
		}
		sources := []any{}
		items, _ := rbArray(resultContent)
		for _, it := range items {
			item, _ := rbObject(it)
			if url, ok := rbText(item["url"]); ok && item["type"] == "web_search_result" {
				sources = append(sources, map[string]any{"type": "url", "url": url})
			}
		}
		action = map[string]any{"type": "search", "query": query, "queries": queries, "sources": sources}
	}
	return map[string]any{"id": "ws_" + id, "type": "web_search_call", "status": status, "action": action}
}
