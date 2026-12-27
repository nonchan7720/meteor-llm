"""Prints the golden cases of chat_params_test.go: what LiteLLM sends a provider, and logs as model_parameters, for a
call with allowed_openai_params, and for one to a deployment that declares the reasoning efforts it takes (model_info's
reasoning_effort_levels) or allows parameters itself, and for other fields that need mapping. Each case is a real Router
call against a local server standing in for the provider.

  LITELLM_LOCAL_MODEL_COST_MAP=True python -I chat_params.py > ../chat_params.json

in the image pkg/domain/cost/testdata/gen/litellm.env pins.
"""

import asyncio
import json
import logging
import subprocess
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import litellm
from litellm import Router
from litellm.integrations.custom_logger import CustomLogger

litellm.suppress_debug_info = True
logging.disable(logging.CRITICAL)

ANSWERS = {
    "messages": {
        "id": "msg_1", "type": "message", "role": "assistant", "model": "claude-x", "content": [{"type": "text", "text": "hi"}],
        "stop_reason": "end_turn", "usage": {"input_tokens": 3, "output_tokens": 2},
    },
    "completions": {
        "id": "c1", "object": "chat.completion", "created": 1, "model": "gpt-4o",
        "choices": [{"index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": "hi"}}],
        "usage": {"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
    },
    "responses": {
        "id": "resp_1", "object": "response", "created_at": 1, "status": "completed", "model": "gpt-x",
        "output": [{"type": "message", "id": "m", "status": "completed", "role": "assistant",
                    "content": [{"type": "output_text", "text": "hi", "annotations": []}]}],
        "usage": {"input_tokens": 3, "output_tokens": 2, "total_tokens": 5},
    },
    "converse": {
        "output": {"message": {"role": "assistant", "content": [{"text": "hi"}]}}, "stopReason": "end_turn",
        "usage": {"inputTokens": 3, "outputTokens": 2, "totalTokens": 5}, "metrics": {"latencyMs": 1},
    },
}
SENT = []


class Provider(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        SENT.append(json.loads(self.rfile.read(int(self.headers["content-length"]))))
        data = json.dumps(ANSWERS[self.path.split("?")[0].rsplit("/", 1)[-1]]).encode()
        self.send_response(200)
        self.send_header("content-type", "application/json")
        self.send_header("content-length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


class Log(CustomLogger):
    def __init__(self):
        super().__init__()
        self.payloads = []

    async def async_log_success_event(self, kwargs, response_obj, start_time, end_time):
        self.payloads.append(kwargs["standard_logging_object"])

    async_log_failure_event = async_log_success_event


def enabled(budget, **more):
    return {"type": "enabled", "budget_tokens": budget, **more}


ALLOWED = {
    "chat": (["claude-bedrock", "nova"], {
        "temperature": 0.3, "top_p": 0.4, "unknown": 1, "stop": ["x"], "n": 2, "seed": 3, "user": "u", "max_tokens": 5,
        "max_completion_tokens": 6, "verbosity": "low", "logprobs": True, "prediction": {"type": "content", "content": "hi"},
        "thinking": enabled(1024), "reasoning_effort": "low", "functions": [{"name": "f", "parameters": {"type": "object", "properties": {}}}],
        "response_format": {"type": "json_object"}, "parallel_tool_calls": True, "web_search_options": {}, "prompt_cache_key": "k",
        "tool_choice": "none", "store": True, "service_tier": "flex",
    }),
    "responses": (["gpt", "gpt-o3", "gpt-5", "azure", "azure-o3", "azure-5", "claude", "claude-bedrock", "nova"], {
        "temperature": 0.3, "top_p": 0.4, "context_management": [{"type": "compaction"}], "unknown": 1, "stop": ["x"], "max_tool_calls": 3,
        "truncation": "auto", "include": ["reasoning.encrypted_content"], "background": False, "prompt_cache_key": "k", "store": True,
        "reasoning": {"effort": "low"}, "text": {"verbosity": "low"}, "service_tier": "flex", "stream_options": {"include_obfuscation": False},
        "n": 2, "thinking": enabled(1024), "prompt_cache_retention": "24h", "seed": 3, "max_tokens": 5, "logprobs": True, "top_logprobs": 2,
        "user": "u", "safety_identifier": "s", "verbosity": "low", "client_metadata": {"a": "b"}, "prompt": {"id": "p"},
    }),
    "messages": (["gpt", "gpt-o3", "gpt-5", "azure", "azure-o3", "azure-5", "claude-bedrock", "nova", "claude"], {
        "temperature": 0.3, "top_p": 0.4, "unknown": 1, "service_tier": "flex", "stream_options": {"a": 1}, "max_tokens": 100, "top_k": 5,
    }),
}
OPENAI_CM = [{"type": "compaction", "compact_threshold": 9.5, "x": 1}, {"type": "y"}, 3]
SCHEMA = {"additionalProperties": False, "properties": {"api_key": {"type": "string"}, "b": {"type": "string"}}, "type": "object"}
OTHERS = {
    "chat": (["gpt", "azure", "claude-bedrock"], {
        "sensitive": {"prompt_cache_key": "k", "allowed_openai_params": ["prompt_cache_key"],
                      "response_format": {"type": "json_schema", "json_schema": {"name": "a", "schema": SCHEMA}}},
        "context": {"context_management": OPENAI_CM},
    }),
    "responses": (["claude", "claude-bedrock", "nova"], {
        "context": {"context_management": [{"type": "compaction"}]},
        "context-threshold": {"context_management": OPENAI_CM, "allowed_openai_params": ["context_management"]},
        "context-other": {"context_management": [{"type": "y"}], "allowed_openai_params": ["context_management"]},
        "context-text": {"context_management": "s"},
        "context-edits": {"context_management": {"edits": [{"type": "clear_tool_uses_20250919"}, {"type": "compact_20260112"}], "a": 1}},
        "context-object": {"context_management": {"a": 1}},
        "untranslatable": {"max_tool_calls": 3, "prompt_cache_options": {"a": 1}},
        "adaptive": {"thinking": {"type": "adaptive"}, "max_output_tokens": 1500},
        "disabled": {"thinking": {"type": "disabled"}},
    }),
    "messages": (["claude-bedrock", "nova"], {
        "context": {"context_management": {"edits": [{"type": "compact_20260112"}]}},
    }),
}
# to deployments whose litellm_params allow seed and top_p
DEPLOYED = {
    "chat": (["gpt-o3", "azure-o3", "claude-bedrock", "nova"], {
        "seed": {"seed": 3, "top_p": 0.4, "logprobs": True, "drop_params": True},
        "own": {"seed": 3, "top_p": 0.4, "allowed_openai_params": "seed"},
        "null": {"seed": 3, "allowed_openai_params": None, "drop_params": True},
    }),
    "responses": (["gpt-5", "azure-5", "claude", "nova"], {
        "seed": {"seed": 3, "top_p": 0.4, "drop_params": True},
        "own": {"top_p": 0.4, "allowed_openai_params": []},
    }),
    "messages": (["azure-o3", "claude-bedrock"], {"top_p": {"top_p": 0.4}}),
}
EFFORTS = ["none", "medium", "max", "default", "bogus"]
LEVELS = {
    "chat": (["gpt", "azure", "claude-bedrock", "opus-bedrock", "nova", "nova-2", "gpt-oss"], {
        **{e: {"reasoning_effort": e} for e in EFFORTS},
        "thinking": {"thinking": enabled(3000)},
        "thinking-display": {"thinking": enabled(3000, display="summarized")},
        "thinking-off": {"thinking": {"type": "disabled"}},
        "thinking-adaptive": {"thinking": {"type": "adaptive"}},
        "thinking-high": {"thinking": enabled(9000), "reasoning_effort": "medium"},
        "thinking-default": {"thinking": enabled(9000), "reasoning_effort": "default"},
        "thinking-bogus": {"thinking": enabled(9000), "reasoning_effort": "bogus"},
        "output": {"output_config": {"effort": "medium"}},
        "output-thinking": {"output_config": {"effort": "medium"}, "thinking": enabled(9000)},
        "output-default": {"output_config": {"effort": "default"}, "thinking": enabled(9000)},
        "format": {"reasoning_effort": "medium", "max_tokens": 9000, "response_format": {"type": "json_schema", "json_schema": {
            "name": "a", "schema": {"additionalProperties": False, "properties": {"a": {"type": "string"}}, "type": "object"}}}},
    }),
    "responses": (["gpt-5", "azure-5", "claude", "opus", "claude-bedrock", "opus-bedrock", "nova", "gpt-oss"], {
        **{e: {"reasoning": {"effort": e}} for e in EFFORTS},
        "summary": {"reasoning": {"effort": "medium", "summary": "auto"}},
        "thinking": {"thinking": enabled(3000)},
        "thinking-adaptive": {"thinking": {"type": "adaptive"}, "max_output_tokens": 1500},
        "thinking-default": {"thinking": enabled(9000), "reasoning": {"effort": "default"}},
        "thinking-format": {"thinking": enabled(3000), "text": {"format": {"type": "json_schema", "name": "a", "schema": {
            "additionalProperties": False, "properties": {"a": {"type": "string"}}, "type": "object"}}}},
        "thinking-tool": {"thinking": enabled(3000), "tool_choice": "required", "tools": [
            {"type": "function", "name": "f", "parameters": {"properties": {}, "type": "object"}}]},
    }),
    "messages": (["azure", "azure-5", "claude-bedrock", "opus-bedrock", "nova"], {
        "thinking": {"thinking": enabled(3000), "max_tokens": 9999},
        "thinking-off": {"thinking": {"type": "disabled"}},
        "adaptive": {"thinking": {"type": "adaptive"}},
        "output": {"output_config": {"effort": "medium"}},
        "output-thinking": {"output_config": {"effort": "medium"}, "thinking": enabled(3000), "max_tokens": 9999},
    }),
}

# the Messages API's efforts to the Responses API, by what the cost map and the deployment say of the model
EFFORT_MODELS = [
    "gpt-4o", "o3", "gpt-5", "gpt-5-codex", "gpt-5-search-api", "gpt-5-pro", "gpt-5.1", "gpt-5.4-pro", "gpt-5.5", "gpt-6-astra", "gpt-6-sol",
    "chat-latest", "gpt-7", "mine",
]
EFFORT_INFOS = [
    ("mine", {"base_model": "gpt-5"}), ("mine", {"base_model": "openai/gpt-6-sol"}), ("mine", {"supports_reasoning": True}),
    ("mine", {"supports_reasoning": False}), ("mine", {"supports_minimal_reasoning_effort": True}), ("mine", {"mode": "chat"}),
    ("gpt-5", {"supports_reasoning": False}), ("gpt-5", {"supports_none_reasoning_effort": True}), ("gpt-5.1", {"default_reasoning_effort": "low"}),
    ("gpt-5", {"base_model": "gpt-4o"}), ("gpt-5", {"base_model": "gpt-5.1"}), ("gpt-4o", {"reasoning_effort_levels": ["low", "high"]}),
    ("gpt-5", {"reasoning_effort_levels": []}), ("gpt-5", {"reasoning_effort_levels": ["none"]}), ("mine", {"reasoning_effort_levels": ["none", "max"]}),
    ("gpt-5.6", {"reasoning_effort_levels": ["minimal", "low"], "reasoning_effort_rounding": "down"}),
]
TOOL_RESULT = [
    {"role": "user", "content": "hi"},
    {"role": "assistant", "content": [{"type": "tool_use", "id": "t", "name": "f", "input": {}}]},
    {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "t", "content": "1"}]},
]
EFFORT_BODIES = {
    **{f"output-{e}": {"output_config": {"effort": e}} for e in ["none", "minimal", "low", "medium", "xhigh", "max", "default", "bogus"]},
    "output-empty": {"output_config": {"effort": ""}},
    "output-number": {"output_config": {"effort": 3}},
    "thinking": {"thinking": enabled(3000), "max_tokens": 9999},
    "thinking-minimal": {"thinking": enabled(100)},
    "thinking-none": {"thinking": enabled("x")},
    "thinking-low": {"thinking": enabled(1024), "output_config": {"effort": "max"}, "max_tokens": 9999},
    "thinking-high": {"thinking": enabled(9000), "output_config": {"effort": "minimal"}, "max_tokens": 9999},
    "thinking-bogus": {"thinking": enabled(9000), "output_config": {"effort": "bogus"}, "max_tokens": 9999},
    "off": {"thinking": {"type": "disabled"}},
    "off-output": {"thinking": {"type": "disabled"}, "output_config": {"effort": "high"}},
    "adaptive": {"thinking": {"type": "adaptive"}},
    "adaptive-max": {"thinking": {"type": "adaptive", "display": "summarized"}, "output_config": {"effort": "max"}},
    "between": {"thinking": {"type": "between_tools"}},
    "between-tools": {"thinking": {"type": "between_tools"}, "messages": TOOL_RESULT},
    "effort": {"reasoning_effort": "low", "output_config": {"effort": "high"}},
    "effort-bogus": {"reasoning_effort": "low", "output_config": {"effort": "bogus"}, "thinking": {"type": "adaptive"}},
    "effort-object": {"reasoning_effort": {"effort": "max", "summary": "auto"}},
    "effort-thinking": {"reasoning_effort": "low", "thinking": enabled(3000), "max_tokens": 9999},
    "reasoning": {"reasoning": {"effort": "low"}},
}


def effort_deployments(url):
    openai = {"api_base": url + "/v1", "api_key": "k"}
    return (
        [{"model_name": f"effort-{m}", "litellm_params": {"model": f"openai/{m}", **openai}} for m in EFFORT_MODELS]
        + [
            {"model_name": f"effort-info-{i}", "litellm_params": {"model": f"openai/{m}", **openai}, "model_info": info}
            for i, (m, info) in enumerate(EFFORT_INFOS)
        ]
    )


def deployments(url):
    aws = {"aws_access_key_id": "a", "aws_secret_access_key": "s", "aws_region_name": "us-east-1", "aws_bedrock_runtime_endpoint": url}
    azure = {"api_base": url, "api_key": "k", "api_version": "2025-04-01-preview"}
    openai = {"api_base": url + "/v1", "api_key": "k"}
    anthropic = {"api_base": url, "api_key": "k"}
    models = {
        "gpt": {"model": "openai/gpt-4o", **openai},
        "gpt-o3": {"model": "openai/o3-mini", **openai},
        "gpt-5": {"model": "openai/gpt-5.1", **openai},
        "azure": {"model": "azure/gpt-4o", **azure},
        "azure-o3": {"model": "azure/o3", **azure},
        "azure-5": {"model": "azure/gpt-5.1", **azure},
        "claude": {"model": "anthropic/claude-sonnet-4-5", **anthropic},
        "opus": {"model": "anthropic/claude-opus-4-7", **anthropic},
        "claude-bedrock": {"model": "bedrock/converse/anthropic.claude-sonnet-4-5-20250929-v1:0", **aws},
        "opus-bedrock": {"model": "bedrock/converse/anthropic.claude-opus-4-7", **aws},
        "nova": {"model": "bedrock/converse/amazon.nova-pro-v1:0", **aws},
        "nova-2": {"model": "bedrock/converse/amazon.nova-2-lite-v1:0", **aws},
        "gpt-oss": {"model": "bedrock/converse/openai.gpt-oss-120b-1:0", **aws},
    }
    out = [{"model_name": name, "litellm_params": params} for name, params in models.items()]
    out += [
        {"model_name": name + "-allowed", "litellm_params": {**params, "allowed_openai_params": ["seed", "top_p"]}}
        for name, params in models.items()
    ]
    return out + [
        {"model_name": name + "-levels", "litellm_params": params, "model_info": {"reasoning_effort_levels": ["low", "high"]}}
        for name, params in models.items()
    ]


async def run(route, log, api, model, name, body):
    log.payloads.clear()
    SENT.clear()
    prompt = {"input": "hi"} if api == "responses" else {"messages": [{"role": "user", "content": "hi"}]}
    if api == "messages":
        prompt["max_tokens"] = 64
    body = {**prompt, **body}
    case = {"api": api, "model": model, "name": name, "request": body}
    call = {"responses": route.aresponses, "chat": route.acompletion, "messages": route.aanthropic_messages}[api]
    try:
        await call(model=model, **json.loads(json.dumps(body)))
        case["sent"] = SENT[0]
    except Exception as e:
        case["error"] = {"class": type(e).__name__, "status": e.status_code}
    for _ in range(100):
        if log.payloads:
            break
        await asyncio.sleep(0.02)
    case["model_parameters"] = log.payloads[0]["model_parameters"]
    return case


async def main():
    server = ThreadingHTTPServer(("127.0.0.1", 0), Provider)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    log = Log()
    litellm.callbacks = [log]
    url = f"http://127.0.0.1:{server.server_port}"
    route = Router(deployments(url), num_retries=0)
    cases = []
    for api, (models, fields) in ALLOWED.items():
        for model in models:
            for field, value in fields.items():
                for drop in ({}, {"drop_params": True}):
                    body = {field: value, "allowed_openai_params": [field], **drop}
                    cases.append(await run(route, log, api, model, f"allowed/{field}{'-dropped' * bool(drop)}", body))
    for kind, group in (("-levels", LEVELS), ("", OTHERS)):
        for api, (models, bodies) in group.items():
            for model in models:
                for name, body in bodies.items():
                    for drop in ({}, {"drop_params": True}):
                        cases.append(await run(route, log, api, model + kind, f"{name}{'-dropped' * bool(drop)}", {**body, **drop}))
    for api, (models, bodies) in DEPLOYED.items():
        for model in models:
            for name, body in bodies.items():
                cases.append(await run(route, log, api, model + "-allowed", name, body))
    server.shutdown()
    lines = [json.dumps(c, ensure_ascii=False) for c in cases]
    for part in range(len(EFFORT_INFOS) + 1):
        done = subprocess.run([sys.executable, "-I", __file__, str(part)], check=True, stdout=subprocess.PIPE, text=True)
        lines += done.stdout.splitlines()
    sys.stdout.write("[\n" + ",\n".join(lines) + "\n]\n")


async def efforts(part):
    """The Messages API's efforts, a line for each case: with the plain models, or one of EFFORT_INFOS. Each in its own
    process, as a deployment's model_info stays in the cost map for the later deployments of its model."""
    server = ThreadingHTTPServer(("127.0.0.1", 0), Provider)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    log = Log()
    litellm.callbacks = [log]
    ds = effort_deployments(f"http://127.0.0.1:{server.server_port}")
    ds = ds[: len(EFFORT_MODELS)] if part == 0 else [ds[len(EFFORT_MODELS) + part - 1]]
    route = Router(ds, num_retries=0)
    for d in ds:
        for name, body in EFFORT_BODIES.items():
            for drop in ({}, {"drop_params": True}):
                case = await run(route, log, "messages", d["model_name"], f"{name}{'-dropped' * bool(drop)}", {**body, **drop})
                print(json.dumps(case, ensure_ascii=False))
    server.shutdown()


asyncio.run(efforts(int(sys.argv[1])) if len(sys.argv) > 1 else main())
