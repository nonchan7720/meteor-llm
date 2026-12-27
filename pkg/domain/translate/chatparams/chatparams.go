// Package chatparams is LiteLLM's get_optional_params around a provider's map_openai_params: which
// Chat Completions parameters of a call it refuses for a model, and which fields it passes on to the
// provider untouched.
package chatparams

import (
	"maps"
	"regexp"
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
	"max_retries", "logprobs", "top_logprobs", "extra_headers", "api_version", "parallel_tool_calls",
	"reasoning_effort", "verbosity", "thinking", "web_search_options", "safety_identifier", "store",
	"prompt_cache_key", "include_server_side_tool_invocations", "service_tier", "prompt_cache_retention",
	"metadata", "context_management",
}

// openAI are the keys of DEFAULT_CHAT_COMPLETION_PARAM_VALUES: the parameters get_optional_params
// maps, as opposed to the provider-specific ones it passes on.
var openAI = append(slices.Clone(order), "model", "custom_llm_provider", "drop_params",
	"allowed_openai_params", "additional_drop_params", "messages")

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
	supported = append(slices.Clone(supported), Allowed(chat)...)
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

// allowedField is the field that names the parameters a call sends though its model does not take them.
const allowedField = "allowed_openai_params"

// paramName is _PARAM_NAME: a name in an allowed_openai_params that is text.
var paramName = regexp.MustCompile(`[\p{L}\p{N}_]+`)

// Allowed are the names in chat's allowed_openai_params (allowed_openai_param_names): a list's texts, an
// object's keys or a text's words. They are never refused nor dropped as unsupported, and sent as they are
// when the provider's mapping leaves them (AddAllowed).
func Allowed(chat map[string]any) []string {
	switch v := chat[allowedField].(type) {
	case string:
		return paramName.FindAllString(v, -1)
	case map[string]any:
		return slices.Sorted(maps.Keys(v))
	case []any:
		var names []string
		for _, e := range v {
			if name, ok := e.(string); ok {
				names = append(names, name)
			}
		}
		return names
	}
	return nil
}

// Allow adds name to chat's allowed_openai_params.
func Allow(chat map[string]any, name string) {
	var names []any
	for _, n := range append(Allowed(chat), name) {
		names = append(names, n)
	}
	chat[allowedField] = names
}

// AddAllowed is apply_openai_param_overrides: the parameters chat allows that the provider's mapping has
// neither put in optional nor taken out of names, the non-default ones, are added to optional as they are.
func AddAllowed(optional, chat map[string]any, names []string) {
	for _, k := range Allowed(chat) {
		if _, ok := optional[k]; !ok && slices.Contains(names, k) {
			optional[k] = chat[k]
		}
	}
}

// ProviderSpecific is add_provider_specific_params_to_optional_params for a provider LiteLLM does not
// call through the OpenAI SDK: the fields of chat that are no OpenAI parameter, passed on as they are.
// The keyword arguments LiteLLM owns (tags, num_retries, fallbacks, ...) never reach it: completion()
// takes them out first (get_non_default_completion_params).
func ProviderSpecific(chat map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range chat {
		if v != nil && PassedOn(k) {
			out[k] = jsonvalue.Clone(v)
		}
	}
	return out
}

// PassedOn is whether the field k is no OpenAI parameter and none LiteLLM owns, so that a call passes it on.
func PassedOn(k string) bool {
	return !slices.Contains(openAI, k) && !slices.Contains(litellmOwned, k) && !strings.HasPrefix(k, internalKwargPrefix)
}

// throughOpenAI are the providers LiteLLM calls through the OpenAI SDK: the fields that are no OpenAI
// parameter go in the call's extra_body.
var throughOpenAI = []string{"openai", "azure"}

// Logged are the parameters LiteLLM logs for a chat call (pre_process_non_default_params): the OpenAI
// parameters as the call has them, before the provider's mapping drops or renames any, and the provider's
// own where they are arguments of the call rather than its extra_body, all without their sensitive keys.
func Logged(provider string, chat map[string]any) map[string]any {
	out := map[string]any{}
	if !slices.Contains(throughOpenAI, provider) {
		out = ProviderSpecific(chat)
	}
	for _, k := range NonDefault(chat) {
		out[k] = chat[k]
	}
	return WithoutSensitiveKeys(out)
}

// WithoutSensitiveKeys is remove_sensitive_keys_from_dict: the keys that name a credential are left out of
// an object and the objects in it, not of those in an array. A schema's property of such a name goes with
// them, as does prompt_cache_key.
func WithoutSensitiveKeys(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		name := strings.ToLower(k)
		if name == "token" || strings.HasSuffix(name, "_token") ||
			slices.ContainsFunc([]string{"key", "secret", "access", "credential"}, func(s string) bool { return strings.Contains(name, s) }) {
			continue
		}
		if o, ok := v.(map[string]any); ok {
			v = WithoutSensitiveKeys(o)
		}
		out[k] = v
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
