package responsesbridge

import (
	"encoding/json"
	"errors"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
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
	request, _, err := ToAnthropicCall(body, model, opts)
	return request, err
}

// ToAnthropicCall is ToAnthropicRequest with the parameters of the Chat Completions call the translation
// goes through: those of litellm.completion, which LiteLLM logs. A request refused once they were mapped has them
// too.
func ToAnthropicCall(body map[string]any, model string, opts translate.RequestOptions) (request, chat map[string]any, err error) {
	built, err := buildRequest(body, model, opts)
	if err != nil {
		if built != nil {
			chat = built.chat
		}
		return nil, chat, err
	}
	return built.body, built.chat, nil
}

// builtRequest is the Anthropic request body with what the response conversion needs to know.
type builtRequest struct {
	body map[string]any
	// chat are the parameters of the Chat Completions call it was built from
	chat map[string]any
	responseContext
}

// buildRequest is the request of body; one refused once its parameters were mapped has them alone (chat).
func buildRequest(body map[string]any, model string, opts translate.RequestOptions) (*builtRequest, error) {
	req := jsonvalue.CloneObject(body)
	call, err := mapRequest(req, model, opts)
	if err != nil {
		return nil, hook.RefusedAt(hook.RefusedBeforeProvider, err)
	}
	built, err := anthropicBody(model, developerAsSystem(call.messages), call.optional)
	if err != nil {
		return &builtRequest{chat: call.chat}, err
	}
	built.chat = call.chat
	extra, err := admittedExtraBody(req["extra_body"], built.body, opts.DropParams)
	if err != nil {
		return built, err
	}
	maps.Copy(built.body, extra)
	return built, nil
}

// mappedRequest is the Chat Completions call of a request: its messages, and its parameters as they are
// (chat) and mapped for Anthropic (optional).
type mappedRequest struct {
	messages       []map[string]any
	chat, optional map[string]any
}

// mapRequest is what LiteLLM does with a request before its log knows the provider: the conversion into a
// Chat Completions call and get_optional_params.
func mapRequest(req map[string]any, model string, opts translate.RequestOptions) (*mappedRequest, error) {
	req = RoundReasoning(req, opts)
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
		return nil, unconverted(err)
	}
	// an mcp or tool_search tool is refused with the mapping of the tools, after the parameters the model does
	// not take: LiteLLM translates both
	plan, err := planChatTools(req["tools"], "mcp", "tool_search")
	if err != nil {
		return nil, unconverted(err)
	}
	messages, err := inputToMessages(req, plan)
	if err != nil {
		return nil, unconverted(err)
	}
	// litellm.completion gets the **kwargs with the translated parameters over them: the OpenAI
	// parameters among them are mapped, the others passed on as they are
	// (add_provider_specific_params_to_optional_params)
	chat := kwargs
	maps.Copy(chat, chatParams(req, plan))
	if opts.Levels != nil {
		if err := opts.Levels.Settle(chat, chatModel(model), opts.DropParams); err != nil {
			return nil, err
		}
	}
	asked := maps.Clone(chat) // the mapping takes out what it drops
	if err := RefuseHostedToolChoice("anthropic", chat, false); err != nil {
		return nil, err
	}
	optional, err := mapAnthropicParams(model, chat, opts)
	if err != nil {
		return nil, err
	}
	chatparams.AddAllowed(optional, chat, chatparams.NonDefault(chat))
	maps.Copy(optional, chatparams.ProviderSpecific(chat))
	return &mappedRequest{messages: messages, chat: asked, optional: optional}, nil
}

// RoundReasoning is req with its reasoning rounded to the levels its deployment declares: litellm.responses()
// does that before the bridge, so that the provider's own effort asks for none there.
func RoundReasoning(req map[string]any, opts translate.RequestOptions) map[string]any {
	if opts.Levels == nil || req["reasoning"] == nil {
		return req
	}
	req = maps.Clone(req)
	req["reasoning"], _ = opts.Levels.Round(req["reasoning"], opts.DropParams)
	return req
}

// unconverted is the refusal of a request that has no Chat Completions form: LiteLLM raises it without
// naming the provider.
func unconverted(err error) error {
	he, ok := errors.AsType[*hook.HTTPError](err)
	if !ok {
		return err
	}
	refused := *he
	refused.NoProvider = true
	return &refused
}

// planChatTools is planTools with the tools of the types asIs among the chat tools as they are: what becomes
// of them is up to the provider's mapping.
func planChatTools(raw any, asIs ...string) (*toolPlan, error) {
	// planTools keeps a tool of a type it does not know: so it does one with the tool as its type
	type keptTool map[string]any
	var tools []any
	for _, tool := range toolObjects(raw) {
		if toolType, _ := tool["type"].(string); slices.Contains(asIs, toolType) {
			tool = map[string]any{"type": keptTool(tool)}
		}
		tools = append(tools, tool)
	}
	plan, err := planTools(tools)
	if err != nil {
		return nil, err
	}
	for i, tool := range plan.chatTools {
		if kept, ok := tool["type"].(keptTool); ok {
			plan.chatTools[i] = jsonvalue.CloneObject(kept)
		}
	}
	return plan, nil
}

// hostedToolChoices is HOSTED_TOOL_CHOICE_TYPES: the tools OpenAI runs itself.
var hostedToolChoices = []string{
	"file_search", "tool_search", "web_search", "web_search_preview", "web_search_preview_2025_03_11", "computer",
	"computer_use", "computer_use_preview", "code_interpreter", "image_generation", "mcp", "shell", "apply_patch",
}

// RefuseHostedToolChoice is raise_if_a_forced_hosted_tool_stays: a provider other than OpenAI and Azure
// cannot be made to run a hosted tool. dropsMCP is whether it leaves the request's mcp tools out: the choice
// of one of those goes with it.
func RefuseHostedToolChoice(provider string, chat map[string]any, dropsMCP bool) error {
	choice, _ := jsonvalue.Object(chat["tool_choice"])
	forced, _ := choice["type"].(string)
	if !slices.Contains(hostedToolChoices, forced) {
		return nil
	}
	if label, ok := choice["server_label"].(string); ok && forced == "mcp" && dropsMCP {
		sent := func(tool map[string]any) bool { return tool["type"] == "mcp" && tool["server_label"] == label }
		if slices.ContainsFunc(toolObjects(chat["tools"]), sent) {
			return nil
		}
	}
	return translate.BadRequest("tool_choice type " + forced + " forces a tool OpenAI hosts, which " + provider +
		" cannot be made to run. Remove the tool_choice or set it to auto.")
}

// chatParams builds the Chat Completions parameters of the pivot request
// (transform_responses_api_request_to_chat_completion_request); nil values are left out.
func chatParams(req map[string]any, plan *toolPlan) map[string]any {
	chat := map[string]any{
		"allowed_openai_params": req["allowed_openai_params"],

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
	if jsonvalue.Map(optional["thinking"])["type"] == "disabled" && isAlwaysOnThinkingModel(model) {
		delete(optional, "thinking") // maybe_drop_disabled_thinking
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
