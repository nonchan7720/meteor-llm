package messagesbridge

import (
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// mbIncludeEncryptedReasoning asks the Responses API for each reasoning item's encrypted content, so a later turn
// can replay it intact.
const mbIncludeEncryptedReasoning = "reasoning.encrypted_content"

// mbMaxPromptCacheKeyLength is the longest prompt_cache_key and user OpenAI accepts.
const mbMaxPromptCacheKeyLength = 64

// mbFieldsWithoutEquivalent are Messages API fields the Responses API has nothing for.
var mbFieldsWithoutEquivalent = []string{"top_k", "inference_geo", "container"}

// ToResponsesRequest translates an Anthropic Messages request body into an OpenAI Responses API
// request body for the upstream model `model`. `stream` is left out: the caller
// sets it for the upstream call.
func ToResponsesRequest(body map[string]any, model string, opts translate.RequestOptions) (map[string]any, error) {
	if body == nil {
		return nil, mbBadRequest("messages: Field required")
	}
	// Work on a copy, so neither the translation nor the caller's later changes to the output reach the input.
	body = pyvalue.Clone(body).(map[string]any)
	rawMessages, present := body["messages"]
	if !present {
		return nil, mbBadRequest("messages: Field required")
	}
	messages, ok := rawMessages.([]any)
	if !ok {
		return nil, mbBadRequest("messages: Input should be a valid list")
	}
	if err := mbMalformedMessage(messages); err != nil {
		return nil, err
	}
	if body["previous_response_id"] != nil {
		return nil, mbUnsupportedParams(mbPreviousResponseIDUnsupported)
	}
	if err := mbMalformedText(messages); err != nil {
		return nil, err
	}
	tools, err := mbRequestTools(body["tools"])
	if err != nil {
		return nil, err
	}
	var toolChoice map[string]any
	if pyvalue.Truthy(body["tool_choice"]) {
		if toolChoice, ok = body["tool_choice"].(map[string]any); !ok {
			return nil, mbBadRequest("tool_choice: Input should be a valid dictionary")
		}
	}

	out := map[string]any{"model": model}
	input := mbMessagesToInput(messages)
	system := mbSystemWithoutBillingHeader(body["system"])
	developerParts := mbMidturnSystemParts(system)
	if len(developerParts) > 0 {
		input = append([]any{map[string]any{"type": "message", "role": "developer", "content": developerParts}}, input...)
	}
	out["input"] = input
	out["include"] = []any{mbIncludeEncryptedReasoning}
	if pyvalue.Truthy(system) && len(developerParts) == 0 {
		switch x := system.(type) {
		case string:
			out["instructions"] = x
		case []any:
			out["instructions"] = mbSystemInstructions(x)
		}
	}
	if maxTokens := body["max_tokens"]; pyvalue.Truthy(maxTokens) {
		out["max_output_tokens"] = maxTokens
	}
	for _, key := range []string{"temperature", "top_p"} {
		if v := body[key]; v != nil {
			out[key] = v
		}
	}
	if toolChoice != nil {
		out["tool_choice"] = mbToolChoice(toolChoice)
	}

	translations := []mbTranslation{
		mbTranslateTools(body, tools),
		mbParallelToolCalls(pyvalue.Map(body["tool_choice"])),
		mbServiceTier(body["speed"]),
		{fields: mbTextFormatFields(body)},
	}
	if pyvalue.Truthy(body["stop_sequences"]) {
		// LiteLLM sends these to Chat Completions instead; the proxy has no such route. Dropping them
		// would change the answer, so they are refused whatever the call asks.
		return nil, mbUnsupportedParamsError(model, []string{"stop_sequences"})
	}
	for _, field := range mbFieldsWithoutEquivalent {
		if body[field] != nil {
			translations = append(translations, mbTranslation{unsupported: []string{field}})
		}
	}
	var unsupported []string
	for _, translation := range translations {
		unsupported = append(unsupported, translation.unsupported...)
	}
	if len(unsupported) > 0 && !opts.DropParams {
		return nil, mbUnsupportedParamsError(model, unsupported)
	}
	for _, translation := range translations {
		maps.Copy(out, translation.fields)
	}

	reasoning, err := mbReasoning(body, opts.DropParams)
	if err != nil {
		return nil, err
	}
	if reasoning != nil {
		out["reasoning"] = reasoning
	}
	contextManagement, err := mbContextManagement(body["context_management"])
	if err != nil {
		return nil, err
	}
	if contextManagement != nil {
		out["context_management"] = contextManagement
	}
	if metadata, ok := body["metadata"].(map[string]any); ok {
		if userID, present := metadata["user_id"]; present {
			out["user"] = pyvalue.FirstRunes(pyvalue.PyStr(userID), mbMaxPromptCacheKeyLength)
			if key := mbPromptCacheKey(userID); key != "" {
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

// mbRequestTools is the request's tools, each an object.
func mbRequestTools(raw any) ([]map[string]any, error) {
	if !pyvalue.Truthy(raw) {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, mbBadRequest("tools: Input should be a valid list")
	}
	tools := make([]map[string]any, 0, len(list))
	for i, item := range list {
		tool, ok := item.(map[string]any)
		if !ok {
			return nil, mbBadRequest(fmt.Sprintf("tools.%d: Input should be a valid dictionary", i))
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

func mbTextFormatFields(body map[string]any) map[string]any {
	text := mbTextFormat(mbRequestedOutputFormat(body))
	if text == nil {
		return nil
	}
	return map[string]any{"text": text}
}

// mbUnsupportedParamsError is LiteLLM's _unsupported_params_error: one 400 naming everything the Responses API
// has no equivalent for.
func mbUnsupportedParamsError(model string, unsupported []string) error {
	pronoun := "them"
	if len(unsupported) == 1 {
		pronoun = "it"
	}
	return mbUnsupportedParams(model + " is served through the OpenAI Responses API, which has no equivalent for " +
		strings.Join(unsupported, "; ") + ". To drop " + pronoun + ", set `litellm.drop_params=True`, or " +
		"`drop_params: true` in the model's `litellm_params` or under `litellm_settings` on the proxy")
}

// mbContextManagement is LiteLLM's translate_context_management_to_responses_api: the compaction edit the
// Responses API runs natively. Other edits are not applied.
func mbContextManagement(raw any) ([]any, error) {
	cm, ok := raw.(map[string]any)
	if !ok {
		return nil, nil
	}
	edits, ok := pyvalue.Get(cm, "edits", []any{}).([]any)
	if !ok {
		return nil, nil
	}
	var result []any
	for _, edit := range pyvalue.Maps(edits) {
		if edit["type"] != "compact_20260112" {
			continue
		}
		entry := map[string]any{"type": "compaction"}
		if trigger, ok := edit["trigger"].(map[string]any); ok && trigger["value"] != nil {
			threshold, ok := mbPyInt(trigger["value"])
			if !ok {
				return nil, mbBadRequest("context_management: compact_20260112 trigger value " + pyvalue.PyRepr(trigger["value"]) +
					" is not an integer")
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

// mbPyInt is Python's int(v) for a JSON value, false where Python raises.
func mbPyInt(v any) (int64, bool) {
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
	return pyvalue.Trunc(v)
}

// mbPromptCacheKey is LiteLLM's prompt_cache_key_from_user_id: the session id Claude Code packs into
// metadata.user_id as JSON, or "" for any other user id.
func mbPromptCacheKey(userID any) string {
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
	return pyvalue.FirstRunes(sessionID, mbMaxPromptCacheKeyLength)
}
