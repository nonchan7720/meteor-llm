package messagesbridge

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/threads"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// includeEncryptedReasoning asks the Responses API for each reasoning item's encrypted content, so a later turn
// can replay it intact.
const includeEncryptedReasoning = "reasoning.encrypted_content"

// maxPromptCacheKeyLength is the longest prompt_cache_key and user OpenAI accepts.
const maxPromptCacheKeyLength = 64

// fieldsWithoutEquivalent are Messages API fields the Responses API has nothing for.
var fieldsWithoutEquivalent = []string{"top_k", "inference_geo", "container"}

// ToResponsesRequest translates an Anthropic Messages request body into an OpenAI Responses API
// request body for the upstream model `model`. `stream` is left out: the caller
// sets it for the upstream call.
func ToResponsesRequest(body map[string]any, model string, opts translate.RequestOptions) (map[string]any, error) {
	if body == nil {
		return nil, translate.BadRequest("missing required parameter: messages")
	}
	// Work on a copy, so neither the translation nor the caller's later changes to the output reach the input.
	body = jsonvalue.Clone(body).(map[string]any)
	rawMessages, present := body["messages"]
	if !present {
		return nil, translate.BadRequest("missing required parameter: messages")
	}
	messages, ok := rawMessages.([]any)
	if !ok {
		return nil, translate.BadRequest("messages must be an array, got " + jsonvalue.JSONType(rawMessages))
	}
	if err := malformedMessage(messages); err != nil {
		return nil, err
	}
	if err := threads.Refuse(cmp.Or(opts.Provider, "openai"), body["thread"], opts.DropParams); err != nil {
		return nil, err
	}
	if body["previous_response_id"] != nil {
		return nil, translate.UnsupportedParams(previousResponseIDUnsupported)
	}
	if err := malformedText(messages); err != nil {
		return nil, err
	}
	tools, err := requestTools(body["tools"])
	if err != nil {
		return nil, err
	}
	var toolChoice map[string]any
	if jsonvalue.Truthy(body["tool_choice"]) {
		if toolChoice, ok = body["tool_choice"].(map[string]any); !ok {
			return nil, translate.BadRequest("tool_choice must be an object, got " + jsonvalue.JSONType(body["tool_choice"]))
		}
	}

	out := map[string]any{"model": model}
	input := messagesToInput(messages)
	system := systemWithoutBillingHeader(body["system"])
	developerParts := midturnSystemParts(system)
	if len(developerParts) > 0 {
		input = append([]any{map[string]any{"type": "message", "role": "developer", "content": developerParts}}, input...)
	}
	out["input"] = input
	out["include"] = []any{includeEncryptedReasoning}
	if jsonvalue.Truthy(system) && len(developerParts) == 0 {
		switch x := system.(type) {
		case string:
			out["instructions"] = x
		case []any:
			out["instructions"] = systemInstructions(x)
		}
	}
	if maxTokens := body["max_tokens"]; jsonvalue.Truthy(maxTokens) {
		out["max_output_tokens"] = maxTokens
	}
	for _, key := range []string{"temperature", "top_p"} {
		if v := body[key]; v != nil {
			out[key] = v
		}
	}
	if toolChoice != nil {
		out["tool_choice"] = responsesToolChoice(toolChoice)
	}

	translations := []translation{
		translateTools(body, tools),
		parallelToolCalls(jsonvalue.Map(body["tool_choice"])),
		serviceTier(body["speed"]),
		{fields: textFormatFields(body)},
	}
	if jsonvalue.Truthy(body["stop_sequences"]) {
		// LiteLLM sends these to Chat Completions instead; the proxy has no such route. Dropping them
		// would change the answer, so they are refused whatever the call asks.
		return nil, unsupportedParamsError(model, []string{"stop_sequences"})
	}
	for _, field := range fieldsWithoutEquivalent {
		if body[field] != nil {
			translations = append(translations, translation{unsupported: []string{field}})
		}
	}
	var unsupported []string
	for _, translation := range translations {
		unsupported = append(unsupported, translation.unsupported...)
	}
	if len(unsupported) > 0 && !opts.DropParams {
		return nil, unsupportedParamsError(model, unsupported)
	}
	for _, translation := range translations {
		maps.Copy(out, translation.fields)
	}

	reasoning, err := reasoning(body, opts.DropParams)
	if err != nil {
		return nil, err
	}
	if reasoning != nil {
		out["reasoning"] = reasoning
	}
	contextManagement, err := contextManagement(body["context_management"])
	if err != nil {
		return nil, err
	}
	if contextManagement != nil {
		out["context_management"] = contextManagement
	}
	if metadata, ok := body["metadata"].(map[string]any); ok {
		if userID, present := metadata["user_id"]; present {
			out["user"] = jsonvalue.FirstRunes(pytext.Str(userID), maxPromptCacheKeyLength)
			if key := promptCacheKey(userID); key != "" {
				out["prompt_cache_key"] = key
			}
		}
	}
	if tier := body["service_tier"]; tier != nil {
		if _, set := out["service_tier"]; tier != "auto" || !set {
			out["service_tier"] = tier
		}
	}
	return out, nil
}

// requestTools is the request's tools, each an object.
func requestTools(raw any) ([]map[string]any, error) {
	if !jsonvalue.Truthy(raw) {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, translate.BadRequest("tools must be an array, got " + jsonvalue.JSONType(raw))
	}
	tools := make([]map[string]any, 0, len(list))
	for i, item := range list {
		tool, ok := item.(map[string]any)
		if !ok {
			return nil, translate.BadRequest(fmt.Sprintf("tools[%d] must be an object, got %s", i, jsonvalue.JSONType(item)))
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

func textFormatFields(body map[string]any) map[string]any {
	text := textFormat(requestedOutputFormat(body))
	if text == nil {
		return nil
	}
	return map[string]any{"text": text}
}

// unsupportedParamsError is LiteLLM's _unsupported_params_error: one 400 naming everything the Responses API
// has no equivalent for.
func unsupportedParamsError(model string, unsupported []string) error {
	return translate.UnsupportedParams(model + " is served through the OpenAI Responses API, which has no equivalent for " +
		strings.Join(unsupported, "; ") + ". " + translate.DropParamsHint)
}

// contextManagement is LiteLLM's translate_context_management_to_responses_api: the compaction edit the
// Responses API runs natively. Other edits are not applied.
func contextManagement(raw any) ([]any, error) {
	cm, ok := raw.(map[string]any)
	if !ok {
		return nil, nil
	}
	edits, ok := jsonvalue.Get(cm, "edits", []any{}).([]any)
	if !ok {
		return nil, nil
	}
	var result []any
	for _, edit := range jsonvalue.Maps(edits) {
		if edit["type"] != "compact_20260112" {
			continue
		}
		entry := map[string]any{"type": "compaction"}
		if trigger, ok := edit["trigger"].(map[string]any); ok && trigger["value"] != nil {
			threshold, ok := pyInt(trigger["value"])
			if !ok {
				return nil, translate.BadRequest("context_management: the compact_20260112 trigger value " +
					describe(trigger["value"]) + " is not an integer")
			}
			entry["compact_threshold"] = threshold
		}
		result = append(result, entry)
	}
	if len(result) == 0 {
		return nil, nil
	}
	return result, nil
}

// pyInt is Python's int(v) for a JSON value, false where Python raises.
func pyInt(v any) (int64, bool) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		i, err := strconv.ParseInt(strings.ReplaceAll(strings.TrimSpace(x), "_", ""), 10, 64)
		return i, err == nil
	}
	return jsonvalue.Trunc(v)
}

// promptCacheKey is LiteLLM's prompt_cache_key_from_user_id: the session id Claude Code packs into
// metadata.user_id as JSON, or "" for any other user id.
func promptCacheKey(userID any) string {
	s, ok := userID.(string)
	if !ok {
		return ""
	}
	var packed map[string]any
	if err := json.Unmarshal([]byte(s), &packed); err != nil {
		return ""
	}
	sessionID, ok := packed["session_id"].(string)
	if !ok {
		return ""
	}
	return jsonvalue.FirstRunes(sessionID, maxPromptCacheKeyLength)
}
