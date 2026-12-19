package messagesbridge_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messagesbridge"
)

const encryptedReasoning = "gAAAAABp_encrypted_reasoning_bytes_only_openai_can_read"

// response is LiteLLM's _make_mock_response: a completed response with the output items (a JSON list).
func response(t *testing.T, output string, fields string) map[string]any {
	t.Helper()
	resp := object(t, `{"id": "resp_001", "object": "response", "model": "gpt-4o", "status": "completed", "output": `+output+`,
	  "usage": {"input_tokens": 100, "output_tokens": 50, "total_tokens": 150,
	    "input_tokens_details": {"cached_tokens": 0, "cache_write_tokens": 0}, "output_tokens_details": {"reasoning_tokens": 0}}}`)
	if fields != "" {
		maps.Copy(resp, object(t, fields))
	}
	return resp
}

// toMessages translates resp with no client model, so the response's own model is kept.
func toMessages(t *testing.T, resp map[string]any) map[string]any {
	t.Helper()
	out, err := messagesbridge.ToMessagesResponse(resp, "")
	if err != nil {
		t.Fatalf("ToMessagesResponse: %v", err)
	}
	return out
}

func outputMessage(texts ...string) string {
	parts := make([]string, 0, len(texts))
	for _, text := range texts {
		parts = append(parts, `{"type": "output_text", "text": "`+text+`", "annotations": []}`)
	}
	return `{"id": "msg_test_1", "type": "message", "role": "assistant", "status": "completed", "content": [` + strings.Join(parts, ", ") + `]}`
}

func refusalMessage(text string) string {
	return `{"id": "msg_refusal", "type": "message", "role": "assistant", "status": "completed", "content": [{"type": "refusal", "refusal": "` + text + `"}]}`
}

func functionCall(callID, name, arguments string) string {
	return `{"type": "function_call", "id": "` + callID + `", "call_id": "` + callID + `", "name": "` + name + `", "arguments": ` + arguments + `}`
}

func reasoningItem(id, encrypted string, summaries ...string) string {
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
	t.Parallel()
	cases := []struct{ name, output, fields, content, stopReason, stopDetails string }{
		{"output_text_message_becomes_text_block", `[` + outputMessage("Hello!") + `]`, ``,
			`[{"type": "text", "text": "Hello!"}]`, "end_turn", `null`},
		{"multiple_text_parts", `[` + outputMessage("Part 1", "Part 2") + `]`, ``,
			`[{"type": "text", "text": "Part 1"}, {"type": "text", "text": "Part 2"}]`, "end_turn", `null`},
		{"function_call_becomes_tool_use", `[` + functionCall("call_99", "get_weather", `"{\"city\": \"NYC\"}"`) + `]`, ``,
			`[{"type": "tool_use", "id": "call_99", "name": "get_weather", "input": {"city": "NYC"}}]`, "tool_use", `null`},
		{"function_call_sets_stop_reason_tool_use", `[` + functionCall("call_1", "tool_a", `"{}"`) + `]`, ``,
			`[{"type": "tool_use", "id": "call_1", "name": "tool_a", "input": {}}]`, "tool_use", `null`},
		{"refusal_part_becomes_text_block_and_sets_stop_reason_refusal", `[` + refusalMessage("I cannot fulfill this request.") + `]`, ``,
			`[{"type": "text", "text": "I cannot fulfill this request."}]`, "refusal",
			`{"type": "refusal", "category": null, "explanation": "I cannot fulfill this request."}`},
		{"dict_refusal_part_in_message_becomes_text_block", `[{"type": "message", "content": [{"type": "refusal", "refusal": "Refused by policy"}]}]`, ``,
			`[{"type": "text", "text": "Refused by policy"}]`, "refusal", `{"type": "refusal", "category": null, "explanation": "Refused by policy"}`},
		{"incomplete_status_takes_precedence_over_refusal", `[` + refusalMessage("Partial refusal") + `]`, `{"status": "incomplete"}`,
			`[{"type": "text", "text": "Partial refusal"}]`, "max_tokens", `null`},
		{"incomplete_status_sets_max_tokens", `[` + outputMessage("Truncated...") + `]`, `{"status": "incomplete"}`,
			`[{"type": "text", "text": "Truncated..."}]`, "max_tokens", `null`},
		{"reasoning_item_becomes_thinking_block", `[` + reasoningItem("rs_test_1", "", "Step 1: analyze. Step 2: conclude.") + `]`, ``,
			`[{"type": "thinking", "thinking": "Step 1: analyze. Step 2: conclude.", "signature": ""}]`, "end_turn", `null`},
		{"empty_reasoning_summary_skipped", `[` + reasoningItem("rs_test_1", "", "") + `]`, ``, `[]`, "end_turn", `null`},
		{"null_summary_text_skipped_rather_than_stringified",
			`[{"type": "reasoning", "id": "rs_null_1", "summary": [{"type": "summary_text", "text": null}]}]`, ``, `[]`, "end_turn", `null`},
		{"reasoning_item_id_never_becomes_a_thinking_signature", `[` + reasoningItem("rs_abc123", "", "Part one.", "Part two.") + `]`, ``,
			`[{"type": "thinking", "thinking": "Part one.\n\nPart two.", "signature": ""}]`, "end_turn", `null`},
		{"encrypted_content_rides_the_thinking_signature", `[` + reasoningItem("rs_abc123", encryptedReasoning, "Part one.") + `]`, ``,
			`[{"type": "thinking", "thinking": "Part one.", "signature": "` + encryptedPrefix + encryptedReasoning + `"}]`, "end_turn", `null`},
		{"reasoning_without_summary_becomes_redacted_thinking", `[` + reasoningItem("rs_test_1", encryptedReasoning) + `]`, ``,
			`[{"type": "redacted_thinking", "data": "` + encryptedPrefix + encryptedReasoning + `"}]`, "end_turn", `null`},
		{"dict_reasoning_item_carries_its_encrypted_content",
			`[{"type": "reasoning", "id": "rs_dict_1", "encrypted_content": "` + encryptedReasoning + `", "summary": [{"type": "summary_text", "text": "Weighing the options."}]}]`, ``,
			`[{"type": "thinking", "thinking": "Weighing the options.", "signature": "` + encryptedPrefix + encryptedReasoning + `"}]`, "end_turn", `null`},
		{"dict_reasoning_item_becomes_thinking_block",
			`[{"type": "reasoning", "id": "rs_dict_1", "summary": [{"type": "summary_text", "text": "Weighing the options."}]}]`, ``,
			`[{"type": "thinking", "thinking": "Weighing the options.", "signature": ""}]`, "end_turn", `null`},
		{"chat_bridged_reasoning_content_is_kept",
			`[{"type": "reasoning", "id": "rs_1", "summary": [], "content": [{"type": "reasoning_text", "text": "The user wants OK."}]}, ` + outputMessage("OK") + `]`, ``,
			`[{"type": "thinking", "thinking": "The user wants OK.", "signature": ""}, {"type": "text", "text": "OK"}]`, "end_turn", `null`},
		{"empty_output_list", `[]`, ``, `[]`, "end_turn", `null`},
		{"function_call_with_invalid_json_arguments", `[` + functionCall("call_bad", "broken_tool", `"not-valid-json"`) + `]`, ``,
			`[{"type": "tool_use", "id": "call_bad", "name": "broken_tool", "input": {}}]`, "tool_use", `null`},
		{"dict_output_message_item", `[{"type": "message", "content": [{"type": "output_text", "text": "Dict-based response"}]}]`, ``,
			`[{"type": "text", "text": "Dict-based response"}]`, "end_turn", `null`},
		{"dict_function_call_item", `[{"type": "function_call", "call_id": "call_dict_1", "name": "search", "arguments": "{\"query\": \"cats\"}"}]`, ``,
			`[{"type": "tool_use", "id": "call_dict_1", "name": "search", "input": {"query": "cats"}}]`, "tool_use", `null`},
		{"mixed_reasoning_text_and_tool_use",
			`[` + reasoningItem("rs_test_1", "", "Thinking...") + `, ` + outputMessage("Here is my answer.") + `, ` + functionCall("call_mix", "lookup", `"{\"id\": 1}"`) + `]`, ``,
			`[{"type": "thinking", "thinking": "Thinking...", "signature": ""}, {"type": "text", "text": "Here is my answer."},
			  {"type": "tool_use", "id": "call_mix", "name": "lookup", "input": {"id": 1}}]`, "tool_use", `null`},
		{"chat_bridged_tool_call_is_kept", `[{"type": "function_call", "call_id": "call_1", "name": "get_weather", "arguments": "{\"city\": \"Oslo\"}", "status": "completed"}]`, ``,
			`[{"type": "tool_use", "id": "call_1", "name": "get_weather", "input": {"city": "Oslo"}}]`, "tool_use", `null`},
		{"function_call_falls_back_to_the_item_id", `[{"type": "function_call", "id": "fc_1", "name": "f", "arguments": null}]`, ``,
			`[{"type": "tool_use", "id": "fc_1", "name": "f", "input": {}}]`, "tool_use", `null`},
		{"unknown_output_items_are_ignored", `[{"type": "web_search_call", "id": "ws_1", "status": "completed"}, "junk", ` + outputMessage("Hi") + `]`, ``,
			`[{"type": "text", "text": "Hi"}]`, "end_turn", `null`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := toMessages(t, response(t, tc.output, tc.fields))
			field(t, out, "content", tc.content)
			field(t, out, "stop_reason", `"`+tc.stopReason+`"`)
			field(t, out, "stop_details", tc.stopDetails)
		})
	}
}

// Ported from test_usage_mapped_correctly, test_cache_tokens_mapped_to_anthropic_usage and
// test_missing_usage_maps_to_zero_tokens.
func TestMessagesBridgeResponseUsage(t *testing.T) {
	t.Parallel()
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
			out := toMessages(t, response(t, `[`+outputMessage("OK")+`]`, `{"usage": `+tc.usage+`}`))
			field(t, out, "usage", tc.want)
		})
	}
}

// Ported from test_model_and_id_preserved, test_role_is_always_assistant and test_type_is_always_message.
func TestMessagesBridgeResponseEnvelope(t *testing.T) {
	t.Parallel()
	resp := response(t, `[`+outputMessage("Hi")+`]`, `{"id": "resp_xyz", "model": "gpt-4-turbo"}`)
	out := toMessages(t, resp)
	field(t, out, "id", `"resp_xyz"`)
	field(t, out, "model", `"gpt-4-turbo"`)
	field(t, out, "role", `"assistant"`)
	field(t, out, "type", `"message"`)
	field(t, out, "stop_sequence", `null`)

	t.Run("the_proxy_answers_with_the_model_the_client_sent", func(t *testing.T) {
		out, err := messagesbridge.ToMessagesResponse(resp, "claude-sonnet-4-5")
		if err != nil {
			t.Fatal(err)
		}
		field(t, out, "model", `"claude-sonnet-4-5"`)
	})
	t.Run("unknown_model", func(t *testing.T) {
		field(t, toMessages(t, response(t, `[]`, `{"model": null}`)), "model", `"unknown-model"`)
	})
}

const (
	wikiMcpCall = `{"type": "mcp_call", "id": "mcp_0abc", "server_label": "docs", "name": "read_wiki_structure",
	  "arguments": "{\"repoName\": \"BerriAI/litellm\"}", "status": "completed"`
	wikiMcpToolUse = `{"type": "mcp_tool_use", "id": "mcp_0abc", "name": "read_wiki_structure", "server_name": "docs", "input": {"repoName": "BerriAI/litellm"}}`
)

// Ported from test_an_mcp_call_comes_back_as_the_tool_use_and_result_blocks_anthropic_returns and
// test_a_returned_mcp_call_replays_on_the_next_turn_as_the_same_call.
func TestMessagesBridgeMcpCallRoundTrip(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, call, isError, text, replayed string }{
		{"output", wikiMcpCall + `, "output": "1 Overview", "error": null}`, "false", "1 Overview", `"output": "1 Overview"`},
		{"error", wikiMcpCall + `, "output": null, "error": "server unreachable"}`, "true", "server unreachable", `"error": "server unreachable"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reply := toMessages(t, response(t, `[`+tc.call+`, `+outputMessage("One topic is the Overview.")+`]`, ``))
			field(t, reply, "content", `[`+wikiMcpToolUse+`,
			  {"type": "mcp_tool_result", "tool_use_id": "mcp_0abc", "is_error": `+tc.isError+`, "content": [{"type": "text", "text": "`+tc.text+`"}]},
			  {"type": "text", "text": "One topic is the Overview."}]`)
			field(t, reply, "stop_reason", `"end_turn"`)

			messages := []any{
				map[string]any{"role": "user", "content": "Name one topic"},
				map[string]any{"role": "assistant", "content": reply["content"]},
				map[string]any{"role": "user", "content": "Quote what the tool returned"},
			}
			out := mustTranslate(t, map[string]any{"model": "x", "messages": messages, "max_tokens": 1024})
			items := items(t, out["input"])
			sameJSON(t, items[1], `{"type": "mcp_call", "id": "mcp_0abc", "server_label": "docs", "name": "read_wiki_structure",
			  "arguments": "{\"repoName\": \"BerriAI/litellm\"}", `+tc.replayed+`}`)
			if items[2]["role"] != "assistant" {
				t.Errorf("item 2: %s", canon(t, items[2]))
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
	t.Parallel()
	cases := []struct{ name, item, want string }{
		{"summarized", reasoningItem("rs_test_1", encryptedReasoning, "Part one.", "Part two."),
			`[{"type": "reasoning", "summary": [{"type": "summary_text", "text": "Part one.\n\nPart two."}], "encrypted_content": "` + encryptedReasoning + `"}]`},
		{"redacted", reasoningItem("rs_test_1", encryptedReasoning),
			`[{"type": "reasoning", "summary": [], "encrypted_content": "` + encryptedReasoning + `"}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			turn := toMessages(t, response(t, `[`+tc.item+`]`, ``))
			history := []any{map[string]any{"role": "assistant", "content": turn["content"]}}
			first := mustTranslate(t, map[string]any{"model": "x", "messages": history})["input"]
			second := mustTranslate(t, map[string]any{"model": "x", "messages": history})["input"]
			if canon(t, first) != canon(t, second) {
				t.Errorf("replays differ: %s / %s", canon(t, first), canon(t, second))
			}
			sameJSON(t, first, tc.want)
		})
	}
}

// The response is a fresh value: changing it leaves the Responses body alone.
func TestMessagesBridgeResponseIsNotMutated(t *testing.T) {
	t.Parallel()
	resp := response(t, `[`+wikiMcpCall+`, "output": "1 Overview", "error": null}, `+outputMessage("Hi")+`]`, ``)
	before := canon(t, resp)
	out := toMessages(t, resp)
	out["content"].([]any)[0].(map[string]any)["input"].(map[string]any)["repoName"] = "changed"
	if after := canon(t, resp); after != before {
		t.Errorf("the response changed:\n%s\n%s", before, after)
	}
}

// LiteLLM validates a tool_use input as an object; a function call whose arguments decode to another JSON value fails.
func TestMessagesBridgeFunctionCallArgumentsMustBeAnObject(t *testing.T) {
	t.Parallel()
	if _, err := messagesbridge.ToMessagesResponse(response(t, `[`+functionCall("c", "f", `"[1, 2]"`)+`]`, ``), ""); err == nil {
		t.Error("want an error")
	}
	if _, err := messagesbridge.ToMessagesResponse(nil, ""); err == nil {
		t.Error("want an error for a missing response")
	}
}
