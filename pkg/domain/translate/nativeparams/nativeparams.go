// Package nativeparams is what LiteLLM sends a provider that serves the call's API itself (the
// Responses API on OpenAI and Azure, the Messages API on Anthropic): the fields that API names, and
// none of the others. LiteLLM's own keyword arguments (fastest_response, num_retries, ...) and fields
// it does not know never reach the provider.
package nativeparams

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// IsResponsesParam is whether k is a field Responses sends besides model and input.
func IsResponsesParam(k string) bool { return responsesParams[k] }

// IsMessagesParam is whether k is a field Messages sends besides model and messages.
func IsMessagesParam(k string) bool { return messagesParams[k] }

// maxOpenAIMetadata is how many metadata entries add_openai_metadata keeps: OpenAI takes 16.
const maxOpenAIMetadata = 16

// Responses is the body litellm.responses() sends a Responses provider for the client's body (the
// proxy's own fields already out): model, input and the fields of ResponsesAPIOptionalRequestParams
// that are not null (get_requested_response_api_optional_param), with the reasoning a chat
// reasoning_effort asks for (Reasoning), the metadata OpenAI takes (add_openai_metadata) and the
// stream options the Responses API has (normalize_responses_api_stream_options). ExtraBody's fields are
// merged in last.
// metadataOrder is the order the client sent the metadata's keys in (MetadataOrder).
func Responses(body map[string]any, metadataOrder []string) map[string]any {
	out := map[string]any{}
	for k, v := range body {
		if (k == "model" || k == "input" || responsesParams[k]) && v != nil {
			out[k] = v
		}
	}
	if reasoning := Reasoning(body); reasoning != nil {
		out["reasoning"] = reasoning
	}
	if v, ok := out["metadata"]; ok {
		if metadata, ok := jsonvalue.Object(v); ok {
			out["metadata"] = OpenAIMetadata(metadata, metadataOrder)
		} else {
			delete(out, "metadata")
		}
	}
	if v, ok := out["stream_options"]; ok {
		options, _ := jsonvalue.Object(v)
		if obfuscates, ok := options["include_obfuscation"].(bool); ok {
			out["stream_options"] = map[string]any{"include_obfuscation": obfuscates}
		} else {
			delete(out, "stream_options")
		}
	}
	return out
}

// ExtraBody are the fields of the client's body's extra_body, which the OpenAI SDK merges into the
// request it sends, over its parameters: LiteLLM neither maps nor logs them. Its model and stream are left
// out, where LiteLLM sends them: the proxy checked the key for the request's model alone, and reads the
// answer as the request's stream says.
func ExtraBody(body map[string]any) map[string]any {
	extra, ok := jsonvalue.Object(body["extra_body"])
	if !ok {
		return nil
	}
	extra = maps.Clone(extra)
	delete(extra, "model")
	delete(extra, "stream")
	return extra
}

// CheckExtraBody refuses an extra_body, given as v, that is no object: response_api_handler fails on it
// before it sends the call, once the parameters are mapped. An empty value counts as none. LiteLLM's proxy
// answers a Responses client 400 for a call that is not streamed (stream), and else the failure's own 500.
func CheckExtraBody(v any, stream bool) error {
	if _, ok := jsonvalue.Object(v); ok || !jsonvalue.Truthy(v) {
		return nil
	}
	e := &hook.HTTPError{StatusCode: http.StatusInternalServerError, Class: "APIConnectionError", Refused: hook.RefusedUnsent,
		Detail: "extra_body must be an object, not " + jsonvalue.JSONType(v) + "."}
	if !stream {
		e.ClientStatus = http.StatusBadRequest
	}
	return e
}

// Reasoning is the reasoning litellm.responses() sends for the client's body: the client's own, else
// the one a chat reasoning_effort (the client's, or the one an auto router's tier sets) asks for
// (map_reasoning_effort); nil for neither.
func Reasoning(body map[string]any) any {
	if r := body["reasoning"]; r != nil {
		return r
	}
	effort := body["reasoning_effort"]
	if effort == nil {
		return nil
	}
	if o, ok := jsonvalue.Object(effort); ok {
		return o
	}
	return map[string]any{"effort": effort}
}

// OpenAIMetadata is add_openai_metadata: the string values of metadata but hidden_params, the first
// 16 of them in the client's order (order, as MetadataOrder reads it; nil for none known).
func OpenAIMetadata(metadata map[string]any, order []string) map[string]any {
	out := map[string]any{}
	for _, k := range keysInOrder(metadata, order) {
		if len(out) == maxOpenAIMetadata {
			break
		}
		if k == "hidden_params" {
			continue
		}
		if s, ok := metadata[k].(string); ok {
			out[k] = s
		}
	}
	return out
}

// keysInOrder are the keys of m: those of order first, in its order, then the others sorted.
func keysInOrder(m map[string]any, order []string) []string {
	keys := make([]string, 0, len(m))
	seen := map[string]bool{}
	for _, k := range order {
		if _, ok := m[k]; ok && !seen[k] {
			keys = append(keys, k)
			seen[k] = true
		}
	}
	var rest []string
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	return append(keys, rest...)
}

// Messages is the body LiteLLM sends an Anthropic Messages provider for the client's body (the
// proxy's own fields already out): model, messages and the fields of
// anthropic_messages_optional_param_keys() that are not null
// (get_requested_anthropic_messages_optional_param, and the Rust core's _body_fields), with the
// metadata's user_id alone (_anthropic_metadata). extra_body is not among them: it is not sent.
func Messages(body map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range body {
		if (k == "model" || k == "messages" || messagesParams[k]) && v != nil {
			out[k] = v
		}
	}
	if metadata, ok := jsonvalue.Object(out["metadata"]); ok {
		only := map[string]any{}
		if v, ok := metadata["user_id"]; ok {
			only["user_id"] = v
		}
		out["metadata"] = only
	}
	return out
}

// MetadataOrder is the order of the keys of the metadata object of the JSON body raw, as Python's
// dict keeps them (a key sent twice keeps its first place); nil when raw has none.
func MetadataOrder(raw []byte) []string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var top map[string]json.RawMessage
	if err := dec.Decode(&top); err != nil {
		return nil
	}
	// the last metadata wins, as it does in the decoded body
	metadata, ok := top["metadata"]
	if !ok {
		return nil
	}
	return objectKeys(metadata)
}

// objectKeys are the keys of the JSON object raw in their first places, or nil when it is none.
func objectKeys(raw json.RawMessage) []string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	var keys []string
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return keys
		}
		k, _ := t.(string)
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return keys
		}
	}
	return keys
}
