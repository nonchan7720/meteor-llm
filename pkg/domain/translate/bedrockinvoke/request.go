package bedrockinvoke

import (
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// anthropicVersion is the anthropic_version Bedrock's InvokeModel takes for Claude.
const anthropicVersion = "bedrock-2023-05-31"

// optionalParams are the fields of a Messages request LiteLLM reads (AnthropicMessagesRequestOptionalParams);
// the others, and those that are null, are not read at all.
var optionalParams = []string{
	"max_tokens", "metadata", "stop_sequences", "stream", "system", "temperature", "thinking", "tool_choice",
	"tools", "top_k", "inference_geo", "top_p", "mcp_servers", "context_management", "compaction", "container",
	"output_format", "speed", "output_config", "cache_control", "reasoning_effort", "safeguards", "service_tier",
	"thread", "diagnostics",
}

// invokeFields are the fields InvokeModel takes for Claude (BedrockInvokeAnthropicMessagesRequest); the
// others are dropped last.
var invokeFields = []string{
	"anthropic_version", "max_tokens", "messages", "anthropic_beta", "system", "stop_sequences", "temperature",
	"top_p", "top_k", "tools", "tool_choice", "thinking", "metadata", "output_config", "safeguards",
	"context_management", "compaction",
}

// dropParamsHint is LiteLLM's DROP_UNSUPPORTED_PARAMS_HINT.
const dropParamsHint = "To drop unsupported params, set `litellm.drop_params = True`, or `drop_params: true` " +
	"under `litellm_settings` in the proxy config."

// InvokeRequest is the InvokeModel body of a Messages request (body, as decoded with json.Number numbers) to the
// Bedrock model id model (an id, a cross-region inference profile id or an ARN), with the client's
// anthropic-beta in header, as LiteLLM's AmazonAnthropicClaudeMessagesConfig makes it. A request LiteLLM
// refuses is a *hook.HTTPError with LiteLLM's status and message; with opts.DropParams, what the model
// cannot serve is left out instead. body is not changed.
func InvokeRequest(model string, body map[string]any, header http.Header, opts translate.RequestOptions) (map[string]any, error) {
	if body["max_tokens"] == nil {
		// the proxy's own check, before it routes the request
		return nil, &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "anthropic_messages: Missing required parameter: 'max_tokens'."}
	}
	if err := refuseUnsupported(body, opts.DropParams); err != nil {
		return nil, err
	}
	c := modelCapabilities(model)
	params := map[string]any{}
	for _, k := range optionalParams {
		if v := body[k]; v != nil {
			params[k] = pyvalue.Clone(v)
		}
	}
	if metadata, ok := params["metadata"].(map[string]any); ok {
		// the proxy forwards only metadata.user_id
		params["metadata"] = map[string]any{}
		if v, ok := metadata["user_id"]; ok {
			params["metadata"] = map[string]any{"user_id": v}
		}
	}
	if opts.DropParams {
		dropParams(c, params)
	} else if err := checkParams(model, c, params); err != nil {
		return nil, err
	}
	messages := pyvalue.Clone(body["messages"])
	requestedThinking := params["thinking"]

	clampReasoningEffort(c, params)
	maxTokens := params["max_tokens"]
	delete(params, "max_tokens")
	if err := translateThinking(model, c, params, maxTokens, opts.DropParams); err != nil {
		return nil, err
	}
	if system, ok := params["system"]; ok {
		if filtered := withoutBillingHeader(system); filtered != nil {
			params["system"] = filtered
		} else {
			delete(params, "system")
		}
	}
	if cm, ok := params["context_management"]; ok {
		if mapped := anthropicContextManagement(cm); mapped != nil {
			params["context_management"] = mapped
		}
	}
	if list, ok := messages.([]any); ok {
		if !slices.ContainsFunc(pyvalue.Maps(params["tools"]), func(t map[string]any) bool { return t["type"] == "advisor_20260301" }) {
			list = withoutAdvisorExchanges(list)
		}
		list = withoutEncryptedReasoning(list)
		if strings.Contains(strings.ToLower(model), "claude") {
			list = withoutUnsignedThinking(list)
		}
		messages = list
	}

	req := maps.Clone(params)
	req["messages"] = messages
	req["max_tokens"] = maxTokens
	if displayUpdates(requestedThinking) {
		if th := pyvalue.Map(req["thinking"]); th != nil && th["type"] == "adaptive" {
			th = maps.Clone(th)
			th["display"] = "updates"
			req["thinking"] = th
		}
	}
	normalizeSystemMessages(c, req)
	if err := refuseWebSearch(model, req); err != nil {
		return nil, err
	}
	req["anthropic_version"] = anthropicVersion
	delete(req, "stream")
	ensureThinkingForClearThinking(model, c, req)
	dropCacheScope(req)
	if oc, ok := req["output_config"].(map[string]any); ok {
		req["output_config"] = maps.Clone(oc)
	}
	structuredOutput(c, req)
	clampEffort(c, pyvalue.Map(req["output_config"]))
	stripUnsupportedOutputConfig(c, req)
	normalizeTools(req)

	invokeBetas, err := betas(model, c, params, req, header)
	if err != nil {
		return nil, err
	}
	if len(invokeBetas) > 0 {
		req["anthropic_beta"] = invokeBetas
	}
	if compaction, ok := req["compaction"]; ok {
		if _, isMap := compaction.(map[string]any); !isMap || !slices.Contains(invokeBetas, "compact-2026-09-04") {
			delete(req, "compaction")
		}
	}
	if tools, ok := req["tools"].([]any); ok && len(pyvalue.Maps(tools)) == len(tools) {
		out := make([]any, len(tools))
		for i, t := range pyvalue.Maps(tools) {
			t = maps.Clone(t)
			delete(t, "eager_input_streaming")
			out[i] = t
		}
		req["tools"] = out
	}
	for k := range req {
		if !slices.Contains(invokeFields, k) {
			delete(req, k)
		}
	}
	return req, nil
}

// refuseUnsupported is the proxy's refusal of a message thread and of diagnostics, which Bedrock does not
// serve. With drop only a thread to continue is refused; the rest is served without them.
func refuseUnsupported(body map[string]any, drop bool) error {
	if thread := body["thread"]; thread != nil {
		if pyvalue.Map(thread)["type"] == "continue" {
			return &hook.HTTPError{StatusCode: http.StatusNotFound, Detail: "litellm.NotFoundError: BedrockException - " +
				threadError("not_found_error", "thread_not_found", "message threads are not supported for provider bedrock, "+
					"so this thread cannot be continued. Send the full conversation to start over")}
		}
		if drop {
			return nil
		}
		return bedrockBadRequest(threadError("invalid_request_error", "thread_unsupported_request",
			"message threads are not supported for provider bedrock. Send the request without thread, or set "+
				"drop_params to serve it without a server-side thread"))
	}
	if body["diagnostics"] != nil && !drop {
		return unsupportedParams("diagnostics is not supported for provider bedrock. Send the request without " +
			"diagnostics, or set drop_params to drop it")
	}
	return nil
}

// threadError is the error body LiteLLM answers a message thread with, as its json.dumps writes it.
func threadError(typ, code, message string) string {
	return `{"type": "error", "error": {"type": "` + typ + `", "message": ` + pyvalue.PyDumps(message) +
		`, "details": {"error_code": "` + code + `"}}}`
}

// checkParams refuses the parameters the model does not take (speed, and the sampling parameters of a
// model that removed them), as LiteLLM's get_requested_anthropic_messages_optional_param does.
func checkParams(model string, c capabilities, params map[string]any) error {
	if v, ok := params["speed"]; ok {
		// fast mode is the Anthropic API's alone
		return unsupportedParams(model + " does not support speed=" + pyvalue.PyRepr(v) + ". " + dropParamsHint)
	}
	for _, p := range []string{"temperature", "top_p", "top_k"} {
		v, ok := params[p]
		if !ok || c.sampling || (p == "temperature" && isOne(v)) {
			continue
		}
		hint := ""
		if p == "temperature" {
			hint = "Only temperature=1 is supported. "
		}
		return unsupportedParams(model + " does not support " + p + "=" + pyvalue.PyStr(v) + ". " + hint + dropParamsHint)
	}
	return nil
}

// dropParams takes out the parameters checkParams refuses.
func dropParams(c capabilities, params map[string]any) {
	delete(params, "speed")
	for _, p := range []string{"temperature", "top_p", "top_k"} {
		if v, ok := params[p]; ok && !c.sampling && (p != "temperature" || !isOne(v)) {
			delete(params, p)
		}
	}
}

// isOne is Python's v == 1.
func isOne(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	f, ok := pyvalue.Float(v)
	return ok && f == 1
}

func badRequest(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "litellm.BadRequestError: " + message}
}

// bedrockBadRequest is a 400 LiteLLM's Bedrock transformation raises itself, which it names as Bedrock's.
func bedrockBadRequest(message string) error {
	return badRequest("BedrockException - " + message)
}

func unsupportedParams(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "litellm.UnsupportedParamsError: " + message}
}

// refuseWebSearch refuses Anthropic's server-side web search tool, which Bedrock cannot run.
func refuseWebSearch(model string, req map[string]any) error {
	for _, t := range pyvalue.Maps(req["tools"]) {
		typ, _ := t["type"].(string)
		if strings.HasPrefix(typ, "web_search_") {
			return badRequest("Bedrock does not support Anthropic's server-side web search tool (tool type '" + typ +
				"', model '" + model + "'). To use web search with this model, enable LiteLLM's web search " +
				"interception so the proxy executes the search instead: " +
				"https://docs.litellm.ai/docs/integrations/websearch_interception. Alternatively, remove the " +
				"web_search tool from the request.")
		}
	}
	return nil
}

// dropCacheScope drops the scope of each cache_control of the tools, the system blocks and the message
// blocks, which Bedrock refuses. Unlike LiteLLM, the ttl is kept on every model (see the package doc).
func dropCacheScope(req map[string]any) {
	blocks := pyvalue.Maps(req["tools"])
	blocks = append(blocks, pyvalue.Maps(req["system"])...)
	for _, m := range pyvalue.Maps(req["messages"]) {
		blocks = append(blocks, pyvalue.Maps(m["content"])...)
	}
	for _, b := range blocks {
		if cc, ok := b["cache_control"].(map[string]any); ok {
			delete(cc, "scope")
		}
	}
}
