"""Writes the golden routing cases of package complexityrouter from LiteLLM's own ComplexityRouter.

Run it in LiteLLM's pinned image (v1.113.0), offline, from the repository root:

    docker run --rm --network none --user "$(id -u):$(id -g)" -e PYTHONDONTWRITEBYTECODE=1 \
        -e LITELLM_LOCAL_MODEL_COST_MAP=True -e LITELLM_LOG=ERROR \
        -v "$PWD/pkg/domain/complexityrouter:/pkg" --entrypoint python \
        ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
        /pkg/testdata/gen/gen.py /pkg

It writes /pkg/testdata/routes.json and /pkg/testdata/configs.json.

routes.json: each case of cases.py builds one ComplexityRouter (classifier_type jev, or heuristic) on a Router of the
model groups below, with a fake Jev client in place of TypeSafe, and runs async_pre_routing_hook on each of its
requests in order (a case's later requests see the circuit breaker its earlier ones left). A request records what
the fake client was sent (the System One body and the timeout), and the hook's answer: the model group, the tier
params and the routing decision, or null when the hook does not route. A request's `reply` is what the fake client
answers: a System One response, or an error it raises ("timeout", "value_error", "http_500", "validation").

configs.json: each config of cases.py's CONFIGS, validated as the router validates it when it is built: the error,
or the tiers and tier params it normalised to, and the default model it resolved.
"""

import asyncio
import json
import os
import sys
import warnings

warnings.filterwarnings("ignore")
sys.path.insert(0, os.path.dirname(__file__))

import httpx  # noqa: E402
from pydantic import ValidationError  # noqa: E402

from litellm import Router  # noqa: E402
from litellm.router_strategy.complexity_router.complexity_router import ComplexityRouter  # noqa: E402
from litellm.router_strategy.complexity_router.config import ComplexityRouterConfig  # noqa: E402
from litellm.router_strategy.complexity_router.jev_classifier import JevSystemOneResponse  # noqa: E402

import cases  # noqa: E402

MODEL_LIST = [
    {"model_name": name, "litellm_params": {"model": f"openai/gpt-{name}", "api_key": "x"}, "model_info": info}
    for name, info in cases.GROUPS.items()
] + [
    {"model_name": "jev", "litellm_params": {"model": "typesafe/jev-latest", "api_key": "x"}},
    {"model_name": "jev-long", "litellm_params": {"model": "typesafe/jev-latest", "api_key": "x",
                                                  "extra_headers": {"typesafe-danger-zone-long-context": "true"}}},
    {"model_name": "jev-small", "litellm_params": {"model": "typesafe/jev-latest", "api_key": "x"},
     "model_info": {"max_input_tokens": 400}},
    {"model_name": "mini", "litellm_params": {"model": "openai/gpt-4o-mini", "api_key": "x"}},
]


class FakeJev:
    """Answers the classifier in place of TypeSafe and records what it was sent."""

    def __init__(self):
        self.reply = None
        self.sent = []

    async def evaluate(self, request, timeout_s, request_kwargs=None):
        self.sent.append({"body": request.model_dump(mode="json"), "timeout_s": timeout_s})
        reply = self.reply
        if reply == "timeout":
            raise asyncio.TimeoutError()
        if reply == "value_error":
            raise ValueError("boom")
        if reply == "http_500":
            req = httpx.Request("POST", "https://api.typesafe.ai/v1/systemone")
            raise httpx.HTTPStatusError("500", request=req, response=httpx.Response(500, request=req))
        if reply == "validation":
            return JevSystemOneResponse.model_validate({"answers": {"tier": {"type": "choice", "choice": "SIMPLE"}}})
        return JevSystemOneResponse.model_validate(reply)


def _plain(value):
    return json.loads(json.dumps(value, default=str))


def default_model(case):
    """The default model the proxy resolves for the deployment before it builds the router (_init_complexity_router)."""
    return ComplexityRouterConfig.model_validate(case["config"]).resolve_default_model(case.get("default_model"))


async def run_case(router, case):
    fake = FakeJev()
    cr = ComplexityRouter(model_name="smart", ctx=router._core_ctx, complexity_router_config=case["config"],
                          default_model=default_model(case), derive_savings_baseline=False, jev_client=fake)
    out = []
    for req in case["requests"]:
        fake.reply = req.get("reply", cases.ANSWER_COMPLEX)
        fake.sent = []
        kwargs = json.loads(json.dumps(req["kwargs"]))
        messages = kwargs.get("messages")
        resp = await cr.async_pre_routing_hook(model="smart", request_kwargs=kwargs, messages=messages,
                                               input=kwargs.get("input"))
        got = None
        if resp is not None:
            got = {"model": resp.model, "litellm_params": _plain(resp.litellm_params),
                   "routing_decision": _plain(resp.routing_decision)}
        out.append({"kwargs": req["kwargs"], "reply": req.get("reply", cases.ANSWER_COMPLEX),
                    "sent": fake.sent, "got": got})
    return out


def validate(config):
    router = Router(model_list=MODEL_LIST)
    try:
        cr = ComplexityRouter(model_name="smart", ctx=router._core_ctx, complexity_router_config=config["config"],
                              default_model=default_model(config), derive_savings_baseline=False,
                              jev_client=FakeJev())
    except (ValidationError, ValueError) as e:
        return {"error": str(e).splitlines()[0] if not isinstance(e, ValidationError) else
                "; ".join(d["msg"] for d in e.errors())}
    return {"tiers": _plain(cr.config.tiers),
            "tier_model_configs": _plain({k: [m.model_dump() for m in v] for k, v in cr.config.tier_model_configs.items()}),
            "resolved_default_model": cr.config.default_model}


def main(pkg):
    os.environ.setdefault("TYPESAFE_API_KEY", "ts-env")
    routes = []
    for case in cases.CASES:
        router = Router(model_list=MODEL_LIST)
        routes.append({"name": case["name"], "config": case["config"], "default_model": case.get("default_model"),
                       "resolved_default_model": default_model(case),
                       "requests": asyncio.run(run_case(router, case))})
    with open(os.path.join(pkg, "testdata", "routes.json"), "w") as f:
        json.dump(routes, f, indent=1, ensure_ascii=False)
        f.write("\n")
    configs = [{"name": c["name"], "config": c["config"], "default_model": c.get("default_model"), **validate(c)}
               for c in cases.CONFIGS]
    with open(os.path.join(pkg, "testdata", "configs.json"), "w") as f:
        json.dump(configs, f, indent=1, ensure_ascii=False)
        f.write("\n")


if __name__ == "__main__":
    main(sys.argv[1])
