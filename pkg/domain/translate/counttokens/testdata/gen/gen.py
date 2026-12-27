"""Golden generator for pkg/domain/translate/counttokens and pkg/domain/tokens.

Runs inside LiteLLM's official container image only, offline:

    docker run --rm --network none -v "$PWD/testdata/gen:/gen:ro" --entrypoint python \
        ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
        /gen/gen.py >testdata/golden.json

options are what messages_count_options makes of the count options of a model, estimates what the proxy's
/v1/messages/count_tokens route answers for a model it has no deployment of.
"""

import json
import os
import sys

os.environ["LITELLM_LOCAL_MODEL_COST_MAP"] = "True"
os.environ["LITELLM_LOG"] = "CRITICAL"

import litellm  # noqa: E402

OPTION_MODELS = [
    "claude-sonnet-4-5", "claude-haiku-4-5-20251001", "claude-opus-4-5", "claude-opus-4-6", "claude-sonnet-4-6",
    "claude-opus-4-7", "claude-opus-4-8", "claude-sonnet-5", "claude-opus-5-5", "claude-fable-5", "claude-haiku-5-5",
    "claude-3-haiku-20240307", "claude-3-7-sonnet-20250219", "claude-sonnet-4-20250514", "claude-opus-9-1", "my-model",
    "claude-opus-latest", "claude-mythos-6",
]
OPTIONS = [
    {"output_config": {"effort": "low"}},
    {"output_config": {"effort": "max", "format": {"type": "json_schema", "schema": {}}}},
    {"output_config": {"format": {"type": "json_schema", "schema": {}}}},
    {"output_config": {"effort": "xhigh"}, "thinking": {"type": "adaptive", "display": "updates"}},
    {"output_config": {"effort": "nope"}},
    {"output_config": {"effort": None}},
    {"output_config": "low"},
    {"thinking": {"type": "adaptive"}, "tool_choice": {"type": "any"}},
    {"thinking": {"type": "adaptive"}, "output_config": {"effort": "none"}},
    {"thinking": {"type": "disabled"}},
    {"thinking": {"type": "enabled", "budget_tokens": 1024}},
    {"thinking": {"type": "enabled", "budget_tokens": 9000.7, "display": "updates", "block_binding": {"a": 1}, "x": 1}},
    {"thinking": {"type": "enabled", "budget_tokens": " 5000 ", "display": "omitted"}, "output_config": {"effort": "low"}},
    {"thinking": {"type": "enabled", "budget_tokens": True}},
    {"thinking": {"type": "enabled"}},
    {"thinking": None, "tool_choice": None, "output_config": None},
    {"thinking": "adaptive", "tool_choice": "auto"},
]
DROPPED = [o for o in OPTIONS if isinstance(o.get("thinking"), dict)]


def options():
    from litellm.llms.anthropic.count_tokens.transformation import ChatCountTranslationError, messages_count_options
    from litellm.llms.anthropic.messages.native.transformation import AnthropicMessagesConfig

    for model in OPTION_MODELS:
        for drop, cases in ((False, OPTIONS), (True, DROPPED)):
            for opts in cases:
                got = messages_count_options(
                    AnthropicMessagesConfig(), model, [{"role": "user", "content": "hi"}], json.loads(json.dumps(opts)),
                    {"drop_params": drop})
                out = {"model": model, "options": opts}
                if drop:
                    out["drop"] = True
                if isinstance(got, ChatCountTranslationError):
                    out["error"] = got.message
                else:
                    out["want"] = dict(got)
                yield out


HI = [{"role": "user", "content": "hi there"}]
JA = [{"role": "user", "content": "こんにちは、世界"}]
BILLING = "x-anthropic-billing-header: cc_version=2.1.0; cc_entrypoint=cli;"
TOOL = {"name": "get_weather", "description": "Weather of a city", "input_schema": {
    "type": "object", "properties": {"city": {"type": "string", "description": "the city"}, "n": {"type": "integer"}},
    "required": ["city"]}}
NESTED = {"name": "nested", "strict": True, "extra": {"a": 1}, "input_schema": {"type": "object", "properties": {
    "o": {"type": "object", "required": ["a"], "properties": {
        "a": {"type": "array", "items": {"type": "string", "enum": ["x", "y"]}}, "b": {"type": "number", "enum": [1, 2.5]},
        "c": {"type": ["string", "null"]}, "d": True, "e": {"type": "boolean", "description": "d"}, "f": {"type": "null"}}},
    "z": {"enum": ["q"]}}, "required": "o"}}
LONG = {"name": "long", "description": "zeta first " * 20, "input_schema": {"type": "object", "properties": {
    name: {"type": "string", "description": f"The {name} parameter, which is number {i} of the tool's {name}s."}
    for i, name in enumerate(["zulu", "yankee", "alpha", "x_ray", "bravo", "whiskey", "charlie", "victor", "delta",
                              "uniform", "echo", "tango", "foxtrot", "sierra", "golf", "romeo", "hotel", "quebec"])}}}
PNG = "iVBORw0KGgoAAAANSUhEUgAABAAAAAQACAYAAAB/HSuDAAAA"
USE = {"type": "tool_use", "id": "t1", "name": "n", "input": {"b": 1, "a": "x y", "c": [1, None, True, 1.5]}}

ESTIMATE_MODELS = [
    "nope", "claude-nope", "claude-opus-4-8-custom", "anthropic/claude-foo", "gemini-3-pro", "command-x", "my/kimi-k3",
    "gpt-4", "openai/gpt-4", "gpt-35-turbo", "gpt-nope", "text-embedding-3-small",
    "gpt-4o", "openai/gpt-4o-mini", "my/gpt-5.9", "gpt-6.2-foo", "o1", "o3-mini", "o9.1", "x/gpt-audio", "azure/gpt-audio",
    "gpt-sol-latest", "x/codex-mini", "ft:gpt-4o:org::id", "gpt-4.1-foo",
    # models counted with another tokenizer, or with tokens of their own added
    "claude-opus-4-8", "claude-haiku-4-5-20251001", "claude-fable-latest", "deepseek-chat", "x/deepseek-v3.2",
    "llama-3-8b", "replicate/openai/gpt-4o", "moonshotai.kimi-k3", "xai/grok-4.3",
]


def requests():
    for model in ESTIMATE_MODELS:
        yield {"model": model, "messages": JA}

    def req(messages=HI, model="nope", **fields):
        return {"model": model, "messages": messages, **fields}

    def turn(*blocks):
        return [{"role": "user", "content": "hi"}, {"role": "assistant", "content": list(blocks)}, {"role": "user", "content": "go"}]

    def user(*blocks):
        return [{"role": "user", "content": list(blocks)}]

    # system
    yield req(system="be brief")
    yield req(system=[{"type": "text", "text": "be"}, {"type": "text", "text": "brief"}])
    yield req(system="")
    yield req(system={"a": 1})
    yield req(system=[{"type": "image"}])
    yield req(system=[{"type": "text"}])
    yield req(system=[{"type": "text", "text": 5}])
    yield req(system=BILLING + "\nBe nice")
    yield req(system=BILLING)
    for model in ("nope", "claude-nope", "gpt-4o", "gpt-4", "anthropic/claude-foo", "us.anthropic.claude-haiku-4-5-20251001-v1:0"):
        yield req(model=model, system=[{"type": "text", "text": BILLING}, {"type": "text", "text": "Be nice"}])
    yield req([{"role": "system", "content": "s1"}, *HI], tools=[TOOL])
    # tools
    for model in ("nope", "gpt-4o", "gemini-x", "qwen3.5-9b", "grok-4.1-fast"):
        yield req(model=model, tools=[TOOL], tool_choice={"type": "none"})
    for choice in ({"type": "tool", "name": "get_weather"}, {"type": "auto"}, {"type": "any"}, "required", "none",
                   {"type": "function", "function": {"name": "get_weather"}}, 5):
        yield req(tools=[TOOL], tool_choice=choice)
    yield req(tool_choice={"type": "none"})
    yield req(tools=[])
    yield req(tools=[NESTED])
    yield req(tools=[LONG, TOOL, NESTED], system="s")
    yield req(tools=[{"input_schema": {}}])
    yield req(tools=[{"type": "web_search_20250305", "name": "web_search", "max_uses": 2}])
    yield req(tools=[{"type": "function", "function": {"name": "f", "description": "d", "parameters": {
        "type": "object", "properties": {"a": {"type": "string"}}}}}])
    yield req(tools=[{"function_declarations": [{"name": "g", "parameters": {}}, 1]}, {"name": 5, "description": 1.0}])
    # messages
    yield req(turn(USE))
    yield req(turn({**USE, "input": {"zeta": "q" * 700, "alpha": ["w w"] * 200, "mid": {"b": "it's", "a": 1e20}}}))
    yield req([*turn(USE)[:2], *user({"type": "tool_result", "tool_use_id": "t1", "content": [{"type": "text", "text": "res"}]})])
    yield req([*turn(USE)[:2], *user({"type": "tool_result", "tool_use_id": "t1", "content": [{"type": "foo"}]})])
    yield req(turn({"type": "thinking", "thinking": "hmm ok", "signature": "s"}, {"type": "text", "text": "a"}))
    yield req(turn({"type": "thinking", "thinking": ""}, {"type": "text", "text": "a"}))
    yield req(turn({"type": "compaction", "content": "the summary"}, {"type": "text", "text": "a"}), system="s")
    yield req(turn({"type": "compaction", "content": "the summary"}, {"type": "text", "text": "a"}), model="anthropic/claude-foo")
    for model in ("gpt-4o", "openai/gpt-4", "x/y", "claude-nope"):
        yield req(turn({"type": "compaction", "content": "the summary"}, {"type": "text", "text": "a"}), model=model,
                  system=BILLING + "\nBe nice")
        yield req(turn({"type": "compaction", "content": "the summary"}), model=model)
    yield req(turn({"type": "mcp_tool_result", "content": [{"type": "foo"}]}))
    yield req(turn({"type": "tool_addition", "tool": {"type": "tool_definition", "definition": TOOL}}))
    yield req(turn({"type": "tool_addition", "tool": {"type": "other"}}))
    yield req(turn({"type": "tool_addition"}))
    yield req(user({"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": PNG}}))
    yield req(user({"type": "image", "source": {"type": "url", "url": "https://x.invalid/a.png"}}))
    yield req(user({"type": "image_url", "image_url": {"url": "https://x.invalid/a.png", "detail": "high"}}))
    yield req(user({"type": "document", "source": {"type": "base64", "media_type": "application/pdf", "data": "JVBERi0="}}))
    yield req(user({"type": "document", "source": {"type": "url", "url": "https://x.invalid/a.pdf"}}))
    yield req(user({"type": "document", "title": "T", "source": {"type": "text", "media_type": "text/plain", "data": "abc def"}}))
    yield req(user({"type": "foo"}))
    yield req(user({"text": "foo"}))
    yield req(user(5))
    yield req(user({"type": "image"}))
    yield req(user({"type": "text", "text": 5}))
    yield req(user({"type": "text", "text": ""}))
    yield req([{"content": "hi"}])
    yield req([{"role": "user"}])
    yield req([{"role": "user", "content": None}])
    yield req([{"role": "user", "content": {"a": 1}}])
    yield req([{"role": "user", "content": "hi", "name": "bob", "extra": "some text", "cache_control": {"type": "ephemeral"}}])
    yield req([*HI, {"role": "assistant", "content": None, "tool_calls": [{"function": {"name": "f", "arguments": "{\"a\":1}"}}]}])
    yield req([*HI, {"role": "assistant", "content": None, "tool_calls": [{"id": "x"}]}])
    yield req([*HI, {"role": "assistant", "content": None, "function_call": {"name": "f", "arguments": "{\"a\":1}"}}])
    yield req([{"role": "user", "content": "hi", "provider_specific_fields": {"compaction_blocks": [
        {"type": "compaction", "content": "cc"}, {"type": "other", "content": "dd"}]}}])
    yield req([{"role": "user", "content": "<|endoftext|> <|fim_prefix|>"}])
    yield req([{"role": "user", "content": "こんにちは、世界" * 400}])
    # other fields
    for edits in ({"edits": []}, {"edits": [{"type": "clear_thinking_20251015", "keep": "all"}]},
                  {"edits": [{"type": "clear_tool_uses_20250919"}]}, {"edits": [{"type": "compact_20260112"}]}, [{"type": "compaction", "compact_threshold": 200000}], "x"):
        yield req(context_management=edits)
    yield req(thinking={"type": "adaptive"}, output_config={"effort": "low"})
    # fields checked before the model is routed
    yield req(tools="x")
    yield req(tools=["x"])
    yield req("hi", tools="x")
    yield req(model=5, tools="x")
    yield req(model=["a"])
    yield req(model=None)
    yield req(model="")
    yield {"messages": HI}
    yield {}


def estimates():
    from fastapi.testclient import TestClient

    from litellm.proxy import proxy_server
    from litellm.proxy._types import UserAPIKeyAuth
    from litellm.proxy.auth.user_api_key_auth import user_api_key_auth

    proxy_server.llm_router = litellm.Router(model_list=[
        {"model_name": "configured", "litellm_params": {"model": "anthropic/claude-sonnet-4-5", "api_key": "k"}}])
    proxy_server.app.dependency_overrides[user_api_key_auth] = lambda: UserAPIKeyAuth(api_key="k")
    client = TestClient(proxy_server.app, raise_server_exceptions=False)
    for body in requests():
        r = client.post("/v1/messages/count_tokens", json=body)
        yield {"request": body, "status": r.status_code, "answer": r.json()}


def lines(items):
    return "[\n" + ",\n".join(json.dumps(i, ensure_ascii=False) for i in items) + "\n]"


if __name__ == "__main__":
    out = '{"options": ' + lines(options()) + ',\n"estimates": ' + lines(estimates()) + "}\n"
    sys.stdout.write(out)
