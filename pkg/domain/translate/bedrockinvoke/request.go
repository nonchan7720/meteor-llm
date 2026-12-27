package bedrockinvoke

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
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

// Invocation is what LiteLLM makes of a Messages request it sends to InvokeModel.
type Invocation struct {
	// Body is the InvokeModel body.
	Body map[string]any
	// Logged is the request as LiteLLM logs it. Its messages and system are Body's, once there is one
	// (model_call_details.update(request_body)); its parameters are the client's, less those dropped
	// before the translation, their tools shaped as sent (LiteLLM shapes the client's in place).
	Logged map[string]any
}

// InvokeRequest is the InvokeModel body of a Messages request (body, as decoded with json.Number numbers) to the
// Bedrock model id model (an id, a cross-region inference profile id or an ARN), with the client's
// anthropic-beta in header, as LiteLLM's AmazonAnthropicClaudeMessagesConfig makes it. A request LiteLLM
// refuses is a *hook.HTTPError with LiteLLM's status, the Invocation then holding the request it logs once
// it got as far as shaping it; with opts.DropParams, what the model cannot serve is left out instead. body
// is not changed.
func InvokeRequest(model string, body map[string]any, header http.Header, opts translate.RequestOptions) (Invocation, error) {
	var out Invocation
	if body["max_tokens"] == nil {
		// the proxy's own check, before it routes the request (a ProxyException)
		return out, &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "ProxyMissingRequiredParamError",
			Refused: hook.RefusedBeforeDefaults, Detail: "missing required parameter: max_tokens"}
	}
	if err := refuseUnsupported(body, opts.DropParams); err != nil {
		return out, err
	}
	c := modelCapabilities(model)
	params := map[string]any{}
	for _, k := range optionalParams {
		if v := body[k]; v != nil {
			params[k] = jsonvalue.Clone(v)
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
		return out, err
	}
	sanitizeCacheControl(jsonvalue.Maps(params["tools"]), c.cacheTTL)
	normalizeTools(params)
	out.Logged = loggedRequest(body, params)
	messages := jsonvalue.Clone(body["messages"])
	requestedThinking := params["thinking"]

	clampReasoningEffort(c, params)
	maxTokens := params["max_tokens"]
	delete(params, "max_tokens")
	if err := translateThinking(model, c, params, maxTokens, opts.DropParams); err != nil {
		return out, err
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
		if !slices.ContainsFunc(jsonvalue.Maps(params["tools"]), func(t map[string]any) bool { return t["type"] == "advisor_20260301" }) {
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
		if th := jsonvalue.Map(req["thinking"]); th != nil && th["type"] == "adaptive" {
			th = maps.Clone(th)
			th["display"] = "updates"
			req["thinking"] = th
		}
	}
	normalizeSystemMessages(c, req)
	if err := refuseWebSearch(model, req); err != nil {
		return out, err
	}
	req["anthropic_version"] = anthropicVersion
	delete(req, "stream")
	ensureThinkingForClearThinking(model, c, req)
	sanitizeCacheControl(promptBlocks(req), c.cacheTTL)
	if oc, ok := req["output_config"].(map[string]any); ok {
		req["output_config"] = maps.Clone(oc)
	}
	structuredOutput(c, req, opts.Client)
	clampEffort(c, jsonvalue.Map(req["output_config"]))
	stripUnsupportedOutputConfig(c, req)

	invokeBetas, err := betas(model, c, params, req, header)
	if err != nil {
		return out, err
	}
	if len(invokeBetas) > 0 {
		req["anthropic_beta"] = invokeBetas
	}
	if compaction, ok := req["compaction"]; ok {
		if _, isMap := compaction.(map[string]any); !isMap || !slices.Contains(invokeBetas, "compact-2026-09-04") {
			delete(req, "compaction")
		}
	}
	if tools, ok := req["tools"].([]any); ok && len(jsonvalue.Maps(tools)) == len(tools) {
		sent := make([]any, len(tools))
		for i, t := range jsonvalue.Maps(tools) {
			t = maps.Clone(t)
			delete(t, "eager_input_streaming")
			sent[i] = t
		}
		req["tools"] = sent
	}
	for k := range req {
		if !slices.Contains(invokeFields, k) {
			delete(req, k)
		}
	}
	out.Body = req
	out.Logged["messages"] = req["messages"]
	if system, ok := req["system"]; ok {
		out.Logged["system"] = system
	}
	return out, nil
}

// loggedRequest is the request LiteLLM logs of body until its messages are the ones sent: the parameters
// params kept of it (get_requested_anthropic_messages_optional_param) as the client wrote them, but for the
// tools, shaped in place. What a provider without message threads or diagnostics drops is not among them,
// nor is service_tier, which LiteLLM drops for every provider but Anthropic.
func loggedRequest(body, params map[string]any) map[string]any {
	logged := map[string]any{"messages": body["messages"]}
	for k := range params {
		logged[k] = body[k]
	}
	if tools, ok := params["tools"]; ok {
		logged["tools"] = tools
	}
	for _, k := range []string{"service_tier", "thread", "diagnostics"} {
		delete(logged, k)
	}
	return logged
}

// refuseUnsupported is the proxy's refusal of a message thread and of diagnostics, which Bedrock does not
// serve. With drop only a thread to continue is refused; the rest is served without them.
func refuseUnsupported(body map[string]any, drop bool) error {
	if thread := body["thread"]; thread != nil {
		if err := translate.RefuseThread("Bedrock", jsonvalue.Map(thread)["type"] == "continue", drop); err != nil {
			return err
		}
	}
	if body["diagnostics"] != nil && !drop {
		return translate.UnsupportedParams("diagnostics is not supported for provider bedrock. " + translate.DropParamsHint)
	}
	return nil
}

// checkParams refuses the parameters the model does not take (speed, and the sampling parameters of a
// model that removed them), as LiteLLM's get_requested_anthropic_messages_optional_param does.
func checkParams(model string, c capabilities, params map[string]any) error {
	if v, ok := params["speed"]; ok {
		// fast mode is the Anthropic API's alone
		return translate.UnsupportedParams(model + " does not support speed=" + jsonText(v) + ". " + translate.DropParamsHint)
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
		return translate.UnsupportedParams(model + " does not support " + p + "=" + jsonText(v) + ". " + hint + translate.DropParamsHint)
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
	f, ok := jsonvalue.Float(v)
	return ok && f == 1
}

// jsonText is v as JSON, for a message.
func jsonText(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return jsonvalue.JSONType(v)
	}
	return string(b)
}

// refuseWebSearch refuses Anthropic's server-side web search tool, which Bedrock cannot run.
func refuseWebSearch(model string, req map[string]any) error {
	for _, t := range jsonvalue.Maps(req["tools"]) {
		typ, _ := t["type"].(string)
		if strings.HasPrefix(typ, "web_search_") {
			return translate.BadRequest("Bedrock cannot run Anthropic's server-side web search tool (" + typ + ", model " +
				model + "). Remove the web search tool from the request.")
		}
	}
	return nil
}

// promptBlocks are the system blocks and the message blocks of req.
func promptBlocks(req map[string]any) []map[string]any {
	blocks := jsonvalue.Maps(req["system"])
	for _, m := range jsonvalue.Maps(req["messages"]) {
		blocks = append(blocks, jsonvalue.Maps(m["content"])...)
	}
	return blocks
}

// sanitizeCacheControl takes out of the cache_control of each block, in place, what Bedrock refuses, as
// LiteLLM's _remove_ttl_from_cache_control: its scope, and its ttl unless the model takes one (cacheTTL)
// and it is one Bedrock knows.
func sanitizeCacheControl(blocks []map[string]any, cacheTTL bool) {
	for _, b := range blocks {
		cc, ok := b["cache_control"].(map[string]any)
		if !ok {
			continue
		}
		delete(cc, "scope")
		if ttl := cc["ttl"]; !cacheTTL || ttl != "5m" && ttl != "1h" {
			delete(cc, "ttl")
		}
	}
}
