"""Golden cases and the capability snapshot for package converse, written by LiteLLM itself.

Run it inside the pinned LiteLLM image (v1.113.0), offline, from the repository root:

    docker run --rm --network none --user "$(id -u):$(id -g)" -e LITELLM_LOCAL_MODEL_COST_MAP=True -e LITELLM_LOG=ERROR \
      -v "$PWD/pkg/domain/translate/converse:/pkg" --entrypoint python \
      ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
      /pkg/testdata/gen/gen.py && gofmt -w pkg/domain/translate/converse/capabilities_gen.go

It writes:
  - /pkg/capabilities_gen.go: LiteLLM's answer to every model-capability question the port asks, for
    every Bedrock chat model id in the image's cost map (and the probe ids below);
  - /pkg/testdata/golden/{params,request,response,stream}.json: the cases the Go tests replay.

Generated ids and timestamps (chatcmpl-<uuid>, created, uuid4 tool-call ids) are replaced by "<id>", 0
and "<uuid>".

Errors are recorded as the proxy client sees them: a litellm exception keeps its type, status and
str(); any other exception is what litellm.completion's exception mapping makes of it, an
APIConnectionError (500) whose message is "litellm.APIConnectionError: " + str(e) (the traceback
LiteLLM appends to that message is left out).
"""

import copy
import inspect
import json
import os
import re
import sys

import httpx
import litellm
from litellm.litellm_core_utils.core_helpers import _FINISH_REASON_MAP
from litellm.litellm_core_utils.prompt_templates.factory import make_valid_bedrock_tool_name
from litellm.llms.anthropic.chat.transformation import AnthropicConfig
from litellm.llms.base_llm.base_utils import map_developer_role_to_system_role
from litellm.llms.anthropic.common_utils import AnthropicModelInfo
from litellm.llms.bedrock import common_utils as cu
from litellm.llms.bedrock.base_aws_llm import BaseAWSLLM
from litellm.llms.bedrock.chat.converse_transformation import AmazonConverseConfig
from litellm.llms.bedrock.chat.invoke_handler import AWSEventStreamDecoder
from litellm.types.utils import ModelResponse
from litellm.utils import get_optional_params

PKG = sys.argv[1] if len(sys.argv) > 1 else "/pkg"
GOLDEN = os.path.join(PKG, "testdata", "golden")

# ---------------------------------------------------------------------------------------------
# Capability snapshot
# ---------------------------------------------------------------------------------------------

EFFORTS = ["none", "minimal", "low", "medium", "high", "xhigh", "max"]
ARN_APP_PROFILE = "arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/a1b2c3d4e5f6"
ARN_SYSTEM_PROFILE = "arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-3-haiku-20240307-v1:0"
UNLISTED_FAMILIES = ["anthropic.", "amazon.nova-", "amazon.", "meta.", "mistral.", "openai.", "deepseek.", "cohere.", "qwen.", ""]
PROBE_IDS = [ARN_APP_PROFILE, ARN_SYSTEM_PROFILE] + [f"{family}zz-unlisted-v1:0" for family in UNLISTED_FAMILIES]


def flags_of(model):
    c = AmazonConverseConfig()
    return {
        "sampling": AmazonConverseConfig._supports_sampling_params(model),
        "anthropic_sampling": AnthropicModelInfo._supports_sampling_params(model),
        "unknown": cu.bedrock_model_is_unknown(model),
        "in_catalog": cu.bedrock_model_is_in_catalog(model),
        "tool_choice": litellm.utils.supports_tool_choice(model=model, custom_llm_provider="bedrock_converse"),
        "forced_tool_use_unsupported": AnthropicModelInfo.forced_tool_use_unsupported(model),
        "adaptive_thinking": AnthropicConfig.is_adaptive_thinking_model(model, "bedrock"),
        "always_on_thinking": AnthropicModelInfo._is_always_on_thinking_model(model, "bedrock"),
        "thinks_by_default": AnthropicModelInfo.thinks_by_default(model, "bedrock"),
        "legacy_thinking": AnthropicModelInfo._supports_legacy_thinking(model, "bedrock"),
        "effort_max": AnthropicConfig._supports_effort_level(model, "max", "bedrock"),
        "effort_xhigh": AnthropicConfig._supports_effort_level(model, "xhigh", "bedrock"),
        "native_output_enabled": cu._bedrock_native_output_enabled(model, "bedrock_converse", None),
        "native_output_opt_in": cu._bedrock_native_output_opt_in(model, "bedrock_converse", None),
        "native_output_replaces_tool": cu._bedrock_native_output_replaces_unforceable_tool(model, None),
        "always_native_output": cu._bedrock_model_supports(model, "supports_native_structured_output", "bedrock_converse"),
        "parallel_tool_use_config": cu.bedrock_converse_supports_parallel_tool_use_config(model),
        "cache_points": cu.bedrock_model_accepts_cache_points(model, model, None),
        "known_cache_points": cu.bedrock_model_known_to_accept_cache_points(model, model, None),
        "cache_ttl": cu.bedrock_cache_point_ttl_supported(model, model),
        "strict_tools": cu.bedrock_converse_supports_strict_tools(model),
        "resolves_schema_defs": cu.bedrock_converse_resolves_tool_schema_defs(model),
        "regex_lookaround": cu.bedrock_model_supports_regex_lookaround(model, {}),
        "accepts_redacted_thinking": cu.bedrock_converse_accepts_redacted_thinking(model, None),
        "rejects_signed_thinking": cu.bedrock_converse_rejects_signed_thinking(model, None),
        "rejects_assistant_prefill": cu.bedrock_converse_rejects_assistant_prefill(model, None),
        "tool_search": cu.bedrock_supports_tool_search(model),
        "tool_result_images": cu.bedrock_converse_supports_tool_result_images(model),
        "mistral_ids": BaseAWSLLM.get_bedrock_invoke_provider(model) == "mistral",
        **{f"effort_disabled_{e}": cu.bedrock_reasoning_effort_disabled(model=model, effort=e) for e in EFFORTS},
    }


FLAG_NAMES = list(flags_of("amazon.nova-pro-v1:0").keys())


def go_ident(name):
    return "cap" + "".join(part.capitalize() for part in name.split("_"))


def write_capabilities(model_ids):
    param_lists = []
    rows = []
    c = AmazonConverseConfig()
    for model in model_ids:
        params = c.get_supported_openai_params(model)
        if params not in param_lists:
            param_lists.append(params)
        flags = flags_of(model)
        bits = 0
        for i, name in enumerate(FLAG_NAMES):
            if flags[name]:
                bits |= 1 << i
        ceiling = cu._get_bedrock_output_config_effort_ceiling(model) or ""
        rows.append((model, param_lists.index(params), bits, ceiling))
    out = []
    out.append("// Code generated by testdata/gen/gen.py from the cost map of LiteLLM v1.113.0; DO NOT EDIT.\n")
    out.append("package converse\n")
    out.append("// Capability bits of cmRow.flags, each LiteLLM's own answer for the model id.")
    out.append("const (")
    for i, name in enumerate(FLAG_NAMES):
        out.append(f"\t{go_ident(name)} cmFlag = 1 << {i}")
    out.append(")\n")
    out.append("// cmParamLists are the distinct results of AmazonConverseConfig.get_supported_openai_params.")
    out.append("var cmParamLists = [][]string{")
    for params in param_lists:
        out.append("\t{" + ", ".join(json.dumps(p) for p in params) + "},")
    out.append("}\n")
    out.append("// cmRows holds one row per model id: its supported-params list, its capability bits and its")
    out.append("// bedrock_output_config_effort_ceiling.")
    out.append("var cmRows = map[string]cmRow{")
    for model, params, bits, ceiling in rows:
        out.append(f"\t{json.dumps(model)}: {{{params}, {bits:#x}, {json.dumps(ceiling)}}},")
    out.append("}\n")
    out.append("// cmUnlistedFamilies are the id prefixes whose probe row ({prefix}zz-unlisted-v1:0) stands for an id")
    out.append("// with no row of its own.")
    out.append("var cmUnlistedFamilies = []string{" + ", ".join(json.dumps(f) for f in UNLISTED_FAMILIES) + "}\n")
    out.append("// cmAllRegions is AmazonBedrockGlobalConfig().get_all_regions().")
    out.append("var cmAllRegions = []string{" + ", ".join(json.dumps(r) for r in cu.get_all_bedrock_regions()) + "}\n")
    out.append("// cmFinishReasons is map_finish_reason's table.")
    out.append("var cmFinishReasons = map[string]string{")
    for k, v in _FINISH_REASON_MAP.items():
        out.append(f"\t{json.dumps(k)}: {json.dumps(v)},")
    out.append("}")
    with open(os.path.join(PKG, "capabilities_gen.go"), "w") as f:
        f.write("\n".join(out) + "\n")


def snapshot_model_ids():
    ids = []
    for key, row in litellm.model_cost.items():
        if not isinstance(row, dict) or row.get("mode") != "chat":
            continue
        if row.get("litellm_provider") not in ("bedrock", "bedrock_converse"):
            continue
        model = key.removeprefix("bedrock/").removeprefix("converse/")
        if model not in ids:
            ids.append(model)
    for probe in PROBE_IDS:
        if probe not in ids:
            ids.append(probe)
    return ids


# ---------------------------------------------------------------------------------------------
# Cases
# ---------------------------------------------------------------------------------------------


UUID = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$")


def normalize(obj):
    if isinstance(obj, dict):
        out = dict(obj)
        if "id" in out and isinstance(out["id"], str) and out["id"].startswith("chatcmpl-"):
            out["id"] = "<id>"
        if "created" in out:
            out["created"] = 0
        for choice in out.get("choices") or []:
            for key in ("message", "delta"):
                for call in (choice.get(key) or {}).get("tool_calls") or []:
                    if isinstance(call.get("id"), str) and UUID.match(call["id"]):
                        call["id"] = "<uuid>"
        return out
    return obj


def error_of(e):
    if type(e).__module__ == "litellm.exceptions":
        return {"type": type(e).__name__, "status": getattr(e, "status_code", None), "message": str(e)}
    return {"type": "APIConnectionError", "status": 500, "message": f"litellm.APIConnectionError: {e}"}


def reset():
    litellm.bedrock_tool_name_mappings.flush_cache()


# get_optional_params builds non_default_params from its own arguments, so map_openai_params sees the
# OpenAI parameters in get_optional_params' signature order (not the client's), followed by the
# provider-specific ones (output_config, requestMetadata, ...) in the order the client sent them.
SIGNATURE_ORDER = list(inspect.signature(get_optional_params).parameters)


def in_signature_order(chat):
    known = [k for k in SIGNATURE_ORDER if k in chat]
    return {**{k: chat[k] for k in known}, **{k: v for k, v in chat.items() if k not in known}}


def map_params(model, chat):
    return AmazonConverseConfig().map_openai_params(
        non_default_params=in_signature_order(copy.deepcopy(chat)), optional_params={}, model=model, drop_params=False
    )


PARAMS = []
REQUESTS = []
RESPONSES = []
STREAMS = []


def params_case(name, model, chat):
    reset()
    case = {"name": name, "model": model, "chat": chat}
    try:
        case["want"] = map_params(model, chat)
    except Exception as e:  # noqa: BLE001
        case["error"] = error_of(e)
    PARAMS.append(json.loads(json.dumps(case)))


def request_case(name, model, messages, chat=None, extra=None):
    """extra stands for provider-specific params get_optional_params passes through unmapped."""
    reset()
    chat = chat or {}
    optional = map_params(model, chat)
    optional.update(extra or {})
    case = {"name": name, "model": model, "chat": chat, "optional": copy.deepcopy(optional), "messages": messages}
    sent = copy.deepcopy(optional)
    # The Converse handler pops these before transform_request.
    for key in ("stream", "fake_stream", "model_id"):
        sent.pop(key, None)
    try:
        case["want"] = AmazonConverseConfig().transform_request(
            # litellm.completion maps the developer role to system before the provider sees the messages.
            model=model, messages=map_developer_role_to_system_role(copy.deepcopy(messages)), optional_params=sent, litellm_params={}, headers={}
        )
    except Exception as e:  # noqa: BLE001
        case["error"] = error_of(e)
    REQUESTS.append(json.loads(json.dumps(case)))


def remember_tool_names(optional):
    for tool in optional.get("tools") or []:
        name = (tool.get("function") or {}).get("name")
        if isinstance(name, str):
            make_valid_bedrock_tool_name(name)


def response_case(name, model, body, chat=None, messages=None):
    reset()
    chat = chat or {}
    optional = map_params(model, chat)
    remember_tool_names(optional)
    messages = messages or [{"role": "user", "content": "hi"}]
    case = {"name": name, "model": model, "chat": chat, "optional": copy.deepcopy(optional), "messages": messages, "body": body}
    try:
        resp = AmazonConverseConfig().transform_response(
            model=model,
            raw_response=httpx.Response(200, json=body),
            model_response=ModelResponse(),
            logging_obj=None,
            request_data={},
            messages=copy.deepcopy(messages),
            optional_params=copy.deepcopy(optional),
            litellm_params={},
            encoding=None,
            json_mode=optional.get("json_mode") is True,
        )
        case["want"] = normalize(resp.model_dump(exclude_none=True))
    except Exception as e:  # noqa: BLE001
        case["error"] = error_of(e)
    RESPONSES.append(json.loads(json.dumps(case)))


def stream_case(name, model, payloads, chat=None):
    reset()
    chat = chat or {}
    optional = map_params(model, chat)
    remember_tool_names(optional)
    decoder = AWSEventStreamDecoder(model=model, json_mode=optional.get("json_mode") is True)
    want = []
    for payload in payloads:
        try:
            chunk = decoder.converse_chunk_parser(copy.deepcopy(payload))
            want.append(normalize(chunk.model_dump(exclude_none=True)))
        except Exception as e:  # noqa: BLE001
            want.append({"error": error_of(e)})
            break
    STREAMS.append(json.loads(json.dumps({"name": name, "model": model, "chat": chat, "optional": optional, "payloads": payloads, "want": want})))


# Models -----------------------------------------------------------------------------------------

HAIKU3 = "anthropic.claude-3-haiku-20240307-v1:0"
US_HAIKU3 = "us.anthropic.claude-3-haiku-20240307-v1:0"
SONNET37 = "us.anthropic.claude-3-7-sonnet-20250219-v1:0"
SONNET4 = "anthropic.claude-sonnet-4-20250514-v1:0"
SONNET45 = "us.anthropic.claude-sonnet-4-5-20250929-v1:0"
HAIKU45 = "global.anthropic.claude-haiku-4-5-20251001-v1:0"
OPUS45 = "us.anthropic.claude-opus-4-5-20251101-v1:0"
OPUS46 = "global.anthropic.claude-opus-4-6-v1"
SONNET46 = "us.anthropic.claude-sonnet-4-6"
OPUS47 = "anthropic.claude-opus-4-7"
OPUS48 = "us.anthropic.claude-opus-4-8"
FABLE51 = "anthropic.claude-fable-5-1"
NOVA_PRO = "amazon.nova-pro-v1:0"
NOVA_LITE_US = "us.amazon.nova-lite-v1:0"
NOVA2 = "us.amazon.nova-2-lite-v1:0"
LLAMA31 = "meta.llama3-1-8b-instruct-v1:0"
LLAMA33 = "us.meta.llama3-3-70b-instruct-v1:0"
MISTRAL = "mistral.mistral-large-2407-v1:0"
GPT_OSS = "openai.gpt-oss-120b-1:0"
GPT55 = "us.openai.gpt-5.5"
GPT56 = "us.openai.gpt-5.6-sol"
DEEPSEEK_R1 = "us.deepseek.r1-v1:0"
DEEPSEEK_V3 = "deepseek.v3-v1:0"
COHERE = "cohere.command-r-v1:0"
QWEN = "qwen.qwen3-32b-v1:0"
UNKNOWN = "acme.zz-unlisted-v1:0"

PNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="
PDF = "JVBERi0xLjQKJcfsj6IKMSAwIG9iago8PD4+CmVuZG9iagp0cmFpbGVyCjw8Pj4KJSVFT0YK"

WEATHER = {
    "type": "function",
    "function": {
        "name": "get_weather",
        "description": "Get the weather",
        "parameters": {
            "type": "object",
            "properties": {"city": {"type": "string"}, "unit": {"type": "string", "enum": ["c", "f"]}},
            "required": ["city"],
        },
    },
}
TIME = {"type": "function", "function": {"name": "get_time", "parameters": {"type": "object", "properties": {}}}}
ODD_NAME = {"type": "function", "function": {"name": "1 lookup.user!", "parameters": {"type": "object", "properties": {"id": {"type": "integer"}}}}}
NO_PARAMS = {"type": "function", "function": {"name": "ping"}}
STRICT = {
    "type": "function",
    "function": {
        "name": "save",
        "strict": True,
        "parameters": {"type": "object", "properties": {"x": {"type": "string"}}, "required": ["x"], "additionalProperties": False},
    },
}
CACHED_TOOL = {**TIME, "cache_control": {"type": "ephemeral"}}
SCHEMA = {
    "type": "object",
    "properties": {"name": {"type": "string"}, "age": {"type": "integer"}, "tags": {"type": "array", "items": {"type": "string"}}},
    "required": ["name", "age"],
}
JSON_SCHEMA_RF = {"type": "json_schema", "json_schema": {"name": "person", "description": "A person", "schema": SCHEMA}}

USER_HI = [{"role": "user", "content": "Hello"}]
TOOL_TURNS = [
    {"role": "user", "content": "Weather in Paris and the time?"},
    {
        "role": "assistant",
        "content": "Let me check.",
        "tool_calls": [
            {"id": "call_1", "type": "function", "function": {"name": "get_weather", "arguments": '{"city": "Paris"}'}},
            {"id": "call_2", "type": "function", "function": {"name": "get_time", "arguments": ""}},
        ],
    },
    {"role": "tool", "tool_call_id": "call_1", "content": "Sunny"},
    {"role": "tool", "tool_call_id": "call_2", "content": [{"type": "text", "text": "12:00"}, {"type": "text", "text": "UTC"}]},
]


def params_cases():
    for model in [HAIKU3, SONNET37, SONNET45, OPUS46, OPUS47, FABLE51, NOVA_PRO, NOVA2, LLAMA31, MISTRAL, GPT_OSS, GPT56, DEEPSEEK_R1, UNKNOWN, ARN_APP_PROFILE]:
        params_case(f"sampling {model}", model, {"temperature": 0.3, "top_p": 0.9, "max_tokens": 100, "stop": ["END", "STOP"]})
    params_case("max_completion_tokens", NOVA_PRO, {"max_completion_tokens": 50})
    params_case("max_tokens raised for gpt", GPT55, {"max_tokens": 3})
    params_case("stop string", HAIKU3, {"stop": "END"})
    params_case("stop empty string", HAIKU3, {"stop": ""})
    params_case("stop dropped for gpt 5.6", GPT56, {"stop": ["x"]})
    params_case("stream", HAIKU3, {"stream": True, "stream_options": {"include_usage": True}})
    params_case("opus 4.7 temperature 1", OPUS47, {"temperature": 1})
    params_case("tools", SONNET45, {"tools": [WEATHER, TIME]})
    params_case("tool_choice auto", SONNET45, {"tools": [WEATHER], "tool_choice": "auto"})
    params_case("tool_choice required", SONNET45, {"tools": [WEATHER], "tool_choice": "required"})
    params_case("tool_choice named", SONNET45, {"tools": [ODD_NAME], "tool_choice": {"type": "function", "function": {"name": "1 lookup.user!"}}})
    params_case("tool_choice none", SONNET45, {"tools": [WEATHER], "tool_choice": "none"})
    params_case("tool_choice bad", SONNET45, {"tools": [WEATHER], "tool_choice": "sometimes"})
    params_case("tool_choice required fable", FABLE51, {"tools": [WEATHER], "tool_choice": "required"})
    params_case("parallel_tool_calls false", SONNET45, {"tools": [WEATHER], "parallel_tool_calls": False})
    params_case("llama 3.3 tools stream", LLAMA33, {"tools": [WEATHER], "stream": True})
    params_case("response_format text", SONNET45, {"response_format": {"type": "text"}})
    params_case("response_format json_object", HAIKU3, {"response_format": {"type": "json_object"}})
    for model in [HAIKU3, SONNET45, OPUS46, OPUS47, FABLE51, NOVA_PRO, LLAMA31, GPT_OSS, GPT56]:
        params_case(f"response_format json_schema {model}", model, {"response_format": JSON_SCHEMA_RF})
    params_case("response_format json_schema stream", HAIKU3, {"response_format": JSON_SCHEMA_RF, "stream": True})
    params_case("response_format response_schema", NOVA_PRO, {"response_format": {"type": "json_object", "response_schema": SCHEMA}})
    params_case("response_format with thinking", SONNET37, {"response_format": JSON_SCHEMA_RF, "thinking": {"type": "enabled", "budget_tokens": 2000}})
    params_case("thinking claude 3.7", SONNET37, {"thinking": {"type": "enabled", "budget_tokens": 2000}, "max_tokens": 8000})
    params_case("thinking budget clamp", SONNET37, {"thinking": {"type": "enabled", "budget_tokens": 100}})
    params_case("thinking without max_tokens", SONNET4, {"thinking": {"type": "enabled", "budget_tokens": 3000}})
    params_case("thinking adaptive on legacy model", SONNET45, {"thinking": {"type": "adaptive"}})
    params_case("thinking adaptive on legacy model small max", SONNET45, {"thinking": {"type": "adaptive"}, "max_tokens": 1000})
    params_case("thinking adaptive on legacy model capped", SONNET45, {"thinking": {"type": "adaptive"}, "max_tokens": 1500})
    params_case("thinking adaptive on adaptive model", OPUS46, {"thinking": {"type": "adaptive"}})
    params_case("thinking enabled on opus 4.7", OPUS47, {"thinking": {"type": "enabled", "budget_tokens": 4000}})
    params_case("thinking enabled on opus 4.6", OPUS46, {"thinking": {"type": "enabled", "budget_tokens": 4000}})
    params_case("thinking forces tool_choice auto", SONNET37, {"tools": [WEATHER], "tool_choice": "required", "thinking": {"type": "enabled", "budget_tokens": 1024}})
    params_case("thinking on deepseek dropped", DEEPSEEK_R1, {"thinking": {"type": "enabled", "budget_tokens": 1024}})
    for effort in ["minimal", "low", "medium", "high", "xhigh", "max", "none", "bogus"]:
        params_case(f"reasoning_effort {effort} claude 3.7", SONNET37, {"reasoning_effort": effort})
    for effort in ["low", "high", "xhigh", "max", "none"]:
        params_case(f"reasoning_effort {effort} opus 4.6", OPUS46, {"reasoning_effort": effort})
    for effort in ["high", "xhigh", "max"]:
        params_case(f"reasoning_effort {effort} opus 4.7", OPUS47, {"reasoning_effort": effort})
        params_case(f"reasoning_effort {effort} opus 4.8", OPUS48, {"reasoning_effort": effort})
    params_case("reasoning_effort sonnet 4.6 max", SONNET46, {"reasoning_effort": "max"})
    params_case("reasoning_effort fable", FABLE51, {"reasoning_effort": "low"})
    params_case("reasoning_effort fable none", FABLE51, {"reasoning_effort": "none"})
    params_case("reasoning_effort gpt-oss", GPT_OSS, {"reasoning_effort": "high"})
    params_case("reasoning_effort gpt 5.5", GPT55, {"reasoning_effort": "medium"})
    for effort in EFFORTS:
        params_case(f"reasoning_effort {effort} gpt 5.6", GPT56, {"reasoning_effort": effort})
    params_case("reasoning_effort nova 2", NOVA2, {"reasoning_effort": "medium"})
    params_case("reasoning_effort nova 2 bad", NOVA2, {"reasoning_effort": "minimal"})
    params_case("reasoning_effort deepseek r1", DEEPSEEK_R1, {"reasoning_effort": "low"})
    params_case("reasoning_effort deepseek v3", DEEPSEEK_V3, {"reasoning_effort": "low"})
    params_case("reasoning_effort unknown", UNKNOWN, {"reasoning_effort": "low"})
    params_case("reasoning_effort arn", ARN_APP_PROFILE, {"reasoning_effort": "low"})
    params_case("reasoning_effort with max_tokens", SONNET37, {"reasoning_effort": "high", "max_tokens": 9000})
    params_case("output_config effort opus 4.5", OPUS45, {"output_config": {"effort": "high"}})
    params_case("output_config effort ceiling", OPUS47, {"output_config": {"effort": "max"}})
    params_case("service_tier priority", NOVA_PRO, {"service_tier": "priority"})
    params_case("service_tier standard", NOVA_PRO, {"service_tier": "standard"})
    params_case("service_tier auto", NOVA_PRO, {"service_tier": "auto"})
    params_case("service_tier bad", NOVA_PRO, {"service_tier": "turbo"})
    params_case("requestMetadata", NOVA_PRO, {"requestMetadata": {"team": "a"}})
    params_case("web_search_options nova", NOVA_PRO, {"web_search_options": {}})
    params_case("user and metadata ignored", HAIKU3, {"user": "u1", "metadata": {"a": "b"}, "n": 1})


def request_cases():
    request_case("plain user", HAIKU3, USER_HI)
    request_case("system and developer", SONNET45, [
        {"role": "system", "content": "You are terse."},
        {"role": "system", "content": [{"type": "text", "text": "Rule A"}, {"type": "text", "text": ""}, {"type": "text", "text": "Rule B"}]},
        {"role": "user", "content": "Hi"},
    ])
    request_case("developer role", NOVA_PRO, [{"role": "developer", "content": "Be brief."}, {"role": "user", "content": "Hi"}])
    request_case("mid conversation system", HAIKU3, [
        {"role": "system", "content": "S1"},
        {"role": "user", "content": "Q1"},
        {"role": "assistant", "content": "A1"},
        {"role": "system", "content": "Reminder"},
        {"role": "user", "content": "Q2"},
    ])
    request_case("system only", HAIKU3, [{"role": "system", "content": "S"}])
    request_case("multi turn", NOVA_PRO, [
        {"role": "user", "content": "Q1"},
        {"role": "assistant", "content": "A1  "},
        {"role": "user", "content": [{"type": "text", "text": "Q2"}]},
    ], {"max_tokens": 100, "temperature": 0.5, "top_p": 0.9, "stop": ["x"]})
    request_case("consecutive users merge", HAIKU3, [{"role": "user", "content": "a"}, {"role": "user", "content": "b"}])
    request_case("empty user content dropped", HAIKU3, [{"role": "user", "content": [{"type": "text", "text": " "}, {"type": "text", "text": "x"}]}])
    request_case("assistant prefill claude", HAIKU3, [{"role": "user", "content": "Q"}, {"role": "assistant", "content": "Sure:  "}])
    request_case("assistant first", NOVA_PRO, [{"role": "assistant", "content": "Hi there"}, {"role": "user", "content": "Q"}])
    request_case("assistant empty string", HAIKU3, [{"role": "user", "content": "Q"}, {"role": "assistant", "content": ""}, {"role": "user", "content": "Q2"}])
    request_case("image base64", NOVA_PRO, [{"role": "user", "content": [
        {"type": "text", "text": "What is this?"},
        {"type": "image_url", "image_url": {"url": f"data:image/png;base64,{PNG}"}},
        {"type": "image_url", "image_url": f"data:image/jpeg;base64,{PNG}"},
    ]}])
    request_case("image format override", NOVA_PRO, [{"role": "user", "content": [
        {"type": "image_url", "image_url": {"url": f"data:image/png;base64,{PNG}", "format": "image/webp"}},
    ]}])
    request_case("image unsupported format", NOVA_PRO, [{"role": "user", "content": [
        {"type": "image_url", "image_url": {"url": f"data:image/bmp;base64,{PNG}"}},
    ]}])
    request_case("image bad url", NOVA_PRO, [{"role": "user", "content": [{"type": "image_url", "image_url": {"url": "ftp://x/y.png"}}]}])
    request_case("file pdf", SONNET45, [{"role": "user", "content": [
        {"type": "file", "file": {"file_data": f"data:application/pdf;base64,{PDF}"}},
    ]}])
    request_case("file pdf with text and duplicate", SONNET45, [
        {"role": "user", "content": [{"type": "text", "text": "Summarize"}, {"type": "file", "file": {"file_data": f"data:application/pdf;base64,{PDF}"}}]},
        {"role": "assistant", "content": "Done"},
        {"role": "user", "content": [{"type": "text", "text": "Again"}, {"type": "file", "file": {"file_data": f"data:application/pdf;base64,{PDF}"}}]},
    ])
    for mime in ["text/plain", "text/csv", "text/html", "text/markdown", "application/msword",
                 "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
                 "application/vnd.ms-excel", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", "application/json"]:
        request_case(f"file {mime}", NOVA_PRO, [{"role": "user", "content": [
            {"type": "text", "text": "Read"}, {"type": "file", "file": {"file_data": f"data:{mime};base64,{PDF}"}}]}])
    request_case("file missing", NOVA_PRO, [{"role": "user", "content": [{"type": "file", "file": {}}]}])
    request_case("document block", SONNET45, [{"role": "user", "content": [
        {"type": "text", "text": "Read"},
        {"type": "document", "source": {"type": "base64", "media_type": "application/pdf", "data": PDF}},
    ]}])
    request_case("video", NOVA_PRO, [{"role": "user", "content": [{"type": "image_url", "image_url": {"url": f"data:video/mp4;base64,{PDF}"}}]}])
    request_case("tools and tool results", SONNET45, TOOL_TURNS, {"tools": [WEATHER, TIME], "tool_choice": "auto"})
    request_case("tools nova", NOVA_PRO, TOOL_TURNS, {"tools": [WEATHER, TIME]})
    request_case("tools llama", LLAMA31, TOOL_TURNS, {"tools": [WEATHER, TIME]})
    request_case("tools mistral ids", MISTRAL, TOOL_TURNS, {"tools": [WEATHER, TIME], "tool_choice": "required"})
    request_case("tools odd names", SONNET45, USER_HI, {"tools": [ODD_NAME, NO_PARAMS], "tool_choice": {"type": "function", "function": {"name": "1 lookup.user!"}}})
    request_case("strict tool claude", SONNET45, USER_HI, {"tools": [STRICT]})
    request_case("strict tool opus 4.7", OPUS47, USER_HI, {"tools": [STRICT]})
    request_case("strict tool nova", NOVA_PRO, USER_HI, {"tools": [STRICT]})
    request_case("tool cache_control", SONNET45, USER_HI, {"tools": [WEATHER, CACHED_TOOL]})
    request_case("tool cache_control nova", NOVA_PRO, USER_HI, {"tools": [WEATHER, CACHED_TOOL]})
    request_case("tool schema with defs no refs", SONNET45, USER_HI, {"tools": [{"type": "function", "function": {"name": "f", "parameters": {"type": "object", "properties": {"a": {"type": "string"}}, "$defs": {"X": {"type": "string"}}}}}]})
    request_case("tool schema custom type", NOVA_PRO, USER_HI, {"tools": [{"type": "function", "function": {"name": "f", "parameters": {"type": "custom", "properties": {"a": {"type": "custom"}}}}}]})
    request_case("tool schema non-object root", NOVA_PRO, USER_HI, {"tools": [{"type": "function", "function": {"name": "f", "parameters": {"properties": {"a": {"type": "string"}}}}}]})
    request_case("anthropic shaped tool", SONNET45, USER_HI, {"tools": [{"name": "calc", "description": "Calc", "input_schema": {"type": "object", "properties": {"e": {"type": "string"}}}}]})
    request_case("tool lookaround pattern llama", LLAMA31, USER_HI, {"tools": [{"type": "function", "function": {"name": "f", "parameters": {"type": "object", "properties": {"a": {"type": "string", "pattern": "^(?!x).*$"}, "b": {"type": "string", "pattern": "^[a-z]+$"}}}}}]})
    request_case("tool calls without tools", HAIKU3, TOOL_TURNS)
    request_case("parallel tool calls", SONNET45, [
        {"role": "user", "content": "Two things"},
        {"role": "assistant", "content": None, "tool_calls": [
            {"id": "a1", "type": "function", "function": {"name": "get_weather", "arguments": '{"city":"A"}'}},
            {"id": "a2", "type": "function", "function": {"name": "get_weather", "arguments": '{"city":"B"}'}},
        ]},
        {"role": "tool", "tool_call_id": "a1", "content": "1"},
        {"role": "tool", "tool_call_id": "a2", "content": "2"},
        {"role": "user", "content": "Thanks"},
    ], {"tools": [WEATHER], "parallel_tool_calls": False})
    request_case("tool call ids sanitized", SONNET45, [
        {"role": "user", "content": "x"},
        {"role": "assistant", "content": None, "tool_calls": [
            {"id": "call#1/with spaces", "type": "function", "function": {"name": "get weather", "arguments": '"just a string"'}},
            {"id": "c" * 70, "type": "function", "function": {"name": "get_time", "arguments": "not json"}},
            {"id": "c3", "type": "function", "function": {"name": "get_time", "arguments": '{"a":1} trailing'}},
        ]},
        {"role": "tool", "tool_call_id": "call#1/with spaces", "content": "r1"},
        {"role": "tool", "tool_call_id": "c" * 70, "content": "r2"},
        {"role": "tool", "tool_call_id": "c3", "content": "r3"},
    ], {"tools": [WEATHER, TIME]})
    request_case("duplicate tool results", SONNET45, [
        {"role": "user", "content": "x"},
        {"role": "assistant", "content": None, "tool_calls": [{"id": "d1", "type": "function", "function": {"name": "get_time", "arguments": "{}"}}]},
        {"role": "tool", "tool_call_id": "d1", "content": "first"},
        {"role": "tool", "tool_call_id": "d1", "content": "second"},
    ], {"tools": [TIME]})
    request_case("tool result with image claude", SONNET45, [
        {"role": "user", "content": "x"},
        {"role": "assistant", "content": None, "tool_calls": [{"id": "i1", "type": "function", "function": {"name": "get_time", "arguments": "{}"}}]},
        {"role": "tool", "tool_call_id": "i1", "content": [{"type": "text", "text": "see"}, {"type": "image_url", "image_url": {"url": f"data:image/png;base64,{PNG}"}}]},
    ], {"tools": [TIME]})
    request_case("tool result with image nova", NOVA_PRO, [
        {"role": "user", "content": "x"},
        {"role": "assistant", "content": None, "tool_calls": [{"id": "i1", "type": "function", "function": {"name": "get_time", "arguments": "{}"}}]},
        {"role": "tool", "tool_call_id": "i1", "content": [{"type": "image_url", "image_url": {"url": f"data:image/png;base64,{PNG}"}}]},
    ], {"tools": [TIME]})
    request_case("tool result with pdf", SONNET45, [
        {"role": "user", "content": "x"},
        {"role": "assistant", "content": None, "tool_calls": [{"id": "p1", "type": "function", "function": {"name": "get_time", "arguments": "{}"}}]},
        {"role": "tool", "tool_call_id": "p1", "content": [{"type": "file", "file": {"file_data": f"data:application/pdf;base64,{PDF}"}}]},
    ], {"tools": [TIME]})
    request_case("tool result then user text", SONNET45, TOOL_TURNS + [{"role": "user", "content": "And?"}], {"tools": [WEATHER, TIME]})
    request_case("cache_control system and user", SONNET45, [
        {"role": "system", "content": [{"type": "text", "text": "Long system", "cache_control": {"type": "ephemeral"}}]},
        {"role": "user", "content": [{"type": "text", "text": "Doc", "cache_control": {"type": "ephemeral", "ttl": "1h"}}, {"type": "text", "text": "Q"}]},
    ])
    request_case("cache_control string message", SONNET45, [
        {"role": "system", "content": "Sys", "cache_control": {"type": "ephemeral"}},
        {"role": "user", "content": "Q", "cache_control": {"type": "ephemeral"}},
        {"role": "assistant", "content": "A", "cache_control": {"type": "ephemeral"}},
        {"role": "user", "content": "Q2"},
    ])
    request_case("cache_control claude 3 haiku", HAIKU3, [
        {"role": "system", "content": "Sys", "cache_control": {"type": "ephemeral", "ttl": "1h"}},
        {"role": "user", "content": "Q"},
    ])
    request_case("cache_control nova", NOVA_PRO, [
        {"role": "system", "content": "Sys", "cache_control": {"type": "ephemeral", "ttl": "5m"}},
        {"role": "user", "content": [{"type": "text", "text": "Q", "cache_control": {"type": "ephemeral"}}]},
    ])
    request_case("cache_control llama ignored", LLAMA31, [
        {"role": "system", "content": "Sys", "cache_control": {"type": "ephemeral"}},
        {"role": "user", "content": "Q"},
    ])
    request_case("cache_control tool message", SONNET45, TOOL_TURNS[:3] + [{**TOOL_TURNS[3], "cache_control": {"type": "ephemeral"}}], {"tools": [WEATHER, TIME]})
    request_case("cache_control tool call", SONNET45, [
        {"role": "user", "content": "x"},
        {"role": "assistant", "content": None, "tool_calls": [{"id": "k1", "type": "function", "function": {"name": "get_time", "arguments": "{}"}, "cache_control": {"type": "ephemeral"}}]},
        {"role": "tool", "tool_call_id": "k1", "content": "r"},
    ], {"tools": [TIME]})
    request_case("thinking blocks replay claude", SONNET37, [
        {"role": "user", "content": "Q"},
        {"role": "assistant", "content": "A", "thinking_blocks": [
            {"type": "thinking", "thinking": "hmm", "signature": "sig1"},
            {"type": "redacted_thinking", "data": "opaque"},
        ], "tool_calls": [{"id": "t1", "type": "function", "function": {"name": "get_time", "arguments": "{}"}}]},
        {"role": "tool", "tool_call_id": "t1", "content": "r"},
    ], {"tools": [TIME], "thinking": {"type": "enabled", "budget_tokens": 1024}, "max_tokens": 4000})
    request_case("thinking blocks unsigned to nova", NOVA_PRO, [
        {"role": "user", "content": "Q"},
        {"role": "assistant", "content": "A", "thinking_blocks": [{"type": "thinking", "thinking": "plain thought"}, {"type": "thinking", "thinking": "signed", "signature": "s"}, {"type": "redacted_thinking", "data": "x"}]},
        {"role": "user", "content": "Q2"},
    ])
    request_case("reasoning_content without blocks", SONNET37, [
        {"role": "user", "content": "Q"},
        {"role": "assistant", "content": "A", "reasoning_content": "thoughts"},
        {"role": "user", "content": "Q2"},
    ])
    request_case("thinking params claude 3.7", SONNET37, USER_HI, {"thinking": {"type": "enabled", "budget_tokens": 2048}, "max_tokens": 8000, "temperature": 1})
    request_case("reasoning_effort opus 4.6", OPUS46, USER_HI, {"reasoning_effort": "high"})
    request_case("reasoning_effort opus 4.7 max", OPUS47, USER_HI, {"reasoning_effort": "max"})
    request_case("output_config opus 4.5", OPUS45, USER_HI, {"output_config": {"effort": "medium"}})
    request_case("adaptive on legacy", SONNET45, USER_HI, {"thinking": {"type": "adaptive"}})
    request_case("fable thinks by default", FABLE51, USER_HI, {"max_tokens": 100})
    request_case("reasoning_effort gpt-oss", GPT_OSS, USER_HI, {"reasoning_effort": "low", "max_tokens": 100})
    request_case("reasoning_effort gpt 5.5", GPT55, USER_HI, {"reasoning_effort": "low"})
    request_case("reasoning_effort nova 2", NOVA2, USER_HI, {"reasoning_effort": "high"})
    request_case("reasoning_effort deepseek v3", DEEPSEEK_V3, USER_HI, {"reasoning_effort": "high"})
    request_case("response_format tool claude 3", HAIKU3, USER_HI, {"response_format": JSON_SCHEMA_RF})
    request_case("response_format native sonnet 4.5", SONNET45, USER_HI, {"response_format": JSON_SCHEMA_RF})
    request_case("response_format native opus 4.7", OPUS47, USER_HI, {"response_format": JSON_SCHEMA_RF})
    request_case("response_format nova", NOVA_PRO, USER_HI, {"response_format": JSON_SCHEMA_RF})
    request_case("response_format gpt 5.6", GPT56, USER_HI, {"response_format": JSON_SCHEMA_RF})
    request_case("response_format gpt-oss", GPT_OSS, USER_HI, {"response_format": JSON_SCHEMA_RF})
    request_case("response_format json_object", HAIKU3, USER_HI, {"response_format": {"type": "json_object"}})
    request_case("response_format with tools", HAIKU3, USER_HI, {"response_format": JSON_SCHEMA_RF, "tools": [WEATHER]})
    request_case("parallel_tool_calls claude", SONNET45, USER_HI, {"tools": [WEATHER], "parallel_tool_calls": False, "tool_choice": "auto"})
    request_case("parallel_tool_calls nova", NOVA_PRO, USER_HI, {"tools": [WEATHER], "parallel_tool_calls": True})
    request_case("service tier and metadata", NOVA_PRO, USER_HI, {"service_tier": "flex", "requestMetadata": {"k": "v"}})
    request_case("web search nova", NOVA_PRO, USER_HI, {"web_search_options": {}, "tools": [WEATHER]})
    request_case("top_k nova", NOVA_PRO, USER_HI, None, {"top_k": 5})
    request_case("top_k claude", HAIKU3, USER_HI, None, {"top_k": 5})
    request_case("top_k llama", LLAMA31, USER_HI, None, {"top_k": 5})
    request_case("additional fields passthrough", LLAMA31, USER_HI, None, {"custom_field": {"a": 1}})
    request_case("stream popped", HAIKU3, USER_HI, {"stream": True, "max_tokens": 10})
    request_case("cohere", COHERE, [{"role": "system", "content": "S"}, {"role": "user", "content": "Q"}], {"max_tokens": 10})
    request_case("qwen", QWEN, USER_HI, {"temperature": 0.1})
    request_case("unknown model", UNKNOWN, USER_HI, {"max_tokens": 10, "reasoning_effort": "low"})
    request_case("application inference profile", ARN_APP_PROFILE, USER_HI, {"max_tokens": 10})
    request_case("no messages", HAIKU3, [])
    request_case("guarded text user", NOVA_PRO, [{"role": "user", "content": [{"type": "text", "text": "a"}]}])
    request_case("function role message", HAIKU3, [{"role": "user", "content": "x"}, {"role": "function", "name": "f", "content": "r"}])


TEXT_BODY = {"output": {"message": {"role": "assistant", "content": [{"text": "Hello!"}]}}, "stopReason": "end_turn", "usage": {"inputTokens": 5, "outputTokens": 3, "totalTokens": 8}, "metrics": {"latencyMs": 100}}


def body(content, stop="end_turn", usage=None, **extra):
    return {"output": {"message": {"role": "assistant", "content": content}}, "stopReason": stop, "usage": usage or {"inputTokens": 5, "outputTokens": 3, "totalTokens": 8}, "metrics": {"latencyMs": 1}, **extra}


def response_cases():
    response_case("text", NOVA_PRO, TEXT_BODY)
    response_case("text claude", HAIKU3, body([{"text": "Hi "}, {"text": "there"}]))
    for stop in ["end_turn", "max_tokens", "stop_sequence", "tool_use", "guardrail_intervened", "content_filtered", "model_context_window_exceeded", "weird"]:
        response_case(f"stop {stop}", NOVA_PRO, body([{"text": "x"}], stop=stop))
    response_case("tool use", SONNET45, body([{"text": "Checking."}, {"toolUse": {"toolUseId": "tu1", "name": "get_weather", "input": {"city": "Paris", "n": [1, 2.5, None, True]}}}], stop="tool_use"), {"tools": [WEATHER]})
    response_case("parallel tool use", SONNET45, body([
        {"toolUse": {"toolUseId": "tu1", "name": "get_weather", "input": {"city": "A"}}},
        {"toolUse": {"toolUseId": "tu2", "name": "get_time", "input": {}}},
    ], stop="tool_use"), {"tools": [WEATHER, TIME]})
    response_case("tool name restored", SONNET45, body([{"toolUse": {"toolUseId": "tu1", "name": "a1_lookup_user_", "input": {"id": 3}}}], stop="tool_use"), {"tools": [ODD_NAME]})
    response_case("reasoning", SONNET37, body([
        {"reasoningContent": {"reasoningText": {"text": "Let me think", "signature": "sig"}}},
        {"reasoningContent": {"redactedContent": "cmVkYWN0ZWQ="}},
        {"text": "Answer"},
    ], usage={"inputTokens": 10, "outputTokens": 50, "totalTokens": 60}, additionalModelResponseFields={"usage": {"output_tokens_details": {"thinking_tokens": 30}}}), {"thinking": {"type": "enabled", "budget_tokens": 1024}})
    response_case("reasoning tokens capped", SONNET37, body([
        {"reasoningContent": {"reasoningText": {"text": "t"}}}, {"text": "A"},
    ], usage={"inputTokens": 1, "outputTokens": 5, "totalTokens": 6}, additionalModelResponseFields={"usage": {"output_tokens_details": {"thinking_tokens": 99}}}))
    response_case("reasoning tag in text", DEEPSEEK_R1, body([{"text": "<think>inner</think>Final"}]))
    response_case("cache usage", SONNET45, body([{"text": "x"}], usage={"inputTokens": 10, "outputTokens": 2, "totalTokens": 112, "cacheReadInputTokens": 60, "cacheWriteInputTokens": 40}))
    response_case("cache usage details", SONNET45, body([{"text": "x"}], usage={"inputTokens": 10, "outputTokens": 2, "totalTokens": 112, "cacheReadInputTokens": 60, "cacheWriteInputTokens": 40, "cacheDetails": [{"ttl": "5m", "inputTokens": 30}, {"ttl": "1h", "inputTokens": 10}]}))
    response_case("cache usage details partial", SONNET45, body([{"text": "x"}], usage={"inputTokens": 10, "outputTokens": 2, "totalTokens": 112, "cacheReadInputTokens": 0, "cacheWriteInputTokens": 40, "cacheDetails": [{"ttl": "5m", "inputTokens": 30}]}))
    response_case("usage without total", NOVA_PRO, body([{"text": "x"}], usage={"inputTokens": 4, "outputTokens": 6}))
    response_case("json mode tool", HAIKU3, body([{"toolUse": {"toolUseId": "j1", "name": "json_tool_call", "input": {"name": "Ann", "age": 3}}}], stop="tool_use"), {"response_format": JSON_SCHEMA_RF})
    response_case("json mode properties unwrapped", HAIKU3, body([{"toolUse": {"toolUseId": "j1", "name": "json_tool_call", "input": {"properties": {"name": "Ann"}}}}], stop="tool_use"), {"response_format": JSON_SCHEMA_RF})
    response_case("json mode mixed tools", HAIKU3, body([
        {"text": "x"},
        {"toolUse": {"toolUseId": "j1", "name": "json_tool_call", "input": {"name": "Ann"}}},
        {"toolUse": {"toolUseId": "w1", "name": "get_weather", "input": {"city": "B"}}},
    ], stop="tool_use"), {"response_format": JSON_SCHEMA_RF, "tools": [WEATHER]})
    response_case("native json text", SONNET45, body([{"text": '{"name":"Ann","age":3}'}]), {"response_format": JSON_SCHEMA_RF})
    response_case("tool call in content", LLAMA31, body([{"text": '{"type": "function", "name": "get_weather", "parameters": {"city": "X"}}'}]), {"tools": [WEATHER]})
    response_case("empty content", NOVA_PRO, body([]))
    response_case("no message", NOVA_PRO, {"output": {}, "stopReason": "end_turn", "usage": {"inputTokens": 1, "outputTokens": 0, "totalTokens": 1}})
    response_case("service tier", NOVA_PRO, body([{"text": "x"}], serviceTier={"type": "priority"}))
    response_case("trace", NOVA_PRO, body([{"text": "x"}], trace={"guardrail": {"a": 1}}))
    response_case("citations", NOVA_PRO, body([
        {"text": " ."},
        {"citationsContent": {"content": [{"text": "Paris is the capital."}], "citations": [{"location": {"searchResultLocation": {"start": 0, "end": 5}}, "title": "Wiki", "source": "https://example.com"}]}},
    ]))
    response_case("bad body", NOVA_PRO, {"nope": True})
    response_case("unicode", NOVA_PRO, body([{"toolUse": {"toolUseId": "u1", "name": "get_weather", "input": {"city": "東京", "e": "é\n\"q\""}}}], stop="tool_use"), {"tools": [WEATHER]})


def stream_cases():
    stream_case("text", NOVA_PRO, [
        {"role": "assistant"},
        {"contentBlockIndex": 0, "delta": {"text": "Hel"}},
        {"contentBlockIndex": 0, "delta": {"text": "lo"}},
        {"contentBlockIndex": 0},
        {"stopReason": "end_turn"},
        {"usage": {"inputTokens": 3, "outputTokens": 2, "totalTokens": 5}, "metrics": {"latencyMs": 1}},
    ])
    stream_case("tool use", SONNET45, [
        {"role": "assistant"},
        {"contentBlockIndex": 0, "delta": {"text": "Let me check."}},
        {"contentBlockIndex": 0},
        {"contentBlockIndex": 1, "start": {"toolUse": {"toolUseId": "t1", "name": "get_weather"}}},
        {"contentBlockIndex": 1, "delta": {"toolUse": {"input": '{"ci'}}},
        {"contentBlockIndex": 1, "delta": {"toolUse": {"input": 'ty": "Paris"}'}}},
        {"contentBlockIndex": 1},
        {"contentBlockIndex": 2, "start": {"toolUse": {"toolUseId": "t2", "name": "get_time"}}},
        {"contentBlockIndex": 2},
        {"stopReason": "tool_use"},
        {"usage": {"inputTokens": 10, "outputTokens": 20, "totalTokens": 30, "cacheReadInputTokens": 5, "cacheWriteInputTokens": 1}, "metrics": {"latencyMs": 1}},
    ], {"tools": [WEATHER, TIME]})
    stream_case("tool name restored", SONNET45, [
        {"contentBlockIndex": 0, "start": {"toolUse": {"toolUseId": "t1", "name": "a1_lookup_user_"}}},
        {"contentBlockIndex": 0, "delta": {"toolUse": {"input": "{}"}}},
        {"contentBlockIndex": 0},
    ], {"tools": [ODD_NAME]})
    stream_case("reasoning", SONNET37, [
        {"role": "assistant"},
        {"contentBlockIndex": 0, "delta": {"reasoningContent": {"text": "Think"}}},
        {"contentBlockIndex": 0, "delta": {"reasoningContent": {"text": "ing"}}},
        {"contentBlockIndex": 0, "delta": {"reasoningContent": {"signature": "sig=="}}},
        {"contentBlockIndex": 0},
        {"contentBlockIndex": 1, "delta": {"reasoningContent": {"redactedContent": "cmVk"}}},
        {"contentBlockIndex": 1},
        {"contentBlockIndex": 2, "delta": {"text": "Answer"}},
        {"contentBlockIndex": 2},
        {"stopReason": "end_turn", "additionalModelResponseFields": {"usage": {"output_tokens_details": {"thinking_tokens": 12}}}},
        {"usage": {"inputTokens": 3, "outputTokens": 40, "totalTokens": 43}, "metrics": {"latencyMs": 1}},
    ], {"thinking": {"type": "enabled", "budget_tokens": 1024}})
    stream_case("reasoning without provider tokens", SONNET37, [
        {"contentBlockIndex": 0, "delta": {"reasoningContent": {"text": "x"}}},
        {"stopReason": "end_turn"},
        {"usage": {"inputTokens": 3, "outputTokens": 4, "totalTokens": 7}},
    ])
    stream_case("redacted start", SONNET37, [
        {"contentBlockIndex": 0, "start": {"reasoningContent": {"redactedContent": "cmVk"}}},
        {"contentBlockIndex": 0},
    ])
    stream_case("json mode", HAIKU3, [
        {"role": "assistant"},
        {"contentBlockIndex": 0, "start": {"toolUse": {"toolUseId": "j1", "name": "json_tool_call"}}},
        {"contentBlockIndex": 0, "delta": {"toolUse": {"input": '{"name":'}}},
        {"contentBlockIndex": 0, "delta": {"toolUse": {"input": '"Ann"}'}}},
        {"contentBlockIndex": 0},
        {"stopReason": "tool_use"},
    ], {"response_format": JSON_SCHEMA_RF})
    stream_case("max tokens", NOVA_PRO, [
        {"contentBlockIndex": 0, "delta": {"text": "a"}},
        {"stopReason": "max_tokens"},
    ])
    stream_case("citations and trace", NOVA_PRO, [
        {"contentBlockIndex": 0, "delta": {"citationsContent": {"citations": [{"title": "t"}]}}},
        {"trace": {"guardrail": {"x": 1}}},
        {"contentBlockIndex": 0, "delta": {"text": "a"}, "trace": {"t": 1}},
    ])
    stream_case("service tier", NOVA_PRO, [
        {"stopReason": "end_turn", "serviceTier": {"type": "flex"}},
        {"usage": {"inputTokens": 1, "outputTokens": 1, "totalTokens": 2}, "serviceTier": {"type": "flex"}},
    ])
    stream_case("message start with conversation id", NOVA_PRO, [
        {"messageStart": {"role": "assistant", "conversationId": "abc"}},
        {"contentBlockIndex": 0, "delta": {"text": "a"}},
    ])
    stream_case("bad delta", NOVA_PRO, [
        {"contentBlockIndex": "x", "delta": {"text": "a"}},
    ])


def schema_rf(schema, name="out"):
    return {"type": "json_schema", "json_schema": {"name": name, "schema": schema}}


def json_mode_cases():
    """Structured output: which schemas Bedrock's native output takes, and the json_tool_call fallback."""
    many = {"type": "object", "properties": {f"p{i}": {"type": "string"} for i in range(70)}}
    schemas = {
        "ref": {"type": "object", "properties": {"a": {"$ref": "#/$defs/A"}}, "$defs": {"A": {"type": "string"}}},
        "open object": {"type": "object", "properties": {"a": {"type": "string"}}, "additionalProperties": True},
        "nested open object": {"type": "object", "properties": {"a": {"type": "object"}}},
        "lookaround pattern": {"type": "object", "properties": {"a": {"type": "string", "pattern": "^(?=x).*$"}}},
        "plain pattern": {"type": "object", "properties": {"a": {"type": "string", "pattern": "^[a-z]+$"}}},
        "date format": {"type": "object", "properties": {"a": {"type": "string", "format": "date-time"}}},
        "odd format": {"type": "object", "properties": {"a": {"type": "string", "format": "phone"}}},
        "many properties": many,
        "constraints": {"type": "object", "properties": {"n": {"type": "integer", "minimum": 1, "maximum": 9}, "l": {"type": "array", "items": {"type": "string"}, "minItems": 2}, "s": {"type": "string", "maxLength": 3}}, "required": ["n"]},
        "any of": {"type": "object", "properties": {"a": {"anyOf": [{"type": "string"}, {"type": "null"}]}}},
        "enum": {"type": "object", "properties": {"a": {"type": "string", "enum": ["x", "y"]}, "b": {"type": "integer", "enum": ["x"]}}},
        "array root": {"type": "array", "items": {"type": "string"}},
    }
    for label, schema in schemas.items():
        for model in [SONNET45, OPUS47, NOVA_PRO]:
            params_case(f"output schema {label} {model}", model, {"response_format": schema_rf(schema)})
        request_case(f"output schema {label}", SONNET45, USER_HI, {"response_format": schema_rf(schema)})
    params_case("response_format json_schema without schema", SONNET45, {"response_format": {"type": "json_schema", "json_schema": {"name": "x"}}})
    params_case("response_format json_object with tools", HAIKU3, {"response_format": {"type": "json_object"}, "tools": [WEATHER]})
    params_case("response_format with tool_choice", HAIKU3, {"response_format": JSON_SCHEMA_RF, "tools": [WEATHER], "tool_choice": "auto"})
    request_case("response_format with thinking claude 3.7", SONNET37, USER_HI, {"response_format": JSON_SCHEMA_RF, "thinking": {"type": "enabled", "budget_tokens": 1024}})
    request_case("response_format native with output_config", OPUS46, USER_HI, {"response_format": JSON_SCHEMA_RF, "output_config": {"effort": "low"}})
    response_case("json mode only text", HAIKU3, body([{"text": "plain"}]), {"response_format": JSON_SCHEMA_RF})
    response_case("json mode tool among text", HAIKU3, body([{"text": "lead "}, {"toolUse": {"toolUseId": "j1", "name": "json_tool_call", "input": {"a": 1}}}, {"toolUse": {"toolUseId": "w", "name": "get_time", "input": {}}}], stop="tool_use"), {"response_format": JSON_SCHEMA_RF, "tools": [TIME]})
    stream_case("json mode with real tool", HAIKU3, [
        {"contentBlockIndex": 0, "start": {"toolUse": {"toolUseId": "j1", "name": "json_tool_call"}}},
        {"contentBlockIndex": 0, "delta": {"toolUse": {"input": '{"a":1}'}}},
        {"contentBlockIndex": 0},
        {"contentBlockIndex": 1, "start": {"toolUse": {"toolUseId": "t1", "name": "get_time"}}},
        {"contentBlockIndex": 1},
        {"stopReason": "tool_use"},
    ], {"response_format": JSON_SCHEMA_RF, "tools": [TIME]})


def thinking_cases():
    """Extended thinking: parameters, replay of earlier thinking, and streamed reasoning."""
    for budget in [0, 1023, 1024, 50000]:
        params_case(f"thinking budget {budget} sonnet 4", SONNET4, {"thinking": {"type": "enabled", "budget_tokens": budget}, "max_tokens": 4000})
    params_case("thinking disabled", SONNET37, {"thinking": {"type": "disabled"}})
    params_case("thinking disabled fable", FABLE51, {"thinking": {"type": "disabled"}})
    params_case("thinking enabled no budget", SONNET37, {"thinking": {"type": "enabled"}})
    params_case("thinking nova 2", NOVA2, {"thinking": {"type": "enabled", "budget_tokens": 2048}})
    params_case("thinking gpt-oss", GPT_OSS, {"thinking": {"type": "enabled", "budget_tokens": 2048}})
    params_case("thinking with tool_choice named", SONNET37, {"tools": [WEATHER], "tool_choice": {"type": "function", "function": {"name": "get_weather"}}, "thinking": {"type": "enabled", "budget_tokens": 1024}})
    params_case("thinking with max_completion_tokens", SONNET37, {"thinking": {"type": "enabled", "budget_tokens": 2048}, "max_completion_tokens": 1500})
    params_case("reasoning_effort and thinking", SONNET37, {"reasoning_effort": "low", "thinking": {"type": "enabled", "budget_tokens": 3000}})
    params_case("reasoning_effort opus 4.6 with max_tokens", OPUS46, {"reasoning_effort": "high", "max_tokens": 500})
    params_case("reasoning_effort qwen", QWEN, {"reasoning_effort": "low"})
    replay = [
        {"role": "user", "content": "Q"},
        {"role": "assistant", "content": [{"type": "thinking", "thinking": "plan", "signature": "s1"}, {"type": "text", "text": "Calling"}],
         "tool_calls": [{"id": "r1", "type": "function", "function": {"name": "get_time", "arguments": "{}"}}]},
        {"role": "tool", "tool_call_id": "r1", "content": "noon"},
        {"role": "assistant", "content": "It is noon.", "thinking_blocks": [{"type": "thinking", "thinking": "done", "signature": "s2"}]},
        {"role": "user", "content": "Thanks"},
    ]
    thinking = {"thinking": {"type": "enabled", "budget_tokens": 1024}, "max_tokens": 4000}
    request_case("thinking replay content parts", SONNET37, replay, {"tools": [TIME], **thinking})
    request_case("thinking replay without thinking", SONNET37, replay, {"tools": [TIME]})
    request_case("thinking replay opus 4.7", OPUS47, replay, {"tools": [TIME], "thinking": {"type": "adaptive"}})
    request_case("thinking replay fable", FABLE51, replay, {"tools": [TIME]})
    request_case("thinking replay nova", NOVA_PRO, replay, {"tools": [TIME]})
    request_case("thinking replay deepseek", DEEPSEEK_R1, replay, {"tools": [TIME]})
    request_case("thinking replay redacted only", SONNET37, [
        {"role": "user", "content": "Q"},
        {"role": "assistant", "content": "A", "thinking_blocks": [{"type": "redacted_thinking", "data": "cmVkYWN0ZWQ="}]},
        {"role": "user", "content": "Q2"},
    ], thinking)
    request_case("thinking replay repeated", SONNET37, [
        {"role": "user", "content": "Q"},
        {"role": "assistant", "content": None, "thinking_blocks": [{"type": "thinking", "thinking": "t", "signature": "s"}],
         "tool_calls": [{"id": "a", "type": "function", "function": {"name": "get_time", "arguments": "{}"}}]},
        {"role": "tool", "tool_call_id": "a", "content": "1"},
        {"role": "assistant", "content": None, "thinking_blocks": [{"type": "thinking", "thinking": "t", "signature": "s"}],
         "tool_calls": [{"id": "b", "type": "function", "function": {"name": "get_time", "arguments": "{}"}}]},
        {"role": "tool", "tool_call_id": "b", "content": "2"},
    ], {"tools": [TIME], **thinking})
    request_case("thinking disabled on fable", FABLE51, USER_HI, {"thinking": {"type": "disabled"}})
    request_case("thinking nova 2", NOVA2, USER_HI, {"reasoning_effort": "medium", "max_tokens": 100})
    response_case("reasoning only redacted", SONNET37, body([{"reasoningContent": {"redactedContent": "b3BhcXVl"}}, {"text": "A"}]))
    response_case("reasoning text without signature", NOVA2, body([{"reasoningContent": {"reasoningText": {"text": "hm"}}}, {"text": "A"}],
        additionalModelResponseFields={"usage": {"output_tokens_details": {"thinking_tokens": 2}}}))
    response_case("reasoning tag thinking", DEEPSEEK_R1, body([{"text": "<thinking></thinking>Final"}]))
    response_case("reasoning tag not at start", DEEPSEEK_R1, body([{"text": "x <think>a</think>b"}]))
    stream_case("reasoning start then deltas", SONNET37, [
        {"contentBlockIndex": 0, "start": {"reasoningContent": {"text": ""}}},
        {"contentBlockIndex": 0, "delta": {"reasoningContent": {"text": "a"}}},
        {"contentBlockIndex": 0},
        {"contentBlockIndex": 1, "delta": {"reasoningContent": {"text": "b"}}},
        {"contentBlockIndex": 1, "delta": {"reasoningContent": {"signature": "s"}}},
        {"contentBlockIndex": 2, "start": {"toolUse": {"toolUseId": "t", "name": "get_time"}}},
        {"contentBlockIndex": 2, "delta": {"toolUse": {"input": "{}"}}},
        {"contentBlockIndex": 2},
        {"stopReason": "tool_use", "additionalModelResponseFields": {"usage": {"output_tokens_details": {"thinking_tokens": -3}}}},
        {"usage": {"inputTokens": 1, "outputTokens": 2, "totalTokens": 3, "cacheDetails": [{"ttl": "5m", "inputTokens": 0}]}},
    ], {"tools": [TIME], "thinking": {"type": "enabled", "budget_tokens": 1024}})
    stream_case("content block index forms", NOVA_PRO, [
        {"contentBlockIndex": "2", "delta": {"toolUse": {"input": "{"}}},
        {"contentBlockIndex": 1.0, "delta": {"text": "a"}},
        {"contentBlockIndex": True, "delta": {"text": "b"}},
        {"contentBlockIndex": None, "delta": {"text": "c"}},
    ])
    stream_case("unknown event", NOVA_PRO, [{"other": 1}, {"contentBlockIndex": 0, "delta": {"other": 1}}, {"contentBlockIndex": 0, "start": {"other": 1}}])


def cache_point_cases():
    """cache_control to Bedrock cachePoint blocks."""
    request_case("cache_control assistant parts", SONNET45, [
        {"role": "user", "content": "Q"},
        {"role": "assistant", "content": [{"type": "text", "text": "A1"}, {"type": "text", "text": "A2", "cache_control": {"type": "ephemeral", "ttl": "1h"}}]},
        {"role": "user", "content": "Q2"},
    ])
    request_case("cache_control image part", SONNET45, [{"role": "user", "content": [
        {"type": "image_url", "image_url": {"url": f"data:image/png;base64,{PNG}"}, "cache_control": {"type": "ephemeral"}},
        {"type": "text", "text": "Q"},
    ]}])
    request_case("cache_control file part", SONNET45, [{"role": "user", "content": [
        {"type": "file", "file": {"file_data": f"data:application/pdf;base64,{PDF}"}, "cache_control": {"type": "ephemeral"}},
        {"type": "text", "text": "Q"},
    ]}])
    request_case("cache_control non-ephemeral", SONNET45, [
        {"role": "system", "content": "Sys", "cache_control": {"type": "persistent"}},
        {"role": "user", "content": [{"type": "text", "text": "Q", "cache_control": {"type": "ephemeral", "ttl": "2h"}}]},
    ])
    request_case("cache_control opus 4.7", OPUS47, [
        {"role": "system", "content": [{"type": "text", "text": "S", "cache_control": {"type": "ephemeral", "ttl": "1h"}}]},
        {"role": "user", "content": "Q", "cache_control": {"type": "ephemeral"}},
    ], {"tools": [CACHED_TOOL]})
    request_case("cache_control nova tool", NOVA_PRO, TOOL_TURNS[:3] + [{**TOOL_TURNS[3], "cache_control": {"type": "ephemeral"}}], {"tools": [WEATHER, TIME]})
    request_case("cache_control thinking block", SONNET37, [
        {"role": "user", "content": "Q"},
        {"role": "assistant", "content": [{"type": "thinking", "thinking": "t", "signature": "s", "cache_control": {"type": "ephemeral"}}, {"type": "text", "text": "A"}]},
        {"role": "user", "content": "Q2"},
    ], {"thinking": {"type": "enabled", "budget_tokens": 1024}, "max_tokens": 4000})
    request_case("cache_control mistral", MISTRAL, [{"role": "system", "content": "S", "cache_control": {"type": "ephemeral"}}, {"role": "user", "content": "Q"}])


def media_cases():
    """Images, documents and video."""
    for fmt in ["gif", "webp", "jpg"]:
        request_case(f"image {fmt}", NOVA_PRO, [{"role": "user", "content": [{"type": "image_url", "image_url": {"url": f"data:image/{fmt};base64,{PNG}"}}]}])
    for mime in ["video/3gpp", "video/quicktime", "video/webm", "video/x-flv", "video/mpeg", "video/x-matroska"]:
        request_case(f"video {mime}", NOVA_PRO, [{"role": "user", "content": [{"type": "video_url", "video_url": {"url": f"data:{mime};base64,{PDF}"}}]}])
    request_case("image not base64", NOVA_PRO, [{"role": "user", "content": [{"type": "image_url", "image_url": {"url": "data:image/png,rawbytes"}}]}])
    request_case("image no media type", NOVA_PRO, [{"role": "user", "content": [{"type": "image_url", "image_url": {"url": f"data:;base64,{PNG}"}}]}])
    request_case("file with filename", SONNET45, [{"role": "user", "content": [
        {"type": "text", "text": "Read"},
        {"type": "file", "file": {"file_data": f"data:application/pdf;base64,{PDF}", "filename": "report.final.pdf"}},
    ]}])
    request_case("file with format", NOVA_PRO, [{"role": "user", "content": [
        {"type": "text", "text": "Read"},
        {"type": "file", "file": {"file_data": f"data:application/octet-stream;base64,{PDF}", "format": "application/pdf"}},
    ]}])
    request_case("file image", NOVA_PRO, [{"role": "user", "content": [{"type": "file", "file": {"file_data": f"data:image/png;base64,{PNG}"}}]}])
    request_case("file id only", NOVA_PRO, [{"role": "user", "content": [{"type": "file", "file": {"file_id": "file-abc"}}]}])
    request_case("file only no text", NOVA_PRO, [{"role": "user", "content": [{"type": "file", "file": {"file_data": f"data:text/plain;base64,{PDF}"}}]}])
    request_case("two documents", SONNET45, [{"role": "user", "content": [
        {"type": "text", "text": "Compare"},
        {"type": "file", "file": {"file_data": f"data:application/pdf;base64,{PDF}"}},
        {"type": "file", "file": {"file_data": f"data:text/plain;base64,{PNG}"}},
    ]}])
    request_case("document text source", SONNET45, [{"role": "user", "content": [
        {"type": "text", "text": "Read"},
        {"type": "document", "source": {"type": "text", "media_type": "text/plain", "data": "hello"}, "title": "T"},
    ]}])
    request_case("system with image", SONNET45, [
        {"role": "system", "content": [{"type": "text", "text": "S"}, {"type": "image_url", "image_url": {"url": f"data:image/png;base64,{PNG}"}}]},
        {"role": "user", "content": "Q"},
    ])
    request_case("tool result images mixed", SONNET45, [
        {"role": "user", "content": "x"},
        {"role": "assistant", "content": None, "tool_calls": [{"id": "m1", "type": "function", "function": {"name": "get_time", "arguments": "{}"}}]},
        {"role": "tool", "tool_call_id": "m1", "content": [
            {"type": "image_url", "image_url": {"url": f"data:image/png;base64,{PNG}"}},
            {"type": "text", "text": "between"},
            {"type": "image_url", "image_url": {"url": f"data:image/jpeg;base64,{PNG}"}},
        ]},
        {"role": "user", "content": "And?"},
    ], {"tools": [TIME]})
    for model in [LLAMA31, MISTRAL, GPT_OSS, OPUS47]:
        request_case(f"tool result image {model}", model, [
            {"role": "user", "content": "x"},
            {"role": "assistant", "content": None, "tool_calls": [{"id": "m1", "type": "function", "function": {"name": "get_time", "arguments": "{}"}}]},
            {"role": "tool", "tool_call_id": "m1", "content": [{"type": "text", "text": "see"}, {"type": "image_url", "image_url": {"url": f"data:image/png;base64,{PNG}"}}]},
        ], {"tools": [TIME]})
    request_case("tool result json content", NOVA_PRO, [
        {"role": "user", "content": "x"},
        {"role": "assistant", "content": None, "tool_calls": [{"id": "j1", "type": "function", "function": {"name": "get_time", "arguments": "{}"}}]},
        {"role": "tool", "tool_call_id": "j1", "content": [{"type": "text", "text": '{"a": 1}'}]},
    ], {"tools": [TIME]})
    request_case("tool result empty", NOVA_PRO, [
        {"role": "user", "content": "x"},
        {"role": "assistant", "content": None, "tool_calls": [{"id": "e1", "type": "function", "function": {"name": "get_time", "arguments": ""}}]},
        {"role": "tool", "tool_call_id": "e1", "content": ""},
    ], {"tools": [TIME]})


def tool_cases():
    """Tool schemas and choices on more model families."""
    lookaround = {"type": "function", "function": {"name": "f", "parameters": {"type": "object", "properties": {"a": {"type": "string", "pattern": "^(?!x).*$"}, "n": {"type": "object", "properties": {"b": {"type": "string", "pattern": "(?<=a)b"}}}}}}}
    for model in [SONNET45, OPUS47, NOVA_PRO, MISTRAL, GPT_OSS, DEEPSEEK_V3]:
        request_case(f"tool lookaround {model}", model, USER_HI, {"tools": [lookaround]})
    for model in [NOVA_PRO, LLAMA33, MISTRAL, GPT_OSS, COHERE]:
        params_case(f"tool_choice required {model}", model, {"tools": [WEATHER], "tool_choice": "required"})
        params_case(f"tool_choice named {model}", model, {"tools": [WEATHER], "tool_choice": {"type": "function", "function": {"name": "get_weather"}}})
    request_case("parallel_tool_calls with tool_choice any", SONNET45, USER_HI, {"tools": [WEATHER], "parallel_tool_calls": False, "tool_choice": "required"})
    request_case("parallel_tool_calls opus 4.7", OPUS47, USER_HI, {"tools": [WEATHER], "parallel_tool_calls": False})
    request_case("tool unnamed", NOVA_PRO, USER_HI, {"tools": [{"type": "function", "function": {"name": "", "parameters": {"type": "object"}}}]})
    request_case("tool description", NOVA_PRO, USER_HI, {"tools": [{"type": "function", "function": {"name": "d", "description": "Does d", "parameters": {"type": "object"}}}]})


GROK = "us.xai.grok-4.6"
KIMI = "moonshotai.kimi-k3"


def more_cases():
    """Model families with their own rules, and edge cases of the schema and message checks."""
    lookaround = {"type": "function", "function": {"name": "f", "parameters": {"type": "object", "properties": {"a": {"type": "string", "pattern": "^(?!x).*$"}, "b": {"type": "array", "items": {"type": "string", "pattern": "(?<=a)b"}}, "c": {"type": "string", "pattern": "^ok$"}}}}}
    for model in [GROK, KIMI, UNKNOWN]:
        request_case(f"tool lookaround {model}", model, USER_HI, {"tools": [lookaround, WEATHER]})
        params_case(f"sampling {model}", model, {"temperature": 0.2, "max_tokens": 10, "stop": ["s"]})
    for model in [GPT56, GROK, KIMI]:
        request_case(f"tool result image {model}", model, [
            {"role": "user", "content": "x"},
            {"role": "assistant", "content": None, "tool_calls": [{"id": "m1", "type": "function", "function": {"name": "get_time", "arguments": "{}"}}]},
            {"role": "tool", "tool_call_id": "m1", "content": [{"type": "text", "text": "see"}, {"type": "image_url", "image_url": {"url": f"data:image/png;base64,{PNG}"}}]},
            {"role": "user", "content": "And?"},
        ], {"tools": [TIME]})
    request_case(f"tool result only image {GPT56}", GPT56, [
        {"role": "user", "content": "x"},
        {"role": "assistant", "content": None, "tool_calls": [
            {"id": "m1", "type": "function", "function": {"name": "get_time", "arguments": "{}"}},
            {"id": "m2", "type": "function", "function": {"name": "get_time", "arguments": "{}"}},
        ]},
        {"role": "tool", "tool_call_id": "m1", "content": [{"type": "image_url", "image_url": {"url": f"data:image/png;base64,{PNG}"}}]},
        {"role": "tool", "tool_call_id": "m2", "content": "plain"},
    ], {"tools": [TIME]})
    params_case("response_format without type", SONNET45, {"response_format": {"json_schema": {"schema": SCHEMA}}})
    unions = {"type": "object", "properties": {f"u{i}": {"type": ["string", "null"]} for i in range(17)}, "required": [f"u{i}" for i in range(17)]}
    branches = {"type": "object", "properties": {**{f"o{i}": {"type": "string"} for i in range(8)}, **{f"r{i}": {"type": "string"} for i in range(8)}}, "required": [f"r{i}" for i in range(8)]}
    schemas = {
        "unresolvable ref": {"type": "object", "properties": {"a": {"$ref": "#/$defs/Missing"}}, "$defs": {"A": {"type": "string"}}},
        "cyclic refs": {"type": "object", "properties": {"a": {"$ref": "#/$defs/A"}}, "$defs": {"A": {"type": "object", "properties": {"b": {"$ref": "#/$defs/B"}}, "required": ["b"]}, "B": {"type": "object", "properties": {"a": {"$ref": "#/$defs/A"}}, "required": ["a"]}}},
        "self ref": {"type": "object", "properties": {"n": {"$ref": "#/$defs/Node"}}, "$defs": {"Node": {"type": "object", "properties": {"next": {"$ref": "#/$defs/Node"}}}}},
        "definitions ref": {"type": "object", "properties": {"a": {"$ref": "#/definitions/A"}}, "definitions": {"A": {"type": "string"}}, "required": ["a"]},
        "unions": unions,
        "grammar branches": branches,
        "optional 25": {"type": "object", "properties": {f"o{i}": {"type": "integer"} for i in range(25)}},
    }
    for label, schema in schemas.items():
        for model in [SONNET45, OPUS47]:
            params_case(f"output schema {label} {model}", model, {"response_format": schema_rf(schema)})
    for model in [NOVA_PRO, LLAMA31, MISTRAL, OPUS47, GPT_OSS]:
        request_case(f"mid conversation system {model}", model, [
            {"role": "system", "content": "S1"},
            {"role": "user", "content": "Q1"},
            {"role": "assistant", "content": "A1"},
            {"role": "system", "content": [{"type": "text", "text": "Reminder"}]},
            {"role": "user", "content": "Q2"},
        ])
        request_case(f"assistant prefill {model}", model, [{"role": "user", "content": "Q"}, {"role": "assistant", "content": [{"type": "text", "text": "Sure:  "}]}])
    request_case("system part cache_control nova", NOVA_PRO, [
        {"role": "system", "content": [{"type": "text", "text": "A", "cache_control": {"type": "ephemeral"}}, {"type": "text", "text": "B"}]},
        {"role": "user", "content": "Q"},
    ])
    request_case("system unknown part", SONNET45, [{"role": "system", "content": [{"type": "input_audio", "input_audio": {}}]}, {"role": "user", "content": "Q"}])
    request_case("parallel_tool_calls with named tool_choice", SONNET45, USER_HI, {"tools": [WEATHER], "parallel_tool_calls": True, "tool_choice": {"type": "function", "function": {"name": "get_weather"}}})
    request_case("parallel_tool_calls with thinking", SONNET37, USER_HI, {"tools": [WEATHER], "parallel_tool_calls": False, "thinking": {"type": "enabled", "budget_tokens": 1024}})
    for model in [SONNET4, OPUS46, HAIKU3]:
        params_case(f"thinking budget over max_tokens {model}", model, {"thinking": {"type": "enabled", "budget_tokens": 5000}, "max_tokens": 3000})
        params_case(f"thinking adaptive {model}", model, {"thinking": {"type": "adaptive"}, "max_tokens": 20000})
    params_case("thinking legacy on opus 4.7 with max_tokens", OPUS47, {"thinking": {"type": "enabled", "budget_tokens": 8000}, "max_tokens": 4000})
    params_case("thinking legacy on opus 4.7 small", OPUS47, {"thinking": {"type": "enabled", "budget_tokens": 1024}})
    params_case("thinking legacy on fable", FABLE51, {"thinking": {"type": "enabled", "budget_tokens": 30000}})
    params_case("reasoning_effort opus 4.6 output_config", OPUS46, {"reasoning_effort": "low", "output_config": {"effort": "high"}})
    response_case("tool use unicode name restore miss", SONNET45, body([{"toolUse": {"toolUseId": "x", "name": "unknown_tool", "input": {}}}], stop="tool_use"), {"tools": [ODD_NAME]})
    response_case("tool call in content unknown tool", LLAMA31, body([{"text": '{"type": "function", "name": "nope", "parameters": {}}'}]), {"tools": [WEATHER]})
    response_case("tool call in content arguments", LLAMA31, body([{"text": '{"type": "function", "name": "get_weather", "arguments": {"city": "Y"}}'}]), {"tools": [WEATHER]})
    response_case("citations with text", NOVA_PRO, body([
        {"text": "Answer 1."},
        {"citationsContent": {"content": [{"text": "A"}, {"text": "B"}], "citations": [{"location": {"searchResultLocation": {"start": 1, "end": 2}}}, {"location": {"web": {"url": "u"}}}]}},
    ]))


def replay_cases():
    """Thinking replay: blocks in content and in thinking_blocks, and encrypted reasoning."""
    thinking = {"thinking": {"type": "enabled", "budget_tokens": 1024}, "max_tokens": 4000}
    t1 = {"type": "thinking", "thinking": "one", "signature": "s1"}
    t2 = {"type": "thinking", "thinking": "two", "signature": "s2"}
    t3 = {"type": "thinking", "thinking": "three", "signature": "s3"}
    red = {"type": "redacted_thinking", "data": "cmVkYWN0ZWQ="}
    unsigned = {"type": "thinking", "thinking": "plain"}
    def turn(content, blocks):
        return [{"role": "user", "content": "Q"}, {"role": "assistant", "content": content, "thinking_blocks": blocks}, {"role": "user", "content": "Q2"}]
    text = {"type": "text", "text": "A"}
    for model in [SONNET37, NOVA_PRO]:
        request_case(f"replay anchored middle {model}", model, turn([t2, text], [t1, t2, t3]), thinking)
        request_case(f"replay two anchors {model}", model, turn([t1, text, t3], [t1, t2, t3, red]), thinking)
        request_case(f"replay redacted anchor {model}", model, turn([{"type": "redacted_thinking", "data": "redacted"}, text], [t1, red]), thinking)
        request_case(f"replay unsigned anchor {model}", model, turn([unsigned, text], [t1, unsigned]), thinking)
        request_case(f"replay no anchor {model}", model, turn([t3, text], [t1, t2]), thinking)
        request_case(f"replay duplicate in content {model}", model, turn([t1, t1, text], [t1, t2]), thinking)
        enc = {"type": "thinking", "thinking": "summary", "signature": "litellm_encrypted_reasoning:abc"}
        enc_red = {"type": "redacted_thinking", "data": "litellm_encrypted_reasoning:xyz"}
        request_case(f"replay encrypted reasoning {model}", model, turn("A", [enc, enc_red, t1]), thinking)


def main():
    write_capabilities(snapshot_model_ids())
    params_cases()
    request_cases()
    response_cases()
    stream_cases()
    json_mode_cases()
    thinking_cases()
    cache_point_cases()
    media_cases()
    tool_cases()
    more_cases()
    replay_cases()
    os.makedirs(GOLDEN, exist_ok=True)
    for name, cases in (("params", PARAMS), ("request", REQUESTS), ("response", RESPONSES), ("stream", STREAMS)):
        with open(os.path.join(GOLDEN, f"{name}.json"), "w") as f:
            json.dump(cases, f, indent=1, ensure_ascii=False, sort_keys=True)
            f.write("\n")
        print(f"{name}: {len(cases)} cases")


main()
