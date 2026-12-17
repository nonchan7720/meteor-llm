package converse

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// LiteLLM constants the parameter mapping reads.
const (
	defaultMaxTokens         = 4096 // DEFAULT_MAX_TOKENS
	minThinkingBudget        = 1024 // BEDROCK_MIN_THINKING_BUDGET_TOKENS, ANTHROPIC_MIN_THINKING_BUDGET_TOKENS
	openAICompatMinMaxTokens = 16   // BEDROCK_OPENAI_COMPAT_MIN_MAX_TOKENS
	responseFormatToolName   = "json_tool_call"
	unforcedToolDescription  = "When you are ready to answer, call this tool with your final answer as its input. " +
		"Do not reply in plain text."
)

// effortBudgets are the DEFAULT_REASONING_EFFORT_*_THINKING_BUDGET values map_reasoning_effort
// uses (minimal is raised to the 1024 minimum).
var effortBudgets = map[string]int64{
	"minimal": minThinkingBudget, "low": 1024, "medium": 2048, "high": 4096, "xhigh": 8192, "max": 16384,
}

// outputConfigEffort is REASONING_EFFORT_TO_OUTPUT_CONFIG_EFFORT.
var outputConfigEffort = map[string]string{
	"minimal": "low", "low": "low", "medium": "medium", "high": "high", "xhigh": "xhigh", "max": "max",
}

// serviceTiers is BEDROCK_SERVICE_TIERS.
var serviceTiers = []string{"default", "flex", "priority", "reserved"}

// paramOrder is the order MapParams applies the request's parameters in, which is the order
// LiteLLM's map_openai_params sees them: get_optional_params collects the OpenAI parameters in its
// signature order, then the provider-specific ones in the order the client sent them. A decoded Go
// map has no order, so those last ones (which do not interact) come in a fixed order.
var paramOrder = []string{
	"temperature", "top_p", "stream", "stop", "max_tokens", "max_completion_tokens", "response_format",
	"tools", "tool_choice", "parallel_tool_calls", "reasoning_effort", "thinking", "web_search_options",
	"output_config", "context_management", "requestMetadata", "service_tier",
}

// MapParams is AmazonConverseConfig.map_openai_params(chat, {}, model, drop_params=False): it maps
// the OpenAI Chat Completions parameters of a request to the optional params transform_request
// takes. model is the Bedrock model id the Converse handler passes on: the deployment's model with
// LiteLLM's "bedrock/" provider and "converse/" route prefixes removed, e.g.
// "us.anthropic.claude-sonnet-4-5-20250929-v1:0" or an inference profile ARN. Parameters LiteLLM's
// map_openai_params does not read (user, metadata, n, ...) are ignored; get_optional_params' check
// against SupportedParams is the caller's. Errors are *hook.HTTPError with LiteLLM's message.
func MapParams(model string, chat map[string]any, opts translate.RequestOptions) (map[string]any, error) {
	chat, _ = jsonvalue.Clone(chat).(map[string]any)
	m := &mapper{model: model, chat: chat, out: map[string]any{}, drop: opts.DropParams}
	if err := m.run(); err != nil {
		return nil, err
	}
	return m.out, nil
}

type mapper struct {
	model string
	chat  map[string]any
	out   map[string]any
	// drop leaves out what has no equivalent instead of refusing it.
	drop bool
}

func (m *mapper) run() error {
	model, chat, out := m.model, m.chat, m.out
	if tools, ok := jsonvalue.Array(chat["tools"]); ok {
		chat["tools"] = withoutHostedMCP(tools)
	}
	for _, param := range paramOrder {
		value, ok := chat[param]
		if !ok {
			continue
		}
		if err := m.apply(param, value); err != nil {
			return err
		}
	}
	if !strings.Contains(model, "gpt-oss") && !cmIsNova2(model) {
		clampThinkingBudget(out)
		if thinkingEnabled(out) && !hasMaxTokens(chat) {
			if thinking, ok := jsonvalue.Object(out["thinking"]); ok {
				if budget, ok := jsonvalue.Integer(thinking["budget_tokens"]); ok {
					out["maxTokens"] = budget + defaultMaxTokens
				}
			}
		}
	}
	if thinkingEnabled(out) {
		if tc, ok := jsonvalue.Object(out["tool_choice"]); ok {
			_, isAny := tc["any"]
			_, isTool := tc["tool"]
			if isAny || isTool {
				out["tool_choice"] = map[string]any{"auto": map[string]any{}}
			}
		}
	}
	return nil
}

func (m *mapper) apply(param string, value any) error {
	model, chat, out := m.model, m.chat, m.out
	switch param {
	case "response_format":
		if rf, ok := jsonvalue.Object(value); ok {
			return m.responseFormat(rf)
		}
	case "max_tokens", "max_completion_tokens":
		if n, ok := pytext.Int(value); ok && cmMinMaxTokens.MatchString(model) {
			out["maxTokens"] = max(n, openAICompatMinMaxTokens)
		} else {
			out["maxTokens"] = value
		}
	case "stream":
		out["stream"] = value
	case "stop":
		if cmRejectsStopSequences(model) {
			return nil
		}
		if s, ok := value.(string); ok {
			if s == "" {
				return nil
			}
			value = []any{s}
		}
		out["stopSequences"] = value
	case "temperature", "top_p":
		key := param
		if param == "top_p" {
			key = "topP"
		}
		switch {
		case cmIsAnthropic(model):
			if cmHas(model, capAnthropicSampling) || (param == "temperature" && equalsOne(value)) {
				out[key] = value
				return nil
			}
			if m.drop {
				return nil
			}
			hint := ""
			if param == "temperature" {
				hint = "Only temperature=1 is supported. "
			}
			return translate.UnsupportedParams(model + " does not support " + param + "=" + describeValue(value) + ". " + hint + translate.DropParamsHint)
		case !cmHas(model, capSampling):
			if m.drop {
				return nil
			}
			return translate.UnsupportedParams(model + " does not support " + param + "=" + describeValue(value) + ". " + translate.DropParamsHint)
		default:
			out[key] = value
		}
	case "tools":
		if tools, ok := jsonvalue.Array(value); ok {
			addTools(out, tools)
			if strings.Contains(model, "meta.llama3-3-70b-instruct-v1:0") && chat["stream"] == true {
				out["fake_stream"] = true
			}
		}
	case "tool_choice":
		tc, err := mapToolChoice(model, value, m.drop)
		if err != nil {
			return err
		}
		if tc != nil {
			out["tool_choice"] = tc
		}
	case "parallel_tool_calls":
		out["_parallel_tool_use_config"] = map[string]any{
			"tool_choice": map[string]any{"type": "auto", "disable_parallel_tool_use": !jsonvalue.Truthy(value)},
		}
	case "thinking":
		return m.thinking(value)
	case "reasoning_effort":
		effort, ok := value.(string)
		if !ok || cmIsDeepseekR1(model) {
			return nil
		}
		if cmIsOpenAIGPT(model) && cmEffortDisabled(model, effort) {
			if m.drop {
				return nil
			}
			return translate.UnsupportedParams(model + " does not support reasoning_effort=" + effort + ". " + translate.DropParamsHint)
		}
		return m.reasoningEffort(effort)
	case "output_config":
		if oc, ok := jsonvalue.Object(value); ok {
			mapped := jsonvalue.CloneObject(oc)
			cmNormalizeEffort(model, mapped)
			out["output_config"] = mapped
		}
	case "context_management":
		// Not ported (see the package documentation): the value is kept as given, as LiteLLM does
		// for the Anthropic-native dict shape; transform_request drops it.
		if _, ok := value.(map[string]any); ok {
			out["context_management"] = value
		}
	case "requestMetadata":
		if md, ok := jsonvalue.Object(value); ok {
			out["requestMetadata"] = md
		}
	case "service_tier":
		return m.serviceTier(value)
	case "web_search_options":
		if _, ok := jsonvalue.Object(value); ok && strings.Contains(strings.ToLower(model), "nova") {
			addTools(out, []any{map[string]any{"systemTool": map[string]any{"name": "nova_grounding"}}})
		}
	}
	return nil
}

// withoutHostedMCP drops hosted MCP tools (tool_params_without_hosted_mcp with the "drops"
// handling Bedrock uses).
func withoutHostedMCP(tools []any) []any {
	out := make([]any, 0, len(tools))
	for _, t := range tools {
		if tool, ok := jsonvalue.Object(t); ok && tool["type"] == "mcp" {
			continue
		}
		out = append(out, t)
	}
	return out
}

// addTools is _add_tools_to_optional_params.
func addTools(out map[string]any, tools []any) {
	existing, _ := jsonvalue.Array(out["tools"])
	out["tools"] = append(append([]any{}, existing...), tools...)
}

// mapToolChoice is map_tool_choice_values; with drop, tool_choice none is left out (nil) and a
// forced tool use the model cannot honour becomes auto.
func mapToolChoice(model string, value any, drop bool) (any, error) {
	auto := map[string]any{"auto": map[string]any{}}
	switch v := value.(type) {
	case string:
		switch v {
		case "none":
			if drop {
				return nil, nil
			}
			return nil, translate.UnsupportedParams("Bedrock does not support tool_choice=none. " + translate.DropParamsHint)
		case "required":
			if downgraded, err := forcedToolUse(model, drop); downgraded || err != nil {
				return auto, err
			}
			return map[string]any{"any": map[string]any{}}, nil
		case "auto":
			return auto, nil
		}
	case map[string]any:
		if downgraded, err := forcedToolUse(model, drop); downgraded || err != nil {
			return auto, err
		}
		fn, _ := jsonvalue.Object(v["function"])
		name, _ := fn["name"].(string)
		return map[string]any{"tool": map[string]any{"name": validToolName(name)}}, nil
	}
	return nil, translate.UnsupportedParams("Bedrock does not support tool_choice=" + describeValue(value) +
		": it takes auto, required or a named tool. " + translate.DropParamsHint)
}

// forcedToolUse is whether a forced tool use on the model becomes auto: on a model that cannot
// force it, with drop; without, it is refused.
func forcedToolUse(model string, drop bool) (bool, error) {
	if !cmHas(model, capForcedToolUseUnsupported) {
		return false, nil
	}
	if drop {
		return true, nil
	}
	return false, translate.UnsupportedParams(model + " does not support forced tool use (tool_choice=required or a named tool). " +
		"Use tool_choice=auto and tell the model in the prompt when to call the tool, or set " +
		"`drop_params: true` to downgrade it to auto.")
}

func (m *mapper) thinking(value any) error {
	model, chat, out := m.model, m.chat, m.out
	if cmIsDeepseek(model) || cmIsOpenAIGPT(model) {
		return nil
	}
	if t, ok := jsonvalue.Object(value); ok && t["type"] == "adaptive" && !cmHas(model, capAdaptiveThinking) {
		maxTokens := chat["max_completion_tokens"]
		if !jsonvalue.Truthy(maxTokens) {
			maxTokens = chat["max_tokens"]
		}
		thinking := map[string]any{"type": "enabled", "budget_tokens": effortBudgets["medium"]}
		if capped, ok := capThinkingBudget(thinking, maxTokens); ok {
			out["thinking"] = capped
		}
		return nil
	}
	out["thinking"] = value
	return translateLegacyThinking(model, out, m.drop)
}

// capThinkingBudget is cap_thinking_budget_to_max_tokens; false means thinking is dropped.
func capThinkingBudget(thinking map[string]any, maxTokens any) (map[string]any, bool) {
	budget, ok := pytext.Int(thinking["budget_tokens"])
	maxN, isInt := pytext.Int(maxTokens)
	if maxTokens == nil || !ok || !isInt {
		return thinking, true
	}
	if maxN <= minThinkingBudget {
		return nil, false
	}
	if budget < maxN {
		return thinking, true
	}
	return map[string]any{"type": getOr(thinking, "type", "enabled"), "budget_tokens": maxN - 1}, true
}

// translateLegacyThinking is translate_legacy_thinking_for_adaptive_model. A budget that is no
// number is refused, or with drop left out: the model then picks the effort.
func translateLegacyThinking(model string, out map[string]any, drop bool) error {
	if !cmHas(model, capAdaptiveThinking) || cmHas(model, capLegacyThinking) {
		return nil
	}
	thinking, ok := jsonvalue.Object(out["thinking"])
	if !ok || thinking["type"] != "enabled" {
		return nil
	}
	budget, err := legacyBudget(getOr(thinking, "budget_tokens", int64(0)))
	if err != nil && !drop {
		return err
	}
	adaptive := map[string]any{}
	for k, v := range thinking {
		if k != "type" && k != "budget_tokens" && k != "display" {
			adaptive[k] = v
		}
	}
	adaptive["type"] = "adaptive"
	if d := thinking["display"]; d == "summarized" || d == "omitted" {
		adaptive["display"] = d
	}
	out["thinking"] = adaptive
	if err != nil {
		return nil
	}
	effort := "low"
	switch {
	case budget >= effortBudgets["xhigh"] && cmHas(model, capEffortXhigh):
		effort = "xhigh"
	case budget >= effortBudgets["high"]:
		effort = "high"
	case budget >= effortBudgets["medium"]:
		effort = "medium"
	}
	oc := map[string]any{"effort": effort}
	if existing, ok := jsonvalue.Object(out["output_config"]); ok {
		maps.Copy(oc, existing)
	}
	out["output_config"] = oc
	return nil
}

// legacyBudget is the legacy thinking budget as a number.
func legacyBudget(v any) (int64, error) {
	if _, isBool := v.(bool); !isBool {
		if f, ok := jsonvalue.Float(v); ok {
			return int64(f), nil
		}
		if s, ok := v.(string); ok {
			if n, ok := parseInt(s); ok {
				return n, nil
			}
		}
	}
	return 0, translate.UnsupportedParams("thinking.budget_tokens must be a number, got " + jsonvalue.JSONType(v) + ". " + translate.DropParamsHint)
}

func (m *mapper) reasoningEffort(effort string) error {
	model, out := m.model, m.out
	switch {
	case strings.Contains(model, "gpt-oss") || strings.Contains(model, "deepseek") || cmHas(model, capUnknown):
		out["reasoning_effort"] = effort
	case cmIsOpenAIGPT(model):
		out["reasoning"] = map[string]any{"effort": effort}
	case cmIsNova2(model):
		if effort != "low" && effort != "medium" && effort != "high" {
			return translate.BadRequest("Nova 2 models do not take reasoning_effort " + strconv.Quote(effort) + ": they take low, medium or high")
		}
		out["reasoningConfig"] = map[string]any{"type": "enabled", "maxReasoningEffort": effort}
	default:
		mapped, err := mapReasoningEffort(model, effort)
		if err != nil {
			return err
		}
		if mapped == nil || mapped["type"] == "disabled" {
			delete(out, "thinking")
			delete(out, "output_config")
		}
		if mapped == nil {
			return nil
		}
		out["thinking"] = mapped
		if mapped["type"] == "disabled" || !cmHas(model, capAdaptiveThinking) {
			return nil
		}
		mappedEffort, ok := outputConfigEffort[effort]
		if !ok {
			return translate.BadRequest("invalid reasoning_effort " + strconv.Quote(effort) + ": it must be one of minimal, low, medium, high, xhigh, max or none")
		}
		oc, ok := jsonvalue.Object(out["output_config"])
		if !ok {
			oc = map[string]any{}
		}
		if _, set := oc["effort"]; !set {
			oc["effort"] = mappedEffort
		}
		cmNormalizeEffort(model, oc)
		if err := validateAdaptiveEffort(model, oc["effort"]); err != nil {
			return err
		}
		out["output_config"] = oc
		out["_output_config_normalized"] = true
	}
	return nil
}

// mapReasoningEffort is AnthropicConfig.map_reasoning_effort for Bedrock.
func mapReasoningEffort(model, effort string) (map[string]any, error) {
	if effort == "none" {
		if cmHas(model, capThinksByDefault) && !cmHas(model, capAlwaysOnThinking) {
			return map[string]any{"type": "disabled"}, nil
		}
		return nil, nil
	}
	if cmHas(model, capAdaptiveThinking) {
		return map[string]any{"type": "adaptive", "display": "summarized"}, nil
	}
	budget, ok := effortBudgets[effort]
	if !ok {
		return nil, translate.BadRequest("invalid reasoning_effort " + strconv.Quote(effort) + ": it must be one of minimal, low, medium, high, xhigh, max or none")
	}
	return map[string]any{"type": "enabled", "budget_tokens": budget}, nil
}

// validateAdaptiveEffort is _validate_anthropic_adaptive_effort.
func validateAdaptiveEffort(model string, effort any) error {
	e, _ := effort.(string)
	switch e {
	case "high", "medium", "low", "xhigh", "max":
	default:
		return translate.BadRequest("invalid reasoning_effort or output_config.effort " + describeValue(effort) + ": it must be one of low, medium, high, xhigh or max")
	}
	if e == "max" && !cmHas(model, capAdaptiveThinking) && !cmHas(model, capEffortMax) {
		return translate.BadRequest(model + " does not support the effort max")
	}
	if e == "xhigh" && !cmHas(model, capEffortXhigh) {
		return translate.BadRequest(model + " does not support the effort xhigh")
	}
	return nil
}

func (m *mapper) serviceTier(value any) error {
	if value == nil {
		return nil
	}
	if s, ok := value.(string); ok {
		tier := strings.ToLower(s)
		if tier == "standard" || tier == "standard_only" {
			tier = "default"
		}
		if tier == "auto" {
			return nil
		}
		if slices.Contains(serviceTiers, tier) {
			m.out["serviceTier"] = map[string]any{"type": tier}
			return nil
		}
	}
	if m.drop {
		return nil
	}
	return translate.UnsupportedParams(m.model + " does not support service_tier=" + describeValue(value) +
		" on this Bedrock route, which takes auto, standard, or one of " + strings.Join(serviceTiers, ", ") +
		". " + translate.DropParamsHint)
}

// thinkingEnabled is is_thinking_enabled.
func thinkingEnabled(params map[string]any) bool {
	thinking := params["thinking"]
	t, _ := jsonvalue.Object(thinking)
	return thinking == true || (t != nil && t["type"] == "enabled") || params["reasoning_effort"] != nil
}

// thinkingRequested is is_thinking_requested.
func thinkingRequested(params map[string]any) bool {
	if thinking, ok := params["thinking"]; ok {
		if thinking == true {
			return true
		}
		if t, ok := jsonvalue.Object(thinking); ok && (t["type"] == "enabled" || t["type"] == "adaptive") {
			return true
		}
	}
	effort, ok := params["reasoning_effort"]
	return ok && effort != nil && effort != "none"
}

// willThink is AnthropicModelInfo.will_think.
func willThink(model string, params map[string]any) bool {
	if cmHas(model, capAlwaysOnThinking) {
		return true
	}
	thinking, hasThinking := params["thinking"]
	t, _ := jsonvalue.Object(thinking)
	if hasThinking && (thinking == true || (t != nil && (t["type"] == "enabled" || t["type"] == "adaptive"))) {
		return true
	}
	if effort, ok := params["reasoning_effort"]; ok && effort != nil && effort != "none" {
		return true
	}
	if (t != nil && t["type"] == "disabled") || params["reasoning_effort"] == "none" {
		return false
	}
	return cmHas(model, capThinksByDefault)
}

func hasMaxTokens(params map[string]any) bool {
	_, a := params["max_tokens"]
	_, b := params["max_completion_tokens"]
	return a || b
}

// clampThinkingBudget is _clamp_thinking_budget_tokens.
func clampThinkingBudget(out map[string]any) {
	thinking, ok := jsonvalue.Object(out["thinking"])
	if !ok {
		return
	}
	if budget, ok := pytext.Int(thinking["budget_tokens"]); ok && budget < minThinkingBudget {
		thinking["budget_tokens"] = int64(minThinkingBudget)
	}
}

func (m *mapper) responseFormat(value map[string]any) error {
	model, chat, out := m.model, m.chat, m.out
	if _, ok := value["type"]; !ok {
		return translate.Internal("response_format needs a type")
	}
	if value["type"] == "text" {
		return nil
	}
	var rawSchema, name, description any
	if s, ok := value["response_schema"]; ok {
		rawSchema = s
	} else if js, ok := value["json_schema"]; ok {
		jsObj, _ := jsonvalue.Object(js)
		if _, ok := jsObj["schema"]; !ok {
			return translate.Internal("response_format.json_schema needs a schema")
		}
		rawSchema = jsObj["schema"]
		name, description = jsObj["name"], jsObj["description"]
	}
	hasSchema := rawSchema != nil
	schema, _ := jsonvalue.Object(rawSchema)
	thinkingRequested := thinkingRequested(chat)
	var native map[string]any
	if schema != nil && usesNativeOutput(model, willThink(model, chat), thinkingRequested) {
		native = schema
		if cmIsAnthropic(model) {
			native = cleanedOutputSchema(model, schema)
		}
	}
	switch {
	case native != nil:
		n, _ := name.(string)
		d, _ := description.(string)
		_, nameIsStr := name.(string)
		_, descIsStr := description.(string)
		jsonSchema := map[string]any{"schema": pytext.Dumps(addAdditionalProperties(native))}
		if nameIsStr {
			jsonSchema["name"] = n
		}
		if descIsStr {
			jsonSchema["description"] = d
		}
		out["outputConfig"] = map[string]any{"textFormat": map[string]any{
			"type": "json_schema", "structure": map[string]any{"jsonSchema": jsonSchema},
		}}
	case hasSchema:
		forced := cmHas(model, capToolChoice) && !cmHas(model, capForcedToolUseUnsupported) && !willThink(model, chat)
		desc, _ := description.(string)
		if !forced && cmIsAnthropic(model) {
			desc = strings.TrimSpace(strings.Join(nonEmpty(unforcedToolDescription, desc), " "))
		}
		fn := map[string]any{"name": responseFormatToolName, "parameters": rawSchema}
		if desc != "" {
			fn["description"] = desc
		}
		addTools(out, []any{map[string]any{"type": "function", "function": fn}})
		if forced {
			out["tool_choice"] = map[string]any{"tool": map[string]any{"name": responseFormatToolName}}
		}
	}
	streamsNatively := native != nil && (cmHas(model, capNativeOutputEnabled) || (thinkingRequested && cmHas(model, capNativeOutputOptIn)))
	if hasSchema && !streamsNatively && chat["stream"] == true {
		out["fake_stream"] = true
	}
	out["json_mode"] = true
	return nil
}

func nonEmpty(parts ...string) []string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// usesNativeOutput is bedrock_chat_uses_native_structured_output for a deployment without
// model_info.
func usesNativeOutput(model string, willThink, thinkingRequested bool) bool {
	return cmHas(model, capNativeOutputEnabled) || (willThink && cmHas(model, capNativeOutputOptIn)) ||
		(!thinkingRequested && cmHas(model, capNativeOutputReplacesTool))
}
