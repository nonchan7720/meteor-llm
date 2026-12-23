package responsesbridge

import (
	"encoding/json"
	"maps"
	"math/big"
	"regexp"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// The request direction: a Responses API request body into an Anthropic Messages request body.

var anthropicToolNameInvalidChars = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// ToAnthropicRequest translates an OpenAI Responses API request body into an Anthropic Messages
// request body for the upstream model `model`. `stream` is left out: the caller
// sets it for the upstream call.
func ToAnthropicRequest(body map[string]any, model string, opts translate.RequestOptions) (map[string]any, error) {
	built, err := buildRequest(body, model, opts)
	if err != nil {
		return nil, err
	}
	return built.body, nil
}

// answeredRequest are the options a request that was answered is rebuilt with, to read its
// response: dropping parameters changes only requests that are refused otherwise, so they rebuild
// every request that was sent as it was sent.
var answeredRequest = translate.RequestOptions{DropParams: true}

// builtRequest is the Anthropic request body with what the response conversion needs to know.
type builtRequest struct {
	body map[string]any
	responseContext
}

func buildRequest(body map[string]any, model string, opts translate.RequestOptions) (*builtRequest, error) {
	req := jsonvalue.CloneObject(body)
	kwargs, err := bridgedKwargs(req, "anthropic", model, opts.DropParams)
	if err != nil {
		return nil, err
	}
	if jsonvalue.Truthy(req["previous_response_id"]) {
		return nil, excluded("previous_response_id", "previous_response_id")
	}
	if jsonvalue.Truthy(req["context_management"]) {
		return nil, excluded("context_management", "context_management")
	}
	if err := checkMessageRoles(req["input"]); err != nil {
		return nil, err
	}
	plan, err := planTools(req["tools"])
	if err != nil {
		return nil, err
	}
	messages, err := inputToMessages(req, plan)
	if err != nil {
		return nil, err
	}
	// litellm.completion gets the **kwargs with the translated parameters over them: the OpenAI
	// parameters among them are mapped, the others passed on as they are
	// (add_provider_specific_params_to_optional_params)
	chat := kwargs
	maps.Copy(chat, chatParams(req, plan))
	optional, err := mapAnthropicParams(model, chat, opts)
	if err != nil {
		return nil, err
	}
	maps.Copy(optional, chatparams.ProviderSpecific(chat))
	built, err := anthropicBody(model, developerAsSystem(messages), optional)
	if err != nil {
		return nil, err
	}
	extra, err := admittedExtraBody(req["extra_body"], built.body, opts.DropParams)
	if err != nil {
		return nil, err
	}
	maps.Copy(built.body, extra)
	return built, nil
}

// chatParams builds the Chat Completions parameters of the pivot request
// (transform_responses_api_request_to_chat_completion_request); nil values are left out.
func chatParams(req map[string]any, plan *toolPlan) map[string]any {
	chat := map[string]any{
		"top_p":             req["top_p"],
		"user":              req["user"],
		"temperature":       req["temperature"],
		"max_tokens":        req["max_output_tokens"],
		"service_tier":      req["service_tier"],
		"safety_identifier": req["safety_identifier"],
		"response_format":   textFormatToResponseFormat(req["text"]),
		"reasoning_effort":  reasoningEffort(req["reasoning"]),
	}
	if text, ok := jsonvalue.Object(req["text"]); ok {
		if verbosity, ok := jsonvalue.Text(text["verbosity"]); ok {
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
		chat["tool_choice"] = plan.chatToolChoice(req["tool_choice"])
		chat["parallel_tool_calls"] = req["parallel_tool_calls"]
	}
	for k, v := range chat {
		if v == nil {
			delete(chat, k)
		}
	}
	return chat
}

// textFormatToResponseFormat is transform_text_format_to_response_format.
func textFormatToResponseFormat(text any) any {
	params, ok := jsonvalue.Object(text)
	if !ok {
		return nil
	}
	format, ok := jsonvalue.Object(params["format"])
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

// reasoningEffort is the effort half of _transform_reasoning_for_chat_completion. The summary has
// no Anthropic form and is not sent.
func reasoningEffort(reasoning any) any {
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

// developerAsSystem is map_developer_role_to_system_role.
func developerAsSystem(messages []map[string]any) []map[string]any {
	out := make([]map[string]any, len(messages))
	for i, msg := range messages {
		if msg["role"] == "developer" {
			msg = map[string]any{"role": "system", "content": msg["content"]}
		}
		out[i] = msg
	}
	return out
}

// anthropicBody is AnthropicConfig.transform_request.
func anthropicBody(model string, messages []map[string]any, optional map[string]any) (*builtRequest, error) {
	built := &builtRequest{}
	built.jsonMode = optional[jsonModeKey] == true
	delete(optional, jsonModeKey)
	if _, has := optional["tools"]; !has && hasToolCalls(messages) {
		dummy, err := mapChatTool(map[string]any{"type": "function", "function": map[string]any{
			"name":        "dummy_tool",
			"description": "This is a dummy tool call",
			"parameters":  map[string]any{"type": "object", "properties": map[string]any{}},
		}})
		if err != nil {
			return nil, err
		}
		optional["tools"] = []any{dummy}
	}
	forward := sanitizeToolNamesInRequest(optional)
	messages = rewriteToolNames(messages, forward)
	built.reverseToolNames = map[string]string{}
	for original, sanitized := range forward {
		built.reverseToolNames[sanitized] = original
	}

	leading, rest := leadingSystemRun(messages)
	if system := topLevelSystem(leading); len(system) > 0 {
		optional["system"] = system
	}
	conversation := placeMidConversationSystem(rest, supports(model, "supports_mid_conversation_system"))
	anthropicMessages, err := anthropicMessages(conversation)
	if err != nil {
		return nil, err
	}
	addCodeExecutionTool(optional, anthropicMessages)
	if _, has := optional["max_tokens"]; !has {
		optional["max_tokens"] = int64(maxOutputTokens(model))
	}
	if metadata, ok := jsonvalue.Object(optional["metadata"]); ok {
		if userID := metadata["user_id"]; userID != nil {
			optional["metadata"] = map[string]any{"user_id": userID}
		} else {
			delete(optional, "metadata")
		}
	}
	if err := validateOutputConfig(model, optional); err != nil {
		return nil, err
	}
	tools, _ := jsonvalue.Array(optional["tools"])
	for _, t := range tools {
		if tool, ok := jsonvalue.Object(t); ok && tool["name"] == responseFormatToolName {
			built.answerSchema = newAnswerSchema(tool["input_schema"])
			break
		}
	}
	built.body = map[string]any{"model": model, "messages": anthropicMessages}
	maps.Copy(built.body, optional)
	return built, nil
}

// extraBodyGuarded are EXTRA_BODY_GUARDED_KEYS, sorted: what LiteLLM builds from the request alone.
var extraBodyGuarded = []string{"messages", "model", "stream", "system", "tools"}

// admittedExtraBody are the fields of the request's extra_body that go on request, Anthropic's body, last
// (request_extra_body, admitted_extra_body): none that LiteLLM builds itself, nor a max_tokens above the
// request's. They are refused, unless the call drops parameters: then those are left out and that one is
// lowered.
func admittedExtraBody(v any, request map[string]any, drop bool) (map[string]any, error) {
	if v == nil {
		return nil, nil
	}
	extra, ok := jsonvalue.Object(v)
	if !ok {
		return nil, translate.BadRequest("extra_body must be an object, not " + jsonvalue.JSONType(v) + ".")
	}
	extra = jsonvalue.CloneObject(extra)
	var guarded []string
	for _, k := range extraBodyGuarded {
		if _, ok := extra[k]; ok {
			guarded = append(guarded, k)
			delete(extra, k)
		}
	}
	if len(guarded) > 0 && !drop {
		return nil, translate.BadRequest("extra_body cannot set " + strings.Join(guarded, ", ") +
			": send them as fields of the request. " + translate.DropParamsHint)
	}
	asked, limit := pythonInt(extra["max_tokens"]), pythonInt(request["max_tokens"])
	if asked != nil && limit != nil && asked.Cmp(limit) > 0 {
		if !drop {
			return nil, translate.BadRequest("extra_body cannot raise max_tokens above the request's: send it as a field of the request. " +
				translate.DropParamsHint)
		}
		extra["max_tokens"] = request["max_tokens"]
	}
	return extra, nil
}

// pythonInt is a number Python reads as an int, of any size; nil for another value (1e3 is a float).
func pythonInt(v any) *big.Int {
	if n, ok := v.(json.Number); ok {
		i, _ := new(big.Int).SetString(n.String(), 10)
		return i
	}
	if n, ok := jsonvalue.Integer(v); ok {
		return big.NewInt(n)
	}
	return nil
}

func hasToolCalls(messages []map[string]any) bool {
	for _, msg := range messages {
		if msg["tool_calls"] != nil {
			return true
		}
	}
	return false
}

// addCodeExecutionTool is add_code_execution_tool: a container_upload block needs the code
// execution tool. As in LiteLLM, the tool is only stored when the request already had tools.
func addCodeExecutionTool(optional map[string]any, messages []any) {
	uploads := false
	for _, m := range messages {
		msg, _ := jsonvalue.Object(m)
		blocks, _ := jsonvalue.Array(msg["content"])
		for _, b := range blocks {
			if block, ok := jsonvalue.Object(b); ok && block["type"] == "container_upload" {
				uploads = true
			}
		}
	}
	if !uploads {
		return
	}
	tools, _ := jsonvalue.Array(optional["tools"])
	for _, t := range tools {
		tool, _ := jsonvalue.Object(t)
		if toolType, ok := jsonvalue.Text(tool["type"]); ok && len(toolType) >= 14 && toolType[:14] == "code_execution" {
			return
		}
	}
	tools = append(append([]any{}, tools...), map[string]any{"name": "code_execution", "type": "code_execution_20250522"})
	if len(tools) > 1 {
		optional["tools"] = tools
	}
}

// validateOutputConfig is _apply_output_config's effort checks.
func validateOutputConfig(model string, optional map[string]any) error {
	config, ok := jsonvalue.Object(optional["output_config"])
	if !ok || len(config) == 0 {
		return nil
	}
	effort := config["effort"]
	switch effort {
	case nil, "high", "medium", "low", "xhigh", "max":
	default:
		return invalidRequest("reasoning.effort "+describe(effort)+" is none of high, medium, low, xhigh and max",
			"reasoning.effort")
	}
	if effort == "max" && !isAdaptiveThinkingModel(model) && !supports(model, "supports_max_reasoning_effort") {
		return invalidRequest("reasoning.effort max is not supported by model "+model, "reasoning.effort")
	}
	if effort == "xhigh" && !supports(model, "supports_xhigh_reasoning_effort") {
		return invalidRequest("reasoning.effort xhigh is not supported by model "+model, "reasoning.effort")
	}
	return nil
}

// basicSanitizeToolName replaces characters Anthropic rejects and caps the length at 128.
func basicSanitizeToolName(name string) string {
	s := anthropicToolNameInvalidChars.ReplaceAllString(name, "_")
	if len(s) > toolNameMaxLength {
		s = s[:toolNameMaxLength]
	}
	return s
}

// toolNameMaps is build_anthropic_tool_name_maps: names already valid keep their slot, the others
// are sanitized and get a numeric suffix on collision. forward holds only rewritten names.
func toolNameMaps(names []string) (forward, reverse map[string]string) {
	forward, reverse = map[string]string{}, map[string]string{}
	used := map[string]bool{}
	for _, name := range names {
		if name != "" && basicSanitizeToolName(name) == name {
			used[name] = true
		}
	}
	for _, name := range names {
		candidate := basicSanitizeToolName(name)
		if name == "" || candidate == name {
			continue
		}
		if _, done := forward[name]; done {
			continue
		}
		unique := candidate
		for n := 2; used[unique]; n++ {
			suffix := "_" + pytext.Str(int64(n))
			head := candidate
			if limit := toolNameMaxLength - len(suffix); len(head) > limit {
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

// customToolNames lists the names of the Anthropic custom (function) tools in order.
func customToolNames(tools []any) []string {
	var names []string
	for _, t := range tools {
		tool, _ := jsonvalue.Object(t)
		if name, ok := jsonvalue.Text(tool["name"]); ok && name != "" && tool["type"] == "custom" {
			names = append(names, name)
		}
	}
	return names
}

// sanitizeToolNamesInRequest is _sanitize_tool_names_in_request: it rewrites the tools and a named
// tool_choice in place and returns the forward map.
func sanitizeToolNamesInRequest(optional map[string]any) map[string]string {
	tools, _ := jsonvalue.Array(optional["tools"])
	forward, _ := toolNameMaps(customToolNames(tools))
	if len(forward) == 0 {
		return nil
	}
	renamed := make([]any, len(tools))
	for i, t := range tools {
		renamed[i] = t
		tool, _ := jsonvalue.Object(t)
		if name, ok := jsonvalue.Text(tool["name"]); ok && tool["type"] == "custom" {
			if mapped, ok := forward[name]; ok {
				tool = jsonvalue.CloneObject(tool)
				tool["name"] = mapped
				renamed[i] = tool
			}
		}
	}
	optional["tools"] = renamed
	if choice, ok := jsonvalue.Object(optional["tool_choice"]); ok && choice["type"] == "tool" {
		if name, ok := jsonvalue.Text(choice["name"]); ok {
			if mapped, ok := forward[name]; ok {
				choice = jsonvalue.CloneObject(choice)
				choice["name"] = mapped
				optional["tool_choice"] = choice
			}
		}
	}
	return forward
}

// rewriteToolNames is _rewrite_tool_names_in_messages for the history's tool calls.
func rewriteToolNames(messages []map[string]any, forward map[string]string) []map[string]any {
	if len(forward) == 0 {
		return messages
	}
	out := make([]map[string]any, len(messages))
	for i, msg := range messages {
		out[i] = msg
		calls, ok := jsonvalue.Array(msg["tool_calls"])
		if !ok {
			continue
		}
		renamed := make([]any, len(calls))
		for j, c := range calls {
			renamed[j] = c
			call, _ := jsonvalue.Object(c)
			function, _ := jsonvalue.Object(call["function"])
			if name, ok := jsonvalue.Text(function["name"]); ok {
				if mapped, ok := forward[name]; ok {
					function = jsonvalue.CloneObject(function)
					function["name"] = mapped
					call = jsonvalue.CloneObject(call)
					call["function"] = function
					renamed[j] = call
				}
			}
		}
		msg = jsonvalue.CloneObject(msg)
		msg["tool_calls"] = renamed
		out[i] = msg
	}
	return out
}
