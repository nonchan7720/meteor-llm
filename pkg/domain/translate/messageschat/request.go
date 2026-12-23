package messageschat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/anthropicmsg"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/azurechat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// handlerParams are the request fields LiteLLM's /v1/messages handlers take as named parameters, so they never
// reach Chat Completions as extra fields, and the fields LiteLLM's own plumbing passes alongside the body.
var handlerParams = map[string]bool{
	"max_tokens": true, "messages": true, "model": true, "metadata": true, "stop_sequences": true, "stream": true,
	"system": true, "temperature": true, "thinking": true, "tool_choice": true, "tools": true, "top_k": true,
	"top_p": true, "container": true, "output_format": true, "context_management": true,
	"api_key": true, "api_base": true, "client": true, "custom_llm_provider": true, "litellm_call_id": true,
	"litellm_logging_obj": true, "cache": true, "model_info": true,
}

// excludedExtraKeys are the extra fields _prepare_completion_kwargs never forwards: ANTHROPIC_ONLY_REQUEST_KEYS
// (and mcp_servers on Bedrock, which strips it: ROUTES_WITHOUT_MCP_SERVERS).
var excludedExtraKeys = map[string]bool{"output_config": true, "safeguards": true, "anthropic_messages": true}

// azurePrefix is the LiteLLM provider prefix of an Azure OpenAI model: the adapter serves Azure as it does
// Bedrock, but for what is Bedrock's alone (the renaming of tool_use ids, the stripping of mcp_servers) and what
// Azure's cost map answers (the reasoning efforts its deployments take, the prompt cache key).
const azurePrefix = "azure/"

// azureDeployment is the deployment an Azure model names, ok false for a model of any other provider.
func azureDeployment(model string) (string, bool) {
	return strings.CutPrefix(model, azurePrefix)
}

// providerName is the provider of model as messages name it.
func providerName(model string) string {
	if _, ok := azureDeployment(model); ok {
		return "Azure OpenAI"
	}
	return "Bedrock"
}

// RequestToChat translates an Anthropic Messages request body into the Chat Completions call LiteLLM makes for it
// (litellm.anthropic.messages.acreate on a Bedrock model reached through Chat Completions, or on an Azure OpenAI
// deployment): the messages and the other parameters, without model and stream. model is the LiteLLM model, such
// as "bedrock/amazon.nova-pro-v1:0" or "azure/<deployment>".
// A request LiteLLM refuses answers *hook.HTTPError with the status LiteLLM's proxy answers.
// With opts.DropParams, what the model cannot serve is left out instead.
func RequestToChat(body map[string]any, model string, opts translate.RequestOptions) (messages []any, params map[string]any, err error) {
	body, _ = jsonvalue.Clone(body).(map[string]any)
	if body == nil {
		body = map[string]any{}
	}
	if err := requiredArguments(body); err != nil {
		return nil, nil, err
	}
	// function_setup reads metadata.get before anything else.
	if md := body["metadata"]; jsonvalue.Truthy(md) {
		if _, ok := md.(map[string]any); !ok {
			return nil, nil, notObject("metadata", md)
		}
	}
	msgs, system, err := prepareNativeMessages(body["messages"], body["system"], model)
	if err != nil {
		return nil, nil, err
	}
	if err := refuseUnportedTools(body["tools"]); err != nil {
		return nil, nil, err
	}
	metadata, err := validateMetadata(body["metadata"])
	if err != nil {
		return nil, nil, err
	}
	if err := refuseThread(body["thread"], model, opts.DropParams); err != nil {
		return nil, nil, err
	}
	delete(body, "thread")
	if opts.DropParams {
		dropAudioOutput(body)
	} else if err := refuseAudioOutput(body, model); err != nil {
		return nil, nil, err
	}
	chat, err := prepareCompletion(body, msgs, system, metadata, model, opts.DropParams)
	if err != nil {
		return nil, nil, err
	}
	messages, _ = chat["messages"].([]any)
	delete(chat, "messages")
	delete(chat, "model")
	delete(chat, "stream")
	return messages, chat, nil
}

// requiredArguments is acreate's signature: max_tokens and messages are required (500 when missing).
func requiredArguments(body map[string]any) error {
	var missing []string
	for _, k := range []string{"max_tokens", "messages"} {
		if _, ok := body[k]; !ok {
			missing = append(missing, k)
		}
	}
	switch len(missing) {
	case 0:
		return nil
	case 1:
		return translate.ServerError(missing[0] + " is required")
	}
	return translate.ServerError(strings.Join(missing, " and ") + " are required")
}

// prepareNativeMessages is prepare_native_messages with drop_params off: LiteLLM's 400s for non-string texts, then
// empty text and unsigned thinking blocks stripped, tool_use ids renamed for Anthropic's pattern and replayed web
// search results LiteLLM synthesized flattened into text.
func prepareNativeMessages(rawMessages, system any, model string) ([]any, any, error) {
	messages, err := items("messages", rawMessages)
	if err != nil {
		return nil, nil, err
	}
	if msg := nonStringUserText(messages); msg != "" {
		return nil, nil, translate.BadRequest(msg)
	}
	cleaned := stripEmptyContentBlocks(messages)
	if _, azure := azureDeployment(model); !azure {
		// normalize_anthropic_tool_use_id: Bedrock's pattern of tool_use ids
		cleaned = sanitizeToolUseIDs(cleaned)
	}
	cleaned = flattenWebSearchResults(cleaned)
	if len(cleaned) == 0 && malformedText(messages) != "" {
		return nil, nil, translate.BadRequest("messages: no message has content left after dropping empty or non-string text blocks")
	}
	if msg := nonStringSystemText(system); msg != "" {
		return nil, nil, translate.BadRequest(msg)
	}
	return cleaned, system, nil
}

// PrepareNativeMessages is prepareNativeMessages as LiteLLM's count_tokens prepares a request
// (_counted_request_messages and _counted_request_system, drop_params off): every tool_use id is renamed, whatever
// the deployment (native_messages_to_send with rewrites_tool_use_ids on).
func PrepareNativeMessages(messages, system any) ([]any, any, error) {
	return prepareNativeMessages(messages, system, "")
}

// BridgedHistory is the conversation a Messages request reaches a Chat Completions or Responses model with: the
// client's compaction blocks applied (apply_client_compaction_block_history) and Claude Code's billing header
// taken off the system prompt. raw is the messages as the client sent them.
func BridgedHistory(messages []any, raw, system any) ([]any, any, error) {
	messages, system, err := applyClientCompaction(messages, raw, system)
	return messages, anthropicmsg.SystemWithoutBillingHeader(system), err
}

// advisorToolType is ANTHROPIC_ADVISOR_TOOL_TYPE.
const advisorToolType = "advisor_20260301"

var proxyMCPPath = regexp.MustCompile(`^https?://.+/mcp/([^/]+)$`)

// refuseUnportedTools reads the tools the way LiteLLM's advisor interceptor does (every tool must be an object)
// and refuses the tools LiteLLM serves with machinery this package does not port: the advisor tool, which LiteLLM
// runs as an orchestration loop, and MCP tools naming LiteLLM's MCP gateway.
func refuseUnportedTools(tools any) error {
	if !jsonvalue.Truthy(tools) {
		return nil
	}
	items, err := items("tools", tools)
	if err != nil {
		return err
	}
	for _, tool := range items {
		if _, ok := tool.(map[string]any); !ok {
			return notObjects("tools", tools, tool)
		}
	}
	for _, tool := range items {
		t := tool.(map[string]any)
		if t["type"] == advisorToolType {
			return translate.BadRequest("the advisor tool (" + advisorToolType +
				") is not supported when a /v1/messages request is served through Chat Completions")
		}
		url, isStr := t["server_url"].(string)
		if t["type"] == "mcp" && isStr && (strings.HasPrefix(url, "litellm_proxy") || proxyMCPPath.MatchString(url)) {
			return translate.BadRequest("MCP tools served by an MCP gateway of the proxy (server_url " + jsonText(url) +
				") are not supported when a /v1/messages request is served through Chat Completions")
		}
	}
	return nil
}

// validateMetadata is validate_anthropic_api_metadata: AnthropicMetadata(**metadata).model_dump(exclude_none=True).
func validateMetadata(metadata any) (map[string]any, error) {
	if metadata == nil {
		return nil, nil
	}
	m, ok := metadata.(map[string]any)
	if !ok {
		return nil, invalid("metadata", "an object", metadata)
	}
	out := map[string]any{}
	switch userID := m["user_id"].(type) {
	case nil:
	case string:
		out["user_id"] = userID
	default:
		return nil, invalid("metadata.user_id", "a string", userID)
	}
	return out, nil
}

// refuseThread is the message-thread refusal for a provider without server-side threads (Bedrock, Azure).
// With drop a new thread is served without one; a thread to continue is always refused.
func refuseThread(thread any, model string, drop bool) error {
	if thread == nil {
		return nil
	}
	return translate.RefuseThread(providerName(model), continuesThread(thread), drop)
}

// continuesThread is continues_message_thread: a well-formed {"type": "continue", ...} thread.
func continuesThread(thread any) bool {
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

// stringList is pydantic's tuple[str, ...] of a value: a list of strings, else nothing.
func stringList(value any) []string {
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

// refuseAudioOutput is bridged_audio_output_request with drop_params off: /v1/messages cannot carry audio.
func refuseAudioOutput(body map[string]any, model string) error {
	var params []string
	if body["audio"] != nil {
		params = append(params, "audio")
	}
	if slices.Contains(stringList(body["modalities"]), "audio") {
		params = append(params, "modalities")
	}
	if len(params) == 0 {
		return nil
	}
	named := strings.Join(params, " and ")
	return translate.UnsupportedParams(fmt.Sprintf("The request asks %s for audio through %s, which /v1/messages cannot carry. "+
		"Leave out %s, or set drop_params: true to send the request without it. "+
		"If %s can return audio, call /v1/chat/completions to get it.", model, named, named, model))
}

// dropAudioOutput takes the audio output a request asks for out of it.
func dropAudioOutput(body map[string]any) {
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

// mcpServerNames is _mcp_server_names: the names of the MCP servers a request asks for, "" for a server without
// one (or for all of them when mcp_servers is no array).
func mcpServerNames(servers any) []string {
	if !jsonvalue.Truthy(servers) {
		return nil
	}
	list, ok := servers.([]any)
	if !ok {
		return []string{""}
	}
	names := make([]string, len(list))
	for i, server := range list {
		names[i] = ""
		if m, isMap := server.(map[string]any); isMap {
			if name, isStr := m["name"].(string); isStr {
				names[i] = name
			}
		}
	}
	return names
}

// prepareCompletion is the chat handler (async_anthropic_messages_handler and _prepare_completion_kwargs): the
// client's compaction history applied, then the request translated and the extra fields forwarded.
func prepareCompletion(body map[string]any, messages []any, system any, metadata map[string]any, model string, drop bool) (map[string]any, error) {
	if msg := malformedText(messages); msg != "" {
		return nil, translate.BadRequest(msg)
	}
	messages, system, err := applyClientCompaction(messages, body["messages"], system)
	if err != nil {
		return nil, err
	}

	tools := body["tools"]
	_, azure := azureDeployment(model)
	if names := mcpServerNames(body["mcp_servers"]); len(names) > 0 && !drop && !azure {
		quoted := make([]string, len(names))
		for i, n := range names {
			quoted[i] = "(unnamed)"
			if n != "" {
				quoted[i] = "`" + n + "`"
			}
		}
		return nil, translate.UnsupportedParams(fmt.Sprintf("mcp_servers cannot be passed to %s on Bedrock, so these MCP servers "+
			"would not run: %s. Leave out mcp_servers. %s", model, strings.Join(quoted, ", "), translate.DropParamsHint))
	}

	request := map[string]any{
		"model":      model,
		"messages":   stripUnsignableThinkingForClaude(messages, model),
		"max_tokens": body["max_tokens"],
	}
	if jsonvalue.Truthy(metadata) {
		request["metadata"] = metadata
	}
	for _, k := range []string{"stop_sequences", "system", "thinking", "output_format"} {
		v := body[k]
		if k == "system" {
			v = system
		}
		if jsonvalue.Truthy(v) {
			request[k] = v
		}
	}
	for _, k := range []string{"temperature", "top_k", "top_p"} {
		if v := body[k]; v != nil {
			request[k] = v
		}
	}
	if jsonvalue.Truthy(body["tool_choice"]) {
		request["tool_choice"] = body["tool_choice"]
	}
	if jsonvalue.Truthy(tools) {
		request["tools"] = tools
	}
	if v, ok := body["output_config"]; ok {
		request["output_config"] = v
	}

	chat, err := translateRequest(request, drop)
	if err != nil {
		return nil, err
	}
	if jsonvalue.Truthy(body["stream"]) {
		chat["stream"] = body["stream"]
		chat["stream_options"] = map[string]any{"include_usage": true}
	}
	for _, k := range jsonvalue.SortedKeys(body) {
		v := body[k]
		if handlerParams[k] || excludedExtraKeys[k] || k == "mcp_servers" && !azure || v == nil || strings.HasSuffix(k, "_converted_stream") {
			continue
		}
		if _, present := chat[k]; !present {
			chat[k] = v
		}
	}
	normalizeReasoningEffort(chat, model)
	chatTargetReasoning(chat, body["thinking"])
	return chat, nil
}

// effortDegradationChain is _EFFORT_DEGRADATION_CHAIN.
var effortDegradationChain = map[string]string{"max": "high", "xhigh": "high", "minimal": "low"}

// normalizeReasoningEffortValue is normalize_reasoning_effort_value for a model whose cost-map entry names no
// reasoning levels: an effort the chain lowers ends at the chain's floor.
func normalizeReasoningEffortValue(effort string) string {
	if floor, ok := effortDegradationChain[effort]; ok {
		return floor
	}
	return effort
}

// normalizeReasoningEffort is _normalize_reasoning_effort: on Azure, the efforts the deployment's cost-map
// entry names.
func normalizeReasoningEffort(chat map[string]any, model string) {
	normalize := normalizeReasoningEffortValue
	if deployment, ok := azureDeployment(model); ok {
		normalize = func(effort string) string { return azurechat.MessagesEffort(deployment, effort) }
	}
	switch effort := chat["reasoning_effort"].(type) {
	case string:
		chat["reasoning_effort"] = normalize(effort)
	case map[string]any:
		if s, ok := effort["effort"].(string); ok {
			if normalized := normalize(s); normalized != s {
				chat["reasoning_effort"] = with(effort, "effort", normalized)
			}
		}
	}
}

// chatTargetReasoning is _chat_target_reasoning for Bedrock, which takes no reasoning summary: an effort wrapped
// with a summary is sent as the bare effort.
func chatTargetReasoning(chat map[string]any, thinking any) {
	if !jsonvalue.Truthy(thinking) || chat["reasoning_effort"] == "none" {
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

// translateRequest is translate_completion_input_params_with_tool_mapping and translate_anthropic_to_openai.
func translateRequest(request map[string]any, drop bool) (map[string]any, error) {
	model, _ := request["model"].(string)
	messages, _ := request["messages"].([]any)
	if len(messages) == 0 {
		return nil, translate.ServerError("messages: no message has content")
	}
	chat := map[string]any{"model": model}
	if md, ok := request["metadata"].(map[string]any); ok && len(md) > 0 {
		if userID, present := md["user_id"]; present {
			chat["user"] = userID
			if key := promptCacheKey(userID); key != "" {
				if deployment, ok := azureDeployment(model); ok && azurechat.Supports(deployment, "prompt_cache_key") {
					chat["prompt_cache_key"] = key
				}
			}
		}
	}
	if tc := request["tool_choice"]; jsonvalue.Truthy(tc) {
		choice, err := translateToolChoice(tc)
		if err != nil {
			return nil, err
		}
		chat["tool_choice"] = choice
	}
	if tools := request["tools"]; jsonvalue.Truthy(tools) {
		if err := translateTools(tools, model, chat); err != nil {
			return nil, err
		}
	}
	if err := translateThinking(request, chat, model, drop); err != nil {
		return nil, err
	}
	translated, err := translateMessages(messages, model, request["thinking"])
	if err != nil {
		return nil, err
	}
	if system := translateSystem(request["system"], model); system != nil {
		translated = append([]any{system}, translated...)
	}
	chat["messages"] = translated
	if stop := request["stop_sequences"]; jsonvalue.Truthy(stop) {
		chat["stop"] = stop
	}
	translateOutputFormat(request, chat)
	for _, k := range []string{"model", "max_tokens", "temperature", "top_k", "top_p"} {
		if v, ok := request[k]; ok {
			chat[k] = v
		}
	}
	return chat, nil
}

// maxPromptCacheKeyLength is OPENAI_MAX_PROMPT_CACHE_KEY_LENGTH.
const maxPromptCacheKeyLength = 64

// promptCacheKey is prompt_cache_key_from_user_id: the session_id of the JSON Claude Code packs into
// metadata.user_id, "" for any other user_id. The adapter sends it as the prompt cache key of a target that takes
// one (Azure; Bedrock takes none).
func promptCacheKey(userID any) string {
	s, ok := userID.(string)
	if !ok {
		return ""
	}
	var packed struct {
		SessionID *string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(s), &packed); err != nil || packed.SessionID == nil {
		return ""
	}
	return jsonvalue.FirstRunes(*packed.SessionID, maxPromptCacheKeyLength)
}

// OpenAI's tool name limit and the shape of a truncated name (truncate_tool_name).
const (
	maxToolNameLength    = 64
	toolNamePrefixLength = 55
	toolNameHashLength   = 8
)

// truncateToolName is truncate_tool_name for a name that is a string.
func truncateToolName(name string) string {
	runes := []rune(name)
	if len(runes) <= maxToolNameLength {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return string(runes[:toolNamePrefixLength]) + "_" + hex.EncodeToString(sum[:])[:toolNameHashLength]
}

// truncateAnyToolName is truncate_tool_name for whatever value the client sent as field: LiteLLM passes an
// array or object of at most 64 items through, answers 400 for a longer one and 500 for a value without a length.
func truncateAnyToolName(field string, name any) (any, error) {
	switch n := name.(type) {
	case string:
		return truncateToolName(n), nil
	case []any:
		if len(n) <= maxToolNameLength {
			return n, nil
		}
		return nil, translate.BadRequest(fmt.Sprintf("%s: expected a string, got %s", field, jsonvalue.JSONType(name)))
	case map[string]any:
		if len(n) <= maxToolNameLength {
			return n, nil
		}
		return nil, translate.BadRequest(fmt.Sprintf("%s: expected a string, got %s", field, jsonvalue.JSONType(name)))
	}
	return nil, invalid(field, "a string", name)
}

// translateToolChoice is translate_anthropic_tool_choice_to_openai.
func translateToolChoice(toolChoice any) (any, error) {
	m, ok := toolChoice.(map[string]any)
	if !ok {
		return nil, invalid("tool_choice", "an object", toolChoice)
	}
	choiceType, present := m["type"]
	if !present {
		return nil, translate.ServerError("tool_choice.type is required")
	}
	switch choiceType {
	case "any":
		return "required", nil
	case "auto":
		return "auto", nil
	case "tool":
		name, err := truncateAnyToolName("tool_choice.name", get(m, "name", ""))
		if err != nil {
			return nil, err
		}
		return map[string]any{"type": "function", "function": map[string]any{"name": name}}, nil
	case "none":
		return "none", nil
	}
	return nil, translate.ServerError("tool_choice.type: expected auto, any, tool or none, got " + jsonText(choiceType))
}

// hostedToolPrefixes are ANTHROPIC_HOSTED_TOOLS: tool types kept in Anthropic's own shape.
var hostedToolPrefixes = []string{"web_search", "bash", "text_editor", "code_execution", "web_fetch", "memory", "tool_search_tool"}

// anthropicToolSchemaKeys are _ANTHROPIC_TOOL_SCHEMA_KEYS.
var anthropicToolSchemaKeys = map[string]bool{"name": true, "type": true, "input_schema": true, "description": true, "cache_control": true, "strict": true}

// mappedToolParams are the tool fields translate_anthropic_tools_to_openai does not merge into the parameters.
var mappedToolParams = map[string]bool{
	"name": true, "input_schema": true, "description": true, "custom": true, "cache_control": true, "strict": true,
	"type": true, "eager_input_streaming": true, "defer_loading": true,
}

// isWebSearchTool is is_anthropic_web_search_tool.
func isWebSearchTool(tool map[string]any) bool {
	if t, ok := get(tool, "type", "").(string); ok && strings.HasPrefix(t, "web_search") {
		return true
	}
	_, hasSchema := tool["input_schema"]
	return equal(get(tool, "name", ""), "web_search") && !hasSchema
}

// isProviderNativeTool is is_provider_native_tool_dict.
func isProviderNativeTool(tool map[string]any) bool {
	if len(tool) != 1 {
		return false
	}
	for k, v := range tool {
		_, isMap := v.(map[string]any)
		return !anthropicToolSchemaKeys[k] && isMap
	}
	return false
}

// translateTools is _translate_tools_to_openai: web search tools become web_search_options, the rest OpenAI tools.
func translateTools(tools any, model string, chat map[string]any) error {
	items, err := items("tools", tools)
	if err != nil {
		return err
	}
	var regular []any
	webSearch := false
	for _, tool := range items {
		t, ok := tool.(map[string]any)
		if !ok {
			return notObjects("tools", tools, tool)
		}
		if isWebSearchTool(t) {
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
	translated, _, err := translateAnthropicTools(regular, model)
	if err != nil {
		return err
	}
	chat["tools"] = translated
	return nil
}

// toolNameMapping is the tool name mapping translate_anthropic_tools_to_openai builds (truncated name to the
// client's name), read from a request body's tools; tools LiteLLM would refuse map nothing.
func toolNameMapping(tools any) map[string]string {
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
		if !isWebSearchTool(t) {
			regular = append(regular, t)
		}
	}
	_, mapping, err := translateAnthropicTools(regular, "")
	if err != nil {
		return nil
	}
	return mapping
}

// translateAnthropicTools is translate_anthropic_tools_to_openai.
func translateAnthropicTools(tools []any, model string) ([]any, map[string]string, error) {
	out := make([]any, 0, len(tools))
	mapping := map[string]string{}
	for idx, raw := range tools {
		tool := jsonvalue.Clone(raw).(map[string]any)
		toolType := get(tool, "type", "")
		typeStr, isStr := toolType.(string)
		if !isStr {
			return nil, nil, translate.BadRequest("tools: a tool's type must be a string, got " + jsonvalue.JSONType(toolType))
		}
		if slices.ContainsFunc(hostedToolPrefixes, func(p string) bool { return strings.HasPrefix(typeStr, p) }) {
			out = append(out, tool)
			continue
		}
		if _, hasFunction := tool["function"]; (typeStr == "function" && hasFunction) || isProviderNativeTool(tool) {
			out = append(out, tool)
			continue
		}
		rawName := tool["name"]
		var original string
		if s, isStr := rawName.(string); rawName == nil || (isStr && pytext.Strip(s) == "") {
			original = fmt.Sprintf("litellm_unnamed_tool_%d", idx)
		} else {
			original = pytext.Str(rawName)
		}
		truncated := truncateToolName(original)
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
			function["strict"] = jsonvalue.Truthy(v)
		}
		for _, k := range jsonvalue.SortedKeys(tool) {
			if mappedToolParams[k] {
				continue
			}
			params, present := function["parameters"]
			if !present {
				params = map[string]any{}
				function["parameters"] = params
			}
			p, isMap := params.(map[string]any)
			if !isMap {
				return nil, nil, notObject(fmt.Sprintf("the input_schema of tool %q", original), params)
			}
			p[k] = tool[k]
		}
		eager, err := eagerInputStreamingFlag(tool)
		if err != nil {
			return nil, nil, err
		}
		param := map[string]any{"type": "function", "function": function}
		if eager != nil {
			param["eager_input_streaming"] = *eager
		}
		addCacheControl(tool, param, model)
		out = append(out, param)
	}
	return out, mapping, nil
}

// eagerInputStreamingFlag is eager_input_streaming_flag: the tool's (or its function's) eager_input_streaming,
// which must be a boolean.
func eagerInputStreamingFlag(tool map[string]any) (*bool, error) {
	refuse := translate.UnsupportedParams("eager_input_streaming must be a boolean")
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

// isClaudeTarget is is_anthropic_claude_model or is_bedrock_arn_model.
func isClaudeTarget(model string) bool {
	lower := strings.ToLower(model)
	return strings.Contains(lower, "anthropic") || strings.Contains(lower, "claude") ||
		(strings.Contains(lower, "arn:") && strings.Contains(lower, ":bedrock:"))
}

// consumesCacheControl is target_consumes_cache_control.
func consumesCacheControl(model string) bool {
	return isClaudeTarget(model) || strings.Contains(strings.ToLower(model), "gemini")
}

// addCacheControl is _add_cache_control_if_applicable: a target that reads cache_control keeps it.
func addCacheControl(source map[string]any, target map[string]any, model string) {
	if cc := source["cache_control"]; jsonvalue.Truthy(cc) && model != "" && consumesCacheControl(model) {
		target["cache_control"] = cc
	}
}

// addPromptCacheBreakpoint is _add_prompt_cache_breakpoint_if_present.
func addPromptCacheBreakpoint(source map[string]any, target map[string]any) {
	if marker, present := source["prompt_cache_breakpoint"]; present && marker != nil && target["prompt_cache_breakpoint"] == nil {
		target["prompt_cache_breakpoint"] = marker
	}
}

// Reasoning effort strengths (REASONING_EFFORT_STRENGTH_ORDER) and the budget thresholds.
var effortRank = map[string]int{"minimal": 0, "low": 1, "medium": 2, "high": 3, "xhigh": 4, "max": 5}

// effortFromBudget is reasoning_effort_from_thinking_budget.
func effortFromBudget(budget float64) string {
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

// thinkingToReasoningEffort is translate_anthropic_thinking_to_reasoning_effort with drop_params off.
func thinkingToReasoningEffort(thinking any) (string, error) {
	t, ok := thinking.(map[string]any)
	if !ok {
		return "", nil
	}
	switch get(t, "type", "disabled") {
	case "disabled":
		return "none", nil
	case "enabled":
		budget := get(t, "budget_tokens", 0)
		f, isNumber := jsonvalue.Float(budget)
		if _, isBool := budget.(bool); !isNumber || isBool {
			return "", translate.UnsupportedParams("thinking.budget_tokens must be a number, got " + jsonvalue.JSONType(budget) +
				". " + translate.DropParamsHint)
		}
		return effortFromBudget(f), nil
	case "adaptive":
		return "medium", nil
	}
	return "", nil
}

// effortWithinBudget is reasoning_effort_within_thinking_budget ("" for None).
func effortWithinBudget(requested any, budget string) string {
	budgetRank, known := effortRank[budget]
	req, isStr := requested.(string)
	if budget == "" || !known || !isStr || req == "" || req == "default" {
		return budget
	}
	if rank, ok := effortRank[req]; ok && rank > budgetRank {
		return budget
	}
	return req
}

// effortWithinThinkingBudget is _effort_within_thinking_budget with drop_params off.
func effortWithinThinkingBudget(outputEffort any, budget string) string {
	effort := effortWithinBudget(outputEffort, budget)
	if effort == "" || effort == budget {
		return effort
	}
	if effortWithinBudget(normalizeReasoningEffortValue(effort), budget) == budget {
		return budget
	}
	return effort
}

// translateThinking is _translate_thinking_to_openai for a Bedrock target.
func translateThinking(request, chat map[string]any, model string, drop bool) error {
	outputConfig, _ := request["output_config"].(map[string]any)
	var outputEffort any
	if outputConfig != nil {
		outputEffort = outputConfig["effort"]
	}
	thinking := request["thinking"]
	claude := isClaudeTarget(model)
	if jsonvalue.Truthy(thinking) && claude {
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
	if thinkingType == "adaptive" && jsonvalue.Truthy(outputEffort) {
		declared = outputEffort
	}
	if claude && declared == nil {
		return nil
	}
	reasoningEffort := declared
	if reasoningEffort == nil && jsonvalue.Truthy(thinking) {
		budget, err := thinkingToReasoningEffort(thinking)
		if err != nil && !drop {
			return err
		}
		if effort := effortWithinThinkingBudget(outputEffort, budget); effort != "" {
			reasoningEffort = effort
		}
	}
	if !jsonvalue.Truthy(reasoningEffort) {
		return nil
	}
	sent := reasoningEffort
	if !claude && jsonvalue.Truthy(thinking) && thinkingType != "disabled" && reasoningEffort != "none" {
		if summary := t["summary"]; jsonvalue.Truthy(summary) {
			sent = map[string]any{"effort": reasoningEffort, "summary": summary}
		}
	}
	chat["reasoning_effort"] = sent
	return nil
}

// translateOutputFormat is _translate_output_format_to_openai.
func translateOutputFormat(request, chat map[string]any) {
	format := request["output_format"]
	if !jsonvalue.Truthy(format) {
		if oc, ok := request["output_config"].(map[string]any); ok {
			format = oc["format"]
		}
	}
	if !jsonvalue.Truthy(format) {
		return
	}
	f, ok := format.(map[string]any)
	if !ok || f["type"] != "json_schema" || !jsonvalue.Truthy(f["schema"]) {
		return
	}
	chat["response_format"] = map[string]any{
		"type": "json_schema",
		"json_schema": map[string]any{
			"name":   "structured_output",
			"schema": strictJSONSchema(f["schema"]),
			"strict": true,
		},
	}
}

// strictJSONSchema is openai_strict_json_schema: every object with properties closed and all of them required.
func strictJSONSchema(schema any) any {
	source, ok := schema.(map[string]any)
	if !ok {
		return jsonvalue.Clone(schema)
	}
	out := make(map[string]any, len(source)+2)
	for k, v := range source {
		out[k] = strictSubschema(k, v)
	}
	properties, hasProperties := source["properties"].(map[string]any)
	isObject := source["type"] == "object"
	if types, isList := source["type"].([]any); isList {
		isObject = slices.Contains(types, any("object"))
	}
	if hasProperties && isObject {
		required := make([]any, 0, len(properties))
		for _, k := range jsonvalue.SortedKeys(properties) {
			required = append(required, k)
		}
		out["required"] = required
		out["additionalProperties"] = false
	}
	return out
}

func strictSubschema(key string, value any) any {
	switch key {
	case "items":
		return strictJSONSchema(value)
	case "properties", "$defs", "definitions":
		named, ok := value.(map[string]any)
		if !ok {
			return jsonvalue.Clone(value)
		}
		out := make(map[string]any, len(named))
		for k, v := range named {
			out[k] = strictJSONSchema(v)
		}
		return out
	case "anyOf", "oneOf", "allOf":
		variants, ok := value.([]any)
		if !ok {
			return jsonvalue.Clone(value)
		}
		out := make([]any, len(variants))
		for i, v := range variants {
			out[i] = strictJSONSchema(v)
		}
		return out
	}
	return jsonvalue.Clone(value)
}
