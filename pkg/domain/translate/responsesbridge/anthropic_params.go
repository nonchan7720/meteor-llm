package responsesbridge

import (
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/anthropicmsg"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/outputschema"
)

// Chat Completions parameters into Anthropic Messages parameters (AnthropicConfig's
// get_supported_openai_params and map_openai_params).

const (
	responseFormatToolName       = "json_tool_call"
	responseFormatUnforcedToolDo = "When you are ready to answer, call this tool with your final answer as its input. Do not reply in plain text."
	defaultMaxTokens             = 4096
	minThinkingBudget            = 1024
	// jsonModeKey marks, among the mapped parameters, that the response is a JSON mode answer; it
	// is taken out before the body is built.
	jsonModeKey = "json_mode"
)

// chatParamOrder is the order of get_optional_params' parameters: LiteLLM checks and maps the
// non-default ones in this order.
var chatParamOrder = []string{
	"temperature", "top_p", "stop", "max_tokens", "max_completion_tokens", "user", "response_format", "tools", "tool_choice",
	"parallel_tool_calls", "reasoning_effort", "verbosity", "thinking", "web_search_options", "safety_identifier",
	"service_tier", "context_management",
}

var thinkingBudgets = map[string]int{
	"low": 1024, "medium": 2048, "high": 4096, "xhigh": 8192, "max": 16384, "minimal": max(128, minThinkingBudget),
}

var outputConfigEffort = map[string]string{
	"low": "low", "minimal": "low", "medium": "medium", "high": "high", "xhigh": "xhigh", "max": "max",
}

var serviceTiers = map[string]string{"auto": "auto", "default": "standard_only", "standard_only": "standard_only"}

var hostedToolPrefixes = []string{
	"web_search", "bash", "text_editor", "code_execution", "web_fetch", "memory", "tool_search_tool",
}

var webSearchMaxUses = map[string]int{"low": 1, "medium": 5, "high": 10}

var (
	emailPattern = regexp.MustCompile(`^[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}\n?$`)
	phonePattern = regexp.MustCompile(`^\+?[\d\s\(\)-]{7,}\n?$`)
)

func supportedChatParams(model string) []string {
	params := []string{"stream", "stop", "temperature"}
	if supportsSamplingParams(model) {
		params = append(params, "top_p")
	}
	params = append(params, "max_tokens", "max_completion_tokens", "tools", "tool_choice", "extra_headers",
		"parallel_tool_calls", "response_format", "user", "web_search_options", "speed", "context_management",
		"cache_control")
	if supportsReasoningParams(model) {
		params = append(params, "thinking", "reasoning_effort")
	}
	return append(params, "service_tier")
}

// chatModel is what the Claude model takes of Chat Completions parameters.
func chatModel(model string) translate.ChatModel {
	return translate.ChatModel{
		Supported:     supportedChatParams(model),
		AdaptThinking: func(params map[string]any, drop bool) error { return translateLegacyThinking(model, params, drop) },
	}
}

// translateLegacyThinking is translate_legacy_thinking_for_adaptive_model.
func translateLegacyThinking(model string, params map[string]any, drop bool) error {
	if !isAdaptiveThinkingModel(model) || supports(model, "supports_legacy_thinking") {
		return nil
	}
	return anthropicmsg.AdaptThinking(params, supports(model, "supports_xhigh_reasoning_effort"), true, drop)
}

// CheckSupportedParams refuses the chat parameters of the pivot request the provider's model does
// not support, or, with opts.DropParams, takes them out of chat.
func CheckSupportedParams(provider, model string, chat map[string]any, supported []string, opts translate.RequestOptions) error {
	if opts.DropParams {
		chatparams.DropUnsupported(chat, supported)
		return nil
	}
	if msg := chatparams.Unsupported(provider, model, chat, supported); msg != "" {
		// get_optional_params raises it, before the provider's parameters are prepared
		return translate.UnsupportedParams(msg)
	}
	return nil
}

// stopSequences is _map_stop_sequences: a stop string or list as Anthropic's stop_sequences, or nil
// for an empty list or another value. Whitespace stops are kept: _map_stop_sequences leaves them out
// only under the global litellm.drop_params (litellm_settings.drop_params), which the request options
// do not tell apart from the call's own.
func stopSequences(v any) []any {
	switch stop := v.(type) {
	case string:
		return []any{stop}
	case []any:
		if len(stop) > 0 {
			return slices.Clone(stop)
		}
	}
	return nil
}

// requestedEffort reads reasoning_effort as a string or {"effort": "..."}.
func requestedEffort(v any) (string, bool) {
	switch e := v.(type) {
	case string:
		return e, true
	case map[string]any:
		s, ok := jsonvalue.Text(e["effort"])
		return s, ok
	}
	return "", false
}

// thinks is whether chat's thinking has one of the types, or is true.
func thinks(chat map[string]any, types ...string) bool {
	thinking, ok := jsonvalue.Object(chat["thinking"])
	kind, _ := thinking["type"].(string)
	return chat["thinking"] == true || ok && slices.Contains(types, kind)
}

func isThinkingRequested(chat map[string]any) bool {
	effort := chat["reasoning_effort"]
	return thinks(chat, "enabled", "adaptive") || effort != nil && effort != "none"
}

// willThink is AnthropicModelInfo.will_think for the chat parameters.
func willThink(model string, chat map[string]any) bool {
	switch {
	case isAlwaysOnThinkingModel(model), isThinkingRequested(chat):
		return true
	case jsonvalue.Map(chat["thinking"])["type"] == "disabled", chat["reasoning_effort"] == "none":
		return false
	}
	return thinksByDefault(model)
}

// mapAnthropicParams maps the chat parameters to the Anthropic request's optional parameters.
func mapAnthropicParams(model string, chat map[string]any, opts translate.RequestOptions) (map[string]any, error) {
	if err := CheckSupportedParams("anthropic", model, chat, supportedChatParams(model), opts); err != nil {
		return nil, err
	}
	optional := map[string]any{}
	_, hasResponseFormat := chat["response_format"]
	formatToolForced := hasResponseFormat && !forcedToolUseUnsupported(model) && !willThink(model, chat)
	for _, param := range chatParamOrder {
		value, ok := chat[param]
		if !ok || value == nil {
			continue
		}
		switch param {
		case "stop":
			if stops := stopSequences(value); stops != nil {
				optional["stop_sequences"] = stops
			}
		case "max_tokens", "max_completion_tokens":
			if i, ok := jsonvalue.Integer(value); ok && jsonvalue.IsInt(value) {
				optional["max_tokens"] = i
			} else if f, ok := jsonvalue.Float(value); ok {
				optional["max_tokens"] = max(int64(1), int64(math.RoundToEven(f)))
			}
		case "tools":
			list, _ := jsonvalue.Array(value)
			for _, t := range list {
				tool, _ := jsonvalue.Object(t)
				mapped, err := mapChatTool(tool)
				if err != nil {
					return nil, err
				}
				addAnthropicTool(optional, mapped)
			}
		case "tool_choice", "parallel_tool_calls":
			choice := mapToolChoice(chat["tool_choice"], chat["parallel_tool_calls"])
			if choice != nil {
				choice, err := forcedToolChoice(model, choice, opts.DropParams)
				if err != nil {
					return nil, err
				}
				optional["tool_choice"] = choice
			}
		case "temperature", "top_p":
			if err := applySamplingParam(optional, model, param, value); err != nil && !opts.DropParams {
				return nil, err
			}
		case "response_format":
			format, ok := jsonvalue.Object(value)
			if !ok {
				continue
			}
			schema := responseFormatSchema(format)
			if usesNativeStructuredOutput(model, schema, chat) {
				if schema != nil {
					optional["output_format"] = map[string]any{
						"type":   "json_schema",
						"schema": outputschema.Filter(defsUnpacked(schema)),
					}
				}
				optional[jsonModeKey] = true
				continue
			}
			if format["type"] == "text" || schema == nil {
				continue
			}
			inputSchema := map[string]any{"type": "object"}
			for k, v := range schema {
				inputSchema[k] = jsonvalue.Clone(v)
			}
			tool := map[string]any{"name": responseFormatToolName, "input_schema": inputSchema}
			if formatToolForced {
				optional["tool_choice"] = map[string]any{"name": responseFormatToolName, "type": "tool"}
			} else {
				tool["description"] = responseFormatUnforcedToolDo
			}
			addAnthropicTool(optional, tool)
			optional[jsonModeKey] = true
		case "user":
			if s, ok := jsonvalue.Text(value); ok && !emailPattern.MatchString(s) && !phonePattern.MatchString(s) {
				optional["metadata"] = map[string]any{"user_id": s}
			}
		case "reasoning_effort":
			effort, ok := requestedEffort(value)
			if !ok {
				continue
			}
			thinking, err := mapReasoningEffort(effort, model)
			if err != nil {
				return nil, err
			}
			thinkingType := ""
			if thinking != nil {
				thinkingType, _ = jsonvalue.Text(thinking["type"])
			}
			if thinking == nil || thinkingType == "disabled" || thinkingType == "between_tools" {
				delete(optional, "thinking")
				delete(optional, "output_config")
			}
			if thinking == nil {
				continue
			}
			optional["thinking"] = thinking
			if thinkingType != "disabled" && thinkingType != "between_tools" && isAdaptiveThinkingModel(model) {
				mapped, ok := outputConfigEffort[effort]
				if !ok {
					return nil, invalidRequest(unknownEffort(effort), "reasoning.effort")
				}
				optional["output_config"] = map[string]any{"effort": mapped}
			}
		case "thinking":
			if jsonvalue.Map(value)["type"] == "adaptive" && !isAdaptiveThinkingModel(model) {
				if legacy := anthropicmsg.LegacyThinking(chat); legacy != nil {
					optional["thinking"] = legacy
				} else {
					delete(optional, "thinking")
				}
				continue
			}
			optional["thinking"] = value
			if err := translateLegacyThinking(model, optional, opts.DropParams); err != nil {
				return nil, err
			}
		case "context_management":
			if cm := anthropicmsg.ContextManagement(value); cm != nil {
				optional["context_management"] = cm
			}
		case "web_search_options":
			if options, ok := jsonvalue.Object(value); ok {
				addAnthropicTool(optional, webSearchTool(options))
			}
		case "service_tier":
			tier, ok := jsonvalue.Text(value)
			if !ok {
				continue
			}
			mapped, known := serviceTiers[tier]
			if !known && opts.DropParams {
				continue
			}
			if !known {
				return nil, translate.UnsupportedParams(model + " does not support service_tier " + describe(tier) +
					": Anthropic takes auto, standard_only, or OpenAI's default (sent as standard_only). " +
					translate.DropParamsHint)
			}
			optional["service_tier"] = mapped
		}
	}
	// update_optional_params_with_thinking_tokens: legacy thinking needs room above its budget.
	if thinking, ok := jsonvalue.Object(optional["thinking"]); ok && thinking["type"] == "enabled" {
		_, set := chat["max_tokens"]
		_, completion := chat["max_completion_tokens"]
		if !set && !completion {
			if budget, ok := jsonvalue.Integer(thinking["budget_tokens"]); ok {
				optional["max_tokens"] = budget + defaultMaxTokens
			}
		}
	}
	return optional, nil
}

func addAnthropicTool(optional map[string]any, tool map[string]any) {
	tools, _ := optional["tools"].([]any)
	optional["tools"] = append(tools, tool)
}

func responseFormatSchema(format map[string]any) map[string]any {
	if s, ok := format["response_schema"]; ok {
		m, _ := jsonvalue.Object(s)
		return m
	}
	if js, ok := jsonvalue.Object(format["json_schema"]); ok {
		m, _ := jsonvalue.Object(js["schema"])
		return m
	}
	return nil
}

// usesNativeStructuredOutput is uses_native_structured_output_for_schema: native output_format,
// except that an open-object schema on a request with no thinking and no tools takes the json tool.
func usesNativeStructuredOutput(model string, schema map[string]any, chat map[string]any) bool {
	openObjectTakesTool := schema != nil && outputschema.HasOpenObject(schema) && !isThinkingRequested(chat) &&
		!jsonvalue.Truthy(chat["tools"]) && !forcedToolUseUnsupported(model)
	if _, ok := chat["reasoning_effort"]; ok && chat["reasoning_effort"] != nil {
		openObjectTakesTool = false
	}
	return supports(model, "supports_native_structured_output") && !openObjectTakesTool
}

func applySamplingParam(optional map[string]any, model, param string, value any) error {
	if f, ok := jsonvalue.Float(value); supportsSamplingParams(model) || (param == "temperature" && ok && f == 1) {
		optional[param] = value
		return nil
	}
	hint := ""
	if param == "temperature" {
		hint = "Only a temperature of 1 is supported. "
	}
	return invalidRequest(model+" does not support "+param+" "+describe(value)+". "+hint+translate.DropParamsHint, param)
}

// mapToolChoice is _map_tool_choice.
func mapToolChoice(choice, parallel any) map[string]any {
	var out map[string]any
	switch c := choice.(type) {
	case string:
		switch c {
		case "auto":
			out = map[string]any{"type": "auto"}
		case "required":
			out = map[string]any{"type": "any"}
		case "none":
			out = map[string]any{"type": "none"}
		}
	case map[string]any:
		_, hasType := c["type"]
		_, hasFunction := c["function"]
		if hasType && !hasFunction {
			switch c["type"] {
			case "auto":
				out = map[string]any{"type": "auto"}
			case "required", "any":
				out = map[string]any{"type": "any"}
			case "none":
				out = map[string]any{"type": "none"}
			}
		} else if fn, ok := jsonvalue.Object(c["function"]); ok && fn["name"] != nil {
			out = map[string]any{"type": "tool", "name": fn["name"]}
		}
	}
	if parallel != nil && choice != "none" {
		if out == nil {
			out = map[string]any{"type": "auto"}
		}
		out["disable_parallel_tool_use"] = !jsonvalue.Truthy(parallel)
	}
	return out
}

// forcedToolChoice refuses a choice that forces tool use on a model that cannot, or with drop
// downgrades it to auto.
func forcedToolChoice(model string, choice map[string]any, drop bool) (map[string]any, error) {
	if (choice["type"] != "any" && choice["type"] != "tool") || !forcedToolUseUnsupported(model) {
		return choice, nil
	}
	if drop {
		auto := map[string]any{"type": "auto"}
		if v, ok := choice["disable_parallel_tool_use"]; ok {
			auto["disable_parallel_tool_use"] = v
		}
		return auto, nil
	}
	return nil, invalidRequest(model+" does not support forced tool use (tool_choice required or a named tool). "+
		"Use tool_choice auto and tell the model in the prompt when to call the tool, or set `drop_params: true` "+
		"to turn the choice into auto.", "tool_choice")
}

// unknownEffort refuses a reasoning effort Anthropic has no equivalent for.
func unknownEffort(effort any) string {
	return "reasoning.effort " + describe(effort) + " is none of minimal, low, medium, high, xhigh, max and none"
}

// mapReasoningEffort is _map_reasoning_effort: the Anthropic thinking parameter for an effort.
func mapReasoningEffort(effort, model string) (map[string]any, error) {
	if effort == "none" {
		if isAlwaysOnThinkingModel(model) {
			if supports(model, "supports_between_tools_thinking") {
				return map[string]any{"type": "between_tools"}, nil
			}
			return nil, invalidRequest(model+" does not support reasoning.effort none: the model cannot turn thinking off",
				"reasoning.effort")
		}
		if thinksByDefault(model) {
			return map[string]any{"type": "disabled"}, nil
		}
		return nil, nil
	}
	if isAdaptiveThinkingModel(model) {
		return map[string]any{"type": "adaptive", "display": "summarized"}, nil
	}
	budget, ok := thinkingBudgets[effort]
	if !ok {
		return nil, invalidRequest(unknownEffort(effort), "reasoning.effort")
	}
	return map[string]any{"type": "enabled", "budget_tokens": int64(budget)}, nil
}

// webSearchTool is map_web_search_tool. Only the Chat Completions user_location shape (with an
// "approximate" object) carries a location, as in LiteLLM.
func webSearchTool(options map[string]any) map[string]any {
	tool := map[string]any{"type": "web_search_20250305", "name": "web_search"}
	if location, ok := jsonvalue.Object(options["user_location"]); ok {
		loc := map[string]any{"type": "approximate"}
		if approx, ok := jsonvalue.Object(location["approximate"]); ok {
			for _, k := range []string{"city", "country", "region", "timezone"} {
				if v, ok := approx[k]; ok {
					loc[k] = v
				}
			}
			tool["user_location"] = loc
		}
	}
	if size, ok := jsonvalue.Text(options["search_context_size"]); ok {
		if uses, ok := webSearchMaxUses[size]; ok {
			tool["max_uses"] = int64(uses)
		}
	}
	return tool
}

// mapChatTool is _map_tool_helper for one Chat Completions tool.
func mapChatTool(tool map[string]any) (map[string]any, error) {
	toolType, _ := jsonvalue.Text(tool["type"])
	function, _ := jsonvalue.Object(tool["function"])
	var out map[string]any
	switch {
	case toolType == "function" || toolType == "custom":
		params, ok := function["parameters"]
		if !ok {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		out = map[string]any{
			"name":         function["name"],
			"input_schema": sanitizeInputSchema(params),
			"type":         "custom",
		}
		eager := tool["eager_input_streaming"]
		if eager == nil {
			eager = function["eager_input_streaming"]
		}
		if eager != nil {
			if _, isBool := eager.(bool); !isBool {
				return nil, invalidRequest("eager_input_streaming must be a boolean", "tools")
			}
			out["eager_input_streaming"] = eager
		}
		if d, ok := function["description"]; ok && d != nil {
			out["description"] = d
		}
	case strings.HasPrefix(toolType, "computer_"):
		return nil, invalidRequest("Missing required parameter: parameters", "tools")
	case slices.ContainsFunc(hostedToolPrefixes, func(p string) bool { return strings.HasPrefix(toolType, p) }):
		name := tool["name"]
		if name == nil {
			name = function["name"]
		}
		if _, ok := name.(string); !ok {
			return nil, invalidRequest("Missing required parameter: name", "tools")
		}
		out = map[string]any{}
		for k, v := range tool {
			if k != "type" && k != "name" {
				out[k] = jsonvalue.Clone(v)
			}
		}
		out["type"] = toolType
		out["name"] = name
	default:
		return nil, invalidRequest("unsupported tool type "+describe(tool["type"]), "tools")
	}
	if cc := tool["cache_control"]; cc != nil {
		out["cache_control"] = jsonvalue.Clone(cc)
	} else if cc, ok := jsonvalue.Object(function["cache_control"]); ok {
		out["cache_control"] = jsonvalue.Clone(cc)
	}
	if d := tool["defer_loading"]; d != nil {
		if _, ok := d.(bool); !ok {
			return nil, invalidRequest("defer_loading must be a boolean", "tools")
		}
		out["defer_loading"] = d
	} else if d := function["defer_loading"]; d != nil {
		if _, ok := d.(bool); !ok {
			return nil, invalidRequest("defer_loading must be a boolean", "tools")
		}
		out["defer_loading"] = d
	}
	for _, callers := range []any{tool["allowed_callers"], function["allowed_callers"]} {
		if callers == nil {
			continue
		}
		list, err := validatedAllowedCallers(callers)
		if err != nil {
			return nil, err
		}
		out["allowed_callers"] = list
		break
	}
	if out["type"] == "custom" {
		if ex, ok := jsonvalue.Array(tool["input_examples"]); ok {
			out["input_examples"] = jsonvalue.Clone(ex)
		} else if ex, ok := jsonvalue.Array(function["input_examples"]); ok {
			out["input_examples"] = jsonvalue.Clone(ex)
		}
	}
	return out, nil
}
