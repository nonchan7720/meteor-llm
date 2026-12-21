"""Writes the golden cases of package decisions from LiteLLM's own proxy.

Run it in LiteLLM's pinned image (v1.113.0), offline, from the repository root:

    docker run --rm --network none --user "$(id -u):$(id -g)" -e PYTHONDONTWRITEBYTECODE=1 \
        -e LITELLM_LOCAL_MODEL_COST_MAP=True -e LITELLM_LOG=ERROR \
        -e LITELLM_DANGEROUSLY_PERMIT_WEAK_OR_UNSET_MASTER_KEY=true \
        -v "$PWD/pkg/domain/decisions:/pkg" --entrypoint python \
        ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
        /pkg/testdata/gen/gen.py /pkg

It writes /pkg/testdata/{systemone,headers,models}.json.

systemone.json: every case of cases.py is sent to POST /v1/systemone of LiteLLM's proxy app, run in this process
(starlette's TestClient), whose typesafe deployments send to a fake TypeSafe on localhost. A case records the request
body (the bytes sent), LiteLLM's verdict on it before routing (the endpoint's own DecisionsRequestBody check, called
here as the endpoint calls it), the client's status and body (byte for byte), the deployment (its model_info,
extra_headers and drop_params, and what the model map says of its model once the proxy has loaded the config), what
the fake TypeSafe received (the body byte for byte, the headers LiteLLM added, in order) and what it answered (the
case's reply, else an answer to every question), and the StandardLoggingPayload's messages and token counts. The
logged message is also computed directly (log_caller_request's) for the requests the proxy refuses before it logs.

LiteLLM writes each deployment's model_info into its model map under the deployment's model, where every other
deployment of that model reads it. So the deployments with capability flags in their model_info (FLAGGED) each run in
a process of their own (gen.py PKG --group NAME OUT), and the other deployments in one more ("base").

headers.json: decisions_outbound_headers (the extra_headers rule) and the TypeSafe config's validate_environment for
extra_headers values, with and without drop_params.

models.json: what LiteLLM's model map says of the typesafe models: whether each is a decisions model and supports box
questions.
"""

import json
import os
import re
import subprocess
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from cases import CASES  # noqa: E402

PKG = sys.argv[1] if len(sys.argv) > 1 else "/pkg"
OUT = os.path.join(PKG, "testdata")

_received = []
_reply = {"body": None}
_DROPPED_HEADERS = {"host", "content-length", "accept", "accept-encoding", "connection", "user-agent"}


def default_reply(body):
    """An answer to every question of the request, as TypeSafe would give."""
    answers = {}
    for i, (name, q) in enumerate(body.get("questions", {}).items()):
        t = q.get("type")
        if t == "noul":
            answers[name] = {"type": "noul", "noul": 0.5 + i / 100}
        elif t == "choice":
            keys = list(q["criteria"])
            answers[name] = {"type": "choice", "choice": keys[-1], "confidence": 0.5,
                             "probabilities": {k: 1 / len(keys) for k in keys}}
        elif t == "score":
            n = len(q["criteria"])
            answers[name] = {"type": "score", "score": (n - 1) / 2, "confidence": 0.25,
                             "legend": q["criteria"] if i % 2 else {str(j): c for j, c in enumerate(q["criteria"])},
                             "probabilities": {str(j): 1 / n for j in range(n)}}
        elif t == "box":
            answers[name] = {"type": "box", "box": {"top": 0.1, "bottom": 0.9, "left": 0.2, "right": 0.8},
                             "confidence": 0.75}
    return {"model": "jev-1.14.0", "answers": answers, "usage": {"input_tokens": 1000, "output_tokens": 3}}


class _TypeSafe(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def do_POST(self):
        n = int(self.headers.get("content-length", 0))
        raw = self.rfile.read(n)
        headers = [(k.lower(), v) for k, v in self.headers.items() if k.lower() not in _DROPPED_HEADERS]
        reply = _reply["body"]
        if reply is None:
            reply = default_reply(json.loads(raw))
        data = (reply if isinstance(reply, str) else json.dumps(reply)).encode()
        _received.append({
            "path": self.path,
            "headers": dict(headers),
            "header_order": [k for k, _ in headers],
            "body": raw.decode(),
            "reply": data.decode(),
        })
        self.send_response(200)
        self.send_header("content-type", "application/json")
        self.send_header("content-length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


_IMAGES = {"typesafe-danger-zone-images": "true"}

# name: (model, extra_headers, model_info, other litellm_params). LiteLLM writes a deployment's model_info into its
# model map under the deployment's model (register_deployment_in_model_cost), where every deployment of that model
# then finds it: the deployments whose model_info sets a capability each run in a process of their own (FLAGGED).
DEPLOYMENTS = {
    "jev": ("typesafe/jev-latest", None, None, {}),
    "jev-images": ("typesafe/jev-latest", _IMAGES, None, {}),
    "jev-113-images": ("typesafe/jev-1.13.0", _IMAGES, None, {}),
    "jev-custom-images": ("typesafe/my-jev", _IMAGES, None, {}),
    "jev-preview-images": ("typesafe/jev-preview", _IMAGES, None, {}),
    "jev-drop": ("typesafe/jev-latest", None, None, {"drop_params": True}),
    "jev-drop-images": ("typesafe/jev-latest", _IMAGES, None, {"drop_params": True}),
    "jev-headers": ("typesafe/jev-latest", {"x-dep": "d", "x-req": "from-deployment"}, None, {}),
    "jev-113-flag": ("typesafe/jev-1.13.0", _IMAGES, {"supports_box_questions": True}, {}),
    "jev-custom-flag": ("typesafe/my-jev", _IMAGES, {"supports_box_questions": True}, {}),
    "jev-flag-false": ("typesafe/jev-latest", _IMAGES, {"supports_box_questions": False}, {}),
    "jev-media": ("typesafe/jev-latest", None, {"supports_audio_input": True, "supports_video_input": True}, {}),
    "jev-media-chat": ("typesafe/jev-latest", None, {"mode": "chat", "supports_audio_input": True}, {}),
}
FLAGGED = ["jev-113-flag", "jev-custom-flag", "jev-flag-false", "jev-media", "jev-media-chat"]


def _group_of(case):
    model = case["body"].get("model", "jev") if isinstance(case["body"], dict) else "jev"
    return model if model in FLAGGED else "base"


def _config(port, group):
    names = [n for n in DEPLOYMENTS if n not in FLAGGED] if group == "base" else [group]
    lines = ["model_list:"]
    for name in names:
        model, extra_headers, model_info, params = DEPLOYMENTS[name]
        lines += [f"  - model_name: {name}", "    litellm_params:", f"      model: {model}",
                  f"      api_base: http://127.0.0.1:{port}", "      api_key: ts-fake"]
        lines += [f"      {k}: {json.dumps(v)}" for k, v in params.items()]
        if extra_headers:
            lines.append(f"      extra_headers: {json.dumps(extra_headers)}")
        if model_info:
            lines.append(f"    model_info: {json.dumps(model_info)}")
    return "\n".join(lines) + """
router_settings:
  num_retries: 0
  disable_cooldowns: true
general_settings:
  master_key: sk-master
"""


_CLASS = re.compile(r"^litellm\.(\w+):")


def _error_class(message):
    m = _CLASS.match(message or "")
    return m.group(1) if m else None


def _errors(error):
    return [{"type": e["type"], "loc": [str(p) for p in e["loc"]], "msg": e["msg"]}
            for e in error.errors(include_url=False, include_input=False)]


def _run_group(group, out_path):
    """Runs the cases of group in this process and writes what it found to out_path."""
    server = ThreadingHTTPServer(("127.0.0.1", 0), _TypeSafe)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    tmp = tempfile.mkdtemp()
    config = os.path.join(tmp, "config.yaml")
    with open(config, "w") as f:
        f.write(_config(server.server_address[1], group))
    os.environ["CONFIG_FILE_PATH"] = config

    import litellm
    from fastapi.testclient import TestClient
    from litellm.decisions import call as decisions_call
    from litellm.integrations.custom_logger import CustomLogger
    from litellm.llms.base_llm.decisions.transformation import _is_decisions_model, catalog_mode
    from litellm.llms.typesafe.decisions.transformation import TypeSafeDecisionsConfig
    from litellm.proxy.decisions_endpoints import endpoints
    from litellm.proxy.proxy_server import app
    from pydantic import ValidationError

    logs = []

    class _Capture(CustomLogger):
        async def async_log_success_event(self, kwargs, response_obj, start_time, end_time):
            logs.append(("success", kwargs.get("standard_logging_object")))

        async def async_log_failure_event(self, kwargs, response_obj, start_time, end_time):
            logs.append(("failure", kwargs.get("standard_logging_object")))

    def before_routing(raw):
        try:
            data = endpoints._without_deployment_only_fields(endpoints._REQUEST_DATA_ADAPTER.validate_json(raw))
        except ValidationError as e:
            return None, {"ok": False, "json": False, "errors": _errors(e)}
        try:
            endpoints._DECISIONS_REQUEST_BODY_ADAPTER.validate_python(
                endpoints._fields_checked_before_routing(data, "asystemone"))
        except ValidationError as e:
            return data, {"ok": False, "errors": _errors(e), "message": str(e)}
        return data, {"ok": True}

    def logged_content(data):
        fields = decisions_call.SystemOneRequestFields(
            state=data.get("state"), questions=data.get("questions"), images=data.get("images"),
            assets=data.get("assets"), audio=data.get("audio"), videos=data.get("videos"))
        return decisions_call._logged_request_message(fields)["content"]

    def catalog(model):
        """What LiteLLM's model map, with the deployments' registrations, says of typesafe/<model>."""
        return {"decisions": _is_decisions_model(model, "typesafe"), "mode": catalog_mode(model, "typesafe"),
                "box_questions": bool(litellm.supports_box_questions(model=model, custom_llm_provider="typesafe")),
                "audio": bool(litellm.supports_audio_input(model=model, custom_llm_provider="typesafe")),
                "video": bool(litellm.supports_video_input(model=model, custom_llm_provider="typesafe"))}

    results = []
    with TestClient(app) as client:
        litellm.callbacks.append(_Capture())
        for case in CASES:
            if _group_of(case) != group:
                continue
            body = case["body"]
            raw = body if isinstance(body, str) else json.dumps(body, ensure_ascii=False)
            data, verdict = before_routing(raw.encode())
            _received.clear()
            logs.clear()
            _reply["body"] = case["reply"]
            headers = {"Authorization": "Bearer sk-master", "content-type": "application/json", **case["headers"]}
            r = client.post("/v1/systemone", content=raw.encode(), headers=headers)
            if verdict["ok"]:
                for _ in range(100):
                    if logs:
                        break
                    time.sleep(0.02)
                if not logs and not (isinstance(data, dict) and data.get("stream") is True):
                    raise RuntimeError(f"{case['name']}: no log")
            out = {"name": case["name"], "request": raw, "client_headers": case["headers"],
                   "before_routing": verdict, "status": r.status_code, "response": r.text}
            deployment = body.get("model", "jev") if isinstance(body, dict) else "jev"
            if deployment in DEPLOYMENTS:
                model, extra_headers, model_info, params = DEPLOYMENTS[deployment]
                out["deployment"] = {"name": deployment, "model": model, "model_info": model_info,
                                     "extra_headers": extra_headers,
                                     "drop_params": params.get("drop_params", False),
                                     "catalog": catalog(model.removeprefix("typesafe/"))}
            if r.status_code != 200:
                err = r.json()["error"]
                out["error"] = {"class": _error_class(err["message"]), "type": err["type"], "code": err["code"],
                                "message": err["message"]}
            if case["reply"] is not None:
                out["reply"] = case["reply"] if isinstance(case["reply"], str) else json.dumps(case["reply"])
            if _received:
                if len(_received) != 1:
                    raise RuntimeError(f"{case['name']}: {len(_received)} upstream calls")
                out["upstream"] = _received[0]
            if data is not None:
                out["log_content"] = logged_content(data)
            if logs and verdict["ok"]:
                kind, slp = logs[-1]
                out["log"] = {"kind": kind, "messages": slp["messages"], "prompt_tokens": slp["prompt_tokens"],
                              "completion_tokens": slp["completion_tokens"], "total_tokens": slp["total_tokens"],
                              "call_type": slp["call_type"], "model": slp["model"],
                              "custom_llm_provider": slp.get("custom_llm_provider"), "api_base": slp.get("api_base"),
                              "model_parameters": slp.get("model_parameters"),
                              "error_class": (slp.get("error_information") or {}).get("error_class"),
                              "error_code": (slp.get("error_information") or {}).get("error_code")}
                if slp["messages"] and slp["messages"][0]["content"] != out.get("log_content"):
                    raise RuntimeError(f"{case['name']}: the logged messages are not log_caller_request's")
            results.append(out)

    if group != "base":
        with open(out_path, "w") as f:
            json.dump({"systemone": results}, f)
        return

    header_cases = [
        None, {}, [], "x", 0, ["x"], {"x-a": "v"}, {"x-a": " v \t"}, {"x-a": "\tv v\t "}, {"x-a": ""},
        {"x-a": "a\tb"}, {"X-A": "1", "x-a": "2"}, {"bad name": "v"}, {"x-a": "caf\u00e9"}, {"x-a": 1},
        {"x-a": None}, {"x-a": True}, {"": "v"}, {"x:a": "v"}, {"x-a": "v\n"}, {"x-a": "\u007f"},
        {"!#$%&'*+-.^_`|~09AZaz": "~"}, {"Authorization": "Bearer x", "Content-Type": "text/plain", "x-ok": "1"},
        {"bad name": "v", "x-a": "caf\u00e9", "x-n": 1, "x-ok": " ok ", "x-z": None},
        {"x-a": {"nested": "v"}}, {"x-a": ["v"]},
    ]
    headers_out = []
    config = TypeSafeDecisionsConfig()
    for extra in header_cases:
        for drop in (False, True):
            item = {"extra_headers": extra, "drop_params": drop}
            try:
                outbound = decisions_call.decisions_outbound_headers(extra, "typesafe", {"drop_params": drop})
                item["outbound"] = [[k, v] for k, v in outbound.items()]
                item["request"] = [[k, v] for k, v in config.validate_environment(
                    headers=outbound, model="jev-latest", api_key="ts-key", litellm_params={}).items()]
            except ValidationError as e:
                item["error"] = _errors(e)
            headers_out.append(item)

    models = [{"model": m, **catalog(m)}
              for m in ("jev-latest", "jev-1.14.0", "jev-1.13.0", "jev-preview", "my-jev", "jev")]
    with open(out_path, "w") as f:
        json.dump({"systemone": results, "headers": headers_out, "models": models}, f)


def main():
    if len(sys.argv) > 3 and sys.argv[2] == "--group":
        _run_group(sys.argv[3], sys.argv[4])
        return
    by_name = {}
    found = {}
    tmp = tempfile.mkdtemp()
    for group in ["base", *FLAGGED]:
        out_path = os.path.join(tmp, group + ".json")
        subprocess.run([sys.executable, os.path.abspath(__file__), PKG, "--group", group, out_path], check=True)
        with open(out_path) as f:
            part = json.load(f)
        for case in part.pop("systemone"):
            by_name[case["name"]] = case
        found.update(part)
    results = [by_name[case["name"]] for case in CASES]
    for name, value in (("systemone.json", results), ("headers.json", found["headers"]),
                        ("models.json", found["models"])):
        with open(os.path.join(OUT, name), "w") as f:
            json.dump({"cases": value}, f, indent=1, ensure_ascii=False)
            f.write("\n")
    print("wrote", len(results), "cases")


if __name__ == "__main__":
    main()
