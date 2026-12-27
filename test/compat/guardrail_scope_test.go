//go:build compat

package compat_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// TestGuardrailScope compares what the settings that narrow a guardrail leave of a request, on proxies of their own.
//
// Only a pre_call guardrail masks or blocks here: what the log of a masked during_call has is compared elsewhere, and
// whether a blocked one has called the provider is a race.
func TestGuardrailScope(t *testing.T) {
	t.Parallel()
	settings := map[string]string{
		"skip-system": "skip_system_message_in_guardrail: true", "skip-tool": "skip_tool_message_in_guardrail: true",
		"only-tool": "scan_only_tool_results: true", "latest": "experimental_use_latest_role_message_only: true",
	}
	var guards []guardrail
	for name, setting := range settings {
		guards = append(guards, guardrail{Name: "pre-" + name, Mode: "pre_call", Params: []string{setting}},
			guardrail{Name: "during-" + name, Mode: "during_call", Params: []string{setting}})
	}
	call := func(id string) obj {
		return obj{"id": id, "type": "function", "function": obj{"name": "f", "arguments": "{}"}}
	}
	use := func(id string) obj {
		return obj{"role": "assistant", "content": []any{textBlock("as " + id), obj{"type": "tool_use", "id": id, "name": "f", "input": obj{}}}}
	}
	result := func(id string, content any) obj {
		return obj{"type": "tool_result", "tool_use_id": id, "content": content}
	}
	said := func(role string, content any) obj { return obj{"role": role, "content": content} }
	before := func(guard, word string) string {
		if strings.HasPrefix(guard, "pre-") {
			return " " + word
		}
		return ""
	}
	requests := map[string]func(guard string) clientRequest{
		"chat": func(guard string) clientRequest {
			return guardedChat(guard, said("system", "sys"), said("developer", "dev"), said("user", "one"),
				obj{"role": "assistant", "content": "as", "tool_calls": []any{call("c1")}}, obj{"role": "tool", "tool_call_id": "c1", "content": "res"},
				said("user", []any{textBlock("two" + before(guard, "MASKME")), textBlock("two b")}))
		},
		"chat-system": func(guard string) clientRequest {
			return guardedChat(guard, said("system", "sys"+before(guard, "BLOCKME")))
		},
		"messages": func(guard string) clientRequest {
			return guardedCall("/v1/messages", guard, obj{"model": "claude-native", "max_tokens": 50, "system": "sys", "messages": []any{
				said("user", "one"), use("toolu_1"), said("user", []any{result("toolu_1", "res"), textBlock("two" + before(guard, "MASKME"))}),
				use("toolu_2"), said("user", []any{result("toolu_2", []any{textBlock("res b")})}),
			}})
		},
		"responses": func(guard string) clientRequest {
			return guardedCall("/v1/responses", guard, obj{"model": "gpt-native", "instructions": "sys", "input": []any{
				said("system", "isys"), said("user", "one"), obj{"type": "function_call", "call_id": "c1", "name": "f", "arguments": "{}"},
				obj{"type": "function_call_output", "call_id": "c1", "output": "res"}, said("user", []any{obj{"type": "input_text", "text": "two" + before(guard, "MASKME")}}),
			}})
		},
		"responses-text": func(guard string) clientRequest {
			return guardedCall("/v1/responses", guard, obj{"model": "gpt-native", "instructions": "sys", "input": "one"})
		},
	}
	answers := map[string]reply{
		"chat": chatAnswer(obj{"content": "fine"}), "chat-system": chatAnswer(obj{"content": "fine"}),
		"messages": jsonReply(js(messagesAnswer(textBlock("fine")))), "responses": jsonReply(js(responsesAnswer(messageItem("fine")))),
		"responses-text": jsonReply(js(responsesAnswer(messageItem("fine")))),
	}
	var cases []compatCase
	for name, request := range requests {
		for _, g := range guards {
			cases = append(cases, compatCase{name: name + "/" + g.Name, req: request(g.Name), logs: 1, replies: []reply{answers[name]}})
		}
	}
	startPair(t, "scope", guards).runCases(t, cases)
}

// TestGuardrailNewMessages compares what only_scan_new_messages has checked of each request of a session. As
// above, only pre_call masks and blocks.
func TestGuardrailNewMessages(t *testing.T) {
	t.Parallel()
	setting := "only_scan_new_messages: true"
	guards := []guardrail{
		{Name: "pre-new", Mode: "pre_call", Params: []string{setting}},
		{Name: "during-new", Mode: "during_call", Params: []string{setting}},
		{Name: "pre-new-latest", Mode: "pre_call", Params: []string{setting, "experimental_use_latest_role_message_only: true"}},
		{Name: "pre-new-mask", Mode: "pre_call", Params: []string{setting, "mask_request_content: true"}},
	}
	turns := [][]string{{"one"}, {"one", "two", "three"}, {"one", "two", "three"}, {"other"}}
	masked := [][]string{{"one", "two", "x MASKME"}, {"one", "two", "x MASKME"}, {"one", "y BLOCKME"}, {"one", "y BLOCKME"}, {"one", "last"}}
	requests := map[string]func(guard string, texts []string) clientRequest{
		"chat": func(guard string, texts []string) clientRequest { return guardedChat(guard, turnsOf(texts)...) },
		"messages": func(guard string, texts []string) clientRequest {
			return guardedCall("/v1/messages", guard, obj{"model": "claude-native", "max_tokens": 50, "messages": turnsOf(texts)})
		},
		"responses": func(guard string, texts []string) clientRequest { return guardedResponses(guard, turnsOf(texts)) },
	}
	answers := map[string]reply{
		"chat": chatAnswer(obj{"content": "fine"}), "messages": jsonReply(js(messagesAnswer(textBlock("fine")))),
		"responses": jsonReply(js(responsesAnswer(messageItem("fine")))),
	}
	var cases []compatCase
	for name, request := range requests {
		for _, g := range guards {
			all := turns
			if g.Mode == "pre_call" {
				all = append(slices.Clone(turns), masked...)
			}
			for _, session := range []string{"", name + "-" + g.Name} {
				for i, texts := range all {
					req := request(g.Name, texts)
					kind := "no-session"
					if session != "" {
						kind, req.Header = "session", map[string]string{"x-litellm-session-id": session}
					}
					cases = append(cases, compatCase{
						name: fmt.Sprintf("%s/%s/%s/%d", name, g.Name, kind, i), req: req, logs: 1, replies: []reply{answers[name]},
					})
				}
			}
		}
	}
	startPair(t, "new", guards).runCases(t, cases)
}

// turnsOf are the messages of a conversation that the user begins.
func turnsOf(texts []string) []obj {
	messages := make([]obj, len(texts))
	for i, text := range texts {
		messages[i] = obj{"role": []string{"user", "assistant"}[i%2], "content": text}
	}
	return messages
}
