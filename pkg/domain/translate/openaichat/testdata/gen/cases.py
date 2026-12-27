"""The cases gen.py runs through LiteLLM: Chat Completions calls on OpenAI models, OpenAI's replies, streams and errors."""

HI = [{"role": "user", "content": "hi"}]
SYSTEM_HI = [{"role": "system", "content": "be brief"}, {"role": "user", "content": "hi"}]
DEVELOPER_HI = [{"role": "developer", "content": "be brief"}, {"role": "user", "content": "hi"}]
WEATHER = {
    "type": "function",
    "function": {
        "name": "get_weather",
        "description": "Get the weather",
        "parameters": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]},
    },
}
COMPLEX_TOOL = {
    "type": "function",
    "function": {
        "name": "lookup",
        "parameters": {
            "type": "object",
            "properties": {
                "id": {"anyOf": [{"type": "string"}, {"type": "integer"}]},
                "code": {"type": "string", "pattern": "^(?<year>[0-9]{4})$"},
                "zip": {"type": "string", "pattern": "^[0-9]{5}$"},
            },
            "anyOf": [{"required": ["id"]}, {"required": ["code"]}],
        },
    },
}
JSON_SCHEMA = {
    "type": "json_schema",
    "json_schema": {
        "name": "answer",
        "strict": True,
        "schema": {"type": "object", "properties": {"a": {"type": "string"}}, "required": ["a"], "additionalProperties": False},
    },
}
CC = {"type": "ephemeral"}

# Models named as LiteLLM's cost map names OpenAI's, by the config LiteLLM picks for them, and names it does not know.
GPT = ("gpt-4.1", "gpt-4o", "gpt-4", "gpt-3.5-turbo-16k", "gpt-audio", "gpt-4o-search-preview", "gpt-5-chat-latest",
       "my-model")
GPT5 = ("gpt-5", "gpt-5-mini", "gpt-5-chat", "gpt-5-search-api", "gpt-5.1", "gpt-5.2", "gpt-5.4", "gpt-5.5", "gpt-5.6",
        "chat-latest", "gpt-6-sol", "gpt-5-my-alias")
OSERIES = ("o1", "o3-mini", "o3", "o4-mini", "o1-mini")
ALL = GPT + GPT5 + OSERIES


def _case(name, model, params=None, messages=HI, **extra):
    return dict(name=name, model=model, messages=messages, params=params or {}, **extra)


PARAM_CASES = []
for m in ALL:
    PARAM_CASES += [
        _case(f"params/{m}/plain", m),
        _case(f"params/{m}/max_tokens", m, {"max_tokens": 100}),
        _case(f"params/{m}/max_completion_tokens", m, {"max_completion_tokens": 100}),
        _case(f"params/{m}/temperature", m, {"temperature": 0.2}),
        _case(f"params/{m}/temperature_one", m, {"temperature": 1}),
        _case(f"params/{m}/top_p", m, {"top_p": 0.5}),
        _case(f"params/{m}/stop", m, {"stop": ["x"]}),
        _case(f"params/{m}/system", m, messages=SYSTEM_HI),
        _case(f"params/{m}/developer", m, messages=DEVELOPER_HI),
        _case(f"params/{m}/tools", m, {"tools": [WEATHER], "tool_choice": "auto"}),
        _case(f"params/{m}/tool_choice_without_tools", m, {"tool_choice": "auto"}),
        _case(f"params/{m}/parallel_tool_calls", m, {"tools": [WEATHER], "parallel_tool_calls": False}),
        _case(f"params/{m}/functions", m, {"functions": [WEATHER["function"]], "function_call": "auto"}),
        _case(f"params/{m}/response_format_json_schema", m, {"response_format": JSON_SCHEMA}),
        _case(f"params/{m}/response_format_json_object", m, {"response_format": {"type": "json_object"}}),
        _case(f"params/{m}/logprobs", m, {"logprobs": True, "top_logprobs": 2}),
        _case(f"params/{m}/user", m, {"user": "u-1"}),
        _case(f"params/{m}/web_search_options", m, {"web_search_options": {"search_context_size": "low"}}),
        _case(f"params/{m}/presence_penalty", m, {"presence_penalty": 0.5, "frequency_penalty": 0.5}),
        _case(f"params/{m}/logit_bias", m, {"logit_bias": {"50256": -100}}),
        _case(f"params/{m}/seed_n", m, {"seed": 7, "n": 2}),
        _case(f"params/{m}/n_one", m, {"n": 1}),
        _case(f"params/{m}/modalities_audio", m, {"modalities": ["text", "audio"], "audio": {"voice": "alloy", "format": "wav"}}),
        _case(f"params/{m}/prediction", m, {"prediction": {"type": "content", "content": "x"}}),
        _case(f"params/{m}/verbosity", m, {"verbosity": "low"}),
        _case(f"params/{m}/prompt_cache", m, {"prompt_cache_key": "k", "prompt_cache_retention": "24h"}),
        _case(f"params/{m}/service_tier", m, {"service_tier": "priority", "safety_identifier": "s", "store": True}),
        _case(f"params/{m}/metadata", m, {"metadata": {"a": "b"}}),
        _case(f"params/{m}/thinking", m, {"thinking": {"type": "enabled", "budget_tokens": 1024}}),
        _case(f"params/{m}/extra_fields", m, {"foo": "bar", "top_k": 5}),
        _case(f"params/{m}/temperature_drop", m, {"temperature": 0.2, "top_p": 0.5, "logprobs": True}, drop_params=True),
        _case(f"params/{m}/unsupported_drop", m,
              {"presence_penalty": 0.5, "stop": ["x"], "logit_bias": {"1": 1}, "verbosity": "low", "max_tokens": 9},
              drop_params=True),
    ]
    for effort in ("none", "minimal", "low", "medium", "high", "xhigh", "max"):
        PARAM_CASES.append(_case(f"params/{m}/reasoning_effort_{effort}", m, {"reasoning_effort": effort}))
        PARAM_CASES.append(
            _case(f"params/{m}/reasoning_effort_{effort}_drop", m, {"reasoning_effort": effort}, drop_params=True)
        )
    for effort in ("none", "low"):
        PARAM_CASES += [
            _case(f"params/{m}/reasoning_effort_{effort}_temperature", m, {"reasoning_effort": effort, "temperature": 0.3}),
            _case(f"params/{m}/reasoning_effort_{effort}_logprobs", m, {"reasoning_effort": effort, "logprobs": True}),
        ]
    PARAM_CASES.append(
        _case(f"params/{m}/reasoning_effort_object", m, {"reasoning_effort": {"effort": "low"}})
    )
    PARAM_CASES.append(
        _case(f"params/{m}/reasoning_effort_summary", m, {"reasoning_effort": {"effort": "low", "summary": "auto"}})
    )

# allowed_openai_params: parameters the call sends whatever the model takes, by themselves and under drop_params
ALLOWED = {"reasoning_effort": "low", "top_p": 0.5, "temperature": 0.2, "logprobs": True, "stop": ["x"], "max_tokens": 9,
           "thinking": {"type": "enabled", "budget_tokens": 2000}, "verbosity": "low", "web_search_options": {"search_context_size": "low"},
           "context_management": [{"type": "compaction"}], "include_server_side_tool_invocations": True,
           "prompt_cache_retention": "24h", "parallel_tool_calls": True, "response_format": JSON_SCHEMA, "functions": [WEATHER["function"]],
           "audio": {"voice": "alloy", "format": "wav"}}
for m in ("gpt-4.1", "gpt-5", "gpt-5-search-api", "o3-mini"):
    for name, value in ALLOWED.items():
        for drop in (False, True):
            PARAM_CASES.append(_case(f"allowed/{m}/{name}{'_drop' * drop}", m, {name: value, "allowed_openai_params": [name]}, drop_params=drop))
    PARAM_CASES.append(_case(f"allowed/{m}/reasoning_effort_none", m, {"reasoning_effort": "none", "allowed_openai_params": ["reasoning_effort"]}))
    PARAM_CASES.append(_case(f"allowed/{m}/reasoning_effort_none_drop", m,
                             {"reasoning_effort": "none", "allowed_openai_params": ["reasoning_effort"]}, drop_params=True))
for name, allowed in {"text": "stop, reasoning_effort", "object": {"reasoning_effort": False}, "number": 1, "mixed": [1, "reasoning_effort"],
                      "nested": [["reasoning_effort"]], "other": ["stop"], "null": None, "empty": []}.items():
    PARAM_CASES.append(_case(f"allowed/form/{name}", "gpt-4.1", {"reasoning_effort": "low", "allowed_openai_params": allowed}))

# model_info.reasoning_effort_levels: the levels a deployment declares, which an effort (or a thinking budget) is rounded to
LEVELS = {"low_high": ["high", "low"], "none_medium": ["none", "medium", "bogus"], "empty": [], "text": "low"}
for m in ("gpt-4.1", "gpt-5", "o3-mini"):
    for levels, declared in LEVELS.items():
        info = {"reasoning_effort_levels": declared}
        for effort in ("none", "minimal", "medium", "max", "default", "bogus"):
            for drop in (False, True):
                PARAM_CASES.append(_case(f"levels/{m}/{levels}/{effort}{'_drop' * drop}", m, {"reasoning_effort": effort}, model_info=info,
                                         drop_params=drop))
    info = {"reasoning_effort_levels": ["low", "high"]}
    for name, params in {
        "object": {"reasoning_effort": {"effort": "medium"}},
        "object_default": {"reasoning_effort": {"effort": "default"}},
        "thinking": {"thinking": {"type": "enabled", "budget_tokens": 3000}},
        "thinking_none": {"thinking": {"type": "disabled"}},
        "thinking_adaptive": {"thinking": {"type": "adaptive"}},
        "thinking_text_budget": {"thinking": {"type": "enabled", "budget_tokens": "x"}},
        "thinking_and_effort": {"thinking": {"type": "enabled", "budget_tokens": 9000}, "reasoning_effort": "minimal"},
        "thinking_and_default": {"thinking": {"type": "enabled", "budget_tokens": 9000}, "reasoning_effort": "default"},
        "thinking_and_bogus": {"thinking": {"type": "enabled", "budget_tokens": 9000}, "reasoning_effort": "bogus"},
        "output_config": {"output_config": {"effort": "medium", "x": 1}},
        "output_config_alone": {"output_config": {"effort": "default"}},
        "output_config_and_thinking": {"output_config": {"effort": "medium"}, "thinking": {"type": "enabled", "budget_tokens": 1}},
        "temperature": {"reasoning_effort": "medium", "temperature": 0.3},
        "top_p": {"reasoning_effort": "medium", "top_p": 0.3},
    }.items():
        for drop in (False, True):
            PARAM_CASES.append(_case(f"levels/{m}/with/{name}{'_drop' * drop}", m, params, model_info=info, drop_params=drop))
    for rounding in ("down", " DOWN ", "up", "bogus", 1):
        PARAM_CASES.append(_case(f"levels/{m}/rounding/{rounding}", m, {"reasoning_effort": "medium"},
                                 model_info=dict(info, reasoning_effort_rounding=rounding)))

# base_model: get_supported_openai_params adds the parameters of the base model's (by the model's config)
for m, base in (("my-model", "gpt-4.1"), ("my-model", "gpt-5"), ("gpt-4.1", "gpt-5"), ("my-model", "o3-mini"),
                ("o3-mini", "gpt-4.1"), ("gpt-5", "gpt-4.1")):
    for name, params in (("reasoning_effort", {"reasoning_effort": "low"}), ("user", {"user": "u"}),
                         ("top_p", {"top_p": 0.5}), ("max_tokens", {"max_tokens": 9})):
        PARAM_CASES.append(_case(f"base_model/{m}/{base}/{name}", m, params, base_model=base))

# messages LiteLLM rewrites for OpenAI
IMAGE_PARTS = [
    {"type": "text", "text": "look"},
    {"type": "image_url", "image_url": "https://example.com/a.png"},
    {"type": "image_url", "image_url": {"url": "https://example.com/b.png", "detail": "low", "format": "image/png"}},
    {"type": "file", "file": {"file_data": "data:application/pdf;base64,JVBERi0=", "format": "application/pdf", "detail": "high"}},
    {"type": "file", "file": {"file_id": "file-abc", "filename": "a.pdf"}},
    {"type": "input_audio", "input_audio": {"data": "UklGRg==", "format": "wav"}},
]
TOOL_CALL = {"role": "assistant", "content": None,
             "tool_calls": [{"id": "c1", "type": "function", "function": {"name": "shot", "arguments": "{}"}}]}
for m in ("gpt-4.1", "gpt-5.6", "o3-mini", "o1"):
    PARAM_CASES += [
        _case(f"messages/{m}/developer_and_system", m,
              messages=[{"role": "developer", "content": "d"}, {"role": "system", "content": "s"},
                        {"role": "user", "content": "hi"}, {"role": "developer", "content": "later"}]),
        _case(f"messages/{m}/system_parts", m,
              messages=[{"role": "system", "content": [{"type": "text", "text": "s"}]}, {"role": "user", "content": "hi"}]),
        _case(f"messages/{m}/complex_tool_schema", m, {"tools": [COMPLEX_TOOL]}),
        _case(f"messages/{m}/tool_anthropic_keys", m, {"tools": [dict(WEATHER, input_examples=[{"city": "x"}],
                                                                      function=dict(WEATHER["function"], eager_input_streaming=True))]}),
        _case(f"messages/{m}/images_files", m, messages=[{"role": "user", "content": IMAGE_PARTS}]),
        _case(f"messages/{m}/tool_message_image", m,
              messages=[{"role": "user", "content": "look"}, TOOL_CALL,
                        {"role": "tool", "tool_call_id": "c1", "content": [
                            {"type": "text", "text": "here"},
                            {"type": "image_url", "image_url": {"url": "data:image/png;base64,iVBORw0KGgo="}}]}]),
        _case(f"messages/{m}/tool_message_only_image", m,
              messages=[{"role": "user", "content": "look"}, TOOL_CALL,
                        {"role": "tool", "tool_call_id": "c1", "content": [
                            {"type": "image_url", "image_url": {"url": "data:image/png;base64,iVBORw0KGgo="}}]},
                        {"role": "user", "content": "and?"}]),
        _case(f"messages/{m}/tool_reference", m,
              messages=[{"role": "user", "content": "look"}, TOOL_CALL,
                        {"role": "tool", "tool_call_id": "c1", "content": [
                            {"type": "tool_reference", "tool_name": "x"}]}]),
        _case(f"messages/{m}/assistant_thinking_blocks", m,
              messages=[{"role": "user", "content": "hi"},
                        {"role": "assistant", "content": "ok", "reasoning_content": "hm",
                         "thinking_blocks": [{"type": "thinking", "thinking": "hm", "signature": "s"}]},
                        {"role": "user", "content": "again"}]),
        _case(f"messages/{m}/assistant_function_call", m,
              messages=[{"role": "user", "content": "hi"},
                        {"role": "assistant", "content": None, "function_call": {"name": "f", "arguments": "{}"}},
                        {"role": "function", "name": "f", "content": "1"}]),
        _case(f"messages/{m}/null_fields", m,
              messages=[{"role": "user", "content": "hi", "name": None}, {"role": "assistant", "content": "a", "tool_calls": None},
                        {"role": "user", "content": "again"}]),
        _case(f"messages/{m}/cache_control_parts", m, {"tools": [dict(WEATHER, cache_control=CC)]},
              messages=[{"role": "system", "content": [{"type": "text", "text": "sys", "cache_control": CC}]},
                        {"role": "user", "content": [{"type": "text", "text": "a"},
                                                     {"type": "text", "text": "b", "cache_control": dict(CC, ttl="1h")}]}]),
        _case(f"messages/{m}/cache_control_message", m,
              messages=[{"role": "system", "content": "sys", "cache_control": CC},
                        {"role": "user", "content": "hi", "cache_control": CC}]),
        _case(f"messages/{m}/cache_control_assistant", m,
              messages=[{"role": "user", "content": "hi"},
                        {"role": "assistant", "content": [{"type": "text", "text": "a", "cache_control": CC}]},
                        {"role": "user", "content": [{"type": "text", "text": "b", "cache_control": CC}]}]),
        _case(f"messages/{m}/prompt_cache_breakpoint", m,
              messages=[{"role": "user", "content": [{"type": "text", "text": "a",
                                                      "prompt_cache_breakpoint": {"mode": "explicit", "ttl": "30m"}}]}]),
        _case(f"messages/{m}/prompt_cache_breakpoint_drop", m, drop_params=True,
              messages=[{"role": "user", "content": [{"type": "text", "text": "a",
                                                      "prompt_cache_breakpoint": {"mode": "explicit", "ttl": "12h"}}]}]),
    ]

USAGE = {"prompt_tokens": 9, "completion_tokens": 5, "total_tokens": 14}


def _reply(message, finish="stop", usage=USAGE, **extra):
    r = {
        "id": "chatcmpl-1",
        "object": "chat.completion",
        "created": 1700000000,
        "model": "gpt-4.1-2025-04-14",
        "system_fingerprint": "fp_1",
        "service_tier": "default",
        "choices": [{"index": 0, "finish_reason": finish, "logprobs": None, "message": message}],
        "usage": usage,
    }
    r.update(extra)
    return r


RESPONSE_CASES = [
    _case("text", "gpt-4.1", reply=_reply({"role": "assistant", "content": "Hello!", "refusal": None, "annotations": []})),
    _case(
        "tool_calls",
        "gpt-4.1",
        reply=_reply(
            {
                "role": "assistant",
                "content": None,
                "tool_calls": [
                    {"id": "call_1", "type": "function", "function": {"name": "get_weather", "arguments": '{"city":"Paris"}'}},
                    {"id": "call_2", "type": "function", "function": {"name": "get_weather", "arguments": '{"city":"Oslo"}'}},
                ],
            },
            finish="tool_calls",
        ),
    ),
    _case(
        "tool_calls_finish_stop",
        "gpt-4.1",
        reply=_reply({"role": "assistant", "content": None, "tool_calls": [
            {"id": "call_1", "type": "function", "function": {"name": "get_weather", "arguments": "{}"}}]}),
    ),
    _case(
        "custom_tool_call",
        "gpt-5",
        reply=_reply({"role": "assistant", "content": None, "tool_calls": [
            {"id": "call_1", "type": "custom", "custom": {"name": "grammar", "input": "x"}}]}, finish="tool_calls"),
    ),
    _case("refusal", "gpt-4.1", reply=_reply({"role": "assistant", "content": None, "refusal": "I can't."})),
    _case("length", "gpt-4.1", reply=_reply({"role": "assistant", "content": "Hel"}, finish="length")),
    _case("content_filter", "gpt-4.1", reply=_reply({"role": "assistant", "content": None}, finish="content_filter")),
    _case("null_finish", "gpt-4.1", reply=_reply({"role": "assistant", "content": "x"}, finish=None)),
    _case(
        "annotations",
        "gpt-4o-search-preview",
        reply=_reply({"role": "assistant", "content": "See x.", "annotations": [
            {"type": "url_citation", "url_citation": {"url": "https://x", "title": "X", "start_index": 4, "end_index": 5}}]}),
    ),
    _case(
        "audio",
        "gpt-audio",
        reply=_reply({"role": "assistant", "content": None, "audio": {
            "id": "audio_1", "data": "UklGRg==", "expires_at": 1700003600, "transcript": "hi"}}),
    ),
    _case(
        "logprobs",
        "gpt-4.1",
        reply=dict(_reply({"role": "assistant", "content": "hi"}), choices=[{
            "index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": "hi"},
            "logprobs": {"content": [{"token": "hi", "logprob": -0.1, "bytes": [104, 105], "top_logprobs": []}], "refusal": None}}]),
    ),
    _case(
        "n_two",
        "gpt-4.1",
        reply=dict(_reply({"role": "assistant", "content": "a"}), choices=[
            {"index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": "a"}},
            {"index": 1, "finish_reason": "length", "message": {"role": "assistant", "content": "b"}}]),
    ),
    _case(
        "reasoning_content",
        "gpt-5",
        reply=_reply({"role": "assistant", "content": "ok", "reasoning_content": "thought"}),
    ),
    _case(
        "extra_message_field",
        "gpt-4.1",
        reply=_reply({"role": "assistant", "content": "ok", "custom_field": {"a": 1}}),
    ),
    _case(
        "multi_tool_use_parallel",
        "gpt-4.1",
        reply=_reply({"role": "assistant", "content": None, "tool_calls": [
            {"id": "call_1", "type": "function", "function": {"name": "multi_tool_use.parallel", "arguments":
                '{"tool_uses":[{"recipient_name":"functions.get_weather","parameters":{"city":"Paris"}},'
                '{"recipient_name":"functions.get_weather","parameters":{"city":"Oslo"}}]}'}}]}, finish="tool_calls"),
    ),
    _case(
        "usage_details",
        "gpt-5-mini",
        reply=_reply(
            {"role": "assistant", "content": "ok"},
            usage={
                "prompt_tokens": 2000,
                "completion_tokens": 300,
                "total_tokens": 2300,
                "prompt_tokens_details": {"cached_tokens": 1024, "audio_tokens": 0},
                "completion_tokens_details": {
                    "reasoning_tokens": 256,
                    "audio_tokens": 0,
                    "accepted_prediction_tokens": 0,
                    "rejected_prediction_tokens": 0,
                },
            },
            model="gpt-5-mini-2025-08-07",
        ),
    ),
    _case("think_tags", "gpt-4.1", reply=_reply({"role": "assistant", "content": "<think>hmm</think>answer"})),
    _case("reasoning_field", "gpt-4.1", reply=_reply({"role": "assistant", "content": "ok", "reasoning": "r"})),
    _case(
        "provider_annotations",
        "gpt-4.1",
        reply=_reply({"role": "assistant", "content": "See x.", "annotations": [
            {"type": "url_citation", "url_citation": {"url": "https://x", "title": "X", "start_index": 4, "end_index": 5}},
            {"type": "file_citation", "file_id": "f1"}]}),
    ),
    _case(
        "only_provider_annotations",
        "gpt-4.1",
        reply=_reply({"role": "assistant", "content": "x", "annotations": [{"type": "file_citation", "file_id": "f1"}]}),
    ),
    _case(
        "images",
        "gpt-4.1",
        reply=_reply({"role": "assistant", "content": "x", "images": [
            {"type": "image_url", "image_url": {"url": "data:image/png;base64,AA=="}}]}),
    ),
    _case(
        "message_provider_specific_fields",
        "gpt-4.1",
        reply=_reply({"role": "assistant", "content": "x", "provider_specific_fields": {"a": 1}, "extra": None}),
    ),
    _case(
        "choice_extra_fields",
        "gpt-4.1",
        reply=dict(_reply({"role": "assistant", "content": "x"}), choices=[
            {"index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": "x"},
             "content_filter_results": {"hate": {"filtered": False}}, "seq": None}]),
    ),
    _case(
        "multi_tool_use_parallel_mixed",
        "gpt-4.1",
        reply=_reply({"role": "assistant", "content": None, "tool_calls": [
            {"id": "call_0", "type": "function", "function": {"name": "get_time", "arguments": '{"tz":"UTC"}'}},
            {"id": "call_1", "type": "function", "function": {"name": "multi_tool_use.parallel", "arguments":
                '{"tool_uses":[{"recipient_name":"functions.get_weather","parameters":{"z":1.50,"a":"\u00e9","n":[true,null]}},'
                '{"recipient_name":"get_time","parameters":{}}]}'}}]}, finish="tool_calls"),
    ),
    _case(
        "multi_tool_use_parallel_bad_json",
        "gpt-4.1",
        reply=_reply({"role": "assistant", "content": None, "tool_calls": [
            {"id": "call_0", "type": "function", "function": {"name": "get_time", "arguments": '{"tz":'}},
            {"id": "call_1", "type": "function", "function": {"name": "multi_tool_use.parallel", "arguments":
                '{"tool_uses":[{"recipient_name":"functions.get_weather","parameters":{"city":"Paris"}}]}'}}]},
            finish="tool_calls"),
    ),
    _case(
        "thinking_blocks",
        "gpt-4.1",
        reply=_reply({"role": "assistant", "content": "x", "thinking_blocks": [{"type": "thinking", "thinking": "t", "signature": "s"}]}),
    ),
    _case("no_usage", "gpt-4.1", reply={k: v for k, v in _reply({"role": "assistant", "content": "x"}).items() if k != "usage"}),
    _case("no_system_fingerprint", "gpt-4.1", reply=_reply({"role": "assistant", "content": "x"}, system_fingerprint=None,
                                                            service_tier=None)),
]

ERROR_CASES = []
for status, body in (
    (400, {"error": {"message": "Invalid 'temperature': decimal above maximum value.", "type": "invalid_request_error",
                     "param": "temperature", "code": "decimal_above_max_value"}}),
    (400, {"error": {"message": "This model's maximum context length is 128000 tokens. However, your messages resulted in 130000 tokens.",
                     "type": "invalid_request_error", "param": "messages", "code": "context_length_exceeded"}}),
    (400, {"error": {"message": "Your request was rejected as a result of our safety system.", "type": "invalid_request_error",
                     "param": None, "code": "content_policy_violation"}}),
    (400, {"error": {"message": "Invalid prompt: your prompt was flagged as potentially violating our usage policy.",
                     "type": "invalid_request_error", "param": None, "code": "invalid_prompt"}}),
    (400, {"error": {"message": "This request was flagged.", "type": "invalid_request_error", "param": None, "code": "cyber_policy"}}),
    (400, {"error": {"message": "The encrypted content could not be verified.", "type": "invalid_request_error",
                     "param": None, "code": "invalid_encrypted_content"}}),
    (400, {"error": {"message": "Unsupported value", "type": "bad_request", "param": None, "code": None}}),
    (400, {"error": {"message": "Rate limit reached for requests", "type": "requests", "param": None, "code": "rate_limit_exceeded"}}),
    (401, {"error": {"message": "Incorrect API key provided: sk-x. You can find your API key at https://platform.openai.com/account/api-keys.",
                     "type": "invalid_request_error", "param": None, "code": "invalid_api_key"}}),
    (401, {"error": {"message": "You didn't provide an API key.", "type": "invalid_request_error", "param": None, "code": None}}),
    (403, {"error": {"message": "Project does not have access to model gpt-5", "type": "invalid_request_error", "param": None,
                     "code": "model_not_found"}}),
    (403, {"error": {"message": "Country, region, or territory not supported", "type": "request_forbidden", "param": None,
                     "code": "unsupported_country_region_territory"}}),
    (404, {"error": {"message": "The model `gpt-9` does not exist or you do not have access to it.", "type": "invalid_request_error",
                     "param": None, "code": "model_not_found"}}),
    (404, {"error": {"message": "Not found", "type": "not_found", "param": None, "code": None}}),
    (408, {"error": {"message": "Request timed out", "type": "timeout", "param": None, "code": None}}),
    (409, {"error": {"message": "Conflict", "type": "conflict", "param": None, "code": None}}),
    (413, {"error": {"message": "Request too large for gpt-4.1 in organization org-x on tokens per min (TPM)", "type": "tokens",
                     "param": None, "code": "rate_limit_exceeded"}}),
    (422, {"error": {"message": "Unprocessable", "type": "invalid_request_error", "param": None, "code": None}}),
    (429, {"error": {"message": "You exceeded your current quota, please check your plan and billing details.", "type": "insufficient_quota",
                     "param": None, "code": "insufficient_quota"}}),
    (429, {"error": {"message": "Too many", "type": "tokens", "param": None, "code": None}}),
    (500, {"error": {"message": "The server had an error processing your request. Sorry about that!", "type": "server_error",
                     "param": None, "code": None}}),
    (500, {"error": {"message": "Internal error", "type": "server_error", "param": None, "code": None}}),
    (502, {"error": {"message": "Bad gateway.", "type": "cf_bad_gateway", "param": None, "code": 502}}),
    (503, {"error": {"message": "The engine is currently overloaded, please try again later.", "type": "server_error",
                     "param": None, "code": None}}),
    (504, {"error": {"message": "Gateway timeout.", "type": "cf_gateway_timeout", "param": None, "code": 504}}),
    (520, {"error": {"message": "Web server is returning an unknown error", "type": "cf_unknown", "param": None, "code": 520}}),
    (529, {"error": {"message": "Overloaded", "type": "overloaded", "param": None, "code": None}}),
    (400, {"message": "not wrapped in error"}),
    (500, {"error": "a string error"}),
    (400, {"error": {"message": None, "type": "invalid_request_error", "code": "x"}}),
    (400, {"error": {"message": {"detail": "nested"}, "type": "invalid_request_error", "code": "y"}}),
    (500, {"error": {"message": "Request timed out while waiting", "type": "server_error", "param": None, "code": None}}),
    (500, {"error": {"message": "A timeout occurred", "type": "server_error", "param": None, "code": None}}),
    (400, {"error": {"message": "Request too large", "type": "x", "param": None, "code": None}}),
    (400, {"error": {"message": "Error 429 echoed", "type": "x", "param": None, "code": None}}),
    (429, {"error": {"message": "status 429", "type": "x", "param": None, "code": None}}),
    (400, {"error": {"message": "Invalid 'user': string too long. Expected a string with maximum length 64",
                     "type": "invalid_request_error", "param": "user", "code": "string_above_max_length"}}),
    (403, {"error": {"message": "Forbidden here", "type": "invalid_request_error", "param": None, "code": None}}),
    (404, {"error": {"message": "No such thing", "type": "invalid_request_error", "param": None, "code": None}}),
    (400, {"error": {"message": "Your request was rejected as a result of the safety system.", "type": "x",
                     "param": None, "code": None}}),
    (400, {"error": {"code": "cyber_policy", "message": "Flagged \u00e9 'q'", "param": None, "type": "invalid_request_error"}}),
    (400, ["a", 1, 2.5, True, None]),
    (500, {"error": {"message": "openai.OpenAIError boom", "type": "server_error", "param": None, "code": None}}),
):
    code = body.get("error", {}).get("code") if isinstance(body, dict) and isinstance(body.get("error"), dict) else None
    name = f"error/{status}/{code or len(ERROR_CASES)}"
    if any(c["name"] == name for c in ERROR_CASES):
        name += f"_{len(ERROR_CASES)}"
    ERROR_CASES.append(_case(name, "gpt-4.1", reply=body, status=status))
ERROR_CASES.append(_case("error/400/plain_text", "gpt-4.1", raw="upstream said no", status=400))
ERROR_CASES.append(_case("error/500/plain_text", "gpt-4.1", raw="<html>oops</html>", status=500))
ERROR_CASES.append(_case("error/503/empty", "gpt-4.1", raw="   ", status=503))
ERROR_CASES.append(_case("error/502/plain_rate_limit", "gpt-4.1", raw="upstream rate-limited", status=502))


def _chunk(delta, finish=None, usage=None, choices=True, **extra):
    c = {
        "id": "chatcmpl-1",
        "object": "chat.completion.chunk",
        "created": 1700000000,
        "model": "gpt-4.1-2025-04-14",
        "system_fingerprint": "fp_1",
        "service_tier": "default",
        "choices": [{"index": 0, "delta": delta, "finish_reason": finish, "logprobs": None}] if choices else [],
    }
    if usage is not None:
        c["usage"] = usage
    else:
        c["usage"] = None
    c.update(extra)
    return c


STREAM_CASES = [
    _case(
        "text",
        "gpt-4.1",
        events=[
            _chunk({"role": "assistant", "content": "", "refusal": None}),
            _chunk({"content": "Hel"}),
            _chunk({"content": "lo"}),
            _chunk({}, finish="stop"),
            _chunk(None, choices=False, usage=USAGE),
        ],
    ),
    _case(
        "tool_calls",
        "gpt-4.1",
        events=[
            _chunk({"role": "assistant", "content": None, "tool_calls": [
                {"index": 0, "id": "call_1", "type": "function", "function": {"name": "get_weather", "arguments": ""}}]}),
            _chunk({"tool_calls": [{"index": 0, "function": {"arguments": '{"city":'}}]}),
            _chunk({"tool_calls": [{"index": 0, "function": {"arguments": '"Paris"}'}}]}),
            _chunk({"tool_calls": [{"index": 1, "id": "call_2", "type": "function", "function": {"name": "get_weather", "arguments": '{"city":"Oslo"}'}}]}),
            _chunk({}, finish="tool_calls"),
            _chunk(None, choices=False, usage=USAGE),
        ],
    ),
    _case(
        "reasoning_usage",
        "gpt-5-mini",
        events=[
            _chunk({"role": "assistant", "content": ""}, model="gpt-5-mini-2025-08-07"),
            _chunk({"content": "ok"}, model="gpt-5-mini-2025-08-07"),
            _chunk({}, finish="stop", model="gpt-5-mini-2025-08-07"),
            _chunk(
                None,
                choices=False,
                model="gpt-5-mini-2025-08-07",
                usage={
                    "prompt_tokens": 2000,
                    "completion_tokens": 300,
                    "total_tokens": 2300,
                    "prompt_tokens_details": {"cached_tokens": 1024},
                    "completion_tokens_details": {"reasoning_tokens": 256},
                },
            ),
        ],
    ),
    _case(
        "refusal",
        "gpt-4.1",
        events=[
            _chunk({"role": "assistant", "content": None, "refusal": ""}),
            _chunk({"refusal": "I can't."}),
            _chunk({}, finish="stop"),
            _chunk(None, choices=False, usage=USAGE),
        ],
    ),
    _case(
        "annotations",
        "gpt-4o-search-preview",
        events=[
            _chunk({"role": "assistant", "content": "See x."}),
            _chunk({"annotations": [{"type": "url_citation", "url_citation": {"url": "https://x", "title": "X", "start_index": 4, "end_index": 5}}]}),
            _chunk({}, finish="stop"),
            _chunk(None, choices=False, usage=USAGE),
        ],
    ),
    _case(
        "logprobs",
        "gpt-4.1",
        events=[
            dict(_chunk({"role": "assistant", "content": "hi"}), choices=[{"index": 0, "delta": {"role": "assistant", "content": "hi"},
                 "finish_reason": None, "logprobs": {"content": [{"token": "hi", "logprob": -0.1, "bytes": [104, 105], "top_logprobs": []}]}}]),
            _chunk({}, finish="stop"),
            _chunk(None, choices=False, usage=USAGE),
        ],
    ),
    _case(
        "length",
        "gpt-4.1",
        events=[
            _chunk({"role": "assistant", "content": "Hel"}),
            _chunk({}, finish="length"),
            _chunk(None, choices=False, usage=USAGE),
        ],
    ),
]
