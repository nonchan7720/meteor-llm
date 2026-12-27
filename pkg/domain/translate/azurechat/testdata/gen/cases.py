"""The cases gen.py runs through LiteLLM: Chat Completions calls on Azure deployments, Azure's replies and streams."""

HI = [{"role": "user", "content": "hi"}]
SYSTEM_HI = [{"role": "system", "content": "be brief"}, {"role": "user", "content": "hi"}]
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
                "kind": {"oneOf": [{"type": "string", "enum": ["a"]}, {"type": "null"}]},
            },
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

# Deployments named as LiteLLM's cost map names Azure's models, and one it does not know.
GPT4 = ("gpt-4.1", "gpt-4o", "gpt-35-turbo", "my-deployment")
GPT5 = ("gpt-5", "gpt-5-mini", "gpt-5-chat", "gpt-5.1", "gpt-5.2", "gpt5_series/my-deployment")
OSERIES = ("o1", "o1-mini", "o3-mini", "o4-mini", "o_series/my-deployment")
ALL = GPT4 + GPT5 + OSERIES


def _case(name, deployment, params=None, messages=HI, **extra):
    return dict(name=name, deployment=deployment, messages=messages, params=params or {}, **extra)


PARAM_CASES = []
for d in ALL:
    PARAM_CASES += [
        _case(f"params/{d}/max_tokens", d, {"max_tokens": 100}),
        _case(f"params/{d}/max_completion_tokens", d, {"max_completion_tokens": 100}),
        _case(f"params/{d}/temperature", d, {"temperature": 0.2}),
        _case(f"params/{d}/temperature_one", d, {"temperature": 1}),
        _case(f"params/{d}/top_p", d, {"top_p": 0.5}),
        _case(f"params/{d}/stop", d, {"stop": ["x"]}),
        _case(f"params/{d}/system", d, messages=SYSTEM_HI),
        _case(f"params/{d}/tools", d, {"tools": [WEATHER], "tool_choice": "auto"}),
        _case(f"params/{d}/tool_choice_without_tools", d, {"tool_choice": "auto"}),
        _case(f"params/{d}/parallel_tool_calls", d, {"tools": [WEATHER], "parallel_tool_calls": False}),
        _case(f"params/{d}/response_format_json_schema", d, {"response_format": JSON_SCHEMA}),
        _case(f"params/{d}/response_format_json_object", d, {"response_format": {"type": "json_object"}}),
        _case(f"params/{d}/logprobs", d, {"logprobs": True, "top_logprobs": 2}),
        _case(f"params/{d}/user", d, {"user": "u-1"}),
        _case(f"params/{d}/web_search_options", d, {"web_search_options": {}}),
        _case(f"params/{d}/presence_penalty", d, {"presence_penalty": 0.5, "frequency_penalty": 0.5}),
        _case(f"params/{d}/seed_n", d, {"seed": 7, "n": 2}),
        _case(f"params/{d}/prompt_cache_key", d, {"prompt_cache_key": "k"}),
        _case(f"params/{d}/service_tier", d, {"service_tier": "priority"}),
        _case(f"params/{d}/extra_fields", d, {"foo": "bar", "top_k": 5}),
        _case(f"params/{d}/temperature_drop", d, {"temperature": 0.2, "top_p": 0.5, "logprobs": True}, drop_params=True),
    ]
    for effort in ("none", "minimal", "low", "medium", "high", "xhigh"):
        PARAM_CASES.append(_case(f"params/{d}/reasoning_effort_{effort}", d, {"reasoning_effort": effort}))
        PARAM_CASES.append(
            _case(f"params/{d}/reasoning_effort_{effort}_drop", d, {"reasoning_effort": effort}, drop_params=True)
        )
    PARAM_CASES.append(
        _case(f"params/{d}/reasoning_effort_summary", d, {"reasoning_effort": {"effort": "low", "summary": "auto"}})
    )

# allowed_openai_params: parameters the call sends whatever the model takes, by themselves and under drop_params
ALLOWED = {"reasoning_effort": "low", "top_p": 0.5, "temperature": 0.2, "logprobs": True, "stop": ["x"], "max_tokens": 9,
           "thinking": {"type": "enabled", "budget_tokens": 2000}, "verbosity": "low", "web_search_options": {"search_context_size": "low"},
           "context_management": [{"type": "compaction"}], "include_server_side_tool_invocations": True,
           "prompt_cache_retention": "24h", "parallel_tool_calls": True, "response_format": JSON_SCHEMA, "functions": [WEATHER["function"]],
           "audio": {"voice": "alloy", "format": "wav"}}
for m in ("gpt-4.1", "gpt-5", "o_series/my-deployment"):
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

# tool_choice and response_format by api-version
for version in (
    "2023-07-01-preview",
    "2023-12-01-preview",
    "2024-02-01",
    "2024-02-15-preview",
    "2024-05-01-preview",
    "2024-06-01",
    "2024-07-01-preview",
    "2024-08-01-preview",
    "2025-04-01-preview",
    "preview",
    "v1",
):
    for d in ("gpt-4o", "gpt-35-turbo"):
        for choice in ("auto", "required"):
            PARAM_CASES.append(
                _case(f"version/{version}/{d}/tool_choice_{choice}", d, {"tools": [WEATHER], "tool_choice": choice}, api_version=version)
            )
            PARAM_CASES.append(
                _case(
                    f"version/{version}/{d}/tool_choice_{choice}_drop",
                    d,
                    {"tools": [WEATHER], "tool_choice": choice},
                    api_version=version,
                    drop_params=True,
                )
            )
        PARAM_CASES.append(
            _case(f"version/{version}/{d}/response_format", d, {"response_format": JSON_SCHEMA}, api_version=version)
        )

# messages LiteLLM rewrites for Azure
PARAM_CASES += [
    _case("messages/complex_tool_schema", "gpt-4.1", {"tools": [COMPLEX_TOOL]}),
    _case(
        "messages/developer_role",
        "gpt-4.1",
        messages=[{"role": "developer", "content": "be brief"}, {"role": "user", "content": "hi"}],
    ),
    _case(
        "messages/system_after_user",
        "gpt-4.1",
        messages=[{"role": "user", "content": "hi"}, {"role": "system", "content": "be brief"}],
    ),
    _case(
        "messages/tool_message_image",
        "gpt-4.1",
        messages=[
            {"role": "user", "content": "look"},
            {
                "role": "assistant",
                "content": None,
                "tool_calls": [{"id": "c1", "type": "function", "function": {"name": "shot", "arguments": "{}"}}],
            },
            {
                "role": "tool",
                "tool_call_id": "c1",
                "content": [
                    {"type": "text", "text": "here"},
                    {"type": "image_url", "image_url": {"url": "data:image/png;base64,iVBORw0KGgo="}},
                ],
            },
        ],
    ),
    _case(
        "messages/assistant_thinking_blocks",
        "gpt-4.1",
        messages=[
            {"role": "user", "content": "hi"},
            {
                "role": "assistant",
                "content": "ok",
                "thinking_blocks": [{"type": "thinking", "thinking": "hm", "signature": "s"}],
                "reasoning_content": "hm",
            },
            {"role": "user", "content": "again"},
        ],
    ),
    _case(
        "messages/cache_control_parts",
        "gpt-4.1",
        messages=[
            {"role": "system", "content": [{"type": "text", "text": "sys", "cache_control": {"type": "ephemeral"}}]},
            {"role": "user", "content": [{"type": "text", "text": "hi", "cache_control": {"type": "ephemeral"}}]},
        ],
    ),
    _case(
        "messages/text_parts_assistant",
        "gpt-4.1",
        messages=[
            {"role": "user", "content": "hi"},
            {"role": "assistant", "content": [{"type": "text", "text": "a"}, {"type": "text", "text": "b"}]},
            {"role": "user", "content": "again"},
        ],
    ),
]

# where LiteLLM sends the call: api_base and api_version
URL_CASES = []
for base in ("{base}", "{base}/", "{base}/openai", "{base}/openai/v1", "{base}/openai/v1/", "{base}/openai/deployments/other"):
    for version in (None, "2024-10-21", "2025-04-01-preview", "preview", "v1", "latest"):
        URL_CASES.append(_case(f"url/{base}/{version}", "gpt-4.1", api_base=base, api_version=version))
URL_CASES.append(_case("url/stream", "gpt-4.1", {"stream_options": {"include_usage": True}}))
# the credentials: an api key, a Microsoft Entra ID token in its place, or both
for base in ("{base}", "{base}/openai/v1"):
    for name, auth in (("ad_token", {"api_key": None, "azure_ad_token": "ad-token"}),
                       ("key_and_ad_token", {"azure_ad_token": "ad-token"})):
        URL_CASES.append(_case(f"auth/{base}/{name}", "gpt-4.1", api_base=base, auth=auth))

USAGE = {"prompt_tokens": 9, "completion_tokens": 5, "total_tokens": 14}
FILTERS = {
    "hate": {"filtered": False, "severity": "safe"},
    "self_harm": {"filtered": False, "severity": "safe"},
    "sexual": {"filtered": False, "severity": "safe"},
    "violence": {"filtered": False, "severity": "safe"},
}


def _reply(message, finish="stop", usage=USAGE, **extra):
    r = {
        "id": "chatcmpl-azure-1",
        "object": "chat.completion",
        "created": 1700000000,
        "model": "gpt-4.1-2025-04-14",
        "system_fingerprint": "fp_1",
        "prompt_filter_results": [{"prompt_index": 0, "content_filter_results": FILTERS}],
        "choices": [
            {"index": 0, "finish_reason": finish, "logprobs": None, "content_filter_results": FILTERS, "message": message}
        ],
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
    _case("refusal", "gpt-4.1", reply=_reply({"role": "assistant", "content": None, "refusal": "I can't."})),
    _case("length", "gpt-4.1", reply=_reply({"role": "assistant", "content": "Hel"}, finish="length")),
    _case("content_filter", "gpt-4.1", reply=_reply({"role": "assistant", "content": None}, finish="content_filter")),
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
    _case("no_usage", "gpt-4.1", reply={k: v for k, v in _reply({"role": "assistant", "content": "x"}).items() if k != "usage"}),
]
for status, body in (
    (400, {"error": {"code": "content_filter", "message": "The response was filtered", "param": "prompt", "status": 400,
                     "innererror": {"code": "ResponsibleAIPolicyViolation", "content_filter_result": {"hate": {"filtered": True, "severity": "high"}}}}}),
    (400, {"error": {"code": "context_length_exceeded", "message": "This model's maximum context length is 8192 tokens.", "param": "messages", "type": "invalid_request_error"}}),
    (400, {"error": {"code": "BadRequest", "message": "Unsupported parameter: 'max_tokens'", "param": "max_tokens", "type": "invalid_request_error"}}),
    (401, {"error": {"code": "401", "message": "Access denied due to invalid subscription key or wrong API endpoint."}}),
    (404, {"error": {"code": "DeploymentNotFound", "message": "The API deployment for this resource does not exist."}}),
    (429, {"error": {"code": "429", "message": "Requests to the ChatCompletions_Create Operation have exceeded call rate limit."}}),
    (500, {"error": {"code": "InternalServerError", "message": "Internal server error"}}),
    (503, {"error": {"code": "ServiceUnavailable", "message": "The service is temporarily unavailable."}}),
):
    RESPONSE_CASES.append(_case(f"error/{status}/{body['error']['code']}", "gpt-4.1", reply=body, status=status))


def _chunk(delta, finish=None, usage=None, choices=True, **extra):
    c = {
        "id": "chatcmpl-azure-1",
        "object": "chat.completion.chunk",
        "created": 1700000000,
        "model": "gpt-4.1-2025-04-14",
        "system_fingerprint": "fp_1",
        "choices": [{"index": 0, "delta": delta, "finish_reason": finish, "logprobs": None, "content_filter_results": {}}]
        if choices
        else [],
    }
    if usage is not None:
        c["usage"] = usage
    c.update(extra)
    return c


PROMPT_FILTER = {
    "id": "",
    "object": "",
    "created": 0,
    "model": "",
    "choices": [],
    "prompt_filter_results": [{"prompt_index": 0, "content_filter_results": FILTERS}],
}

STREAM_CASES = [
    _case(
        "text",
        "gpt-4.1",
        events=[
            PROMPT_FILTER,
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
            PROMPT_FILTER,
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
        "content_filter",
        "gpt-4.1",
        events=[
            PROMPT_FILTER,
            _chunk({"role": "assistant", "content": ""}),
            _chunk({"content": "Hel"}),
            _chunk({}, finish="content_filter"),
            _chunk(None, choices=False, usage=USAGE),
        ],
    ),
]


def _body(**fields):
    b = {"model": "client-model", "max_tokens": 256, "messages": [{"role": "user", "content": "hello"}]}
    b.update(fields)
    return b


ANTHROPIC_WEATHER = {
    "name": "get_weather",
    "description": "Get the weather",
    "input_schema": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]},
}
OUTPUT_FORMAT = {
    "type": "json_schema",
    "schema": {"type": "object", "properties": {"a": {"type": "string"}}, "required": ["a"], "additionalProperties": False},
}

# Messages requests end to end: (name, deployment, body, extra) answered with each reply or stream.
MESSAGES_CASES = []
for case in RESPONSE_CASES:
    MESSAGES_CASES.append(
        dict(name="reply/" + case["name"], deployment=case["deployment"], body=_body(), reply=case["reply"], status=case.get("status", 200))
    )
for case in STREAM_CASES:
    MESSAGES_CASES.append(
        dict(name="stream/" + case["name"], deployment=case["deployment"], body=_body(stream=True), events=case["events"])
    )
_TEXT = _reply({"role": "assistant", "content": "ok"})
for deployment, name, body, extra in (
    ("gpt-4.1", "tools", _body(tools=[ANTHROPIC_WEATHER], tool_choice={"type": "auto"}), {}),
    ("gpt-4.1", "tool_choice_any", _body(tools=[ANTHROPIC_WEATHER], tool_choice={"type": "any"}), {}),
    ("gpt-4.1", "system_temperature", _body(system="be brief", temperature=0.3, stop_sequences=["END"]), {}),
    ("gpt-4.1", "thinking", _body(thinking={"type": "enabled", "budget_tokens": 2048}), {}),
    ("gpt-5-mini", "thinking", _body(thinking={"type": "enabled", "budget_tokens": 2048}), {}),
    ("gpt-5-mini", "temperature", _body(temperature=0.3), {}),
    ("gpt-5-mini", "max_tokens", _body(max_tokens=99), {}),
    ("o3-mini", "system", _body(system="be brief"), {}),
    ("gpt-4.1", "output_format", _body(output_format=OUTPUT_FORMAT), {}),
    ("gpt-35-turbo", "output_format", _body(output_format=OUTPUT_FORMAT), {
        "reply": _reply({"role": "assistant", "content": None, "tool_calls": [
            {"id": "call_1", "type": "function", "function": {"name": "json_tool_call", "arguments": '{"a":"x"}'}}]}, finish="tool_calls")}),
    ("gpt-4.1", "metadata_user", _body(metadata={"user_id": '{"device_id":"d","session_id":"sess-1"}'}), {}),
    ("gpt-4.1", "old_api_version_tool_choice", _body(tools=[ANTHROPIC_WEATHER], tool_choice={"type": "any"}), {"api_version": "2024-02-01"}),
    ("gpt-4.1", "v1", _body(), {"api_version": "v1"}),
):
    MESSAGES_CASES.append(dict(dict(name="request/" + deployment + "/" + name, deployment=deployment, body=body, reply=_TEXT), **extra))
