// Package nativeparams is what LiteLLM sends a provider that serves the call's API itself (the
// Responses API on OpenAI and Azure, the Messages API on Anthropic): the fields that API names, and
// none of the others. LiteLLM's own keyword arguments (fastest_response, num_retries, ...) and fields
// it does not know never reach the provider.
package nativeparams

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// maxOpenAIMetadata is how many metadata entries add_openai_metadata keeps: OpenAI takes 16.
const maxOpenAIMetadata = 16

// routingMetadata are the metadata keys LiteLLM's pre-routing stamps for the routing attempt, or
// clears from the request's metadata when it stamps none (_record_routing_decision and
// _stamp_or_clear_metadata_key in router_rust/steps/prerouting.py): a client's never reaches the
// provider.
var routingMetadata = []string{
	"_autorouter_baseline_route", "routing_decision", "_session_deployment_affinity_ttl",
	"_session_deployment_affinity_conversation", "_consumed_request_tags",
}

// Responses is the body litellm.responses() sends a Responses provider for the client's body (the
// proxy's own fields already out): model, input and the fields of ResponsesAPIOptionalRequestParams
// that are not null (get_requested_response_api_optional_param), with the metadata OpenAI takes
// (add_openai_metadata), and then extra_body's fields, which the OpenAI SDK merges in last.
// metadataOrder is the order the client sent the metadata's keys in (MetadataOrder).
func Responses(body map[string]any, metadataOrder []string) map[string]any {
	out := map[string]any{}
	for k, v := range body {
		if (k == "model" || k == "input" || responsesParams[k]) && v != nil {
			out[k] = v
		}
	}
	if v, ok := out["metadata"]; ok {
		if metadata, ok := jsonvalue.Object(v); ok {
			out["metadata"] = openAIMetadata(metadata, metadataOrder)
		} else {
			delete(out, "metadata")
		}
	}
	if extra, ok := jsonvalue.Object(body["extra_body"]); ok {
		maps.Copy(out, extra)
	}
	return out
}

// openAIMetadata is add_openai_metadata of the metadata left after the pre-routing: its string
// values but hidden_params, the first 16 of them in the client's order.
func openAIMetadata(metadata map[string]any, order []string) map[string]any {
	out := map[string]any{}
	for _, k := range keysInOrder(metadata, order) {
		if len(out) == maxOpenAIMetadata {
			break
		}
		if k == "hidden_params" || slices.Contains(routingMetadata, k) {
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
