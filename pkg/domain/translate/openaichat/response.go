package openaichat

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// responseFormatToolName is RESPONSE_FORMAT_TOOL_NAME: the tool LiteLLM sends in place of a
// response_format a model cannot take, whose single call is the answer's content.
const responseFormatToolName = "json_tool_call"

// parallelToolName is the pseudo tool OpenAI models sometimes call to make several calls at once.
const parallelToolName = "multi_tool_use.parallel"

// messageFields are the fields of LiteLLM's Message; any other field of an answer's message goes
// to its provider_specific_fields.
var messageFields = []string{"content", "role", "tool_calls", "function_call", "audio", "reasoning_content",
	"thinking_blocks", "provider_specific_fields", "annotations", "images", "refusal", "reasoning_items"}

// choiceFields are the fields of LiteLLM's Choices; the others of an answer's choice go to its
// provider_specific_fields.
var choiceFields = []string{"finish_reason", "index", "message", "logprobs", "enhancements", "provider_specific_fields"}

// modelResponseFields are the fields of LiteLLM's ModelResponse that are not copied as they are.
var modelResponseFields = []string{"id", "choices", "created", "model", "object", "system_fingerprint", "usage"}

// reasoningTag is the reasoning a model writes at the start of its content
// (parse_content_for_reasoning, litellm/litellm_core_utils/prompt_templates/reasoning_utils.py).
var reasoningTag = regexp.MustCompile(`(?s)^<(?:think|thinking|budget:thinking)>(.*?)</(?:think|thinking|budget:thinking)>(.*)`)

// Response is the ModelResponse LiteLLM makes of an OpenAI Chat Completions answer
// (convert_to_model_response_object, litellm/litellm_core_utils/llm_response_utils/
// convert_dict_to_response.py), dumped without its null fields: each choice with its
// provider_specific_fields (empty when OpenAI sent nothing more), a multi_tool_use.parallel call
// split into the calls it makes, and the json_tool_call of a call sent in JSON mode as the
// message's content.
func Response(resp map[string]any, jsonMode bool) (map[string]any, error) {
	choices, ok := jsonvalue.Array(resp["choices"])
	if !ok {
		return nil, translate.Internal("OpenAI answered without choices: " + pytext.DumpsCompact(resp["choices"]))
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
				usage[k] = withoutNullsDeep(v)
			}
		}
	}
	out["usage"] = usage
	return out, nil
}

func convertChoice(index int, choice map[string]any, jsonMode bool) map[string]any {
	raw, _ := jsonvalue.Object(choice["message"])
	toolCalls, hasToolCalls := jsonvalue.Array(raw["tool_calls"])
	if hasToolCalls {
		toolCalls = withParallelCallsSplit(withoutNullsDeep(toolCalls).([]any))
	}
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
			maps.Copy(specific, jsonvalue.CloneObject(p))
		}
		for k, v := range raw {
			if !slices.Contains(messageFields, k) {
				specific[k] = jsonvalue.Clone(v)
			}
		}
		annotations, others := partitionAnnotations(raw["annotations"])
		if len(others) > 0 {
			specific["annotations"] = others
		}
		reasoning, content := reasoningContent(raw)
		if reasoning != nil {
			message["reasoning_content"] = reasoning
		}
		if content != nil {
			message["content"] = content
		}
		// function_call and audio are pydantic models (their null fields dropped); reasoning_items
		// and annotations are typed dicts, kept whole.
		for _, k := range []string{"function_call", "audio"} {
			if v, ok := raw[k]; ok && v != nil {
				message[k] = withoutNullsDeep(v)
			}
		}
		if v, ok := raw["reasoning_items"]; ok && v != nil {
			message["reasoning_items"] = jsonvalue.Clone(v)
		}
		if annotations != nil {
			message["annotations"] = jsonvalue.Clone(annotations)
		}
		if images := normalizedImages(raw["images"]); images != nil {
			message["images"] = images
		}
		if hasToolCalls {
			message["tool_calls"] = toolCalls
		}
		if tb, ok := raw["thinking_blocks"]; ok && tb != nil {
			message["thinking_blocks"] = jsonvalue.Clone(tb)
			specific["thinking_blocks"] = jsonvalue.Clone(tb)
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
		out["logprobs"] = withoutNullsDeep(lp)
	}
	if e, ok := choice["enhancements"]; ok && e != nil {
		out["enhancements"] = jsonvalue.Clone(e)
	}
	// a dict field: its null values stay
	specific := map[string]any{}
	for k, v := range choice {
		if !slices.Contains(choiceFields, k) {
			specific[k] = jsonvalue.Clone(v)
		}
	}
	out["provider_specific_fields"] = specific
	return out
}

// reasoningContent is extract_reasoning_content (litellm/litellm_core_utils/prompt_templates/
// reasoning_utils.py): the message's reasoning_content (or reasoning), else the reasoning a
// string content starts with in think tags, and the content without it.
func reasoningContent(message map[string]any) (reasoning, content any) {
	content = message["content"]
	if r, ok := message["reasoning_content"]; ok {
		return r, content
	}
	if r, ok := message["reasoning"]; ok {
		return r, content
	}
	if text, ok := content.(string); ok && text != "" {
		if m := reasoningTag.FindStringSubmatch(text); m != nil {
			return m[1], m[2]
		}
	}
	return nil, jsonvalue.Clone(content)
}

// partitionAnnotations is partition_annotations: the url_citation annotations (and any without a
// type) stay on the message; the others are provider specific. With none of those the
// annotations stay as they came.
func partitionAnnotations(v any) (kept any, others []any) {
	list, ok := jsonvalue.Array(v)
	if !ok {
		return v, nil
	}
	var rest []any
	for _, a := range list {
		if isProviderSpecificAnnotation(a) {
			others = append(others, jsonvalue.Clone(a))
		} else {
			rest = append(rest, a)
		}
	}
	if len(others) == 0 {
		return v, nil
	}
	if len(rest) == 0 {
		return nil, others
	}
	return rest, others
}

func isProviderSpecificAnnotation(a any) bool {
	m, ok := jsonvalue.Object(a)
	if !ok {
		return false
	}
	t, has := m["type"]
	return has && t != "url_citation"
}

// normalizedImages is _normalize_images_for_message: each image with its index in the list
// unless it has one.
func normalizedImages(v any) any {
	list, ok := jsonvalue.Array(v)
	if !ok || len(list) == 0 {
		if v == nil {
			return nil
		}
		return jsonvalue.Clone(v)
	}
	out := make([]any, len(list))
	for i, img := range list {
		m, ok := jsonvalue.Object(img)
		if !ok {
			out[i] = jsonvalue.Clone(img)
			continue
		}
		m = jsonvalue.CloneObject(m)
		if _, has := m["index"]; !has {
			m["index"] = i
		}
		out[i] = m
	}
	return out
}

// withParallelCallsSplit is handle_invalid_parallel_tool_calls: each call of
// multi_tool_use.parallel replaced with the calls it makes, "<id>_<n>" each, their arguments the
// json.dumps of the parameters given. When any function call's arguments are not JSON the calls
// stay as they came; the splicing keeps LiteLLM's arithmetic.
func withParallelCallsSplit(calls []any) []any {
	type replacement struct {
		at    int
		calls []any
	}
	var replacements []replacement
	for i, c := range calls {
		call, _ := jsonvalue.Object(c)
		if call["type"] == "custom" {
			continue
		}
		fn, _ := jsonvalue.Object(call["function"])
		args, _ := fn["arguments"].(string)
		decoded, err := decodeOrdered(args)
		if err != nil {
			return calls
		}
		if fn["name"] != parallelToolName {
			continue
		}
		obj, _ := decoded.(orderedObject)
		usesValue, _ := obj.get("tool_uses")
		uses, _ := usesValue.([]any)
		var split []any
		for n, u := range uses {
			use, _ := u.(orderedObject)
			params, _ := use.get("parameters")
			recipient, _ := use.get("recipient_name")
			name, _ := recipient.(string)
			split = append(split, map[string]any{
				"id":   pytext.Str(call["id"]) + "_" + strconv.Itoa(n),
				"type": "function",
				"function": map[string]any{
					"name":      strings.TrimPrefix(name, "functions."),
					"arguments": dumpsOrdered(params),
				},
			})
		}
		if len(split) > 0 {
			replacements = append(replacements, replacement{at: i, calls: split})
		}
	}
	if len(replacements) == 0 {
		return calls
	}
	out := slices.Clone(calls)
	shift := 0
	for _, r := range replacements {
		at := min(r.at+shift, len(out))
		rest := []any{}
		if at+1 <= len(out) {
			rest = out[at+1:]
		}
		out = slices.Concat(out[:at], r.calls, rest)
		shift += len(r.calls)
	}
	return out
}

// withoutNullsDeep is v as pydantic's model_dump(exclude_none=True) writes it: without the null
// fields of it and of the objects in it.
func withoutNullsDeep(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			if e != nil {
				out[k] = withoutNullsDeep(e)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = withoutNullsDeep(e)
		}
		return out
	}
	return v
}

func cmpOr(v any, fallback string) any {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return fallback
}
