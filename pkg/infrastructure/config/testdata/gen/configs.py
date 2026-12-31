r"""Writes testdata/configs.json: how LiteLLM's proxy reads config files.

includes are directories of files, with the config LiteLLM makes of main.yaml and what it includes
(ProxyConfig._get_config_from_file). deployments are model_list entries whose values YAML 1.1 reads as another
type than they look, with the name and id the router (ProxyConfig.load_config) serves the deployment under; null
is one it does not serve: load_config fails, or leaves the deployment out. settings are configs with values and
keys of the types only YAML has: read is whether load_config takes them. numbers are the settings the router keeps
as written and reads as numbers: what it makes of each value, as far as it is not what it has without the setting;
null where it does not start (an infinity or nan is a string: the router's core has no number for it).

Run it inside the pinned LiteLLM image, from the repository root:

    docker run --rm --network none --user "$(id -u):$(id -g)" -e HOME=/tmp -e LITELLM_LOCAL_MODEL_COST_MAP=True \
      -e LITELLM_LOG=CRITICAL -v "$PWD/pkg/infrastructure/config:/pkg" --entrypoint python \
      ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
      -I /pkg/testdata/gen/configs.py
"""

import asyncio
import json
import os
import resource
import tempfile

import litellm
from litellm.proxy.proxy_server import ProxyConfig

INCLUDES = {
    "lists are extended": {"main.yaml": "include: [a.yaml, b.yaml]\nlist: [1]\n", "a.yaml": "list: [2]\n", "b.yaml": "list: [3]\nother: [4]\n"},
    "other values are replaced": {
        "main.yaml": "include: [a.yaml]\nmap: {x: 1, y: 2}\ntext: main\nlist: [1]\nempty:\n",
        "a.yaml": "map: {z: 3}\ntext: a\nlist: none\nempty: [1]\n",
    },
    "a null replaces": {"main.yaml": "include: [a.yaml]\nlist: [1]\n", "a.yaml": "list:\n"},
    "nested, breadth first": {
        "main.yaml": "include: [d/a.yaml, b.yaml]\nlist: [main]\nt: main\n",
        "d/a.yaml": "include: [c.yaml]\nlist: [a]\nt: a\n", "d/c.yaml": "list: [c]\nt: c\n", "b.yaml": "list: [b]\nt: b\n",
    },
    "next to the root config": {"main.yaml": "include: [d/a.yaml]\n", "d/a.yaml": "include: [c.yaml]\n", "c.yaml": "list: [root]\n"},
    "next to both": {"main.yaml": "include: [d/a.yaml]\n", "d/a.yaml": "include: [c.yaml]\n", "c.yaml": "list: [root]\n", "d/c.yaml": "list: [near]\n"},
    "once": {"main.yaml": "include: [a.yaml, ./a.yaml, d/../a.yaml, main.yaml]\nlist: [1]\n", "a.yaml": "include: [main.yaml, a.yaml]\nlist: [2]\n"},
    "an empty file": {"main.yaml": "include: [a.yaml]\nlist: [1]\n", "a.yaml": "# nothing\n"},
    "a list": {"main.yaml": "include: [a.yaml]\n", "a.yaml": "- 1\n"},
    "a text": {"main.yaml": "include: [a.yaml]\n", "a.yaml": "text\n"},
    "a missing file": {"main.yaml": "include: [a.yaml]\n"},
    "a broken file": {"main.yaml": "include: [a.yaml]\n", "a.yaml": "a: [\n"},
    "a number for a key": {"main.yaml": "include: [a.yaml]\n", "a.yaml": "1: a\n"},
    "none": {"main.yaml": "include: []\nlist: [1]\n"},
    "a string": {"main.yaml": "include: a.yaml\n", "a.yaml": "list: [1]\n"},
    "null": {"main.yaml": "include:\nlist: [1]\n"},
    "a number": {"main.yaml": "include: [1]\n"},
    "a string in a nested one": {"main.yaml": "include: [a.yaml]\n", "a.yaml": "include: b.yaml\n", "b.yaml": "list: [1]\n"},
    "a subdirectory of the include": {"main.yaml": "include: [d]\n", "d/a.yaml": "list: [1]\n"},
    "anchors of its own": {"main.yaml": "include: [a.yaml]\nx: &x 1\n", "a.yaml": "x: &x 2\ny: *x\n"},
    "an anchor of another": {"main.yaml": "include: [a.yaml]\nx: &x 1\n", "a.yaml": "y: *x\n"},
    "an empty config": {"main.yaml": ""},
    "a null config": {"main.yaml": "---\n"},
    "a config without settings": {"main.yaml": "{}\n"},
}

# model_name, litellm_params, model_info
DEPLOYMENTS = [
    *((name, "", "") for name in ("gpt", "'010'", "010", "4.10", "1e3", "1_000", "1:30", "on", "No", "'on'", "2024-10-21", "2024-10-21-preview", ".5")),
    *(("m", p, "") for p in ("api_key: 12345", "api_key: 1e3", "api_key: 0123", "api_key: yes", "api_key: 2024-10-21", "api_key: ~", "api_key:", "api_key: '12345'",
                             "api_version: 2024-10-21", "api_version: '2024-10-21'", "api_version: 2024-10-21-preview", "api_version: 1.0",
                             "aws_region_name: no", "timeout: 1:30", "timeout: yes", "timeout: '30'",
                             "rpm: 1_000", "rpm: 010", "rpm: yes", "rpm: '5'", "drop_params: on", "drop_params: 'off'", "input_cost_per_token: 1e-6")),
    *(("m", "", i) for i in ("id: 010", "id: '010'", "id: yes", "id: 1.50", "id: 2024-10-21", "id: 1e3", "base_model: 5", "base_model: gpt-4o", "base_model: on")),
]

MODEL = "model_list:\n- model_name: m\n  litellm_params: {model: openai/x, api_key: k%s}\n%s"
VALUES = ("2024-10-21", "2024-10-21T10:11:12+09:00", "!!set {a, b}", "!!set {1, 2}", "!!set {2024-10-21}", "!!binary aGk=", "!!omap [a: 1]", "!!pairs [a: 1]", "!!omap []", ".inf",
          "123456789012345678901234567890", "{1: a}", "{2.5: a}", "{~: a}", "{yes: a}", "{2024-10-21: a}", "{!!binary aGk= : a}", "{a: {b: {1: c}}}", "[{1: a}]", "[2024-10-21]", "[[~, 1, a, 1.5]]", "0o17",
          "{a: !!binary aGk= }", "[!!binary aGk= ]")
SETTINGS = [
    *(MODEL % ("", f"{section}: {{something: {v}}}\n") for section in ("litellm_settings", "general_settings", "router_settings") for v in VALUES),
    *(MODEL % ("", f"something: {v}\n") for v in VALUES),
    *(MODEL % ("", f"  model_info: {{something: {v}}}\n") for v in VALUES),
    *(MODEL % (f", something: {v}", "") for v in VALUES),
    *(MODEL % ("", text) for text in (
        "1: a\n", "1.5: a\n", "on: a\n", "~: a\n", "2024-10-21: a\n", "!!binary aGk= : a\n", "=: a\n", "'1': a\n",
        "litellm_settings: {1: a}\n", "general_settings: {yes: a}\n", "router_settings: {~: a}\n", "general_settings: {!!binary aGk= : a}\n", "  model_info: {1: a}\n", "  model_info: {!!binary aGk= : a}\n")),
    MODEL % (", 1: a", ""), MODEL % (", ~: a", ""), MODEL % (", !!binary aGk= : a", ""),
]

NUMBERS = {
    **{f"{section}.{name}": f"{section}: {{{name}: %s}}\n" for name in ("num_retries", "max_fallbacks", "allowed_fails") for section in ("router_settings", "litellm_settings")},
    "both allowed_fails": "router_settings: {allowed_fails: %s}\nlitellm_settings: {allowed_fails: '7'}\n",
    "router_settings.cooldown_time": "router_settings: {cooldown_time: %s}\n",
    "router_settings.retry_after": "router_settings: {retry_after: %s}\n",
    "retry_policy": "router_settings: {retry_policy: {TimeoutErrorRetries: %s}}\n",
    "model_group_retry_policy": "router_settings: {model_group_retry_policy: {m: {TimeoutErrorRetries: %s}}}\n",
    "allowed_fails_policy": "router_settings: {allowed_fails_policy: {TimeoutErrorAllowedFails: %s}}\n",
    **{f"{strategy} {name}": f"router_settings: {{routing_strategy: {strategy}, routing_strategy_args: {{{name}: %s}}}}\n"
       for strategy, names in {"latency-based-routing": ("ttl", "lowest_latency_buffer", "max_latency_list_size", "ttft_percentile"),
                               "usage-based-routing-v2": ("ttl",), "simple-shuffle": ("ttl",)}.items() for name in names},
}
NUMBER_VALUES = ("3", "3e0", "5e-1", "'5e-1'", "'3'", "' 3 '", "3.0", "'3.0'", "'3.'", "'3.00'", "'+3'", "'03'", "2.5", "'2.5'", "25e-1", "yes", "no", "'yes'", "'x'", "''", "-1", "'-1'",
                 "0", "'0'", "0e0", "'1_0'", "'1__0'", "'_1'", "0x10", "'0x10'", ".inf", "-.inf", ".nan", "'inf'", "'nan'", "~", "[1]", "{a: 1}", "2024-10-21", "!!binary NQ==", "99999999999", "1e30")
PROCESS = {name: getattr(litellm, name) for name in ("num_retries", "max_fallbacks", "allowed_fails")}


def write(directory, files):
    for name, text in files.items():
        path = os.path.join(directory, name)
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w", encoding="utf-8") as f:
            f.write(text)
    return os.path.join(directory, "main.yaml")


async def merged(files):
    with tempfile.TemporaryDirectory() as directory:
        try:
            return await ProxyConfig()._get_config_from_file(write(directory, files))
        except Exception:
            return None


async def served(name, params, info):
    text = f"model_list:\n  - model_name: {name}\n    litellm_params:\n      model: openai/gpt-4o\n"
    if "api_key" not in params:
        text += "      api_key: k\n"
    if params:
        text += f"      {params}\n"
    if info:
        text += f"    model_info:\n      {info}\n"
    with tempfile.TemporaryDirectory() as directory:
        try:
            router, _, _ = await ProxyConfig().load_config(router=None, config_file_path=write(directory, {"main.yaml": text}))
        except Exception:
            return {"config": text, "served": None}
    out = [{"name": d["model_name"], **({"id": d["model_info"]["id"]} if info.startswith("id") else {})} for d in router.model_list]
    return {"config": text, "served": out[0] if out else None}


async def read(text):
    with tempfile.TemporaryDirectory() as directory:
        try:
            await ProxyConfig().load_config(router=None, config_file_path=write(directory, {"main.yaml": text}))
        except Exception:
            return {"config": text, "read": False}
    return {"config": text, "read": True}


async def numbers(text):
    for name, value in PROCESS.items():
        setattr(litellm, name, value)
    with tempfile.TemporaryDirectory() as directory:
        try:
            router, _, _ = await ProxyConfig().load_config(router=None, config_file_path=write(directory, {"main.yaml": MODEL % ("", text)}))
            settings = next(v for v in vars(router).values() if hasattr(v, "_resolved"))._resolved
            documents = {**settings.dynamic_document(1, []), **settings.static_document([])}
        except OSError:
            raise
        except Exception:
            return None
    names = ("num_retries", "max_fallbacks", "allowed_fails", "allowed_fails_is_default", "cooldown_time", "retry_after", "retry_policy", "model_group_retry_policy", "allowed_fails_policy")
    out = {name: documents.get(name) for name in names}
    logger = getattr(router, "lowestlatency_logger", None) or getattr(router, "lowesttpm_logger_v2", None)
    if logger is not None:
        out["args"] = logger.routing_args.model_dump(exclude_none=True)
    return json.loads(json.dumps(out, default=lambda v: v.model_dump(exclude_none=True)), parse_constant=str)


async def read_numbers(name, text):
    without = await numbers("")
    values = {}
    for value in NUMBER_VALUES:
        got = await numbers(text % value)
        values[value] = got and {k: v for k, v in got.items() if v != without.get(k)}
    return {"setting": name, "config": MODEL % ("", text), "values": values}


async def main():
    # each router keeps its clients open
    resource.setrlimit(resource.RLIMIT_NOFILE, (resource.getrlimit(resource.RLIMIT_NOFILE)[1],) * 2)
    out = {
        "includes": [{"name": name, "files": files, "config": await merged(files)} for name, files in INCLUDES.items()],
        "settings": [await read(text) for text in SETTINGS],
        "deployments": [await served(*d) for d in DEPLOYMENTS],
        "numbers": [await read_numbers(name, text) for name, text in NUMBERS.items()],
    }
    with open("/pkg/testdata/configs.json", "w", encoding="utf-8") as f:
        f.write("{" + ",\n".join(f'"{k}": [\n' + ",\n".join(json.dumps(c) for c in v) + "\n]" for k, v in out.items()) + "}\n")

    # the routers' clients would keep it waiting
    os._exit(0)


asyncio.run(main())
