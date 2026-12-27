"""Prints the golden cases of translated_log_test.go: what LiteLLM logs (messages and model_parameters of
StandardLoggingPayload, and of a refused call what it names) of the calls it translates into another API than
the client's. Each case is a real
Router call against a local server standing in for the provider.

  LITELLM_LOCAL_MODEL_COST_MAP=True python -I translated_log.py > ../translated_log.json

with the LiteLLM pkg/domain/cost/testdata/gen/litellm.env pins.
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
logging.disable(logging.WARNING)

ANTHROPIC = {
    "id": "msg_1", "type": "message", "role": "assistant", "model": "claude-x", "content": [{"type": "text", "text": "hi"}],
    "stop_reason": "end_turn", "usage": {"input_tokens": 3, "output_tokens": 2},
}
CHAT = {
    "id": "c1", "object": "chat.completion", "created": 1, "model": "gpt-4o",
    "choices": [{"index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": "hi"}}],
    "usage": {"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
}
RESPONSES = {
    "id": "resp_1", "object": "response", "created_at": 1, "status": "completed", "model": "gpt-x",
    "output": [{"type": "message", "id": "m", "status": "completed", "role": "assistant",
                "content": [{"type": "output_text", "text": "hi", "annotations": []}]}],
    "usage": {"input_tokens": 3, "output_tokens": 2, "total_tokens": 5},
}
CONVERSE = {
    "output": {"message": {"role": "assistant", "content": [{"text": "hi"}]}}, "stopReason": "end_turn",
    "usage": {"inputTokens": 3, "outputTokens": 2, "totalTokens": 5}, "metrics": {"latencyMs": 1},
}


def chunk(delta, finish=None):
    choice = {"index": 0, "delta": delta, "finish_reason": finish}
    return {"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "gpt-4o", "choices": [choice]}


STREAMS = {
    "chat": [chunk({"role": "assistant", "content": "hi"}), chunk({}, "stop")],
    "responses": [
        {"type": "response.created", "response": {**RESPONSES, "status": "in_progress", "output": []}},
        {"type": "response.completed", "response": RESPONSES},
    ],
    "anthropic": [
        {"type": "message_start", "message": {**ANTHROPIC, "content": []}},
        {"type": "content_block_start", "index": 0, "content_block": {"type": "text", "text": ""}},
        {"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": "hi"}},
        {"type": "content_block_stop", "index": 0},
        {"type": "message_delta", "delta": {"stop_reason": "end_turn"}, "usage": {"output_tokens": 2}},
        {"type": "message_stop"},
    ],
}


class Provider(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["content-length"])))
        status, content_type = 200, "application/json"
        if "please fail" in json.dumps(body):
            status, out = 400, {"error": {"type": "invalid_request_error", "message": "bad"}}
        elif "/converse" in self.path:
            out = CONVERSE
        else:
            api = "chat" if "chat/completions" in self.path else "responses" if "responses" in self.path else "anthropic"
            out = {"chat": CHAT, "responses": RESPONSES, "anthropic": ANTHROPIC}[api]
            if body.get("stream"):
                content_type = "text/event-stream"
                out = "".join(
                    (f"event: {e['type']}\n" if "type" in e else "") + f"data: {json.dumps(e)}\n\n" for e in STREAMS[api]
                )
        data = (out if isinstance(out, str) else json.dumps(out)).encode()
        self.send_response(status)
        self.send_header("content-type", content_type)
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


CITY = {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]}
ANSWER = {"type": "object", "properties": {"a": {"type": "string"}}, "required": ["a"], "additionalProperties": False}
FUNCTION = {"type": "function", "name": "get_weather", "description": "d", "parameters": CITY}
TOOL = {"name": "get_weather", "description": "d", "input_schema": CITY}
SENSITIVE = {"type": "object", "properties": {"api_key": {"type": "string"}, "city": {"type": "string"}, "token": {"type": "string"}}}
IMAGE = "iVBORw0KGgo="
MCP = {"type": "mcp", "server_label": "m", "server_url": "https://mcp.example/sse"}
RESPONSES_MODELS = ["claude", "claude-bedrock", "nova"]
MESSAGES_MODELS = ["gpt", "gpt-reasoning", "azure", "azure-responses", "nova"]

# the requests of each API, by name; each goes to every deployment of the other API's
RESPONSES_CASES = {
    "plain": {"input": "hi", "max_output_tokens": 64, "instructions": "be brief", "temperature": 0.2},
    "tools": {"input": "hi", "tools": [FUNCTION], "tool_choice": "required", "parallel_tool_calls": False},
    "tool-kinds": {
        "input": "hi",
        "tools": [{**FUNCTION, "strict": True}, {"type": "custom", "name": "cc", "description": "d"}],
        "tool_choice": {"type": "function", "name": "get_weather"},
    },
    "web-search": {"input": "hi", "tools": [{"type": "web_search_preview"}]},
    "untranslatable": {"input": "hi", "max_tool_calls": 3, "drop_params": True},
    "history": {
        "input": [
            {"role": "system", "content": "sys"},
            {"role": "user", "content": [{"type": "input_text", "text": "w?"}, {"type": "input_image", "image_url": f"data:image/png;base64,{IMAGE}"}]},
            {"type": "function_call", "call_id": "c1", "name": "get_weather", "arguments": '{"city":"T"}'},
            {"type": "function_call_output", "call_id": "c1", "output": "sunny"},
            {"role": "user", "content": "ok"},
        ],
        "tools": [FUNCTION],
    },
    "reasoning": {"input": "hi", "reasoning": {"effort": "low"}, "max_output_tokens": 4096},
    "reasoning-dropped": {"input": "hi", "reasoning": {"effort": "low", "summary": "auto"}, "max_output_tokens": 4096, "drop_params": True},
    "schema": {"input": "hi", "text": {"format": {"type": "json_schema", "name": "x", "schema": ANSWER, "strict": True}}},
    "sensitive": {
        "input": "hi", "text": {"format": {"type": "json_schema", "name": "x", "schema": SENSITIVE}},
        "tools": [{**FUNCTION, "parameters": SENSITIVE}],
    },
    "json-object": {"input": "json", "text": {"format": {"type": "json_object"}}},
    "verbosity": {"input": "hi", "text": {"verbosity": "low"}, "drop_params": True},
    "chat-fields": {
        "input": "hi", "stop": ["x"], "max_tokens": 100, "n": 1, "seed": 3, "logit_bias": {"1": 2}, "max_completion_tokens": 9,
        "extra_body": {"foo": 1}, "frequency_penalty": 0.1, "logprobs": True, "drop_params": True,
    },
    "responses-fields": {
        "input": "hi", "metadata": {"user_id": "u1"}, "user": "me", "service_tier": "auto", "store": False, "top_p": 0.5,
        "truncation": "auto", "include": ["reasoning.encrypted_content"], "prompt_cache_key": "k", "safety_identifier": "s",
        "background": False,
    },
    "responses-fields-dropped": {
        "input": "hi", "metadata": {"user_id": "u1"}, "user": "me", "service_tier": "auto", "store": False, "top_p": 0.5,
        "truncation": "auto", "include": ["reasoning.encrypted_content"], "prompt_cache_key": "k", "safety_identifier": "s",
        "background": False, "drop_params": True,
    },
    "metadata": {"input": "hi", "metadata": {"user_id": "u1"}, "user": "me", "top_p": 0.5},
    "own-fields": {"input": "hi", "top_k": 3, "unknown_field": 1, "speed": "fast", "top_logprobs": 3, "drop_params": True},
    "extra-body-guarded": {"input": "hi", "extra_body": {"model": "m2", "system": "s", "top_k": 3}},
    "extra-body-max-tokens": {"input": "hi", "max_output_tokens": 10, "extra_body": {"max_tokens": 11}},
    "extra-body-no-object": {"input": "hi", "extra_body": "x"},
    "system": {"input": "hi", "system": "s"},
    "nulls": {"input": "hi", "temperature": None, "tools": None, "text": None, "reasoning": None, "top_k": None},
    "stream": {"input": "hi", "max_output_tokens": 64, "stream": True},
    "stream-options": {"input": "hi", "stream": True, "stream_options": {"include_obfuscation": False}},
    "no-stream": {"input": "hi", "stream": False},
    "failed": {"input": "please fail", "max_output_tokens": 64},
    # refused: by the conversion into a chat call, by its parameters, then by the provider's transformation
    "allowed-callers": {"input": "hi", "tools": [{**FUNCTION, "allowed_callers": "x"}], "prompt_cache_key": "k"},
    "defer-loading": {"input": "hi", "tools": [{"type": "custom", "name": "c", "defer_loading": "x"}]},
    "tool-names": {"input": "hi", "tools": [{**FUNCTION, "name": "n__f"}, {"type": "namespace", "name": "n", "description": "d", "tools": [{**FUNCTION, "name": "f"}]}]},
    "role-type": {"input": [{"role": 1, "content": "hi"}]},
    "hosted-choice": {"input": "hi", "tools": [FUNCTION], "tool_choice": {"type": "web_search"}, "prompt_cache_key": "k", "drop_params": True},
    "mcp": {"input": "hi", "tools": [MCP]},
    "mcp-unsupported": {"input": "hi", "tools": [MCP], "prompt_cache_key": "k"},
    "mcp-choice": {"input": "hi", "tools": [MCP], "tool_choice": {"type": "mcp", "server_label": "m"}},
    "mcp-dropped": {"input": "hi", "tools": [MCP, FUNCTION], "tool_choice": {"type": "mcp", "server_label": "m"}, "drop_params": True},
    "mcp-dropped-alone": {"input": "hi", "tools": [MCP], "tool_choice": "required", "parallel_tool_calls": False, "drop_params": True},
    "mcp-choice-kept": {"input": "hi", "tools": [MCP], "tool_choice": {"type": "mcp", "server_label": "x"}, "drop_params": True},
    "effort": {"input": "hi", "reasoning": {"effort": "bogus"}},
    "file": {"input": [{"role": "user", "content": [{"type": "input_file"}]}]},
    "image": {"input": [{"role": "user", "content": [{"type": "input_image", "image_url": "data:image/png,xx"}]}]},
    "no-messages": {"input": []},
    "empty-input": {"input": ""},
    "strict-type": {"input": "hi", "tools": [{**FUNCTION, "strict": "x"}]},
}
# the cases meteor-llm sends another request for than LiteLLM, so that their logs differ as well
UNTRANSLATED = {
    ("claude-bedrock", "web-search"),  # LiteLLM leaves the tool out where the model has no web search
    ("claude-bedrock", "untranslatable"), ("nova", "untranslatable"),  # drop_params drops them
    ("claude", "mcp"), ("claude", "mcp-dropped"), ("claude", "mcp-dropped-alone"),  # becomes Anthropic's mcp_servers
    # LiteLLM's Converse transformation names its provider bedrock_converse in these errors
    ("claude-bedrock", "role-type"), ("nova", "role-type"), ("claude-bedrock", "effort"),
    ("claude-bedrock", "no-messages"), ("nova", "no-messages"),
    ("azure-responses", "unsupported"),  # LiteLLM converts it into a chat request first, and checks that
    ("gpt", "stop"),  # goes to Chat Completions
    ("gpt-reasoning", "effort"), ("azure-responses", "effort"),  # is left out without thinking
    # LiteLLM reaches azure/responses/... through a chat call: its tools are not strict but null, and what
    # Azure's Chat Completions API takes is what is left of the other fields
    ("azure-responses", "stop"), ("azure-responses", "tools"), ("azure-responses", "tool-choice"), ("azure-responses", "history"),
    ("azure-responses", "own-fields"), ("azure-responses", "context-management"),
}
HI = [{"role": "user", "content": "hi"}]
MESSAGES_CASES = {
    "plain": {"system": "be brief", "temperature": 0.2},
    "system-blocks": {"system": [{"type": "text", "text": "be brief", "cache_control": {"type": "ephemeral"}}], "top_p": 0.5},
    "stop": {"stop_sequences": ["x"]},
    "tools": {"tools": [TOOL], "tool_choice": {"type": "any"}},
    "tool-choice": {"tools": [TOOL], "tool_choice": {"type": "tool", "name": "get_weather", "disable_parallel_tool_use": True}},
    "history": {
        "tools": [TOOL],
        "messages": [
            {"role": "user", "content": [{"type": "text", "text": "w?"}, {"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": IMAGE}}]},
            {"role": "assistant", "content": [{"type": "text", "text": "let me"}, {"type": "tool_use", "id": "t1", "name": "get_weather", "input": {"city": "T"}}]},
            {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "t1", "content": "sunny"}, {"type": "text", "text": "ok"}]},
        ],
    },
    "thinking": {"thinking": {"type": "enabled", "budget_tokens": 1024}, "max_tokens": 4096},
    "thinking-dropped": {"thinking": {"type": "enabled", "budget_tokens": 1024}, "max_tokens": 4096, "drop_params": True},
    "adaptive": {"thinking": {"type": "adaptive"}, "output_config": {"effort": "high"}, "drop_params": True},
    "effort": {"output_config": {"effort": "low"}, "drop_params": True},
    "metadata": {"metadata": {"user_id": "u1"}},
    "session": {"metadata": {"user_id": '{"device_id":"d","session_id":"s-1"}'}},
    "own-fields": {"top_k": 3, "service_tier": "auto", "unknown_field": 1, "inference_geo": "us", "drop_params": True},
    "format": {"output_config": {"format": {"type": "json_schema", "schema": ANSWER}}},
    "sensitive": {"output_config": {"format": {"type": "json_schema", "schema": {**SENSITIVE, "additionalProperties": False}}}},
    "context-management": {"context_management": {"edits": [{"type": "compact_20260112"}]}, "drop_params": True},
    "low-max-tokens": {"max_tokens": 5},
    "nulls": {"temperature": None, "tools": None, "thinking": None, "top_k": None},
    "stream": {"stream": True, "system": "s"},
    "no-stream": {"stream": False},
    "failed": {"messages": [{"role": "user", "content": "please fail"}], "system": "s"},
    "text-type": {"messages": [{"role": "user", "content": [{"type": "text", "text": 1}]}]},
    "unsupported": {"tools": [{**TOOL, "eager_input_streaming": "x"}]},
}


def router(url, log):
    litellm.callbacks = [log]
    bedrock = {
        "aws_access_key_id": "a", "aws_secret_access_key": "s", "aws_region_name": "us-east-1", "aws_bedrock_runtime_endpoint": url,
    }
    azure = {"api_base": url, "api_key": "k", "api_version": "2025-04-01-preview"}
    models = {
        "claude": {"model": "anthropic/claude-sonnet-4-5-20250929", "api_base": url, "api_key": "k"},
        "claude-bedrock": {"model": "bedrock/us.anthropic.claude-sonnet-4-5-20250929-v1:0", **bedrock},
        "nova": {"model": "bedrock/amazon.nova-lite-v1:0", **bedrock},
        "gpt": {"model": "openai/gpt-upstream", "api_base": url + "/v1", "api_key": "k"},
        "gpt-reasoning": {"model": "openai/gpt-5.1", "api_base": url + "/v1", "api_key": "k"},
        "azure": {"model": "azure/gpt-4o", **azure},
        "azure-responses": {"model": "azure/responses/gpt-4o", **azure},
    }
    return Router([{"model_name": name, "litellm_params": params} for name, params in models.items()], num_retries=0)


async def run(route, log, api, model, name, body):
    log.payloads.clear()
    error = None
    try:
        call = route.aresponses if api == "responses" else route.aanthropic_messages
        out = await call(model=model, **json.loads(json.dumps(body)))
        if body.get("stream"):
            async for _ in out:
                pass
    except Exception as e:
        error = e
    for _ in range(100):
        if log.payloads:
            break
        await asyncio.sleep(0.05)
    payload = log.payloads[0]
    refused = None
    if error is not None:
        info = payload["error_information"]
        refused = {
            "error_class": info["error_class"], "llm_provider": info["llm_provider"],
            "custom_llm_provider": payload["custom_llm_provider"], "api_base": bool(payload["api_base"]),
        }
    return {
        "api": api, "model": model, "name": name, "request": body, "error": refused,
        "messages": payload["messages"], "model_parameters": payload["model_parameters"],
    }


async def main():
    server = ThreadingHTTPServer(("127.0.0.1", 0), Provider)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    log = Log()
    route = router(f"http://127.0.0.1:{server.server_port}", log)
    cases = []
    for name, body in RESPONSES_CASES.items():
        for model in RESPONSES_MODELS:
            if model != "claude" and body.get("stream") or (model, name) in UNTRANSLATED:
                continue  # a Bedrock stream is binary, which this provider does not speak
            cases.append(await run(route, log, "responses", model, name, body))
    for name, body in MESSAGES_CASES.items():
        for model in MESSAGES_MODELS:
            if model == "nova" and body.get("stream") or (model, name) in UNTRANSLATED:
                continue
            cases.append(await run(route, log, "messages", model, name, {"max_tokens": 64, "messages": HI, **body}))
    server.shutdown()
    sys.stdout.write("[\n" + ",\n".join(json.dumps(c, ensure_ascii=False) for c in cases) + "\n]\n")


asyncio.run(main())
