package messageschat

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// mcHandlerParams are the request fields LiteLLM's /v1/messages handlers take as named parameters, so they never
// reach Chat Completions as extra fields, and the fields LiteLLM's own plumbing passes alongside the body.
var mcHandlerParams = map[string]bool{
	"max_tokens": true, "messages": true, "model": true, "metadata": true, "stop_sequences": true, "stream": true,
	"system": true, "temperature": true, "thinking": true, "tool_choice": true, "tools": true, "top_k": true,
	"top_p": true, "container": true, "output_format": true, "context_management": true,
	"api_key": true, "api_base": true, "client": true, "custom_llm_provider": true, "litellm_call_id": true,
	"litellm_logging_obj": true, "cache": true, "model_info": true,
}

// mcExcludedExtraKeys are the extra fields _prepare_completion_kwargs never forwards: ANTHROPIC_ONLY_REQUEST_KEYS,
// and mcp_servers on Bedrock, which strips it.
var mcExcludedExtraKeys = map[string]bool{"output_config": true, "safeguards": true, "anthropic_messages": true, "mcp_servers": true}

// RequestToChat translates an Anthropic Messages request body into the Chat Completions call LiteLLM makes for it
// (litellm.anthropic.messages.acreate on a Bedrock model reached through Chat Completions): the messages and the
// other parameters, without model and stream. model is the LiteLLM model, such as "bedrock/amazon.nova-pro-v1:0".
// A request LiteLLM refuses answers *hook.HTTPError with the status and message LiteLLM's proxy answers.
// With opts.DropParams, what the model cannot serve is left out instead.
func RequestToChat(body map[string]any, model string, opts translate.RequestOptions) (messages []any, params map[string]any, err error) {
	body, _ = pyvalue.Clone(body).(map[string]any)
	if body == nil {
		body = map[string]any{}
	}
	if err := mcRequiredArguments(body); err != nil {
		return nil, nil, err
	}
	// function_setup reads metadata.get before anything else.
	if md := body["metadata"]; pyvalue.Truthy(md) {
		if _, ok := md.(map[string]any); !ok {
			return nil, nil, mcAttributeError(md, "get")
		}
	}
	msgs, system, err := mcPrepareNativeMessages(body["messages"], body["system"])
	if err != nil {
		return nil, nil, err
	}
	if err := mcRefuseUnportedTools(body["tools"]); err != nil {
		return nil, nil, err
	}
	metadata, err := mcValidateMetadata(body["metadata"])
	if err != nil {
		return nil, nil, err
	}
	if err := mcRefuseThread(body["thread"], opts.DropParams); err != nil {
		return nil, nil, err
	}
	delete(body, "thread")
	if opts.DropParams {
		mcDropAudioOutput(body)
	} else if err := mcRefuseAudioOutput(body, model); err != nil {
		return nil, nil, err
	}
	chat, err := mcPrepareCompletion(body, msgs, system, metadata, model, opts.DropParams)
	if err != nil {
		return nil, nil, err
	}
	messages, _ = chat["messages"].([]any)
	delete(chat, "messages")
	delete(chat, "model")
	delete(chat, "stream")
	return messages, chat, nil
}

// mcRequiredArguments is acreate's signature: max_tokens and messages are required.
func mcRequiredArguments(body map[string]any) error {
	var missing []string
	for _, k := range []string{"max_tokens", "messages"} {
		if _, ok := body[k]; !ok {
			missing = append(missing, "'"+k+"'")
		}
	}
	switch len(missing) {
	case 0:
		return nil
	case 1:
		return mcServerError("acreate() missing 1 required positional argument: " + missing[0])
	}
	return mcServerError("acreate() missing 2 required positional arguments: " + missing[0] + " and " + missing[1])
}

// mcPrepareNativeMessages is prepare_native_messages with drop_params off: LiteLLM's 400s for non-string texts, then
// empty text and unsigned thinking blocks stripped, tool_use ids renamed for Anthropic's pattern and replayed web
// search results LiteLLM synthesized flattened into text.
func mcPrepareNativeMessages(rawMessages, system any) ([]any, any, error) {
	messages, err := mcIter(rawMessages)
	if err != nil {
		return nil, nil, err
	}
	if msg := mcNonStringUserTextError(messages); msg != "" {
		return nil, nil, mcBadRequest(msg)
	}
	cleaned := mcFlattenWebSearchResults(mcSanitizeToolUseIDs(mcStripEmptyContentBlocks(messages)))
	if len(cleaned) == 0 && mcMalformedTextError(messages) != "" {
		return nil, nil, mcBadRequest("messages: no message has content left after dropping empty or non-string text blocks")
	}
	if msg := mcNonStringSystemTextError(system); msg != "" {
		return nil, nil, mcBadRequest(msg)
	}
	return cleaned, system, nil
}

// mcAdvisorToolType is ANTHROPIC_ADVISOR_TOOL_TYPE.
const mcAdvisorToolType = "advisor_20260301"

var mcProxyMCPPath = regexp.MustCompile(`^https?://.+/mcp/([^/]+)$`)

// mcRefuseUnportedTools reads the tools the way LiteLLM's advisor interceptor does (every tool must be an object)
// and refuses the tools LiteLLM serves with machinery this package does not port: the advisor tool, which LiteLLM
// runs as an orchestration loop, and MCP tools naming LiteLLM's MCP gateway.
func mcRefuseUnportedTools(tools any) error {
	if !pyvalue.Truthy(tools) {
		return nil
	}
	items, err := mcIter(tools)
	if err != nil {
		return err
	}
	for _, tool := range items {
		if _, ok := tool.(map[string]any); !ok {
			return mcAttributeError(tool, "get")
		}
	}
	for _, tool := range items {
		t := tool.(map[string]any)
		if t["type"] == mcAdvisorToolType {
			return mcError(http.StatusBadRequest, "litellm.BadRequestError: the advisor tool ("+mcAdvisorToolType+
				") is not supported when a /v1/messages request is served through Chat Completions here")
		}
		url, isStr := t["server_url"].(string)
		if t["type"] == "mcp" && isStr && (strings.HasPrefix(url, "litellm_proxy") || mcProxyMCPPath.MatchString(url)) {
			return mcError(http.StatusBadRequest, "litellm.BadRequestError: MCP tools served by LiteLLM's MCP gateway"+
				" are not supported when a /v1/messages request is served through Chat Completions here")
		}
	}
	return nil
}

// mcValidateMetadata is validate_anthropic_api_metadata: AnthropicMetadata(**metadata).model_dump(exclude_none=True).
func mcValidateMetadata(metadata any) (map[string]any, error) {
	if metadata == nil {
		return nil, nil
	}
	m, ok := metadata.(map[string]any)
	if !ok {
		return nil, mcServerError("litellm.types.llms.anthropic_messages.anthropic_request.AnthropicMetadata() " +
			"argument after ** must be a mapping, not " + pyvalue.PyTypeName(metadata))
	}
	out := map[string]any{}
	switch userID := m["user_id"].(type) {
	case nil:
	case string:
		out["user_id"] = userID
	default:
		return nil, mcPydanticError("AnthropicMetadata", "user_id", "Input should be a valid string", "string_type", userID)
	}
	return out, nil
}

// mcRefuseThread is the message-thread refusal for a provider without server-side threads (Bedrock).
// With drop a new thread is served without one; a thread to continue is always refused.
func mcRefuseThread(thread any, drop bool) error {
	if thread == nil {
		return nil
	}
	if mcContinuesThread(thread) {
		return mcError(http.StatusNotFound, "litellm.NotFoundError: BedrockException - "+mcThreadErrorBody("not_found_error",
			"message threads are not supported for provider bedrock, so this thread cannot be continued. Send the full conversation to start over",
			"thread_not_found"))
	}
	if drop {
		return nil
	}
	return mcError(http.StatusBadRequest, "litellm.BadRequestError: BedrockException - "+mcThreadErrorBody("invalid_request_error",
		"message threads are not supported for provider bedrock. Send the request without thread, or set drop_params to serve it without a server-side thread",
		"thread_unsupported_request"))
}

// mcThreadErrorBody is json.dumps of the Anthropic error body LiteLLM raises for a thread, in its key order.
func mcThreadErrorBody(errorType, message, code string) string {
	return `{"type": "error", "error": {"type": ` + pyvalue.PyDumps(errorType) + `, "message": ` + pyvalue.PyDumps(message) +
		`, "details": {"error_code": ` + pyvalue.PyDumps(code) + `}}}`
}

// mcContinuesThread is continues_message_thread: a well-formed {"type": "continue", ...} thread.
func mcContinuesThread(thread any) bool {
	m, ok := thread.(map[string]any)
	if !ok || m["type"] != "continue" {
		return false
	}
	if id, present := m["previous_message_id"]; present {
		if _, isStr := id.(string); !isStr {
			return false
		}
	}
	return true
}

// mcStrings is pydantic's tuple[str, ...] of a value: a list of strings, else nothing.
func mcStrings(value any) []string {
	list, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]string, len(list))
	for i, v := range list {
		s, isStr := v.(string)
		if !isStr {
			return nil
		}
		out[i] = s
	}
	return out
}

// mcRefuseAudioOutput is bridged_audio_output_request with drop_params off: /v1/messages cannot carry audio.
func mcRefuseAudioOutput(body map[string]any, model string) error {
	var params []string
	if body["audio"] != nil {
		params = append(params, "audio")
	}
	if slices.Contains(mcStrings(body["modalities"]), "audio") {
		params = append(params, "modalities")
	}
	if len(params) == 0 {
		return nil
	}
	named := strings.Join(params, " and ")
	return mcUnsupportedParams(fmt.Sprintf("The request asks %s for audio through %s, which /v1/messages cannot carry. "+
		"Leave out %s, or set drop_params: true to send the request without it. "+
		"If %s can return audio, call /v1/chat/completions to get it.", model, named, named, model))
}

// mcDropAudioOutput takes the audio output a request asks for out of it.
func mcDropAudioOutput(body map[string]any) {
	delete(body, "audio")
	modalities, ok := body["modalities"].([]any)
	if !ok {
		return
	}
	kept := slices.DeleteFunc(slices.Clone(modalities), func(m any) bool { return m == "audio" })
	if len(kept) == 0 {
		delete(body, "modalities")
		return
	}
	body["modalities"] = kept
}

// mcMCPServerNames is _mcp_server_names.
func mcMCPServerNames(servers any) []string {
	if !pyvalue.Truthy(servers) {
		return nil
	}
	list, ok := servers.([]any)
	if !ok {
		return []string{"unnamed"}
	}
	names := make([]string, len(list))
	for i, server := range list {
		names[i] = "unnamed"
		if m, isMap := server.(map[string]any); isMap {
			if name, isStr := m["name"].(string); isStr {
				names[i] = name
			}
		}
	}
	return names
}

// mcPrepareCompletion is the chat handler (async_anthropic_messages_handler and _prepare_completion_kwargs): the
// client's compaction history applied, then the request translated and the extra fields forwarded.
func mcPrepareCompletion(body map[string]any, messages []any, system any, metadata map[string]any, model string, drop bool) (map[string]any, error) {
	if msg := mcMalformedTextError(messages); msg != "" {
		return nil, mcBadRequest(msg)
	}
	messages, system, err := mcApplyClientCompaction(messages, system)
	if err != nil {
		return nil, err
	}

	tools := body["tools"]
	if names := mcMCPServerNames(body["mcp_servers"]); len(names) > 0 && !drop {
		quoted := make([]string, len(names))
		for i, n := range names {
			quoted[i] = "`" + n + "`"
		}
		return nil, mcUnsupportedParams(fmt.Sprintf("LiteLLM cannot pass `mcp_servers` to %s on bedrock, so the MCP server %s would not run. "+
			"To have LiteLLM run it for this model, register it on the LiteLLM MCP gateway and send a `type: \"mcp\"` tool with "+
			"`server_url: \"litellm_proxy/mcp/<server name>\"`. To drop `mcp_servers` instead, set `litellm.drop_params=True` or for proxy:\n\n"+
			"`litellm_settings:\n drop_params: true`\n", model, strings.Join(quoted, ", ")))
	}

	request := map[string]any{
		"model":      model,
		"messages":   mcStripUnsignableThinkingForClaude(messages, model),
		"max_tokens": body["max_tokens"],
	}
	if pyvalue.Truthy(metadata) {
		request["metadata"] = metadata
	}
	for _, k := range []string{"stop_sequences", "system", "thinking", "output_format"} {
		v := body[k]
		if k == "system" {
			v = system
		}
		if pyvalue.Truthy(v) {
			request[k] = v
		}
	}
	for _, k := range []string{"temperature", "top_k", "top_p"} {
		if v := body[k]; v != nil {
			request[k] = v
		}
	}
	if pyvalue.Truthy(body["tool_choice"]) {
		request["tool_choice"] = body["tool_choice"]
	}
	if pyvalue.Truthy(tools) {
		request["tools"] = tools
	}
	if v, ok := body["output_config"]; ok {
		request["output_config"] = v
	}

	chat, err := mcTranslateRequest(request, drop)
	if err != nil {
		return nil, err
	}
	if pyvalue.Truthy(body["stream"]) {
		chat["stream"] = body["stream"]
		chat["stream_options"] = map[string]any{"include_usage": true}
	}
	for _, k := range pyvalue.SortedKeys(body) {
		v := body[k]
		if mcHandlerParams[k] || mcExcludedExtraKeys[k] || v == nil || strings.HasSuffix(k, "_converted_stream") {
			continue
		}
		if _, present := chat[k]; !present {
			chat[k] = v
		}
	}
	mcNormalizeReasoningEffort(chat)
	mcChatTargetReasoning(chat, body["thinking"])
	return chat, nil
}

// mcEffortDegradationChain is _EFFORT_DEGRADATION_CHAIN.
var mcEffortDegradationChain = map[string]string{"max": "high", "xhigh": "high", "minimal": "low"}

// mcNormalizeReasoningEffortValue is normalize_reasoning_effort_value for a model whose cost-map entry names no
// reasoning levels: an effort the chain lowers ends at the chain's floor.
func mcNormalizeReasoningEffortValue(effort string) string {
	if floor, ok := mcEffortDegradationChain[effort]; ok {
		return floor
	}
	return effort
}

// mcNormalizeReasoningEffort is _normalize_reasoning_effort.
func mcNormalizeReasoningEffort(chat map[string]any) {
	switch effort := chat["reasoning_effort"].(type) {
	case string:
		chat["reasoning_effort"] = mcNormalizeReasoningEffortValue(effort)
	case map[string]any:
		if s, ok := effort["effort"].(string); ok {
			if normalized := mcNormalizeReasoningEffortValue(s); normalized != s {
				chat["reasoning_effort"] = mcWith(effort, "effort", normalized)
			}
		}
	}
}

// mcChatTargetReasoning is _chat_target_reasoning for Bedrock, which takes no reasoning summary: an effort wrapped
// with a summary is sent as the bare effort.
func mcChatTargetReasoning(chat map[string]any, thinking any) {
	if !pyvalue.Truthy(thinking) || chat["reasoning_effort"] == "none" {
		return
	}
	wrapped, isMap := chat["reasoning_effort"].(map[string]any)
	if !isMap {
		return
	}
	if _, wrapsSummary := wrapped["summary"]; !wrapsSummary {
		return
	}
	if effort, ok := wrapped["effort"].(string); ok {
		chat["reasoning_effort"] = effort
	}
}

// mcTranslateRequest is translate_completion_input_params_with_tool_mapping and translate_anthropic_to_openai.
func mcTranslateRequest(request map[string]any, drop bool) (map[string]any, error) {
	model, _ := request["model"].(string)
	messages, _ := request["messages"].([]any)
	if len(messages) == 0 {
		return nil, mcServerError("Bad Request: messages is required for Anthropic Messages Request")
	}
	chat := map[string]any{"model": model}
	if md, ok := request["metadata"].(map[string]any); ok && len(md) > 0 {
		if userID, present := md["user_id"]; present {
			chat["user"] = userID
		}
	}
	if tc := request["tool_choice"]; pyvalue.Truthy(tc) {
		choice, err := mcTranslateToolChoice(tc)
		if err != nil {
			return nil, err
		}
		chat["tool_choice"] = choice
	}
	if tools := request["tools"]; pyvalue.Truthy(tools) {
		if err := mcTranslateTools(tools, model, chat); err != nil {
			return nil, err
		}
	}
	if err := mcTranslateThinking(request, chat, model, drop); err != nil {
		return nil, err
	}
	translated, err := mcTranslateMessages(messages, model, request["thinking"])
	if err != nil {
		return nil, err
	}
	if system := mcTranslateSystem(request["system"], model); system != nil {
		translated = append([]any{system}, translated...)
	}
	chat["messages"] = translated
	if stop := request["stop_sequences"]; pyvalue.Truthy(stop) {
		chat["stop"] = stop
	}
	mcTranslateOutputFormat(request, chat)
	for _, k := range []string{"model", "max_tokens", "temperature", "top_k", "top_p"} {
		if v, ok := request[k]; ok {
			chat[k] = v
		}
	}
	return chat, nil
}

// OpenAI's tool name limit and the shape of a truncated name (truncate_tool_name).
const (
	mcMaxToolNameLength    = 64
	mcToolNamePrefixLength = 55
	mcToolNameHashLength   = 8
)

// mcTruncateToolName is truncate_tool_name for a name that is a string.
func mcTruncateToolName(name string) string {
	runes := []rune(name)
	if len(runes) <= mcMaxToolNameLength {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return string(runes[:mcToolNamePrefixLength]) + "_" + hex.EncodeToString(sum[:])[:mcToolNameHashLength]
}

// mcTruncateAnyToolName is truncate_tool_name for whatever value the client sent: Python takes len() of it.
func mcTruncateAnyToolName(name any) (any, error) {
	switch n := name.(type) {
	case string:
		return mcTruncateToolName(n), nil
	case []any:
		if len(n) <= mcMaxToolNameLength {
			return n, nil
		}
		return nil, mcAttributeError(n, "encode")
	case map[string]any:
		if len(n) <= mcMaxToolNameLength {
			return n, nil
		}
		return nil, mcAttributeError(n, "encode")
	}
	return nil, mcNoLen(name)
}

// mcTranslateToolChoice is translate_anthropic_tool_choice_to_openai.
func mcTranslateToolChoice(toolChoice any) (any, error) {
	m, ok := toolChoice.(map[string]any)
	if !ok {
		return nil, mcSubscriptError(toolChoice)
	}
	choiceType, present := m["type"]
	if !present {
		return nil, mcKeyError("type")
	}
	switch choiceType {
	case "any":
		return "required", nil
	case "auto":
		return "auto", nil
	case "tool":
		name, err := mcTruncateAnyToolName(mcGet(m, "name", ""))
		if err != nil {
			return nil, err
		}
		return map[string]any{"type": "function", "function": map[string]any{"name": name}}, nil
	case "none":
		return "none", nil
	}
	return nil, mcServerError("Incompatible tool choice param submitted - " + pyvalue.PyRepr(m))
}

// mcHostedToolPrefixes are ANTHROPIC_HOSTED_TOOLS: tool types kept in Anthropic's own shape.
var mcHostedToolPrefixes = []string{"web_search", "bash", "text_editor", "code_execution", "web_fetch", "memory", "tool_search_tool"}

// mcAnthropicToolSchemaKeys are _ANTHROPIC_TOOL_SCHEMA_KEYS.
var mcAnthropicToolSchemaKeys = map[string]bool{"name": true, "type": true, "input_schema": true, "description": true, "cache_control": true, "strict": true}

// mcMappedToolParams are the tool fields translate_anthropic_tools_to_openai does not merge into the parameters.
var mcMappedToolParams = map[string]bool{
	"name": true, "input_schema": true, "description": true, "custom": true, "cache_control": true, "strict": true,
	"type": true, "eager_input_streaming": true, "defer_loading": true,
}

// mcIsWebSearchTool is is_anthropic_web_search_tool.
func mcIsWebSearchTool(tool map[string]any) bool {
	if t, ok := mcGet(tool, "type", "").(string); ok && strings.HasPrefix(t, "web_search") {
		return true
	}
	_, hasSchema := tool["input_schema"]
	return mcEqual(mcGet(tool, "name", ""), "web_search") && !hasSchema
}

// mcIsProviderNativeTool is is_provider_native_tool_dict.
func mcIsProviderNativeTool(tool map[string]any) bool {
	if len(tool) != 1 {
		return false
	}
	for k, v := range tool {
		_, isMap := v.(map[string]any)
		return !mcAnthropicToolSchemaKeys[k] && isMap
	}
	return false
}

// mcTranslateTools is _translate_tools_to_openai: web search tools become web_search_options, the rest OpenAI tools.
func mcTranslateTools(tools any, model string, chat map[string]any) error {
	items, err := mcIter(tools)
	if err != nil {
		return err
	}
	var regular []any
	webSearch := false
	for _, tool := range items {
		t, ok := tool.(map[string]any)
		if !ok {
			return mcAttributeError(tool, "get")
		}
		if mcIsWebSearchTool(t) {
			webSearch = true
		} else {
			regular = append(regular, t)
		}
	}
	if webSearch {
		chat["web_search_options"] = map[string]any{}
	}
	if len(regular) == 0 {
		return nil
	}
	translated, _, err := mcTranslateAnthropicTools(regular, model)
	if err != nil {
		return err
	}
	chat["tools"] = translated
	return nil
}

// mcToolNameMapping is the tool name mapping translate_anthropic_tools_to_openai builds (truncated name to the
// client's name), read from a request body's tools; tools LiteLLM would refuse map nothing.
func mcToolNameMapping(tools any) map[string]string {
	items, ok := tools.([]any)
	if !ok {
		return nil
	}
	var regular []any
	for _, tool := range items {
		t, isMap := tool.(map[string]any)
		if !isMap {
			return nil
		}
		if !mcIsWebSearchTool(t) {
			regular = append(regular, t)
		}
	}
	_, mapping, err := mcTranslateAnthropicTools(regular, "")
	if err != nil {
		return nil
	}
	return mapping
}

// mcTranslateAnthropicTools is translate_anthropic_tools_to_openai.
func mcTranslateAnthropicTools(tools []any, model string) ([]any, map[string]string, error) {
	out := make([]any, 0, len(tools))
	mapping := map[string]string{}
	for idx, raw := range tools {
		tool := pyvalue.Clone(raw).(map[string]any)
		toolType := mcGet(tool, "type", "")
		typeStr, isStr := toolType.(string)
		if !isStr {
			return nil, nil, mcAttributeError(toolType, "startswith")
		}
		if slices.ContainsFunc(mcHostedToolPrefixes, func(p string) bool { return strings.HasPrefix(typeStr, p) }) {
			out = append(out, tool)
			continue
		}
		if _, hasFunction := tool["function"]; (typeStr == "function" && hasFunction) || mcIsProviderNativeTool(tool) {
			out = append(out, tool)
			continue
		}
		rawName := tool["name"]
		var original string
		if s, isStr := rawName.(string); rawName == nil || (isStr && pyvalue.PyStrip(s) == "") {
			original = fmt.Sprintf("litellm_unnamed_tool_%d", idx)
		} else {
			original = pyvalue.PyStr(rawName)
		}
		truncated := mcTruncateToolName(original)
		if truncated != original {
			mapping[truncated] = original
		}
		function := map[string]any{"name": truncated}
		if v, ok := tool["input_schema"]; ok {
			function["parameters"] = v
		}
		if v, ok := tool["description"]; ok {
			function["description"] = v
		}
		if v, ok := tool["strict"]; ok {
			function["strict"] = pyvalue.Truthy(v)
		}
		for _, k := range pyvalue.SortedKeys(tool) {
			if mcMappedToolParams[k] {
				continue
			}
			params, present := function["parameters"]
			if !present {
				params = map[string]any{}
				function["parameters"] = params
			}
			p, isMap := params.(map[string]any)
			if !isMap {
				return nil, nil, mcAttributeError(params, "update")
			}
			p[k] = tool[k]
		}
		eager, err := mcEagerInputStreamingFlag(tool)
		if err != nil {
			return nil, nil, err
		}
		param := map[string]any{"type": "function", "function": function}
		if eager != nil {
			param["eager_input_streaming"] = *eager
		}
		mcAddCacheControl(tool, param, model)
		out = append(out, param)
	}
	return out, mapping, nil
}

// mcEagerInputStreamingFlag is eager_input_streaming_flag: the tool's (or its function's) eager_input_streaming,
// which must be a boolean.
func mcEagerInputStreamingFlag(tool map[string]any) (*bool, error) {
	refuse := mcUnsupportedParams("eager_input_streaming must be a boolean")
	flag := func(m map[string]any) (*bool, error) {
		v, present := m["eager_input_streaming"]
		if !present || v == nil {
			return nil, nil
		}
		b, ok := v.(bool)
		if !ok {
			return nil, refuse
		}
		return &b, nil
	}
	own, err := flag(tool)
	if err != nil {
		return nil, err
	}
	var nested *bool
	if function, present := tool["function"]; present && function != nil {
		f, ok := function.(map[string]any)
		if !ok {
			return nil, refuse
		}
		if nested, err = flag(f); err != nil {
			return nil, err
		}
	}
	if own != nil {
		return own, nil
	}
	return nested, nil
}

// mcIsClaudeTarget is is_anthropic_claude_model or is_bedrock_arn_model.
func mcIsClaudeTarget(model string) bool {
	lower := strings.ToLower(model)
	return strings.Contains(lower, "anthropic") || strings.Contains(lower, "claude") ||
		(strings.Contains(lower, "arn:") && strings.Contains(lower, ":bedrock:"))
}

// mcConsumesCacheControl is target_consumes_cache_control.
func mcConsumesCacheControl(model string) bool {
	return mcIsClaudeTarget(model) || strings.Contains(strings.ToLower(model), "gemini")
}

// mcAddCacheControl is _add_cache_control_if_applicable: a target that reads cache_control keeps it.
func mcAddCacheControl(source map[string]any, target map[string]any, model string) {
	if cc := source["cache_control"]; pyvalue.Truthy(cc) && model != "" && mcConsumesCacheControl(model) {
		target["cache_control"] = cc
	}
}

// mcAddPromptCacheBreakpoint is _add_prompt_cache_breakpoint_if_present.
func mcAddPromptCacheBreakpoint(source map[string]any, target map[string]any) {
	if marker, present := source["prompt_cache_breakpoint"]; present && marker != nil && target["prompt_cache_breakpoint"] == nil {
		target["prompt_cache_breakpoint"] = marker
	}
}

// Reasoning effort strengths (REASONING_EFFORT_STRENGTH_ORDER) and the budget thresholds.
var mcEffortRank = map[string]int{"minimal": 0, "low": 1, "medium": 2, "high": 3, "xhigh": 4, "max": 5}

// mcEffortFromBudget is reasoning_effort_from_thinking_budget.
func mcEffortFromBudget(budget float64) string {
	switch {
	case budget >= 4096:
		return "high"
	case budget >= 2048:
		return "medium"
	case budget >= 1024:
		return "low"
	}
	return "minimal"
}

// mcThinkingToReasoningEffort is translate_anthropic_thinking_to_reasoning_effort with drop_params off.
func mcThinkingToReasoningEffort(thinking any) (string, error) {
	t, ok := thinking.(map[string]any)
	if !ok {
		return "", nil
	}
	switch mcGet(t, "type", "disabled") {
	case "disabled":
		return "none", nil
	case "enabled":
		budget := mcGet(t, "budget_tokens", 0)
		f, isNumber := pyvalue.Float(budget)
		if _, isBool := budget.(bool); !isNumber || isBool {
			return "", mcUnsupportedParams("thinking.budget_tokens must be a number, got " + pyvalue.PyTypeName(budget) +
				". To drop it, set `litellm.drop_params=True`, or `drop_params: true` under `litellm_settings` on the proxy")
		}
		return mcEffortFromBudget(f), nil
	case "adaptive":
		return "medium", nil
	}
	return "", nil
}

// mcEffortWithinBudget is reasoning_effort_within_thinking_budget ("" for None).
func mcEffortWithinBudget(requested any, budget string) string {
	budgetRank, known := mcEffortRank[budget]
	req, isStr := requested.(string)
	if budget == "" || !known || !isStr || req == "" || req == "default" {
		return budget
	}
	if rank, ok := mcEffortRank[req]; ok && rank > budgetRank {
		return budget
	}
	return req
}

// mcEffortWithinThinkingBudget is _effort_within_thinking_budget with drop_params off.
func mcEffortWithinThinkingBudget(outputEffort any, budget string) string {
	effort := mcEffortWithinBudget(outputEffort, budget)
	if effort == "" || effort == budget {
		return effort
	}
	if mcEffortWithinBudget(mcNormalizeReasoningEffortValue(effort), budget) == budget {
		return budget
	}
	return effort
}

// mcTranslateThinking is _translate_thinking_to_openai for a Bedrock target.
func mcTranslateThinking(request, chat map[string]any, model string, drop bool) error {
	outputConfig, _ := request["output_config"].(map[string]any)
	var outputEffort any
	if outputConfig != nil {
		outputEffort = outputConfig["effort"]
	}
	thinking := request["thinking"]
	claude := mcIsClaudeTarget(model)
	if pyvalue.Truthy(thinking) && claude {
		chat["thinking"] = thinking
		if outputConfig != nil {
			effortConfig := map[string]any{}
			for k, v := range outputConfig {
				if k != "format" {
					effortConfig[k] = v
				}
			}
			if len(effortConfig) > 0 {
				chat["output_config"] = effortConfig
			}
		}
		return nil
	}
	t, _ := thinking.(map[string]any)
	var thinkingType any
	if t != nil {
		thinkingType = t["type"]
	}
	var declared any
	if thinkingType == "adaptive" && pyvalue.Truthy(outputEffort) {
		declared = outputEffort
	}
	if claude && declared == nil {
		return nil
	}
	reasoningEffort := declared
	if reasoningEffort == nil && pyvalue.Truthy(thinking) {
		budget, err := mcThinkingToReasoningEffort(thinking)
		if err != nil && !drop {
			return err
		}
		if effort := mcEffortWithinThinkingBudget(outputEffort, budget); effort != "" {
			reasoningEffort = effort
		}
	}
	if !pyvalue.Truthy(reasoningEffort) {
		return nil
	}
	sent := reasoningEffort
	if !claude && pyvalue.Truthy(thinking) && thinkingType != "disabled" && reasoningEffort != "none" {
		if summary := t["summary"]; pyvalue.Truthy(summary) {
			sent = map[string]any{"effort": reasoningEffort, "summary": summary}
		}
	}
	chat["reasoning_effort"] = sent
	return nil
}

// mcTranslateOutputFormat is _translate_output_format_to_openai.
func mcTranslateOutputFormat(request, chat map[string]any) {
	format := request["output_format"]
	if !pyvalue.Truthy(format) {
		if oc, ok := request["output_config"].(map[string]any); ok {
			format = oc["format"]
		}
	}
	if !pyvalue.Truthy(format) {
		return
	}
	f, ok := format.(map[string]any)
	if !ok || f["type"] != "json_schema" || !pyvalue.Truthy(f["schema"]) {
		return
	}
	chat["response_format"] = map[string]any{
		"type": "json_schema",
		"json_schema": map[string]any{
			"name":   "structured_output",
			"schema": mcStrictJSONSchema(f["schema"]),
			"strict": true,
		},
	}
}

// mcStrictJSONSchema is openai_strict_json_schema: every object with properties closed and all of them required.
func mcStrictJSONSchema(schema any) any {
	source, ok := schema.(map[string]any)
	if !ok {
		return pyvalue.Clone(schema)
	}
	out := make(map[string]any, len(source)+2)
	for k, v := range source {
		out[k] = mcStrictSubschema(k, v)
	}
	properties, hasProperties := source["properties"].(map[string]any)
	isObject := source["type"] == "object"
	if types, isList := source["type"].([]any); isList {
		isObject = slices.Contains(types, any("object"))
	}
	if hasProperties && isObject {
		required := make([]any, 0, len(properties))
		for _, k := range pyvalue.SortedKeys(properties) {
			required = append(required, k)
		}
		out["required"] = required
		out["additionalProperties"] = false
	}
	return out
}

func mcStrictSubschema(key string, value any) any {
	switch key {
	case "items":
		return mcStrictJSONSchema(value)
	case "properties", "$defs", "definitions":
		named, ok := value.(map[string]any)
		if !ok {
			return pyvalue.Clone(value)
		}
		out := make(map[string]any, len(named))
		for k, v := range named {
			out[k] = mcStrictJSONSchema(v)
		}
		return out
	case "anyOf", "oneOf", "allOf":
		variants, ok := value.([]any)
		if !ok {
			return pyvalue.Clone(value)
		}
		out := make([]any, len(variants))
		for i, v := range variants {
			out[i] = mcStrictJSONSchema(v)
		}
		return out
	}
	return pyvalue.Clone(value)
}
