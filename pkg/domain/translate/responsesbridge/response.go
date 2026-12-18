package responsesbridge

import (
	"maps"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// The response direction, second half: the Chat Completions pivot into a Responses API response
// (transform_chat_completion_response_to_responses_api_response).

// rbReturnedTool is the tool a name the model calls stands for: a namespace member, or a deferred
// top-level function returned with namespace == name.
type rbReturnedTool struct {
	name      string
	namespace string
}

// ToResponsesResponse translates an Anthropic Messages response body into an OpenAI Responses API
// response body. req is the client's original Responses request body (LiteLLM echoes request
// parameters such as instructions, tools, temperature into the response); requestModel is the
// model name the client sent.
func ToResponsesResponse(resp map[string]any, req map[string]any, requestModel string) (map[string]any, error) {
	resp = pyvalue.CloneObject(resp)
	req = pyvalue.CloneObject(req)
	upstreamModel := pyvalue.TextOr(resp["model"], requestModel)
	var ctx rbResponseContext
	if built, err := rbBuildRequest(req, upstreamModel, rbAnsweredRequest); err == nil {
		ctx = built.rbResponseContext
	}
	result, err := rbFromAnthropicResponse(resp, ctx)
	if err != nil {
		return nil, err
	}
	model := requestModel
	if model == "" {
		model = upstreamModel
	}
	return rbResponseBody(result, req, model), nil
}

// rbResponseBody is transform_chat_completion_response_to_responses_api_response: the Responses
// response for the pivot result.
func rbResponseBody(result *rbChatResult, req map[string]any, model string) map[string]any {
	paused := result.stopReason == "pause_turn"
	status := rbResponsesStatus(result.finishReason, paused)
	var incomplete any
	if !paused {
		switch result.finishReason {
		case "length":
			incomplete = map[string]any{"reason": "max_output_tokens"}
		case "content_filter", "refusal":
			incomplete = map[string]any{"reason": "content_filter"}
		}
	}
	echo := rbEchoedParams(req)
	var reasoning any
	if r, ok := echo["reasoning"].(map[string]any); ok {
		merged := map[string]any{"effort": nil, "summary": nil}
		maps.Copy(merged, r)
		reasoning = merged
	}
	metadata := echo["metadata"]
	if !pyvalue.Truthy(metadata) {
		metadata = map[string]any{}
	}
	parallel := echo["parallel_tool_calls"]
	if parallel == nil {
		parallel = false
	}
	tools := echo["tools"]
	if !pyvalue.Truthy(tools) {
		tools = []any{}
	}
	text := echo["text"]
	if !pyvalue.Truthy(text) {
		text = map[string]any{}
	}
	return map[string]any{
		"id":                   result.id,
		"created_at":           rbNow().Unix(),
		"model":                model,
		"object":               "response",
		"error":                nil,
		"incomplete_details":   incomplete,
		"instructions":         echo["instructions"],
		"metadata":             metadata,
		"output":               rbOutputItems(result, req, status),
		"parallel_tool_calls":  parallel,
		"temperature":          echo["temperature"],
		"tool_choice":          rbResponsesToolChoice(req["tool_choice"]),
		"tools":                tools,
		"top_p":                echo["top_p"],
		"max_output_tokens":    echo["max_output_tokens"],
		"previous_response_id": echo["previous_response_id"],
		"reasoning":            reasoning,
		"status":               status,
		"text":                 text,
		"truncation":           echo["truncation"],
		"usage":                rbResponsesUsage(result.usage),
		"user":                 echo["user"],
		"store":                echo["store"],
	}
}

// rbResponsesStatus is _responses_status_for_choice.
func rbResponsesStatus(finishReason string, paused bool) string {
	if paused {
		return "completed"
	}
	switch finishReason {
	case "length", "content_filter", "refusal":
		return "incomplete"
	}
	return "completed"
}

// rbEchoedParams is _echoable_request_params: the request fields the response echoes, each only
// when it has the type the response declares.
func rbEchoedParams(req map[string]any) map[string]any {
	echo := map[string]any{}
	keep := func(key string, valid bool) {
		if valid {
			echo[key] = req[key]
		}
	}
	isString := func(key string) bool { _, ok := req[key].(string); return ok }
	isBool := func(key string) bool { _, ok := req[key].(bool); return ok }
	isObject := func(key string) bool { _, ok := pyvalue.Object(req[key]); return ok }
	keep("instructions", isString("instructions"))
	keep("metadata", isObject("metadata"))
	keep("parallel_tool_calls", isBool("parallel_tool_calls"))
	keep("temperature", pyvalue.IsNumber(req["temperature"]))
	keep("top_p", pyvalue.IsNumber(req["top_p"]))
	if _, ok := pyvalue.Integer(req["max_output_tokens"]); ok {
		echo["max_output_tokens"] = req["max_output_tokens"]
	}
	keep("previous_response_id", isString("previous_response_id"))
	keep("reasoning", isObject("reasoning"))
	keep("text", isObject("text"))
	keep("truncation", req["truncation"] == "auto" || req["truncation"] == "disabled")
	keep("user", isString("user"))
	keep("store", isBool("store"))
	if list, ok := pyvalue.Array(req["tools"]); ok {
		valid := true
		for _, t := range list {
			_, isObj := pyvalue.Object(t)
			valid = valid && isObj
		}
		keep("tools", valid)
	}
	return echo
}

var rbHostedToolChoiceTypes = map[string]bool{
	"file_search": true, "web_search_preview": true, "computer_use_preview": true, "computer": true,
	"computer_use": true, "web_search_preview_2025_03_11": true, "image_generation": true,
	"code_interpreter": true, "apply_patch": true, "shell": true,
}

// rbResponsesToolChoice is transform_tool_choice_for_responses_api_response: a valid Responses
// tool_choice is echoed, anything else is converted from its Chat Completions form.
func rbResponsesToolChoice(choice any) any {
	switch c := choice.(type) {
	case nil:
		return "auto"
	case string:
		if c == "none" || c == "auto" || c == "required" {
			return c
		}
	case map[string]any:
		choiceType, _ := pyvalue.Text(c["type"])
		name, named := pyvalue.Text(c["name"])
		switch {
		case (choiceType == "function" || choiceType == "custom") && named:
			return map[string]any{"type": choiceType, "name": name}
		case choiceType == "mcp":
			if label, ok := pyvalue.Text(c["server_label"]); ok {
				out := map[string]any{"type": "mcp", "server_label": label}
				if n, ok := c["name"]; ok && (n == nil || named) {
					out["name"] = n
				}
				return out
			}
		case choiceType == "allowed_tools":
			if tools, ok := pyvalue.Array(c["tools"]); ok && (c["mode"] == "auto" || c["mode"] == "required") {
				return map[string]any{"type": "allowed_tools", "mode": c["mode"], "tools": tools}
			}
		case rbHostedToolChoiceTypes[choiceType]:
			return map[string]any{"type": choiceType}
		}
	}
	normalized := rbTransformToolChoice(choice)
	if original, ok := pyvalue.Object(choice); ok && original["type"] == "custom" {
		if m, ok := pyvalue.Object(normalized); ok {
			if fn, ok := pyvalue.Object(m["function"]); ok {
				if name, ok := pyvalue.Text(fn["name"]); ok {
					return map[string]any{"type": "custom", "name": name}
				}
			}
		}
	}
	if m, ok := pyvalue.Object(normalized); ok && m["type"] == "function" {
		if fn, ok := pyvalue.Object(m["function"]); ok {
			if name, ok := pyvalue.Text(fn["name"]); ok {
				return map[string]any{"type": "function", "name": name}
			}
		}
	}
	if s, ok := normalized.(string); ok && (s == "none" || s == "auto" || s == "required") {
		return s
	}
	return "auto"
}

// rbReturnedToolNames is namespace_tool_name_map: for each name the model may call, the namespace
// tool the client gets back. Later sources win: history calls, unambiguous member names, qualified
// member names, deferred top-level functions. Custom tool names are left out.
func rbReturnedToolNames(req map[string]any) map[string]rbReturnedTool {
	tools := rbToolObjects(req["tools"])
	entries := rbNamespaceEntries(tools)
	topLevel := map[string]bool{}
	for _, tool := range tools {
		if tool["type"] == "function" {
			topLevel[pyvalue.TextOr(tool["name"], "")] = true
		}
	}
	names := map[string]rbReturnedTool{}
	items, _ := pyvalue.Array(req["input"])
	for _, it := range items {
		item, _ := pyvalue.Object(it)
		namespace, name := pyvalue.TextOr(item["namespace"], ""), pyvalue.TextOr(item["name"], "")
		if item["type"] != "function_call" || namespace == "" || name == "" || namespace == name {
			continue
		}
		if chat := rbChatMemberName(namespace, name); !topLevel[chat] {
			names[chat] = rbReturnedTool{name, namespace}
		}
	}
	counts := map[string]int{}
	for _, e := range entries {
		counts[e.name]++
	}
	for _, e := range entries {
		if !topLevel[e.name] && counts[e.name] == 1 {
			names[e.name] = rbReturnedTool{e.name, e.namespace}
		}
	}
	for _, e := range entries {
		names[rbChatMemberName(e.namespace, e.name)] = rbReturnedTool{e.name, e.namespace}
	}
	selfNamed := map[string]bool{}
	for _, e := range entries {
		if e.namespace == e.name {
			selfNamed[e.namespace] = true
		}
	}
	for _, tool := range tools {
		name := pyvalue.TextOr(tool["name"], "")
		if tool["type"] == "function" && tool["defer_loading"] == true && name != "" && !selfNamed[name] {
			names[name] = rbReturnedTool{name, name}
		}
	}
	for custom := range rbCustomToolNamesOf(tools) {
		delete(names, custom)
	}
	return names
}

// rbCustomToolNamesOf is extract_custom_tool_names: custom tools, top-level or in a namespace.
func rbCustomToolNamesOf(tools []map[string]any) map[string]bool {
	names := map[string]bool{}
	for _, tool := range tools {
		if tool["type"] == "custom" {
			if name := pyvalue.TextOr(tool["name"], ""); name != "" {
				names[name] = true
			}
		}
		if tool["type"] == "namespace" {
			for _, member := range rbToolObjects(tool["tools"]) {
				if member["type"] == "custom" {
					if name := pyvalue.TextOr(member["name"], ""); name != "" {
						names[name] = true
					}
				}
			}
		}
	}
	return names
}

// rbOutputItems is _transform_chat_completion_choices_to_responses_output.
func rbOutputItems(result *rbChatResult, req map[string]any, status string) []any {
	output := []any{}
	reasoningText := ""
	if result.reasoningContent != nil {
		reasoningText = *result.reasoningContent
	}
	encrypted, hasEncrypted := rbEncodeThinkingBlocks(result.thinkingBlocks)
	if reasoningText != "" || hasEncrypted {
		content := []any{}
		if reasoningText != "" {
			content = append(content, rbOutputText(reasoningText))
		}
		item := map[string]any{
			"type": "reasoning", "id": rbReasoningItemPrefix + rbNewUUID(), "status": status,
			"role": "assistant", "content": content,
		}
		if hasEncrypted {
			item["encrypted_content"] = encrypted
		}
		output = append(output, item)
	}

	claimed := map[string]bool{}
	for _, call := range append(append([]map[string]any{}, result.serverToolCalls...), result.toolCalls...) {
		if id, ok := pyvalue.Text(call["id"]); ok {
			claimed[id] = true
		}
	}
	searchByID := map[string]map[string]any{}
	for _, call := range result.webSearchCalls {
		id := strings.TrimPrefix(pyvalue.TextOr(call["id"], ""), "ws_")
		searchByID[id] = call
		if !claimed[id] {
			output = append(output, call)
		}
	}

	var content []any
	if result.content != nil && (*result.content != "" || result.refusal == "") {
		content = append(content, rbOutputText(*result.content))
	}
	if result.refusal != "" {
		content = append(content, map[string]any{"type": "refusal", "refusal": result.refusal})
	}
	if len(content) > 0 {
		output = append(output, map[string]any{
			"type": "message", "id": "msg_" + rbNewUUID(), "status": status, "role": "assistant", "content": content,
		})
	}

	customNames := rbCustomToolNamesOf(rbToolObjects(req["tools"]))
	returned := rbReturnedToolNames(req)
	serverIDs := map[string]bool{}
	for _, call := range result.serverToolCalls {
		serverIDs[pyvalue.TextOr(call["id"], "")] = true
	}
	for _, call := range append(append([]map[string]any{}, result.serverToolCalls...), result.toolCalls...) {
		function, _ := pyvalue.Object(call["function"])
		name := pyvalue.TextOr(function["name"], "")
		id := pyvalue.TextOr(call["id"], "")
		arguments := rbSerializeToolArguments(function["arguments"])
		if search, ok := searchByID[id]; ok {
			output = append(output, search)
			continue
		}
		if customNames[name] {
			output = append(output, map[string]any{
				"type": "custom_tool_call", "call_id": id, "id": rbToolCallItemID("ctc", id), "name": name,
				"input": rbUnwrapCustomToolArguments(arguments), "status": "completed",
			})
			continue
		}
		if serverIDs[id] {
			continue
		}
		item := map[string]any{
			"type": "function_call", "name": name, "arguments": arguments, "call_id": id,
			"id": rbToolCallItemID("fc", id), "status": "completed",
		}
		if tool, ok := returned[name]; ok {
			item["name"] = tool.name
			if tool.namespace != "" {
				item["namespace"] = tool.namespace
			}
		}
		output = append(output, item)
	}
	return output
}

func rbOutputText(text string) map[string]any {
	return map[string]any{"type": "output_text", "text": text, "annotations": []any{}}
}

// rbToolCallItemID is openai_shaped_tool_call_item_id.
func rbToolCallItemID(prefix, id string) string {
	if id == "" || strings.HasPrefix(id, prefix) {
		return id
	}
	return prefix + "_" + id
}

// rbUnwrapCustomToolArguments is unwrap_custom_tool_arguments: the "content" of the JSON object the
// bridge's function form of a custom tool returns, else the arguments as they are.
func rbUnwrapCustomToolArguments(arguments string) string {
	if arguments == "" || len(arguments) > 1_000_000 {
		return arguments
	}
	if v, err := rbDecodeJSON(arguments); err == nil {
		if m, ok := pyvalue.Object(v); ok {
			if content, ok := m["content"]; ok {
				return pyvalue.PyStr(content)
			}
		}
	}
	return arguments
}
