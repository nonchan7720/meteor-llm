"""Writes the golden cases of package cachereplay from LiteLLM's own proxy.

Run it in LiteLLM's pinned image (v1.113.0), offline, from the repository root:

    docker run --rm --network none --user "$(id -u):$(id -g)" -e PYTHONDONTWRITEBYTECODE=1 \
        -e LITELLM_LOCAL_MODEL_COST_MAP=True -e LITELLM_LOG=ERROR \
        -e LITELLM_DANGEROUSLY_PERMIT_WEAK_OR_UNSET_MASTER_KEY=true \
        -v "$PWD/pkg/domain/cachereplay:/pkg" --entrypoint python \
        ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
        /pkg/testdata/gen/gen.py /pkg

It writes /pkg/testdata/{chat,responses,messages}.json.

The script runs LiteLLM's proxy app in this process (the FastAPI app of litellm.proxy.proxy_server, through
starlette's TestClient), with the in-memory response cache on (litellm_settings.cache) and its deployments sent to a
fake provider on localhost. Each case calls the proxy twice with the same stream=true request: the first call misses
the cache, streams what the fake provider sends and stores what LiteLLM makes of it; the second call hits the cache
and replays the stored response as a stream. A case records the stored response (the cache entry's "response",
decoded from JSON when LiteLLM stores it as a JSON string), what the client got on the hit (the response body,
byte for byte) and, for Chat Completions, the "created" the replayed chunks carry (the replay's own time, not the
stored one). A few cases change the stored response between the two calls, to replay what a stream cannot make.
"""

import copy
import json
import os
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from cases import CHAT_CASES, CHAT_ID, MESSAGES_CASES, RESPONSES_CASES  # noqa: E402

PKG = sys.argv[1] if len(sys.argv) > 1 else "/pkg"
OUT = os.path.join(PKG, "testdata")

CHAT_GROUP = "chat-group"
RESPONSES_GROUP = "responses-group"
MESSAGES_GROUP = "messages-group"

_by_name = {}


def _case_of(body, prefix):
    """The case a request is for: the text of its first message (or its input) names it."""
    text = json.dumps(body)
    for name in sorted(_by_name, key=len, reverse=True):
        if name.startswith(prefix) and json.dumps(name)[1:-1] in text:
            return _by_name[name]
    raise KeyError(f"no case in {text}")


def _chat_events(case):
    base = {"id": CHAT_ID, "object": "chat.completion.chunk", "created": 1700000001,
            "model": "gpt-4o-2024-08-06", "system_fingerprint": "fp_up", **case.get("extra", {})}
    for choices in case["chunks"]:
        yield {**base, "choices": choices}
    if case.get("usage") is not None:
        yield {**base, "choices": [], "usage": case["usage"]}


def _responses_events(case):
    response = case["response"]
    started = {**copy.deepcopy(response), "status": "in_progress", "output": [], "usage": None}
    yield "response.created", {"type": "response.created", "sequence_number": 0, "response": started}
    yield "response.in_progress", {"type": "response.in_progress", "sequence_number": 1, "response": started}
    yield "response.completed", {"type": "response.completed", "sequence_number": 2, "response": response}


class _Provider(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def do_POST(self):
        n = int(self.headers.get("content-length", 0))
        body = json.loads(self.rfile.read(n) or b"{}")
        if self.path.endswith("/chat/completions"):
            case = _case_of(body, "chat:")
            frames = [f"data: {json.dumps(c)}\n\n" for c in _chat_events(case)] + ["data: [DONE]\n\n"]
        elif self.path.endswith("/responses"):
            case = _case_of(body, "responses:")
            frames = [f"event: {name}\ndata: {json.dumps(e)}\n\n" for name, e in _responses_events(case)]
        elif self.path.endswith("/messages"):
            case = _case_of(body, "messages:")
            frames = case["events"]
        else:
            self.send_response(404)
            self.send_header("content-length", "0")
            self.end_headers()
            return
        data = "".join(frames).encode()
        self.send_response(200)
        self.send_header("content-type", "text/event-stream")
        self.send_header("content-length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


def _config(port):
    return f"""
model_list:
  - model_name: {CHAT_GROUP}
    litellm_params:
      model: openai/gpt-4o
      api_base: http://127.0.0.1:{port}/v1
      api_key: sk-fake
  - model_name: {RESPONSES_GROUP}
    litellm_params:
      model: openai/gpt-4o
      api_base: http://127.0.0.1:{port}/v1
      api_key: sk-fake
  - model_name: {MESSAGES_GROUP}
    litellm_params:
      model: anthropic/claude-sonnet-4-5-20250929
      api_base: http://127.0.0.1:{port}
      api_key: sk-ant-fake
litellm_settings:
  cache: true
  cache_params:
    type: local
"""


def _new_entry(cache, before):
    """The key of the entry the miss stored (the write is a task the proxy does not wait for)."""
    for _ in range(100):
        added = [k for k in cache.cache_dict if k not in before]
        if added:
            if len(added) != 1:
                raise RuntimeError(f"the miss stored {len(added)} entries")
            return added[0]
        time.sleep(0.05)
    raise RuntimeError("the miss stored nothing")


def _run(client, cache, path, request, mutate=None):
    # the cache key leaves stream_options out: the other variant of a chat case would hit its entry
    cache.flush_cache()
    before = set(cache.cache_dict)
    miss = client.post(path, json=request)
    if miss.status_code != 200:
        raise RuntimeError(f"miss: {miss.status_code} {miss.text}")
    try:
        key = _new_entry(cache, before)
    except RuntimeError as e:
        raise RuntimeError(f"{e}: {request}: {miss.text}") from None
    entry = cache.cache_dict[key]
    stored_raw = entry["response"]
    stored = json.loads(stored_raw) if isinstance(stored_raw, str) else copy.deepcopy(stored_raw)
    if mutate is not None:
        mutate(stored)
        entry["response"] = json.dumps(stored) if isinstance(stored_raw, str) else stored
    started = time.time()
    hit = client.post(path, json=request)
    ended = time.time()
    if hit.status_code != 200:
        raise RuntimeError(f"hit: {hit.status_code} {hit.text}")
    if hit.headers.get("x-litellm-cache-key") != key:
        raise RuntimeError(f"the second call missed the cache: {dict(hit.headers)}")
    return stored, hit.text, (started, ended)


def _chat_created(body, window):
    created = set()
    for frame in body.split("\n\n"):
        if frame.startswith("data: {"):
            created.add(json.loads(frame[len("data: "):])["created"])
    if len(created) != 1:
        raise RuntimeError(f"the replayed chunks carry several created: {created}")
    (value,) = created
    if not int(window[0]) - 1 <= value <= int(window[1]) + 1:
        raise RuntimeError(f"created {value} is not the replay's time {window}")
    return value


def _write(name, cases):
    with open(os.path.join(OUT, name), "w") as f:
        json.dump({"cases": cases}, f, indent=1, ensure_ascii=False)
        f.write("\n")


def main():
    server = ThreadingHTTPServer(("127.0.0.1", 0), _Provider)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    tmp = tempfile.mkdtemp()
    config = os.path.join(tmp, "config.yaml")
    with open(config, "w") as f:
        f.write(_config(server.server_address[1]))
    os.environ["CONFIG_FILE_PATH"] = config

    for case in CHAT_CASES:
        _by_name["chat:" + case["name"]] = case
    for case in RESPONSES_CASES:
        _by_name["responses:" + case["name"]] = case
    for case in MESSAGES_CASES:
        _by_name["messages:" + case["name"]] = case

    import litellm
    from fastapi.testclient import TestClient
    from litellm.proxy.proxy_server import app

    with TestClient(app) as client:
        cache = litellm.cache.cache

        chat = []
        for case in CHAT_CASES:
            for usage in (False, True):
                request = {"model": CHAT_GROUP, "stream": True,
                           "messages": [{"role": "user", "content": "chat:" + case["name"]}]}
                if usage:
                    request["stream_options"] = {"include_usage": True}
                stored, body, window = _run(client, cache, "/v1/chat/completions", request, case.get("mutate"))
                chat.append({"name": case["name"], "model": CHAT_GROUP, "include_usage": usage,
                             "created": _chat_created(body, window), "stored": stored, "body": body})

        responses = []
        for case in RESPONSES_CASES:
            request = {"model": RESPONSES_GROUP, "stream": True, "input": "responses:" + case["name"]}
            stored, body, _ = _run(client, cache, "/v1/responses", request, case.get("mutate"))
            responses.append({"name": case["name"], "model": RESPONSES_GROUP, "stored": stored, "body": body})

        messages = []
        for case in MESSAGES_CASES:
            request = {"model": MESSAGES_GROUP, "stream": True, "max_tokens": 64,
                       "messages": [{"role": "user", "content": "messages:" + case["name"]}]}
            stored, body, _ = _run(client, cache, "/v1/messages", request)
            messages.append({"name": case["name"], "model": MESSAGES_GROUP, "stored": stored, "body": body})

    _write("chat.json", chat)
    _write("responses.json", responses)
    _write("messages.json", messages)


if __name__ == "__main__":
    main()
