package responsesbridge

import (
	"maps"
	"regexp"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// The request direction: a Responses API request body into an Anthropic Messages request body.

var rbAnthropicToolNameInvalidChars = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// ToAnthropicRequest translates an OpenAI Responses API request body into an Anthropic Messages
// request body for the upstream model `model`. `stream` is left out: the caller
// sets it for the upstream call.
func ToAnthropicRequest(body map[string]any, model string, opts translate.RequestOptions) (map[string]any, error) {
	built, err := rbBuildRequest(body, model, opts)
	if err != nil {
		return nil, err
	}
	return built.body, nil
}

// rbAnsweredRequest are the options a request that was answered is rebuilt with, to read its
// response: dropping parameters changes only requests that are refused otherwise, so they rebuild
// every request that was sent as it was sent.
var rbAnsweredRequest = translate.RequestOptions{DropParams: true}

// rbBuiltRequest is the Anthropic request body with what the response conversion needs to know.
type rbBuiltRequest struct {
	body map[string]any
	rbResponseContext
}

func rbBuildRequest(body map[string]any, model string, opts translate.RequestOptions) (*rbBuiltRequest, error) {
	req := pyvalue.CloneObject(body)
	if pyvalue.Truthy(req["previous_response_id"]) {
		return nil, rbExcluded("previous_response_id", "previous_response_id")
	}
	if pyvalue.Truthy(req["context_management"]) {
		return nil, rbExcluded("context_management", "context_management")
	}
	if err := rbCheckMessageRoles(req["input"]); err != nil {
		return nil, err
	}
	plan, err := rbPlanTools(req["tools"])
	if err != nil {
		return nil, err
	}
	messages, err := rbInputToMessages(req, plan)
	if err != nil {
		return nil, err
	}
	chat := rbChatParams(req, plan)
	optional, err := rbMapAnthropicParams(model, chat, opts)
	if err != nil {
		return nil, err
	}
	return rbAnthropicBody(model, rbDeveloperAsSystem(messages), optional)
}

// rbChatParams builds the Chat Completions parameters of the pivot request
// (transform_responses_api_request_to_chat_completion_request); nil values are left out.
func rbChatParams(req map[string]any, plan *rbToolPlan) map[string]any {
	chat := map[string]any{
		"top_p":             req["top_p"],
		"user":              req["user"],
		"temperature":       req["temperature"],
		"max_tokens":        req["max_output_tokens"],
		"service_tier":      req["service_tier"],
		"safety_identifier": req["safety_identifier"],
		"response_format":   rbTextFormatToResponseFormat(req["text"]),
		"reasoning_effort":  rbReasoningEffort(req["reasoning"]),
	}
	if text, ok := pyvalue.Object(req["text"]); ok {
		if verbosity, ok := pyvalue.Text(text["verbosity"]); ok {
			chat["verbosity"] = verbosity
		}
	}
	if plan.webSearchOptions != nil {
		chat["web_search_options"] = plan.webSearchOptions
	}
	if len(plan.chatTools) > 0 {
		tools := make([]any, len(plan.chatTools))
		for i, t := range plan.chatTools {
			tools[i] = t
		}
		chat["tools"] = tools
		chat["tool_choice"] = plan.rbChatToolChoice(req["tool_choice"])
		chat["parallel_tool_calls"] = req["parallel_tool_calls"]
	}
	for k, v := range chat {
		if v == nil {
			delete(chat, k)
		}
	}
	return chat
}

// rbTextFormatToResponseFormat is transform_text_format_to_response_format.
func rbTextFormatToResponseFormat(text any) any {
	params, ok := pyvalue.Object(text)
	if !ok {
		return nil
	}
	format, ok := pyvalue.Object(params["format"])
	if !ok || len(format) == 0 {
		return nil
	}
	switch format["type"] {
	case "json_schema":
		schema := map[string]any{"name": "response_schema", "schema": map[string]any{}, "strict": false}
		for _, k := range []string{"name", "schema", "strict"} {
			if v, present := format[k]; present {
				schema[k] = v
			}
		}
		return map[string]any{"type": "json_schema", "json_schema": schema}
	case "json_object":
		return map[string]any{"type": "json_object"}
	}
	return nil
}

// rbReasoningEffort is the effort half of _transform_reasoning_for_chat_completion. The summary has
// no Anthropic form and is not sent.
func rbReasoningEffort(reasoning any) any {
	switch r := reasoning.(type) {
	case string:
		if r != "" {
			return r
		}
	case map[string]any:
		if len(r) > 0 {
			return r["effort"]
		}
	}
	return nil
}

// rbDeveloperAsSystem is map_developer_role_to_system_role.
func rbDeveloperAsSystem(messages []map[string]any) []map[string]any {
	out := make([]map[string]any, len(messages))
	for i, msg := range messages {
		if msg["role"] == "developer" {
			msg = map[string]any{"role": "system", "content": msg["content"]}
		}
		out[i] = msg
	}
	return out
}

// rbAnthropicBody is AnthropicConfig.transform_request.
func rbAnthropicBody(model string, messages []map[string]any, optional map[string]any) (*rbBuiltRequest, error) {
	built := &rbBuiltRequest{}
	built.jsonMode = optional[rbJSONModeKey] == true
	delete(optional, rbJSONModeKey)
	if _, has := optional["tools"]; !has && rbHasToolCalls(messages) {
		dummy, err := rbMapChatTool(map[string]any{"type": "function", "function": map[string]any{
			"name":        "dummy_tool",
			"description": "This is a dummy tool call",
			"parameters":  map[string]any{"type": "object", "properties": map[string]any{}},
		}})
		if err != nil {
			return nil, err
		}
		optional["tools"] = []any{dummy}
	}
	forward := rbSanitizeToolNamesInRequest(optional)
	messages = rbRewriteToolNames(messages, forward)
	built.reverseToolNames = map[string]string{}
	for original, sanitized := range forward {
		built.reverseToolNames[sanitized] = original
	}

	leading, rest := rbLeadingSystemRun(messages)
	if system := rbTopLevelSystem(leading); len(system) > 0 {
		optional["system"] = system
	}
	conversation := rbPlaceMidConversationSystem(rest, rbSupports(model, "supports_mid_conversation_system"))
	anthropicMessages, err := rbAnthropicMessages(conversation)
	if err != nil {
		return nil, err
	}
	rbAddCodeExecutionTool(optional, anthropicMessages)
	if _, has := optional["max_tokens"]; !has {
		optional["max_tokens"] = int64(rbMaxOutputTokens(model))
	}
	if metadata, ok := pyvalue.Object(optional["metadata"]); ok {
		if userID := metadata["user_id"]; userID != nil {
			optional["metadata"] = map[string]any{"user_id": userID}
		} else {
			delete(optional, "metadata")
		}
	}
	if err := rbValidateOutputConfig(model, optional); err != nil {
		return nil, err
	}
	tools, _ := pyvalue.Array(optional["tools"])
	for _, t := range tools {
		if tool, ok := pyvalue.Object(t); ok && tool["name"] == rbResponseFormatToolName {
			built.answerSchema = rbNewAnswerSchema(tool["input_schema"])
			break
		}
	}
	built.body = map[string]any{"model": model, "messages": anthropicMessages}
	maps.Copy(built.body, optional)
	return built, nil
}

func rbHasToolCalls(messages []map[string]any) bool {
	for _, msg := range messages {
		if msg["tool_calls"] != nil {
			return true
		}
	}
	return false
}

// rbAddCodeExecutionTool is add_code_execution_tool: a container_upload block needs the code
// execution tool. As in LiteLLM, the tool is only stored when the request already had tools.
func rbAddCodeExecutionTool(optional map[string]any, messages []any) {
	uploads := false
	for _, m := range messages {
		msg, _ := pyvalue.Object(m)
		blocks, _ := pyvalue.Array(msg["content"])
		for _, b := range blocks {
			if block, ok := pyvalue.Object(b); ok && block["type"] == "container_upload" {
				uploads = true
			}
		}
	}
	if !uploads {
		return
	}
	tools, _ := pyvalue.Array(optional["tools"])
	for _, t := range tools {
		tool, _ := pyvalue.Object(t)
		if toolType, ok := pyvalue.Text(tool["type"]); ok && len(toolType) >= 14 && toolType[:14] == "code_execution" {
			return
		}
	}
	tools = append(append([]any{}, tools...), map[string]any{"name": "code_execution", "type": "code_execution_20250522"})
	if len(tools) > 1 {
		optional["tools"] = tools
	}
}

// rbValidateOutputConfig is _apply_output_config's effort checks.
func rbValidateOutputConfig(model string, optional map[string]any) error {
	config, ok := pyvalue.Object(optional["output_config"])
	if !ok || len(config) == 0 {
		return nil
	}
	effort := config["effort"]
	switch effort {
	case nil, "high", "medium", "low", "xhigh", "max":
	default:
		return rbInvalidRequest("Invalid effort value: "+pyvalue.PyRepr(effort)+
			". Must be one of: 'high', 'medium', 'low', 'xhigh', 'max'", "reasoning.effort")
	}
	if effort == "max" && !rbIsAdaptiveThinkingModel(model) && !rbSupports(model, "supports_max_reasoning_effort") {
		return rbInvalidRequest("effort='max' is not supported by this model. Got model: "+model, "reasoning.effort")
	}
	if effort == "xhigh" && !rbSupports(model, "supports_xhigh_reasoning_effort") {
		return rbInvalidRequest("effort='xhigh' is not supported by this model. Got model: "+model, "reasoning.effort")
	}
	return nil
}

// rbBasicSanitizeToolName replaces characters Anthropic rejects and caps the length at 128.
func rbBasicSanitizeToolName(name string) string {
	s := rbAnthropicToolNameInvalidChars.ReplaceAllString(name, "_")
	if len(s) > rbToolNameMaxLength {
		s = s[:rbToolNameMaxLength]
	}
	return s
}

// rbToolNameMaps is build_anthropic_tool_name_maps: names already valid keep their slot, the others
// are sanitized and get a numeric suffix on collision. forward holds only rewritten names.
func rbToolNameMaps(names []string) (forward, reverse map[string]string) {
	forward, reverse = map[string]string{}, map[string]string{}
	used := map[string]bool{}
	for _, name := range names {
		if name != "" && rbBasicSanitizeToolName(name) == name {
			used[name] = true
		}
	}
	for _, name := range names {
		candidate := rbBasicSanitizeToolName(name)
		if name == "" || candidate == name {
			continue
		}
		if _, done := forward[name]; done {
			continue
		}
		unique := candidate
		for n := 2; used[unique]; n++ {
			suffix := "_" + pyvalue.PyStr(int64(n))
			head := candidate
			if limit := rbToolNameMaxLength - len(suffix); len(head) > limit {
				head = head[:limit]
			}
			unique = head + suffix
		}
		forward[name] = unique
		used[unique] = true
	}
	for k, v := range forward {
		reverse[v] = k
	}
	return forward, reverse
}

// rbCustomToolNames lists the names of the Anthropic custom (function) tools in order.
func rbCustomToolNames(tools []any) []string {
	var names []string
	for _, t := range tools {
		tool, _ := pyvalue.Object(t)
		if name, ok := pyvalue.Text(tool["name"]); ok && name != "" && tool["type"] == "custom" {
			names = append(names, name)
		}
	}
	return names
}

// rbSanitizeToolNamesInRequest is _sanitize_tool_names_in_request: it rewrites the tools and a named
// tool_choice in place and returns the forward map.
func rbSanitizeToolNamesInRequest(optional map[string]any) map[string]string {
	tools, _ := pyvalue.Array(optional["tools"])
	forward, _ := rbToolNameMaps(rbCustomToolNames(tools))
	if len(forward) == 0 {
		return nil
	}
	renamed := make([]any, len(tools))
	for i, t := range tools {
		renamed[i] = t
		tool, _ := pyvalue.Object(t)
		if name, ok := pyvalue.Text(tool["name"]); ok && tool["type"] == "custom" {
			if mapped, ok := forward[name]; ok {
				tool = pyvalue.CloneObject(tool)
				tool["name"] = mapped
				renamed[i] = tool
			}
		}
	}
	optional["tools"] = renamed
	if choice, ok := pyvalue.Object(optional["tool_choice"]); ok && choice["type"] == "tool" {
		if name, ok := pyvalue.Text(choice["name"]); ok {
			if mapped, ok := forward[name]; ok {
				choice = pyvalue.CloneObject(choice)
				choice["name"] = mapped
				optional["tool_choice"] = choice
			}
		}
	}
	return forward
}

// rbRewriteToolNames is _rewrite_tool_names_in_messages for the history's tool calls.
func rbRewriteToolNames(messages []map[string]any, forward map[string]string) []map[string]any {
	if len(forward) == 0 {
		return messages
	}
	out := make([]map[string]any, len(messages))
	for i, msg := range messages {
		out[i] = msg
		calls, ok := pyvalue.Array(msg["tool_calls"])
		if !ok {
			continue
		}
		renamed := make([]any, len(calls))
		for j, c := range calls {
			renamed[j] = c
			call, _ := pyvalue.Object(c)
			function, _ := pyvalue.Object(call["function"])
			if name, ok := pyvalue.Text(function["name"]); ok {
				if mapped, ok := forward[name]; ok {
					function = pyvalue.CloneObject(function)
					function["name"] = mapped
					call = pyvalue.CloneObject(call)
					call["function"] = function
					renamed[j] = call
				}
			}
		}
		msg = pyvalue.CloneObject(msg)
		msg["tool_calls"] = renamed
		out[i] = msg
	}
	return out
}
