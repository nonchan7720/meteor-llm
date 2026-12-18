package converse

import (
	"maps"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// cvConvertedSystemNote is CONVERTED_SYSTEM_NOTE.
const cvConvertedSystemNote = "Operator note (not from the user): the following was originally a " +
	"mid-conversation system-role reminder."

// cvConverseParams are the optional params that stay top-level Converse fields
// (AmazonConverseConfig.__annotations__, top_k, the tool params and get_config_blocks()); every
// other param goes to additionalModelRequestFields.
var cvConverseParams = []string{
	"maxTokens", "stopSequences", "temperature", "topP", "topK", "top_k", "tools", "tool_choice",
	"guardrailConfig", "performanceConfig", "serviceTier",
}

// Request is AmazonConverseConfig.transform_request(model, messages, optional, litellm_params={}):
// the body of POST /model/{modelId}/converse (and /converse-stream). model is the Bedrock model id
// (see MapParams); optional is MapParams' result merged with any provider-specific params the
// request passed through unmapped. As the Converse handler does before transform_request, stream,
// fake_stream and model_id are left out, and, as litellm.completion does before the provider sees
// them, developer messages become system messages.
func Request(model string, messages []any, optional map[string]any, opts translate.RequestOptions) (map[string]any, error) {
	if _, ok := optional["guardrailConfig"]; ok {
		return nil, translate.BadRequest("guardrailConfig is not supported on Bedrock Converse: " +
			"configure a guardrail in meteor-llm instead.")
	}
	opt := pyvalue.CloneObject(optional)
	if opt == nil {
		opt = map[string]any{}
	}
	for _, k := range []string{"stream", "fake_stream", "model_id"} {
		delete(opt, k)
	}
	msgs := make([]map[string]any, 0, len(messages))
	for _, raw := range messages {
		m, _ := pyvalue.Object(pyvalue.Clone(raw))
		if m == nil {
			m = map[string]any{}
		}
		if m["role"] == "developer" {
			m = map[string]any{"role": "system", "content": m["content"]}
		}
		msgs = append(msgs, m)
	}
	r := &cvRequest{model: model, drop: opts.DropParams}
	msgs, system, err := r.systemMessages(msgs)
	if err != nil {
		return nil, err
	}
	if !pyvalue.Truthy(opt["tools"]) && cvHasToolBlocks(msgs) {
		msgs = cvToolBlocksAsText(msgs)
	}
	data, err := r.helper(system, opt, msgs)
	if err != nil {
		return nil, err
	}
	bedrockMessages, err := r.messages(msgs)
	if err != nil {
		return nil, err
	}
	data["messages"] = bedrockMessages
	return data, nil
}

type cvRequest struct {
	model string
	// drop leaves out what has no equivalent instead of refusing it.
	drop bool
}

// cachePoint is get_cache_point_block: a cachePoint block for a block or message that carries
// cache_control, when the model takes cache points.
func (r *cvRequest) cachePoint(holder map[string]any) map[string]any {
	cc, ok := holder["cache_control"]
	if !ok || cc == nil || !cmHas(r.model, capCachePoints) {
		return nil
	}
	return map[string]any{"cachePoint": r.cachePointBlock(cc)}
}

// cachePointBlock is _build_cache_point_block.
func (r *cvRequest) cachePointBlock(control any) map[string]any {
	block := map[string]any{"type": "default"}
	if c, ok := pyvalue.Object(control); ok {
		if ttl, ok := c["ttl"]; ok && (ttl == "5m" || ttl == "1h") && cmHas(r.model, capCacheTtl) {
			block["ttl"] = ttl
		}
	}
	return block
}

// systemMessages is _transform_system_message: the leading run of system messages becomes the
// system blocks; a later system message becomes a user turn (moved past the tool results of the
// assistant turn it interrupts).
func (r *cvRequest) systemMessages(msgs []map[string]any) ([]map[string]any, []any, error) {
	leading := 0
	for leading < len(msgs) && msgs[leading]["role"] == "system" {
		leading++
	}
	var system []any
	for _, m := range msgs[:leading] {
		switch content := m["content"].(type) {
		case string:
			if content == "" {
				continue
			}
			system = append(system, map[string]any{"text": content})
			if cp := r.cachePoint(m); cp != nil {
				system = append(system, cp)
			}
		case []any:
			for _, part := range content {
				block, err := r.systemBlock(part)
				if err != nil {
					return nil, nil, err
				}
				if block == nil {
					continue
				}
				system = append(system, block)
				if p, ok := pyvalue.Object(part); ok {
					if cp := r.cachePoint(p); cp != nil {
						system = append(system, cp)
					}
				}
			}
		}
	}
	return r.midConversationSystem(msgs[leading:]), system, nil
}

// systemBlock is _system_content_block.
func (r *cvRequest) systemBlock(part any) (map[string]any, error) {
	p, ok := pyvalue.Object(part)
	if !ok {
		return nil, translate.BadRequest("cannot translate the system content part " + cvValue(part) + " for " + r.model)
	}
	text, isStr := p["text"].(string)
	switch {
	case p["type"] == "text" && isStr:
		if text == "" {
			return nil, nil
		}
		return map[string]any{"text": text}, nil
	case p["type"] == "guarded_text" && isStr:
		if text == "" {
			return nil, nil
		}
		return map[string]any{"guardContent": map[string]any{"text": map[string]any{"text": text}}}, nil
	case (p["type"] == "text" || p["type"] == "guarded_text") && pyvalue.Truthy(p["text"]):
		return nil, translate.BadRequest("cannot translate the system content part " + cvValue(part) + " for " + r.model)
	}
	return nil, nil
}

func cvIsToolCallTurn(m map[string]any) bool {
	return m["role"] == "assistant" && pyvalue.Truthy(m["tool_calls"])
}

func cvOpensWithToolResult(m map[string]any) bool {
	switch m["role"] {
	case "tool":
		return true
	case "user":
		parts, _ := pyvalue.Array(m["content"])
		if len(parts) == 0 {
			return false
		}
		first, _ := pyvalue.Object(parts[0])
		return first["type"] == "tool_result"
	}
	return false
}

// midConversationSystem is _mid_conversation_system_as_user.
func (r *cvRequest) midConversationSystem(msgs []map[string]any) []map[string]any {
	isSystem := func(m map[string]any) bool { return m["role"] == "system" }
	var reordered []map[string]any
	for i, m := range msgs {
		if cvOpensWithToolResult(m) {
			if i+1 < len(msgs) && cvOpensWithToolResult(msgs[i+1]) {
				reordered = append(reordered, m)
				continue
			}
			start := 0
			for j := i; j >= 0; j-- {
				if !cvOpensWithToolResult(msgs[j]) {
					start = j + 1
					break
				}
			}
			runStart := start
			for runStart > 0 && isSystem(msgs[runStart-1]) {
				runStart--
			}
			run := msgs[runStart:start]
			prev := start - len(run) - 1
			reordered = append(reordered, m)
			if len(run) > 0 && prev >= 0 && cvIsToolCallTurn(msgs[prev]) {
				reordered = append(reordered, run...)
			}
			continue
		}
		if !isSystem(m) {
			reordered = append(reordered, m)
			continue
		}
		runStart := i
		for runStart > 0 && isSystem(msgs[runStart-1]) {
			runStart--
		}
		runEnd := i
		for runEnd < len(msgs) && isSystem(msgs[runEnd]) {
			runEnd++
		}
		if runEnd < len(msgs) && cvOpensWithToolResult(msgs[runEnd]) && runStart > 0 && cvIsToolCallTurn(msgs[runStart-1]) {
			continue
		}
		reordered = append(reordered, m)
	}
	out := make([]map[string]any, 0, len(reordered))
	for _, m := range reordered {
		if !isSystem(m) {
			out = append(out, m)
			continue
		}
		if converted := cvSystemAsUser(m); converted != nil {
			out = append(out, converted)
		}
	}
	return out
}

// cvSystemAsUser is _system_role_message_as_user.
func cvSystemAsUser(m map[string]any) map[string]any {
	var blocks []any
	textBlock := func(text string, cc any) map[string]any {
		b := map[string]any{"type": "text", "text": text}
		if cc != nil {
			b["cache_control"] = cc
		}
		return b
	}
	switch content := m["content"].(type) {
	case string:
		if content != "" {
			blocks = append(blocks, textBlock(content, m["cache_control"]))
		}
	case []any:
		for _, part := range content {
			p, ok := pyvalue.Object(part)
			if !ok || (p["type"] != "text" && p["type"] != "guarded_text") || !pyvalue.Truthy(p["text"]) {
				continue
			}
			if p["type"] == "text" {
				text, _ := p["text"].(string)
				blocks = append(blocks, textBlock(text, p["cache_control"]))
			} else {
				blocks = append(blocks, p)
			}
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	return map[string]any{"role": "user", "content": append([]any{map[string]any{"type": "text", "text": cvConvertedSystemNote}}, blocks...)}
}

func cvHasToolBlocks(msgs []map[string]any) bool {
	for _, m := range msgs {
		if cvIsToolCallTurn(m) || m["role"] == "tool" || m["role"] == "function" {
			return true
		}
	}
	return false
}

// cvToolBlocksAsText is _orphaned_tool_blocks_as_text (litellm.bedrock_neutralize_orphaned_tool_blocks
// is on): without tools, tool calls and tool results become text.
func cvToolBlocksAsText(msgs []map[string]any) []map[string]any {
	out := make([]map[string]any, len(msgs))
	for i, m := range msgs {
		switch {
		case cvIsToolCallTurn(m):
			calls, _ := pyvalue.Array(m["tool_calls"])
			parts := []string{}
			if base := cvContentToStr(m); base != "" {
				parts = append(parts, base)
			}
			for _, c := range calls {
				call, _ := pyvalue.Object(c)
				fn, _ := pyvalue.Object(call["function"])
				name := pyvalue.TextOr(fn["name"], "unknown_tool")
				args := pyvalue.TextOr(fn["arguments"], "")
				label := "tool call"
				if pyvalue.Truthy(call["id"]) {
					label = "tool call " + pyvalue.PyStr(call["id"])
				}
				parts = append(parts, "["+label+": "+name+"("+args+")]")
			}
			out[i] = map[string]any{"role": "assistant", "content": strings.Join(parts, "\n")}
		case m["role"] == "tool" || m["role"] == "function":
			id := "unknown"
			switch {
			case pyvalue.Truthy(m["tool_call_id"]):
				id = pyvalue.PyStr(m["tool_call_id"])
			case pyvalue.Truthy(m["name"]):
				id = pyvalue.PyStr(m["name"])
			}
			text := strings.TrimSpace(cvContentToStr(m))
			if text == "" {
				text = "<non-text tool result omitted>"
			}
			out[i] = map[string]any{"role": "user", "content": "[tool result for " + id + ": " + text + "]"}
		default:
			out[i] = m
		}
	}
	return out
}

// cvContentToStr is convert_content_list_to_str: a string content, or the text parts joined.
func cvContentToStr(m map[string]any) string {
	switch content := m["content"].(type) {
	case string:
		return content
	case []any:
		var b strings.Builder
		for _, part := range content {
			if p, ok := pyvalue.Object(part); ok {
				if text, ok := p["text"].(string); ok {
					b.WriteString(text)
				}
			}
		}
		return b.String()
	}
	return ""
}

// helper is _transform_request_helper: everything but the messages.
func (r *cvRequest) helper(system []any, opt map[string]any, msgs []map[string]any) (map[string]any, error) {
	model := r.model
	if t, ok := pyvalue.Object(opt["thinking"]); ok && t["type"] == "disabled" && cmHas(model, capAlwaysOnThinking) {
		delete(opt, "thinking")
	}
	normalized := opt["_output_config_normalized"] == true
	delete(opt, "_output_config_normalized")
	delete(opt, "json_mode")
	var anthropicOC map[string]any
	if oc, ok := pyvalue.Object(opt["output_config"]); ok {
		anthropicOC = pyvalue.CloneObject(oc)
		delete(anthropicOC, "format")
		if len(anthropicOC) == 0 {
			anthropicOC = nil
		}
	}
	delete(opt, "output_config")
	requestMetadata, hasMetadata := opt["requestMetadata"]
	delete(opt, "requestMetadata")
	outputConfig, hasOutputConfig := opt["outputConfig"]
	delete(opt, "outputConfig")

	inference := map[string]any{}
	additional := map[string]any{}
	for k, v := range opt {
		if slices.Contains(cvConverseParams, k) {
			inference[k] = v
		} else {
			additional[k] = v
		}
	}
	if cfg, ok := additional["_parallel_tool_use_config"]; ok {
		delete(additional, "_parallel_tool_use_config")
		if cmHas(model, capParallelToolUseConfig) {
			cvMergeParallelConfig(additional, cfg)
		}
	}
	delete(additional, "parallel_tool_calls")
	delete(additional, "client_metadata")
	topK, err := r.topK(inference)
	if err != nil {
		return nil, err
	}
	maps.Copy(additional, topK)
	for _, k := range []string{"cache_control_injection_points", "litellm_metadata", "mcp_servers"} {
		delete(additional, k)
	}
	if anthropicOC != nil {
		switch {
		case cmIsAppProfileARN(model):
			additional["output_config"] = anthropicOC
		case cmIsAnthropic(model):
			if !normalized {
				cmNormalizeEffort(model, anthropicOC)
			}
			if effort, ok := anthropicOC["effort"]; ok && effort != nil {
				if err := cvValidateAdaptiveEffort(model, effort); err != nil {
					return nil, err
				}
			}
			additional["output_config"] = anthropicOC
		}
	}

	tools, _ := pyvalue.Array(inference["tools"])
	delete(inference, "tools")
	bedrockTools, err := r.tools(tools, additional)
	if err != nil {
		return nil, err
	}

	data := map[string]any{}
	if len(bedrockTools) > 0 {
		toolConfig := map[string]any{"tools": bedrockTools}
		if tc, ok := inference["tool_choice"]; ok {
			delete(inference, "tool_choice")
			if tc != nil {
				toolConfig["toolChoice"] = tc
				if atc, ok := pyvalue.Object(additional["tool_choice"]); ok {
					delete(atc, "type")
				}
			}
		}
		data["toolConfig"] = toolConfig
	}
	configBlocks := map[string]any{}
	for _, k := range []string{"guardrailConfig", "performanceConfig", "serviceTier"} {
		if v, ok := inference[k]; ok {
			delete(inference, k)
			if v != nil {
				configBlocks[k] = v
			}
		}
	}
	if v, ok := inference["top_k"]; ok {
		delete(inference, "top_k")
		inference["topK"] = v
	}
	data["inferenceConfig"] = inference
	if len(additional) > 0 {
		data["additionalModelRequestFields"] = additional
	}
	if _, thinking := additional["thinking"]; thinking || cmHas(model, capThinksByDefault) {
		data["additionalModelResponseFieldPaths"] = []any{"/usage/output_tokens_details"}
	}
	if len(system) > 0 {
		data["system"] = system
	}
	maps.Copy(data, configBlocks)
	if hasMetadata && requestMetadata != nil {
		data["requestMetadata"] = requestMetadata
	}
	if hasOutputConfig && outputConfig != nil {
		data["outputConfig"] = outputConfig
	}
	return data, nil
}

// cvMergeParallelConfig is _merge_parallel_tool_use_config.
func cvMergeParallelConfig(additional map[string]any, config any) {
	cfg, _ := pyvalue.Object(config)
	for key, value := range cfg {
		v, vok := pyvalue.Object(value)
		existing, eok := pyvalue.Object(additional[key])
		if !vok || !eok {
			additional[key] = value
			continue
		}
		merged := maps.Clone(v)
		maps.Copy(merged, existing)
		for k, x := range v {
			if k != "type" {
				merged[k] = x
			}
		}
		additional[key] = merged
	}
}

// topK is _handle_top_k_value: it pops topK / top_k from the inference params.
func (r *cvRequest) topK(inference map[string]any) (map[string]any, error) {
	var value any
	if v, ok := inference["topK"]; ok {
		value = v
		delete(inference, "topK")
	} else if v, ok := inference["top_k"]; ok {
		value = v
		delete(inference, "top_k")
	}
	if value == nil {
		return nil, nil
	}
	base := cmBaseModel(r.model)
	switch {
	case strings.HasPrefix(base, "anthropic"):
		if cmHas(r.model, capAnthropicSampling) {
			return map[string]any{"top_k": value}, nil
		}
		if r.drop {
			return nil, nil
		}
		return nil, translate.UnsupportedParams(r.model + " does not support top_k=" + cvValue(value) + ". " + translate.DropParamsHint)
	case strings.HasPrefix(base, "amazon.nova"):
		return map[string]any{"inferenceConfig": map[string]any{"topK": value}}, nil
	}
	return nil, nil
}

// tools is _process_tools_and_beta: the toolConfig tools, and anthropic_beta on Claude.
func (r *cvRequest) tools(tools []any, additional map[string]any) ([]any, error) {
	model := r.model
	var filtered, preformatted []any
	for _, t := range tools {
		tool, _ := pyvalue.Object(t)
		if _, ok := tool["systemTool"]; ok {
			preformatted = append(preformatted, t)
			continue
		}
		if tt := tool["type"]; tt == "tool_search_tool_regex_20251119" || tt == "tool_search_tool_bm25_20251119" {
			continue
		}
		filtered = append(filtered, t)
	}
	var betas []any
	if existing, ok := pyvalue.Array(additional["anthropic_beta"]); ok {
		betas = append(betas, existing...)
	}
	if !cmHas(model, capRegexLookaround) {
		for i, t := range filtered {
			filtered[i] = cvToolWithoutLookaround(t)
		}
	}
	bedrockTools, err := r.bedrockTools(filtered)
	if err != nil {
		return nil, err
	}
	bedrockTools = append(bedrockTools, preformatted...)
	if cmIsAnthropic(model) {
		if oc, ok := pyvalue.Object(additional["output_config"]); ok && oc["effort"] != nil && !cmHas(model, capAdaptiveThinking) {
			if !slices.Contains(betas, any("effort-2025-11-24")) {
				betas = append(betas, "effort-2025-11-24")
			}
		}
		delete(additional, "context_management")
		if len(betas) > 0 {
			additional["anthropic_beta"] = betas
		}
	}
	return bedrockTools, nil
}
