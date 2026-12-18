"""Writes testdata/golden.json: the response_cost LiteLLM computes for each case, by its own completion_cost
called as its logging does for a /v1/responses or /v1/messages call (the response, the deployment's model and
provider, the request's parameters, the data residency of its api_base and its region), with the cost breakdown
it logs (cost_breakdown) and the x-litellm-response-cost* headers its proxy sends for it (cost_headers), under
the litellm_settings cost_discount_config and cost_margin_config of the case.

LiteLLM v1.113.0 (the version test/compat pins) prices tokens in its Rust core, so it is built from a clone of
its repository (Rust and uv are needed), then run offline from the repository root:

    git clone --depth 1 --branch v1.113.0 https://github.com/BerriAI/litellm.git /tmp/litellm
    uv venv --python 3.13 /tmp/litellm-venv && VIRTUAL_ENV=/tmp/litellm-venv uv pip install /tmp/litellm
    LITELLM_LOCAL_MODEL_COST_MAP=True /tmp/litellm-venv/bin/python -I pkg/domain/cost/testdata/gen/golden.py \
        > pkg/domain/cost/testdata/golden.json
"""

import json
import sys

import datetime

import litellm
from litellm.litellm_core_utils.litellm_logging import Logging
from litellm.llms.openai.data_residency import infer_openai_data_residency
from litellm.proxy.common_request_processing import cost_headers
from litellm.types.llms.openai import ResponsesAPIResponse

CASES = []


def case(name, api, provider, model, response, request=None, api_base=None, region=None, discount=None, margin=None):
    CASES.append(
        {
            "name": name,
            "api": api,
            "provider": provider,
            "model": model,
            "request": request or {},
            "response": response,
            "api_base": api_base,
            "region": region,
            "cost_discount_config": discount or {},
            "cost_margin_config": margin or {},
        }
    )


def messages(model, usage, content=None, **extra):
    body = {
        "id": "msg_1",
        "type": "message",
        "role": "assistant",
        "model": model,
        "content": content or [{"type": "text", "text": "hi"}],
        "stop_reason": "end_turn",
        "stop_sequence": None,
        "usage": usage,
    }
    body.update(extra)
    return body


def responses(model, usage, output=None, **extra):
    body = {
        "id": "resp_1",
        "object": "response",
        "created_at": 1700000000,
        "status": "completed",
        "model": model,
        "output": output
        or [
            {
                "type": "message",
                "id": "msg_1",
                "status": "completed",
                "role": "assistant",
                "content": [{"type": "output_text", "text": "hi", "annotations": []}],
            }
        ],
        "parallel_tool_calls": True,
        "tool_choice": "auto",
        "tools": [],
        "usage": usage,
    }
    body.update(extra)
    return body


def anthropic_usage(inp, out, read=0, write=0, **extra):
    u = {"input_tokens": inp, "output_tokens": out, "cache_read_input_tokens": read, "cache_creation_input_tokens": write}
    u.update(extra)
    return u


def responses_usage(inp, out, cached=0, reasoning=0, **extra):
    u = {
        "input_tokens": inp,
        "input_tokens_details": {"cached_tokens": cached},
        "output_tokens": out,
        "output_tokens_details": {"reasoning_tokens": reasoning},
        "total_tokens": inp + out,
    }
    u.update(extra)
    return u


# --- the Messages API on Anthropic
for model in ["claude-sonnet-4-5", "claude-sonnet-4-5-20250929", "claude-opus-4-6", "claude-haiku-4-5", "claude-3-5-haiku-20241022",
              "claude-opus-4-8", "claude-sonnet-4-6", "claude-fable-5-2"]:
    case(f"anthropic/{model}/plain", "messages", "anthropic", model, messages(model, anthropic_usage(1234, 567)))
    case(f"anthropic/{model}/cache", "messages", "anthropic", model,
         messages(model, anthropic_usage(100, 2000, read=50000, write=3000)))
    case(f"anthropic/{model}/cache-lifetimes", "messages", "anthropic", model,
         messages(model, anthropic_usage(10, 20, read=7, write=3000,
                                         cache_creation={"ephemeral_5m_input_tokens": 1000, "ephemeral_1h_input_tokens": 1500})))
    case(f"anthropic/{model}/over-200k", "messages", "anthropic", model,
         messages(model, anthropic_usage(150000, 1000, read=60000, write=10000)))
case("anthropic/response-names-dated-model", "messages", "anthropic", "claude-sonnet-4-5",
     messages("claude-sonnet-4-5-20250929", anthropic_usage(100, 200)))
case("anthropic/unknown-response-model", "messages", "anthropic", "claude-sonnet-4-5",
     messages("my-claude", anthropic_usage(100, 200)))
case("anthropic/only-cache", "messages", "anthropic", "claude-sonnet-4-5",
     messages("claude-sonnet-4-5", anthropic_usage(0, 5, read=100, write=10)))
case("anthropic/thinking-tokens", "messages", "anthropic", "claude-opus-4-6",
     messages("claude-opus-4-6", anthropic_usage(100, 900, output_tokens_details={"thinking_tokens": 400})))
case("anthropic/fast", "messages", "anthropic", "claude-opus-4-8",
     messages("claude-opus-4-8", anthropic_usage(1000, 1000, speed="fast")))
case("anthropic/geo-us", "messages", "anthropic", "claude-opus-4-6",
     messages("claude-opus-4-6", anthropic_usage(1000, 1000, inference_geo="us")))
case("anthropic/fast-geo-us", "messages", "anthropic", "claude-opus-4-8",
     messages("claude-opus-4-8", anthropic_usage(1000, 1000, speed="fast", inference_geo="us")))
case("anthropic/geo-global", "messages", "anthropic", "claude-opus-4-6",
     messages("claude-opus-4-6", anthropic_usage(1000, 1000, inference_geo="global")))
case("anthropic/web-search", "messages", "anthropic", "claude-sonnet-4-5",
     messages("claude-sonnet-4-5", anthropic_usage(1000, 300, server_tool_use={"web_search_requests": 3})))
case("anthropic/service-tier-priority", "messages", "anthropic", "claude-sonnet-4-5",
     messages("claude-sonnet-4-5", anthropic_usage(1000, 300, service_tier="priority")))
case("anthropic/service-tier-standard", "messages", "anthropic", "claude-sonnet-4-5",
     messages("claude-sonnet-4-5", anthropic_usage(1000, 300, service_tier="standard")), request={"service_tier": "priority"})
case("anthropic/iterations", "messages", "anthropic", "claude-opus-4-6",
     messages("claude-opus-4-6", anthropic_usage(5, 6, iterations=[
         {"type": "compaction", "input_tokens": 1000, "output_tokens": 200, "cache_read_input_tokens": 300, "cache_creation_input_tokens": 0},
         {"type": "message", "input_tokens": 400, "output_tokens": 50, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 600,
          "cache_creation": {"ephemeral_5m_input_tokens": 100, "ephemeral_1h_input_tokens": 200}},
     ])))
case("anthropic/no-usage-counts", "messages", "anthropic", "claude-sonnet-4-5",
     messages("claude-sonnet-4-5", {"input_tokens": 10, "output_tokens": 3, "cache_read_input_tokens": None, "cache_creation_input_tokens": None}))

# --- the Messages API on Bedrock (InvokeModel, Converse)
for model in ["us.anthropic.claude-sonnet-4-5-20250929-v1:0", "anthropic.claude-sonnet-4-5-20250929-v1:0",
              "global.anthropic.claude-sonnet-4-5-20250929-v1:0", "anthropic.claude-3-haiku-20240307-v1:0",
              "us.anthropic.claude-haiku-4-5-20251001-v1:0", "amazon.nova-pro-v1:0", "us.amazon.nova-pro-v1:0",
              "invoke/us.anthropic.claude-sonnet-4-5-20250929-v1:0", "converse/amazon.nova-pro-v1:0",
              "us-west-2/anthropic.claude-3-haiku-20240307-v1:0", "anthropic.claude-opus-4-6-v1"]:
    case(f"bedrock/{model}/plain", "messages", "bedrock", model, messages(model, anthropic_usage(1234, 567)))
    case(f"bedrock/{model}/cache", "messages", "bedrock", model,
         messages(model, anthropic_usage(100, 2000, read=50000, write=3000)))
    case(f"bedrock/{model}/over-200k", "messages", "bedrock", model,
         messages(model, anthropic_usage(150000, 1000, read=60000, write=10000,
                                         cache_creation={"ephemeral_5m_input_tokens": 4000, "ephemeral_1h_input_tokens": 6000})))
case("bedrock/response-names-claude", "messages", "bedrock", "us.anthropic.claude-sonnet-4-5-20250929-v1:0",
     messages("claude-sonnet-4-5-20250929", anthropic_usage(100, 200)))
case("bedrock/geo-us", "messages", "bedrock", "anthropic.claude-opus-4-6-v1",
     messages("anthropic.claude-opus-4-6-v1", anthropic_usage(1000, 1000, inference_geo="us", speed="fast")))

# --- the Responses API on OpenAI
for model in ["gpt-4o", "gpt-4o-mini", "gpt-4.1", "gpt-5", "gpt-5-mini", "gpt-5.4", "gpt-5.5", "o3", "gpt-5-codex"]:
    case(f"openai/{model}/plain", "responses", "openai", model, responses(model, responses_usage(1234, 567)))
    case(f"openai/{model}/cache-reasoning", "responses", "openai", model,
         responses(model, responses_usage(20000, 3000, cached=15000, reasoning=2000)))
    case(f"openai/{model}/over-272k", "responses", "openai", model,
         responses(model, responses_usage(300000, 3000, cached=100000, reasoning=1000)))
    for tier in ["flex", "priority", "auto", "default"]:
        case(f"openai/{model}/request-{tier}", "responses", "openai", model,
             responses(model, responses_usage(20000, 3000, cached=5000, reasoning=1000)), request={"service_tier": tier})
    case(f"openai/{model}/served-priority", "responses", "openai", model,
         responses(model, responses_usage(20000, 3000, cached=5000, reasoning=1000), service_tier="priority"),
         request={"service_tier": "auto"})
    case(f"openai/{model}/served-default", "responses", "openai", model,
         responses(model, responses_usage(20000, 3000, cached=5000, reasoning=1000), service_tier="default"),
         request={"service_tier": "flex"})
case("openai/dated-response-model", "responses", "openai", "gpt-4o",
     responses("gpt-4o-2024-08-06", responses_usage(1000, 100)))
case("openai/unknown-response-model", "responses", "openai", "gpt-4o",
     responses("not-a-model", responses_usage(1000, 100)))
case("openai/no-details", "responses", "openai", "gpt-4o",
     responses("gpt-4o", {"input_tokens": 1000, "output_tokens": 100, "total_tokens": 1100}))
case("openai/text-tokens", "responses", "openai", "gpt-5",
     responses("gpt-5", responses_usage(1000, 300, cached=200, reasoning=100,
                                        output_tokens_details={"reasoning_tokens": 100, "text_tokens": 200})))
case("openai/cache-write", "responses", "openai", "gpt-5.5",
     responses("gpt-5.5", responses_usage(10000, 300, input_tokens_details={
         "cached_tokens": 2000, "cache_write_tokens": 3000, "cache_write_tokens_details": {"ttl_30m_tokens": 1000, "ttl_12h_tokens": 2000}})))
for region in ["eu", "us", "gov"]:
    case(f"openai/residency-{region}", "responses", "openai", "gpt-5.5",
         responses("gpt-5.5", responses_usage(10000, 1000, cached=1000)), api_base=f"https://{region}.api.openai.com/v1")
web_search_call = {"type": "web_search_call", "id": "ws_1", "status": "completed", "action": {"type": "search", "query": "q"}}
case("openai/web-search", "responses", "openai", "gpt-4o",
     responses("gpt-4o", responses_usage(1000, 100), output=[web_search_call, dict(web_search_call, id="ws_2")]))


# --- audio, image and video tokens, cached by modality, an explicit cache
for model in ["gpt-4o-audio-preview-2024-12-17", "gpt-audio", "gpt-realtime", "gpt-4o-mini-transcribe", "gpt-4o-mini-tts", "gpt-image-1",
              "gpt-4o", "gpt-5"]:
    case(f"openai/{model}/media", "responses", "openai", model,
         responses(model, responses_usage(10000, 2000, input_tokens_details={
             "cached_tokens": 3000, "text_tokens": 4000, "audio_tokens": 5000, "image_tokens": 1000,
             "cached_tokens_details": {"text_tokens": 1000, "audio_tokens": 1500, "image_tokens": 500}},
             output_tokens_details={"reasoning_tokens": 0, "audio_tokens": 1200, "text_tokens": 800})))
    case(f"openai/{model}/media-uncached", "responses", "openai", model,
         responses(model, responses_usage(1000, 100, input_tokens_details={"audio_tokens": 600, "image_tokens": 100,
                                                                            "video_tokens": 50},
                                          output_tokens_details={"audio_tokens": 80, "image_tokens": 10, "video_tokens": 5})))
case("openai/media-overlap", "responses", "openai", "gpt-audio",
     responses("gpt-audio", responses_usage(1000, 100, input_tokens_details={
         "cached_tokens": 400, "text_tokens": 1000, "audio_tokens": 500, "image_tokens": 300, "video_tokens": 200})))
case("openai/unclassified-cache", "responses", "openai", "gpt-audio",
     responses("gpt-audio", responses_usage(1000, 100, input_tokens_details={
         "cached_tokens": 600, "audio_tokens": 200, "cached_tokens_details": {"audio_tokens": 100}})))
# the realtime API's names for the details, which LiteLLM does not read from a response
case("openai/realtime-aliases", "responses", "openai", "gpt-realtime",
     responses("gpt-realtime", {"input_tokens": 2000, "output_tokens": 300, "total_tokens": 2300,
                                "input_token_details": {"cached_tokens": 500, "audio_tokens": 1200, "text_tokens": 800,
                                                        "cached_tokens_details": {"audio_tokens": 300, "text_tokens": 200}},
                                "output_token_details": {"audio_tokens": 250, "text_tokens": 50}}))
case("openai/explicit-cache", "responses", "openai", "gpt-5",
     responses("gpt-5", responses_usage(10000, 300, input_tokens_details={"cached_tokens": 4000, "cache_type": "ephemeral"})))
case("openai/nested-reasoning", "responses", "openai", "gpt-5",
     responses("gpt-5", responses_usage(1000, 300, output_tokens_details={"reasoning_tokens": 100, "text_tokens": 350})))
case("openai/nested-reasoning-twice", "responses", "openai", "gpt-5",
     responses("gpt-5", responses_usage(1000, 300, output_tokens_details={"reasoning_tokens": 100, "text_tokens": 300,
                                                                          "audio_tokens": 50})))

# --- what the provider states the call cost
case("openai/usage-cost", "responses", "openai", "gpt-4o",
     responses("gpt-4o", responses_usage(1000, 100, cached=200, cost=0.0123)))
case("openai/usage-cost-breakdown", "responses", "openai", "gpt-4o",
     responses("gpt-4o", responses_usage(1000, 100, cost={"total_cost": 0.5, "upstream_inference_cost": 0.4})))
case("openai/usage-cost-unpriced", "responses", "openai", "my-model",
     responses("my-model", responses_usage(1000, 100, cost=0.02)))
case("openai/usage-cost-negative", "responses", "openai", "gpt-4o",
     responses("gpt-4o", responses_usage(1000, 100, cost=-1)))
case("anthropic/usage-cost", "messages", "anthropic", "claude-sonnet-4-5",
     messages("claude-sonnet-4-5", anthropic_usage(1000, 100, cost=0.07)))

# --- discounts and margins
for name, discount, margin in [
    ("provider-discount", {"openai": 0.05}, None),
    ("other-provider-discount", {"anthropic": 0.05}, None),
    ("model-discount", {"openai": 0.05, "openai/gpt-4o": 0.2}, None),
    ("glob-discount", {"openai": 0.05, "openai/gpt-*": 0.1, "openai/gpt-4*": 0.15}, None),
    ("class-glob-discount", {"openai/gpt-[0-9]o": 0.3, "openai/gpt-4?": 0.25}, None),
    ("percent-margin", None, {"openai": 0.1}),
    ("global-margin", None, {"global": 0.2}),
    ("split-margin", None, {"openai": {"percentage": 0.1, "fixed_amount": 0.001}}),
    ("fixed-margin", None, {"global": {"fixed_amount": 0.25}}),
    ("word-margin", None, {"openai": "ten percent", "global": 0.5}),
    ("discount-and-margin", {"openai": 0.05}, {"global": {"percentage": 0.1, "fixed_amount": 0.001}}),
]:
    case(f"openai/{name}", "responses", "openai", "gpt-4o",
         responses("gpt-4o", responses_usage(20000, 3000, cached=15000, reasoning=2000)), discount=discount, margin=margin)
case("anthropic/discount-and-margin", "messages", "anthropic", "claude-opus-4-6",
     messages("claude-opus-4-6", anthropic_usage(100, 2000, read=50000, write=3000, inference_geo="us")),
     discount={"anthropic/claude-opus-*": 0.1}, margin={"anthropic": 0.05})
case("bedrock/region-discount", "messages", "bedrock", "anthropic.claude-opus-4-6-v1",
     messages("anthropic.claude-opus-4-6-v1", anthropic_usage(1234, 567)), region="us-east-1",
     discount={"bedrock": 0.01, "bedrock/anthropic.claude-opus-4-6-v1": 0.2})
case("bedrock/glob-discount", "messages", "bedrock", "us.anthropic.claude-sonnet-4-5-20250929-v1:0",
     messages("us.anthropic.claude-sonnet-4-5-20250929-v1:0", anthropic_usage(1234, 567, read=100, write=50)),
     region="us-west-2", discount={"bedrock": 0.01, "bedrock/us.anthropic.*": 0.3}, margin={"bedrock": 0.02})
for region in ["us-east-1", "us-west-1", "eu-west-2", "sa-east-1"]:
    case(f"bedrock/regional-row-{region}", "messages", "bedrock", "amazon.nova-lite-v1:0",
         messages("amazon.nova-lite-v1:0", anthropic_usage(40, 15, read=8, write=4)), region=region)
case("bedrock/regional-row-without-region", "messages", "bedrock", "amazon.nova-lite-v1:0",
     messages("amazon.nova-lite-v1:0", anthropic_usage(40, 15, read=8, write=4)))
case("openai/usage-cost-discount", "responses", "openai", "gpt-4o",
     responses("gpt-4o", responses_usage(1000, 100, cost=0.0123)), discount={"openai": 0.5}, margin={"global": 0.1})


def cost(c):
    litellm.cost_discount_config = c["cost_discount_config"]
    litellm.cost_margin_config = c["cost_margin_config"]
    model = c["model"]
    provider = c["provider"]
    data_residency = infer_openai_data_residency(provider, c["api_base"]) if c["api_base"] else None
    if c["api"] == "responses":
        obj = ResponsesAPIResponse(**c["response"])
        call_type = "aresponses"
    else:
        obj = c["response"]
        call_type = "anthropic_messages"
    logging_obj = Logging(model=model, messages=[], stream=False, call_type=call_type,
                          start_time=datetime.datetime.now(), litellm_call_id="golden", function_id="golden")
    try:
        response_cost = litellm.completion_cost(
            completion_response=obj,
            model=model,
            custom_llm_provider=provider,
            call_type=call_type,
            optional_params=dict(c["request"]),
            data_residency=data_residency,
            region_name=c["region"],
            litellm_logging_obj=logging_obj,
        )
    except Exception as e:  # LiteLLM logs no cost for a call it cannot price
        print(f"{c['name']}: {type(e).__name__}: {e}", file=sys.stderr)
        return 0.0, None, {}
    headers = {k: v for k, v in cost_headers(response_cost, logging_obj).items() if v is not None}
    return response_cost, logging_obj.cost_breakdown, headers


out = []
for c in CASES:
    response_cost, breakdown, headers = cost(c)
    out.append(dict(c, cost=response_cost, cost_breakdown=breakdown, headers=headers))
json.dump(out, sys.stdout, indent=1)
print()
