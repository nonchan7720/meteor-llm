package azurechat

import (
	"maps"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// messageFields are the fields of LiteLLM's Message; any other field of an answer's message goes
// to its provider_specific_fields.
var messageFields = []string{"content", "role", "tool_calls", "function_call", "audio", "reasoning_content",
	"thinking_blocks", "provider_specific_fields", "annotations", "images", "refusal", "reasoning_items"}

// choiceFields are the fields of LiteLLM's Choices; Azure's others (content_filter_results) go to
// its provider_specific_fields.
var choiceFields = []string{"finish_reason", "index", "message", "logprobs", "enhancements", "provider_specific_fields"}

// modelResponseFields are the fields of LiteLLM's ModelResponse that are not copied as they are.
var modelResponseFields = []string{"id", "choices", "created", "model", "object", "system_fingerprint", "usage"}

// Response is the ModelResponse LiteLLM makes of an Azure Chat Completions answer
// (convert_to_model_response_object), dumped without its null fields: Azure's content filter
// results of a choice under its provider_specific_fields, and the json_tool_call of a call sent in
// JSON mode as the message's content.
func Response(resp map[string]any, jsonMode bool) (map[string]any, error) {
	choices, ok := jsonvalue.Array(resp["choices"])
	if !ok {
		return nil, translate.Internal("Azure answered without choices: " + pytext.DumpsCompact(resp["choices"]))
	}
	out := map[string]any{"object": "chat.completion"}
	for k, v := range resp {
		if !slices.Contains(modelResponseFields, k) && v != nil {
			out[k] = jsonvalue.Clone(v)
		}
	}
	for _, k := range []string{"id", "created", "model", "object", "system_fingerprint"} {
		if v, ok := resp[k]; ok && v != nil {
			out[k] = v
		}
	}
	list := make([]any, 0, len(choices))
	for i, raw := range choices {
		choice, _ := jsonvalue.Object(raw)
		list = append(list, convertChoice(i, choice, jsonMode))
	}
	out["choices"] = list
	usage := map[string]any{"completion_tokens": 0, "prompt_tokens": 0, "total_tokens": 0}
	if u, ok := jsonvalue.Object(resp["usage"]); ok {
		for k, v := range u {
			if v != nil {
				usage[k] = jsonvalue.Clone(v)
			}
		}
	}
	out["usage"] = usage
	return out, nil
}

func convertChoice(index int, choice map[string]any, jsonMode bool) map[string]any {
	raw, _ := jsonvalue.Object(choice["message"])
	toolCalls, hasToolCalls := jsonvalue.Array(raw["tool_calls"])
	var message map[string]any
	var finish any
	if jsonMode && hasToolCalls && len(toolCalls) == 1 {
		call, _ := jsonvalue.Object(toolCalls[0])
		fn, _ := jsonvalue.Object(call["function"])
		if args, ok := fn["arguments"]; ok && args != nil && fn["name"] == responseFormatToolName {
			message = map[string]any{"content": args, "role": "assistant"}
			finish = "stop"
		}
	}
	if message == nil {
		message = map[string]any{"role": cmpOr(raw["role"], "assistant")}
		specific := map[string]any{}
		if p, ok := jsonvalue.Object(raw["provider_specific_fields"]); ok {
			maps.Copy(specific, p)
		}
		for k, v := range raw {
			if !slices.Contains(messageFields, k) {
				specific[k] = v
			}
		}
		for _, k := range []string{"content", "function_call", "audio", "reasoning_content", "thinking_blocks", "annotations", "images", "reasoning_items"} {
			if v, ok := raw[k]; ok && v != nil {
				message[k] = jsonvalue.Clone(v)
			}
		}
		if hasToolCalls {
			message["tool_calls"] = jsonvalue.Clone(toolCalls)
		}
		if tb, ok := raw["thinking_blocks"]; ok && tb != nil {
			specific["thinking_blocks"] = tb
		}
		if len(specific) > 0 {
			message["provider_specific_fields"] = specific
		}
		finish = choice["finish_reason"]
	}
	if r, ok := raw["refusal"]; ok && r != nil {
		message["refusal"] = r
	}
	if finish == nil {
		finish = cmpOr(choice["finish_details"], "stop")
	}
	if finish == "stop" && jsonvalue.Truthy(message["tool_calls"]) {
		finish = "tool_calls"
	}
	out := map[string]any{"finish_reason": finish, "index": index, "message": message}
	if lp, ok := choice["logprobs"]; ok && lp != nil {
		out["logprobs"] = jsonvalue.Clone(lp)
	}
	if e, ok := choice["enhancements"]; ok && e != nil {
		out["enhancements"] = e
	}
	specific := map[string]any{}
	for k, v := range choice {
		if !slices.Contains(choiceFields, k) && v != nil {
			specific[k] = jsonvalue.Clone(v)
		}
	}
	if len(specific) > 0 {
		out["provider_specific_fields"] = specific
	}
	return out
}

func cmpOr(v any, fallback string) any {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return fallback
}
