// Package chatparams is LiteLLM's get_optional_params around a provider's map_openai_params: which
// Chat Completions parameters of a call it refuses for a model, and which fields it passes on to the
// provider untouched.
package chatparams

import (
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// order is the order get_optional_params collects the non-default OpenAI parameters in: its
// signature, then the other keys of DEFAULT_CHAT_COMPLETION_PARAM_VALUES, which arrive as keyword
// arguments.
var order = []string{
	"functions", "function_call", "temperature", "top_p", "n", "stream", "stream_options", "stop",
	"max_tokens", "max_completion_tokens", "modalities", "prediction", "audio", "presence_penalty",
	"frequency_penalty", "logit_bias", "user", "response_format", "seed", "tools", "tool_choice",
	"max_retries", "logprobs", "top_logprobs", "extra_headers", "parallel_tool_calls",
	"reasoning_effort", "verbosity", "thinking", "web_search_options", "safety_identifier", "store",
	"prompt_cache_key", "include_server_side_tool_invocations", "service_tier", "prompt_cache_retention",
	"metadata", "context_management",
}

// openAI are the keys of DEFAULT_CHAT_COMPLETION_PARAM_VALUES: the parameters get_optional_params
// maps, as opposed to the provider-specific ones it passes on.
var openAI = append(slices.Clone(order), "model", "custom_llm_provider", "drop_params",
	"allowed_openai_params", "additional_drop_params", "messages", "api_version")

// IsOpenAIParam is whether k is one of the parameters get_optional_params maps (a key of
// DEFAULT_CHAT_COMPLETION_PARAM_VALUES), as opposed to the provider-specific ones it passes on.
func IsOpenAIParam(k string) bool { return slices.Contains(openAI, k) }

// unvalidated are PROVIDER_UNVALIDATED_PARAMS: never refused.
var unvalidated = []string{"user", "stream_options", "stream", "max_retries"}

// Unsupported is _check_valid_arg without drop_params: the message to refuse a call with when chat
// sets parameters the model does not support (supported), or "" when it sets none.
func Unsupported(provider, model string, chat map[string]any, supported []string) string {
	names := unsupportedNames(chat, supported)
	if len(names) == 0 {
		return ""
	}
	return provider + " does not support the parameters " + strings.Join(names, ", ") + " on model " + model + ". " +
		translate.DropParamsHint
}

// DropUnsupported takes the parameters Unsupported would refuse out of chat.
func DropUnsupported(chat map[string]any, supported []string) {
	for _, k := range unsupportedNames(chat, supported) {
		delete(chat, k)
	}
}

func unsupportedNames(chat map[string]any, supported []string) []string {
	var names []string
	for _, k := range order {
		v, ok := chat[k]
		if !ok || v == nil || slices.Contains(unvalidated, k) || slices.Contains(supported, k) {
			continue
		}
		if k == "stream" && v == false {
			continue
		}
		if k == "n" {
			if n, ok := jsonvalue.Integer(v); ok && n == 1 {
				continue
			}
		}
		names = append(names, k)
	}
	return names
}

// ProviderSpecific is add_provider_specific_params_to_optional_params for a provider LiteLLM does not
// call through the OpenAI SDK: the fields of chat that are no OpenAI parameter, passed on as they are.
// The keyword arguments LiteLLM owns (tags, num_retries, fallbacks, ...) never reach it: completion()
// takes them out first (get_non_default_completion_params). Nor do the credentials of a cloud the
// provider is not on (base_pre_process_non_default_params); those of the one it is on are its call's.
func ProviderSpecific(chat map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range chat {
		if v != nil && !slices.Contains(openAI, k) && !slices.Contains(litellmOwned, k) && !strings.HasPrefix(k, internalKwargPrefix) &&
			!strings.HasPrefix(k, "aws_") && !strings.HasPrefix(k, "vertex_") {
			out[k] = jsonvalue.Clone(v)
		}
	}
	return out
}

// NonDefault are the OpenAI parameters chat sets (to anything but None), in the order
// get_optional_params collects them in (its non_default_params): the order a provider's
// map_openai_params handles them in.
func NonDefault(chat map[string]any) []string {
	var names []string
	for _, k := range order {
		if v, ok := chat[k]; ok && v != nil {
			names = append(names, k)
		}
	}
	return names
}
