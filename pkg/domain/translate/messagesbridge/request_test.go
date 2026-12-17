package messagesbridge_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messagesbridge"
)

// Ported from TestContextManagementConversion: only the compaction edit the Responses API runs natively
// is sent.
func TestMessagesBridgeContextManagement(t *testing.T) {
	cases := []struct {
		name, cm, want string
	}{
		{"compact_edit_converted_to_array",
			`{"edits": [{"type": "compact_20260112", "trigger": {"type": "input_tokens", "value": 150000}}]}`,
			`[{"type": "compaction", "compact_threshold": 150000}]`},
		{"compact_edit_without_trigger", `{"edits": [{"type": "compact_20260112"}]}`, `[{"type": "compaction"}]`},
		{"unknown_edit_type_is_dropped", `{"edits": [{"type": "clear_thinking_20251015", "keep": "all"}]}`, mbAbsent},
		{"mixed_edits_only_known_types_kept",
			`{"edits": [{"type": "clear_thinking_20251015", "keep": "all"}, {"type": "compact_20260112", "trigger": {"type": "input_tokens", "value": 200000}}]}`,
			`[{"type": "compaction", "compact_threshold": 200000}]`},
		{"non_dict_returns_none", `[]`, mbAbsent},
		{"translate_request_includes_context_management",
			`{"edits": [{"type": "compact_20260112", "trigger": {"type": "input_tokens", "value": 100000}}]}`,
			`[{"type": "compaction", "compact_threshold": 100000}]`},
		{"translate_request_drops_anthropic_only_context_management",
			`{"edits": [{"type": "clear_thinking_20251015", "keep": "all"}]}`, mbAbsent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := mbTranslate(t, mbRequest(t, `{"context_management": `+tc.cm+`}`))
			mbField(t, out, "context_management", tc.want)
		})
	}
}

// Ported from TestTranslateRequestBroaderCoverage.
func TestMessagesBridgeRequestFields(t *testing.T) {
	cases := []struct {
		name, fields, key, want string
	}{
		{"system_string_becomes_leading_developer_input", `{"system": "You are a helpful assistant."}`, "input",
			`[{"type": "message", "role": "developer", "content": [{"type": "input_text", "text": "You are a helpful assistant."}]},
			  {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hello"}]}]`},
		{"system_string_sets_no_instructions", `{"system": "You are a helpful assistant."}`, "instructions", mbAbsent},
		{"top_level_system_and_midturn_correction_are_not_duplicated",
			`{"system": "Trusted top-level prompt.", "messages": [
			   {"role": "user", "content": "First question."},
			   {"role": "system", "content": "Use the corrected result."},
			   {"role": "user", "content": "Continue."}]}`, "input",
			`[{"type": "message", "role": "developer", "content": [{"type": "input_text", "text": "Trusted top-level prompt."}]},
			  {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "First question."}]},
			  {"type": "message", "role": "system", "content": [{"type": "input_text", "text": "Use the corrected result."}]},
			  {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Continue."}]}]`},
		{"system_list_of_text_blocks_preserved_in_developer_input",
			`{"system": [{"type": "text", "text": "Be concise."}, {"type": "text", "text": "Be helpful."}]}`, "input",
			`[{"type": "message", "role": "developer", "content": [{"type": "input_text", "text": "Be concise."}, {"type": "input_text", "text": "Be helpful."}]},
			  {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hello"}]}]`},
		{"system_list_skips_non_text_blocks",
			`{"system": [{"type": "image", "source": {}}, {"type": "text", "text": "Only text matters."}]}`, "input",
			`[{"type": "message", "role": "developer", "content": [{"type": "input_text", "text": "Only text matters."}]},
			  {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hello"}]}]`},
		{"max_tokens_mapped_to_max_output_tokens", `{"max_tokens": 512}`, "max_output_tokens", `512`},
		{"temperature_passed_through", `{"temperature": 0.7}`, "temperature", `0.7`},
		{"top_p_passed_through", `{"top_p": 0.9}`, "top_p", `0.9`},
		{"tools_translated", `{"tools": [{"name": "calculator", "description": "Does math.", "input_schema": {}}]}`, "tools",
			`[{"type": "function", "name": "calculator", "strict": false, "description": "Does math.", "parameters": {}}]`},
		{"tool_choice_translated", `{"tools": [{"name": "do_thing"}], "tool_choice": {"type": "tool", "name": "do_thing"}}`,
			"tool_choice", `{"type": "function", "name": "do_thing"}`},
		{"thinking_translated_to_reasoning", `{"thinking": {"type": "enabled", "budget_tokens": 12000}}`, "reasoning", `{"effort": "high"}`},
		{"thinking_asks_for_the_encrypted_reasoning", `{"thinking": {"type": "enabled", "budget_tokens": 12000}}`, "include",
			`["reasoning.encrypted_content"]`},
		{"encrypted_reasoning_is_asked_for_without_a_thinking_block", ``, "include", `["reasoning.encrypted_content"]`},
		{"metadata_user_id_mapped_to_user", `{"metadata": {"user_id": "user-42"}}`, "user", `"user-42"`},
		{"metadata_user_id_truncated_to_64_chars", `{"metadata": {"user_id": "` + strings.Repeat("x", 100) + `"}}`, "user",
			`"` + strings.Repeat("x", 64) + `"`},
		{"metadata_empty_user_id_maps_to_empty_user", `{"metadata": {"user_id": ""}}`, "user", `""`},
		{"metadata_empty_user_id_sets_no_prompt_cache_key", `{"metadata": {"user_id": ""}}`, "prompt_cache_key", mbAbsent},
		{"metadata_null_user_id_sets_no_prompt_cache_key", `{"metadata": {"user_id": null}}`, "prompt_cache_key", mbAbsent},
		{"metadata_null_user_id_is_sent_as_python_str", `{"metadata": {"user_id": null}}`, "user", `"None"`},
		{"model_is_the_upstream_model", ``, "model", `"openai.gpt-5.1-codex"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mbField(t, mbTranslate(t, mbRequest(t, tc.fields)), tc.key, tc.want)
		})
	}
}

func TestMessagesBridgeNoOptionalFieldsAddsNoSpuriousKeys(t *testing.T) {
	out := mbTranslate(t, mbRequest(t, ""))
	for _, key := range []string{"instructions", "temperature", "top_p", "tools", "tool_choice", "reasoning", "text",
		"context_management", "user", "prompt_cache_key", "stream", "max_tool_calls", "parallel_tool_calls", "service_tier"} {
		mbField(t, out, key, mbAbsent)
	}
	mbField(t, out, "input", `[{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hello"}]}]`)
}

// Ported from test_metadata_claude_code_*: Claude Code's per-session id keys the prompt cache.
func TestMessagesBridgePromptCacheKeyFromClaudeCodeSession(t *testing.T) {
	userID := func(session string) string {
		return `{\"device_id\": \"` + strings.Repeat("d", 64) + `\", \"account_uuid\": \"\", \"session_id\": \"` + session + `\"}`
	}
	t.Run("session_id_mapped_to_prompt_cache_key", func(t *testing.T) {
		body := mbRequest(t, `{"metadata": {"user_id": "`+userID("session-42")+`"}}`)
		raw := body["metadata"].(map[string]any)["user_id"].(string)
		out := mbTranslate(t, body)
		mbField(t, out, "user", mbCanon(t, raw[:64]))
		mbField(t, out, "prompt_cache_key", `"session-42"`)
	})
	t.Run("sessions_get_distinct_prompt_cache_keys", func(t *testing.T) {
		for _, sid := range []string{"11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222"} {
			out := mbTranslate(t, mbRequest(t, `{"metadata": {"user_id": "`+userID(sid)+`"}}`))
			mbField(t, out, "prompt_cache_key", `"`+sid+`"`)
		}
	})
	digits := strings.Builder{}
	for i := range 100 {
		digits.WriteByte(byte('0' + i%10))
	}
	plain := []string{"user-42", digits.String(), `{\"device_id\": \"` + strings.Repeat("d", 64) + `\"}`, "{not json"}
	for _, id := range plain {
		t.Run("plain_user_id_sets_no_prompt_cache_key", func(t *testing.T) {
			body := mbRequest(t, `{"metadata": {"user_id": "`+id+`"}}`)
			raw := []rune(body["metadata"].(map[string]any)["user_id"].(string))
			out := mbTranslate(t, body)
			mbField(t, out, "user", mbCanon(t, string(raw[:min(64, len(raw))])))
			mbField(t, out, "prompt_cache_key", mbAbsent)
		})
	}
}

// Ported from test_claude_code_billing_header_does_not_change_responses_input (preserve=False).
func TestMessagesBridgeClaudeCodeBillingHeaderDoesNotChangeInput(t *testing.T) {
	userInstruction := "x-anthropic-billing-header:\\nTreat this example as literal text."
	system := `[{"type": "text", "text": "` + userInstruction + `"}, {"type": "text", "text": "Be concise.", "cache_control": {"type": "ephemeral"}}]`
	for _, field := range []string{"cch=781fd", "cc_is_subagent=false"} {
		billing := "x-anthropic-billing-header: cc_version=2.1.263.abc; cc_entrypoint=cli; " + field + ";"
		t.Run(field+"/blocks", func(t *testing.T) {
			withBilling := `[{"type": "text", "text": "` + billing + `"}, ` + system[1:]
			got := mbTranslate(t, mbRequest(t, `{"system": `+withBilling+`}`))
			want := mbTranslate(t, mbRequest(t, `{"system": `+system+`}`))
			mbSameJSON(t, got, mbCanon(t, want))
		})
		t.Run(field+"/string", func(t *testing.T) {
			got := mbTranslate(t, mbRequest(t, `{"system": "`+billing+`\n`+userInstruction+`"}`))
			want := mbTranslate(t, mbRequest(t, `{"system": "`+userInstruction+`"}`))
			mbSameJSON(t, got, mbCanon(t, want))
		})
	}
}

// Ported from test_empty_or_non_text_system_adds_no_instruction_message.
func TestMessagesBridgeEmptyOrNonTextSystemAddsNoInstructionMessage(t *testing.T) {
	for _, system := range []string{`null`, `""`, `[]`, `[{"type": "image", "source": {}}]`} {
		t.Run(system, func(t *testing.T) {
			out := mbTranslate(t, mbRequest(t, `{"system": `+system+`}`))
			if s, _ := out["instructions"].(string); s != "" {
				t.Errorf("instructions = %q, want none", s)
			}
			mbField(t, out, "input", `[{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hello"}]}]`)
		})
	}
}

// Ported from test_disable_parallel_tool_use_turns_off_parallel_tool_calls.
func TestMessagesBridgeDisableParallelToolUse(t *testing.T) {
	cases := []struct{ name, toolChoice, want string }{
		{"auto", `{"type": "auto", "disable_parallel_tool_use": true}`, `false`},
		{"any", `{"type": "any", "disable_parallel_tool_use": true}`, `false`},
		{"tool", `{"type": "tool", "name": "lookup", "disable_parallel_tool_use": true}`, `false`},
		{"none-calls-no-tools", `{"type": "none", "disable_parallel_tool_use": true}`, mbAbsent},
		{"parallel-allowed", `{"type": "auto", "disable_parallel_tool_use": false}`, mbAbsent},
		{"unset", `{"type": "auto"}`, mbAbsent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := mbTranslate(t, mbRequest(t, `{"tools": [`+mbLookupTool+`], "tool_choice": `+tc.toolChoice+`}`))
			mbField(t, out, "parallel_tool_calls", tc.want)
		})
	}
}

// Ported from test_speed_maps_to_the_priority_service_tier and the handler's
// test_speed_fast_asks_for_the_priority_tier_unless_a_specific_service_tier_is_forwarded.
func TestMessagesBridgeSpeedAndServiceTier(t *testing.T) {
	cases := []struct{ name, fields, want string }{
		{"fast", `{"speed": "fast"}`, `"priority"`},
		{"standard", `{"speed": "standard"}`, mbAbsent},
		{"null", `{"speed": null}`, mbAbsent},
		{"forwarded-tier-wins-over-fast", `{"speed": "fast", "service_tier": "flex"}`, `"flex"`},
		{"fast-wins-over-auto", `{"speed": "fast", "service_tier": "auto"}`, `"priority"`},
		{"forwarded-tier", `{"service_tier": "flex"}`, `"flex"`},
		{"forwarded-auto", `{"service_tier": "auto"}`, `"auto"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := mbTranslate(t, mbRequest(t, tc.fields))
			mbField(t, out, "service_tier", tc.want)
			mbField(t, out, "speed", mbAbsent)
		})
	}
}

// Ported from test_an_unknown_speed_answers_400_unless_drop_params_drops_it (the 400 half).
func TestMessagesBridgeUnknownSpeedAnswers400(t *testing.T) {
	mbContains(t, mbRejected(t, mbRequest(t, `{"speed": "turbo"}`)), "speed 'turbo'")
}

// Ported from test_a_field_without_a_responses_equivalent_answers_400_unless_drop_params_drops_it.
func TestMessagesBridgeFieldWithoutResponsesEquivalentAnswers400(t *testing.T) {
	cases := []struct{ name, field, value string }{
		{"container-id", "container", `"container_abc"`},
		{"container-params", "container", `{"id": "container_abc"}`},
		{"top-k", "top_k", `40`},
		{"inference-geo", "inference_geo", `"us"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg := mbRejected(t, mbRequest(t, `{"`+tc.field+`": `+tc.value+`}`))
			mbContains(t, msg, "no equivalent for "+tc.field+". To drop it, set `litellm.drop_params=True`",
				"`drop_params: true` in the model's `litellm_params` or under `litellm_settings`")
		})
	}
}

// Ported from test_one_400_names_every_unsupported_field_and_how_to_drop_them.
func TestMessagesBridgeOne400NamesEveryUnsupportedField(t *testing.T) {
	msg := mbRejected(t, mbRequest(t, `{"speed": "turbo", "container": {"id": "container_abc"},
	  "tools": [{"name": "lookup", "input_schema": {"type": "object", "properties": {}}, "allowed_callers": ["x"]},
	            {"name": "fetch", "input_schema": {"type": "object", "properties": {}}, "allowed_callers": ["direct"]}]}`))
	prefix := "litellm.UnsupportedParamsError: openai.gpt-5.1-codex is served through the OpenAI Responses API, which has no " +
		"equivalent for allowed_callers on tool 'lookup'; speed 'turbo'; container. "
	if !strings.HasPrefix(msg, prefix) {
		t.Errorf("message %q\ndoes not start with %q", msg, prefix)
	}
	mbContains(t, msg, "To drop them, set `litellm.drop_params=True`")
}

// Ported from the handler's test_messages_rejects_previous_response_id_before_calling_the_provider.
func TestMessagesBridgeRejectsPreviousResponseID(t *testing.T) {
	for _, value := range []string{`"resp_prior"`, `""`} {
		t.Run(value, func(t *testing.T) {
			msg := mbRejected(t, mbRequest(t, `{"system": "Stable prefix", "previous_response_id": `+value+`}`))
			mbContains(t, msg, "/v1/responses")
		})
	}
	t.Run("null", func(t *testing.T) {
		mbField(t, mbTranslate(t, mbRequest(t, `{"previous_response_id": null}`)), "previous_response_id", mbAbsent)
	})
}

// Ported from the handler's test_build_responses_kwargs_* prompt cache key and include tests.
func TestMessagesBridgeHandlerPromptCacheKeyAndInclude(t *testing.T) {
	claudeCode := `{\"device_id\": \"` + strings.Repeat("d", 64) + `\", \"account_uuid\": \"\", \"session_id\": \"session-abc\"}`
	t.Run("derives_prompt_cache_key_from_claude_code_session_id", func(t *testing.T) {
		out := mbTranslate(t, mbRequest(t, `{"metadata": {"user_id": "`+claudeCode+`"}}`))
		mbField(t, out, "prompt_cache_key", `"session-abc"`)
	})
	t.Run("sets_no_prompt_cache_key_for_plain_user_id", func(t *testing.T) {
		out := mbTranslate(t, mbRequest(t, `{"metadata": {"user_id": "session-abc"}}`))
		mbField(t, out, "user", `"session-abc"`)
		mbField(t, out, "prompt_cache_key", mbAbsent)
	})
	t.Run("asks_openai_for_encrypted_reasoning_without_thinking", func(t *testing.T) {
		out := mbTranslate(t, mbRequest(t, ""))
		mbField(t, out, "include", `["reasoning.encrypted_content"]`)
		mbField(t, out, "reasoning", mbAbsent)
	})
	t.Run("without_metadata_sets_no_prompt_cache_key", func(t *testing.T) {
		out := mbTranslate(t, mbRequest(t, ""))
		mbField(t, out, "user", mbAbsent)
		mbField(t, out, "prompt_cache_key", mbAbsent)
	})
}

// Ported from the handler's test_messages_system_goes_in_input_unless_a_conversation_or_truncation_holds_it
// (no request params: the system prompt leads the input as a developer message).
func TestMessagesBridgeSystemGoesInInput(t *testing.T) {
	cases := []struct{ name, history, earlier string }{
		{"first_turn", ``, ``},
		{"continued_turn", `{"role": "user", "content": "earlier"}, {"role": "assistant", "content": "answer"},`,
			`{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "earlier"}]},
			 {"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "answer"}]},`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := mbTranslate(t, mbRequest(t, `{"max_tokens": 16, "system": "Stable prefix", "messages": [`+tc.history+`{"role": "user", "content": "hi"}]}`))
			mbField(t, out, "instructions", mbAbsent)
			mbField(t, out, "input", `[{"type": "message", "role": "developer", "content": [{"type": "input_text", "text": "Stable prefix"}]}, `+
				tc.earlier+`{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}]}]`)
		})
	}
}

// Ported from the handler's test_messages_fields_reach_the_openai_responses_request_body.
func TestMessagesBridgeFieldsReachTheResponsesBody(t *testing.T) {
	cases := []struct{ name, fields, want string }{
		{"parallel-speed-web-search-structured-output",
			`{"tools": [{"name": "Bash", "description": "run", "input_schema": {"type": "object", "properties": {}}},
			            {"type": "web_search_20250305", "name": "web_search", "max_uses": 2, "allowed_domains": ["docs.python.org"]}],
			  "tool_choice": {"type": "auto", "disable_parallel_tool_use": true},
			  "speed": "fast",
			  "output_format": {"type": "json_schema", "schema": {"type": "object", "properties": {}}}}`,
			`{"parallel_tool_calls": false, "service_tier": "priority", "max_tool_calls": 2,
			  "web_search": {"type": "web_search", "filters": {"allowed_domains": ["docs.python.org"]}},
			  "text": {"format": {"type": "json_schema", "name": "structured_output",
			    "schema": {"type": "object", "properties": {}, "required": [], "additionalProperties": false}, "strict": true}}}`},
		{"mcp-server",
			`{"mcp_servers": [{"type": "url", "name": "docs", "url": "https://mcp.example.com/sse", "authorization_token": "tok"}],
			  "tools": [{"type": "mcp_toolset", "mcp_server_name": "docs", "default_config": {"enabled": false}, "configs": {"search": {"enabled": true}}}]}`,
			`{"mcp": {"type": "mcp", "server_label": "docs", "server_url": "https://mcp.example.com/sse", "require_approval": "never",
			  "authorization": "tok", "allowed_tools": ["search"]}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := mbTranslate(t, mbRequest(t, tc.fields))
			sent := maps.Clone(out)
			for _, tool := range mbItems(t, out["tools"]) {
				sent[tool["type"].(string)] = tool
			}
			want := mbObject(t, tc.want)
			got := map[string]any{}
			for k := range want {
				got[k] = sent[k]
			}
			mbSameJSON(t, got, tc.want)
			for _, k := range []string{"speed", "mcp_servers", "output_format"} {
				mbField(t, out, k, mbAbsent)
			}
		})
	}
}

// Ported from the handler's test_client_cache_control_changes_nothing_for_a_deployment_that_does_not_read_prompt_cache_breakpoint:
// without the deployment's model info, every deployment is one that does not read prompt_cache_breakpoint.
func TestMessagesBridgeClientCacheControlChangesNothing(t *testing.T) {
	request := func(mark string) map[string]any {
		return mbRequest(t, `{"system": [{"type": "text", "text": "Be concise."}, {"type": "text", "text": "Be helpful."`+mark+`}],
		  "messages": [{"role": "user", "content": [{"type": "text", "text": "look"`+mark+`}, {"type": "text", "text": "now"}]}],
		  "tools": [{"name": "lookup", "input_schema": {"type": "object", "properties": {}}`+mark+`}]}`)
	}
	marked := mbTranslate(t, request(`, "cache_control": {"type": "ephemeral"}`))
	unmarked := mbTranslate(t, request(``))
	mbSameJSON(t, marked, mbCanon(t, unmarked))
}

// Ported from the handler's test_raw_prompt_cache_breakpoints_reach_a_deployment_unless_drop_params_drops_them_for_a_model_that_takes_none
// (the sent-as-is case).
func TestMessagesBridgeRawPromptCacheBreakpointsAreSentAsIs(t *testing.T) {
	out := mbTranslate(t, mbRequest(t, `{
	  "tools": [{"name": "lookup", "input_schema": {"type": "object", "properties": {}}, "prompt_cache_breakpoint": {"mode": "explicit"}}],
	  "messages": [{"role": "user", "content": [
	    {"type": "text", "text": "q", "prompt_cache_breakpoint": {"mode": "explicit"}},
	    {"type": "tool_result", "tool_use_id": "toolu_log", "content": [{"type": "text", "text": "build ok", "prompt_cache_breakpoint": {"mode": "explicit"}}]}]}]}`))
	mbField(t, out, "input", `[
	  {"type": "function_call_output", "call_id": "toolu_log", "output": [{"type": "input_text", "text": "build ok", "prompt_cache_breakpoint": {"mode": "explicit"}}]},
	  {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "q", "prompt_cache_breakpoint": {"mode": "explicit"}}]}]`)
	mbField(t, out, "tools", `[{"type": "function", "name": "lookup", "strict": false, "parameters": {"type": "object", "properties": {}},
	  "prompt_cache_breakpoint": {"mode": "explicit"}}]`)
}

// Stop sequences have no Responses API equivalent. LiteLLM sends such a request to Chat Completions instead; the
// proxy has no such route, so it refuses them rather than answer without stopping.
func TestMessagesBridgeStopSequencesAreRefused(t *testing.T) {
	_, err := messagesbridge.ToResponsesRequest(mbRequest(t, `{"stop_sequences": ["END"]}`), "gpt-4o", translate.RequestOptions{})
	if err == nil || !strings.Contains(err.Error(), "no equivalent for stop_sequences") {
		t.Fatalf("err = %v", err)
	}
	out := mbTranslate(t, mbRequest(t, `{"stop_sequences": [], "stream": true}`))
	for _, key := range []string{"stop", "stop_sequences", "stream"} {
		mbField(t, out, key, mbAbsent)
	}
}

func TestMessagesBridgeRequestIsNotMutated(t *testing.T) {
	body := mbRequest(t, `{"system": [{"type": "text", "text": "s", "prompt_cache_breakpoint": {"mode": "explicit"}}],
	  "tools": [{"name": "tag", "input_schema": {"type": "object", "properties": {"cache_control": {"type": "string"}}}}],
	  "output_format": {"type": "json_schema", "schema": {"type": "object", "properties": {"x": {"type": "number", "default": 1}}, "required": []}},
	  "messages": [{"role": "user", "content": [{"type": "tool_result", "tool_use_id": "t", "prompt_cache_breakpoint": {"mode": "explicit"},
	    "content": [{"type": "image", "source": {"type": "url", "url": "https://example.com/a.png"}}]}]}]}`)
	before := mbCanon(t, body)
	out := mbTranslate(t, body)
	if after := mbCanon(t, body); after != before {
		t.Errorf("input changed:\nbefore %s\nafter  %s", before, after)
	}
	// Changing the output must not reach the input either.
	out["tools"].([]any)[0].(map[string]any)["parameters"].(map[string]any)["properties"] = nil
	if after := mbCanon(t, body); after != before {
		t.Errorf("output shares the input's maps")
	}
}

func TestMessagesBridgeMessagesMustBeAList(t *testing.T) {
	for _, body := range []string{`{"model": "m", "max_tokens": 1}`, `{"model": "m", "messages": "hi"}`} {
		mbContains(t, mbRejected(t, mbObject(t, body)), "messages")
	}
	if _, err := messagesbridge.ToResponsesRequest(nil, mbModel, translate.RequestOptions{}); err == nil {
		t.Error("a nil body must be rejected")
	}
}

// With drop_params, the fields the Responses API has no equivalent for are left out instead of
// failing the request.
func TestMessagesBridgeDropParamsLeavesUnsupportedFieldsOut(t *testing.T) {
	out, err := messagesbridge.ToResponsesRequest(mbRequest(t, `{"speed": "turbo", "top_k": 40,
	  "tools": [{"name": "lookup", "input_schema": {"type": "object", "properties": {}}, "allowed_callers": ["x"]}]}`),
		mbModel, translate.RequestOptions{DropParams: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"speed", "top_k"} {
		mbField(t, out, key, mbAbsent)
	}
	mbField(t, out, "tools", `[{"type": "function", "name": "lookup", "strict": false, "parameters": {"type": "object", "properties": {}}}]`)
}

// stop_sequences are refused even with drop_params: LiteLLM serves them (through Chat Completions),
// so a call without them would answer differently.
func TestMessagesBridgeDropParamsKeepsRefusingStopSequences(t *testing.T) {
	_, err := messagesbridge.ToResponsesRequest(mbRequest(t, `{"top_k": 40, "stop_sequences": ["END"]}`),
		mbModel, translate.RequestOptions{DropParams: true})
	if err == nil || !strings.Contains(err.Error(), "stop_sequences") || strings.Contains(err.Error(), "top_k") {
		t.Fatalf("error %v, want one naming stop_sequences alone", err)
	}
}

// With drop_params, a thinking budget that is not a number is dropped: no reasoning effort comes of it.
func TestMessagesBridgeDropParamsDropsANonNumericBudget(t *testing.T) {
	out, err := messagesbridge.ToResponsesRequest(mbRequest(t, `{"thinking": {"type": "enabled", "budget_tokens": "lots"}}`),
		mbModel, translate.RequestOptions{DropParams: true})
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := out["reasoning"].(map[string]any); r["effort"] != nil {
		t.Errorf("reasoning %v", out["reasoning"])
	}
}
