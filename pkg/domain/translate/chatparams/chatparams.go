// Package chatparams is LiteLLM's get_optional_params around a provider's map_openai_params: which
// Chat Completions parameters of a call it refuses for a model, and which fields it passes on to the
// provider untouched.
package chatparams

import (
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// order is the order get_optional_params collects the non-default OpenAI parameters in: its
// signature, then the other keys of DEFAULT_CHAT_COMPLETION_PARAM_VALUES, which arrive as keyword
// arguments.
var order = []string{
	"functions", "function_call", "temperature", "top_p", "n", "stream", "stream_options", "stop",
	"max_tokens", "max_completion_tokens", "modalities", "prediction", "audio", "presence_penalty",
	"frequency_penalty", "logit_bias", "user", "response_format", "seed", "tools", "tool_choice",
	"max_retries", "logprobs", "top_logprobs", "extra_headers", "api_version", "parallel_tool_calls",
	"reasoning_effort", "verbosity", "thinking", "web_search_options", "safety_identifier", "store",
	"prompt_cache_key", "include_server_side_tool_invocations", "service_tier", "prompt_cache_retention",
	"metadata", "context_management",
}

// openAI are the keys of DEFAULT_CHAT_COMPLETION_PARAM_VALUES: the parameters get_optional_params
// maps, as opposed to the provider-specific ones it passes on.
var openAI = append(slices.Clone(order), "model", "custom_llm_provider", "drop_params",
	"allowed_openai_params", "additional_drop_params", "messages")

// unvalidated are PROVIDER_UNVALIDATED_PARAMS: never refused.
var unvalidated = []string{"user", "stream_options", "stream", "max_retries"}

// Unsupported is _check_valid_arg without drop_params: the message LiteLLM refuses a call with when
// chat sets parameters the model does not support (supported), or "" when it sets none.
func Unsupported(provider, model string, chat map[string]any, supported []string) string {
	names := unsupportedNames(chat, supported)
	if len(names) == 0 {
		return ""
	}
	return Refusal(provider, model, names, "")
}

// DropUnsupported takes the parameters Unsupported would refuse out of chat.
func DropUnsupported(chat map[string]any, supported []string) {
	for _, k := range unsupportedNames(chat, supported) {
		delete(chat, k.(string))
	}
}

func unsupportedNames(chat map[string]any, supported []string) []any {
	var names []any
	for _, k := range order {
		v, ok := chat[k]
		if !ok || v == nil || slices.Contains(unvalidated, k) || slices.Contains(supported, k) {
			continue
		}
		if k == "stream" && v == false {
			continue
		}
		if k == "n" {
			if n, ok := pyvalue.Integer(v); ok && n == 1 {
				continue
			}
		}
		names = append(names, k)
	}
	return names
}

// Refusal is the message of LiteLLM's UnsupportedParamsError for the parameters names of a call to
// provider's model; reason, if any, is a sentence put after the model.
func Refusal(provider, model string, names []any, reason string) string {
	list := pyvalue.PyRepr(names)
	if reason != "" {
		reason = " " + reason
	}
	return provider + " does not support parameters: " + list + ", for model=" + model + "." + reason +
		" To drop these, set `litellm.drop_params=True` or for proxy:\n\n`litellm_settings:\n drop_params: true`\n. \n" +
		" If you want to use these params dynamically send allowed_openai_params=" + list + " in your request."
}

// ProviderSpecific is add_provider_specific_params_to_optional_params for a provider LiteLLM does not
// call through the OpenAI SDK: the fields of chat that are no OpenAI parameter, passed on as they are.
// The keyword arguments LiteLLM owns (tags, num_retries, fallbacks, ...) never reach it: completion()
// takes them out first (get_non_default_completion_params).
func ProviderSpecific(chat map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range chat {
		if v != nil && !slices.Contains(openAI, k) && !slices.Contains(litellmOwned, k) && !strings.HasPrefix(k, internalKwargPrefix) {
			out[k] = pyvalue.Clone(v)
		}
	}
	return out
}
