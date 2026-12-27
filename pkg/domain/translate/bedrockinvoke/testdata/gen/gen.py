"""Golden generator for pkg/domain/translate/bedrockinvoke.

Runs inside LiteLLM's official container image only (see gen.sh), offline: each case goes
through litellm.anthropic_messages to a fake Bedrock runtime served on the loopback interface
of the container, so the goldens are what the image sends to InvokeModel and what it gives
back to the client, whichever of its engines (Python or Rust) serves the call.

    gen.py goldens       -> testdata/golden.json
    gen.py capabilities  -> capabilities_gen.go
"""

import asyncio
import base64
import binascii
import http.server
import json
import struct
import sys
import threading

S45 = "us.anthropic.claude-sonnet-4-5-20250929-v1:0"
H3 = "anthropic.claude-3-haiku-20240307-v1:0"
S37 = "us.anthropic.claude-3-7-sonnet-20250219-v1:0"
S4 = "anthropic.claude-sonnet-4-20250514-v1:0"
O45 = "global.anthropic.claude-opus-4-5-20251101-v1:0"
O46 = "us.anthropic.claude-opus-4-6-v1"
S46 = "global.anthropic.claude-sonnet-4-6"
O47 = "eu.anthropic.claude-opus-4-7"
O48 = "anthropic.claude-opus-4-8"
F5 = "anthropic.claude-fable-5"
H45 = "anthropic.claude-haiku-4-5-20251001-v1:0"
PROFILE_ARN = "arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abc123"
CLAUDE_ARN = "arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-sonnet-4-5-20250929-v1:0"
FUTURE = "us.anthropic.claude-opus-9-1-v1:0"

HI = [{"role": "user", "content": "hi"}]
SCHEMA = {
    "type": "object",
    "properties": {"name": {"type": "string", "minLength": 1}, "age": {"type": "integer", "minimum": 0}},
    "required": ["name", "age"],
    "additionalProperties": False,
}
TOOL = {"name": "get_weather", "description": "Weather of a city",
        "input_schema": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]}}


def req(name, model=S45, header=None, **body):
    body.setdefault("max_tokens", 4096)
    body.setdefault("messages", HI)
    return {"name": name, "model": model, "header": header, "body": body}


REQUESTS = [
    req("plain_text"),
    req("plain_text_stream", stream=True),
    req("all_fields", temperature=0.5, top_k=5, top_p=0.9, stop_sequences=["END"], metadata={"user_id": "u-1"},
        tool_choice={"type": "any"}, tools=[TOOL], anthropic_version="bedrock-2099-01-01"),
    req("field_service_tier", service_tier="auto"),
    req("field_inference_geo", inference_geo="us"),
    req("field_container", container="c"),
    req("field_unknown", unknown_field=1, another={"a": 1}),
    req("field_speed", speed="fast"),
    req("field_mcp_servers_empty", mcp_servers=[]),
    req("sampling_temperature_on_opus_4_7", model=O47, temperature=0.5),
    req("sampling_temperature_one_on_opus_4_7", model=O47, temperature=1),
    req("sampling_top_k_on_fable", model=F5, top_k=5),
    req("sampling_top_p_on_opus_4_8", model=O48, top_p=0.9),
    req("system_cache_scope_ttl",
        system=[{"type": "text", "text": "s", "cache_control": {"type": "ephemeral", "scope": "global", "ttl": "1h"}}],
        messages=[{"role": "user", "content": [
            {"type": "text", "text": "hi", "cache_control": {"type": "ephemeral", "scope": "global", "ttl": "5m"}}]}],
        tools=[dict(TOOL, cache_control={"type": "ephemeral", "scope": "global", "ttl": "1h"})]),
    req("system_string", system="be brief"),
    req("system_billing_header_stripped", system=[
        {"type": "text", "text": "x-anthropic-billing-header: cc_version=2.1.0; cc_entrypoint=cli;"},
        {"type": "text", "text": "You are Claude Code."}]),
    req("system_billing_header_only", system="x-anthropic-billing-header: cc_version=2.1.0;"),
    req("system_leading_message_hoisted", system="top", messages=[
        {"role": "system", "content": "first"}, {"role": "system", "content": [{"type": "text", "text": "second"}]},
        {"role": "user", "content": "hi"}]),
    req("system_mid_conversation_converted", messages=[
        {"role": "user", "content": "hi"}, {"role": "assistant", "content": "hello"},
        {"role": "system", "content": "reminder"}, {"role": "user", "content": "go on"}]),
    req("system_mid_conversation_after_tool_result", messages=[
        {"role": "user", "content": "hi"},
        {"role": "assistant", "content": [{"type": "tool_use", "id": "toolu_1", "name": "get_weather", "input": {"city": "Tokyo"}}]},
        {"role": "system", "content": "reminder"},
        {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_1", "content": "sunny"}, {"type": "text", "text": "and?"}]}],
        tools=[TOOL]),
    req("system_mid_conversation_kept", model=O48, messages=[
        {"role": "user", "content": "hi"}, {"role": "assistant", "content": "hello"},
        {"role": "system", "content": "reminder"}, {"role": "user", "content": "go on"}]),
    # betas
    req("beta_header_mapping", header="context-1m-2025-08-07, files-api-2025-04-14,no-such-beta,advanced-tool-use-2025-11-20,"
        "interleaved-thinking-2025-05-14,effort-2025-11-24,token-efficient-tools-2025-02-19,computer-use-2025-01-24,"
        "fine-grained-tool-streaming-2025-05-14,inline-tools-2026-09-15,thinking-display-updates-2026-08-18"),
    req("beta_header_json_array", header='["context-1m-2025-08-07", "prompt-caching-scope-2026-01-05", "server-side-fallback-2026-06-01"]'),
    req("beta_header_per_turn_control", header="per-turn-control-2026-07-01,mid-conversation-output-config-2026-07-01"),
    req("beta_header_per_turn_control_old_model", model=H3, header="per-turn-control-2026-07-01"),
    req("beta_header_compact", header="compact-2026-01-12,compact-2026-09-04,context-management-2025-06-27"),
    # context management
    req("context_management_claude_code", max_tokens=64000, header="context-1m-2025-08-07,foo",
        context_management={"edits": [{"type": "clear_thinking_20251015", "keep": "all"}, {"type": "clear_tool_uses_20250919"}]},
        system=[{"type": "text", "text": "s", "cache_control": {"type": "ephemeral", "scope": "global", "ttl": "1h"}}],
        tools=[dict(TOOL, eager_input_streaming=True)]),
    req("context_management_clear_thinking_only", context_management={"edits": [{"type": "clear_thinking_20251015", "keep": "all"}]}),
    req("context_management_clear_thinking_small_max_tokens", max_tokens=1024,
        context_management={"edits": [{"type": "clear_thinking_20251015", "keep": "all"}]}),
    req("context_management_clear_thinking_with_thinking", thinking={"type": "enabled", "budget_tokens": 2048},
        context_management={"edits": [{"type": "clear_thinking_20251015", "keep": "all"}]}),
    req("context_management_clear_thinking_disabled_thinking", thinking={"type": "disabled"},
        context_management={"edits": [{"type": "clear_thinking_20251015", "keep": "all"}]}),
    req("context_management_clear_thinking_old_model", model=H3,
        context_management={"edits": [{"type": "clear_thinking_20251015", "keep": "all"}]}),
    req("context_management_clear_thinking_adaptive_model", model=O47,
        context_management={"edits": [{"type": "clear_thinking_20251015", "keep": "all"}]}),
    req("context_management_clear_thinking_adaptive_model_enabled", model=O47, thinking={"type": "enabled", "budget_tokens": 9000},
        context_management={"edits": [{"type": "clear_thinking_20251015", "keep": "all"}]}),
    req("context_management_clear_thinking_opus_4_6", model=O46,
        context_management={"edits": [{"type": "clear_thinking_20251015", "keep": "all"}]}),
    req("context_management_clear_tool_uses", context_management={"edits": [
        {"type": "clear_tool_uses_20250919", "trigger": {"type": "input_tokens", "value": 30000}, "keep": {"type": "tool_uses", "value": 3}}]}),
    req("context_management_compact", context_management={"edits": [{"type": "compact_20260112", "trigger": {"type": "input_tokens", "value": 150000}}]}),
    req("context_management_unknown_edit", context_management={"edits": [{"type": "something_else_20990101"}]}),
    req("context_management_no_edits", context_management={"foo": 1}),
    req("context_management_openai_list", context_management=[{"type": "compaction", "compact_threshold": 200000}]),
    # compaction
    req("compaction", compaction={"trigger": {"type": "input_tokens", "value": 100000}}),
    req("compaction_opus_4_7", model=O47, compaction={"trigger": {"type": "input_tokens", "value": 100000}}),
    req("compaction_old_model", model=H3, compaction={"trigger": {"type": "input_tokens", "value": 100000}}),
    req("compaction_not_an_object", compaction=True),
    req("compaction_signed_block", messages=[
        {"role": "user", "content": "hi"},
        {"role": "assistant", "content": [{"type": "compaction", "content": "summary", "signature": "sig"}]},
        {"role": "user", "content": "go on"}]),
    # safeguards
    req("safeguards", safeguards={"dangerous_tool_use": {"action": "block"}}),
    req("safeguards_with_header", header="dangerous-tool-use-2026-09-03", safeguards={"dangerous_tool_use": {"action": "block"}}),
    req("dangerous_tool_use_without_safeguards", header="dangerous-tool-use-2026-09-03,context-1m-2025-08-07"),
    # tools
    req("tools_plain", tools=[TOOL], tool_choice={"type": "auto"}),
    req("tools_custom_defer_loading", tools=[dict(TOOL, custom={"defer_loading": True}),
                                             dict(TOOL, name="t2", custom={"defer_loading": True}, defer_loading=False),
                                             dict(TOOL, name="t3", custom={"other": 1})]),
    req("tools_defer_loading", tools=[dict(TOOL, defer_loading=True)]),
    req("tools_eager_input_streaming", tools=[dict(TOOL, eager_input_streaming=True), dict(TOOL, name="t2", eager_input_streaming=False)]),
    req("tools_input_schema_custom_type", tools=[{"name": "c", "input_schema": {"type": "custom", "properties": {
        "a": {"type": "custom"}, "b": {"type": "array", "items": {"type": "custom"}}}}}]),
    req("tools_unnamed", tools=[{"input_schema": {"type": "object"}}, {"name": "  ", "input_schema": {"type": "object"}},
                                {"type": "custom", "input_schema": {"type": "object"}}]),
    req("tools_tool_search", tools=[{"type": "tool_search_tool_regex_20251119", "name": "tool_search_tool_regex"},
                                    dict(TOOL, defer_loading=True)]),
    req("tools_tool_search_bm25_haiku_4_5", model=H45, tools=[{"type": "tool_search_tool_bm25_20251119", "name": "tool_search_tool_bm25"},
                                                               dict(TOOL, defer_loading=True)]),
    req("tools_tool_search_old_model", model=S4, tools=[{"type": "tool_search_tool_regex_20251119", "name": "tool_search_tool_regex"}]),
    req("tools_tool_search_with_input_examples", tools=[{"type": "tool_search_tool_regex_20251119", "name": "tool_search_tool_regex"},
                                                        dict(TOOL, input_examples=[{"city": "Tokyo"}])]),
    req("tools_tool_search_with_allowed_callers", tools=[{"type": "tool_search_tool_regex_20251119", "name": "tool_search_tool_regex"},
                                                         dict(TOOL, allowed_callers=["code_execution_20250825"])]),
    req("tools_input_examples", tools=[dict(TOOL, input_examples=[{"city": "Tokyo"}])]),
    req("tools_computer_use_20250124", tools=[{"type": "computer_20250124", "name": "computer", "display_width_px": 1024, "display_height_px": 768}]),
    req("tools_computer_use_20251124", model=O45, tools=[{"type": "computer_20251124", "name": "computer", "display_width_px": 1024, "display_height_px": 768}]),
    req("tools_computer_use_20241022", model=S37, tools=[{"type": "computer_20241022", "name": "computer", "display_width_px": 1024, "display_height_px": 768}]),
    req("tools_bash_text_editor", tools=[{"type": "bash_20250124", "name": "bash"}, {"type": "text_editor_20250728", "name": "str_replace_based_edit_tool"}]),
    req("tools_web_search_rejected", tools=[{"type": "web_search_20250305", "name": "web_search", "max_uses": 3}]),
    req("tools_web_fetch", tools=[{"type": "web_fetch_20250910", "name": "web_fetch"}]),
    req("tools_mcp_servers", mcp_servers=[{"type": "url", "url": "https://example.com/mcp", "name": "ex"}]),
    req("mid_conversation_tool_change", messages=[
        {"role": "user", "content": "hi"}, {"role": "assistant", "content": "hello"},
        {"role": "system", "content": [{"type": "tool_addition", "tool": {"type": "tool_reference", "tool_name": "get_weather"}}]},
        {"role": "user", "content": "go"}], tools=[dict(TOOL, defer_loading=True)]),
    req("mid_conversation_output_config", messages=[
        {"role": "user", "content": "hi"}, {"role": "assistant", "content": "hello"},
        {"role": "user", "content": "go", "output_config": {"effort": "low"}}]),
    # structured output
    req("output_format_native", output_format={"type": "json_schema", "schema": SCHEMA}),
    req("output_format_inline", model=H3, output_format={"type": "json_schema", "schema": SCHEMA}),
    req("output_format_inline_content_list", model=H3, output_format={"type": "json_schema", "schema": SCHEMA},
        messages=[{"role": "user", "content": [{"type": "text", "text": "who?"}]}, {"role": "assistant", "content": "x"}]),
    req("output_format_opus_4_7", model=O47, output_format={"type": "json_schema", "schema": SCHEMA}),
    req("output_config_format_native", output_config={"format": {"type": "json_schema", "schema": SCHEMA}}),
    req("output_config_format_and_effort_opus_4_5", model=O45, output_config={"format": {"type": "json_schema", "schema": SCHEMA}, "effort": "max"}),
    req("output_config_format_inline_keeps_effort", model=O47, output_config={"format": {"type": "json_schema", "schema": SCHEMA}, "effort": "high"}),
    req("output_format_and_output_config_format", output_format={"type": "json_schema", "schema": SCHEMA},
        output_config={"format": {"type": "json_schema", "schema": {"type": "object", "properties": {}, "additionalProperties": False}}}),
    req("output_format_open_object", output_format={"type": "json_schema", "schema": {"type": "object", "properties": {"a": {"type": "string"}}}}),
    req("output_format_without_schema", output_format={"type": "json_schema"}),
    req("output_config_effort_sonnet_4_5", output_config={"effort": "high"}),
    req("output_config_effort_haiku_3", model=H3, output_config={"effort": "high"}),
    req("output_config_effort_opus_4_5_xhigh", model=O45, output_config={"effort": "xhigh"}),
    req("output_config_effort_opus_4_5_low", model=O45, output_config={"effort": "low"}),
    req("output_config_effort_opus_4_6_xhigh", model=O46, output_config={"effort": "xhigh"}),
    req("output_config_effort_opus_4_7_max", model=O47, output_config={"effort": "max"}),
    req("output_config_effort_sonnet_4_6_xhigh", model=S46, output_config={"effort": "xhigh"}),
    # thinking
    req("thinking_enabled", thinking={"type": "enabled", "budget_tokens": 2048}),
    req("thinking_enabled_temperature", thinking={"type": "enabled", "budget_tokens": 2048}, temperature=0.2),
    req("thinking_adaptive_on_sonnet_4_5", thinking={"type": "adaptive"}),
    req("thinking_adaptive_effort_on_sonnet_4_5", thinking={"type": "adaptive"}, output_config={"effort": "high"}, temperature=0),
    req("thinking_adaptive_effort_on_opus_4_5", model=O45, thinking={"type": "adaptive"}, output_config={"effort": "high"}),
    req("thinking_adaptive_xhigh_on_opus_4_5", model=O45, thinking={"type": "adaptive"}, output_config={"effort": "xhigh"}),
    req("thinking_adaptive_on_haiku_3", model=H3, thinking={"type": "adaptive"}, output_config={"effort": "low"}),
    req("thinking_adaptive_on_opus_4_7", model=O47, thinking={"type": "adaptive"}, output_config={"effort": "xhigh"}),
    req("thinking_enabled_on_opus_4_7", model=O47, thinking={"type": "enabled", "budget_tokens": 9000}),
    req("thinking_enabled_display_on_opus_4_7", model=O47, thinking={"type": "enabled", "budget_tokens": 2048, "display": "summarized"},
        output_config={"effort": "low"}),
    req("thinking_enabled_on_opus_4_6", model=O46, thinking={"type": "enabled", "budget_tokens": 9000}),
    req("thinking_display_updates_adaptive", model=O47, thinking={"type": "adaptive", "display": "updates"}),
    req("thinking_display_updates_enabled", model=O47, thinking={"type": "enabled", "budget_tokens": 4096, "display": "updates"}),
    req("thinking_display_updates_on_sonnet_4_5", thinking={"type": "enabled", "budget_tokens": 2048, "display": "updates"}),
    req("thinking_block_binding", model=O47, thinking={"type": "adaptive", "block_binding": "strict"}),
    req("thinking_disabled_on_fable", model=F5, thinking={"type": "disabled"}),
    req("thinking_disabled_on_sonnet_4_5", thinking={"type": "disabled"}),
    req("thinking_unsigned_blocks_stripped", thinking={"type": "enabled", "budget_tokens": 2048}, messages=[
        {"role": "user", "content": "hi"},
        {"role": "assistant", "content": [{"type": "thinking", "thinking": "hmm"}, {"type": "text", "text": "hello"}]},
        {"role": "assistant", "content": [{"type": "thinking", "thinking": "signed", "signature": "sig"}, {"type": "text", "text": "x"}]},
        {"role": "user", "content": "go"}]),
    req("reasoning_effort_high", reasoning_effort="high"),
    req("reasoning_effort_on_opus_4_7", model=O47, reasoning_effort="xhigh"),
    req("reasoning_effort_none", reasoning_effort="none", thinking={"type": "enabled", "budget_tokens": 2048}),
    req("reasoning_effort_capped", max_tokens=3000, reasoning_effort="high"),
    req("reasoning_effort_too_small", max_tokens=1000, reasoning_effort="high"),
    req("reasoning_effort_invalid", reasoning_effort="extreme"),
    req("reasoning_effort_max_on_opus_4_5", model=O45, reasoning_effort="max"),
    # models
    req("model_eu_prefix", model="eu.anthropic.claude-sonnet-4-5-20250929-v1:0", tools=[{"type": "tool_search_tool_regex_20251119", "name": "tool_search_tool_regex"}]),
    req("model_global_prefix", model="global.anthropic.claude-sonnet-4-5-20250929-v1:0", output_format={"type": "json_schema", "schema": SCHEMA}),
    req("model_opus_4_7_inference_profile_arn", model="arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-opus-4-7",
        output_config={"effort": "max"}, thinking={"type": "enabled", "budget_tokens": 5000}),
    req("model_inference_profile_arn", model=CLAUDE_ARN, output_format={"type": "json_schema", "schema": SCHEMA},
        context_management={"edits": [{"type": "clear_thinking_20251015", "keep": "all"}]}),
    req("model_dated_unknown", model="anthropic.claude-opus-4-6-20990101-v1:0", output_config={"effort": "xhigh"},
        thinking={"type": "enabled", "budget_tokens": 5000}),
    req("model_throughput_suffix", model="anthropic.claude-sonnet-4-5-20250929-v1:0:18k", output_format={"type": "json_schema", "schema": SCHEMA}),
    req("model_unknown_geo", model="in.anthropic.claude-sonnet-4-5-20250929-v1:0", output_format={"type": "json_schema", "schema": SCHEMA}),
    req("model_future_claude", model=FUTURE, thinking={"type": "enabled", "budget_tokens": 9000},
        tools=[{"type": "tool_search_tool_regex_20251119", "name": "tool_search_tool_regex"}]),
    # errors
    req("metadata_extra_keys", metadata={"user_id": "u-1", "session": "s"}),
    req("field_diagnostics", diagnostics={"include": ["usage"]}),
    req("field_thread_new", thread={"type": "new"}),
    req("field_thread_continue", thread={"type": "continue", "previous_message_id": "msg_1"}),
    req("field_null_system", system=None, temperature=None),
    req("field_top_level_cache_control", cache_control={"type": "ephemeral"}),
    req("beta_header_json_array_single", header='["context-1m-2025-08-07"]'),
    req("beta_header_spaces", header=" context-1m-2025-08-07 , effort-2025-11-24 "),
    req("context_management_list_without_compaction", context_management=[{"type": "other"}]),
    req("context_management_without_edits", context_management={"foo": 1}),
    req("advisor_blocks_stripped", messages=[
        {"role": "user", "content": "q"},
        {"role": "assistant", "content": [
            {"type": "text", "text": "a"},
            {"type": "server_tool_use", "id": "srvtoolu_1", "name": "advisor", "input": {}},
            {"type": "advisor_tool_result", "tool_use_id": "srvtoolu_1", "content": "advice"},
            {"type": "advisor_tool_result", "tool_use_id": "srvtoolu_9", "content": "orphan"}]},
        {"role": "user", "content": "go"}]),
    req("encrypted_reasoning_stripped", messages=[
        {"role": "user", "content": "q"},
        {"role": "assistant", "content": [
            {"type": "thinking", "thinking": "t", "signature": "litellm_encrypted_reasoning:abc"},
            {"type": "redacted_thinking", "data": "litellm_encrypted_reasoning:def"},
            {"type": "redacted_thinking", "data": "WVdKalpBPT0="},
            {"type": "redacted_thinking", "data": "abcd"},
            {"type": "text", "text": "a"}]},
        {"role": "assistant", "content": [{"type": "thinking", "thinking": "t", "signature": ""}]},
        {"role": "user", "content": "go"}]),
    req("output_config_invalid_effort_on_sonnet_4_5", output_config={"effort": "extreme"}),
    req("output_config_effort_with_format_on_haiku_3", model=H3, output_config={"effort": "high", "format": {"type": "json_schema", "schema": SCHEMA}}),
    req("reasoning_effort_xhigh_on_opus_4_6", model=O46, reasoning_effort="xhigh"),
    req("reasoning_effort_xhigh_on_sonnet_4_6", model=S46, reasoning_effort="xhigh"),
    req("reasoning_effort_none_on_fable", model=F5, reasoning_effort="none", thinking={"type": "enabled", "budget_tokens": 2000}),
    req("reasoning_effort_none_on_opus_4_8", model=O48, reasoning_effort="none"),
    req("reasoning_effort_low_with_thinking", reasoning_effort="low", thinking={"type": "enabled", "budget_tokens": 3000}),
    req("reasoning_effort_non_string", reasoning_effort=3),
    req("reasoning_effort_invalid_on_opus_4_7", model=O47, reasoning_effort="extreme"),
    req("tools_eager_input_streaming_not_bool", tools=[dict(TOOL, eager_input_streaming="yes")]),
    req("tools_function_eager_input_streaming", tools=[dict(TOOL, function={"eager_input_streaming": True})]),
    req("tools_function_eager_input_streaming_not_bool", tools=[dict(TOOL, function={"eager_input_streaming": 1})]),
    req("tools_function_not_object", tools=[dict(TOOL, function="f")]),
    req("tools_tool_search_with_input_examples", tools=[{"type": "tool_search_tool_bm25_20251119", "name": "tool_search_tool_bm25"},
                                                        dict(TOOL, input_examples=[{"city": "Paris"}])],
        header="advanced-tool-use-2025-11-20"),
    req("tools_input_schema_custom_type_nested", tools=[{"name": "c", "input_schema": {"type": "object", "$defs": {
        "d": {"type": "custom"}}, "properties": {"a": {"anyOf": [{"type": "custom"}, {"type": "string"}]},
        "b": {"type": "object", "additionalProperties": {"type": "custom"}}}}}]),
    req("schema_ref_to_missing_definition", model="anthropic.claude-haiku-5-5", output_config={"format": {"type": "json_schema", "schema": {
        "type": "object", "properties": {"a": {"$ref": "#/$defs/missing"}}, "required": ["a"], "additionalProperties": False}}}),
    req("schema_cyclic_definitions", model="anthropic.claude-haiku-5-5", output_config={"format": {"type": "json_schema", "schema": {
        "type": "object", "$defs": {"n": {"type": "object", "properties": {"next": {"$ref": "#/$defs/n"}},
        "additionalProperties": False}}, "properties": {"a": {"$ref": "#/$defs/n"}}, "required": ["a"],
        "additionalProperties": False}}}),
    req("thinking_float_budget_on_opus_4_7", model=O47, thinking={"type": "enabled", "budget_tokens": 4096.7, "extra": 1}),
    req("thinking_string_budget_on_opus_4_7", model=O47, thinking={"type": "enabled", "budget_tokens": "2048"}),
    req("thinking_display_updates_on_opus_4_7_enabled", model=O47, thinking={"type": "enabled", "budget_tokens": 3000, "display": "updates"}),
    req("temperature_with_effort_on_opus_4_5", model=O45, temperature=0.2, output_config={"effort": "low"}),
    req("schema_ineligible_on_sonnet_4_5", output_format={"type": "json_schema", "schema": {
        "type": "object", "properties": {"a": {"type": "string", "pattern": "^(?=x)"}}, "required": ["a"]}}),
    req("schema_ineligible_on_haiku_5_5", model="anthropic.claude-haiku-5-5", output_format={"type": "json_schema", "schema": {
        "type": "object", "properties": {"a": {"type": "string", "format": "binary"}}, "required": ["a"]}}),
    req("schema_eligible_on_haiku_5_5", model="anthropic.claude-haiku-5-5", output_format={"type": "json_schema", "schema": {
        "type": "object", "description": "d", "properties": {
            "a": {"type": "array", "items": {"type": "string", "maxLength": 3}, "minItems": 1, "maxItems": 4, "uniqueItems": True},
            "b": {"oneOf": [{"type": "string"}, {"type": "integer", "multipleOf": 2.5}]},
            "c": {"type": "integer", "enum": ["x", 1]},
            "d": {"$ref": "/$defs/D"}},
        "required": ["a", "b", "c", "d"], "$defs": {"D": {"type": "object", "properties": {}, "not": {"required": ["z"]}}}}}),
    req("system_mid_conversation_string_content", messages=[
        {"role": "user", "content": "q"}, {"role": "assistant", "content": "a"},
        {"role": "system", "content": "remember"}, {"role": "system", "content": [{"type": "text", "text": "x"}]},
        {"role": "user", "content": "go"}]),
    req("error_non_numeric_budget", model=O47, thinking={"type": "enabled", "budget_tokens": "lots"}),
]

STREAM_START = {"type": "message_start", "message": {"id": "msg_bdrk_1", "type": "message", "role": "assistant",
                "model": "claude-sonnet-4-5-20250929", "content": [], "stop_reason": None, "stop_sequence": None,
                "usage": {"input_tokens": 12, "cache_creation_input_tokens": 30, "cache_read_input_tokens": 200,
                          "cache_creation": {"ephemeral_5m_input_tokens": 30, "ephemeral_1h_input_tokens": 0}, "output_tokens": 1}}}
METRICS = {"inputTokenCount": 12, "outputTokenCount": 6, "invocationLatency": 731, "firstByteLatency": 402,
           "cacheReadInputTokenCount": 200, "cacheWriteInputTokenCount": 30}


def text_stream(stop):
    return [
        STREAM_START,
        {"type": "content_block_start", "index": 0, "content_block": {"type": "text", "text": ""}},
        {"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": "Hello"}},
        {"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": " there"}},
        {"type": "content_block_stop", "index": 0},
        {"type": "message_delta", "delta": {"stop_reason": "end_turn", "stop_sequence": None}, "usage": {"output_tokens": 6}},
        stop,
    ]


STREAMS = [
    {"name": "text_with_invocation_metrics", "chunks": text_stream({"type": "message_stop", "amazon-bedrock-invocationMetrics": METRICS})},
    {"name": "text_without_metrics", "chunks": text_stream({"type": "message_stop"})},
    {"name": "metrics_and_own_usage", "chunks": [
        {"type": "message_start", "message": {"id": "m", "type": "message", "role": "assistant", "content": [], "usage": {"input_tokens": 5, "output_tokens": 0}}},
        {"type": "message_delta", "delta": {"stop_reason": "end_turn"}, "usage": {"output_tokens": 2}},
        {"type": "message_stop", "usage": {"input_tokens": 1}, "amazon-bedrock-invocationMetrics": {"inputTokenCount": 3, "cacheReadInputTokenCount": 40}, "amazon-bedrock-trace": {}}]},
    {"name": "empty_metrics", "chunks": [{"type": "message_stop", "amazon-bedrock-invocationMetrics": {}}]},
    {"name": "float_input_tokens_on_stop", "chunks": [
        {"type": "message_start", "message": {"usage": {"input_tokens": 10}}},
        {"type": "message_delta", "usage": {"output_tokens": 5}},
        {"type": "message_stop", "usage": {"input_tokens": 3.5}}]},
    {"name": "delta_without_stop", "chunks": [
        {"type": "message_start", "message": {"usage": {"input_tokens": 10, "cache_read_input_tokens": 8}}},
        {"type": "message_delta", "delta": {"stop_reason": "max_tokens"}, "usage": {"output_tokens": 5}}]},
    {"name": "tool_use", "chunks": [
        {"type": "message_start", "message": {"id": "msg_bdrk_2", "type": "message", "role": "assistant", "model": "claude", "content": [],
                                              "stop_reason": None, "stop_sequence": None, "usage": {"input_tokens": 40, "output_tokens": 2}}},
        {"type": "content_block_start", "index": 0, "content_block": {"type": "tool_use", "id": "toolu_1", "name": "get_weather", "input": {}}},
        {"type": "content_block_delta", "index": 0, "delta": {"type": "input_json_delta", "partial_json": ""}},
        {"type": "content_block_delta", "index": 0, "delta": {"type": "input_json_delta", "partial_json": "{\"city\": \"Tok"}},
        {"type": "content_block_delta", "index": 0, "delta": {"type": "input_json_delta", "partial_json": "yo\"}"}},
        {"type": "content_block_stop", "index": 0},
        {"type": "message_delta", "delta": {"stop_reason": "tool_use", "stop_sequence": None}, "usage": {"output_tokens": 20}},
        {"type": "message_stop", "amazon-bedrock-invocationMetrics": {"inputTokenCount": 40, "outputTokenCount": 20, "invocationLatency": 1, "firstByteLatency": 1}}]},
    {"name": "thinking", "chunks": [
        {"type": "message_start", "message": {"id": "m3", "type": "message", "role": "assistant", "content": [], "usage": {"input_tokens": 4, "output_tokens": 1}}},
        {"type": "content_block_start", "index": 0, "content_block": {"type": "thinking", "thinking": "", "signature": ""}},
        {"type": "content_block_delta", "index": 0, "delta": {"type": "thinking_delta", "thinking": "hmm"}},
        {"type": "content_block_delta", "index": 0, "delta": {"type": "signature_delta", "signature": "c2ln"}},
        {"type": "content_block_stop", "index": 0},
        {"type": "message_delta", "delta": {"stop_reason": "end_turn"}, "usage": {"output_tokens": 9}},
        {"type": "message_stop", "amazon-bedrock-invocationMetrics": {"inputTokenCount": 4, "outputTokenCount": 9}}]},
    {"name": "error_event", "chunks": [{"type": "error", "error": {"type": "overloaded_error", "message": "busy"}}]},
    {"name": "no_message_stop", "chunks": [STREAM_START]},
    {"name": "untyped_chunk", "chunks": [{"message": "x"}, {"type": "message_stop"}]},
    {"name": "exception_mid_stream", "chunks": [STREAM_START], "exception": ("modelStreamErrorException", "The model stream failed")},
    {"name": "throttling_mid_stream", "chunks": [], "exception": ("throttlingException", "Too many requests")},
]

RESPONSES = [
    {"name": "text", "body": {"id": "msg_bdrk_1", "type": "message", "role": "assistant", "model": "claude-sonnet-4-5-20250929",
                              "content": [{"type": "text", "text": "hi"}], "stop_reason": "end_turn", "stop_sequence": None,
                              "usage": {"input_tokens": 3, "output_tokens": 1}}},
    {"name": "no_stop_sequence", "body": {"id": "msg_bdrk_2", "type": "message", "role": "assistant", "model": "claude",
                                          "content": [{"type": "text", "text": "hi"}], "stop_reason": "end_turn",
                                          "usage": {"input_tokens": 3, "output_tokens": 1}}},
    {"name": "cache_usage_and_extra_fields", "body": {
        "id": "msg_bdrk_3", "type": "message", "role": "assistant", "model": "claude",
        "content": [{"type": "thinking", "thinking": "t", "signature": "s"},
                    {"type": "tool_use", "id": "toolu_1", "name": "get_weather", "input": {"city": "Tokyo"}}],
        "stop_reason": "tool_use", "stop_sequence": None, "container": None, "context_management": {"applied_edits": []},
        "usage": {"input_tokens": 3, "cache_creation_input_tokens": 10, "cache_read_input_tokens": 20,
                  "cache_creation": {"ephemeral_5m_input_tokens": 10, "ephemeral_1h_input_tokens": 0},
                  "output_tokens": 5, "server_tool_use": None, "service_tier": "standard"},
        "amazon-bedrock-invocationMetrics": {"inputTokenCount": 3, "outputTokenCount": 5}, "unknown_field": 1}},
]

# ---- fake Bedrock runtime -------------------------------------------------------------------

STATE = {"reply": None, "got": []}


def _event_header(name, value):
    n, v = name.encode(), value.encode()
    return struct.pack("!B", len(n)) + n + struct.pack("!BH", 7, len(v)) + v


def event_message(headers, payload):
    h = b"".join(_event_header(k, v) for k, v in headers)
    total = 12 + len(h) + len(payload) + 4
    prelude = struct.pack("!II", total, len(h))
    prelude += struct.pack("!I", binascii.crc32(prelude) & 0xFFFFFFFF)
    msg = prelude + h + payload
    return msg + struct.pack("!I", binascii.crc32(msg) & 0xFFFFFFFF)


def chunk_message(chunk):
    payload = json.dumps({"bytes": base64.b64encode(json.dumps(chunk).encode()).decode()}).encode()
    return event_message([(":message-type", "event"), (":event-type", "chunk"), (":content-type", "application/json")], payload)


class Bedrock(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def do_POST(self):
        n = int(self.headers.get("content-length", 0))
        raw = self.rfile.read(n)
        STATE["got"].append({"path": self.path, "body": json.loads(raw), "anthropic-beta": self.headers.get("anthropic-beta")})
        kind, value = STATE["reply"]
        if kind == "json":
            out = json.dumps(value).encode()
            self.send_response(200)
            self.send_header("content-type", "application/json")
        else:
            chunks, exc = value
            out = b"".join(chunk_message(c) for c in chunks)
            if exc is not None:
                out += event_message([(":message-type", "exception"), (":exception-type", exc[0]), (":content-type", "application/json")],
                                     json.dumps({"message": exc[1]}).encode())
            self.send_response(200)
            self.send_header("content-type", "application/vnd.amazon.eventstream")
        self.send_header("content-length", str(len(out)))
        self.end_headers()
        self.wfile.write(out)

    def log_message(self, *args):
        pass


def serve():
    srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Bedrock)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return f"http://127.0.0.1:{srv.server_port}"


def error_of(e):
    return {"type": type(e).__name__, "status": getattr(e, "status_code", None), "message": str(e)}


def parse_sse(raw):
    events = []
    for frame in raw.decode().split("\n\n"):
        if not frame.strip():
            continue
        ev, data = None, None
        for line in frame.split("\n"):
            if line.startswith("event: "):
                ev = line[len("event: "):]
            elif line.startswith("data: "):
                data = json.loads(line[len("data: "):])
        events.append({"event": ev, "data": data})
    return events


async def call(api_base, model, body, header, stream=None):
    import litellm

    kwargs = {k: v for k, v in body.items() if k != "model" and v is not None}
    if stream is not None:
        kwargs["stream"] = stream
    return await litellm.anthropic_messages(
        model="bedrock/" + model, api_base=api_base, aws_access_key_id="AKIDEXAMPLE", aws_secret_access_key="secret",
        aws_region_name="us-east-1", headers={"anthropic-beta": header} if header else {}, **kwargs)


async def goldens():
    # LiteLLM prints its help banner to stdout on errors; only the goldens go there
    real_stdout, sys.stdout = sys.stdout, sys.stderr
    api_base = serve()
    out = {"requests": [], "streams": [], "responses": []}
    reply = {"id": "msg_1", "type": "message", "role": "assistant", "model": "m", "content": [{"type": "text", "text": "hi"}],
             "stop_reason": "end_turn", "stop_sequence": None, "usage": {"input_tokens": 3, "output_tokens": 1}}
    for case in REQUESTS:
        STATE["got"] = []
        stream = case["body"].get("stream") is True
        STATE["reply"] = ("stream", (text_stream({"type": "message_stop"}), None)) if stream else ("json", reply)
        result = dict(case)
        try:
            r = await call(api_base, case["model"], case["body"], case["header"])
            if stream:
                async for _ in r:
                    pass
            got = STATE["got"][-1]
            result["want"] = {"path": got["path"], "body": got["body"]}
        except Exception as e:  # noqa: BLE001
            result["error"] = error_of(e)
        out["requests"].append(result)
    for case in STREAMS:
        STATE["reply"] = ("stream", (case["chunks"], case.get("exception")))
        result = {"name": case["name"], "chunks": case["chunks"], "exception": case.get("exception")}
        events = b""
        try:
            r = await call(api_base, S45, {"max_tokens": 64, "messages": HI}, None, stream=True)
            async for b in r:
                events += b if isinstance(b, bytes) else str(b).encode()
        except Exception as e:  # noqa: BLE001
            result["error"] = error_of(e)
        result["events"] = parse_sse(events)
        out["streams"].append(result)
    for case in RESPONSES:
        STATE["reply"] = ("json", case["body"])
        result = dict(case)
        try:
            r = await call(api_base, S45, {"max_tokens": 64, "messages": HI}, None)
            result["want"] = json.loads(json.dumps(r, default=lambda o: o.model_dump() if hasattr(o, "model_dump") else str(o)))
        except Exception as e:  # noqa: BLE001
            result["error"] = error_of(e)
        out["responses"].append(result)
    out["capabilities"] = {model: capabilities(model) for model in UNKNOWN_IDS + [S45, O47, H3]}
    json.dump(out, real_stdout, indent=1, sort_keys=True, ensure_ascii=False)
    real_stdout.write("\n")


# ---- model capabilities ---------------------------------------------------------------------

# get_bedrock_cross_region_inference_regions
GEOS = ("us.", "eu.", "apac.", "global.", "jp.", "au.", "ca.", "us-gov.")
EFFORT_LEVELS = ("minimal", "low", "medium", "high", "xhigh", "max")
# ids no cost map entry names: the capabilities come from the fallback rules, which the Go port
# reimplements; the goldens check it against these.
UNKNOWN_IDS = [
    FUTURE, "anthropic.claude-sonnet-4-9-v1:0", "anthropic.claude-newfamily-5", "anthropic.claude-newfamily-5-12",
    "eu.anthropic.claude-haiku-4-60-v1:0", "anthropic.claude-opus-4-20990101-v1:0", "anthropic.claude-fable-7",
    "anthropic.claude-mythos-6-1", "anthropic.claude-opus-41", "anthropic.claude-sonnet-4.7", "anthropic.claude-sonnet-4_6",
    "anthropic.claude-haiku-4-5-v9:0", "anthropic.claude-opus-4-6-20990101-v1:0", "us.anthropic.claude-3-9-sonnet-v1:0",
    PROFILE_ARN, CLAUDE_ARN, "arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-opus-4-7",
    "arn:aws:bedrock:us-east-1::foundation-model/anthropic.claude-opus-9-v1:0", "my-custom-model", "meta.llama3-70b-instruct-v1:0",
]


def capabilities(model):
    from litellm.llms.anthropic.chat.transformation import AnthropicConfig
    from litellm.llms.anthropic.common_utils import AnthropicModelInfo as ami
    from litellm.llms.bedrock import common_utils as bcu
    from litellm.utils import supports_factory

    def sup(key):
        return ami._supports_model_capability(model, key, "bedrock")

    return {
        "reasoning": sup("supports_reasoning"),
        "adaptive": ami.is_adaptive_thinking_model(model, "bedrock"),
        "alwaysOn": ami._is_always_on_thinking_model(model, "bedrock"),
        "onByDefault": ami.thinks_by_default(model, "bedrock"),
        "legacyThinking": ami._supports_legacy_thinking(model, "bedrock"),
        "sampling": ami._supports_sampling_params(model),
        "midSystem": supports_factory(model=model, custom_llm_provider="bedrock", key="supports_mid_conversation_system"),
        "efforts": [level for level in EFFORT_LEVELS if AnthropicConfig._supports_effort_level(model, level, "bedrock")],
        "effortParam": AnthropicConfig.model_supports_effort_param(model, "bedrock"),
        "outputConfig": bcu._bedrock_model_supports(model, "supports_output_config"),
        "ceiling": bcu._get_bedrock_output_config_effort_ceiling(model) or "",
        "toolSearch": bcu.bedrock_supports_tool_search(model),
        "perTurnControl": bcu.bedrock_supports_per_turn_control(model, None),
        "nativeOutput": bcu._bedrock_native_output_enabled(model, "bedrock", None),
        "nativeOutputOptIn": bcu._bedrock_native_output_opt_in(model, "bedrock", None),
        "nativeOutputMapped": bcu._bedrock_model_supports(model, "supports_native_structured_output"),
        "cacheTTL": bcu.supports_bedrock_prompt_cache_ttl(model),
    }


def known_ids():
    import litellm
    from litellm.llms.bedrock.common_utils import split_bedrock_region_path

    ids = set()
    for key, entry in litellm.model_cost.items():
        if not isinstance(entry, dict) or entry.get("litellm_provider") not in ("bedrock", "bedrock_converse"):
            continue
        if "claude" not in key or "/claude_platform/" in key or "/mantle/" in key:
            continue
        model = split_bedrock_region_path(key)[1].split("/")[-1]
        ids.add(model)
        if model.startswith("anthropic."):
            ids.update(geo + model for geo in GEOS)
    return sorted(ids)


CAP_FIELDS = ("reasoning", "adaptive", "alwaysOn", "onByDefault", "legacyThinking", "sampling", "midSystem", "effortParam",
              "outputConfig", "toolSearch", "perTurnControl", "nativeOutput", "nativeOutputOptIn",
              "nativeOutputMapped", "cacheTTL")


def go_capabilities(c):
    fields = [f"{name}: true" for name in CAP_FIELDS if c[name]]
    if c["efforts"]:
        fields.append("efforts: efforts(" + ", ".join(f'"{e}"' for e in c["efforts"]) + ")")
    if c["ceiling"]:
        fields.append(f'ceiling: "{c["ceiling"]}"')
    return "{" + ", ".join(fields) + "}"


def go_source():
    import litellm

    profiles, index, rows = [], {}, []
    for model in known_ids():
        src = go_capabilities(capabilities(model))
        if src not in index:
            index[src] = len(profiles)
            profiles.append(src)
        rows.append((model, index[src]))
    config = json.loads(open(litellm.__path__[0] + "/anthropic_beta_headers_config.json").read())["bedrock"]
    out = ["// Code generated by testdata/gen/gen.py from LiteLLM's container image; DO NOT EDIT.", "",
           "package bedrockinvoke", "",
           "// capabilityProfiles are the distinct capabilities of the Bedrock Claude models LiteLLM's model map names.",
           "var capabilityProfiles = [...]capabilities{"]
    out += [f"\t{p}," for p in profiles]
    out += ["}", "", "// knownModels are the profiles of the Bedrock Claude model ids LiteLLM's model map names, with each",
            "// geographic inference profile prefix.", "var knownModels = map[string]uint8{"]
    out += [f'\t"{m}": {i},' for m, i in rows]
    out += ["}", "", "// bedrockBetas is the bedrock column of LiteLLM's anthropic_beta_headers_config.json: the beta Bedrock",
            "// takes for an Anthropic beta, \"\" for one it does not take.", "var bedrockBetas = map[string]string{"]
    out += [f'\t"{k}": "{v or ""}",' for k, v in sorted(config.items())]
    out += ["}", ""]
    sys.stdout.write("\n".join(out))


if __name__ == "__main__":
    mode = sys.argv[1] if len(sys.argv) > 1 else "goldens"
    if mode == "goldens":
        asyncio.run(goldens())
    elif mode == "capabilities":
        go_source()
    else:
        raise SystemExit(f"unknown mode {mode}")
