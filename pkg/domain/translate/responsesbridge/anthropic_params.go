package responsesbridge

import (
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/outputschema"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// Chat Completions parameters into Anthropic Messages parameters (AnthropicConfig's
// get_supported_openai_params and map_openai_params).

const (
	rbResponseFormatToolName       = "json_tool_call"
	rbResponseFormatUnforcedToolDo = "When you are ready to answer, call this tool with your final answer as its input. Do not reply in plain text."
	rbDefaultMaxTokens             = 4096
	rbMinThinkingBudget            = 1024
	// rbJSONModeKey marks, among the mapped parameters, that the response is a JSON mode answer; it
	// is taken out before the body is built.
	rbJSONModeKey = "json_mode"
)

// rbChatParamOrder is the order of get_optional_params' parameters: LiteLLM checks and maps the
// non-default ones in this order.
var rbChatParamOrder = []string{
	"temperature", "top_p", "max_tokens", "user", "response_format", "tools", "tool_choice",
	"parallel_tool_calls", "reasoning_effort", "verbosity", "web_search_options", "safety_identifier",
	"service_tier",
}

// rbUnvalidatedParams are PROVIDER_UNVALIDATED_PARAMS: never rejected.
var rbUnvalidatedParams = map[string]bool{"user": true, "stream_options": true, "stream": true, "max_retries": true}

var rbThinkingBudgets = map[string]int{
	"low": 1024, "medium": 2048, "high": 4096, "xhigh": 8192, "max": 16384, "minimal": max(128, rbMinThinkingBudget),
}

var rbOutputConfigEffort = map[string]string{
	"low": "low", "minimal": "low", "medium": "medium", "high": "high", "xhigh": "xhigh", "max": "max",
}

var rbServiceTiers = map[string]string{"auto": "auto", "default": "standard_only", "standard_only": "standard_only"}

var rbHostedToolPrefixes = []string{
	"web_search", "bash", "text_editor", "code_execution", "web_fetch", "memory", "tool_search_tool",
}

var rbWebSearchMaxUses = map[string]int{"low": 1, "medium": 5, "high": 10}

var (
	rbEmailPattern = regexp.MustCompile(`^[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}\n?$`)
	rbPhonePattern = regexp.MustCompile(`^\+?[\d\s\(\)-]{7,}\n?$`)
)

func rbSupportedChatParams(model string) []string {
	params := []string{"stream", "stop", "temperature"}
	if rbSupportsSamplingParams(model) {
		params = append(params, "top_p")
	}
	params = append(params, "max_tokens", "max_completion_tokens", "tools", "tool_choice", "extra_headers",
		"parallel_tool_calls", "response_format", "user", "web_search_options", "speed", "context_management",
		"cache_control")
	if rbSupportsReasoningParams(model) {
		params = append(params, "thinking", "reasoning_effort")
	}
	return append(params, "service_tier")
}

// rbCheckSupportedParams is get_optional_params' _check_valid_arg without drop_params.
func rbCheckSupportedParams(model string, chat map[string]any) error {
	return CheckSupportedParams("anthropic", model, chat, rbSupportedChatParams(model))
}

// CheckSupportedParams is get_optional_params' _check_valid_arg without drop_params: the chat
// parameters of the pivot request the provider's model does not support are refused.
func CheckSupportedParams(provider, model string, chat map[string]any, supported []string) error {
	var unsupported []any
	for _, k := range rbChatParamOrder {
		if v, ok := chat[k]; ok && v != nil && !rbUnvalidatedParams[k] && !slices.Contains(supported, k) {
			unsupported = append(unsupported, k)
		}
	}
	if len(unsupported) == 0 {
		return nil
	}
	names := pyvalue.PyRepr(unsupported)
	return rbInvalidRequest(provider+" does not support parameters: "+names+", for model="+model+
		". To drop these, set `litellm.drop_params=True` or for proxy:\n\n`litellm_settings:\n drop_params: true`\n. \n"+
		" If you want to use these params dynamically send allowed_openai_params="+names+" in your request.", "")
}

// rbRequestedEffort reads reasoning_effort as a string or {"effort": "..."}.
func rbRequestedEffort(v any) (string, bool) {
	switch e := v.(type) {
	case string:
		return e, true
	case map[string]any:
		s, ok := pyvalue.Text(e["effort"])
		return s, ok
	}
	return "", false
}

func rbIsThinkingRequested(chat map[string]any) bool {
	effort, present := chat["reasoning_effort"]
	return present && effort != nil && effort != "none"
}

// rbWillThink is AnthropicModelInfo.will_think for the chat parameters.
func rbWillThink(model string, chat map[string]any) bool {
	if rbIsAlwaysOnThinkingModel(model) {
		return true
	}
	if effort, ok := chat["reasoning_effort"]; ok && effort != nil {
		return effort != "none"
	}
	return rbThinksByDefault(model)
}

// rbMapAnthropicParams maps the chat parameters to the Anthropic request's optional parameters.
func rbMapAnthropicParams(model string, chat map[string]any) (map[string]any, error) {
	if err := rbCheckSupportedParams(model, chat); err != nil {
		return nil, err
	}
	optional := map[string]any{}
	_, hasResponseFormat := chat["response_format"]
	formatToolForced := hasResponseFormat && !rbForcedToolUseUnsupported(model) && !rbWillThink(model, chat)
	for _, param := range rbChatParamOrder {
		value, ok := chat[param]
		if !ok || value == nil {
			continue
		}
		switch param {
		case "max_tokens":
			if i, ok := pyvalue.Integer(value); ok && pyvalue.PyTypeName(value) == "int" {
				optional["max_tokens"] = i
			} else if f, ok := pyvalue.Float(value); ok {
				optional["max_tokens"] = max(int64(1), int64(math.RoundToEven(f)))
			}
		case "tools":
			list, _ := pyvalue.Array(value)
			for _, t := range list {
				tool, _ := pyvalue.Object(t)
				mapped, err := rbMapChatTool(tool)
				if err != nil {
					return nil, err
				}
				rbAddAnthropicTool(optional, mapped)
			}
		case "tool_choice", "parallel_tool_calls":
			choice := rbMapToolChoice(chat["tool_choice"], chat["parallel_tool_calls"])
			if choice != nil {
				if err := rbCheckForcedToolChoice(model, choice); err != nil {
					return nil, err
				}
				optional["tool_choice"] = choice
			}
		case "temperature", "top_p":
			if err := rbApplySamplingParam(optional, model, param, value); err != nil {
				return nil, err
			}
		case "response_format":
			format, ok := pyvalue.Object(value)
			if !ok {
				continue
			}
			schema := rbResponseFormatSchema(format)
			if rbUsesNativeStructuredOutput(model, schema, chat) {
				if schema != nil {
					optional["output_format"] = map[string]any{
						"type":   "json_schema",
						"schema": outputschema.Filter(rbDefsUnpacked(schema)),
					}
				}
				optional[rbJSONModeKey] = true
				continue
			}
			if format["type"] == "text" || schema == nil {
				continue
			}
			inputSchema := map[string]any{"type": "object"}
			for k, v := range schema {
				inputSchema[k] = pyvalue.Clone(v)
			}
			tool := map[string]any{"name": rbResponseFormatToolName, "input_schema": inputSchema}
			if formatToolForced {
				optional["tool_choice"] = map[string]any{"name": rbResponseFormatToolName, "type": "tool"}
			} else {
				tool["description"] = rbResponseFormatUnforcedToolDo
			}
			rbAddAnthropicTool(optional, tool)
			optional[rbJSONModeKey] = true
		case "user":
			if s, ok := pyvalue.Text(value); ok && !rbEmailPattern.MatchString(s) && !rbPhonePattern.MatchString(s) {
				optional["metadata"] = map[string]any{"user_id": s}
			}
		case "reasoning_effort":
			effort, ok := rbRequestedEffort(value)
			if !ok {
				continue
			}
			thinking, err := rbMapReasoningEffort(effort, model)
			if err != nil {
				return nil, err
			}
			thinkingType := ""
			if thinking != nil {
				thinkingType, _ = pyvalue.Text(thinking["type"])
			}
			if thinking == nil || thinkingType == "disabled" || thinkingType == "between_tools" {
				delete(optional, "thinking")
				delete(optional, "output_config")
			}
			if thinking == nil {
				continue
			}
			optional["thinking"] = thinking
			if thinkingType != "disabled" && thinkingType != "between_tools" && rbIsAdaptiveThinkingModel(model) {
				mapped, ok := rbOutputConfigEffort[effort]
				if !ok {
					return nil, rbInvalidRequest("Invalid reasoning_effort: "+pyvalue.PyRepr(effort)+
						". Must be one of: 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'none'", "reasoning.effort")
				}
				optional["output_config"] = map[string]any{"effort": mapped}
			}
		case "web_search_options":
			if options, ok := pyvalue.Object(value); ok {
				rbAddAnthropicTool(optional, rbWebSearchTool(options))
			}
		case "service_tier":
			tier, ok := pyvalue.Text(value)
			if !ok {
				continue
			}
			mapped, known := rbServiceTiers[tier]
			if !known {
				return nil, rbInvalidRequest(model+" does not support service_tier="+pyvalue.PyRepr(tier)+
					". Anthropic accepts 'auto', 'standard_only', or OpenAI's 'default' (sent as 'standard_only'). "+
					rbDropParamsHint, "service_tier")
			}
			optional["service_tier"] = mapped
		}
	}
	// update_optional_params_with_thinking_tokens: legacy thinking needs room above its budget.
	if thinking, ok := pyvalue.Object(optional["thinking"]); ok && thinking["type"] == "enabled" {
		if _, set := chat["max_tokens"]; !set {
			if budget, ok := pyvalue.Integer(thinking["budget_tokens"]); ok {
				optional["max_tokens"] = budget + rbDefaultMaxTokens
			}
		}
	}
	return optional, nil
}

func rbAddAnthropicTool(optional map[string]any, tool map[string]any) {
	tools, _ := optional["tools"].([]any)
	optional["tools"] = append(tools, tool)
}

func rbResponseFormatSchema(format map[string]any) map[string]any {
	if s, ok := format["response_schema"]; ok {
		m, _ := pyvalue.Object(s)
		return m
	}
	if js, ok := pyvalue.Object(format["json_schema"]); ok {
		m, _ := pyvalue.Object(js["schema"])
		return m
	}
	return nil
}

// rbUsesNativeStructuredOutput is uses_native_structured_output_for_schema: native output_format,
// except that an open-object schema on a request with no thinking and no tools takes the json tool.
func rbUsesNativeStructuredOutput(model string, schema map[string]any, chat map[string]any) bool {
	openObjectTakesTool := schema != nil && outputschema.HasOpenObject(schema) && !rbIsThinkingRequested(chat) &&
		!pyvalue.Truthy(chat["tools"]) && !rbForcedToolUseUnsupported(model)
	if _, ok := chat["reasoning_effort"]; ok && chat["reasoning_effort"] != nil {
		openObjectTakesTool = false
	}
	return rbSupports(model, "supports_native_structured_output") && !openObjectTakesTool
}

func rbApplySamplingParam(optional map[string]any, model, param string, value any) error {
	if f, ok := pyvalue.Float(value); rbSupportsSamplingParams(model) || (param == "temperature" && ok && f == 1) {
		optional[param] = value
		return nil
	}
	hint := ""
	if param == "temperature" {
		hint = "Only temperature=1 is supported. "
	}
	return rbInvalidRequest(model+" does not support "+param+"="+pyvalue.PyStr(value)+". "+hint+rbDropParamsHint, param)
}

// rbMapToolChoice is _map_tool_choice.
func rbMapToolChoice(choice, parallel any) map[string]any {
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
		} else if fn, ok := pyvalue.Object(c["function"]); ok && fn["name"] != nil {
			out = map[string]any{"type": "tool", "name": fn["name"]}
		}
	}
	if parallel != nil && choice != "none" {
		if out == nil {
			out = map[string]any{"type": "auto"}
		}
		out["disable_parallel_tool_use"] = !pyvalue.Truthy(parallel)
	}
	return out
}

func rbCheckForcedToolChoice(model string, choice map[string]any) error {
	if (choice["type"] == "any" || choice["type"] == "tool") && rbForcedToolUseUnsupported(model) {
		return rbInvalidRequest(model+" does not support forced tool use (tool_choice='required' or a named tool). "+
			"Use tool_choice='auto' and tell the model in the prompt when to call the tool, or set "+
			"`litellm.drop_params = True` to downgrade to 'auto' automatically.", "tool_choice")
	}
	return nil
}

// rbMapReasoningEffort is _map_reasoning_effort: the Anthropic thinking parameter for an effort.
func rbMapReasoningEffort(effort, model string) (map[string]any, error) {
	if effort == "none" {
		if rbIsAlwaysOnThinkingModel(model) {
			if rbSupports(model, "supports_between_tools_thinking") {
				return map[string]any{"type": "between_tools"}, nil
			}
			return nil, rbInvalidRequest(model+" does not support reasoning_effort=none. This model cannot disable thinking. "+
				rbDropParamsHint, "reasoning.effort")
		}
		if rbThinksByDefault(model) {
			return map[string]any{"type": "disabled"}, nil
		}
		return nil, nil
	}
	if rbIsAdaptiveThinkingModel(model) {
		return map[string]any{"type": "adaptive", "display": "summarized"}, nil
	}
	budget, ok := rbThinkingBudgets[effort]
	if !ok {
		return nil, rbInvalidRequest("Unmapped reasoning effort: "+pyvalue.PyRepr(effort)+
			". Must be one of: 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'none'.", "reasoning.effort")
	}
	return map[string]any{"type": "enabled", "budget_tokens": int64(budget)}, nil
}

// rbWebSearchTool is map_web_search_tool. Only the Chat Completions user_location shape (with an
// "approximate" object) carries a location, as in LiteLLM.
func rbWebSearchTool(options map[string]any) map[string]any {
	tool := map[string]any{"type": "web_search_20250305", "name": "web_search"}
	if location, ok := pyvalue.Object(options["user_location"]); ok {
		loc := map[string]any{"type": "approximate"}
		if approx, ok := pyvalue.Object(location["approximate"]); ok {
			for _, k := range []string{"city", "country", "region", "timezone"} {
				if v, ok := approx[k]; ok {
					loc[k] = v
				}
			}
			tool["user_location"] = loc
		}
	}
	if size, ok := pyvalue.Text(options["search_context_size"]); ok {
		if uses, ok := rbWebSearchMaxUses[size]; ok {
			tool["max_uses"] = int64(uses)
		}
	}
	return tool
}

// rbMapChatTool is _map_tool_helper for one Chat Completions tool.
func rbMapChatTool(tool map[string]any) (map[string]any, error) {
	toolType, _ := pyvalue.Text(tool["type"])
	function, _ := pyvalue.Object(tool["function"])
	var out map[string]any
	switch {
	case toolType == "function" || toolType == "custom":
		params, ok := function["parameters"]
		if !ok {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		out = map[string]any{
			"name":         function["name"],
			"input_schema": rbSanitizeInputSchema(params),
			"type":         "custom",
		}
		eager := tool["eager_input_streaming"]
		if eager == nil {
			eager = function["eager_input_streaming"]
		}
		if eager != nil {
			if _, isBool := eager.(bool); !isBool {
				return nil, rbInvalidRequest("eager_input_streaming must be a boolean", "tools")
			}
			out["eager_input_streaming"] = eager
		}
		if d, ok := function["description"]; ok && d != nil {
			out["description"] = d
		}
	case strings.HasPrefix(toolType, "computer_"):
		return nil, rbInvalidRequest("Missing required parameter: parameters", "tools")
	case slices.ContainsFunc(rbHostedToolPrefixes, func(p string) bool { return strings.HasPrefix(toolType, p) }):
		name := tool["name"]
		if name == nil {
			name = function["name"]
		}
		if _, ok := name.(string); !ok {
			return nil, rbInvalidRequest("Missing required parameter: name", "tools")
		}
		out = map[string]any{}
		for k, v := range tool {
			if k != "type" && k != "name" {
				out[k] = pyvalue.Clone(v)
			}
		}
		out["type"] = toolType
		out["name"] = name
	default:
		return nil, rbInvalidRequest("Unsupported tool type: "+pyvalue.PyStr(tool["type"]), "tools")
	}
	if cc := tool["cache_control"]; cc != nil {
		out["cache_control"] = pyvalue.Clone(cc)
	} else if cc, ok := pyvalue.Object(function["cache_control"]); ok {
		out["cache_control"] = pyvalue.Clone(cc)
	}
	if d := tool["defer_loading"]; d != nil {
		if _, ok := d.(bool); !ok {
			return nil, rbInvalidRequest("defer_loading must be a boolean", "tools")
		}
		out["defer_loading"] = d
	} else if d := function["defer_loading"]; d != nil {
		if _, ok := d.(bool); !ok {
			return nil, rbInvalidRequest("defer_loading must be a boolean", "tools")
		}
		out["defer_loading"] = d
	}
	for _, callers := range []any{tool["allowed_callers"], function["allowed_callers"]} {
		if callers == nil {
			continue
		}
		list, err := rbValidatedAllowedCallers(callers)
		if err != nil {
			return nil, err
		}
		out["allowed_callers"] = list
		break
	}
	if out["type"] == "custom" {
		if ex, ok := pyvalue.Array(tool["input_examples"]); ok {
			out["input_examples"] = pyvalue.Clone(ex)
		} else if ex, ok := pyvalue.Array(function["input_examples"]); ok {
			out["input_examples"] = pyvalue.Clone(ex)
		}
	}
	return out, nil
}
