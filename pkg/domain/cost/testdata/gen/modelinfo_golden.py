"""Writes testdata/modelinfo_golden.json: what LiteLLM answers, by its own code, for

- lookup: get_model_info(model) of each model named (every key of the cost map, the shapes clients and configs
  write them in, and models only the fallback generalization rules know): whether it raises, and the key, mode,
  context window and provider it resolves, and whether is_generalized_model_info says the rules made it;
- listing: the /v1/models entry create_model_info_response makes of each model group of a model list, by a
  Router of that list (whose deployments register their model_info into the cost map, as the proxy's do).
  Each list is run in a process of its own, as the registrations change the cost map.

scripts/cost-map.sh (mise run gen:cost) installs the LiteLLM litellm.env pins and runs this, offline, with the
cost map of the pinned commit in place of the one bundled.
"""

import json
import subprocess
import sys

import litellm

# get_llm_provider prints to stdout for a model it infers no provider of
litellm.suppress_debug_info = True

# model lists: (name, [(model group, litellm_params.model, other litellm_params, model_info), ...])
LISTINGS = [
    (
        "deployment models",
        [
            ("gpt-native", "openai/gpt-upstream", None, None),
            ("claude-native", "anthropic/claude-upstream", None, None),
            ("claude-sonnet", "anthropic/claude-sonnet-4-5-20250929", None, None),
            ("claude-bedrock", "bedrock/anthropic.claude-3-haiku-20240307-v1:0", None, None),
            ("claude-bedrock-invoke", "bedrock/invoke/anthropic.claude-3-haiku-20240307-v1:0", None, None),
            ("nova-bedrock", "bedrock/amazon.nova-lite-v1:0", None, None),
            ("nova-converse", "bedrock/converse/us.amazon.nova-pro-v1:0", None, None),
            ("gpt-mini-chat", "openai/gpt-4o-mini", None, None),
            ("gpt-azure", "azure/gpt-azure-dep", None, None),
            ("gpt-azure-v1", "azure/responses/gpt-azure-dep", None, None),
            ("gpt-azure-4o", "azure/gpt-4o", None, None),
            ("gpt-azure-4o-v1", "azure/responses/gpt-4o", None, None),
            ("jev", "typesafe/jev-latest", None, None),
            ("jev-old", "typesafe/jev-1.13.0", None, None),
            ("router-cut-prefill", "anthropic/claude-sonnet-4-5", None, None),
            ("dated", "openai/gpt-4o-2099-01-01", None, None),
        ],
    ),
    (
        "listed names",
        [
            # the listed name resolves where the deployment's model does not
            ("gpt-4o", "openai/gpt-upstream", None, None),
            ("GPT-4O-MINI", "openai/gpt-upstream", None, None),
            ("claude-sonnet-4-5", "azure/my-dep", None, None),
            ("gemini-2.5-pro", "openai/gpt-upstream", None, None),
            ("anthropic.claude-3-5-haiku-20241022-v1:0", "openai/gpt-upstream", None, None),
            ("us.anthropic.claude-3-5-haiku-20241022-v1:0", "openai/gpt-upstream", None, None),
            ("openai/gpt-4.1", "openai/gpt-upstream", None, None),
            ("claude-sonnet", "openai/gpt-upstream", None, None),
            # both resolve: the deployment's model leads, unless only it generalized
            ("gpt-4.1", "openai/gpt-4o-mini", None, None),
            ("gpt-4o-mini", "anthropic/claude-newfamily-5", None, None),
            ("claude-newfamily-7", "openai/gpt-4o", None, None),
            ("claude-newfamily-8", "anthropic/claude-newfamily-9", None, None),
        ],
    ),
    (
        "generalization rules",
        [
            ("claude-new", "anthropic/claude-newfamily-5", None, None),
            ("claude-new-dated", "anthropic/claude-newfamily-5-1-20990101", None, None),
            ("claude-new-bedrock", "bedrock/us.anthropic.claude-newfamily-5-v1:0", None, None),
            ("claude-new-azure", "azure/claude-newfamily-5", None, None),
            ("claude-fable", "anthropic/claude-fable-x", None, None),
            ("gemini-new", "openai/gemini-9-flash-exp", None, None),
            ("gpt-new", "openai/gpt-9-foo", None, None),
            ("claude-newfamily-5", "openai/gpt-upstream", None, None),
        ],
    ),
    (
        "base models",
        [
            ("base-info", "azure/my-dep", None, {"base_model": "azure/gpt-4o"}),
            ("base-bare", "azure/my-dep2", None, {"base_model": "gpt-4o"}),
            ("base-params", "azure/my-dep3", {"base_model": "gpt-4o-mini"}, None),
            ("base-both", "azure/my-dep4", {"base_model": "azure/gpt-4o"}, {"base_model": "gpt-4o-mini"}),
            ("base-empty", "azure/my-dep5", {"base_model": "gpt-4o"}, {"base_model": ""}),
            ("base-unknown", "openai/gpt-upstream", None, {"base_model": "my-own-model"}),
            ("base-bedrock", "bedrock/arn:aws:bedrock:us-east-1:1:application-inference-profile/x", None,
             {"base_model": "anthropic.claude-3-5-haiku-20241022-v1:0"}),
        ],
    ),
    (
        "configured model_info",
        [
            ("cfg", "openai/gpt-upstream-c", None, {"max_input_tokens": 1234, "max_output_tokens": 99, "mode": "embedding"}),
            ("cfg-catalog", "openai/gpt-4o", None, {"max_input_tokens": 1000, "mode": "embedding"}),
            ("wide", "openai/w1", None, {"max_input_tokens": 100, "mode": "chat"}),
            ("wide", "openai/w2", None, {"max_input_tokens": "300", "max_output_tokens": 7, "mode": "embedding"}),
            ("strings", "openai/w3", None, {"max_input_tokens": "abc", "max_output_tokens": "3e2", "mode": ""}),
            ("floats", "openai/w4", None, {"max_input_tokens": 300.7, "max_output_tokens": True, "mode": 123}),
            ("blank-mode", "openai/w5", None, {"mode": "  "}),
            ("negative", "openai/w6", None, {"max_input_tokens": -5, "max_output_tokens": 0}),
            ("first-mode", "openai/w7", None, None),
            ("first-mode", "openai/w8", None, {"mode": "chat"}),
            ("responses", "openai/w9", None, {"mode": "responses"}),
            ("responses-after", "openai/w9", None, {"mode": "embedding"}),
            ("responses-catalog", "openai/gpt-4.1", None, {"mode": "responses"}),
            ("numeric-mode", "openai/w10", None, {"mode": "12"}),
            ("spaced-mode", "openai/w11", None, {"mode": " x "}),
            ("spaced-mode-after", "openai/w11", None, {"mode": "y"}),
        ],
    ),
    (
        "shared rows",
        [
            # deployments of one model write their model_info on the one row every group reads
            ("shared-a", "openai/gpt-shared", None, {"max_input_tokens": 20}),
            ("shared-b", "openai/gpt-shared", None, {"max_input_tokens": 10}),
            ("shared-c", "openai/gpt-shared", None, None),
            ("mode-a", "openai/gpt-4o-mini", None, {"mode": "embedding", "max_input_tokens": 5}),
            ("mode-b", "openai/gpt-4o-mini", None, None),
            ("gpt-4o-mini", "openai/gpt-upstream", None, None),
            ("openai/gpt-shared", "openai/gpt-upstream", None, None),
            ("cfg-id", "openai/gpt-id", None, {"id": "gpt-id-row", "max_input_tokens": 77, "mode": "chat"}),
            ("gpt-id-row", "openai/gpt-upstream", None, None),
            ("cfg-id-catalog", "openai/gpt-id2", None, {"id": "gpt-4.1-mini", "max_input_tokens": 77, "mode": "embedding"}),
            ("gpt-4.1-mini", "openai/gpt-upstream", None, None),
        ],
    ),
    (
        "groups",
        [
            # a group's window is the widest of its deployments'
            ("mixed", "openai/gpt-4o-mini", None, None),
            ("mixed", "anthropic/claude-sonnet-4-5", None, None),
            ("mixed-unknown", "openai/gpt-upstream", None, None),
            ("mixed-unknown", "bedrock/amazon.nova-lite-v1:0", None, None),
            ("same", "openai/gpt-4o", None, {"id": "same-a"}),
            ("same", "openai/gpt-4o", None, {"id": "same-b"}),
            ("mixed-cfg", "openai/gpt-4o", None, {"max_output_tokens": 50}),
            ("mixed-cfg", "anthropic/claude-sonnet-4-5", None, None),
        ],
    ),
    (
        "coercion",
        [
            # a configured window as the router's core reads it, and as the cost map holds it
            ("spaced", "openai/zz1", None, {"max_input_tokens": " 300 "}),
            ("underscored", "openai/zz2", None, {"max_input_tokens": "1_000"}),
            ("signed", "openai/zz3", None, {"max_input_tokens": "+5", "max_output_tokens": "-0"}),
            ("float-string", "openai/zz4", None, {"max_input_tokens": "300.0", "max_output_tokens": "0x10"}),
            ("wide-float", "openai/zz5", None, {"max_input_tokens": 1e20, "max_output_tokens": -1e20}),
            ("unsigned", "openai/zz6", None, {"max_input_tokens": 18446744073709551615, "max_output_tokens": -2.9}),
            ("tabbed", "openai/zz7", None, {"max_input_tokens": "\t7\n"}),
            # a mode of Unicode whitespace is blank, as the router's core trims it
            ("nbsp", "openai/zA", None, {"mode": "\u00a0"}),
            ("nbsp-after", "openai/zA", None, {"mode": "emb"}),
            ("em-space", "openai/zC", None, {"mode": "\u2003"}),
            ("em-space-after", "openai/zC", None, {"mode": "emb"}),
            ("unit-separator", "openai/zD", None, {"mode": "\u001f"}),
            ("unit-separator-after", "openai/zD", None, {"mode": "emb"}),
            ("next-line", "openai/zE", None, {"mode": "\u0085"}),
            ("next-line-after", "openai/zE", None, {"mode": "emb"}),
            ("zero-width", "openai/zF", None, {"mode": "\u200b"}),
            ("zero-width-after", "openai/zF", None, {"mode": "emb"}),
        ],
    ),
]


def corpus():
    names = set()
    for key, row in litellm.model_cost.items():
        names.add(key)
        provider = row.get("litellm_provider")
        if provider not in {"openai", "anthropic", "bedrock", "bedrock_converse", "azure", "typesafe"}:
            continue
        names.add(key.upper())
        names.add(key + "-2099-01-01")
        if "/" not in key:
            names.add(f"{provider}/{key}")
        if provider in {"bedrock", "bedrock_converse"}:
            base = key.split("/")[-1]
            for prefix in ("bedrock/", "bedrock/converse/", "bedrock/invoke/", "bedrock/us.", "bedrock/us-east-1/", "us."):
                names.add(prefix + base)
        if provider == "azure":
            names.add("azure/responses/" + key.removeprefix("azure/"))
    names.update(
        [
            "openai",
            "azure",
            "gpt-upstream",
            "openai/gpt-upstream",
            "anthropic/claude-upstream",
            "azure/gpt-azure-dep",
            "azure/command-r-plus",
            "azure/mistral-large-latest",
            "cohere/command-r",
            "anthropic/claude-2",
            "anthropic/claude-instant-1",
            "ft:gpt-4o-2024-08-06:my-org::abc",
            "ft:gpt-3.5-turbo:my-org:custom:id",
            "openai/ft:gpt-4o-mini-2024-07-18:org:suffix:id",
            "gpt-image-9",
            "*",
            "meta/llama3-405b-instruct-maas",
            "a" * 30 + ":" + "b" * 64,
            "a" * 70 + ":x",
            "huggingface/bigcode/starcoder",
            "fireworks_ai/llama-v3p1-8b-instruct",
            "fireworks_ai/accounts/fireworks/models/llama-v3p1-8b-instruct",
            "bedrock_mantle/us-east-1/openai.gpt-oss-120b",
            "bedrock/arn:aws:bedrock:us-east-1:1:inference-profile/us.anthropic.claude-3-5-haiku-20241022-v1:0",
            "bedrock/us-east-1/anthropic.claude-3-5-haiku-20241022-v1:0",
            "github_copilot/gpt-4o",
            "chatgpt/gpt-5",
            "maritalk/sabia-2",
            "ai21/jamba-1.5-large",
            "ragflow/chat/x",
            "claude-newfamily-5",
            "claude-newfamily-5-1-20990101",
            "anthropic/claude-newfamily-5",
            "bedrock/us.anthropic.claude-newfamily-5-v1:0",
            "anthropic.claude-newfamily-5-v1:0",
            "azure_ai/claude-newfamily-5",
            "vertex_ai/claude-newfamily-5",
            "claude-fable-x",
            "claude-opus-latest",
            "bedrock/claude-opus-latest",
            "gemini-9-flash",
            "gemini/gemini-9-pro-exp",
            "vertex_ai/gemini-3-pro-preview-tts",
            "gpt-9-foo",
            "openai/gpt-9-foo",
            "wandb/some-model",
            "jev-latest",
            "jev-1.0",
            "typesafe/jev-9",
            "GPT-4O",
            "Claude-Sonnet-4-5",
            "together_ai/thinkingmachines/INKLING",
            "sample_spec",
            "lemonade/foo",
            "bytez/foo",
            "amazon_nova/foo",
            "gpt-35-turbo",
            "azure/gpt-41",
            "ada",
        ]
    )
    return sorted(names)


def lookup(model):
    from litellm.utils import is_generalized_model_info

    try:
        info = litellm.get_model_info(model)
    except Exception:
        return [model, False]
    return [
        model,
        True,
        info.get("key"),
        info.get("mode"),
        info.get("max_input_tokens"),
        info.get("max_output_tokens"),
        info.get("litellm_provider"),
        is_generalized_model_info(info),
    ]


def listing(model_list):
    """The /v1/models entries of each model group of model_list, run in this process."""
    from litellm import Router
    from litellm.proxy.utils import create_model_info_response

    deployments = []
    for name, model, params, info in model_list:
        d = {"model_name": name, "litellm_params": {"model": model, "api_key": "sk-x", **(params or {})}}
        if info is not None:
            d["model_info"] = info
        deployments.append(d)
    router = Router(model_list=deployments)
    groups = list(dict.fromkeys(d["model_name"] for d in deployments))
    return [dict(create_model_info_response(model_id=g, provider="openai", llm_router=router)) for g in groups]


if len(sys.argv) > 1 and sys.argv[1] == "--listing":
    json.dump(listing(json.loads(sys.stdin.read())), sys.stdout)
    sys.exit(0)

lookups = [lookup(m) for m in corpus()]
listings = []
for name, model_list in LISTINGS:
    run = subprocess.run(
        [sys.executable, "-I", __file__, "--listing"],
        input=json.dumps(model_list),
        capture_output=True,
        text=True,
        check=True,
    )
    listings.append({"name": name, "model_list": model_list, "data": json.loads(run.stdout)})
json.dump({"lookup": lookups, "listing": listings}, sys.stdout, separators=(",", ":"), sort_keys=True)
print()
