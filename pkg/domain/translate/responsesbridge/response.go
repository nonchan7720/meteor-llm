package responsesbridge

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/nativeparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// The response direction, second half: the Chat Completions pivot into a Responses API response
// (transform_chat_completion_response_to_responses_api_response).

// returnedTool is the tool a name the model calls stands for: a namespace member, or a deferred
// top-level function returned with namespace == name.
type returnedTool struct {
	name      string
	namespace string
}

// ToResponsesResponse translates an Anthropic Messages response body into an OpenAI Responses API
// response body. req is the client's original Responses request body (LiteLLM echoes request
// parameters such as instructions, tools, temperature into the response); requestModel is the
// model name the client sent, and answered the options the request is built again with.
func ToResponsesResponse(resp map[string]any, req map[string]any, requestModel string, answered translate.RequestOptions) (map[string]any, error) {
	resp = jsonvalue.CloneObject(resp)
	req = jsonvalue.CloneObject(req)
	upstreamModel := jsonvalue.TextOr(resp["model"], requestModel)
	var ctx responseContext
	if built, err := buildRequest(req, upstreamModel, answered); err == nil {
		ctx = built.responseContext
	}
	result, err := fromAnthropicResponse(resp, ctx)
	if err != nil {
		return nil, err
	}
	model := requestModel
	if model == "" {
		model = upstreamModel
	}
	return responseBody(result, req, model), nil
}

// responseBody is transform_chat_completion_response_to_responses_api_response: the Responses
// response for the pivot result.
func responseBody(result *chatResult, req map[string]any, model string) map[string]any {
	paused := result.stopReason == "pause_turn"
	status := responsesStatus(result.finishReason, paused)
	var incomplete any
	if !paused {
		switch result.finishReason {
		case "length":
			incomplete = map[string]any{"reason": "max_output_tokens"}
		case "content_filter", "refusal":
			incomplete = map[string]any{"reason": "content_filter"}
		}
	}
	echo := echoedParams(req)
	var reasoning any
	if r, ok := echo["reasoning"].(map[string]any); ok {
		merged := map[string]any{"effort": nil, "summary": nil}
		maps.Copy(merged, r)
		reasoning = merged
	}
	metadata := echo["metadata"]
	if !jsonvalue.Truthy(metadata) {
		metadata = map[string]any{}
	}
	parallel := echo["parallel_tool_calls"]
	if parallel == nil {
		parallel = false
	}
	tools := echo["tools"]
	if !jsonvalue.Truthy(tools) {
		tools = []any{}
	}
	text := echo["text"]
	if !jsonvalue.Truthy(text) {
		text = map[string]any{}
	}
	return map[string]any{
		"id":                   result.id,
		"created_at":           now().Unix(),
		"model":                model,
		"object":               "response",
		"error":                nil,
		"incomplete_details":   incomplete,
		"instructions":         echo["instructions"],
		"metadata":             metadata,
		"output":               outputItems(result, req, status),
		"parallel_tool_calls":  parallel,
		"temperature":          echo["temperature"],
		"tool_choice":          responsesToolChoice(req["tool_choice"]),
		"tools":                tools,
		"top_p":                echo["top_p"],
		"max_output_tokens":    echo["max_output_tokens"],
		"previous_response_id": echo["previous_response_id"],
		"reasoning":            reasoning,
		"status":               status,
		"text":                 text,
		"truncation":           echo["truncation"],
		"usage":                responsesUsage(result.usage),
		"user":                 echo["user"],
		"store":                echo["store"],
	}
}

// responsesStatus is _responses_status_for_choice.
func responsesStatus(finishReason string, paused bool) string {
	if paused {
		return "completed"
	}
	switch finishReason {
	case "length", "content_filter", "refusal":
		return "incomplete"
	}
	return "completed"
}

// echoedParams is _echoable_request_params: the request fields the response echoes, each only
// when it has the type the response declares.
func echoedParams(req map[string]any) map[string]any {
	echo := map[string]any{}
	keep := func(key string, valid bool) {
		if valid {
			echo[key] = req[key]
		}
	}
	isString := func(key string) bool { _, ok := req[key].(string); return ok }
	isBool := func(key string) bool { _, ok := req[key].(bool); return ok }
	isObject := func(key string) bool { _, ok := jsonvalue.Object(req[key]); return ok }
	keep("instructions", isString("instructions"))
	if metadata, ok := jsonvalue.Object(req["metadata"]); ok {
		// the metadata of the request litellm.responses() bridged: what OpenAI takes of it
		echo["metadata"] = nativeparams.OpenAIMetadata(metadata, nil)
	}
	keep("parallel_tool_calls", isBool("parallel_tool_calls"))
	keep("temperature", jsonvalue.IsNumber(req["temperature"]))
	keep("top_p", jsonvalue.IsNumber(req["top_p"]))
	if _, ok := jsonvalue.Integer(req["max_output_tokens"]); ok {
		echo["max_output_tokens"] = req["max_output_tokens"]
	}
	keep("previous_response_id", isString("previous_response_id"))
	keep("reasoning", isObject("reasoning"))
	keep("text", isObject("text"))
	keep("truncation", req["truncation"] == "auto" || req["truncation"] == "disabled")
	keep("user", isString("user"))
	keep("store", isBool("store"))
	if list, ok := jsonvalue.Array(req["tools"]); ok {
		valid := true
		for _, t := range list {
			_, isObj := jsonvalue.Object(t)
			valid = valid && isObj
		}
		keep("tools", valid)
	}
	return echo
}

var hostedToolChoiceTypes = map[string]bool{
	"file_search": true, "web_search_preview": true, "computer_use_preview": true, "computer": true,
	"computer_use": true, "web_search_preview_2025_03_11": true, "image_generation": true,
	"code_interpreter": true, "apply_patch": true, "shell": true,
}

// responsesToolChoice is transform_tool_choice_for_responses_api_response: a valid Responses
// tool_choice is echoed, anything else is converted from its Chat Completions form.
func responsesToolChoice(choice any) any {
	switch c := choice.(type) {
	case nil:
		return "auto"
	case string:
		if c == "none" || c == "auto" || c == "required" {
			return c
		}
	case map[string]any:
		choiceType, _ := jsonvalue.Text(c["type"])
		name, named := jsonvalue.Text(c["name"])
		switch {
		case (choiceType == "function" || choiceType == "custom") && named:
			return map[string]any{"type": choiceType, "name": name}
		case choiceType == "mcp":
			if label, ok := jsonvalue.Text(c["server_label"]); ok {
				out := map[string]any{"type": "mcp", "server_label": label}
				if n, ok := c["name"]; ok && (n == nil || named) {
					out["name"] = n
				}
				return out
			}
		case choiceType == "allowed_tools":
			if tools, ok := jsonvalue.Array(c["tools"]); ok && (c["mode"] == "auto" || c["mode"] == "required") {
				return map[string]any{"type": "allowed_tools", "mode": c["mode"], "tools": tools}
			}
		case hostedToolChoiceTypes[choiceType]:
			return map[string]any{"type": choiceType}
		}
	}
	normalized := transformToolChoice(choice)
	if original, ok := jsonvalue.Object(choice); ok && original["type"] == "custom" {
		if m, ok := jsonvalue.Object(normalized); ok {
			if fn, ok := jsonvalue.Object(m["function"]); ok {
				if name, ok := jsonvalue.Text(fn["name"]); ok {
					return map[string]any{"type": "custom", "name": name}
				}
			}
		}
	}
	if m, ok := jsonvalue.Object(normalized); ok && m["type"] == "function" {
		if fn, ok := jsonvalue.Object(m["function"]); ok {
			if name, ok := jsonvalue.Text(fn["name"]); ok {
				return map[string]any{"type": "function", "name": name}
			}
		}
	}
	if s, ok := normalized.(string); ok && (s == "none" || s == "auto" || s == "required") {
		return s
	}
	return "auto"
}

// returnedToolNames is namespace_tool_name_map: for each name the model may call, the namespace
// tool the client gets back. Later sources win: history calls, unambiguous member names, qualified
// member names, deferred top-level functions. Custom tool names are left out.
func returnedToolNames(req map[string]any) map[string]returnedTool {
	tools := toolObjects(req["tools"])
	entries := namespaceEntries(tools)
	topLevel := map[string]bool{}
	for _, tool := range tools {
		if tool["type"] == "function" {
			topLevel[jsonvalue.TextOr(tool["name"], "")] = true
		}
	}
	names := map[string]returnedTool{}
	items, _ := jsonvalue.Array(req["input"])
	for _, it := range items {
		item, _ := jsonvalue.Object(it)
		namespace, name := jsonvalue.TextOr(item["namespace"], ""), jsonvalue.TextOr(item["name"], "")
		if item["type"] != "function_call" || namespace == "" || name == "" || namespace == name {
			continue
		}
		if chat := chatMemberName(namespace, name); !topLevel[chat] {
			names[chat] = returnedTool{name, namespace}
		}
	}
	counts := map[string]int{}
	for _, e := range entries {
		counts[e.name]++
	}
	for _, e := range entries {
		if !topLevel[e.name] && counts[e.name] == 1 {
			names[e.name] = returnedTool{e.name, e.namespace}
		}
	}
	for _, e := range entries {
		names[chatMemberName(e.namespace, e.name)] = returnedTool{e.name, e.namespace}
	}
	selfNamed := map[string]bool{}
	for _, e := range entries {
		if e.namespace == e.name {
			selfNamed[e.namespace] = true
		}
	}
	for _, tool := range tools {
		name := jsonvalue.TextOr(tool["name"], "")
		if tool["type"] == "function" && tool["defer_loading"] == true && name != "" && !selfNamed[name] {
			names[name] = returnedTool{name, name}
		}
	}
	for custom := range customToolNamesOf(tools) {
		delete(names, custom)
	}
	return names
}

// customToolNamesOf is extract_custom_tool_names: custom tools, top-level or in a namespace.
func customToolNamesOf(tools []map[string]any) map[string]bool {
	names := map[string]bool{}
	for _, tool := range tools {
		if tool["type"] == "custom" {
			if name := jsonvalue.TextOr(tool["name"], ""); name != "" {
				names[name] = true
			}
		}
		if tool["type"] == "namespace" {
			for _, member := range toolObjects(tool["tools"]) {
				if member["type"] == "custom" {
					if name := jsonvalue.TextOr(member["name"], ""); name != "" {
						names[name] = true
					}
				}
			}
		}
	}
	return names
}

// outputItems is _transform_chat_completion_choices_to_responses_output.
func outputItems(result *chatResult, req map[string]any, status string) []any {
	output := []any{}
	reasoningText := ""
	if result.reasoningContent != nil {
		reasoningText = *result.reasoningContent
	}
	encrypted, hasEncrypted := encodeThinkingBlocks(result.thinkingBlocks)
	if reasoningText != "" || hasEncrypted {
		content := []any{}
		if reasoningText != "" {
			content = append(content, outputText(reasoningText))
		}
		item := map[string]any{
			"type": "reasoning", "id": reasoningItemPrefix + newUUID(), "status": status,
			"role": "assistant", "content": content,
		}
		if hasEncrypted {
			item["encrypted_content"] = encrypted
		}
		output = append(output, item)
	}

	claimed := map[string]bool{}
	for _, call := range append(append([]map[string]any{}, result.serverToolCalls...), result.toolCalls...) {
		if id, ok := jsonvalue.Text(call["id"]); ok {
			claimed[id] = true
		}
	}
	searchByID := map[string]map[string]any{}
	for _, call := range result.webSearchCalls {
		id := strings.TrimPrefix(jsonvalue.TextOr(call["id"], ""), "ws_")
		searchByID[id] = call
		if !claimed[id] {
			output = append(output, call)
		}
	}

	var content []any
	if result.content != nil && (*result.content != "" || result.refusal == "") {
		content = append(content, outputText(*result.content))
	}
	if result.refusal != "" {
		content = append(content, map[string]any{"type": "refusal", "refusal": result.refusal})
	}
	if len(content) > 0 {
		output = append(output, map[string]any{
			"type": "message", "id": "msg_" + newUUID(), "status": status, "role": "assistant", "content": content,
		})
	}

	customNames := customToolNamesOf(toolObjects(req["tools"]))
	returned := returnedToolNames(req)
	serverIDs := map[string]bool{}
	for _, call := range result.serverToolCalls {
		serverIDs[jsonvalue.TextOr(call["id"], "")] = true
	}
	for _, call := range append(append([]map[string]any{}, result.serverToolCalls...), result.toolCalls...) {
		function, _ := jsonvalue.Object(call["function"])
		name := jsonvalue.TextOr(function["name"], "")
		id := jsonvalue.TextOr(call["id"], "")
		arguments := serializeToolArguments(function["arguments"])
		if search, ok := searchByID[id]; ok {
			output = append(output, search)
			continue
		}
		if customNames[name] {
			output = append(output, map[string]any{
				"type": "custom_tool_call", "call_id": id, "id": toolCallItemID("ctc", id), "name": name,
				"input": unwrapCustomToolArguments(arguments), "status": "completed",
			})
			continue
		}
		if serverIDs[id] {
			continue
		}
		item := map[string]any{
			"type": "function_call", "name": name, "arguments": arguments, "call_id": id,
			"id": toolCallItemID("fc", id), "status": "completed",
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

func outputText(text string) map[string]any {
	return map[string]any{"type": "output_text", "text": text, "annotations": []any{}}
}

// toolCallItemID is openai_shaped_tool_call_item_id.
func toolCallItemID(prefix, id string) string {
	if id == "" || strings.HasPrefix(id, prefix) {
		return id
	}
	return prefix + "_" + id
}

// unwrapCustomToolArguments is unwrap_custom_tool_arguments: the "content" of the JSON object the
// bridge's function form of a custom tool returns, else the arguments as they are.
func unwrapCustomToolArguments(arguments string) string {
	if arguments == "" || len(arguments) > 1_000_000 {
		return arguments
	}
	if v, err := decodeJSON(arguments); err == nil {
		if m, ok := jsonvalue.Object(v); ok {
			if content, ok := m["content"]; ok {
				return pytext.Str(content)
			}
		}
	}
	return arguments
}

// WithDeclaredTools gives the tools of a response that is not streamed as LiteLLM's ResponsesAPIResponse does:
// read as the tools the OpenAI SDK declares, so with null for each field they leave out, or all as they are when
// one of them is no tool the SDK knows. A stream's events have no nulls.
func WithDeclaredTools(response map[string]any) map[string]any {
	if tools, ok := either(listOf(declaredTool), listOf(declaredCall))(response["tools"]); ok {
		response["tools"] = tools
	}
	return response
}

// shape reads a value as a type the SDK declares, with null for the fields it leaves out; ok is false for a
// value of another type.
type shape func(v any) (declared any, ok bool)

type fields map[string]shape

var (
	textShape   shape = func(v any) (any, bool) { _, ok := v.(string); return v, ok }
	boolShape   shape = func(v any) (any, bool) { _, ok := v.(bool); return v, ok }
	numberShape shape = func(v any) (any, bool) { return asFloat(v), jsonvalue.IsNumber(v) }
	intShape    shape = func(v any) (any, bool) { return v, jsonvalue.IsInt(v) }
	mapShape    shape = func(v any) (any, bool) { _, ok := jsonvalue.Object(v); return v, ok }
	anyShape    shape = func(v any) (any, bool) { return v, true }
	textsShape        = listOf(textShape)
)

func oneOf(names ...string) shape {
	return func(v any) (any, bool) { s, ok := v.(string); return v, ok && slices.Contains(names, s) }
}

func listOf(item shape) shape {
	return func(v any) (any, bool) {
		list, ok := jsonvalue.Array(v)
		if !ok {
			return nil, false
		}
		out := make([]any, len(list))
		for i, e := range list {
			if out[i], ok = item(e); !ok {
				return nil, false
			}
		}
		return out, true
	}
}

// either is the first of the shapes v has.
func either(shapes ...shape) shape {
	return func(v any) (any, bool) {
		for _, s := range shapes {
			if declared, ok := s(v); ok {
				return declared, true
			}
		}
		return nil, false
	}
}

// object is an SDK model: the fields it needs and those that may be null or left out. Fields it does not
// declare stay as they are.
func object(needed, nullable fields) shape {
	return func(v any) (any, bool) {
		m, ok := jsonvalue.Object(v)
		if !ok {
			return nil, false
		}
		out := maps.Clone(m)
		for k, s := range needed {
			if out[k], ok = s(m[k]); !ok {
				return nil, false
			}
		}
		for k, s := range nullable {
			if out[k] = nil; m[k] == nil {
				continue
			}
			if out[k], ok = s(m[k]); !ok {
				return nil, false
			}
		}
		return out, true
	}
}

var (
	contextSize = oneOf("low", "medium", "high")
	memoryLimit = oneOf("1g", "4g", "16g", "64g")
	place       = fields{"city": textShape, "country": textShape, "region": textShape, "timezone": textShape}

	networkPolicy = either(
		object(fields{"type": oneOf("disabled")}, nil),
		object(fields{"type": oneOf("allowlist"), "allowed_domains": textsShape},
			fields{"domain_secrets": listOf(object(fields{"domain": textShape, "name": textShape, "value": textShape}, nil))}),
	)
	container = fields{"file_ids": textsShape, "memory_limit": memoryLimit, "network_policy": networkPolicy}
	skill     = either(
		object(fields{"type": oneOf("skill_reference"), "skill_id": textShape}, fields{"version": textShape}),
		object(fields{"type": oneOf("inline"), "description": textShape, "name": textShape, "source": object(
			fields{"type": oneOf("base64"), "data": textShape, "media_type": oneOf("application/zip")}, nil)}, nil),
	)

	customTool = object(fields{"type": oneOf("custom"), "name": textShape}, fields{
		"defer_loading": boolShape, "description": textShape, "format": either(
			object(fields{"type": oneOf("text")}, nil),
			object(fields{"type": oneOf("grammar"), "definition": textShape, "syntax": oneOf("lark", "regex")}, nil),
		),
	})
	functionTool = func(parameters shape) shape {
		return object(fields{"type": oneOf("function"), "name": textShape},
			fields{"parameters": parameters, "strict": boolShape, "defer_loading": boolShape, "description": textShape})
	}
	mcpFilter        = object(nil, fields{"read_only": boolShape, "tool_names": textsShape})
	comparisonFilter = object(fields{"key": textShape, "type": oneOf("eq", "ne", "gt", "gte", "lt", "lte", "in", "nin"),
		"value": either(textShape, numberShape, boolShape, listOf(either(textShape, numberShape)))}, nil)

	// declaredTool is openai.types.responses.Tool, of the SDK LiteLLM's image has
	declaredTool = either(
		functionTool(mapShape),
		customTool,
		object(fields{"type": oneOf("namespace"), "name": textShape, "description": textShape,
			"tools": listOf(either(functionTool(anyShape), customTool))}, nil),
		object(fields{"type": oneOf("web_search", "web_search_2025_08_26")}, fields{
			"filters": object(nil, fields{"allowed_domains": textsShape}), "search_context_size": contextSize,
			"user_location": object(nil, withField(place, "type", oneOf("approximate"))),
		}),
		object(fields{"type": oneOf("web_search_preview", "web_search_preview_2025_03_11")}, fields{
			"search_content_types": listOf(oneOf("text", "image")), "search_context_size": contextSize,
			"user_location": object(fields{"type": oneOf("approximate")}, place),
		}),
		object(fields{"type": oneOf("file_search"), "vector_store_ids": textsShape}, fields{
			"filters": either(comparisonFilter,
				object(fields{"type": oneOf("and", "or"), "filters": listOf(either(comparisonFilter, anyShape))}, nil)),
			"max_num_results": intShape,
			"ranking_options": object(nil, fields{
				"hybrid_search": object(fields{"embedding_weight": numberShape, "text_weight": numberShape}, nil),
				"ranker":        oneOf("auto", "default-2024-11-15"), "score_threshold": numberShape,
			}),
		}),
		object(fields{"type": oneOf("mcp"), "server_label": textShape}, fields{
			"allowed_tools": either(textsShape, mcpFilter), "authorization": textShape,
			"connector_id": oneOf("connector_dropbox", "connector_gmail", "connector_googlecalendar", "connector_googledrive",
				"connector_microsoftteams", "connector_outlookcalendar", "connector_outlookemail", "connector_sharepoint"),
			"defer_loading": boolShape, "headers": textMapShape,
			"require_approval":   either(object(nil, fields{"always": mcpFilter, "never": mcpFilter}), oneOf("always", "never")),
			"server_description": textShape, "server_url": textShape,
		}),
		object(fields{"type": oneOf("code_interpreter"), "container": either(textShape, object(fields{"type": oneOf("auto")}, container))}, nil),
		object(fields{"type": oneOf("image_generation")}, fields{
			"action": oneOf("generate", "edit", "auto"), "background": oneOf("transparent", "opaque", "auto"),
			"input_fidelity": oneOf("high", "low"), "input_image_mask": object(nil, fields{"file_id": textShape, "image_url": textShape}),
			"model": textShape, "moderation": oneOf("auto", "low"), "output_compression": intShape,
			"output_format": oneOf("png", "webp", "jpeg"), "partial_images": intShape,
			"quality": oneOf("low", "medium", "high", "auto"), "size": oneOf("1024x1024", "1024x1536", "1536x1024", "auto"),
		}),
		object(fields{"type": oneOf("shell")}, fields{"environment": either(
			object(fields{"type": oneOf("container_auto")}, withField(container, "skills", listOf(skill))),
			object(fields{"type": oneOf("local")},
				fields{"skills": listOf(object(fields{"description": textShape, "name": textShape, "path": textShape}, nil))}),
			object(fields{"type": oneOf("container_reference"), "container_id": textShape}, nil),
		)}),
		object(fields{"type": oneOf("tool_search")},
			fields{"description": textShape, "execution": oneOf("server", "client"), "parameters": anyShape}),
		object(fields{"type": oneOf("computer_use_preview"), "display_height": intShape, "display_width": intShape,
			"environment": oneOf("windows", "mac", "linux", "ubuntu", "browser")}, nil),
		object(fields{"type": oneOf("computer", "local_shell", "apply_patch")}, nil),
	)
	// declaredCall is ResponseFunctionToolCall, which LiteLLM lets the tools be as well
	declaredCall = object(fields{"type": oneOf("function_call"), "arguments": textShape, "call_id": textShape, "name": textShape},
		fields{"id": textShape, "namespace": textShape, "status": oneOf("in_progress", "completed", "incomplete")})
)

// asFloat is a number as a field declared a float prints it: 1 as 1.0.
func asFloat(v any) any {
	if n, ok := v.(json.Number); ok && jsonvalue.IsInt(n) {
		return n + ".0"
	}
	return v
}

var textMapShape shape = func(v any) (any, bool) {
	m, ok := jsonvalue.Object(v)
	for _, e := range m {
		if _, isText := e.(string); !isText {
			return nil, false
		}
	}
	return v, ok
}

func withField(of fields, name string, s shape) fields {
	of = maps.Clone(of)
	of[name] = s
	return of
}
