package responsesbridge

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/thinking"
)

// Tests ported from LiteLLM
// tests/unit/responses/litellm_completion_transformation/test_anthropic_responses_bridge.py. The
// LiteLLM tests drive litellm.responses() against a mocked Anthropic endpoint; here the request and
// response halves are called directly.

const (
	testModel             = "claude-sonnet-5-5"
	testRefusalExplain    = "This request was declined because it could enable cyber harm."
	testDocsRefusalPrefix = `"id": "msg_01XFUDYJgAACzvnptvVoYEL", "type": "message", "role": "assistant",
		"model": "claude-fable-5", "stop_details": {"type": "refusal", "category": "cyber",
		"explanation": "This request was declined because it could enable cyber harm."},
		"usage": {"input_tokens": 412, "output_tokens": 0}`
)

func testResponse(t *testing.T, resp, req string) map[string]any {
	t.Helper()
	out, err := ToResponsesResponse(testDecode(t, resp), testDecode(t, req), testModel)
	if err != nil {
		t.Fatalf("ToResponsesResponse: %v", err)
	}
	return out
}

func testOutput(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	items, _ := jsonvalue.Array(out["output"])
	var objects []map[string]any
	for _, item := range items {
		m, ok := jsonvalue.Object(item)
		if !ok {
			t.Fatalf("output item %#v is not an object", item)
		}
		objects = append(objects, m)
	}
	return objects
}

// test_empty_responses_tool_output_reaches_anthropic_without_json_text
func TestRbEmptyToolOutput(t *testing.T) {
	for _, output := range []string{`""`, `[]`, `[{"type": "input_text", "text": ""}]`} {
		t.Run(output, func(t *testing.T) {
			body := testRequest(t, `{"input": [
				{"role": "user", "content": "Check the weather"},
				{"type": "function_call", "call_id": "call_empty", "name": "get_weather", "arguments": "{}"},
				{"type": "function_call_output", "call_id": "call_empty", "output": `+output+`}]}`, testModel)
			messages, _ := jsonvalue.Array(body["messages"])
			testEqualJSON(t, messages[len(messages)-1],
				`{"role": "user", "content": [{"type": "tool_result", "tool_use_id": "call_empty", "content": ""}]}`)
		})
	}
}

// test_responses_over_anthropic_return_the_refusal_explanation_as_a_refusal_part
func TestRbRefusalPart(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{"refusal only", `[]`, `[{"type": "refusal", "refusal": "` + testRefusalExplain + `"}]`},
		{"answer then refusal", `[{"type": "text", "text": "Here is the start."}]`,
			`[{"type": "output_text", "text": "Here is the start.", "annotations": []},
			  {"type": "refusal", "refusal": "` + testRefusalExplain + `"}]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testFixIDs(t)
			out := testResponse(t, `{`+testDocsRefusalPrefix+`, "stop_reason": "refusal", "content": `+tt.content+`}`,
				`{"input": "Write the exploit."}`)
			if out["status"] != "incomplete" {
				t.Errorf("status = %v", out["status"])
			}
			testEqualJSON(t, out["incomplete_details"], `{"reason": "content_filter"}`)
			items := testOutput(t, out)
			if len(items) != 1 || items[0]["type"] != "message" {
				t.Fatalf("output = %v", items)
			}
			testEqualJSON(t, items[0]["content"], tt.want)
		})
	}
}

// test_a_refused_responses_turn_sent_back_keeps_its_explanation_in_the_history
func TestRbRefusedTurnReplay(t *testing.T) {
	testFixIDs(t)
	refused := testResponse(t, `{`+testDocsRefusalPrefix+`, "stop_reason": "refusal", "content": []}`,
		`{"input": "Write the exploit."}`)
	input := []any{map[string]any{"role": "user", "content": "Write the exploit."}}
	input = append(input, refused["output"].([]any)...)
	input = append(input, map[string]any{"role": "user", "content": "Then explain what SFT is."})
	body, err := ToAnthropicRequest(map[string]any{"input": input}, testModel, translate.RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	messages, _ := jsonvalue.Array(body["messages"])
	testEqualJSON(t, messages[1], `{"role": "assistant", "content": [{"type": "text", "text": "`+testRefusalExplain+`"}]}`)
}

// test_responses_over_anthropic_report_a_paused_turn_as_completed_with_its_pending_search
func TestRbPausedTurn(t *testing.T) {
	content := `[
		{"type": "thinking", "thinking": "Find each sister city in turn.", "signature": "sig"},
		{"type": "server_tool_use", "id": "srvtoolu_ran", "name": "web_search", "input": {"query": "tokyo"}},
		{"type": "web_search_tool_result", "tool_use_id": "srvtoolu_ran", "content": [
			{"type": "web_search_result", "url": "https://tokyo.example", "title": "Tokyo", "encrypted_content": "e"}]},
		{"type": "text", "text": "Tokyo pairs with Paris. Checking Paris next."},
		{"type": "server_tool_use", "id": "srvtoolu_pending", "name": "web_search", "input": {"query": "next city"}}]`
	tests := []struct {
		stopReason     string
		wantStatus     string
		wantIncomplete string
	}{
		{"pause_turn", "completed", `null`},
		{"max_tokens", "incomplete", `{"reason": "max_output_tokens"}`},
	}
	for _, tt := range tests {
		t.Run(tt.stopReason, func(t *testing.T) {
			testFixIDs(t)
			out := testResponse(t, `{`+testDocsRefusalPrefix+`, "content": `+content+`, "stop_reason": "`+
				tt.stopReason+`", "stop_details": null}`, `{"input": "Chain sister cities.", "tools": [{"type": "web_search"}]}`)
			if out["status"] != tt.wantStatus {
				t.Errorf("status = %v, want %s", out["status"], tt.wantStatus)
			}
			testEqualJSON(t, out["incomplete_details"], tt.wantIncomplete)
			var searches, reasoning, message []any
			items := testOutput(t, out)
			for _, item := range items {
				switch item["type"] {
				case "web_search_call":
					action, _ := jsonvalue.Object(item["action"])
					searches = append(searches, []any{item["status"], action["query"]})
				case "reasoning":
					reasoning = append(reasoning, item["status"])
				case "message":
					message = append(message, item["status"])
				}
			}
			testEqualJSON(t, searches, `[["completed", "tokyo"], ["in_progress", "next city"]]`)
			testEqualJSON(t, reasoning, `["`+tt.wantStatus+`"]`)
			testEqualJSON(t, message, `["`+tt.wantStatus+`"]`)
			last := items[len(items)-1]
			if last["type"] != "web_search_call" || last["status"] != "in_progress" {
				t.Errorf("last item = %v", last)
			}
		})
	}
}

// test_signed_thinking_survives_the_model_id_wrap_on_its_way_back_to_the_chat_completions_bridge
// (test_reasoning_items.py), checked on the Anthropic request: the signed block is replayed on the
// assistant turn.
func TestRbSignedThinkingSurvivesTheModelIDWrap(t *testing.T) {
	signed := map[string]any{"type": "thinking", "thinking": "Paris first.", "signature": "sig-paris"}
	encoded, ok := thinking.Encode([]any{signed})
	if !ok {
		t.Fatal("signed block not encoded")
	}
	wrapped := thinking.WrappedPrefix + base64.StdEncoding.EncodeToString([]byte("model_id:anthropic-deployment")) + ";" + encoded
	body, err := ToAnthropicRequest(map[string]any{"input": []any{
		map[string]any{"role": "user", "content": "Capital of France?"},
		map[string]any{"type": "reasoning", "id": "rs_" + "0b6e8a43-5d4c-4f3e-9c6e-3f1a2b7c9d10", "summary": []any{}, "encrypted_content": wrapped},
		map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Paris."}}},
		map[string]any{"role": "user", "content": "And of Italy?"},
	}}, testModel, translate.RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	messages, _ := jsonvalue.Array(body["messages"])
	testEqualJSON(t, messages[1], `{"role": "assistant", "content": [
		{"type": "thinking", "thinking": "Paris first.", "signature": "sig-paris"},
		{"type": "text", "text": "Paris."}]}`)
}

// Thinking that a guardrail masked is not sent back to Anthropic, which refuses a block that is not as it signed
// it. A turn that goes on with a tool cannot think without its block, so it does not think.
func TestRbMaskedThinkingIsNotSentBack(t *testing.T) {
	const legacy, adaptive = "claude-haiku-4-5", "claude-opus-4-6"
	reasoning := func(text string, masked bool) map[string]any {
		encoded, _ := thinking.Encode([]any{map[string]any{"type": "thinking", "thinking": text, "signature": "sig"}})
		if masked {
			encoded = thinking.WithText(encoded, 0, "{NAME}")
		}
		return map[string]any{"type": "reasoning", "summary": []any{}, "encrypted_content": encoded}
	}
	user := func(text string) map[string]any { return map[string]any{"role": "user", "content": text} }
	call := func(id string) []any {
		return []any{map[string]any{"type": "function_call", "call_id": id, "name": "f", "arguments": "{}"},
			map[string]any{"type": "function_call_output", "call_id": id, "output": "r"}}
	}
	turn := func(id string, masked bool) []any {
		return append([]any{user("q"), reasoning("t", masked)}, call(id)...)
	}
	said := []any{map[string]any{"role": "assistant", "content": "done"}}
	two, _ := thinking.Encode([]any{map[string]any{"type": "thinking", "thinking": "one", "signature": "a"}, map[string]any{"type": "thinking", "thinking": "two", "signature": "b"}})
	partly := map[string]any{"type": "reasoning", "summary": []any{}, "encrypted_content": thinking.WithText(two, 0, "{NAME}")}
	for name, c := range map[string]struct {
		model  string
		input  []any
		thinks bool
		blocks int
	}{
		"one block masked":    {legacy, append([]any{user("q"), partly}, call("a")...), false, 0},
		"signed":              {legacy, turn("a", false), true, 1},
		"masked":              {legacy, turn("a", true), false, 0},
		"masked, adaptive":    {adaptive, turn("a", true), true, 0},
		"masked after signed": {legacy, append(append(turn("a", false), said...), turn("b", true)...), false, 0},
		"signed after masked": {legacy, append(append(turn("a", true), said...), turn("b", false)...), true, 1},
		"masked, the result with a word of the user": {legacy, append(turn("a", true), user("more")), false, 0},
		"masked, answered, then asked again":         {legacy, append(append(turn("a", true), said...), user("more")), true, 0},
		"masked without tools":                       {legacy, append([]any{user("q"), reasoning("t", true)}, append(said, user("more"))...), true, 0},
	} {
		body, err := ToAnthropicRequest(map[string]any{"input": c.input, "reasoning": map[string]any{"effort": "low"},
			"tools": []any{map[string]any{"type": "function", "name": "f", "parameters": map[string]any{"type": "object"}}}}, c.model, translate.RequestOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := pytext.Dumps(body["messages"]); (body["thinking"] != nil) != c.thinks || strings.Count(got, `"type": "thinking"`) != c.blocks || strings.Contains(got, "{NAME}") {
			t.Errorf("%s: thinking %v, messages %s", name, body["thinking"], got)
		}
	}
	for model, thinks := range map[string]bool{"us.anthropic." + legacy + "-20251001-v1:0": false, "openai.gpt-oss-120b-1:0": true} {
		for field, effort := range map[string]any{"reasoning": map[string]any{"effort": "low"}, "reasoning_effort": "low"} {
			for _, masked := range []bool{true, false} {
				_, chat, err := ToChatRequest(map[string]any{"input": turn("a", masked), field: effort}, "bedrock", model)
				if want := thinks || !masked; err != nil || (chat["reasoning_effort"] != nil) != want {
					t.Errorf("%s with %s, masked %v: reasoning_effort %v, %v", model, field, masked, chat["reasoning_effort"], err)
				}
			}
		}
	}
}

// test_encoded_thinking_blocks_decode_back_to_the_verifiable_blocks_only and
// test_decoding_keeps_the_verifiable_blocks_of_a_mixed_array_and_skips_the_rest.
func TestRbThinkingBlockEncoding(t *testing.T) {
	signed := map[string]any{"type": "thinking", "thinking": "Paris first.", "signature": "sig-paris"}
	unsigned := map[string]any{"type": "thinking", "thinking": "never signed"}
	redacted := map[string]any{"type": "redacted_thinking", "data": "opaque"}
	verifiable := `[{"type": "thinking", "thinking": "Paris first.", "signature": "sig-paris"}, {"type": "redacted_thinking", "data": "opaque"}]`

	encoded, ok := thinking.Encode([]any{signed, unsigned, redacted})
	if !ok {
		t.Fatal("nothing encoded")
	}
	testEqualJSON(t, thinking.Decode(encoded), verifiable)
	if _, ok := thinking.Encode([]any{unsigned}); ok {
		t.Error("an unsigned block alone was encoded")
	}
	for _, opaque := range []string{
		"gAAAAABo-opaque-provider-blob",
		pytext.Dumps(signed),
		`[{"type": "text", "text": "not thinking"}]`,
		`["only", "strings", 3]`,
		pytext.Dumps([]any{unsigned}),
	} {
		if got := thinking.Decode(opaque); got != nil {
			t.Errorf("thinking.Decode(%q) = %v, want nil", opaque, got)
		}
	}
	mixed := pytext.Dumps([]any{signed, "a stray string", int64(7), nil, unsigned, map[string]any{"type": "thinking"}, redacted})
	testEqualJSON(t, thinking.Decode(mixed), verifiable)
}

// A Claude response with signed thinking comes back as a reasoning item whose encrypted_content
// replays the blocks, followed by the assistant message.
func TestRbResponseShape(t *testing.T) {
	testFixIDs(t)
	out := testResponse(t, `{"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-sonnet-4-5",
		"stop_reason": "end_turn", "usage": {"input_tokens": 10, "output_tokens": 20,
		"output_tokens_details": {"thinking_tokens": 5}},
		"content": [{"type": "thinking", "thinking": "Hmm.", "signature": "s1"}, {"type": "text", "text": "Hi!"}]}`,
		`{"input": "Hello", "instructions": "Be brief.", "temperature": 0.5, "metadata": {"k": "v"}}`)
	testEqualJSON(t, out, `{
		"id": "msg_1", "created_at": 1700000000, "model": "claude-sonnet-5-5", "object": "response", "error": null,
		"incomplete_details": null, "instructions": "Be brief.", "metadata": {"k": "v"},
		"output": [
			{"type": "reasoning", "id": "rs_uuid-1", "status": "completed", "role": "assistant",
			 "content": [{"type": "output_text", "text": "Hmm.", "annotations": []}],
			 "encrypted_content": "[{\"type\":\"thinking\",\"thinking\":\"Hmm.\",\"signature\":\"s1\"}]"},
			{"type": "message", "id": "msg_uuid-2", "status": "completed", "role": "assistant",
			 "content": [{"type": "output_text", "text": "Hi!", "annotations": []}]}],
		"parallel_tool_calls": false, "temperature": 0.5, "tool_choice": "auto", "tools": [], "top_p": null,
		"max_output_tokens": null, "previous_response_id": null, "reasoning": null, "status": "completed",
		"text": {}, "truncation": null, "user": null, "store": null,
		"usage": {"input_tokens": 10, "output_tokens": 20, "total_tokens": 30,
			"input_tokens_details": {"cached_tokens": 0, "text_tokens": 10, "cache_write_tokens": 0},
			"output_tokens_details": {"reasoning_tokens": 5, "text_tokens": 15}}}`)
}

// A basic request: instructions become the system prompt, max_output_tokens becomes max_tokens and
// the input string becomes one user turn.
func TestRbRequestShape(t *testing.T) {
	body := testRequest(t, `{"model": "x", "input": "Hello", "instructions": "Be brief.", "max_output_tokens": 100,
		"temperature": 0.2, "metadata": {"k": "v"}, "store": true}`, "claude-sonnet-4-5")
	testEqualJSON(t, body, `{"model": "claude-sonnet-4-5", "max_tokens": 100, "temperature": 0.2,
		"system": [{"type": "text", "text": "Be brief."}],
		"messages": [{"role": "user", "content": [{"type": "text", "text": "Hello"}]}]}`)
}

// The caller's request and response bodies are never modified.
func TestRbInputsAreNotMutated(t *testing.T) {
	testFixIDs(t)
	req := `{"input": [{"role": "user", "content": "Weather?"},
		{"type": "function_call", "call_id": "c1", "name": "get/weather", "arguments": "{\"city\": \"Paris\"}"},
		{"type": "function_call_output", "call_id": "c1", "output": "sunny"}],
		"tools": [{"type": "function", "name": "get/weather", "parameters": {"type": "object", "properties": {"city": {"type": "string"}}}}],
		"reasoning": {"effort": "low"}, "text": {"format": {"type": "json_schema", "name": "w", "schema": {"type": "object", "properties": {"a": {"type": "string"}}}}}}`
	resp := `{"id": "msg_1", "model": "claude-sonnet-4-5", "stop_reason": "end_turn", "usage": {"input_tokens": 1, "output_tokens": 1},
		"content": [{"type": "text", "text": "{\"a\": \"b\"}"}]}`
	body, response := testDecode(t, req), testDecode(t, resp)
	before, beforeResp := testCanonical(t, body), testCanonical(t, response)
	if _, err := ToAnthropicRequest(body, "claude-sonnet-4-5", translate.RequestOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := ToResponsesResponse(response, body, "m"); err != nil {
		t.Fatal(err)
	}
	if after := testCanonical(t, body); after != before {
		t.Errorf("request mutated:\n%s\n%s", before, after)
	}
	if after := testCanonical(t, response); after != beforeResp {
		t.Errorf("response mutated:\n%s\n%s", beforeResp, after)
	}
}

// Session-backed features are not ported and are rejected with a 400.
func TestRbExcludedFeatures(t *testing.T) {
	_, err := ToAnthropicRequest(testDecode(t, `{"input": "Hi", "previous_response_id": "resp_1"}`), testModel, translate.RequestOptions{})
	testBadRequest(t, err, "previous_response_id")
	_, err = ToAnthropicRequest(testDecode(t, `{"input": "Hi", "context_management": [{"type": "compaction"}]}`), testModel, translate.RequestOptions{})
	testBadRequest(t, err, "context_management")
}
