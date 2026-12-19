package azurechat

import (
	"regexp"
	"slices"
	"strings"
)

// family is the LiteLLM chat config that serves an Azure deployment (ProviderConfigManager._get_azure_config).
type family int

const (
	// gpt is AzureOpenAIConfig: the GPT-4 family and every deployment of no other family.
	gpt family = iota
	// gpt5 is AzureOpenAIGPT5Config.
	gpt5
	// oSeries is AzureOpenAIO1Config.
	oSeries
)

// familyOf is _get_azure_config's choice for the detection model (the base model, else the deployment name).
func familyOf(model string) family {
	switch {
	case isOSeries(model):
		return oSeries
	case isGPT5(model):
		return gpt5
	}
	return gpt
}

// isOSeries is AzureOpenAIO1Config.is_o_series_model.
func isOSeries(model string) bool {
	return strings.Contains(model, "o1") || strings.Contains(model, "o3") || strings.Contains(model, "o4") ||
		strings.Contains(model, "o_series/")
}

// lastSegment is model.split("/")[-1].
func lastSegment(model string) string {
	return model[strings.LastIndex(model, "/")+1:]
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

// isGPT5 is AzureOpenAIGPT5Config.is_model_gpt_5_model.
func isGPT5(model string) bool {
	return isGPTReasoningSeries(model) || isChatLatest(model) || strings.Contains(model, "gpt5_series")
}

// isGPT5Search is is_model_gpt_5_search_model.
func isGPT5Search(model string) bool {
	return strings.Contains(model, "gpt-5") && strings.Contains(model, "search")
}

// isGPT52 is is_model_gpt_5_2_model.
func isGPT52(model string) bool {
	name := lastSegment(model)
	return strings.HasPrefix(name, "gpt-5.2") || strings.HasPrefix(name, "gpt-5.4")
}

// requiresMaxCompletionTokens is AzureOpenAIConfig.requires_max_completion_tokens.
func requiresMaxCompletionTokens(model string) bool {
	return strings.Contains(model, "gpt-5") || strings.Contains(model, "gpt-6") || isChatLatest(model) ||
		strings.Contains(model, "gpt5_series")
}

var digitDashDigit = regexp.MustCompile(`(\d)-(\d)`)

// takesResponseFormat is AzureOpenAIConfig._is_response_format_supported_model.
func takesResponseFormat(model string) bool {
	normalized := digitDashDigit.ReplaceAllString(model, "$1.$2")
	return !strings.Contains(normalized, "gpt-3.5") && !strings.Contains(model, "gpt-35")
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

// gptParams is AzureOpenAIConfig.get_supported_openai_params.
var gptParams = []string{
	"temperature", "n", "stream", "stream_options", "stop", "max_tokens", "max_completion_tokens", "tools",
	"tool_choice", "presence_penalty", "frequency_penalty", "logit_bias", "user", "function_call", "functions",
	"tools", "tool_choice", "top_p", "logprobs", "top_logprobs", "response_format", "seed", "extra_headers",
	"parallel_tool_calls", "prediction", "modalities", "audio", "web_search_options", "prompt_cache_key", "store",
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

// openAIGPT5Params is OpenAIGPT5Config.get_supported_openai_params.
func openAIGPT5Params(model string) []string {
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

// gpt5Params is AzureOpenAIGPT5Config.get_supported_openai_params.
func gpt5Params(model string) []string {
	params := openAIGPT5Params(model)
	deployment := []string{"tool_choice"}
	if isChatLatest(model) {
		deployment = []string{"tool_choice", "user"}
	}
	logprobs := isGPT52(model)
	if g5SupportsEffort(model, "none") && !logprobs {
		params = without(params, "logprobs", "top_logprobs")
	}
	azure := deployment
	if logprobs {
		azure = append(slices.Clone(deployment), "logprobs", "top_logprobs")
	}
	for _, p := range azure {
		if !slices.Contains(params, p) {
			params = append(params, p)
		}
	}
	return params
}

// oSeriesParams is AzureOpenAIO1Config.get_supported_openai_params.
func oSeriesParams(model string) []string {
	params := openAIParams(model)
	// _get_o_series_only_params: a model the cost map knows says whether it reasons; any other is assumed to
	if !has(model, capOInModelList) || has(model, capOReasoning) {
		params = append(params, "reasoning_effort")
	}
	return without(params, "logprobs", "top_p", "presence_penalty", "frequency_penalty", "top_logprobs")
}

// supportedParams is get_supported_openai_params(model, "azure"): the parameters of the detection model's config.
func supportedParams(model string) []string {
	switch familyOf(model) {
	case oSeries:
		return oSeriesParams(model)
	case gpt5:
		return gpt5Params(model)
	}
	return slices.Clone(gptParams)
}

// Supports reports whether LiteLLM sends param to the Azure deployment
// (get_supported_openai_params(deployment, "azure")).
func Supports(deployment, param string) bool {
	return slices.Contains(supportedParams(deployment), param)
}
