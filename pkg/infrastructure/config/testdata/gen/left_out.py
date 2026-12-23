"""Writes ../left_out.json: which YAML values of each setting of a deployment LiteLLM's proxy serves the
deployment with ("+"), leaves it out for ("-") or does not start with ("!"), and ../../kinds.json: the
settings by the kind of value they take, which config embeds. Run it in LiteLLM's image (it takes some
minutes):

  docker run --rm --network none --user "$(id -u):$(id -g)" -e HOME=/tmp -e LITELLM_LOCAL_MODEL_COST_MAP=True \
    -v "$PWD/pkg/infrastructure/config:/pkg" --entrypoint python <the image of test/compat> -I \
    /pkg/testdata/gen/left_out.py
"""

import asyncio
import collections
import json
import logging
import multiprocessing
import os
import sys
import tempfile

from litellm.proxy.proxy_server import ProxyConfig
from litellm.types.router import LiteLLM_Params, ModelInfo

HERE = os.path.dirname(os.path.abspath(__file__))
VALUES = [
    "~", "text", "''", "' '", "'0'", "'1'", "'5'", "'-5'", "'+5'", "'05'", "' 5 '", "'1_000'", "'1__0'", "'_1'", "'5_'",
    "'5.'", "'.5'", "'5.0'", "'5.00'", "'5.10'", "'1.5'", "'1_0.5_0'", "'1.5_'", "'1e3'", "'1E+3'", "'1e400'", "'0x10'",
    "'0x1p4'", "'inf'", "'-Infinity'", "'nan'", "'true'", "'TRUE'", "' true '", "'on'", "'Off'", "'t'", "'n'", "'YES'",
    "'2024-10-21'", "'99999999999999999999'",
    "5", "0", "1", "-3", "5.0", "0.0", "1.0", "1.5", "1.0e+18", "9.3e+18", "1.0e+20", ".inf", "-.inf", ".nan",
    "9223372036854775807", "18446744073709551615", "yes", "no", "2024-10-21", "2024-10-21T10:11:12Z", "!!binary aGk=",
    "[]", "[a]", "[5]", "[~]", "[!!binary aGk=]", "[2024-10-21]", "[[a]]", "[a, 5]",
    "{}", "{a: b}", "{a: 5}", "{a: '5'}", "{a: 1.5}", "{a: ~}", "{5: a}", "{a: {b: c}}", "{a: [5]}", "{a: {5: b}}",
    "[{}]", "[{a: b}]", "[{a: b}, 5]", "[{5: b}]", "!!set {a}", "!!omap [a: b]",
]
# settings LiteLLM reads that its types do not declare
MORE = {
    "params": ["weight", "order", "cooldown_time", "num_retries", "max_parallel_requests", "extra_headers", "base_model",
               "max_retries", "unknown_setting"],
    "info": ["cooldown_time", "allowed_fails", "allowed_fails_policy", "mode", "rpm", "tpm", "order", "supported_environments",
             "supports_assistant_prefill", "max_input_tokens", "max_output_tokens", "unknown_setting"],
}
# a setting of each kind config checks
KINDS = {
    "text": "params.api_base", "text or number": "params.github_copilot_app_id", "text or texts": "params.organization",
    "id": "info.id", "finite number": "params.input_cost_per_token",
    "number": "params.cache_creation_input_token_cost_above_1hr", "integer": "params.tpm",
    "plain integer": "params.max_retries", "flag": "params.use_litellm_proxy", "set flag": "info.db_model",
    "texts": "params.tags", "mapping": "params.complexity_router_config", "seconds": "params.timeout",
    "seconds by name": "params.timeout_by_service_tier", "mappings": "params.tiered_pricing",
    "mapping by name": "params.search_context_cost_per_query",
}


async def served(section, name, value):
    params = {"model": "openai/x", "api_key": "k"}
    lines = ["model_list:", "- model_name: m", "  litellm_params:"]
    if section == "params":
        params.pop(name, None)
        lines.append(f"    {name}: {value}")
    lines += [f"    {k}: {v}" for k, v in params.items()]
    if section == "info":
        lines += ["  model_info:", f"    {name}: {value}"]
    with tempfile.TemporaryDirectory() as d:
        path = os.path.join(d, "config.yaml")
        with open(path, "w") as f:
            f.write("\n".join(lines) + "\n")
        try:
            router, _, _ = await ProxyConfig().load_config(router=None, config_file_path=path)
        except BaseException:
            return "!"
        return "+" if router.model_list else "-"


def pattern(setting):
    section, name = setting

    async def values():
        return "".join([await served(section, name, v) for v in VALUES])

    return asyncio.run(values())


def main():
    names = {"params": [n for n in LiteLLM_Params.model_fields if n != "model"] + MORE["params"],
             "info": list(ModelInfo.model_fields) + MORE["info"]}
    names = {section: list(dict.fromkeys(settings)) for section, settings in names.items()}
    settings = [(section, name) for section in names for name in names[section]]
    with multiprocessing.get_context("fork").Pool(4) as pool:
        found = {f"{section}.{name}": p for (section, name), p in zip(settings, pool.map(pattern, settings))}
    out = {}
    for section in names:
        patterns = collections.defaultdict(list)
        for name in names[section]:
            patterns[found[f"{section}.{name}"]].append(name)
        out[section] = {p: sorted(n) for p, n in sorted(patterns.items())}
    with open(os.path.join(HERE, "..", "left_out.json"), "w") as f:
        json.dump({"values": VALUES, **out}, f, indent=1)
        f.write("\n")
    kinds = {}
    for kind, setting in KINDS.items():
        kinds[kind] = {s: out[s].get(found[setting], []) for s in names if found[setting] in out[s]}
    with open(os.path.join(HERE, "..", "..", "kinds.json"), "w") as f:
        json.dump(kinds, f, indent=1)
        f.write("\n")


logging.disable(logging.CRITICAL)
sys.stdout = open(os.devnull, "w")
main()
