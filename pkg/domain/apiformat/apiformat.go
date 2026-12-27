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
	// part is the part of a Messages request the text is of
	part requestPart
	// from is whose words a text of a request is, and message the message it is of (noMessage for none)
	from    sender
	message int
}

// requestPart is a part of a Messages request, in the order a during_call guardrail reads them.
type requestPart int

const (
	partMessage requestPart = iota
	partSystem
	partToolResult
)

// ofPart is slots as texts of part.
func ofPart(part requestPart, slots []Slot) []Slot {
	for i := range slots {
		slots[i].part = part
	}
	return slots
}

// RequestSlots returns the texts of a request body in a fixed order, and the images it carries. Call
// types without a request body to check return nothing.
func RequestSlots(callType hook.CallType, body map[string]any) ([]Slot, []string) {
	var slots []Slot
	var images []string
	switch callType {
	case hook.CallTypeResponses:
		slots, images = responsesRequestSlots(body)
	case hook.CallTypeAnthropicMessages:
		slots, images = anthropicRequestSlots(body)
	case hook.CallTypeCompletion:
		slots, images = chatRequestSlots(body)
	default:
		return nil, nil
	}
	// whichever API the client calls, the provider may be OpenAI's
	texts, pictures := promptSlots(body)
	for i := range texts {
		texts[i].message = noMessage
	}
	return append(slots, texts...), append(images, pictures...)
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

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}
