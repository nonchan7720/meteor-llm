// This file computes the key LiteLLM's response cache stores a response under, for the
// Chat Completions, Responses and Messages APIs of the proxy. It ports LiteLLM v1.113.0:
//
//   - litellm/caching/caching.py: Cache.get_cache_key, _cache_key_fragments, _keyed_param_values,
//     _get_param_value, _get_model_param_value, _get_file_param_value, _format_fragments,
//     _extra_body_beyond_always_keyed_params, _keyed_provider_params_in_extra_body,
//     _hash_cache_key_fragments and _add_namespace_to_cache_key;
//   - litellm/litellm_core_utils/model_param_helper.py: get_all_llm_api_params (params_gen.go),
//     peek_reasoning_summary_aliases and embeds_thought_signature_in_tool_call_id;
//   - litellm/proxy/common_request_processing.py: stream_usage_tracking_updates, the stream_options
//     the proxy adds to a streamed request;
//   - litellm/proxy/common_utils/http_parsing_utils.py: _read_request_body, how the proxy reads a
//     body (orjson, then json.loads), which decides whether a number is an int or a float.
//
// The key is the SHA-256 (lowercase hex) of the request's keyed parameters, each written as
// "<name>: <value>" with no separator, in the order the proxy passes them to the LiteLLM call, and
// "<namespace>:" in front when there is a namespace. A value is written with Python's str() (a str
// as it is) and a dict or list with repr(), so the order of a JSON object's keys counts: Key reads
// the client's body itself rather than a decoded map.
//
// The order is the proxy's, as testdata/keys.json records it from the proxy: model (the model
// group), then the deployment's litellm_params in the configuration's order, then for Chat
// Completions messages, then the rest of the body in the client's order. A field both set keeps the
// deployment's place and takes the client's value. Chat Completions ends with "stream: False" when
// the request has no stream field.
//
// Not ported: the semantic caches' tenant scope (_get_semantic_cache_tenant_scope),
// litellm.enable_caching_on_provider_specific_optional_params (off by default; it keys every
// parameter LiteLLM does not own), router_settings.caching_groups and model_id (the proxy always
// keys on the model group), a preset cache_key or preset_cache_key, and the other call types.
// What fixes the namespace and SupportsStreamOptions is the caller's: see Request.

package responsecache

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// Request is what a request's cache key is computed from.
type Request struct {
	// CallType is the API: hook.CallTypeCompletion, hook.CallTypeResponses or
	// hook.CallTypeAnthropicMessages.
	CallType hook.CallType
	// Body is the client's JSON body as it was received.
	Body []byte
	// ModelGroup is the model group the request was routed in (the metadata's model_group): the
	// key's model.
	ModelGroup string
	// DeploymentParams is the litellm_params of the deployment the request was routed to, as a JSON
	// object in the configuration's order (nil for none). Only the parameters LiteLLM keys on count
	// (temperature, max_tokens, extra_body, ...): credentials and the deployment's model do not. A
	// number keeps the int or float the configuration wrote (YAML's 1 is an int, 1.0 a float).
	DeploymentParams []byte
	// Overrides are the parameters the fallback target that serves the request overrides, as a JSON
	// object (nil for none): each replaces the request's in its place, or comes last.
	Overrides []byte
	// Namespace prefixes the key (empty for none). LiteLLM takes the request's cache.namespace, else
	// its metadata.redis_namespace, else cache_params.namespace: see ResolveNamespace.
	Namespace string
	// AlwaysIncludeStreamUsage is general_settings.always_include_stream_usage (nil when unset).
	AlwaysIncludeStreamUsage *bool
	// SupportsStreamOptions tells whether every deployment of the model group takes stream_options
	// (LiteLLM's model_deployments_support_stream_options: get_supported_openai_params of each
	// deployment's model lists it). With it, and AlwaysIncludeStreamUsage unset, the proxy asks a
	// streamed Chat Completions call for its usage, and the key has the stream_options it sends.
	SupportsStreamOptions bool
}

// Key is the key LiteLLM's response cache keeps the response to r under. It fails on a body (or
// DeploymentParams, or Overrides) that is not a JSON object LiteLLM's proxy reads.
func Key(r Request) (string, error) {
	if r.ModelGroup == "" {
		return "", errors.New("responsecache: no model group")
	}
	body, err := decodeBody(r.Body)
	if err != nil {
		return "", err
	}
	deployment := &object{}
	if len(r.DeploymentParams) > 0 {
		if deployment, err = decodeBody(r.DeploymentParams); err != nil {
			return "", err
		}
	}
	overrides := &object{}
	if len(r.Overrides) > 0 {
		if overrides, err = decodeBody(r.Overrides); err != nil {
			return "", err
		}
	}
	addStreamUsage(body, r.CallType, r.AlwaysIncludeStreamUsage, r.SupportsStreamOptions)

	// The keyword arguments in the order the proxy's router passes them to the LiteLLM call, as the
	// proxy cases of testdata/keys.json record it. The other arguments it passes (credentials,
	// metadata, litellm_call_id, ...) are not keyed.
	chat := r.CallType == hook.CallTypeCompletion
	kwargs := &object{}
	kwargs.set("model", r.ModelGroup)
	for i, k := range deployment.keys {
		if k != "model" {
			kwargs.set(k, deployment.vals[i])
		}
	}
	if messages, ok := body.get("messages"); ok && chat {
		kwargs.set("messages", messages)
	}
	for i, k := range body.keys {
		if k != "model" {
			kwargs.set(k, body.vals[i])
		}
	}
	if _, ok := kwargs.get("stream"); !ok && chat {
		kwargs.set("stream", false)
	}
	// run_async_fallback updates the arguments of the call that failed, which have the proxy's stream
	for i, k := range overrides.keys {
		if k != "model" {
			kwargs.set(k, overrides.vals[i])
		}
	}
	return keyOf(kwargs, r.Namespace), nil
}

// ResolveNamespace is the namespace _add_namespace_to_cache_key puts in front of a key: the
// request's cache.namespace (as the proxy kept it, after the key's cache controls), else the
// request metadata's redis_namespace, else the configuration's cache_params.namespace.
func ResolveNamespace(request, redis, configured string) string {
	return cmp.Or(request, redis, configured)
}

// addStreamUsage is stream_usage_tracking_updates: the stream_options the proxy sets on a streamed
// request before it is routed. With always_include_stream_usage unset, it asks a Chat Completions
// call for its usage when the client did not, and the deployments take stream_options.
func addStreamUsage(data *object, callType hook.CallType, always *bool, supportsStreamOptions bool) {
	if stream, _ := data.get("stream"); stream != true {
		return
	}
	options, present := data.get("stream_options")
	dict, isDict := options.(*object)
	withUsage := func() *object {
		merged := &object{}
		if isDict {
			for i, k := range dict.keys {
				merged.set(k, dict.vals[i])
			}
		}
		merged.set("include_usage", true)
		return merged
	}
	if always != nil {
		if !*always {
			return
		}
		if _, has := dict.get("include_usage"); !present || isDict && !has {
			data.set("stream_options", withUsage())
		}
		return
	}
	if callType != hook.CallTypeCompletion {
		return
	}
	if usage, _ := dict.get("include_usage"); usage == true || !supportsStreamOptions {
		return
	}
	data.set("stream_options", withUsage())
}

// keyOf is get_cache_key of kwargs, whose model is already the value _get_model_param_value returns.
func keyOf(kwargs *object, namespace string) string {
	sum := sha256.Sum256([]byte(fragments(kwargs)))
	key := hex.EncodeToString(sum[:])
	if namespace != "" {
		key = namespace + ":" + key
	}
	return key
}

var (
	keyed       = setOf(keyedParams)
	alwaysKeyed = setOf(alwaysKeyedProviderParams)
)

func setOf(names []string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

// fragments is _cache_key_fragments (for a cache that is not semantic), joined.
func fragments(kwargs *object) string {
	var b strings.Builder
	write := func(name string, v any) {
		b.WriteString(name)
		b.WriteString(": ")
		b.WriteString(str(v))
	}
	for i, name := range kwargs.keys {
		v := kwargs.vals[i]
		switch {
		case keyed[name] || alwaysKeyed[name]:
			if v = paramValue(name, v, kwargs); v != nil && (!alwaysKeyed[name] || truthy(v)) {
				write(name, v)
			}
		case name == "extra_body":
			if forwarded := extraBodyBeyondAlwaysKeyedParams(v); forwarded.len() > 0 {
				write(name, forwarded)
			}
		}
	}
	if extraBody, ok := kwargs.get("extra_body"); ok {
		if dict, ok := extraBody.(*object); ok {
			for _, name := range alwaysKeyedProviderParams { // sorted
				if v, _ := dict.get(name); truthy(v) {
					write("extra_body."+name, v)
				}
			}
		}
	}
	if summary := reasoningSummary(kwargs); summary != nil {
		write("reasoning_summary", summary)
	}
	if v, _ := kwargs.get("thought_signature_in_tool_call_id"); pydanticFalse(v) {
		b.WriteString("thought_signature_in_tool_call_id: False")
	}
	return b.String()
}

// paramValue is _get_param_value.
func paramValue(name string, v any, kwargs *object) any {
	switch name {
	case "model":
		return str(v)
	case "file":
		// _get_file_param_value: a JSON value has no name attribute
		metadata, params := dictOf(kwargs, "metadata"), dictOf(kwargs, "litellm_params")
		checksum, _ := metadata.get("file_checksum")
		fileName, _ := metadata.get("file_name")
		paramsFileName, _ := params.get("file_name")
		return or(checksum, nil, fileName, paramsFileName)
	}
	return v
}

func dictOf(o *object, key string) *object {
	v, _ := o.get(key)
	dict, _ := v.(*object)
	return dict
}

// extraBodyBeyondAlwaysKeyedParams is _extra_body_beyond_always_keyed_params: a dict without the
// always-keyed parameters (they are keyed apart), or a list of key-value pairs as a dict, without the
// always-keyed parameters that are falsy.
func extraBodyBeyondAlwaysKeyedParams(raw any) *object {
	out := &object{}
	switch x := raw.(type) {
	case *object:
		for i, k := range x.keys {
			if !alwaysKeyed[k] {
				out.set(k, x.vals[i])
			}
		}
	case []any:
		pairs := &object{}
		for _, item := range x {
			key, value, ok := extraBodyPair(item)
			if !ok {
				return &object{}
			}
			pairs.set(key, value)
		}
		for i, k := range pairs.keys {
			if !alwaysKeyed[k] || truthy(pairs.vals[i]) {
				out.set(k, pairs.vals[i])
			}
		}
	}
	return out
}

// extraBodyPair is _extra_body_pair: a str of two characters or a list of two items, the first a str.
func extraBodyPair(item any) (string, any, bool) {
	switch x := item.(type) {
	case string:
		if r := []rune(x); len(r) == 2 {
			return string(r[0]), string(r[1]), true
		}
	case []any:
		if key, isStr := first(x).(string); isStr && len(x) == 2 {
			return key, x[1], true
		}
	}
	return "", nil, false
}

func first(items []any) any {
	if len(items) == 0 {
		return nil
	}
	return items[0]
}

// reasoningSummary is peek_reasoning_summary_aliases: reasoningSummary, else reasoning_summary, at the
// top level and then in a dict extra_body (the first present wins, even when it is None).
func reasoningSummary(kwargs *object) any {
	for _, source := range []*object{kwargs, dictOf(kwargs, "extra_body")} {
		for _, name := range []string{"reasoningSummary", "reasoning_summary"} {
			if v, ok := source.get(name); ok {
				return v
			}
		}
	}
	return nil
}

// pydanticFalse tells whether pydantic reads v as False for a bool | None (lax mode):
// embeds_thought_signature_in_tool_call_id is false only then.
func pydanticFalse(v any) bool {
	switch x := v.(type) {
	case bool:
		return !x
	case pyInt:
		return x == "0"
	case float64:
		return x == 0
	case string:
		return slices.Contains([]string{"0", "off", "f", "false", "n", "no"}, strings.ToLower(x))
	}
	return false
}
