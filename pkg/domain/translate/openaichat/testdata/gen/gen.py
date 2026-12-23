"""Writes the golden cases of package openaichat from LiteLLM's own code.

Run it in LiteLLM's pinned image (v1.113.0), offline, from the repository root:

    docker run --rm --network none --user "$(id -u):$(id -g)" -e PYTHONDONTWRITEBYTECODE=1 \
        -e LITELLM_LOCAL_MODEL_COST_MAP=True -e LITELLM_LOG=ERROR \
        -v "$PWD/pkg/domain/translate/openaichat:/pkg" --entrypoint python \
        ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
        /pkg/testdata/gen/gen.py /pkg && gofmt -w pkg/domain/translate/openaichat/capabilities_gen.go

It writes /pkg/capabilities_gen.go and /pkg/testdata/supported.json (capabilities.py), and the golden cases
/pkg/testdata/{requests,responses,errors,streams}.json.

Every case is a real litellm.acompletion call on an OpenAI model (model "openai/<model>"), sent to a recording server
on localhost in place of OpenAI. The call's api_base is api.openai.com's (the host is resolved to the recorder), so
LiteLLM applies what it applies to OpenAI's own endpoint and not to an OpenAI-compatible one. A request case records
what LiteLLM sends (the path and the JSON body) or the error it refuses the call with, a response case answers with
an OpenAI Chat Completions body and records the ModelResponse LiteLLM makes of it (dumped without its null fields), an
error case answers with an OpenAI error and records the exception LiteLLM raises, and a stream case answers with
OpenAI's server-sent events and records the chunks LiteLLM's stream wrapper yields.
"""

import asyncio
import copy
import json
import os
import socket
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import litellm

import capabilities
from cases import ERROR_CASES, PARAM_CASES, RESPONSE_CASES, STREAM_CASES

PKG = sys.argv[1] if len(sys.argv) > 1 else "/pkg"
OUT = os.path.join(PKG, "testdata")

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
        _requests.append({"path": self.path, "body": json.loads(raw) if raw else None})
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

# OpenAI's own host, resolved to the recorder: LiteLLM tells api.openai.com from an OpenAI-compatible endpoint by the
# api_base's host name.
_getaddrinfo = socket.getaddrinfo


def _resolve(host, *args, **kwargs):
    return _getaddrinfo("127.0.0.1" if host == "api.openai.com" else host, *args, **kwargs)


socket.getaddrinfo = _resolve
BASE = f"http://api.openai.com:{_server.server_address[1]}/v1"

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
        model="openai/" + case["model"],
        messages=copy.deepcopy(case["messages"]),
        api_base=BASE,
        api_key="sk-openai",
        max_retries=0,
    )
    if case.get("base_model") is not None:
        kwargs["base_model"] = case["base_model"]
    if case.get("drop_params"):
        kwargs["drop_params"] = True
    if case.get("model_info") is not None:
        kwargs["model_info"] = copy.deepcopy(case["model_info"])
    return kwargs


def _recorded(request):
    out = {"body": request["body"]}
    if request["path"] != "/v1/chat/completions":
        # LiteLLM bridged the call to another API (the Responses API)
        out["path"] = request["path"]
    return out


async def request_case(case):
    stream = case.get("stream", False)
    _requests.clear()
    if stream:
        _set_reply(200, "text/event-stream", _sse([dict(TEXT_REPLY, object="chat.completion.chunk",
                                                        choices=[{"index": 0, "delta": {"content": "hi"}, "finish_reason": "stop"}])]))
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
    except Exception as e:  # LiteLLM's refusal, or a bridged call failing on the recorder's reply
        if not _requests:
            return {"error": _error(e)}
    assert len(_requests) == 1, _requests
    return _recorded(_requests[0])


async def response_case(case):
    _requests.clear()
    status = case.get("status", 200)
    body = case["raw"].encode() if "raw" in case else json.dumps(case["reply"]).encode()
    _set_reply(status, "application/json" if "raw" not in case else "text/plain", body)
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


async def main():
    capabilities.write(PKG)
    requests = []
    for case in PARAM_CASES + [dict(name="stream", model="gpt-4.1", messages=[{"role": "user", "content": "hi"}],
                                    params={"stream_options": {"include_usage": True}}, stream=True)]:
        want = await request_case(case)
        requests.append(dict(case, want=want))
    responses = []
    for case in RESPONSE_CASES:
        want = await response_case(case)
        responses.append(dict(case, want=_plain(want)))
    errors = []
    for case in ERROR_CASES:
        want = await response_case(case)
        errors.append(dict(case, want=_plain(want)))
    streams = []
    for case in STREAM_CASES:
        want = await stream_case(case)
        streams.append(dict(case, want=_plain(want)))
    for name, cases in (("requests", requests), ("responses", responses), ("errors", errors), ("streams", streams)):
        text = json.dumps(cases, indent=1, ensure_ascii=False).replace(BASE, "{base}")
        with open(os.path.join(OUT, name + ".json"), "w") as f:
            f.write(text + "\n")
    print(
        f"{len(requests)} request, {len(responses)} response, {len(errors)} error and {len(streams)} stream cases",
        file=sys.stderr,
    )


asyncio.run(main())
