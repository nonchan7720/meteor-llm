package responsesbridge

import (
	"net/http"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// The response direction, first half: an Anthropic Messages response into the Chat Completions
// pivot (AnthropicConfig.transform_parsed_response and extract_response_content).

// finishReasons is the Anthropic part of map_finish_reason; anything else is "stop".
var finishReasons = map[string]string{
	"stop_sequence": "stop", "end_turn": "stop", "max_tokens": "length", "tool_use": "tool_calls",
	"refusal": "content_filter", "compaction": "length", "pause_turn": "length", "model_context_window_exceeded": "length",
}

// chatResult is the pivot response: one choice's message, its finish reason, and the usage.
type chatResult struct {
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
	usage            *chatUsage
	// providerFields are a stream's provider_specific_fields, each key as the last chunk that
	// carried it sent it (_accumulated_provider_specific_fields); nil for a whole response.
	providerFields map[string]any
	// messageFields are those of the deltas alone, which the message of the chunks keeps.
	messageFields map[string]any
	// citations are the citations of a stream, one of a chunk.
	citations []any
}

// responseContext is what the response conversion needs to know about the request.
type responseContext struct {
	// reverseToolNames maps a sanitized tool name back to the client's name.
	reverseToolNames map[string]string
	jsonMode         bool
	answerSchema     *answerSchema
}

func upstreamError(resp map[string]any) error {
	detail, ok := resp["error"].(string)
	if !ok {
		detail = describe(resp["error"])
	}
	return &hook.HTTPError{StatusCode: http.StatusBadGateway, Detail: detail}
}

// fromAnthropicResponse converts the Anthropic response body.
func fromAnthropicResponse(resp map[string]any, ctx responseContext) (*chatResult, error) {
	if _, failed := resp["error"]; failed {
		return nil, upstreamError(resp)
	}
	content, _ := jsonvalue.Array(resp["content"])
	var text strings.Builder
	var calls []map[string]any
	var thinking []any
	var webResults []map[string]any
	serverIDs := map[string]bool{}
	for idx, b := range content {
		block, ok := jsonvalue.Object(b)
		if !ok {
			continue
		}
		blockType, _ := jsonvalue.Text(block["type"])
		switch blockType {
		case "text":
			t, _ := jsonvalue.Text(block["text"])
			text.WriteString(t)
		case "tool_use", "server_tool_use":
			call := map[string]any{
				"id":   block["id"],
				"type": "function",
				"function": map[string]any{
					"name":      block["name"],
					"arguments": pytext.Dumps(block["input"]),
				},
				"index": int64(idx),
			}
			if caller, ok := block["caller"]; ok {
				call["caller"] = caller
			}
			calls = append(calls, call)
			if id, ok := jsonvalue.Text(block["id"]); ok && blockType == "server_tool_use" {
				serverIDs[id] = true
			}
		case "web_search_tool_result", "web_fetch_tool_result":
			webResults = append(webResults, block)
		case "thinking", "redacted_thinking":
			thinking = append(thinking, block)
		}
	}
	result := &chatResult{
		id:             jsonvalue.TextOr(resp["id"], ""),
		thinkingBlocks: thinking,
		webSearchCalls: webSearchCalls(content, webResults),
	}
	if thinking != nil {
		reasoning := ""
		for _, b := range thinking {
			block, _ := jsonvalue.Object(b)
			if t, ok := jsonvalue.Text(block["thinking"]); ok {
				reasoning += t
			}
		}
		result.reasoningContent = &reasoning
	}
	for _, call := range calls {
		function, _ := jsonvalue.Object(call["function"])
		if name, ok := jsonvalue.Text(function["name"]); ok {
			if original, ok := ctx.reverseToolNames[name]; ok {
				function["name"] = original
			}
		}
	}
	var clientCalls []map[string]any
	for _, call := range calls {
		if id, _ := jsonvalue.Text(call["id"]); serverIDs[id] {
			result.serverToolCalls = append(result.serverToolCalls, call)
		} else {
			clientCalls = append(clientCalls, call)
		}
	}
	stopReason, _ := jsonvalue.Text(resp["stop_reason"])
	result.stopReason = stopReason
	if stopReason == "refusal" {
		if details, ok := jsonvalue.Object(resp["stop_details"]); ok {
			result.refusal, _ = jsonvalue.Text(details["explanation"])
		}
	}

	merged := text.String()
	jsonAnswer, answered := "", false
	if ctx.jsonMode && len(clientCalls) > 0 {
		var jsonCalls, others []map[string]any
		for _, call := range clientCalls {
			function, _ := jsonvalue.Object(call["function"])
			if function["name"] == responseFormatToolName {
				jsonCalls = append(jsonCalls, call)
			} else {
				others = append(others, call)
			}
		}
		switch {
		case len(jsonCalls) == 0:
		case len(others) == 0:
			jsonAnswer, answered = jsonModeContent(jsonCalls, ctx.answerSchema)
			if answered {
				clientCalls = nil
			}
		default:
			if extra, ok := jsonModeContent(jsonCalls, ctx.answerSchema); ok && extra != "" {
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
	if mapped, ok := finishReasons[stopReason]; ok {
		result.finishReason = mapped
	} else {
		result.finishReason = "stop"
	}
	if usage, ok := jsonvalue.Object(resp["usage"]); ok {
		u := calculateUsage(usage, result.reasoningContent, content)
		result.usage = &u
	}
	return result, nil
}

// webSearchCalls is _build_web_search_calls: a web_search_call item for every web_search and
// web_fetch server tool use, with its result when the response holds one.
func webSearchCalls(content []any, results []map[string]any) []map[string]any {
	type resultKey struct{ id, kind string }
	byCall := map[resultKey]map[string]any{}
	for _, r := range results {
		if id, ok := jsonvalue.Text(r["tool_use_id"]); ok {
			kind, _ := jsonvalue.Text(r["type"])
			byCall[resultKey{id, kind}] = r
		}
	}
	var calls []map[string]any
	for _, b := range content {
		block, ok := jsonvalue.Object(b)
		if !ok || block["type"] != "server_tool_use" {
			continue
		}
		name, okName := jsonvalue.Text(block["name"])
		id, okID := jsonvalue.Text(block["id"])
		input, hasInput := block["input"]
		if !okName || !okID || !hasInput || (name != "web_search" && name != "web_fetch") {
			continue
		}
		calls = append(calls, webSearchCall(id, name, input, byCall[resultKey{id, name + "_tool_result"}]))
	}
	return calls
}

// webSearchCall is build_web_search_call.
func webSearchCall(id, toolName string, input any, result map[string]any) map[string]any {
	status := "in_progress"
	var resultContent any
	if result != nil {
		resultContent = result["content"]
		status = "completed"
		if c, ok := jsonvalue.Object(resultContent); ok && c["type"] == toolName+"_tool_result_error" {
			status = "failed"
		}
	}
	var action map[string]any
	if toolName == "web_fetch" {
		fields, _ := jsonvalue.Object(input)
		url, ok := jsonvalue.Text(fields["url"])
		action = map[string]any{"type": "open_page", "url": nil}
		if ok {
			action["url"] = url
		}
	} else {
		fields, _ := jsonvalue.Object(input)
		query, _ := jsonvalue.Text(fields["query"])
		queries := []any{}
		if query != "" {
			queries = append(queries, query)
		}
		sources := []any{}
		items, _ := jsonvalue.Array(resultContent)
		for _, it := range items {
			item, _ := jsonvalue.Object(it)
			if url, ok := jsonvalue.Text(item["url"]); ok && item["type"] == "web_search_result" {
				sources = append(sources, map[string]any{"type": "url", "url": url})
			}
		}
		action = map[string]any{"type": "search", "query": query, "queries": queries, "sources": sources}
	}
	return map[string]any{"id": "ws_" + id, "type": "web_search_call", "status": status, "action": action}
}
