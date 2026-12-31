"""Golden cases for upstream.ModelInfoClient with cost.Catalog's server lookups, written by LiteLLM
itself: for each environment (OLLAMA_API_BASE, OLLAMA_API_KEY, LEMONADE_API_BASE, LEMONADE_API_KEY)
and model, the requests get_model_info sends a local server scripted with replies, and the info it
answers (or that it raised).

Run it inside the pinned LiteLLM image (v1.113.0, test/compat's), offline, from the repository root:

    docker run --rm --network none -e LITELLM_LOCAL_MODEL_COST_MAP=True -e LITELLM_LOG=ERROR \
      -v "$PWD/pkg/infrastructure/upstream/testdata:/testdata" --entrypoint python \
      ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
      -I /testdata/gen/modelinfo.py

It writes /testdata/modelinfo_golden.json. In it {server} is the server's URL and {hostport} its
host and port.
"""

import base64
import gzip
import json
import os
import threading
import zlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import litellm
from litellm.litellm_core_utils.core_helpers import coerce_token_limit

ENV = ("OLLAMA_API_BASE", "OLLAMA_API_KEY", "LEMONADE_API_BASE", "LEMONADE_API_KEY", "REQUEST_TIMEOUT")
for name in ENV:
    os.environ.pop(name, None)

HEADERS = ("host", "authorization", "content-type", "content-length", "accept", "accept-encoding")

replies = []
got = []


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def handle_one(self):
        n = int(self.headers.get("content-length") or 0)
        body = self.rfile.read(n) if n else b""
        headers = {}
        for k, v in self.headers.items():
            if k.lower() in HEADERS:
                headers[k.lower()] = v
        got.append({"method": self.command, "target": self.path, "headers": headers, "body": body.decode("utf-8", "replace")})
        r = replies.pop(0) if replies else {"status": 418, "body": ""}
        out = base64.b64decode(r.get("body", ""))
        self.send_response(r["status"])
        for k, v in r.get("headers", {}).items():
            self.send_header(k, v.replace("{server}", SERVER))
        self.send_header("content-length", str(len(out)))
        self.end_headers()
        self.wfile.write(out)

    do_GET = do_POST = handle_one

    def log_message(self, *args):
        pass


httpd = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
HOSTPORT = "127.0.0.1:%d" % httpd.server_address[1]
SERVER = "http://" + HOSTPORT
threading.Thread(target=httpd.serve_forever, daemon=True).start()


def b64(b):
    return base64.b64encode(b if isinstance(b, bytes) else b.encode()).decode()


def ok(body, **headers):
    return {"status": 200, "headers": {"content-type": "application/json", **headers}, "body": b64(body)}


def status(code, body="", **headers):
    return {"status": code, "headers": headers, "body": b64(body)}


def gz(s):
    return gzip.compress(s.encode())


INFO = '{"model_info":{"llama.context_length":4096}}'
OLLAMA = "{server}/ollama"
LEMONADE = "{server}/lemonade/api/v1"
CASES = [
    # where an Ollama server is asked, with which key
    ("ollama/base-bare", {"OLLAMA_API_BASE": "{server}"}, [ok(INFO)]),
    ("ollama/base-slash", {"OLLAMA_API_BASE": "{server}/"}, [ok(INFO)]),
    ("ollama/base-generate", {"OLLAMA_API_BASE": OLLAMA + "/api/generate"}, [ok(INFO)]),
    ("ollama/base-chat-slashes", {"OLLAMA_API_BASE": OLLAMA + "/api/chat//"}, [ok(INFO)]),
    ("ollama/base-show", {"OLLAMA_API_BASE": OLLAMA + "/api/show"}, [ok(INFO)]),
    ("ollama/base-tags", {"OLLAMA_API_BASE": OLLAMA + "/api/tags"}, [ok(INFO)]),
    ("ollama/base-embed", {"OLLAMA_API_BASE": OLLAMA + "/api/embeddings"}, [ok(INFO)]),
    ("ollama/base-systemone", {"OLLAMA_API_BASE": OLLAMA + "/v1/systemone"}, [ok(INFO)]),
    ("ollama/base-dots", {"OLLAMA_API_BASE": "{server}/a/./b/../c"}, [ok(INFO)]),
    ("ollama/base-space", {"OLLAMA_API_BASE": "{server}/sp ace/x"}, [ok(INFO)]),
    ("ollama/base-escapes", {"OLLAMA_API_BASE": "{server}/p%2Fq/%zz/é"}, [ok(INFO)]),
    ("ollama/base-query", {"OLLAMA_API_BASE": "{server}/q?x=1&y="}, [ok(INFO)]),
    ("ollama/base-query-slash", {"OLLAMA_API_BASE": "{server}/q/?x=1"}, [ok(INFO)]),
    ("ollama/base-fragment", {"OLLAMA_API_BASE": "{server}/f#frag"}, [ok(INFO)]),
    ("ollama/base-upper", {"OLLAMA_API_BASE": "HTTP://{hostport}/Upper"}, [ok(INFO)]),
    ("ollama/base-userinfo", {"OLLAMA_API_BASE": "http://us%20er:p%40ss@{hostport}/auth", "OLLAMA_API_KEY": "ok-1"}, [ok(INFO)]),
    ("ollama/base-bool", {"OLLAMA_API_BASE": " True "}, []),
    ("ollama/base-scheme", {"OLLAMA_API_BASE": "ftp://{hostport}"}, []),
    ("ollama/base-nohost", {"OLLAMA_API_BASE": "http://"}, []),
    ("ollama/key", {"OLLAMA_API_BASE": OLLAMA, "OLLAMA_API_KEY": "ok-1"}, [ok(INFO)]),
    ("ollama/key-bool", {"OLLAMA_API_BASE": OLLAMA, "OLLAMA_API_KEY": "true"}, [ok(INFO)]),
    ("ollama/key-spaces", {"OLLAMA_API_BASE": OLLAMA, "OLLAMA_API_KEY": " ok-1 "}, [ok(INFO)]),
    ("ollama/key-inner-space", {"OLLAMA_API_BASE": OLLAMA, "OLLAMA_API_KEY": "ok 1"}, [ok(INFO)]),
    ("ollama/key-unicode", {"OLLAMA_API_BASE": OLLAMA, "OLLAMA_API_KEY": "ké"}, [ok(INFO)]),
    ("ollama_chat/chat-key", {"OLLAMA_API_BASE": OLLAMA, "OLLAMA_API_KEY": "ok-1"}, [ok(INFO)]),
    ("ollama/model-unicode-ラマ", {"OLLAMA_API_BASE": OLLAMA}, [ok(INFO)]),
    ('ollama/model-"quote"\\', {"OLLAMA_API_BASE": OLLAMA}, [ok(INFO)]),
    # what is read of an Ollama server's answer
    ("ollama/v-big", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":{"x.context_length":100000000000000000000000000}}')]),
    ("ollama/v-nan", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":{"x.context_length":NaN}}')]),
    ("ollama/v-inf", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":{"x.context_length":-Infinity}}')]),
    ("ollama/v-huge-float", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":{"x.context_length":1e400}}')]),
    ("ollama/v-float", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":{"x.context_length":8192.9}}')]),
    ("ollama/v-exp", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":{"x.context_length":2E3}}')]),
    ("ollama/v-str", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":{"x.context_length":" \\u0661\\u0662_3 "}}')]),
    ("ollama/v-str-bad", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":{"x.context_length":"12k"}}')]),
    ("ollama/v-bool", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":{"x.context_length":true}}')]),
    ("ollama/v-list", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":{"x.context_length":[1]}}')]),
    ("ollama/v-order", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":{"b.context_length":1,"a":2,"b.context_length":3,"c.context_length":4}}')]),
    ("ollama/v-none", {"OLLAMA_API_BASE": OLLAMA}, [ok("{}")]),
    ("ollama/v-no-window", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":{"a":1}}')]),
    ("ollama/v-null", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":null}')]),
    ("ollama/v-info-list", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":[1]}')]),
    ("ollama/v-top-list", {"OLLAMA_API_BASE": OLLAMA}, [ok("[1]")]),
    ("ollama/v-text", {"OLLAMA_API_BASE": OLLAMA}, [ok("hello")]),
    ("ollama/v-empty", {"OLLAMA_API_BASE": OLLAMA}, [ok("")]),
    ("ollama/v-trailing", {"OLLAMA_API_BASE": OLLAMA}, [ok(INFO + " x")]),
    ("ollama/v-utf16", {"OLLAMA_API_BASE": OLLAMA}, [ok(INFO.encode("utf-16"))]),
    ("ollama/v-utf8-bom", {"OLLAMA_API_BASE": OLLAMA}, [ok(b"\xef\xbb\xbf" + INFO.encode())]),
    ("ollama/v-surrogate", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":{"\\ud800.context_length":5}}')]),
    ("ollama/v-digits", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":{"x.context_length":' + "9" * 4301 + "}}")]),
    ("ollama/v-template", {"OLLAMA_API_BASE": OLLAMA}, [ok('{"model_info":{"x.context_length":7},"template":[{"a":NaN}]}')]),
    # how the answer comes
    ("ollama/s-201", {"OLLAMA_API_BASE": OLLAMA}, [{**ok(INFO), "status": 201}]),
    ("ollama/s-404", {"OLLAMA_API_BASE": OLLAMA}, [status(404, INFO)]),
    ("ollama/s-500", {"OLLAMA_API_BASE": OLLAMA}, [status(500, "{}")]),
    ("ollama/s-gzip", {"OLLAMA_API_BASE": OLLAMA}, [ok(gz(INFO), **{"content-encoding": "gzip"})]),
    ("ollama/s-gzip-upper", {"OLLAMA_API_BASE": OLLAMA}, [ok(gz(INFO), **{"content-encoding": " GZIP "})]),
    ("ollama/s-gzip-trailing", {"OLLAMA_API_BASE": OLLAMA}, [ok(gz(INFO) + gz('{"model_info":{}}'), **{"content-encoding": "gzip"})]),
    ("ollama/s-gzip-truncated", {"OLLAMA_API_BASE": OLLAMA}, [ok(gz(INFO)[:-6], **{"content-encoding": "gzip"})]),
    ("ollama/s-gzip-bad", {"OLLAMA_API_BASE": OLLAMA}, [ok(INFO, **{"content-encoding": "gzip"})]),
    ("ollama/s-deflate", {"OLLAMA_API_BASE": OLLAMA}, [ok(zlib.compress(INFO.encode()), **{"content-encoding": "deflate"})]),
    ("ollama/s-deflate-raw", {"OLLAMA_API_BASE": OLLAMA}, [ok(zlib.compress(INFO.encode())[2:-4], **{"content-encoding": "deflate"})]),
    ("ollama/s-deflate-bad", {"OLLAMA_API_BASE": OLLAMA}, [ok(INFO, **{"content-encoding": "deflate"})]),
    ("ollama/s-gzip-deflate", {"OLLAMA_API_BASE": OLLAMA}, [ok(zlib.compress(gz(INFO)), **{"content-encoding": "gzip, deflate"})]),
    ("ollama/s-identity", {"OLLAMA_API_BASE": OLLAMA}, [ok(INFO, **{"content-encoding": "identity"})]),
    ("ollama/s-br", {"OLLAMA_API_BASE": OLLAMA}, [ok(INFO, **{"content-encoding": "br"})]),
    ("ollama/r-307", {"OLLAMA_API_BASE": OLLAMA, "OLLAMA_API_KEY": "ok-1"}, [status(307, location="/moved/api/show"), ok(INFO)]),
    ("ollama/r-308-relative", {"OLLAMA_API_BASE": OLLAMA, "OLLAMA_API_KEY": "ok-1"}, [status(308, location="moved"), ok(INFO)]),
    ("ollama/r-301", {"OLLAMA_API_BASE": OLLAMA, "OLLAMA_API_KEY": "ok-1"}, [status(301, location="{server}/m301"), ok(INFO)]),
    ("ollama/r-302", {"OLLAMA_API_BASE": OLLAMA, "OLLAMA_API_KEY": "ok-1"}, [status(302, location="/m302?a=b c"), ok(INFO)]),
    ("ollama/r-303", {"OLLAMA_API_BASE": OLLAMA, "OLLAMA_API_KEY": "ok-1"}, [status(303, location="/m303"), ok(INFO)]),
    ("ollama/r-other-host", {"OLLAMA_API_BASE": OLLAMA, "OLLAMA_API_KEY": "ok-1"}, [status(307, location="http://localhost:{port}/other"), ok(INFO)]),
    ("ollama/r-scheme-only", {"OLLAMA_API_BASE": OLLAMA, "OLLAMA_API_KEY": "ok-1"}, [status(307, location="http:/nohost"), ok(INFO)]),
    ("ollama/r-no-location", {"OLLAMA_API_BASE": OLLAMA}, [status(301, INFO)]),
    ("ollama/r-loop", {"OLLAMA_API_BASE": OLLAMA}, [status(302, location="/loop")] * 25),
    ("ollama/r-20", {"OLLAMA_API_BASE": OLLAMA}, [status(307, location="/hop")] * 20 + [ok(INFO)]),
    ("ollama/r-bad-location", {"OLLAMA_API_BASE": OLLAMA}, [status(307, location="http://[bad/")]),
    # where a Lemonade server is asked, with which key
    ("lemonade/l-base", {"LEMONADE_API_BASE": LEMONADE}, [ok("{}")]),
    ("lemonade/l-base-slash", {"LEMONADE_API_BASE": LEMONADE + "/"}, [ok("{}")]),
    ("lemonade/l-base-chat", {"LEMONADE_API_BASE": LEMONADE + "/chat/completions"}, [ok("{}")]),
    ("lemonade/l-base-chat-slash", {"LEMONADE_API_BASE": LEMONADE + "/chat/completions/"}, [ok("{}")]),
    ("lemonade/l-base-query", {"LEMONADE_API_BASE": LEMONADE + "?k=v&k=w&blank=&flag&sp=a+b&pct=%41%2F"}, [ok("{}")]),
    ("lemonade/l-base-query-fragment", {"LEMONADE_API_BASE": LEMONADE + "?a=1#f"}, [ok("{}")]),
    ("lemonade/l-base-blank-query", {"LEMONADE_API_BASE": LEMONADE + "?"}, [ok("{}")]),
    ("lemonade/l-base-bool", {"LEMONADE_API_BASE": "false"}, []),
    ("lemonade/l-key", {"LEMONADE_API_BASE": LEMONADE, "LEMONADE_API_KEY": "lk-1"}, [ok("{}")]),
    ("lemonade/l-key-default", {"LEMONADE_API_BASE": LEMONADE, "LEMONADE_API_KEY": "lemonade"}, [ok("{}")]),
    ("lemonade/l-key-bool", {"LEMONADE_API_BASE": LEMONADE, "LEMONADE_API_KEY": "TRUE"}, [ok("{}")]),
    ("lemonade/a/b c?d#e%41", {"LEMONADE_API_BASE": LEMONADE}, [ok("{}")]),
    ("lemonade/ü", {"LEMONADE_API_BASE": LEMONADE}, [ok("{}")]),
    ("lemonade/Gemma-3-4b-it-GGUF", {"LEMONADE_API_BASE": LEMONADE}, [ok('{"max_output_tokens":10}')]),
    # what is read of a Lemonade server's answer
    ("lemonade/w-ctx", {"LEMONADE_API_BASE": LEMONADE}, [ok('{"recipe_options":{"ctx_size":"0"},"max_input_tokens":12.0,"context_window":"9","max_output_tokens":0,"max_tokens":7}')]),
    ("lemonade/w-entry", {"LEMONADE_API_BASE": LEMONADE}, [ok('{"provider_specific_entry":{"max_context_window":5,"x":1},"max_output_tokens":"3"}')]),
    ("lemonade/w-entry-over", {"LEMONADE_API_BASE": LEMONADE}, [ok('{"provider_specific_entry":{"context_window":5},"context_window":-1,"max_context_window":" 8 "}')]),
    ("lemonade/w-recipe", {"LEMONADE_API_BASE": LEMONADE}, [ok('{"provider_specific_entry":{"recipe_options":{"ctx_size":11}},"max_input_tokens":3}')]),
    ("lemonade/w-recipe-list", {"LEMONADE_API_BASE": LEMONADE}, [ok('{"recipe_options":[1],"max_input_tokens":true,"context_window":100000000000000000000000000}')]),
    ("lemonade/w-strings", {"LEMONADE_API_BASE": LEMONADE}, [ok('{"max_input_tokens":"1e3","context_window":"\\u0663_0","max_output_tokens":"-2","max_tokens":" 4 "}')]),
    ("lemonade/w-entry-list", {"LEMONADE_API_BASE": LEMONADE}, [ok('{"provider_specific_entry":[1],"max_input_tokens":2}')]),
    ("lemonade/w-list", {"LEMONADE_API_BASE": LEMONADE}, [ok("[1,2]")]),
    ("lemonade/w-text", {"LEMONADE_API_BASE": LEMONADE}, [ok("nope")]),
    ("lemonade/w-404", {"LEMONADE_API_BASE": LEMONADE}, [status(404, "{}")]),
    ("lemonade/w-gzip", {"LEMONADE_API_BASE": LEMONADE}, [ok(gz('{"max_input_tokens":64}'), **{"content-encoding": "gzip"})]),
    ("lemonade/w-gzip-bad", {"LEMONADE_API_BASE": LEMONADE}, [ok("{}", **{"content-encoding": "gzip"})]),
    ("lemonade/w-redirect", {"LEMONADE_API_BASE": LEMONADE, "LEMONADE_API_KEY": "lk-1"}, [status(302, location="/elsewhere?q=1"), ok('{"max_input_tokens":5}')]),
]


def encode(v):
    if v is None:
        return None
    if isinstance(v, bool):
        return {"bool": v}
    if isinstance(v, int):
        return {"int": str(v)}
    if isinstance(v, float):
        return {"float": repr(v)}
    if isinstance(v, str):
        return {"str": v}
    return {"other": type(v).__name__}


def limit(v):
    n = coerce_token_limit(v)
    return None if n is None else str(n)


cases = []
for model, env, scripted in CASES:
    for name in ENV:
        os.environ.pop(name, None)
    for k, v in env.items():
        os.environ[k] = v.replace("{server}", SERVER).replace("{hostport}", HOSTPORT)
    litellm.get_model_info.cache_clear()
    replies[:] = [{**r, "headers": {k: v.replace("{port}", HOSTPORT.split(":")[1]) for k, v in r.get("headers", {}).items()}} for r in scripted]
    got.clear()
    try:
        info = litellm.get_model_info(model)
        result = {
            "key": info["key"],
            "mode": info.get("mode"),
            "max_input_tokens": encode(info.get("max_input_tokens")),
            "max_output_tokens": encode(info.get("max_output_tokens")),
            "listed_input": limit(info.get("max_input_tokens")),
            "listed_output": limit(info.get("max_output_tokens")),
            "litellm_provider": info.get("litellm_provider"),
        }
    except Exception:
        result = None
    port = HOSTPORT.split(":")[1]
    requests = json.loads(json.dumps(got).replace(SERVER, "{server}").replace(HOSTPORT, "{hostport}").replace("localhost:" + port, "localhost:{port}"))
    cases.append({"model": model, "env": env, "replies": scripted, "requests": requests, "result": result})

with open("/testdata/modelinfo_golden.json", "w") as f:
    json.dump({"cases": cases}, f, indent=1, ensure_ascii=False)
    f.write("\n")
