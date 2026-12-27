package azurechat

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/effortlevels"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// DefaultAPIVersion is the api-version LiteLLM maps a call's parameters for when the deployment
// names none (AZURE_DEFAULT_API_VERSION).
const DefaultAPIVersion = "2025-02-01-preview"

// responseFormatToolName is RESPONSE_FORMAT_TOOL_NAME: the tool a response_format is sent as to a
// deployment that cannot take it.
const responseFormatToolName = "json_tool_call"

// firstAPIVersionWithToolChoice is _FIRST_AZURE_API_VERSION_WITH_TOOL_CHOICE.
const firstAPIVersionWithToolChoice = "2023-12-01"

// notInSDK are the parameters of get_optional_params that are no argument of the OpenAI SDK's: LiteLLM
// calls Azure through it with the parameters as its arguments (but for an o-series deployment), so a call
// that allows one (allowed_openai_params) fails unsent.
var notInSDK = []string{"thinking", "include_server_side_tool_invocations", "context_management", "api_version"}

// Options are how a call is sent to an Azure deployment.
type Options struct {
	// APIVersion is the deployment's api_version, "" for none.
	APIVersion string
	// BaseModel is the model the deployment runs (its base_model), "" when the deployment's name
	// says it: LiteLLM picks the deployment's family by it.
	BaseModel string
	// DropParams leaves out what the deployment does not take, instead of refusing the call.
	DropParams bool
	// Levels are the reasoning effort levels the deployment declares, nil for none.
	Levels *effortlevels.Levels
}

// Call is what LiteLLM sends an Azure deployment for a Chat Completions call.
type Call struct {
	// Body is the JSON body of POST .../chat/completions.
	Body map[string]any
	// JSONMode is whether the call's response_format was sent as the json_tool_call tool, whose
	// call the response carries as its content.
	JSONMode bool
	// Reasoning are the parameters that say how to reason, as the levels the deployment declares leave
	// them: LiteLLM logs these. It is nil for a deployment that declares none.
	Reasoning map[string]any
}

// Request is the call litellm.completion(model="azure/"+deployment, messages, **params) makes:
// get_optional_params' mapping of params for the deployment's family (AzureOpenAIConfig,
// AzureOpenAIGPT5Config or AzureOpenAIO1Config), then the family's transform_request, as the
// OpenAI SDK sends it (the provider-specific params merged into the body). The URL and the
// credentials are pkg/infrastructure/upstream's.
func Request(deployment string, messages []any, params map[string]any, opts Options) (Call, error) {
	detection := cmp.Or(opts.BaseModel, deployment)
	chat := jsonvalue.CloneObject(params)
	if chat == nil {
		chat = map[string]any{}
	}
	if tools, ok := jsonvalue.Array(chat["tools"]); ok {
		chat["tools"] = withoutAnthropicOnlyToolKeys(tools)
	}
	supported := supportedParams(detection)
	sendsEffort, err := opts.Levels.Settle(chat, opts.DropParams)
	if err != nil {
		return Call{}, err
	}
	reasoning := opts.Levels.Settled(chat)
	if sendsEffort && !slices.Contains(supported, "reasoning_effort") {
		// reasoning_effort_needs_allowing
		chatparams.Allow(chat, "reasoning_effort")
	}
	if msg := chatparams.Unsupported("Azure", deployment, chat, supported); msg != "" {
		if !opts.DropParams {
			return Call{}, translate.UnsupportedParams(msg)
		}
		chatparams.DropUnsupported(chat, supported)
	}
	m := &mapper{model: detection, deployment: deployment, drop: opts.DropParams, levels: opts.Levels, optional: map[string]any{}}
	m.names = append(m.names, chatparams.NonDefault(chat)...)
	m.chat = chat
	family := familyOf(detection)
	switch family {
	case oSeries:
		err = m.oSeries()
	case gpt5:
		err = m.gpt5()
	default:
		err = m.gpt(cmp.Or(opts.APIVersion, DefaultAPIVersion))
	}
	if err != nil {
		return Call{}, err
	}
	optional := m.optional
	jsonMode := optional["json_mode"] == true
	delete(optional, "json_mode")
	chatparams.AddAllowed(optional, chat, m.names)
	for _, k := range notInSDK {
		if _, ok := optional[k]; ok && family != oSeries {
			// AsyncCompletions.create() takes them for no argument of its
			return Call{}, translate.APIError("The OpenAI SDK takes no " + k + " for an Azure deployment.")
		}
	}
	if family == oSeries && optional["stream"] != true {
		delete(optional, "stream_options") // LiteLLM serves this family with its OpenAI handler, which takes them out
	}
	delete(optional, "max_retries")
	delete(optional, "extra_headers")
	extra := chatparams.ProviderSpecific(chat)
	delete(extra, "model")
	delete(extra, "azure_ad_token")

	var body map[string]any
	switch family {
	case oSeries:
		body = oSeriesBody(strings.ReplaceAll(deployment, "o_series/", ""), messages, optional)
	case gpt5:
		body = gptBody(strings.ReplaceAll(deployment, "gpt5_series/", ""), messages, optional)
	default:
		body = gptBody(deployment, messages, optional)
	}
	maps.Copy(body, extra)
	return Call{Body: body, JSONMode: jsonMode, Reasoning: reasoning}, nil
}

// anthropicOnlyToolKeys are _ANTHROPIC_ONLY_TOOL_KEYS: completion() leaves them out of the tools
// of a model that is no Claude.
var anthropicOnlyToolKeys = []string{"input_examples", "eager_input_streaming"}

func withoutAnthropicOnlyToolKeys(tools []any) []any {
	out := make([]any, len(tools))
	for i, t := range tools {
		out[i] = t
		tool, ok := jsonvalue.Object(t)
		if !ok {
			continue
		}
		tool = withoutKeys(tool, anthropicOnlyToolKeys)
		if fn, ok := jsonvalue.Object(tool["function"]); ok {
			tool["function"] = withoutKeys(fn, anthropicOnlyToolKeys)
		}
		out[i] = tool
	}
	return out
}

// mapper is a family's map_openai_params: the non-default parameters (names, in
// get_optional_params' order) of chat mapped into optional.
type mapper struct {
	model      string // the detection model
	deployment string
	drop       bool
	levels     *effortlevels.Levels
	names      []string
	chat       map[string]any
	optional   map[string]any
}

// pop takes a parameter out of the non-default ones.
func (m *mapper) pop(name string) (any, bool) {
	i := slices.Index(m.names, name)
	if i < 0 {
		return nil, false
	}
	m.names = slices.Delete(m.names, i, i+1)
	return m.chat[name], true
}

// copySupported is _map_openai_params: every remaining parameter the family supports, as it is.
func (m *mapper) copySupported() {
	supported := supportedParams(m.model)
	for _, k := range m.names {
		if slices.Contains(supported, k) {
			m.optional[k] = m.chat[k]
		}
	}
}

// gpt is AzureOpenAIConfig.map_openai_params for the call's api-version.
func (m *mapper) gpt(apiVersion string) error {
	supported := supportedParams(m.model)
	renamesMaxTokens := requiresMaxCompletionTokens(m.model)
	parts := strings.Split(apiVersion, "-")
	dated := len(parts) >= 3
	for _, k := range m.names {
		v := m.chat[k]
		switch {
		case k == "max_tokens" && renamesMaxTokens:
			if _, ok := m.optional["max_completion_tokens"]; !ok {
				m.optional["max_completion_tokens"] = v
			}
		case k == "tool_choice":
			switch {
			case !dated:
				m.optional["tool_choice"] = v
			case strings.Count(apiVersion, "-") >= 2 && apiVersion < firstAPIVersionWithToolChoice:
				if !m.drop {
					return translate.UnsupportedParams(fmt.Sprintf("Azure does not take tool_choice on api-version %s: "+
						"set an api_version of %s-preview or later on the deployment. %s", apiVersion,
						firstAPIVersionWithToolChoice, translate.DropParamsHint))
				}
			case v == "required" && parts[0] == "2024" && parts[1] <= "05":
				if !m.drop {
					return translate.UnsupportedParams(fmt.Sprintf("Azure does not take tool_choice \"required\" on "+
						"api-version %s: set a later api_version on the deployment. %s", apiVersion, translate.DropParamsHint))
				}
			default:
				m.optional["tool_choice"] = v
			}
		case k == "response_format" && isObject(v):
			supportedVersion := true
			if dated {
				supportedVersion = responseFormatAPIVersion(parts[0], parts[1])
			}
			m.addResponseFormatToTools(v.(map[string]any), supportedVersion && takesResponseFormat(m.model))
		case k == "tools" && isArray(v):
			tools, _ := jsonvalue.Array(m.optional["tools"])
			m.optional["tools"] = append(slices.Clone(tools), v.([]any)...)
		case slices.Contains(supported, k):
			m.optional[k] = v
		}
	}
	return nil
}

// responseFormatAPIVersion is _is_response_format_supported_api_version: api-versions from
// 2024-08 take response_format.
func responseFormatAPIVersion(year, month string) bool {
	y, errY := strconv.Atoi(year)
	mo, errM := strconv.Atoi(month)
	if errY != nil || errM != nil {
		// int() raises on an api-version that is not a date: LiteLLM fails the call
		return false
	}
	return y > 2024 || y == 2024 && mo >= 8
}

// addResponseFormatToTools is _add_response_format_to_tools: a JSON schema the deployment cannot
// take as response_format becomes a forced json_tool_call tool.
func (m *mapper) addResponseFormatToTools(value map[string]any, supported bool) {
	var schema any
	if s, ok := value["response_schema"]; ok {
		schema = s
	} else if js, ok := jsonvalue.Object(value["json_schema"]); ok {
		schema = js["schema"]
	}
	switch {
	case jsonvalue.Truthy(schema) && !supported:
		tools, _ := jsonvalue.Array(m.optional["tools"])
		m.optional["tools"] = append(slices.Clone(tools), map[string]any{
			"type":     "function",
			"function": map[string]any{"name": responseFormatToolName, "parameters": schema},
		})
		m.optional["tool_choice"] = map[string]any{"type": "function", "function": map[string]any{"name": responseFormatToolName}}
		m.optional["json_mode"] = true
	case supported:
		m.optional["response_format"] = value
	}
}

// effortLevel is get_effort_level: the level of a reasoning_effort, a string or {"effort": ...}.
func effortLevel(v any) (string, bool) {
	switch e := v.(type) {
	case string:
		return e, true
	case map[string]any:
		s, ok := e["effort"].(string)
		return s, ok
	}
	return "", false
}

// requestedEffort is the reasoning_effort of the call, when it is set and truthy.
func (m *mapper) requestedEffort() (string, bool) {
	if !slices.Contains(m.names, "reasoning_effort") {
		return "", false
	}
	v := m.chat["reasoning_effort"]
	if !jsonvalue.Truthy(v) {
		return "", false
	}
	return effortLevel(v)
}

// gpt5 is OpenAIGPT5Config.map_openai_params (AzureOpenAIGPT5Config's).
func (m *mapper) gpt5() error {
	if isGPT5Search(m.model) {
		if v, ok := m.pop("max_tokens"); ok {
			m.optional["max_completion_tokens"] = v
		}
		m.copySupported()
		return nil
	}
	requested, hasEffort := m.requestedEffort()
	if e, ok := jsonvalue.Object(m.chat["reasoning_effort"]); ok && hasEffort {
		if s, ok := e["effort"].(string); ok {
			m.chat["reasoning_effort"] = s
		}
	}
	if hasEffort && !m.levels.Declares(requested) && g5RefusesEffort(m.model, requested) {
		if !m.drop {
			return translate.UnsupportedParams(fmt.Sprintf("reasoning_effort %q is not supported on the Azure deployment %s. %s",
				requested, m.deployment, translate.DropParamsHint))
		}
		m.pop("reasoning_effort")
	}
	effective, hasEffective := m.requestedEffort()
	if v, ok := m.pop("max_tokens"); ok {
		m.optional["max_completion_tokens"] = v
	}
	supportsNone := g5SupportsEffort(m.model, "none")
	resolvesToNone := func() bool {
		if hasEffective {
			return effective == "none"
		}
		return has(m.model, capG5DefaultNone)
	}
	if supportsNone {
		sampling := []string{"logprobs", "top_logprobs", "top_p"}
		if slices.ContainsFunc(sampling, func(p string) bool { return slices.Contains(m.names, p) }) && !resolvesToNone() {
			if !m.drop {
				return translate.UnsupportedParams(fmt.Sprintf("The Azure deployment %s takes logprobs, top_p and top_logprobs "+
					"only when reasoning_effort is \"none\" (sent, or the model's default). %s", m.deployment, translate.DropParamsHint))
			}
			for _, p := range sampling {
				m.pop(p)
			}
		}
	}
	if t, ok := m.pop("temperature"); ok && t != nil {
		one := false
		if f, ok := jsonvalue.Float(t); ok && f == 1 {
			one = true
		}
		switch {
		case supportsNone && resolvesToNone() || one:
			m.optional["temperature"] = t
		case m.drop:
		default:
			return translate.UnsupportedParams(fmt.Sprintf("The Azure deployment %s takes temperature 1 only while it reasons "+
				"(reasoning_effort other than \"none\"), not %s. %s", m.deployment, pytext.Number(t), translate.DropParamsHint))
		}
	}
	m.copySupported()
	return nil
}

// oSeries is OpenAIOSeriesConfig.map_openai_params (AzureOpenAIO1Config's).
func (m *mapper) oSeries() error {
	requested, hasEffort := m.requestedEffort()
	refused := hasEffort && !m.levels.Declares(requested) && !slices.Contains(chatparams.Allowed(m.chat), "reasoning_effort") && oDisablesEffort(m.model, requested)
	if refused && !m.drop {
		return translate.UnsupportedParams(fmt.Sprintf("reasoning_effort %q is not supported on the Azure deployment %s. %s",
			requested, m.deployment, translate.DropParamsHint))
	}
	if v, ok := m.pop("max_tokens"); ok {
		m.optional["max_completion_tokens"] = v
	}
	if t, ok := m.pop("temperature"); ok && t != nil {
		if f, ok := jsonvalue.Float(t); ok && f == 1 {
			m.optional["temperature"] = t
		} else if !m.drop {
			return translate.UnsupportedParams(fmt.Sprintf("The Azure deployment %s is an o-series model, which takes "+
				"temperature 1 only, not %s. %s", m.deployment, pytext.Number(t), translate.DropParamsHint))
		}
	}
	m.copySupported()
	if refused {
		delete(m.optional, "reasoning_effort")
	}
	return nil
}

func isObject(v any) bool { _, ok := v.(map[string]any); return ok }

func isArray(v any) bool { _, ok := v.([]any); return ok }
