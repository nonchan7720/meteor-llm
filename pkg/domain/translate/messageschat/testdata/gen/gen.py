"""Writes the golden cases of package messageschat from LiteLLM's own code.

Run it in LiteLLM's pinned image (v1.113.0), offline, from the repository root:

    docker run --rm --network none --user 0:0 -e PYTHONDONTWRITEBYTECODE=1 -e LITELLM_LOCAL_MODEL_COST_MAP=True \
        -v "$PWD/pkg/domain/translate/messageschat/testdata:/gen" --entrypoint python \
        ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
        /gen/gen/gen.py /gen

Every case goes through litellm.anthropic.messages.acreate, the call the proxy's /v1/messages route makes for a
Bedrock deployment, then for an Azure deployment (azure_*.json), (with the router's model_info), with litellm.acompletion replaced by a stub: a request case
records the keyword arguments LiteLLM passes to acompletion, a response case answers with a ModelResponse and
records the Messages response, and a stream case answers with the chunks (as ModelResponseStream objects) and
records the server-sent events. The proxy's restamping of the model (the client's model on the response and on
message_start) is applied as the proxy applies it, and so is its mapping of an exception to the HTTP error
(ProxyBaseLLMRequestProcessing.handle_llm_api_exception): the status and the client message.
"""

import asyncio
import copy
import json
import os
import sys

import litellm
from litellm._logging import redact_internal_details_from_client_message
from litellm.proxy.common_request_processing import _has_attribute_error_in_chain, strip_bug_report_notice
from litellm.types.utils import ModelResponse, ModelResponseStream

from cases import REQUEST_CASES, RESPONSE_CASES, STREAM_CASES

OUT = sys.argv[1] if len(sys.argv) > 1 else "."

NOVA = "bedrock/amazon.nova-pro-v1:0"
AZURE_MODELS = ("azure/gpt-4.1", "azure/gpt-5-mini")
MODEL_INFO = {"id": "deployment-1", "db_model": False}
# Keyword arguments LiteLLM's own plumbing adds to the acompletion call; none of them comes from the request body.
INTERNAL_KWARGS = {
    "model",
    "messages",
    "stream",
    "custom_llm_provider",
    "litellm_call_id",
    "litellm_logging_obj",
    "cache",
    "model_info",
    "api_key",
    "api_base",
    "client",
}


class _Captured(Exception):
    pass


_captured = {}
_answer = {}


async def _fake_acompletion(**kwargs):
    _captured.clear()
    _captured.update(kwargs)
    if "chat" in _answer:
        return ModelResponse(**copy.deepcopy(_answer["chat"]))
    if "chunks" in _answer:
        chunks = [ModelResponseStream(**copy.deepcopy(c)) for c in _answer["chunks"]]

        async def gen():
            for c in chunks:
                yield c

        return gen()
    raise _Captured()


litellm.acompletion = _fake_acompletion


def _plain(value):
    return json.loads(json.dumps(value, default=lambda o: o.model_dump() if hasattr(o, "model_dump") else str(o)))


def _error(e):
    # handle_llm_api_exception, for an exception that is neither a ProxyException nor an HTTP error.
    error_msg = f"{e}"
    if _has_attribute_error_in_chain(e):
        return {"class": type(e).__name__, "status": 400, "detail": f"Invalid request format: {error_msg}"}
    code = getattr(e, "status_code", None)
    if not (isinstance(code, int) and 400 <= code <= 599):
        code = 500
    message = getattr(e, "message", error_msg)
    if not isinstance(message, str):
        message = error_msg
    return {"class": type(e).__name__, "status": code, "detail": redact_internal_details_from_client_message(strip_bug_report_notice(message))}


async def _call(model, body):
    kwargs = {k: v for k, v in copy.deepcopy(body).items() if k != "model"}
    return await litellm.anthropic.messages.acreate(model=model, model_info=dict(MODEL_INFO), **kwargs)


async def messages_request_case(case):
    model = case.get("model", NOVA)
    _answer.clear()
    try:
        await _call(model, case["body"])
    except _Captured:
        params = {k: v for k, v in _captured.items() if k not in INTERNAL_KWARGS}
        return {"messages": _plain(_captured["messages"]), "params": _plain(params), "model": _captured["model"]}
    except Exception as e:  # LiteLLM's rejection
        return {"error": _error(e)}
    raise AssertionError("acompletion was not called")


def _restamped_chat(chat):
    # The chunk the Go side receives is the chunk LiteLLM's ModelResponse holds, as dumped.
    return ModelResponse(**copy.deepcopy(chat)).model_dump(exclude_none=True)


async def messages_response_case(case):
    model = case.get("model", NOVA)
    chat = _restamped_chat(case["chat"])
    _answer.clear()
    _answer["chat"] = chat
    try:
        result = await _call(model, case["body"])
    except Exception as e:  # LiteLLM's rejection
        return chat, {"error": _error(e)}
    out = _plain(result)
    out["model"] = case["body"]["model"]  # _override_openai_response_model
    return chat, out


def _frames(raw):
    events = []
    for frame in raw.decode().split("\n\n"):
        if not frame:
            continue
        lines = frame.split("\n")
        assert lines[0].startswith("event: ") and lines[1].startswith("data: "), frame
        events.append({"event": lines[0][len("event: ") :], "data": json.loads(lines[1][len("data: ") :])})
    return events


async def messages_stream_case(case):
    model = case.get("model", NOVA)
    chunks = [ModelResponseStream(**copy.deepcopy(c)).model_dump(exclude_none=True) for c in case["chunks"]]
    _answer.clear()
    _answer["chunks"] = chunks
    body = dict(case["body"], stream=True)
    stream = await _call(model, body)
    raw = b""
    async for b in stream:
        raw += b
    events = _frames(raw)
    for event in events:  # AnthropicStreamModelRestamper
        data = event["data"]
        if data.get("type") == "message_start" and isinstance(data.get("message"), dict):
            data["message"]["model"] = case["body"]["model"]
    return chunks, events


async def main():
    requests = []
    for case in REQUEST_CASES:
        want = await messages_request_case(case)
        requests.append({"name": case["name"], "model": case.get("model", NOVA), "body": case["body"], "want": want})
    responses = []
    for case in RESPONSE_CASES:
        chat, want = await messages_response_case(case)
        responses.append(
            {"name": case["name"], "model": case.get("model", NOVA), "body": case["body"], "chat": chat, "want": want}
        )
    streams = []
    for case in STREAM_CASES:
        chunks, want = await messages_stream_case(case)
        streams.append(
            {"name": case["name"], "model": case.get("model", NOVA), "body": case["body"], "chunks": chunks, "want": want}
        )
    # The same cases on Azure deployments, which LiteLLM also reaches through Chat Completions: a model of the
    # GPT-4 family and one of the GPT-5 (reasoning) family.
    azure_requests, azure_responses, azure_streams = [], [], []
    for model in AZURE_MODELS:
        for case in REQUEST_CASES:
            case = dict(case, model=model)
            want = await messages_request_case(case)
            azure_requests.append({"name": case["name"], "model": model, "body": case["body"], "want": want})
        for case in RESPONSE_CASES:
            case = dict(case, model=model)
            chat, want = await messages_response_case(case)
            azure_responses.append({"name": case["name"], "model": model, "body": case["body"], "chat": chat, "want": want})
        for case in STREAM_CASES:
            case = dict(case, model=model)
            chunks, want = await messages_stream_case(case)
            azure_streams.append({"name": case["name"], "model": model, "body": case["body"], "chunks": chunks, "want": want})
    for name, cases in (
        ("requests", requests),
        ("responses", responses),
        ("streams", streams),
        ("azure_requests", azure_requests),
        ("azure_responses", azure_responses),
        ("azure_streams", azure_streams),
    ):
        with open(os.path.join(OUT, name + ".json"), "w") as f:
            json.dump(cases, f, indent=1, ensure_ascii=False)
            f.write("\n")
    print(f"{len(requests)} request, {len(responses)} response and {len(streams)} stream cases", file=sys.stderr)


asyncio.run(main())
