"""Writes responses_params.json: the parameters LiteLLM sends the Responses API of OpenAI's and Azure's models, the
golden cases of package responsesparams (and of package cost's capabilities, which it reads).

scripts/cost-map.sh (mise run gen:cost) runs it as it does costmap.py. Every case is a real litellm.responses() call
with the model and the model_info of a Router's deployment, which stops where LiteLLM would send it: it records the
parameters it would send, or the message it refuses the call with. The deployments of a scenario share one Router, in a
process of its own: a Router writes its deployments in the cost map every later call reads. A deployment's outcomes,
one a probe without drop_params and then one with it, are an entry of outcomes, where {model} stands for its model.
"""

import json
import logging
import multiprocessing
from itertools import batched

import litellm
from litellm import Router
from litellm.litellm_core_utils.get_llm_provider_logic import is_non_openai_azure_model
from litellm.responses import main as responses

litellm.suppress_debug_info = True
# LiteLLM warns of each parameter it drops
logging.getLogger("LiteLLM").setLevel(logging.ERROR)

LEVELS = ("none", "minimal", "low", "medium", "high", "xhigh", "max", "default", "bogus")
PROBES = [
    *({"reasoning": {"effort": level}} for level in LEVELS),
    {"reasoning": {"effort": "xhigh", "summary": "auto"}, "max_output_tokens": 8},
    {"reasoning": {"effort": None, "summary": "auto"}, "max_output_tokens": 16},
    {"temperature": 0.2},
    {"temperature": 1, "max_output_tokens": 0},
    {"top_p": 0.9},
    {"temperature": 0.2, "top_p": 0.9, "reasoning": {"effort": "none"}},
    {"temperature": 0.2, "top_p": 0.9, "reasoning": {"effort": "low"}},
    {"context_management": [{"type": "compaction"}], "temperature": 0.2},
    {"stream_options": {"include_usage": True}},
    {"stream_options": {"include_usage": True, "include_obfuscation": False}},
]


def deployment(model, **model_info):
    return {"model": model, "model_info": model_info}


def catalog(provider):
    """The provider's models the map has. LiteLLM sends azure/<a Cohere or Mistral model> to OpenAI's API instead."""
    return [
        deployment(key if key.startswith(provider + "/") else f"{provider}/{key}")
        for key, row in sorted(litellm.model_cost.items())
        if isinstance(row, dict) and row.get("litellm_provider") == provider
        and not (provider == "azure" and is_non_openai_azure_model(key))
    ]


NONE_BY_DEFAULT = {"supports_none_reasoning_effort": True, "default_reasoning_effort": "none"}
# names the cost map has no row of, or not under their provider
NAMES = (
    "corp-model gpt-5-corp gpt-5.1-corp gpt-7-new gpt-5.1-2099-01-01 GPT-5.1 GPT-5 gpt-5-chat-corp gpt-chat-latest "
    "my-gpt-chat-latest codex-corp o3-2099-01-01 o9 O3 o3-search-api deep-research-corp org/gpt-5.1 org/corp-model "
    "org/o3 org/gpt-4o openai/gpt-5.1 responses/gpt-5.1 responses/corp-model ft:gpt-5:org::id ft:gpt-5.1:org::id "
    "ft:gpt-4o-2024-08-06:org::id ft:gpt-4o:gpt-5-org::id ft:o4-mini-2025-04-16:org::id gpt-35-turbo gpt-41 ada "
    "claude-sonnet-5 claude-opus-9 claude-3-haiku-20240307 gemini-2.5-pro google/gemini-2.5-pro google/gemini-9-pro "
    "us.anthropic.claude-opus-5 us.anthropic.claude-opus-99 jev-latest grok-4"
).split()
AZURE_NAMES = "gpt5_series/corp gpt5_series/gpt-5.1 o_series/corp o_series/gpt-5 azure_ai/gpt-5.1 azure_ai/o3".split()

SCENARIOS = [
    # apart, to run beside each other: 40 models a Router
    *(list(models) for provider in ("openai", "azure") for models in batched(catalog(provider), 40)),
    *([deployment(f"openai/{name}")] for name in NAMES),
    *([deployment(f"azure/{name}")] for name in (*NAMES, *AZURE_NAMES)),
    # what a deployment says of its model
    *(
        [deployment(f"{provider}/{name}", **info)]
        for provider in ("openai", "azure")
        for name in ("corp-model", "gpt-5-corp", "gpt-5", "gpt-5.1", "gpt-4o", "org/corp-model", "responses/corp-model")
        for info in (
            {"supports_reasoning": True},
            {"supports_reasoning": False},
            {"reasoning_effort_levels": ["low", "high"]},
            {"supports_reasoning": True, "reasoning_effort_levels": ["low", "high"], "reasoning_effort_rounding": "Down"},
            {"supports_reasoning": True, "reasoning_effort_levels": []},
            {"supports_reasoning": True, "reasoning_effort_levels": ["none", "xhigh", "bogus"]},
            {"supports_reasoning": True, "supports_low_reasoning_effort": False, **NONE_BY_DEFAULT},
            {"supports_reasoning": True, "mode": "image_generation"},
            {"base_model": "gpt-5"},
        )
    ),
    [deployment("azure/gpt5_series/corp", **NONE_BY_DEFAULT)],
    [deployment("azure/o3", supports_reasoning=False)],
    [deployment("openai/chat-latest", reasoning_effort_levels=["high"])],
    [deployment("openai/corp-model", mode="image_generation"), deployment("openai/corp-model")],
    [deployment("openai/gpt-5-corp", mode="image_generation")],
    # deployments of the same model share what they say of it, the last one's word counting
    [deployment("openai/corp-model"), deployment("openai/corp-model", supports_reasoning=True)],
    [deployment("openai/corp-model", supports_reasoning=True), deployment("openai/corp-model")],
    [
        deployment("openai/corp-model", supports_reasoning=True),
        deployment("openai/corp-model", supports_reasoning=False),
    ],
    [deployment("azure/corp-model", supports_reasoning=True), deployment("openai/corp-model")],
    [deployment("openai/gpt-5.1", **{**NONE_BY_DEFAULT, "default_reasoning_effort": "low"}), deployment("azure/gpt-5.1")],
    [deployment("openai/gpt-5.1-2099-01-01", supports_low_reasoning_effort=False), deployment("openai/gpt-5.1")],
    [deployment("azure/gpt-5.1-2099-01-01", supports_low_reasoning_effort=False), deployment("azure/gpt-5.1")],
    [deployment("openai/responses/corp-model", supports_reasoning=True), deployment("openai/corp-model")],
    # a deployment's id is a key of the map too
    [deployment("azure/corp-model", id="corp-model", supports_reasoning=True), deployment("openai/corp-model")],
    [deployment("azure/dep", id="gpt-5.1", supports_low_reasoning_effort=False), deployment("openai/gpt-5.1")],
]


class Sent(Exception):
    pass


def send(**call):
    raise Sent(call["response_api_optional_request_params"])


responses.base_llm_http_handler.response_api_handler = send


def outcome(model, model_info, probe, drop):
    try:
        litellm.responses(
            model=model,
            input="hi",
            model_info=model_info,
            drop_params=drop,
            api_key="k",
            api_base="http://127.0.0.1:9",
            num_retries=0,
            **json.loads(json.dumps(probe)),
        )
    except litellm.UnsupportedParamsError as e:
        name = model.split("/", 1)[1].removeprefix("responses/")
        message = e.message.removeprefix("litellm.UnsupportedParamsError: ")
        return {"error": message.replace(name, "{model}")}
    except Exception as e:
        sent = next((x for x in (e, e.__cause__, e.__context__) if isinstance(x, Sent)), None)
        if sent is None:
            raise
        return "as asked" if sent.args[0] == probe else {"sent": sent.args[0]}
    raise AssertionError("the call was sent")


def run(scenario):
    router = Router(
        model_list=[
            {
                "model_name": f"m{i}",
                "litellm_params": {"model": d["model"], "api_key": "k", "api_base": "http://127.0.0.1:9"},
                **({"model_info": d["model_info"]} if d["model_info"] else {}),
            }
            for i, d in enumerate(scenario)
        ]
    )
    return [
        [outcome(d["model"], served["model_info"], probe, drop) for drop in (False, True) for probe in PROBES]
        for d, served in zip(scenario, router.registry().all(), strict=True)
    ]


def main():
    with multiprocessing.get_context("fork").Pool(maxtasksperchild=1) as pool:
        results = pool.map(run, SCENARIOS, chunksize=1)
    outcomes, scenarios = [], []
    for scenario, found in zip(SCENARIOS, results, strict=True):
        deployments = []
        for d, o in zip(scenario, found, strict=True):
            if o not in outcomes:
                outcomes.append(o)
            info = {"model_info": d["model_info"]} if d["model_info"] else {}
            deployments.append({"model": d["model"], **info, "outcomes": outcomes.index(o)})
        scenarios.append(deployments)
    print("{")
    print(f'"probes": {json.dumps(PROBES)},')
    for name, rows in (("outcomes", outcomes), ("scenarios", scenarios)):
        lines = ",\n".join(json.dumps(row) for row in rows)
        print(f'"{name}": [\n{lines}\n]' + ("," if name == "outcomes" else ""))
    print("}")


if __name__ == "__main__":
    main()
