"""Prints the golden cases of chat_params_test.go: what LiteLLM sends a provider, and logs as model_parameters, for a
call with allowed_openai_params, and for one to a deployment that declares the reasoning efforts it takes (model_info's
reasoning_effort_levels). Each case is a real Router call against a local server standing in for the provider.

  LITELLM_LOCAL_MODEL_COST_MAP=True python -I chat_params.py > ../chat_params.json

in the image pkg/domain/cost/testdata/gen/litellm.env pins.
"""

import asyncio
import json
import logging
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import litellm
from litellm import Router
from litellm.integrations.custom_logger import CustomLogger

litellm.suppress_debug_info = True
logging.disable(logging.CRITICAL)

ANSWERS = {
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
    "responses": (["gpt", "gpt-o3", "gpt-5", "azure", "azure-o3", "azure-5"], {
        "temperature": 0.3, "top_p": 0.4, "context_management": [{"type": "compaction"}], "unknown": 1, "stop": ["x"], "max_tool_calls": 3,
        "truncation": "auto", "include": ["reasoning.encrypted_content"], "background": False, "prompt_cache_key": "k", "store": True,
        "reasoning": {"effort": "low"}, "text": {"verbosity": "low"}, "service_tier": "flex", "stream_options": {"include_obfuscation": False},
        "n": 2, "thinking": enabled(1024), "prompt_cache_retention": "24h", "seed": 3, "max_tokens": 5, "logprobs": True, "top_logprobs": 2,
        "user": "u", "safety_identifier": "s", "verbosity": "low", "client_metadata": {"a": "b"}, "prompt": {"id": "p"},
    }),
    "messages": (["gpt", "gpt-o3", "gpt-5", "azure", "azure-o3", "azure-5"], {
        "temperature": 0.3, "top_p": 0.4, "unknown": 1, "service_tier": "flex", "stream_options": {"a": 1}, "max_tokens": 100, "top_k": 5,
    }),
}
EFFORTS = ["none", "medium", "max", "default", "bogus"]
LEVELS = {
    "chat": (["gpt", "azure"], {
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
            "name": "a", "schema": {"type": "object", "properties": {"a": {"type": "string"}}}}}},
    }),
    "responses": (["gpt-5", "azure-5"], {
        **{e: {"reasoning": {"effort": e}} for e in EFFORTS},
        "summary": {"reasoning": {"effort": "medium", "summary": "auto"}},
        "thinking": {"thinking": enabled(3000)},
    }),
    "messages": (["azure", "azure-5"], {
        "thinking": {"thinking": enabled(3000), "max_tokens": 9999},
        "thinking-off": {"thinking": {"type": "disabled"}},
        "adaptive": {"thinking": {"type": "adaptive"}},
        "output": {"output_config": {"effort": "medium"}},
        "output-thinking": {"output_config": {"effort": "medium"}, "thinking": enabled(3000), "max_tokens": 9999},
    }),
}


def deployments(url):
    azure = {"api_base": url, "api_key": "k", "api_version": "2025-04-01-preview"}
    openai = {"api_base": url + "/v1", "api_key": "k"}
    models = {
        "gpt": {"model": "openai/gpt-4o", **openai},
        "gpt-o3": {"model": "openai/o3-mini", **openai},
        "gpt-5": {"model": "openai/gpt-5.1", **openai},
        "azure": {"model": "azure/gpt-4o", **azure},
        "azure-o3": {"model": "azure/o3", **azure},
        "azure-5": {"model": "azure/gpt-5.1", **azure},
    }
    out = [{"model_name": name, "litellm_params": params} for name, params in models.items()]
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
    route = Router(deployments(f"http://127.0.0.1:{server.server_port}"), num_retries=0)
    cases = []
    for api, (models, fields) in ALLOWED.items():
        for model in models:
            for field, value in fields.items():
                for drop in ({}, {"drop_params": True}):
                    body = {field: value, "allowed_openai_params": [field], **drop}
                    cases.append(await run(route, log, api, model, f"allowed/{field}{'-dropped' * bool(drop)}", body))
    for api, (models, bodies) in LEVELS.items():
        for model in models:
            for name, body in bodies.items():
                for drop in ({}, {"drop_params": True}):
                    cases.append(await run(route, log, api, model + "-levels", f"{name}{'-dropped' * bool(drop)}", {**body, **drop}))
    server.shutdown()
    sys.stdout.write("[\n" + ",\n".join(json.dumps(c, ensure_ascii=False) for c in cases) + "\n]\n")


asyncio.run(main())
