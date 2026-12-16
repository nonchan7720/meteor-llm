package messagesbridge_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messagesbridge"
)

const mbEncryptedReasoning = "gAAAAABp_encrypted_reasoning_bytes_only_openai_can_read"

// mbResponse is LiteLLM's _make_mock_response: a completed response with the output items (a JSON list).
func mbResponse(t *testing.T, output string, fields string) map[string]any {
	t.Helper()
	resp := mbObject(t, `{"id": "resp_001", "object": "response", "model": "gpt-4o", "status": "completed", "output": `+output+`,
	  "usage": {"input_tokens": 100, "output_tokens": 50, "total_tokens": 150,
	    "input_tokens_details": {"cached_tokens": 0, "cache_write_tokens": 0}, "output_tokens_details": {"reasoning_tokens": 0}}}`)
	if fields != "" {
		maps.Copy(resp, mbObject(t, fields))
	}
	return resp
}

// mbToMessages translates resp with no client model, so the response's own model is kept.
func mbToMessages(t *testing.T, resp map[string]any) map[string]any {
	t.Helper()
	out, err := messagesbridge.ToMessagesResponse(resp, "")
	if err != nil {
		t.Fatalf("ToMessagesResponse: %v", err)
	}
	return out
}

func mbOutputMessage(texts ...string) string {
	parts := make([]string, 0, len(texts))
	for _, text := range texts {
		parts = append(parts, `{"type": "output_text", "text": "`+text+`", "annotations": []}`)
	}
	return `{"id": "msg_test_1", "type": "message", "role": "assistant", "status": "completed", "content": [` + strings.Join(parts, ", ") + `]}`
}

func mbRefusalMessage(text string) string {
	return `{"id": "msg_refusal", "type": "message", "role": "assistant", "status": "completed", "content": [{"type": "refusal", "refusal": "` + text + `"}]}`
}

func mbFunctionCall(callID, name, arguments string) string {
	return `{"type": "function_call", "id": "` + callID + `", "call_id": "` + callID + `", "name": "` + name + `", "arguments": ` + arguments + `}`
}

func mbReasoningItem(id, encrypted string, summaries ...string) string {
	parts := make([]string, 0, len(summaries))
	for _, s := range summaries {
		parts = append(parts, `{"type": "summary_text", "text": "`+s+`"}`)
	}
	enc := `null`
	if encrypted != "" {
		enc = `"` + encrypted + `"`
	}
	return `{"type": "reasoning", "id": "` + id + `", "summary": [` + strings.Join(parts, ", ") + `], "encrypted_content": ` + enc + `}`
}

// Ported from TestTranslateResponse: the content, stop reason and stop details each response translates to.
func TestMessagesBridgeResponseContent(t *testing.T) {
	cases := []struct{ name, output, fields, content, stopReason, stopDetails string }{
		{"output_text_message_becomes_text_block", `[` + mbOutputMessage("Hello!") + `]`, ``,
			`[{"type": "text", "text": "Hello!"}]`, "end_turn", `null`},
		{"multiple_text_parts", `[` + mbOutputMessage("Part 1", "Part 2") + `]`, ``,
			`[{"type": "text", "text": "Part 1"}, {"type": "text", "text": "Part 2"}]`, "end_turn", `null`},
		{"function_call_becomes_tool_use", `[` + mbFunctionCall("call_99", "get_weather", `"{\"city\": \"NYC\"}"`) + `]`, ``,
			`[{"type": "tool_use", "id": "call_99", "name": "get_weather", "input": {"city": "NYC"}}]`, "tool_use", `null`},
		{"function_call_sets_stop_reason_tool_use", `[` + mbFunctionCall("call_1", "tool_a", `"{}"`) + `]`, ``,
			`[{"type": "tool_use", "id": "call_1", "name": "tool_a", "input": {}}]`, "tool_use", `null`},
		{"refusal_part_becomes_text_block_and_sets_stop_reason_refusal", `[` + mbRefusalMessage("I cannot fulfill this request.") + `]`, ``,
			`[{"type": "text", "text": "I cannot fulfill this request."}]`, "refusal",
			`{"type": "refusal", "category": null, "explanation": "I cannot fulfill this request."}`},
		{"dict_refusal_part_in_message_becomes_text_block", `[{"type": "message", "content": [{"type": "refusal", "refusal": "Refused by policy"}]}]`, ``,
			`[{"type": "text", "text": "Refused by policy"}]`, "refusal", `{"type": "refusal", "category": null, "explanation": "Refused by policy"}`},
		{"incomplete_status_takes_precedence_over_refusal", `[` + mbRefusalMessage("Partial refusal") + `]`, `{"status": "incomplete"}`,
			`[{"type": "text", "text": "Partial refusal"}]`, "max_tokens", `null`},
		{"incomplete_status_sets_max_tokens", `[` + mbOutputMessage("Truncated...") + `]`, `{"status": "incomplete"}`,
			`[{"type": "text", "text": "Truncated..."}]`, "max_tokens", `null`},
		{"reasoning_item_becomes_thinking_block", `[` + mbReasoningItem("rs_test_1", "", "Step 1: analyze. Step 2: conclude.") + `]`, ``,
			`[{"type": "thinking", "thinking": "Step 1: analyze. Step 2: conclude.", "signature": ""}]`, "end_turn", `null`},
		{"empty_reasoning_summary_skipped", `[` + mbReasoningItem("rs_test_1", "", "") + `]`, ``, `[]`, "end_turn", `null`},
		{"null_summary_text_skipped_rather_than_stringified",
			`[{"type": "reasoning", "id": "rs_null_1", "summary": [{"type": "summary_text", "text": null}]}]`, ``, `[]`, "end_turn", `null`},
		{"reasoning_item_id_never_becomes_a_thinking_signature", `[` + mbReasoningItem("rs_abc123", "", "Part one.", "Part two.") + `]`, ``,
			`[{"type": "thinking", "thinking": "Part one.\n\nPart two.", "signature": ""}]`, "end_turn", `null`},
		{"encrypted_content_rides_the_thinking_signature", `[` + mbReasoningItem("rs_abc123", mbEncryptedReasoning, "Part one.") + `]`, ``,
			`[{"type": "thinking", "thinking": "Part one.", "signature": "` + mbEncryptedPrefix + mbEncryptedReasoning + `"}]`, "end_turn", `null`},
		{"reasoning_without_summary_becomes_redacted_thinking", `[` + mbReasoningItem("rs_test_1", mbEncryptedReasoning) + `]`, ``,
			`[{"type": "redacted_thinking", "data": "` + mbEncryptedPrefix + mbEncryptedReasoning + `"}]`, "end_turn", `null`},
		{"dict_reasoning_item_carries_its_encrypted_content",
			`[{"type": "reasoning", "id": "rs_dict_1", "encrypted_content": "` + mbEncryptedReasoning + `", "summary": [{"type": "summary_text", "text": "Weighing the options."}]}]`, ``,
			`[{"type": "thinking", "thinking": "Weighing the options.", "signature": "` + mbEncryptedPrefix + mbEncryptedReasoning + `"}]`, "end_turn", `null`},
		{"dict_reasoning_item_becomes_thinking_block",
			`[{"type": "reasoning", "id": "rs_dict_1", "summary": [{"type": "summary_text", "text": "Weighing the options."}]}]`, ``,
			`[{"type": "thinking", "thinking": "Weighing the options.", "signature": ""}]`, "end_turn", `null`},
		{"chat_bridged_reasoning_content_is_kept",
			`[{"type": "reasoning", "id": "rs_1", "summary": [], "content": [{"type": "reasoning_text", "text": "The user wants OK."}]}, ` + mbOutputMessage("OK") + `]`, ``,
			`[{"type": "thinking", "thinking": "The user wants OK.", "signature": ""}, {"type": "text", "text": "OK"}]`, "end_turn", `null`},
		{"empty_output_list", `[]`, ``, `[]`, "end_turn", `null`},
		{"function_call_with_invalid_json_arguments", `[` + mbFunctionCall("call_bad", "broken_tool", `"not-valid-json"`) + `]`, ``,
			`[{"type": "tool_use", "id": "call_bad", "name": "broken_tool", "input": {}}]`, "tool_use", `null`},
		{"dict_output_message_item", `[{"type": "message", "content": [{"type": "output_text", "text": "Dict-based response"}]}]`, ``,
			`[{"type": "text", "text": "Dict-based response"}]`, "end_turn", `null`},
		{"dict_function_call_item", `[{"type": "function_call", "call_id": "call_dict_1", "name": "search", "arguments": "{\"query\": \"cats\"}"}]`, ``,
			`[{"type": "tool_use", "id": "call_dict_1", "name": "search", "input": {"query": "cats"}}]`, "tool_use", `null`},
		{"mixed_reasoning_text_and_tool_use",
			`[` + mbReasoningItem("rs_test_1", "", "Thinking...") + `, ` + mbOutputMessage("Here is my answer.") + `, ` + mbFunctionCall("call_mix", "lookup", `"{\"id\": 1}"`) + `]`, ``,
			`[{"type": "thinking", "thinking": "Thinking...", "signature": ""}, {"type": "text", "text": "Here is my answer."},
			  {"type": "tool_use", "id": "call_mix", "name": "lookup", "input": {"id": 1}}]`, "tool_use", `null`},
		{"chat_bridged_tool_call_is_kept", `[{"type": "function_call", "call_id": "call_1", "name": "get_weather", "arguments": "{\"city\": \"Oslo\"}", "status": "completed"}]`, ``,
			`[{"type": "tool_use", "id": "call_1", "name": "get_weather", "input": {"city": "Oslo"}}]`, "tool_use", `null`},
		{"function_call_falls_back_to_the_item_id", `[{"type": "function_call", "id": "fc_1", "name": "f", "arguments": null}]`, ``,
			`[{"type": "tool_use", "id": "fc_1", "name": "f", "input": {}}]`, "tool_use", `null`},
		{"unknown_output_items_are_ignored", `[{"type": "web_search_call", "id": "ws_1", "status": "completed"}, "junk", ` + mbOutputMessage("Hi") + `]`, ``,
			`[{"type": "text", "text": "Hi"}]`, "end_turn", `null`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := mbToMessages(t, mbResponse(t, tc.output, tc.fields))
			mbField(t, out, "content", tc.content)
			mbField(t, out, "stop_reason", `"`+tc.stopReason+`"`)
			mbField(t, out, "stop_details", tc.stopDetails)
		})
	}
}

// Ported from test_usage_mapped_correctly, test_cache_tokens_mapped_to_anthropic_usage and
// test_missing_usage_maps_to_zero_tokens.
func TestMessagesBridgeResponseUsage(t *testing.T) {
	cases := []struct{ name, usage, want string }{
		{"usage_mapped_correctly",
			`{"input_tokens": 200, "output_tokens": 75, "total_tokens": 275, "input_tokens_details": {"cached_tokens": 0, "cache_write_tokens": 0}}`,
			`{"input_tokens": 200, "output_tokens": 75}`},
		{"cache_tokens_mapped_to_anthropic_usage",
			`{"input_tokens": 4017, "output_tokens": 5, "total_tokens": 4022, "input_tokens_details": {"cached_tokens": 4004, "cache_write_tokens": 10}}`,
			`{"input_tokens": 3, "output_tokens": 5, "cache_creation_input_tokens": 10, "cache_read_input_tokens": 4004}`},
		{"missing_usage_maps_to_zero_tokens", `null`, `{"input_tokens": 0, "output_tokens": 0}`},
		{"reasoning_tokens_are_not_reported",
			`{"input_tokens": 10, "output_tokens": 20, "output_tokens_details": {"reasoning_tokens": 15}}`, `{"input_tokens": 10, "output_tokens": 20}`},
		{"web_search_requests", `{"input_tokens": 10, "output_tokens": 20, "input_tokens_details": {"web_search_requests": 2}}`,
			`{"input_tokens": 10, "output_tokens": 20, "server_tool_use": {"web_search_requests": 2}}`},
		{"cache_reads_never_make_input_negative", `{"input_tokens": 5, "output_tokens": 1, "input_tokens_details": {"cached_tokens": 9}}`,
			`{"input_tokens": 0, "output_tokens": 1, "cache_read_input_tokens": 9}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := mbToMessages(t, mbResponse(t, `[`+mbOutputMessage("OK")+`]`, `{"usage": `+tc.usage+`}`))
			mbField(t, out, "usage", tc.want)
		})
	}
}

// Ported from test_model_and_id_preserved, test_role_is_always_assistant and test_type_is_always_message.
func TestMessagesBridgeResponseEnvelope(t *testing.T) {
	resp := mbResponse(t, `[`+mbOutputMessage("Hi")+`]`, `{"id": "resp_xyz", "model": "gpt-4-turbo"}`)
	out := mbToMessages(t, resp)
	mbField(t, out, "id", `"resp_xyz"`)
	mbField(t, out, "model", `"gpt-4-turbo"`)
	mbField(t, out, "role", `"assistant"`)
	mbField(t, out, "type", `"message"`)
	mbField(t, out, "stop_sequence", `null`)

	t.Run("the_proxy_answers_with_the_model_the_client_sent", func(t *testing.T) {
		out, err := messagesbridge.ToMessagesResponse(resp, "claude-sonnet-4-5")
		if err != nil {
			t.Fatal(err)
		}
		mbField(t, out, "model", `"claude-sonnet-4-5"`)
	})
	t.Run("unknown_model", func(t *testing.T) {
		mbField(t, mbToMessages(t, mbResponse(t, `[]`, `{"model": null}`)), "model", `"unknown-model"`)
	})
}

const (
	mbWikiMcpCall = `{"type": "mcp_call", "id": "mcp_0abc", "server_label": "docs", "name": "read_wiki_structure",
	  "arguments": "{\"repoName\": \"BerriAI/litellm\"}", "status": "completed"`
	mbWikiMcpToolUse = `{"type": "mcp_tool_use", "id": "mcp_0abc", "name": "read_wiki_structure", "server_name": "docs", "input": {"repoName": "BerriAI/litellm"}}`
)

// Ported from test_an_mcp_call_comes_back_as_the_tool_use_and_result_blocks_anthropic_returns and
// test_a_returned_mcp_call_replays_on_the_next_turn_as_the_same_call.
func TestMessagesBridgeMcpCallRoundTrip(t *testing.T) {
	cases := []struct{ name, call, isError, text, replayed string }{
		{"output", mbWikiMcpCall + `, "output": "1 Overview", "error": null}`, "false", "1 Overview", `"output": "1 Overview"`},
		{"error", mbWikiMcpCall + `, "output": null, "error": "server unreachable"}`, "true", "server unreachable", `"error": "server unreachable"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reply := mbToMessages(t, mbResponse(t, `[`+tc.call+`, `+mbOutputMessage("One topic is the Overview.")+`]`, ``))
			mbField(t, reply, "content", `[`+mbWikiMcpToolUse+`,
			  {"type": "mcp_tool_result", "tool_use_id": "mcp_0abc", "is_error": `+tc.isError+`, "content": [{"type": "text", "text": "`+tc.text+`"}]},
			  {"type": "text", "text": "One topic is the Overview."}]`)
			mbField(t, reply, "stop_reason", `"end_turn"`)

			messages := []any{
				map[string]any{"role": "user", "content": "Name one topic"},
				map[string]any{"role": "assistant", "content": reply["content"]},
				map[string]any{"role": "user", "content": "Quote what the tool returned"},
			}
			out := mbTranslate(t, map[string]any{"model": "x", "messages": messages, "max_tokens": 1024})
			items := mbItems(t, out["input"])
			mbSameJSON(t, items[1], `{"type": "mcp_call", "id": "mcp_0abc", "server_label": "docs", "name": "read_wiki_structure",
			  "arguments": "{\"repoName\": \"BerriAI/litellm\"}", `+tc.replayed+`}`)
			if items[2]["role"] != "assistant" {
				t.Errorf("item 2: %s", mbCanon(t, items[2]))
			}
			calls := 0
			for _, item := range items {
				if item["type"] == "mcp_call" {
					calls++
				}
			}
			if calls != 1 {
				t.Errorf("%d mcp_call items, want 1", calls)
			}
		})
	}
}

// Ported from test_reasoning_item_round_trip_is_byte_stable and
// test_redacted_reasoning_round_trip_replays_the_encrypted_content (LiteLLM issue #40288).
func TestMessagesBridgeReasoningRoundTrip(t *testing.T) {
	cases := []struct{ name, item, want string }{
		{"summarized", mbReasoningItem("rs_test_1", mbEncryptedReasoning, "Part one.", "Part two."),
			`[{"type": "reasoning", "summary": [{"type": "summary_text", "text": "Part one.\n\nPart two."}], "encrypted_content": "` + mbEncryptedReasoning + `"}]`},
		{"redacted", mbReasoningItem("rs_test_1", mbEncryptedReasoning),
			`[{"type": "reasoning", "summary": [], "encrypted_content": "` + mbEncryptedReasoning + `"}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			turn := mbToMessages(t, mbResponse(t, `[`+tc.item+`]`, ``))
			history := []any{map[string]any{"role": "assistant", "content": turn["content"]}}
			first := mbTranslate(t, map[string]any{"model": "x", "messages": history})["input"]
			second := mbTranslate(t, map[string]any{"model": "x", "messages": history})["input"]
			if mbCanon(t, first) != mbCanon(t, second) {
				t.Errorf("replays differ: %s / %s", mbCanon(t, first), mbCanon(t, second))
			}
			mbSameJSON(t, first, tc.want)
		})
	}
}

// The response is a fresh value: changing it leaves the Responses body alone.
func TestMessagesBridgeResponseIsNotMutated(t *testing.T) {
	resp := mbResponse(t, `[`+mbWikiMcpCall+`, "output": "1 Overview", "error": null}, `+mbOutputMessage("Hi")+`]`, ``)
	before := mbCanon(t, resp)
	out := mbToMessages(t, resp)
	out["content"].([]any)[0].(map[string]any)["input"].(map[string]any)["repoName"] = "changed"
	if after := mbCanon(t, resp); after != before {
		t.Errorf("the response changed:\n%s\n%s", before, after)
	}
}

// LiteLLM validates a tool_use input as an object; a function call whose arguments decode to another JSON value fails.
func TestMessagesBridgeFunctionCallArgumentsMustBeAnObject(t *testing.T) {
	if _, err := messagesbridge.ToMessagesResponse(mbResponse(t, `[`+mbFunctionCall("c", "f", `"[1, 2]"`)+`]`, ``), ""); err == nil {
		t.Error("want an error")
	}
	if _, err := messagesbridge.ToMessagesResponse(nil, ""); err == nil {
		t.Error("want an error for a missing response")
	}
}
