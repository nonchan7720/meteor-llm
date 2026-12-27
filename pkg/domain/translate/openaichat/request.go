package openaichat

import (
	"fmt"
	"maps"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/effortlevels"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// Options are how a call is sent to an OpenAI deployment.
type Options struct {
	// BaseModel is the deployment's base_model ("" for none). For the openai provider LiteLLM picks
	// the config family by the model itself; the base model only adds the parameters the model's
	// config supports for it to those it checks the call against (get_supported_openai_params).
	BaseModel string
	// DropParams leaves out what the model does not take, instead of refusing the call.
	DropParams bool
	// Levels are the reasoning effort levels the deployment declares, nil for none.
	Levels *effortlevels.Levels
}

// Call is what LiteLLM sends OpenAI for a Chat Completions call.
type Call struct {
	// Body is the JSON body of POST /chat/completions.
	Body map[string]any
	// JSONMode is whether the call's response_format was sent as the json_tool_call tool, whose call
	// the response carries as its content. LiteLLM never does so for the openai provider: it is
	// always false, and kept for the bridges' symmetry with Azure's.
	JSONMode bool
	// Reasoning are the parameters that say how to reason, as the levels the deployment declares leave
	// them: LiteLLM logs these. It is nil for a deployment that declares none.
	Reasoning map[string]any
}

// Request is the call litellm.completion(model="openai/"+model, messages, **params) makes to
// api.openai.com: get_optional_params' mapping of params for the model's config
// (OpenAIGPTConfig, OpenAIUnknownModelConfig, OpenAIGPT5Config or OpenAIOSeriesConfig), then the
// config's transform_request, as the OpenAI SDK sends it (the provider-specific params merged into
// the body). The URL and the credentials are pkg/infrastructure/upstream's.
func Request(model string, messages []any, params map[string]any, opts Options) (Call, error) {
	chat := jsonvalue.CloneObject(params)
	if chat == nil {
		chat = map[string]any{}
	}
	// completion() takes metadata as its own keyword argument (the call's logging metadata): it never
	// reaches get_optional_params
	delete(chat, "metadata")
	if tools, ok := jsonvalue.Array(chat["tools"]); ok {
		chat["tools"] = withoutAnthropicOnlyToolKeys(tools)
	}
	supported := supportedParams(model, opts.BaseModel)
	sendsEffort, err := opts.Levels.Settle(chat, opts.DropParams)
	if err != nil {
		return Call{}, err
	}
	reasoning := opts.Levels.Settled(chat)
	if sendsEffort && !slices.Contains(supported, "reasoning_effort") {
		// reasoning_effort_needs_allowing
		chatparams.Allow(chat, "reasoning_effort")
	}
	if msg := chatparams.Unsupported("OpenAI", model, chat, supported); msg != "" {
		if !opts.DropParams {
			return Call{}, translate.UnsupportedParams(msg)
		}
		chatparams.DropUnsupported(chat, supported)
	}
	m := &mapper{model: model, drop: opts.DropParams, levels: opts.Levels, optional: map[string]any{}}
	m.names = chatparams.NonDefault(chat)
	m.chat = chat
	f := familyOf(model)
	switch f {
	case oSeries:
		err = m.oSeries()
	case gpt5:
		err = m.gpt5()
	default:
		// OpenAIGPTConfig's (and OpenAIGPTAudioConfig's, and OpenAIUnknownModelConfig's) map_openai_params
		m.copySupported()
	}
	if err != nil {
		return Call{}, err
	}
	optional := m.optional
	chatparams.AddAllowed(optional, chat, m.names)
	settleReasoningEffort(f, optional, opts.DropParams)
	if optional["stream"] != true {
		delete(optional, "stream_options") // OpenAIChatCompletion.completion takes them out
	}
	delete(optional, "max_retries")
	delete(optional, "extra_headers")
	extra := chatparams.ProviderSpecific(chat)
	// EXTRA_BODY_ROUTING_KEYS: the model is never sent in extra_body
	delete(extra, "model")

	body, err := transformRequest(f, model, messages, optional, opts.DropParams)
	if err != nil {
		return Call{}, err
	}
	maps.Copy(body, extra)
	return Call{Body: body, Reasoning: reasoning}, nil
}

// settleReasoningEffort is the Chat Completions form of a reasoning_effort sent as the Responses
// API's {"effort": ..., "summary": ...}. OpenAIGPT5Config.map_openai_params sends its effort
// (_normalize_reasoning_effort_for_chat_completion); for the other configs
// settle_chat_reasoning_effort (litellm/responses/bridge_check.py) sends the effort when nothing
// else would be lost or drop_params is on, and else the object as it came (under drop_params an
// object without an effort is dropped).
func settleReasoningEffort(f family, optional map[string]any, drop bool) {
	e, ok := jsonvalue.Object(optional["reasoning_effort"])
	if !ok {
		return
	}
	effort, hasEffort := e["effort"]
	if f == gpt5 {
		if hasEffort && effort != nil {
			optional["reasoning_effort"] = effort
		}
		return
	}
	level, isText := effort.(string)
	switch {
	case isText && (drop || !collapseLosesFields(e)):
		optional["reasoning_effort"] = level
	case drop:
		delete(optional, "reasoning_effort")
	}
}

// collapseLosesFields is _collapse_loses_fields: whether the object holds more than its effort.
func collapseLosesFields(e map[string]any) bool {
	for k, v := range e {
		if k != "effort" && v != nil {
			return true
		}
	}
	return false
}

// anthropicOnlyToolKeys are _ANTHROPIC_ONLY_TOOL_KEYS: completion() leaves them out of the tools
// of a model that is no Claude.
var anthropicOnlyToolKeys = []string{"input_examples", "eager_input_streaming"}

// withoutAnthropicOnlyToolKeys is _drop_anthropic_only_tool_keys.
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

// mapper is a config's map_openai_params: the non-default parameters (names, in
// get_optional_params' order) of chat mapped into optional.
type mapper struct {
	model    string
	drop     bool
	levels   *effortlevels.Levels
	names    []string
	chat     map[string]any
	optional map[string]any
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

// copySupported is OpenAIGPTConfig._map_openai_params: every remaining parameter the model's config
// supports for the model (not for its base model), as it is.
func (m *mapper) copySupported() {
	supported := familyOf(m.model).params(m.model)
	for _, k := range m.names {
		if slices.Contains(supported, k) {
			m.optional[k] = m.chat[k]
		}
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

// unsupportedEffort refuses a reasoning_effort level the model does not take
// (unsupported_reasoning_effort_message).
func (m *mapper) unsupportedEffort(level string) error {
	return translate.UnsupportedParams(fmt.Sprintf("reasoning_effort %q is not supported on the OpenAI model %s. %s",
		level, m.model, translate.DropParamsHint))
}

// gpt5 is OpenAIGPT5Config.map_openai_params.
func (m *mapper) gpt5() error {
	if isGPT5Search(m.model) {
		if v, ok := m.pop("max_tokens"); ok {
			m.optional["max_completion_tokens"] = v
		}
		m.copySupported()
		return nil
	}
	requested, hasEffort := m.requestedEffort()
	if hasEffort && !m.levels.Declares(requested) && g5RefusesEffort(m.model, requested) {
		if !m.drop {
			return m.unsupportedEffort(requested)
		}
		m.pop("reasoning_effort")
	}
	effective, hasEffective := m.requestedEffort()
	if v, ok := m.pop("max_tokens"); ok {
		m.optional["max_completion_tokens"] = v
	}
	supportsNone := g5SupportsEffort(m.model, "none")
	// effort_resolves_to_none: the effort sent, else the model's default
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
				return translate.UnsupportedParams(fmt.Sprintf("The OpenAI model %s takes logprobs, top_p and top_logprobs "+
					"only when reasoning_effort is \"none\" (sent, or the model's default). %s", m.model, translate.DropParamsHint))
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
			return translate.UnsupportedParams(fmt.Sprintf("The OpenAI model %s takes temperature 1 only while it reasons "+
				"(reasoning_effort other than \"none\"), not %s. %s", m.model, pytext.Number(t), translate.DropParamsHint))
		}
	}
	m.copySupported()
	return nil
}

// oSeries is OpenAIOSeriesConfig.map_openai_params.
func (m *mapper) oSeries() error {
	requested, hasEffort := m.requestedEffort()
	refused := hasEffort && !m.levels.Declares(requested) && !slices.Contains(chatparams.Allowed(m.chat), "reasoning_effort") && oDisablesEffort(m.model, requested)
	if refused && !m.drop {
		return m.unsupportedEffort(requested)
	}
	if v, ok := m.pop("max_tokens"); ok {
		m.optional["max_completion_tokens"] = v
	}
	if t, ok := m.pop("temperature"); ok && t != nil {
		if f, ok := jsonvalue.Float(t); ok && f == 1 {
			m.optional["temperature"] = t
		} else if !m.drop {
			return translate.UnsupportedParams(fmt.Sprintf("The OpenAI model %s is an o-series model, which takes "+
				"temperature 1 only, not %s. %s", m.model, pytext.Number(t), translate.DropParamsHint))
		}
	}
	m.copySupported()
	if refused {
		delete(m.optional, "reasoning_effort")
	}
	return nil
}
