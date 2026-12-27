package openaichat

import (
	"slices"
	"strings"
)

// family is the LiteLLM chat config that serves an OpenAI model
// (ProviderConfigManager.get_provider_chat_config for the openai provider).
type family int

const (
	// gpt is OpenAIGPTConfig: an OpenAI catalog model of no other family (the GPT-4 family, the gpt-audio
	// models, whose OpenAIGPTAudioConfig maps the same).
	gpt family = iota
	// unknown is OpenAIUnknownModelConfig: a model the OpenAI catalog does not list (a proxy alias,
	// typically), which forwards reasoning_effort for the server to decide on.
	unknown
	// gpt5 is OpenAIGPT5Config.
	gpt5
	// oSeries is OpenAIOSeriesConfig.
	oSeries
)

// familyOf is get_provider_chat_config's choice for the model.
func familyOf(model string) family {
	switch {
	case isOSeries(model):
		return oSeries
	case isGPT5(model):
		return gpt5
	case !has(model, capCatalog):
		return unknown
	}
	return gpt
}

// lastSegment is model.split("/")[-1].
func lastSegment(model string) string {
	return model[strings.LastIndex(model, "/")+1:]
}

// isOSeries is OpenAIOSeriesConfig.is_model_o_series_model: an o<digit> name of the OpenAI catalog.
func isOSeries(model string) bool {
	name := lastSegment(model)
	return len(name) > 1 && name[0] == 'o' && name[1] >= '0' && name[1] <= '9' && has(name, capCatalog)
}

// isChatLatest is is_chat_latest_name.
func isChatLatest(model string) bool {
	name := lastSegment(model)
	return name == "chat-latest" || strings.Contains(name, "gpt-chat-latest")
}

// isGPTReasoningSeries is is_gpt_reasoning_series_name.
func isGPTReasoningSeries(model string) bool {
	return (strings.Contains(model, "gpt-5") || strings.Contains(model, "gpt-6")) &&
		!strings.Contains(lastSegment(model), "gpt-5-chat")
}

// isGPT5 is OpenAIGPT5Config.is_openai_gpt_5_model: the GPT-5 reasoning series, and a chat-latest
// name only when OpenAI serves it (is_openai_chat_latest_model).
func isGPT5(model string) bool {
	if isChatLatest(model) {
		return has(strings.TrimPrefix(model, "openai/"), capCatalog)
	}
	return isGPTReasoningSeries(model)
}

// isGPT5Search is is_model_gpt_5_search_model.
func isGPT5Search(model string) bool {
	return strings.Contains(model, "gpt-5") && strings.Contains(model, "search")
}

// openAIParams is OpenAIGPTConfig.get_supported_openai_params.
func openAIParams(model string) []string {
	params := []string{
		"frequency_penalty", "logit_bias", "logprobs", "top_logprobs", "max_tokens", "max_completion_tokens",
		"modalities", "prediction", "n", "presence_penalty", "seed", "stop", "stream", "stream_options",
		"temperature", "top_p", "tools", "tool_choice", "function_call", "functions", "max_retries",
		"extra_headers", "parallel_tool_calls", "audio", "web_search_options", "service_tier",
		"safety_identifier", "prompt_cache_key", "prompt_cache_retention", "store",
	}
	if model != "gpt-3.5-turbo-16k" && model != "gpt-4" {
		params = append(params, "response_format")
	}
	if has(model, capCatalog) {
		params = append(params, "user")
	}
	return params
}

// gpt5SearchParams are the parameters of a GPT-5 search model.
var gpt5SearchParams = []string{
	"max_tokens", "max_completion_tokens", "stream", "stream_options", "web_search_options", "service_tier",
	"safety_identifier", "response_format", "user", "store", "verbosity", "max_retries", "extra_headers",
}

// without is params without the excluded ones.
func without(params []string, excluded ...string) []string {
	return slices.DeleteFunc(slices.Clone(params), func(p string) bool { return slices.Contains(excluded, p) })
}

// gpt5Params is OpenAIGPT5Config.get_supported_openai_params.
func gpt5Params(model string) []string {
	if isGPT5Search(model) {
		return slices.Clone(gpt5SearchParams)
	}
	params := append(openAIParams(model), "reasoning_effort", "verbosity")
	if !isChatLatest(model) && !has(model, capToolChoice) {
		// list.remove: the first one only
		if i := slices.Index(params, "tool_choice"); i >= 0 {
			params = slices.Delete(params, i, i+1)
		}
	}
	excluded := []string{"presence_penalty", "frequency_penalty", "stop", "logit_bias", "modalities", "prediction", "audio",
		"web_search_options"}
	if !g5SupportsEffort(model, "none") {
		excluded = append(excluded, "logprobs", "top_p", "top_logprobs")
	}
	return without(params, excluded...)
}

// oSeriesParams is OpenAIOSeriesConfig.get_supported_openai_params.
func oSeriesParams(model string) []string {
	params := append(openAIParams(model), "reasoning_effort")
	excluded := []string{"logprobs", "top_p", "presence_penalty", "frequency_penalty", "top_logprobs"}
	if !has(model, capOFunctionCalling) {
		excluded = append(excluded, "tools", "tool_choice", "function_call", "functions")
	}
	if !has(model, capOParallelToolCalls) {
		excluded = append(excluded, "parallel_tool_calls")
	}
	if !has(model, capOResponseSchema) {
		excluded = append(excluded, "response_format")
	}
	return without(params, excluded...)
}

// params is the family config's get_supported_openai_params for model.
func (f family) params(model string) []string {
	switch f {
	case oSeries:
		return oSeriesParams(model)
	case gpt5:
		return gpt5Params(model)
	case unknown:
		return append(openAIParams(model), "reasoning_effort")
	}
	return openAIParams(model)
}

// supportedParams is get_supported_openai_params(model, "openai", base_model): the parameters of the
// model's config for the model, and for the base model too when the deployment names one (the
// config is still the model's).
func supportedParams(model, baseModel string) []string {
	f := familyOf(model)
	params := f.params(model)
	if baseModel == "" || baseModel == model {
		return params
	}
	// list(dict.fromkeys(...)): the model's first, then the base model's others, each once
	out := make([]string, 0, len(params))
	for _, p := range append(params, f.params(baseModel)...) {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// SupportedParams is get_supported_openai_params(model, "openai"): the Chat Completions parameters
// LiteLLM sends OpenAI for the model; it refuses the others (or leaves them out with drop_params).
func SupportedParams(model string) []string {
	return supportedParams(model, "")
}

// TakesEffort is whether LiteLLM's router leaves a reasoning effort that an auto router's tier adds to a call to
// OpenAI's model: the model takes one, and listed, the levels the cost map lists for a GPT-5 model, has it
// (_deployment_supports_param). An effort that is no level is not looked up.
func TakesEffort(model, baseModel string, effort any, listed func(model string) ([]string, bool)) bool {
	if !slices.Contains(supportedParams(model, baseModel), "reasoning_effort") {
		return false
	}
	level, ok := effortLevel(effort)
	if !ok || !isGPT5(model) {
		return true
	}
	levels, ok := listed(model)
	return !ok || slices.Contains(levels, level)
}
