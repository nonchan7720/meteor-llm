// Package apiformat knows where the texts are in the requests and responses of the APIs the proxy
// serves (the OpenAI Responses and Chat Completions APIs and the Anthropic Messages API), so a
// guardrail can read them and write masked texts back. It is the Go port of LiteLLM's
// guardrail_translation handlers (OpenAIResponsesHandler, OpenAIChatCompletionsHandler,
// AnthropicMessagesHandler).
package apiformat

import "github.com/nonchan7720/meteor-llm/pkg/domain/hook"

// Slot is one text of a request or response, and where to write it back.
type Slot struct {
	Text string
	Set  func(string)
	// at is where the text is in a Responses answer
	at place
}

// RequestSlots returns the texts of a request body in a fixed order, and the images it carries. Call
// types without a request body to check return nothing.
func RequestSlots(callType hook.CallType, body map[string]any) ([]Slot, []string) {
	switch callType {
	case hook.CallTypeResponses:
		return responsesRequestSlots(body)
	case hook.CallTypeAnthropicMessages:
		return anthropicRequestSlots(body)
	case hook.CallTypeCompletion:
		return chatRequestSlots(body)
	default:
		return nil, nil
	}
}

// RequestAttachments names the content of a request that is neither text nor an image given inline
// or by URL (files, audio, documents that are not text, images given by file id), in order: no
// guardrail reads it, so a guardrail that must see everything can refuse it.
func RequestAttachments(callType hook.CallType, body map[string]any) []string {
	switch callType {
	case hook.CallTypeResponses:
		return responsesAttachments(body)
	case hook.CallTypeAnthropicMessages:
		return anthropicAttachments(body)
	case hook.CallTypeCompletion:
		return chatAttachments(body)
	default:
		return nil
	}
}

// ResponseSlots returns the texts of a response in a fixed order.
func ResponseSlots(callType hook.CallType, resp map[string]any) []Slot {
	switch callType {
	case hook.CallTypeResponses:
		return responsesResponseSlots(resp, nil)
	case hook.CallTypeAnthropicMessages:
		return anthropicResponseSlots(resp)
	case hook.CallTypeCompletion:
		return chatResponseSlots(resp)
	default:
		return nil
	}
}

// Texts returns the texts of the slots.
func Texts(slots []Slot) []string {
	out := make([]string, len(slots))
	for i, s := range slots {
		out[i] = s.Text
	}
	return out
}

// fieldSlot is the slot of m[key] when it is a string.
func fieldSlot(m map[string]any, key string) (Slot, bool) {
	s, ok := m[key].(string)
	if !ok {
		return Slot{}, false
	}
	return Slot{Text: s, Set: func(v string) { m[key] = v }}, true
}

func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

// asList is v as a list. An object in the place of one is a list of that object: the translations read it so,
// and a provider may, so no guardrail must miss it.
func asList(v any) []any {
	if m, ok := asMap(v); ok {
		return []any{m}
	}
	l, _ := v.([]any)
	return l
}
