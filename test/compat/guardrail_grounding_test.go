//go:build compat

package compat_test

import "testing"

// TestGuardrailGrounding compares what a guardrail has an answer graded against, on proxies of their own: tagged
// parts of the request, or with contextual_grounding_from_messages its system prompt and last question.
func TestGuardrailGrounding(t *testing.T) {
	t.Parallel()
	option := "contextual_grounding_from_messages: true"
	guards := []guardrail{
		{Name: "post-plain", Mode: "post_call"},
		{Name: "post-ground", Mode: "post_call", Params: []string{option, "mask_response_content: true"}},
		{Name: "post-ground-tools", Mode: "post_call", Params: []string{option, "scan_tool_calls_as_text: true"}},
	}
	said := func(role string, content any) obj { return obj{"role": role, "content": content} }
	tagged := func(tag, text string) obj { return obj{"type": tag, "text": text} }
	system, question := said("system", "source"), said("user", "question")
	call := obj{"id": "c1", "type": "function", "function": obj{"name": "f", "arguments": `{"a":"b"}`}}
	conversations := map[string][]obj{
		"plain":     {system, said("user", "first"), said("assistant", "answer"), question},
		"parts":     {said("system", []any{textBlock("s1"), textBlock("s2")}), said("developer", "dev"), said("user", []any{textBlock("q1"), textBlock("q2")})},
		"tagged":    {said("system", []any{tagged("grounding_source", "source"), textBlock("rules")}), said("user", []any{tagged("query", "question"), tagged("grounding_source", "claim")})},
		"no-source": {question},
		"empty":     {system, question, said("user", "")},
		"tool":      {system, question, obj{"role": "assistant", "content": nil, "tool_calls": []any{call}}, obj{"role": "tool", "tool_call_id": "c1", "content": "result"}},
	}
	answers := map[string]string{"clean": "fine", "masked": "a MASKME", "blocked": "a BLOCKME"}
	var cases []compatCase
	add := func(name string, req clientRequest, r reply) {
		cases = append(cases, compatCase{name: name, req: req, logs: 1, replies: []reply{r}})
	}
	for name, messages := range conversations {
		for _, guard := range []string{"post-plain", "post-ground"} {
			add("chat/"+name+"-"+guard, guardedChat(guard, messages...), chatAnswer(obj{"content": "fine"}))
		}
	}
	for name, text := range answers {
		add("chat/answer-"+name, guardedChat("post-ground", system, question), chatAnswer(obj{"content": text}))
		add("chat/stream-"+name, streamed(guardedChat("post-ground", system, question)), chatEvents(obj{"content": text}))
		messages := guardedCall("/v1/messages", "post-ground", obj{"model": "claude-native", "max_tokens": 50, "messages": []any{said("system", "source"), question}})
		add("messages/answer-"+name, messages, jsonReply(js(messagesAnswer(textBlock(text)))))
		add("messages/stream-"+name, streamed(messages), messagesEvents(textBlock(text)))
	}
	add("chat/calls", guardedChat("post-ground-tools", system, question), chatAnswer(obj{"content": "fine", "tool_calls": []any{call}}))
	add("messages/system", guardedCall("/v1/messages", "post-ground", obj{"model": "claude-native", "max_tokens": 50, "system": "source", "messages": []any{question}}),
		jsonReply(js(messagesAnswer(textBlock("fine")))))
	add("responses/plain", guardedResponses("post-ground", []any{system, question}), jsonReply(js(responsesAnswer(messageItem("fine")))))
	for name, messages := range map[string][]obj{"plain": {system, question}, "tagged": conversations["tagged"], "none": nil} {
		body := obj{"guardrail_name": "post-ground", "text": "fine"}
		if messages != nil {
			body["messages"] = messages
		}
		cases = append(cases, compatCase{name: "apply/" + name, logs: 1, req: clientRequest{Path: "/guardrails/apply_guardrail", Body: js(body)}})
	}
	startPair(t, "grounding", guards).runCases(t, cases)
}
