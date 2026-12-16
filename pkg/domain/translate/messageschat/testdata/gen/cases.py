"""The cases gen.py runs through LiteLLM: Messages API request bodies, chat completions and chunk streams."""

import json

NOVA = "bedrock/amazon.nova-pro-v1:0"
LLAMA = "bedrock/converse/meta.llama3-1-70b-instruct-v1:0"
MISTRAL = "bedrock/mistral.mistral-large-2407-v1:0"
CLAUDE = "bedrock/converse/anthropic.claude-3-7-sonnet-20250219-v1:0"
CLAUDE_ARN = "bedrock/converse/arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abc123"


def messages_body(**fields):
    b = {"model": "client-model", "max_tokens": 1024, "messages": [{"role": "user", "content": "hello"}]}
    b.update(fields)
    return b


def without(b, *keys):
    return {k: v for k, v in b.items() if k not in keys}


IMG_B64 = {"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}
WEATHER = {
    "name": "get_weather",
    "description": "Get the weather",
    "input_schema": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]},
}
LONG_NAME = "a_tool_whose_name_is_far_longer_than_the_sixty_four_characters_openai_allows_x"

TOOL_TURN = [
    {"role": "user", "content": "weather in Paris?"},
    {
        "role": "assistant",
        "content": [
            {"type": "text", "text": "Let me check."},
            {"type": "tool_use", "id": "toolu_01", "name": "get_weather", "input": {"city": "Paris"}},
        ],
    },
    {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_01", "content": "sunny, 21C"}]},
]

REQUEST_CASES = [
    {"name": "minimal", "body": messages_body()},
    {"name": "system_string", "body": messages_body(system="You are terse.")},
    {
        "name": "system_blocks",
        "body": messages_body(system=[{"type": "text", "text": "One."}, {"type": "text", "text": "Two.", "cache_control": {"type": "ephemeral"}}]),
    },
    {"name": "system_empty_string", "body": messages_body(system="")},
    {
        "name": "system_billing_header",
        "body": messages_body(system=[{"type": "text", "text": "x-anthropic-billing-header: cc_version=1.0; cc_entrypoint=cli"}, {"type": "text", "text": "Real."}]),
    },
    {"name": "system_billing_header_string", "body": messages_body(system="x-anthropic-billing-header: cc_version=1.0; cc_entrypoint=cli\nReal system.")},
    {"name": "system_non_text_block", "body": messages_body(system=[{"type": "image", "source": IMG_B64}, {"type": "text", "text": "x"}])},
    {
        "name": "multi_turn",
        "body": messages_body(
            messages=[
                {"role": "user", "content": "hi"},
                {"role": "assistant", "content": "hello there"},
                {"role": "user", "content": [{"type": "text", "text": "how are you?"}]},
            ]
        ),
    },
    {
        "name": "assistant_text_blocks_joined",
        "body": messages_body(
            messages=[
                {"role": "user", "content": "hi"},
                {"role": "assistant", "content": [{"type": "text", "text": "a"}, {"type": "text", "text": "b"}]},
                {"role": "user", "content": "go on"},
            ]
        ),
    },
    {
        "name": "user_mixed_blocks",
        "body": messages_body(
            messages=[
                {
                    "role": "user",
                    "content": [
                        {"type": "text", "text": "look"},
                        {"type": "image", "source": IMG_B64},
                        {"type": "image", "source": {"type": "url", "url": "https://example.com/a.png"}},
                    ],
                }
            ]
        ),
    },
    {
        "name": "documents",
        "body": messages_body(
            messages=[
                {
                    "role": "user",
                    "content": [
                        {"type": "document", "source": {"type": "base64", "media_type": "application/pdf", "data": "JVBERi0x"}},
                        {"type": "document", "source": {"type": "url", "url": "https://example.com/a.pdf"}},
                        {"type": "document", "source": {"type": "text", "media_type": "text/plain", "data": "plain text doc"}},
                        {"type": "document", "title": "Notes", "source": {"type": "base64", "media_type": "application/pdf", "data": "JVBERi0y"}},
                        {"type": "text", "text": "summarize"},
                    ],
                }
            ]
        ),
    },
    {
        "name": "document_content_source",
        "body": messages_body(
            messages=[
                {
                    "role": "user",
                    "content": [
                        {"type": "document", "source": {"type": "content", "content": [{"type": "text", "text": "chunk"}]}},
                        {"type": "text", "text": "read"},
                    ],
                }
            ]
        ),
    },
    {"name": "tool_use_and_result", "body": messages_body(messages=TOOL_TURN, tools=[WEATHER])},
    {
        "name": "tool_result_content_list",
        "body": messages_body(
            messages=TOOL_TURN[:2]
            + [
                {
                    "role": "user",
                    "content": [
                        {
                            "type": "tool_result",
                            "tool_use_id": "toolu_01",
                            "content": [{"type": "text", "text": "line 1"}, {"type": "text", "text": "line 2"}, {"type": "image", "source": IMG_B64}],
                        },
                        {"type": "text", "text": "and?"},
                    ],
                }
            ],
            tools=[WEATHER],
        ),
    },
    {
        "name": "tool_result_single_text_and_error",
        "body": messages_body(
            messages=TOOL_TURN[:2]
            + [
                {
                    "role": "user",
                    "content": [
                        {"type": "tool_result", "tool_use_id": "toolu_01", "content": [{"type": "text", "text": "boom"}], "is_error": True},
                    ],
                }
            ],
            tools=[WEATHER],
        ),
    },
    {
        "name": "tool_result_empty_and_missing_content",
        "body": messages_body(
            messages=[
                {"role": "user", "content": "go"},
                {
                    "role": "assistant",
                    "content": [
                        {"type": "tool_use", "id": "toolu_a", "name": "get_weather", "input": {}},
                        {"type": "tool_use", "id": "toolu_b", "name": "get_weather", "input": {"city": "Rome"}},
                    ],
                },
                {
                    "role": "user",
                    "content": [
                        {"type": "tool_result", "tool_use_id": "toolu_a"},
                        {"type": "tool_result", "tool_use_id": "toolu_b", "content": []},
                    ],
                },
            ],
            tools=[WEATHER],
        ),
    },
    {
        "name": "tool_use_ids_sanitized",
        "body": messages_body(
            messages=[
                {"role": "user", "content": "go"},
                {"role": "assistant", "content": [{"type": "tool_use", "id": "functions.Bash:0", "name": "get_weather", "input": {"city": "Oslo"}}]},
                {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "functions.Bash:0", "content": "cold"}]},
            ],
            tools=[WEATHER],
        ),
    },
    {
        "name": "tool_use_unicode_input",
        "body": messages_body(
            messages=[
                {"role": "user", "content": "go"},
                {"role": "assistant", "content": [{"type": "tool_use", "id": "toolu_u", "name": "get_weather", "input": {"city": "Zürich", "n": 1.5, "tags": ["a", None, True]}}]},
                {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_u", "content": "ok"}]},
            ],
            tools=[WEATHER],
        ),
    },
    {"name": "tools_auto", "body": messages_body(tools=[WEATHER], tool_choice={"type": "auto"})},
    {"name": "tools_any", "body": messages_body(tools=[WEATHER], tool_choice={"type": "any"})},
    {"name": "tools_tool", "body": messages_body(tools=[WEATHER], tool_choice={"type": "tool", "name": "get_weather"})},
    {"name": "tools_none", "body": messages_body(tools=[WEATHER], tool_choice={"type": "none"})},
    {"name": "tools_disable_parallel", "body": messages_body(tools=[WEATHER], tool_choice={"type": "auto", "disable_parallel_tool_use": True})},
    {"name": "tool_choice_without_tools", "body": messages_body(tool_choice={"type": "any"})},
    {"name": "tool_choice_unknown_type", "body": messages_body(tools=[WEATHER], tool_choice={"type": "bogus"})},
    {
        "name": "tools_variants",
        "body": messages_body(
            tools=[
                {"name": "no_schema"},
                {"name": "with_type", "type": "custom", "input_schema": {"type": "object", "properties": {}}},
                {"name": "strict_one", "input_schema": {"type": "object"}, "strict": True, "cache_control": {"type": "ephemeral"}},
                {"name": "computer_like", "input_schema": {"type": "object"}, "display_width_px": 1024, "display_height_px": 768},
                {"name": "", "input_schema": {"type": "object"}},
                {"name": "eager", "input_schema": {"type": "object"}, "eager_input_streaming": True},
                {"name": "deferred", "input_schema": {"type": "object"}, "defer_loading": True},
                {"type": "function", "function": {"name": "openai_style", "parameters": {"type": "object"}}},
            ]
        ),
    },
    {"name": "tool_name_truncated", "body": messages_body(tools=[dict(WEATHER, name=LONG_NAME)], tool_choice={"type": "tool", "name": LONG_NAME})},
    {"name": "web_search_tool", "body": messages_body(tools=[{"type": "web_search_20250305", "name": "web_search", "max_uses": 3}, WEATHER])},
    {"name": "web_search_only", "body": messages_body(tools=[{"type": "web_search_20250305", "name": "web_search"}])},
    {"name": "hosted_tool_bash", "body": messages_body(tools=[{"type": "bash_20250124", "name": "bash"}, WEATHER])},
    {"name": "thinking_enabled", "body": messages_body(thinking={"type": "enabled", "budget_tokens": 2048})},
    {"name": "thinking_enabled_small", "body": messages_body(thinking={"type": "enabled", "budget_tokens": 1024})},
    {"name": "thinking_enabled_large", "body": messages_body(thinking={"type": "enabled", "budget_tokens": 32000})},
    {"name": "thinking_enabled_huge", "body": messages_body(thinking={"type": "enabled", "budget_tokens": 128000})},
    {"name": "thinking_enabled_no_budget", "body": messages_body(thinking={"type": "enabled"})},
    {"name": "thinking_disabled", "body": messages_body(thinking={"type": "disabled"})},
    {"name": "thinking_adaptive", "body": messages_body(thinking={"type": "adaptive"})},
    {"name": "thinking_adaptive_effort", "body": messages_body(thinking={"type": "adaptive"}, output_config={"effort": "high"})},
    {"name": "thinking_adaptive_effort_max", "body": messages_body(thinking={"type": "adaptive"}, output_config={"effort": "max"})},
    {"name": "thinking_enabled_effort_low", "body": messages_body(thinking={"type": "enabled", "budget_tokens": 32000}, output_config={"effort": "low"})},
    {"name": "thinking_enabled_effort_high", "body": messages_body(thinking={"type": "enabled", "budget_tokens": 2048}, output_config={"effort": "high"})},
    {"name": "thinking_summary", "body": messages_body(thinking={"type": "enabled", "budget_tokens": 4096, "summary": "concise"})},
    {"name": "thinking_display", "body": messages_body(thinking={"type": "enabled", "budget_tokens": 4096, "display": "summarized"})},
    {"name": "output_effort_only", "body": messages_body(output_config={"effort": "medium"})},
    {
        "name": "output_format",
        "body": messages_body(output_format={"type": "json_schema", "schema": {"type": "object", "properties": {"a": {"type": "string"}, "b": {"type": "object", "properties": {"c": {"type": "integer"}}}}}}),
    },
    {"name": "output_config_format", "body": messages_body(output_config={"format": {"type": "json_schema", "schema": {"type": "object", "properties": {"x": {"type": "number"}}}}, "effort": "low"})},
    {"name": "stop_sequences", "body": messages_body(stop_sequences=["END", "STOP"])},
    {"name": "stop_sequences_empty", "body": messages_body(stop_sequences=[])},
    {"name": "sampling", "body": messages_body(temperature=0.2, top_p=0.9, top_k=40)},
    {"name": "sampling_zero", "body": messages_body(temperature=0, top_p=1)},
    {"name": "metadata_user_id", "body": messages_body(metadata={"user_id": "user-123"})},
    {"name": "metadata_claude_code", "body": messages_body(metadata={"user_id": '{"device_id":"d","session_id":"sess-1"}'})},
    {"name": "metadata_empty", "body": messages_body(metadata={})},
    {
        "name": "cache_control_dropped",
        "body": messages_body(
            messages=[
                {"role": "user", "content": [{"type": "text", "text": "cached", "cache_control": {"type": "ephemeral"}}]},
                {"role": "assistant", "content": [{"type": "text", "text": "ok", "cache_control": {"type": "ephemeral"}}]},
                {"role": "user", "content": [{"type": "image", "source": IMG_B64, "cache_control": {"type": "ephemeral"}}]},
            ],
            tools=[dict(WEATHER, cache_control={"type": "ephemeral"})],
        ),
    },
    {
        "name": "claude_cache_control_kept",
        "model": CLAUDE,
        "body": messages_body(
            system=[{"type": "text", "text": "S", "cache_control": {"type": "ephemeral"}}],
            messages=[
                {"role": "user", "content": [{"type": "text", "text": "cached", "cache_control": {"type": "ephemeral"}}]},
                {"role": "assistant", "content": [{"type": "text", "text": "ok", "cache_control": {"type": "ephemeral"}}, {"type": "text", "text": "more"}]},
                {
                    "role": "user",
                    "content": [
                        {"type": "image", "source": IMG_B64, "cache_control": {"type": "ephemeral"}},
                        {"type": "document", "source": {"type": "base64", "media_type": "application/pdf", "data": "JVBERi0x"}, "cache_control": {"type": "ephemeral"}},
                    ],
                },
            ],
            tools=[dict(WEATHER, cache_control={"type": "ephemeral"})],
        ),
    },
    {"name": "claude_thinking_passthrough", "model": CLAUDE, "body": messages_body(thinking={"type": "enabled", "budget_tokens": 2048})},
    {"name": "claude_adaptive_output_config", "model": CLAUDE, "body": messages_body(thinking={"type": "adaptive"}, output_config={"effort": "high", "format": {"type": "json_schema", "schema": {"type": "object"}}})},
    {"name": "claude_arn_thinking", "model": CLAUDE_ARN, "body": messages_body(thinking={"type": "enabled", "budget_tokens": 2048})},
    {
        "name": "claude_strips_unsigned_thinking",
        "model": CLAUDE,
        "body": messages_body(
            messages=[
                {"role": "user", "content": "q"},
                {"role": "assistant", "content": [{"type": "thinking", "thinking": "hmm", "signature": ""}, {"type": "text", "text": "a"}]},
                {"role": "user", "content": "q2"},
            ]
        ),
    },
    {
        "name": "thinking_blocks_replayed",
        "body": messages_body(
            messages=[
                {"role": "user", "content": "q"},
                {
                    "role": "assistant",
                    "content": [
                        {"type": "thinking", "thinking": "let me think", "signature": "sig-1"},
                        {"type": "redacted_thinking", "data": "opaque"},
                        {"type": "text", "text": "answer"},
                        {"type": "tool_use", "id": "toolu_t", "name": "get_weather", "input": {"city": "Lima"}},
                    ],
                },
                {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_t", "content": "warm"}]},
            ],
            tools=[WEATHER],
        ),
    },
    {
        "name": "thinking_unsigned_replayed",
        "body": messages_body(
            messages=[
                {"role": "user", "content": "q"},
                {"role": "assistant", "content": [{"type": "thinking", "thinking": "plain reasoning"}, {"type": "text", "text": "a"}]},
                {"role": "user", "content": "q2"},
            ]
        ),
    },
    {
        "name": "empty_blocks_stripped",
        "body": messages_body(
            messages=[
                {"role": "user", "content": [{"type": "text", "text": "  "}, {"type": "text", "text": "real"}]},
                {"role": "assistant", "content": [{"type": "text", "text": ""}, {"type": "thinking", "thinking": ""}, {"type": "tool_use", "id": "toolu_e", "name": "get_weather", "input": {}}]},
                {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_e", "content": "x"}]},
                {"role": "assistant", "content": [{"type": "text", "text": ""}]},
                {"role": "user", "content": "next"},
            ],
            tools=[WEATHER],
        ),
    },
    {"name": "assistant_prefill", "body": messages_body(messages=[{"role": "user", "content": "count"}, {"role": "assistant", "content": "1, 2,"}])},
    {"name": "assistant_empty_string", "body": messages_body(messages=[{"role": "user", "content": "a"}, {"role": "assistant", "content": ""}, {"role": "user", "content": "b"}])},
    {"name": "user_empty_string", "body": messages_body(messages=[{"role": "user", "content": ""}])},
    {
        "name": "midturn_system",
        "body": messages_body(
            messages=[
                {"role": "user", "content": "a"},
                {"role": "system", "content": "be brief"},
                {"role": "assistant", "content": "ok"},
                {"role": "system", "content": [{"type": "text", "text": "really brief"}]},
                {"role": "user", "content": "b"},
            ]
        ),
    },
    {
        "name": "midturn_system_claude",
        "model": CLAUDE,
        "body": messages_body(messages=[{"role": "user", "content": "a"}, {"role": "system", "content": "be brief"}, {"role": "user", "content": "b"}]),
    },
    {"name": "leading_system_message", "body": messages_body(messages=[{"role": "system", "content": "lead"}, {"role": "user", "content": "a"}])},
    {"name": "unknown_fields_forwarded", "body": messages_body(service_tier="auto", speed="fast", inference_geo="us", foo={"bar": 1})},
    {"name": "container_dropped", "body": messages_body(container="ctr_1")},
    {"name": "mcp_servers", "body": messages_body(mcp_servers=[{"type": "url", "url": "https://mcp.example.com", "name": "x"}])},
    {"name": "llama_basic", "model": LLAMA, "body": messages_body(system="s", temperature=0.7, thinking={"type": "enabled", "budget_tokens": 4096})},
    {"name": "mistral_basic", "model": MISTRAL, "body": messages_body(top_k=5, stop_sequences=["x"])},
    {"name": "prompt_cache_breakpoint", "body": messages_body(system=[{"type": "text", "text": "S", "prompt_cache_breakpoint": {"type": "auto"}}], messages=[{"role": "user", "content": [{"type": "text", "text": "x", "prompt_cache_breakpoint": {"type": "auto"}}]}])},
    {"name": "between_tools_thinking", "body": messages_body(thinking={"type": "between_tools"}, messages=TOOL_TURN, tools=[WEATHER])},
    {"name": "stream_true", "body": messages_body(stream=True, temperature=1)},
    {"name": "thinking_budget_float", "body": messages_body(thinking={"type": "enabled", "budget_tokens": 3000.5})},
    {"name": "metadata_extra_fields", "body": messages_body(metadata={"user_id": "u-9", "tenant": "t"})},
    {"name": "metadata_user_id_null", "body": messages_body(metadata={"user_id": None})},
    {"name": "metadata_user_id_number", "body": messages_body(metadata={"user_id": 42})},
    {"name": "system_empty_text_block", "body": messages_body(system=[{"type": "text", "text": ""}, {"type": "text", "text": "kept"}])},
    {"name": "system_only_empty_text", "body": messages_body(system=[{"type": "text", "text": ""}])},
    {
        "name": "image_variants",
        "body": messages_body(
            messages=[
                {
                    "role": "user",
                    "content": [
                        {"type": "image", "source": {"type": "base64", "data": "AAAA"}},
                        {"type": "image", "source": {"type": "base64", "media_type": "image/gif", "data": ""}},
                        {"type": "image", "source": {"type": "url", "url": 5}},
                        {"type": "image", "source": {"type": "file", "file_id": "file_1"}},
                        {"type": "image"},
                        {"type": "search_result", "source": "x", "title": "t", "content": []},
                        {"type": "text", "text": "what?"},
                    ],
                }
            ]
        ),
    },
    {
        "name": "assistant_string_items",
        "body": messages_body(messages=[{"role": "user", "content": "a"}, {"role": "assistant", "content": ["first", "second", {"type": "text", "text": "t"}]}, {"role": "user", "content": "b"}]),
    },
    {
        "name": "tool_result_rich_content",
        "body": messages_body(
            messages=TOOL_TURN[:2]
            + [
                {
                    "role": "user",
                    "content": [
                        {
                            "type": "tool_result",
                            "tool_use_id": "toolu_01",
                            "content": [
                                "bare string",
                                {"type": "document", "source": {"type": "base64", "media_type": "application/pdf", "data": "JVBERi0x"}},
                                {"type": "tool_reference", "tool_name": "get_weather"},
                                {"type": "text"},
                                {"type": "search_result", "source": "s"},
                            ],
                        }
                    ],
                }
            ],
            tools=[WEATHER],
        ),
    },
    {
        "name": "tool_use_signature",
        "body": messages_body(
            messages=[
                {"role": "user", "content": "go"},
                {"role": "assistant", "content": [{"type": "tool_use", "id": "toolu_s", "name": "get_weather", "input": {"city": "Kyiv"}, "provider_specific_fields": {"signature": "sig-t"}}]},
                {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_s", "content": "mild"}]},
            ],
            tools=[WEATHER],
        ),
    },
    {
        "name": "encrypted_reasoning_stripped",
        "body": messages_body(
            messages=[
                {"role": "user", "content": "q"},
                {
                    "role": "assistant",
                    "content": [
                        {"type": "thinking", "thinking": "summary", "signature": "litellm_encrypted_reasoning:abc"},
                        {"type": "redacted_thinking", "data": "litellm_encrypted_reasoning:def"},
                        {"type": "redacted_thinking", "data": "YUdWc2JHOD0="},
                        {"type": "text", "text": "a"},
                    ],
                },
                {"role": "assistant", "content": [{"type": "redacted_thinking", "data": "litellm_encrypted_reasoning:x"}]},
                {"role": "user", "content": "q2"},
            ]
        ),
    },
    {"name": "tool_choice_tool_long_name", "body": messages_body(tools=[WEATHER], tool_choice={"type": "tool", "name": LONG_NAME})},
    {"name": "tools_empty_list", "body": messages_body(tools=[], tool_choice={"type": "auto"})},
    {"name": "user_role_with_assistant_blocks", "body": messages_body(messages=[{"role": "user", "content": [{"type": "tool_use", "id": "x", "name": "n", "input": {}}, {"type": "text", "text": "y"}]}])},
    {
        "name": "web_search_history_flattened",
        "body": messages_body(
            messages=[
                {"role": "user", "content": "search cats"},
                {
                    "role": "assistant",
                    "content": [
                        {"type": "server_tool_use", "id": "srvtoolu_1", "name": "web_search", "input": {"query": "cats"}},
                        {
                            "type": "web_search_tool_result",
                            "tool_use_id": "srvtoolu_1",
                            "content": [
                                {"type": "web_search_result", "url": "https://cats.example", "title": "Cats", "snippet": "Meow"},
                                {"type": "web_search_result", "url": "https://dogs.example"},
                            ],
                        },
                        {"type": "server_tool_use", "id": "srvtoolu_2", "name": "web_search", "input": {"query": "fail"}},
                        {"type": "web_search_tool_result", "tool_use_id": "srvtoolu_2", "content": {"type": "web_search_tool_result_error", "error_code": "too_many_requests"}},
                        {"type": "server_tool_use", "id": "srvtoolu_3", "name": "web_search", "input": {"query": "enc"}},
                        {"type": "web_search_tool_result", "tool_use_id": "srvtoolu_3", "content": [{"type": "web_search_result", "url": "u", "encrypted_content": "E"}]},
                        {"type": "web_search_tool_result", "tool_use_id": "srvtoolu_4", "content": []},
                        {"type": "text", "text": "Cats meow."},
                    ],
                },
                {"role": "user", "content": "more"},
            ]
        ),
    },
    {
        "name": "compaction_history",
        "body": messages_body(
            system="Base system.",
            messages=[
                {"role": "user", "content": "old question"},
                {"role": "assistant", "content": [{"type": "text", "text": "old answer"}, {"type": "compaction", "content": "We talked about X."}, {"type": "text", "text": "after"}]},
                {"role": "user", "content": "new question"},
            ],
        ),
    },
    {
        "name": "compaction_history_system_blocks",
        "body": messages_body(
            system=[{"type": "text", "text": "Sys block."}],
            messages=[{"role": "assistant", "content": [{"type": "compaction", "content": "Summary."}]}, {"role": "user", "content": "go"}],
        ),
    },
    {
        "name": "compaction_only_tool_results_left",
        "body": messages_body(
            messages=[
                {"role": "user", "content": "first"},
                {"role": "assistant", "content": [{"type": "compaction", "content": ""}]},
            ],
        ),
    },
    {"name": "context_management_small_history", "body": messages_body(messages=TOOL_TURN, tools=[WEATHER], context_management={"edits": [{"type": "clear_tool_uses_20250919"}]})},
    {"name": "thread_null", "body": messages_body(thread=None)},
    {"name": "reasoning_effort_param_normalized", "body": messages_body(reasoning_effort="max")},
    {"name": "reasoning_effort_param_minimal", "body": messages_body(reasoning_effort="minimal", user="explicit-user")},
    {"name": "user_param_and_metadata", "body": messages_body(user="explicit-user", metadata={"user_id": "meta-user"})},
    {"name": "safeguards_dropped", "body": messages_body(safeguards={"dangerous_tool_use": {"mode": "block"}})},
    {"name": "output_format_invalid", "body": messages_body(output_format={"type": "text"})},
    {"name": "top_level_cache_control", "body": messages_body(cache_control={"type": "ephemeral"})},
    {"name": "tool_input_schema_null", "body": messages_body(tools=[{"name": "n", "input_schema": None, "description": None}])},
    # rejections
    {"name": "reject_audio_modality", "body": messages_body(modalities=["text", "audio"])},
    {"name": "reject_audio_param", "body": messages_body(audio={"voice": "alloy", "format": "wav"})},
    {"name": "reject_metadata_string", "body": messages_body(metadata="x")},
    {"name": "reject_tool_choice_no_type", "body": messages_body(tools=[WEATHER], tool_choice={"name": "get_weather"})},
    {"name": "reject_thinking_budget_bool", "body": messages_body(thinking={"type": "enabled", "budget_tokens": True})},
    {"name": "reject_thinking_budget_string", "body": messages_body(thinking={"type": "enabled", "budget_tokens": "2048"})},
    {"name": "reject_eager_non_bool", "body": messages_body(tools=[dict(WEATHER, eager_input_streaming="yes")])},
    {"name": "reject_non_string_user_text", "body": messages_body(messages=[{"role": "user", "content": [{"type": "text", "text": 5}]}])},
    {"name": "reject_non_string_tool_result_text", "body": messages_body(messages=TOOL_TURN[:2] + [{"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_01", "content": [{"type": "text", "text": ["x"]}]}]}])},
    {"name": "reject_non_string_system_text", "body": messages_body(system=[{"type": "text", "text": 1}])},
    {"name": "reject_all_empty", "body": messages_body(messages=[{"role": "user", "content": [{"type": "text", "text": ""}]}])},
    {"name": "reject_bad_role", "body": messages_body(messages=[{"role": "tool", "content": "x"}])},
    {"name": "reject_thread", "body": messages_body(thread={"type": "new"})},
    {"name": "reject_thread_continue", "body": messages_body(thread={"type": "continue", "previous_message_id": "msg_1"})},
    {"name": "reject_empty_messages", "body": messages_body(messages=[])},
    # malformed bodies: LiteLLM's Python errors, mapped by the proxy
    {"name": "reject_missing_max_tokens", "body": without(messages_body(), "max_tokens")},
    {"name": "reject_missing_messages", "body": without(messages_body(), "messages")},
    {"name": "reject_missing_both", "body": without(messages_body(), "max_tokens", "messages")},
    {"name": "reject_messages_string", "body": messages_body(messages="hi")},
    {"name": "reject_message_not_object", "body": messages_body(messages=["hi"])},
    {"name": "reject_message_without_role", "body": messages_body(messages=[{"content": "hi"}])},
    {"name": "reject_user_block_not_object", "body": messages_body(messages=[{"role": "user", "content": ["hi", {"type": "text", "text": "x"}]}])},
    {"name": "reject_tool_type_null", "body": messages_body(tools=[{"name": "a", "type": None, "input_schema": {}}])},
    {"name": "reject_tool_not_object", "body": messages_body(tools=["x"])},
    {"name": "reject_tools_object", "body": messages_body(tools={"name": "a"})},
    {"name": "reject_tool_choice_string", "body": messages_body(tool_choice="auto")},
    {"name": "reject_thinking_string", "body": messages_body(thinking="x")},
    {"name": "reject_tool_use_name_number", "body": messages_body(messages=[{"role": "user", "content": "q"}, {"role": "assistant", "content": [{"type": "tool_use", "id": "t", "name": 5, "input": {}}]}])},
    {"name": "reject_metadata_list", "body": messages_body(metadata=[1])},
    {"name": "reject_metadata_empty_string", "body": messages_body(metadata="")},
    {"name": "reject_metadata_zero", "body": messages_body(metadata=0)},
    {"name": "reject_metadata_user_id_list", "body": messages_body(metadata={"user_id": ["a"]})},
    {"name": "reject_mcp_servers_not_list", "body": messages_body(mcp_servers={"name": "x"})},
    {"name": "system_not_text", "body": messages_body(system=5)},
    {"name": "max_tokens_string", "body": messages_body(max_tokens="5")},
    {"name": "max_tokens_null", "body": messages_body(max_tokens=None)},
    {"name": "assistant_block_not_object", "body": messages_body(messages=[{"role": "user", "content": "q"}, {"role": "assistant", "content": [5, "plain", {"type": "text", "text": "t"}]}])},
    {"name": "tool_name_number", "body": messages_body(tools=[{"name": 5, "input_schema": {}}])},
    {"name": "stop_sequences_string", "body": messages_body(stop_sequences="END")},
    {"name": "temperature_null", "body": messages_body(temperature=None)},
    {"name": "thinking_disabled_with_summary", "body": messages_body(thinking={"type": "disabled", "summary": "auto"})},
    {"name": "thinking_enabled_with_summary", "body": messages_body(thinking={"type": "enabled", "budget_tokens": 3000, "summary": "detailed"})},
    {"name": "thinking_enabled_with_summary_reasoning_param", "body": messages_body(thinking={"type": "enabled", "budget_tokens": 1500}, reasoning_effort={"effort": "max", "summary": "auto"})},
    {"name": "output_config_effort_unknown_within_budget", "body": messages_body(thinking={"type": "enabled", "budget_tokens": 5000}, output_config={"effort": "bogus"})},
    {"name": "output_config_effort_lower_than_budget", "body": messages_body(thinking={"type": "enabled", "budget_tokens": 5000}, output_config={"effort": "low"})},
    {"name": "output_config_effort_max_budget_high", "body": messages_body(thinking={"type": "enabled", "budget_tokens": 9000}, output_config={"effort": "max"})},
    {"name": "between_tools_thinking", "body": messages_body(messages=TOOL_TURN, tools=[WEATHER], thinking={"type": "between_tools"})},
    {"name": "diagnostics_forwarded", "body": messages_body(diagnostics={"x": 1})},
    {"name": "web_search_result_error_flattened", "body": messages_body(messages=[
        {"role": "user", "content": "q"},
        {"role": "assistant", "content": [
            {"type": "server_tool_use", "id": "srvtoolu_1", "name": "web_search", "input": {"query": "go"}},
            {"type": "web_search_tool_result", "tool_use_id": "srvtoolu_1", "content": {"type": "web_search_tool_result_error", "error_code": "max_uses_exceeded"}},
            {"type": "text", "text": "done"},
        ]},
        {"role": "user", "content": "more"},
    ])},
]


def chat(message, finish_reason="stop", usage=None, model="amazon.nova-pro-v1:0"):
    return {
        "id": "chatcmpl-abc",
        "created": 1700000000,
        "model": model,
        "object": "chat.completion",
        "choices": [{"index": 0, "finish_reason": finish_reason, "message": dict({"role": "assistant"}, **message)}],
        "usage": usage or {"prompt_tokens": 12, "completion_tokens": 7, "total_tokens": 19},
    }


def call(id, name, arguments, **extra):
    return dict({"id": id, "type": "function", "function": {"name": name, "arguments": arguments}}, **extra)


RESPONSE_CASES = [
    {"name": "text", "body": messages_body(), "chat": chat({"content": "Hello!"})},
    {"name": "empty_text", "body": messages_body(), "chat": chat({"content": ""})},
    {"name": "no_content", "body": messages_body(), "chat": chat({"content": None})},
    {"name": "length", "body": messages_body(), "chat": chat({"content": "cut"}, "length")},
    {"name": "content_filter", "body": messages_body(), "chat": chat({"content": "blocked"}, "content_filter")},
    {"name": "unknown_finish", "body": messages_body(), "chat": chat({"content": "x"}, "guardrail_intervened")},
    {
        "name": "tool_calls",
        "body": messages_body(tools=[WEATHER]),
        "chat": chat(
            {"content": "Checking.", "tool_calls": [call("tooluse_1", "get_weather", '{"city": "Paris"}'), call("tooluse_2", "get_weather", "")]},
            "tool_calls",
        ),
    },
    {"name": "tool_calls_only", "body": messages_body(tools=[WEATHER]), "chat": chat({"content": None, "tool_calls": [call("tooluse_1", "get_weather", '{"city":"Rome","days":[1,2]}')]}, "tool_calls")},
    {"name": "tool_call_truncated_object", "body": messages_body(tools=[WEATHER]), "chat": chat({"tool_calls": [call("tooluse_1", "get_weather", '{"a": [1, {"b": 2},')]}, "tool_calls")},
    {"name": "tool_call_non_object_args", "body": messages_body(tools=[WEATHER]), "chat": chat({"tool_calls": [call("tooluse_1", "get_weather", '[1, "x"]'), call("tooluse_2", "get_weather", "   ")]}, "tool_calls")},
    {"name": "tool_call_long_name_restored", "body": messages_body(tools=[dict(WEATHER, name=LONG_NAME)]), "chat": chat({"tool_calls": [call("tooluse_1", "a_tool_whose_name_is_far_longer_than_the_sixty_four_cha_2d66af48", "{}")]}, "tool_calls")},
    {
        "name": "tool_call_thought_signature",
        "body": messages_body(tools=[WEATHER]),
        "chat": chat({"tool_calls": [call("call_1__thought__sigabc", "get_weather", "{}"), call("call_2", "get_weather", "{}", provider_specific_fields={"thought_signature": "sig2"})]}, "tool_calls"),
    },
    {"name": "reasoning_content", "body": messages_body(), "chat": chat({"content": "Answer.", "reasoning_content": "I thought."})},
    {
        "name": "thinking_blocks",
        "body": messages_body(),
        "chat": chat(
            {
                "content": "Answer.",
                "reasoning_content": "I thought.",
                "thinking_blocks": [
                    {"type": "thinking", "thinking": "I thought.", "signature": "sig-xyz"},
                    {"type": "redacted_thinking", "data": "abc"},
                    {"type": "thinking", "thinking": "", "signature": ""},
                    {"type": "thinking", "thinking": "", "signature": "only-sig"},
                ],
            }
        ),
    },
    {"name": "refusal", "body": messages_body(), "chat": chat({"content": None, "refusal": "I can't help with that."})},
    {"name": "refusal_length", "body": messages_body(), "chat": chat({"content": "partial", "refusal": "No."}, "length")},
    {
        "name": "usage_cache",
        "body": messages_body(),
        "chat": chat(
            {"content": "ok"},
            usage={"prompt_tokens": 100, "completion_tokens": 9, "total_tokens": 109, "cache_read_input_tokens": 60, "cache_creation_input_tokens": 30},
        ),
    },
    {
        "name": "usage_cached_details",
        "body": messages_body(),
        "chat": chat({"content": "ok"}, usage={"prompt_tokens": 50, "completion_tokens": 2, "total_tokens": 52, "prompt_tokens_details": {"cached_tokens": 20}}),
    },
    {
        "name": "usage_cache_exceeds_prompt",
        "body": messages_body(),
        "chat": chat({"content": "ok"}, usage={"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12, "cache_read_input_tokens": 30}),
    },
    {"name": "usage_zero", "body": messages_body(), "chat": chat({"content": "ok"}, usage={"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0})},
    {
        "name": "usage_web_search",
        "body": messages_body(),
        "chat": chat({"content": "ok"}, usage={"prompt_tokens": 5, "completion_tokens": 1, "total_tokens": 6, "server_tool_use": {"web_search_requests": 2}}),
    },
    {"name": "claude_model", "model": CLAUDE, "body": messages_body(), "chat": chat({"content": "hi"}, model="anthropic.claude-3-7-sonnet-20250219-v1:0")},
    {"name": "tool_call_string_args", "body": messages_body(tools=[WEATHER]), "chat": chat({"tool_calls": [call("t1", "get_weather", '"' + "x" * 80 + '"')]}, "tool_calls")},
    {"name": "tool_call_null_args", "body": messages_body(tools=[WEATHER]), "chat": chat({"tool_calls": [call("t1", "get_weather", "null")]}, "tool_calls")},
    {"name": "tool_call_number_args", "body": messages_body(tools=[WEATHER]), "chat": chat({"tool_calls": [call("t1", "get_weather", "1.5")]}, "tool_calls")},
    {"name": "tool_call_long_list_args", "body": messages_body(tools=[WEATHER]), "chat": chat({"tool_calls": [call("t1", "get_weather", json.dumps(list(range(40))))]}, "tool_calls")},
    {"name": "tool_call_no_id", "body": messages_body(tools=[WEATHER]), "chat": chat({"tool_calls": [call("__thought__sig", "get_weather", "{}")]}, "tool_calls")},
    {"name": "tool_call_nested_repair", "body": messages_body(tools=[WEATHER]), "chat": chat({"tool_calls": [call("t1", "get_weather", '{"a": "x\\"}", "b": {"c": [1')]}, "tool_calls")},
    {"name": "tool_call_function_psf_signature", "body": messages_body(tools=[WEATHER]), "chat": chat({"tool_calls": [{"id": "t1", "type": "function", "function": {"name": "get_weather", "arguments": "{}", "provider_specific_fields": {"thought_signature": "fsig"}}}]}, "tool_calls")},
    {"name": "refusal_in_provider_fields", "body": messages_body(), "chat": chat({"content": "x", "provider_specific_fields": {"refusal": "Nope."}})},
    {"name": "provider_stop_reason_refusal", "body": messages_body(), "chat": chat({"content": "x", "provider_specific_fields": {"stop_reason": "refusal", "stop_details": {"type": "refusal", "category": "cyber", "explanation": "e"}}}, "content_filter")},
    {"name": "provider_stop_reason_pause_turn", "body": messages_body(), "chat": chat({"content": "x", "provider_specific_fields": {"stop_reason": "pause_turn"}})},
    {"name": "compaction_block", "body": messages_body(), "chat": chat({"content": "", "provider_specific_fields": {"compaction_blocks": [{"type": "compaction", "content": "Summary."}, {"type": "other"}]}})},
    {"name": "compaction_only", "body": messages_body(), "chat": chat({"content": None, "provider_specific_fields": {"compaction_blocks": [{"type": "compaction", "content": "S."}]}})},
    {"name": "no_usage", "body": messages_body(), "chat": {"id": "chatcmpl-nu", "created": 1700000000, "model": "m", "object": "chat.completion", "choices": [{"index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": "hi"}}]}},
    {"name": "no_choices", "body": messages_body(), "chat": {"id": "chatcmpl-nc", "created": 1700000000, "model": "m", "object": "chat.completion", "choices": [], "usage": {"prompt_tokens": 1, "completion_tokens": 0, "total_tokens": 1}}},
    {"name": "provider_refusal_invalid_stop_details", "body": messages_body(), "chat": chat({"content": "x", "refusal": "No.", "provider_specific_fields": {"stop_reason": "refusal", "stop_details": "bad"}}, "content_filter")},
    {"name": "usage_float_tokens", "body": messages_body(), "chat": chat({"content": "ok"}, usage={"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12, "prompt_tokens_details": {"cached_tokens": 4.0, "cache_write_tokens": 3}})},
]


def chunk(delta=None, finish_reason=None, usage=None, choices=True):
    c = {"id": "chatcmpl-s1", "created": 1700000000, "model": "amazon.nova-pro-v1:0", "object": "chat.completion.chunk"}
    c["choices"] = [dict({"index": 0, "delta": delta or {}}, **({"finish_reason": finish_reason} if finish_reason else {}))] if choices else []
    if usage is not None:
        c["usage"] = usage
    return c


def tc(index, id=None, name=None, arguments=None):
    t = {"index": index, "type": "function", "function": {}}
    if id is not None:
        t["id"] = id
    if name is not None:
        t["function"]["name"] = name
    if arguments is not None:
        t["function"]["arguments"] = arguments
    return t


USAGE = {"prompt_tokens": 20, "completion_tokens": 8, "total_tokens": 28}
CACHED_USAGE = {"prompt_tokens": 120, "completion_tokens": 8, "total_tokens": 128, "cache_read_input_tokens": 80, "cache_creation_input_tokens": 10}

STREAM_CASES = [
    {
        "name": "text",
        "body": messages_body(),
        "chunks": [
            chunk({"role": "assistant", "content": ""}),
            chunk({"content": "Hel"}),
            chunk({"content": "lo"}),
            chunk(finish_reason="stop"),
            chunk(usage=USAGE),
        ],
    },
    {"name": "text_usage_on_finish", "body": messages_body(), "chunks": [chunk({"content": "Hi"}), chunk(finish_reason="stop", usage=CACHED_USAGE)]},
    {"name": "text_usage_choiceless", "body": messages_body(), "chunks": [chunk({"content": "Hi"}), chunk(finish_reason="stop"), chunk(usage=USAGE, choices=False)]},
    {"name": "text_no_usage", "body": messages_body(), "chunks": [chunk({"content": "Hi"}), chunk(finish_reason="stop")]},
    {"name": "combined_content_and_finish", "body": messages_body(), "chunks": [chunk({"role": "assistant", "content": "All at once."}, "stop", usage=USAGE)]},
    {"name": "length", "body": messages_body(), "chunks": [chunk({"content": "abc"}), chunk(finish_reason="length"), chunk(usage=USAGE)]},
    {"name": "no_finish", "body": messages_body(), "chunks": [chunk({"content": "abc"})]},
    {"name": "empty", "body": messages_body(), "chunks": []},
    {"name": "only_finish", "body": messages_body(), "chunks": [chunk(finish_reason="stop"), chunk(usage=USAGE)]},
    {
        "name": "tool_call",
        "body": messages_body(tools=[WEATHER]),
        "chunks": [
            chunk({"role": "assistant", "tool_calls": [tc(0, "tooluse_a", "get_weather", "")]}),
            chunk({"tool_calls": [tc(0, arguments='{"city": ')]}),
            chunk({"tool_calls": [tc(0, arguments='"Paris"}')]}),
            chunk(finish_reason="tool_calls"),
            chunk(usage=USAGE),
        ],
    },
    {
        "name": "text_then_tool_calls",
        "body": messages_body(tools=[WEATHER]),
        "chunks": [
            chunk({"content": "Let me check."}),
            chunk({"tool_calls": [tc(0, "tooluse_a", "get_weather", '{"city":"Paris"}')]}),
            chunk({"tool_calls": [tc(1, "tooluse_b", "get_weather", "")]}),
            chunk({"tool_calls": [tc(1, arguments='{"city":"Rome"}')]}),
            chunk(finish_reason="tool_calls"),
            chunk(usage=CACHED_USAGE),
        ],
    },
    {
        "name": "parallel_tool_calls_one_chunk",
        "body": messages_body(tools=[WEATHER]),
        "chunks": [
            chunk({"tool_calls": [tc(0, "tooluse_a", "get_weather", '{"city":'), tc(1, "tooluse_b", "get_weather", '{"city":')]}),
            chunk({"tool_calls": [tc(0, arguments='"Paris"}'), tc(1, arguments='"Rome"}')]}),
            chunk(finish_reason="tool_calls"),
            chunk(usage=USAGE),
        ],
    },
    {
        "name": "tool_call_long_name",
        "body": messages_body(tools=[dict(WEATHER, name=LONG_NAME)]),
        "chunks": [
            chunk({"tool_calls": [tc(0, "tooluse_a", "a_tool_whose_name_is_far_longer_than_the_sixty_four_cha_2d66af48", "{}")]}),
            chunk(finish_reason="tool_calls"),
        ],
    },
    {
        "name": "tool_call_without_id",
        "body": messages_body(tools=[WEATHER]),
        "chunks": [chunk({"tool_calls": [tc(0, None, "get_weather", "{}")]}), chunk(finish_reason="tool_calls")],
    },
    {
        "name": "reasoning_content_then_text",
        "body": messages_body(),
        "chunks": [
            chunk({"role": "assistant", "reasoning_content": "Think"}),
            chunk({"reasoning_content": "ing..."}),
            chunk({"content": "Done."}),
            chunk(finish_reason="stop"),
            chunk(usage=USAGE),
        ],
    },
    {
        "name": "thinking_blocks_signed_at_end",
        "body": messages_body(),
        "chunks": [
            chunk({"reasoning_content": "Step 1.", "thinking_blocks": [{"type": "thinking", "thinking": "Step 1.", "signature": ""}]}),
            chunk({"reasoning_content": " Step 2.", "thinking_blocks": [{"type": "thinking", "thinking": " Step 2.", "signature": ""}]}),
            chunk({"thinking_blocks": [{"type": "thinking", "thinking": "", "signature": "sig-abc"}]}),
            chunk({"content": "Answer."}),
            chunk(finish_reason="stop"),
            chunk(usage=USAGE),
        ],
    },
    {
        "name": "thinking_every_chunk_signed",
        "body": messages_body(),
        "chunks": [
            chunk({"reasoning_content": "A", "thinking_blocks": [{"type": "thinking", "thinking": "A", "signature": "s1"}]}),
            chunk({"reasoning_content": "B", "thinking_blocks": [{"type": "thinking", "thinking": "B", "signature": "s2"}]}),
            chunk({"content": "Out."}),
            chunk(finish_reason="stop"),
        ],
    },
    {
        "name": "redacted_thinking",
        "body": messages_body(),
        "chunks": [
            chunk({"thinking_blocks": [{"type": "redacted_thinking", "data": "opaque-bytes"}]}),
            chunk({"content": "Visible."}),
            chunk(finish_reason="stop"),
        ],
    },
    {
        "name": "reasoning_then_tool_call",
        "body": messages_body(tools=[WEATHER]),
        "chunks": [
            chunk({"reasoning_content": "Need weather."}),
            chunk({"tool_calls": [tc(0, "tooluse_a", "get_weather", "")]}),
            chunk({"tool_calls": [tc(0, arguments='{"city":"Oslo"}')]}),
            chunk(finish_reason="tool_calls"),
            chunk(usage=USAGE),
        ],
    },
    {
        "name": "combined_reasoning_text_tool_and_finish",
        "body": messages_body(tools=[WEATHER]),
        "chunks": [
            chunk(
                {"role": "assistant", "reasoning_content": "Hmm.", "content": "Calling.", "tool_calls": [tc(0, "tooluse_a", "get_weather", '{"city":"Lima"}')]},
                "tool_calls",
                usage=USAGE,
            )
        ],
    },
    {"name": "empty_deltas_skipped", "body": messages_body(), "chunks": [chunk({"role": "assistant"}), chunk({"content": ""}), chunk({"content": "x"}), chunk({"content": ""}), chunk(finish_reason="stop")]},
    {"name": "refusal_delta", "body": messages_body(), "chunks": [chunk({"refusal": "I can't."}), chunk(finish_reason="stop")]},
    {"name": "content_filter", "body": messages_body(), "chunks": [chunk({"content": "partial"}), chunk(finish_reason="content_filter"), chunk(usage=USAGE)]},
    {"name": "trailing_chunks_after_usage", "body": messages_body(), "chunks": [chunk({"content": "a"}), chunk(finish_reason="stop"), chunk(usage=USAGE), chunk({"content": "late"})]},
    {
        "name": "parallel_tool_calls_across_chunks",
        "body": messages_body(tools=[WEATHER]),
        "chunks": [
            chunk({"tool_calls": [tc(0, "tooluse_a", "get_weather", '{"ci'), tc(1, "tooluse_b", "get_weather", '{"ci'), tc(2, "tooluse_c", "get_weather", "")]}),
            chunk({"tool_calls": [tc(0, arguments='ty":"A"}'), tc(1, arguments='ty":"B"}'), tc(2, arguments='{"city":"C"}')]}),
            chunk({"content": "after"}),
            chunk({"tool_calls": [tc(3, "tooluse_d", "get_weather", "{}"), tc(4, "tooluse_e", "get_weather", "{}")]}),
            chunk(finish_reason="tool_calls"),
            chunk(usage=USAGE),
        ],
    },
    {
        "name": "fake_stream_unsigned_thinking_text_tool_finish",
        "body": messages_body(tools=[WEATHER]),
        "chunks": [
            chunk(
                {
                    "role": "assistant",
                    "thinking_blocks": [{"type": "thinking", "thinking": "plan", "signature": ""}, {"type": "thinking", "thinking": " more"}],
                    "content": "Answer.",
                    "tool_calls": [tc(0, "t1", "get_weather", '{"city": "Paris"}')],
                },
                finish_reason="tool_calls",
                usage=USAGE,
            )
        ],
    },
    {"name": "usage_chunk_with_empty_choice", "body": messages_body(), "chunks": [chunk({"content": "a"}), chunk(finish_reason="stop"), chunk({}, usage=CACHED_USAGE)]},
    {"name": "usage_chunk_with_text_choice", "body": messages_body(), "chunks": [chunk({"content": "a"}), chunk(finish_reason="stop"), chunk({"content": "b"}, usage=USAGE)]},
    {"name": "choiceless_usage_without_held_stop", "body": messages_body(), "chunks": [chunk(usage=USAGE, choices=False), chunk({"content": "a"}), chunk(finish_reason="stop")]},
    {"name": "refusal_in_provider_fields", "body": messages_body(), "chunks": [chunk({"content": "ok "}), chunk({"provider_specific_fields": {"refusal": "No way."}}), chunk(finish_reason="stop"), chunk(usage=USAGE)]},
    {"name": "refusal_then_max_tokens", "body": messages_body(), "chunks": [chunk({"refusal": "No."}), chunk(finish_reason="length")]},
    {"name": "provider_stop_reason_pause_turn", "body": messages_body(), "chunks": [chunk({"content": "x", "provider_specific_fields": {"stop_reason": "pause_turn"}}), chunk(finish_reason="stop")]},
    {"name": "provider_refusal_stop_details", "body": messages_body(), "chunks": [chunk({"content": "x", "provider_specific_fields": {"stop_reason": "refusal", "stop_details": {"type": "refusal", "category": "bio", "explanation": None}}}), chunk(finish_reason="content_filter")]},
    {
        "name": "thinking_block_indexes",
        "body": messages_body(),
        "chunks": [
            chunk({"thinking_blocks": [{"type": "thinking", "thinking": "a", "signature": "", "index": 0}]}),
            chunk({"thinking_blocks": [{"type": "thinking", "thinking": "", "signature": "s0", "index": 0}]}),
            chunk({"thinking_blocks": [{"type": "thinking", "thinking": "b", "signature": "", "index": 1}]}),
            chunk({"thinking_blocks": [{"type": "thinking", "thinking": "", "signature": "s1", "index": 1}]}),
            chunk({"content": "Out."}),
            chunk(finish_reason="stop"),
        ],
    },
    {
        "name": "two_thinking_blocks_one_chunk",
        "body": messages_body(),
        "chunks": [
            chunk({"role": "assistant", "thinking_blocks": [{"type": "thinking", "thinking": "x", "signature": "sx"}, {"type": "redacted_thinking", "data": "r"}]}),
            chunk({"content": "y"}),
            chunk(finish_reason="stop"),
        ],
    },
    {"name": "unsigned_thinking_then_text", "body": messages_body(), "chunks": [chunk({"thinking_blocks": [{"type": "thinking", "thinking": "plan"}]}), chunk({"content": "z"}), chunk(finish_reason="stop")]},
    {"name": "reasoning_details_only_skipped", "body": messages_body(), "chunks": [chunk({"reasoning_details": [{"type": "reasoning.encrypted", "data": "x"}]}), chunk({"content": "z"}), chunk(finish_reason="stop")]},
    {
        "name": "multi_choice_chunk",
        "body": messages_body(),
        "chunks": [
            {"id": "chatcmpl-s1", "created": 1700000000, "model": "m", "object": "chat.completion.chunk", "choices": [{"index": 0, "delta": {"content": "a"}}, {"index": 1, "delta": {"content": "b"}}]},
            {"id": "chatcmpl-s1", "created": 1700000000, "model": "m", "object": "chat.completion.chunk", "choices": [{"index": 1, "delta": {}, "finish_reason": "stop"}]},
            chunk(finish_reason="stop"),
        ],
    },
    {"name": "tool_call_thought_signature", "body": messages_body(tools=[WEATHER]), "chunks": [chunk({"tool_calls": [tc(0, "call_1__thought__sigq", "get_weather", "{}")]}), chunk(finish_reason="tool_calls")]},
    {"name": "text_after_tool_call", "body": messages_body(tools=[WEATHER]), "chunks": [chunk({"tool_calls": [tc(0, "t0", "get_weather", "{}")]}), chunk({"content": "and text"}), chunk(finish_reason="stop")]},
]
