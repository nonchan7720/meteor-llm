//go:build compat

package compat_test

import (
	"strings"
	"testing"
)

// TestGuardrailTools compares what a guardrail is asked of the calls and the descriptions of tools, on proxies of
// their own, and what becomes of a call that it masks or blocks.
//
// An object that is not sent as text has one key, as Go keeps no order of them, and a request one tool: those of
// several tools are checked at the same time.
func TestGuardrailTools(t *testing.T) {
	t.Parallel()
	calls, descriptions := "scan_tool_calls_as_text: true", "scan_tool_descriptions_as_text: true"
	guards := []guardrail{
		{Name: "pre-tools", Mode: "pre_call", Params: []string{calls, descriptions}},
		{Name: "pre-tools-only", Mode: "pre_call", Params: []string{calls, descriptions, "scan_only_tool_results: true"}},
		{Name: "pre-tools-skip", Mode: "pre_call", Params: []string{calls, "skip_tool_message_in_guardrail: true", "skip_system_message_in_guardrail: true"}},
		{Name: "post-tools", Mode: "post_call", Params: []string{calls}},
	}
	arguments := map[string]string{
		"values":  `{"b":"x MASKME","a":[1,2.50,true,null,"",{"k":"v"}],"o":{"z":"MASKME","n":5}}`,
		"none":    `{}`,
		"empty":   ``,
		"number":  `5`,
		"text":    `not json MASKME`,
		"twice":   `{"a":"x","a":"MASKME é"}`,
		"key":     `{"MASKME":"v"}`,
		"blocked": `{"a":"BLOCKME"}`,
		"deepest": strings.Repeat("[", 100) + "1" + strings.Repeat("]", 100),
		"deeper":  strings.Repeat("[", 101) + "1" + strings.Repeat("]", 101),
	}
	hi := obj{"role": "user", "content": "hi"}
	called := func(name string, arguments any) obj {
		return obj{"id": "c1", "type": "function", "function": obj{"name": name, "arguments": arguments}}
	}
	use := func(typ string, input obj) obj { return obj{"type": typ, "id": "toolu_1", "name": "f", "input": input} }
	item := func(arguments string) obj {
		return obj{"type": "function_call", "id": "fc_1", "call_id": "c1", "name": "f", "arguments": arguments, "status": "completed"}
	}
	chat := func(guard string, assistant obj, more ...obj) clientRequest {
		assistant["role"], assistant["content"] = "assistant", nil
		return guardedChat(guard, append([]obj{hi, assistant, {"role": "tool", "tool_call_id": "c1", "content": "res"}}, more...)...)
	}
	messages := func(guard string, block obj) clientRequest {
		return guardedCall("/v1/messages", guard, obj{"model": "claude-native", "max_tokens": 50, "messages": []any{
			hi, obj{"role": "assistant", "content": []any{block}},
			obj{"role": "user", "content": []any{obj{"type": "tool_result", "tool_use_id": "toolu_1", "content": "res"}}},
		}})
	}
	responses := func(guard string, item obj) clientRequest {
		return guardedResponses(guard, []any{hi, item, obj{"type": "function_call_output", "call_id": "c1", "output": "res"}})
	}
	fine := map[string]reply{
		"chat": chatAnswer(obj{"content": "fine"}), "messages": jsonReply(js(messagesAnswer(textBlock("fine")))),
		"responses": jsonReply(js(responsesAnswer(messageItem("fine")))),
	}
	var cases []compatCase
	add := func(name string, req clientRequest, r reply) {
		cases = append(cases, compatCase{name: name, req: req, logs: 1, replies: []reply{r}})
	}
	for name, args := range arguments {
		add("chat/"+name, chat("pre-tools", obj{"tool_calls": []any{called("f", args)}}), fine["chat"])
		add("responses/"+name, responses("pre-tools", item(args)), fine["responses"])
		add("chat/answer-"+name, guardedChat("post-tools", hi), chatAnswer(obj{"tool_calls": []any{called("f", args)}}))
		add("chat/stream-"+name, streamed(guardedChat("post-tools", hi)), chatEvents(obj{"tool_calls": []any{called("f", args)}}))
		add("responses/answer-"+name, guardedResponses("post-tools", "hi"), jsonReply(js(responsesAnswer(item(args)))))
		add("responses/stream-"+name, streamed(guardedResponses("post-tools", "hi")), responsesEvents(item(args)))
	}
	add("chat/stream-uncounted", streamed(guardedChat("post-tools", hi)), uncounted(chatEvents(obj{"tool_calls": []any{called("f", `{"a":1}`)}})))
	add("chat/stream-uncounted-text", streamed(guardedChat("post-tools", hi)), uncounted(chatEvents(obj{"content": "it is MASKME"}, obj{"content": "fine"})))
	for name, input := range map[string]obj{
		"values": {"a": []any{"x MASKME", 1, 2.5, true, nil, obj{"k": "v"}}}, "none": {}, "key": {"MASKME": "v"}, "blocked": {"a": "BLOCKME"},
	} {
		add("messages/"+name, messages("pre-tools", use("tool_use", input)), fine["messages"])
		add("messages/answer-"+name, guardedMessages("post-tools", "hi"), jsonReply(js(messagesAnswer(use("tool_use", input)))))
		add("messages/stream-"+name, streamed(guardedMessages("post-tools", "hi")), messagesEvents(use("tool_use", input)))
	}
	add("chat/name", chat("pre-tools", obj{"tool_calls": []any{called("MASKME", "{}")}}), fine["chat"])
	add("messages/mcp", messages("pre-tools", with(use("mcp_tool_use", obj{"a": "MASKME"}), "server_name", "s")), fine["messages"])
	add("chat/function", chat("pre-tools", obj{"function_call": obj{"name": "old", "arguments": `{"a":"MASKME"}`}}), fine["chat"])
	add("chat/custom", chat("pre-tools", obj{"tool_calls": []any{obj{"id": "c1", "type": "custom", "custom": obj{"name": "cu", "input": "free MASKME"}}}}), fine["chat"])
	add("responses/custom", responses("pre-tools", obj{"type": "custom_tool_call", "call_id": "c1", "name": "cu", "input": "free MASKME"}), fine["responses"])
	for _, guard := range []string{"pre-tools-only", "pre-tools-skip"} {
		add("chat/"+guard, chat(guard, obj{"tool_calls": []any{called("f", arguments["values"])}}), fine["chat"])
		add("messages/"+guard, messages(guard, use("tool_use", obj{"a": "MASKME"})), fine["messages"])
		add("responses/"+guard, responses(guard, item(arguments["values"])), fine["responses"])
	}
	deep := obj{"type": "object"}
	for range 60 {
		deep = obj{"type": "object", "properties": obj{"a": deep}}
	}
	for name, function := range map[string]obj{
		"masked":  {"name": "f", "description": "d MASKME", "parameters": obj{"type": "object", "properties": obj{"a": obj{"type": "string", "description": "p MASKME"}}}},
		"blocked": {"name": "f", "description": "BLOCKME", "parameters": obj{"type": "object"}},
		"blank":   {"name": "f", "description": " ", "parameters": obj{"type": "object"}},
		"deep":    {"name": "f", "description": "d", "parameters": deep},
	} {
		for _, guard := range []string{"pre-tools", "pre-tools-only"} {
			at := "/tool-" + name + "-" + guard
			add("chat"+at, guardedCall("/v1/chat/completions", guard, obj{"model": "gpt-native", "messages": []any{hi},
				"tools": []any{obj{"type": "function", "function": function}}}), fine["chat"])
			add("responses"+at, guardedCall("/v1/responses", guard, obj{"model": "gpt-native", "input": "hi",
				"tools": []any{obj{"type": "function", "name": "f", "description": function["description"], "parameters": function["parameters"]}}}), fine["responses"])
			add("messages"+at, guardedCall("/v1/messages", guard, obj{"model": "claude-native", "max_tokens": 50, "messages": []any{hi},
				"tools": []any{obj{"name": "f", "description": function["description"], "input_schema": function["parameters"]}}}), fine["messages"])
		}
	}
	startPair(t, "tools", guards).runCases(t, cases)
}
