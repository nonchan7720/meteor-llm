"""Writes the golden cases of package azurechat from LiteLLM's own code.

Run it in LiteLLM's pinned image (v1.113.0), offline, from the repository root:

    docker run --rm --network none --user "$(id -u):$(id -g)" -e PYTHONDONTWRITEBYTECODE=1 \
        -e LITELLM_LOCAL_MODEL_COST_MAP=True -e LITELLM_LOG=ERROR \
        -v "$PWD/pkg/domain/translate/azurechat:/pkg" \
        -v "$PWD/pkg/domain/translate/messageschat/testdata:/msg:ro" --entrypoint python \
        ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
        /pkg/testdata/gen/gen.py /pkg /msg/azure_requests.json && gofmt -w pkg/domain/translate/azurechat/capabilities_gen.go

It writes /pkg/capabilities_gen.go and /pkg/testdata/supported.json (capabilities.py), and the golden cases
/pkg/testdata/{requests,responses,streams,messages}.json, and the tool schemas LiteLLM sanitizes (schemas.py) in
/pkg/testdata/schemas.json.

Every case is a real litellm.acompletion call on an Azure deployment (model "azure/<deployment>"), the call LiteLLM's
/v1/messages adapter makes for it, sent to a recording server on localhost in place of Azure: a request case
records what LiteLLM sends (the path with its query and the JSON body) or the error it refuses the call with, a
response case answers with an Azure Chat Completions body and records the ModelResponse LiteLLM makes of it (as the
adapter receives it, dumped), and a stream case answers with Azure's server-sent events and records the chunks
LiteLLM's stream wrapper yields. The request cases are the Chat Completions calls of the Messages request cases of
package messageschat (testdata/azure_requests.json there) and the cases below.
"""

import asyncio
import copy
import json
import os
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import litellm
from litellm._logging import redact_internal_details_from_client_message
from litellm.proxy.common_request_processing import _has_attribute_error_in_chain, strip_bug_report_notice

import capabilities
import schemas
from cases import MESSAGES_CASES as E2E_CASES
from cases import PARAM_CASES, RESPONSE_CASES, STREAM_CASES, URL_CASES

PKG = sys.argv[1] if len(sys.argv) > 1 else "/pkg"
OUT = os.path.join(PKG, "testdata")
MESSAGES_CASES = sys.argv[2] if len(sys.argv) > 2 else None

# What the recorder received and what it answers are kept apart: the answer is only ever set by this
# script, never from a received request.
_requests = []
_reply = {"status": 200, "content_type": "application/json", "body": b"{}"}


def _set_reply(status, content_type, body):
    _reply.update(status=status, content_type=content_type, body=body)


class _Recorder(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def do_POST(self):
        n = int(self.headers.get("content-length", 0))
        raw = self.rfile.read(n)
        _requests.append(
            {
                "path": self.path,
                "headers": {k.lower(): v for k, v in self.headers.items()},
                "body": json.loads(raw) if raw else None,
            }
        )
        data = _reply["body"]
        self.send_response(_reply["status"])
        self.send_header("content-type", _reply["content_type"])
        self.send_header("content-length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *args):
        pass


_server = ThreadingHTTPServer(("127.0.0.1", 0), _Recorder)
threading.Thread(target=_server.serve_forever, daemon=True).start()
BASE = f"http://127.0.0.1:{_server.server_address[1]}"

TEXT_REPLY = {
    "id": "chatcmpl-1",
    "object": "chat.completion",
    "created": 1700000000,
    "model": "gpt-4.1-2025-04-14",
    "choices": [{"index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": "hi"}}],
    "usage": {"prompt_tokens": 3, "completion_tokens": 1, "total_tokens": 4},
}


def _sse(chunks):
    return "".join(f"data: {json.dumps(c)}\n\n" for c in chunks).encode() + b"data: [DONE]\n\n"


def _plain(value):
    return json.loads(json.dumps(value, default=lambda o: o.model_dump() if hasattr(o, "model_dump") else str(o)))


def _error(e):
    return {"class": type(e).__name__, "status": getattr(e, "status_code", None), "message": str(e)}


def _kwargs(case):
    kwargs = copy.deepcopy(case.get("params", {}))
    kwargs.update(
        model="azure/" + case["deployment"],
        messages=copy.deepcopy(case["messages"]),
        api_base=case.get("api_base", BASE).replace("{base}", BASE),
        api_key="sk-azure",
        max_retries=0,
    )
    kwargs.update(case.get("auth", {}))
    if kwargs["api_key"] is None:
        del kwargs["api_key"]
    if case.get("api_version") is not None:
        kwargs["api_version"] = case["api_version"]
    if case.get("drop_params"):
        kwargs["drop_params"] = True
    if case.get("base_model"):
        kwargs["base_model"] = case["base_model"]
    if "model_info" in case:
        kwargs["model_info"] = dict(MODEL_INFO, **case["model_info"])
    return kwargs


def _recorded(request):
    headers = request["headers"]
    return {
        "path": request["path"],
        "headers": {k: headers[k] for k in ("api-key", "authorization") if k in headers},
        "body": request["body"],
    }


async def request_case(case):
    stream = "stream_options" in case.get("params", {}) or case.get("stream", False)
    _requests.clear()
    if stream:
        _set_reply(200, "text/event-stream", _sse(
                [
                    dict(
                        TEXT_REPLY,
                        object="chat.completion.chunk",
                        choices=[{"index": 0, "delta": {"content": "hi"}, "finish_reason": "stop"}],
                    )
                ]
            ))
    else:
        _set_reply(200, "application/json", json.dumps(TEXT_REPLY).encode())
    kwargs = _kwargs(case)
    if stream:
        kwargs["stream"] = True
    try:
        resp = await litellm.acompletion(**kwargs)
        if stream:
            async for _ in resp:
                pass
    except Exception as e:  # LiteLLM's refusal
        if not _requests:
            return {"error": _error(e)}
        raise
    assert len(_requests) == 1, _requests
    return _recorded(_requests[0])


async def response_case(case):
    _requests.clear()
    status = case.get("status", 200)
    _set_reply(status, "application/json", json.dumps(case["reply"]).encode())
    try:
        resp = await litellm.acompletion(**_kwargs(case))
    except Exception as e:
        return {"error": _error(e)}
    return {"response": resp.model_dump(exclude_none=True)}


async def stream_case(case):
    _requests.clear()
    _set_reply(200, "text/event-stream", _sse(case["events"]))
    kwargs = _kwargs(case)
    kwargs.update(stream=True, stream_options={"include_usage": True})
    chunks = []
    resp = await litellm.acompletion(**kwargs)
    async for c in resp:
        chunks.append(c.model_dump(exclude_none=True))
    return {"chunks": chunks}


MODEL_INFO = {"id": "deployment-1", "db_model": False}


def _proxy_error(e):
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
    return {
        "class": type(e).__name__,
        "status": code,
        "detail": redact_internal_details_from_client_message(strip_bug_report_notice(message)),
    }


def _frames(raw):
    events = []
    for frame in raw.decode().split("\n\n"):
        if not frame:
            continue
        lines = frame.split("\n")
        assert lines[0].startswith("event: ") and lines[1].startswith("data: "), frame
        events.append({"event": lines[0][len("event: ") :], "data": json.loads(lines[1][len("data: ") :])})
    return events


async def e2e_case(case):
    """A Messages request on an Azure deployment, through litellm.anthropic.messages.acreate as the proxy's /v1/messages
    route makes it: what LiteLLM sends Azure, and what the client gets (the proxy's restamping of the model applied)."""
    _requests.clear()
    body = copy.deepcopy(case["body"])
    stream = bool(body.get("stream"))
    if "events" in case:
        _set_reply(200, "text/event-stream", _sse(case["events"]))
    else:
        _set_reply(case.get("status", 200), "application/json", json.dumps(case["reply"]).encode())
    kwargs = {k: v for k, v in body.items() if k != "model"}
    kwargs.update(model="azure/" + case["deployment"], api_base=BASE, api_key="sk-azure", model_info=dict(MODEL_INFO))
    kwargs.update(case.get("auth", {}))
    if kwargs["api_key"] is None:
        del kwargs["api_key"]
    if case.get("api_version") is not None:
        kwargs["api_version"] = case["api_version"]
    want = {}
    try:
        result = await litellm.anthropic.messages.acreate(**kwargs)
        if stream:
            raw = b""
            async for b in result:
                raw += b
            events = _frames(raw)
            for event in events:  # AnthropicStreamModelRestamper
                data = event["data"]
                if data.get("type") == "message_start" and isinstance(data.get("message"), dict):
                    data["message"]["model"] = body["model"]
            want["events"] = events
        else:
            out = _plain(result)
            out["model"] = body["model"]  # _override_openai_response_model
            want["response"] = out
    except Exception as e:
        want["error"] = _proxy_error(e)
    if _requests:
        want["upstream"] = _recorded(_requests[0])
    return want


def _messages_cases():
    if MESSAGES_CASES is None:
        return []
    with open(MESSAGES_CASES) as f:
        cases = json.load(f)
    out = []
    for c in cases:
        want = c["want"]
        if "messages" not in want:
            continue
        out.append(
            {
                "name": "messages/" + c["name"],
                "deployment": want["model"].removeprefix("azure/"),
                "messages": want["messages"],
                "params": want["params"],
            }
        )
    return out


async def main():
    capabilities.write(PKG)
    requests = []
    for case in _messages_cases() + PARAM_CASES + URL_CASES:
        want = await request_case(case)
        requests.append(dict(case, want=want))
    responses = []
    for case in RESPONSE_CASES:
        want = await response_case(case)
        responses.append(dict(case, want=_plain(want)))
    streams = []
    for case in STREAM_CASES:
        want = await stream_case(case)
        streams.append(dict(case, want=_plain(want)))
    e2e = []
    for case in E2E_CASES:
        want = await e2e_case(case)
        e2e.append(dict(case, want=_plain(want)))
    for name, cases in (("requests", requests), ("responses", responses), ("streams", streams), ("messages", e2e),
                        ("schemas", schemas.cases())):
        text = json.dumps(cases, indent=1, ensure_ascii=False).replace(BASE, "{base}")
        with open(os.path.join(OUT, name + ".json"), "w") as f:
            f.write(text + "\n")
    print(
        f"{len(requests)} request, {len(responses)} response, {len(streams)} stream and {len(e2e)} messages cases",
        file=sys.stderr,
    )


asyncio.run(main())
