// Package azureresponses adjusts a Responses API request for Azure OpenAI, as LiteLLM's
// AzureOpenAIResponsesAPIConfig does before it sends one (litellm/llms/azure/responses/
// transformation.py, in the release pkg/domain/cost/testdata/gen/litellm.env pins): the rest of the
// request passes as the client wrote it, as it does to OpenAI.
//
//   - context_management (compaction) is not served by Azure (AZURE_UNSUPPORTED_PARAMS): it is
//     refused, but sent all the same when the call drops unsupported parameters, for Azure to answer:
//     LiteLLM's check of a parameter (_check_valid_arg) then lets it pass, and nothing takes it out.
//   - Azure refuses the status of an input message or reasoning item, and, under drop_params, the
//     content of a reasoning item: they are left out (_AZURE_REJECTED_INPUT_FIELDS).
//   - A tool written in Chat Completions' shape ({"type": "function", "function": {...}}) is
//     flattened into the Responses API's (transform_responses_api_request).
package azureresponses

import (
	"maps"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
)

// unsupported are the Responses API's parameters Azure does not serve.
var unsupported = []string{"context_management"}

// rejected are the fields Azure refuses in an input item, by its type; underDrop, those it refuses
// when the call drops unsupported parameters.
var (
	rejected  = map[string][]string{"message": {"status"}, "reasoning": {"status"}}
	underDrop = map[string][]string{"message": {"status"}, "reasoning": {"status", "content"}}
)

// Request is body as Azure takes it; model is the deployment's, for the refusal's message. body is
// not changed.
func Request(body map[string]any, model string, dropParams bool) (map[string]any, error) {
	out := maps.Clone(body)
	for _, p := range unsupported {
		if out[p] != nil && !dropParams {
			return nil, translate.UnsupportedParams("azure does not support parameters: ['" + p + "'], for model=" + model + ". " + translate.DropParamsHint)
		}
	}
	if items, ok := out["input"].([]any); ok {
		fields := rejected
		if dropParams {
			fields = underDrop
		}
		clean := make([]any, len(items))
		for i, item := range items {
			clean[i] = withoutFields(item, fields)
		}
		out["input"] = clean
	}
	if tools, ok := out["tools"].([]any); ok {
		flat := make([]any, len(tools))
		for i, tool := range tools {
			flat[i] = flattened(tool)
		}
		out["tools"] = flat
	}
	return out, nil
}

func withoutFields(item any, fields map[string][]string) any {
	m, ok := item.(map[string]any)
	if !ok {
		return item
	}
	typ, _ := m["type"].(string)
	drop := fields[typ]
	if len(drop) == 0 {
		return item
	}
	out := maps.Clone(m)
	for _, f := range drop {
		delete(out, f)
	}
	return out
}

// flattened is a tool with the fields of its "function" object raised beside its type.
func flattened(tool any) any {
	m, ok := tool.(map[string]any)
	if !ok {
		return tool
	}
	fn, ok := m["function"]
	if !ok {
		return tool
	}
	out := maps.Clone(m)
	delete(out, "function")
	if f, ok := fn.(map[string]any); ok {
		maps.Copy(out, f)
	}
	return out
}
