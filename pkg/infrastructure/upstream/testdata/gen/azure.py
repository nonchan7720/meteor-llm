"""Golden cases for upstream.AzureURL and the Azure credentials, written by LiteLLM itself: the URL
AzureOpenAIResponsesAPIConfig sends the Responses API (and the calls on a stored response) to, and the
headers base_validate_azure_environment authenticates a call with, for each api_base, api_version and
responses_api_version.

Run it inside the pinned LiteLLM image (v1.113.0, test/compat's), offline, from the repository root:

    docker run --rm --network none -e LITELLM_LOCAL_MODEL_COST_MAP=True -e LITELLM_LOG=ERROR \
      -v "$PWD/pkg/infrastructure/upstream/testdata:/testdata" --entrypoint python \
      ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
      -I /testdata/gen/azure.py

It writes /testdata/azure_golden.json.
"""

import json
import os

from litellm.llms.azure.responses.transformation import AzureOpenAIResponsesAPIConfig
from litellm.types.router import GenericLiteLLMParams

for name in ("AZURE_API_BASE", "AZURE_API_KEY", "AZURE_OPENAI_API_KEY", "AZURE_AD_TOKEN", "AZURE_API_VERSION"):
    os.environ.pop(name, None)

BASES = [
    "https://res.openai.azure.com",
    "https://res.openai.azure.com/",
    "https://res.openai.azure.com/openai",
    "https://res.openai.azure.com/openai/",
    "https://res.openai.azure.com/openai/v1",
    "https://res.openai.azure.com/openai/v1/",
    "https://res.openai.azure.com/openai/v1/responses",
    "https://res.openai.azure.com/openai/responses",
    "https://res.openai.azure.com/openai/responses?api-version=2025-04-01-preview",
    "https://res.openai.azure.com/openai/responses?api-version=2024-10-21",
    "https://res.openai.azure.com/openai/v1?api-version=preview",
    "https://res.cognitiveservices.azure.com",
    "https://res.services.ai.azure.com/api/projects/proj/openai/v1",
    "https://res.services.ai.azure.com/api/projects/proj/openai/v1/responses",
    "https://gateway.example.com/azure/openai",
    "https://gateway.example.com/azure?team=a",
    "http://127.0.0.1:8080",
]

VERSIONS = [
    {},
    {"api_version": "preview"},
    {"api_version": "latest"},
    {"api_version": "v1"},
    {"api_version": "none"},
    {"api_version": "None"},
    {"api_version": "2025-04-01-preview"},
    {"api_version": "2025-03-01-preview"},
    {"api_version": "2025-02-01-preview"},
    {"api_version": "2024-10-21"},
    {"api_version": "2025-04-01"},
    {"responses_api_version": "2025-04-01-preview"},
    {"api_version": "2024-10-21", "responses_api_version": "preview"},
]

config = AzureOpenAIResponsesAPIConfig()
params = GenericLiteLLMParams()

urls = []
for base in BASES:
    for version in VERSIONS:
        url = config.get_complete_url(api_base=base, litellm_params=dict(version))
        get_url, _ = config.transform_get_response_api_request("resp_1", url, params, {})
        delete_url, _ = config.transform_delete_response_api_request("resp_1", url, params, {})
        cancel_url, _ = config.transform_cancel_response_api_request("resp_1", url, params, {})
        items_url, _ = config.transform_list_input_items_request("resp_1", url, params, {})
        urls.append({
            "api_base": base,
            "api_version": version.get("api_version", ""),
            "responses_api_version": version.get("responses_api_version", ""),
            "url": url,
            "get": get_url,
            "delete": delete_url,
            "cancel": cancel_url,
            "input_items": items_url,
        })

AUTH = [
    {"api_key": "sk-az"},
    {"azure_ad_token": "ey-token"},
    {"api_key": "sk-az", "azure_ad_token": "ey-token"},
    {"extra_headers": {"api-key": "sk-extra"}, "api_key": "sk-az"},
    {},
]

auth = []
for case in AUTH:
    headers = dict(case.get("extra_headers", {}))
    p = GenericLiteLLMParams(**{k: v for k, v in case.items() if k != "extra_headers"})
    out = config.validate_environment(headers=headers, model="gpt", litellm_params=p)
    auth.append({
        "api_key": case.get("api_key", ""),
        "azure_ad_token": case.get("azure_ad_token", ""),
        "extra_headers": case.get("extra_headers", {}),
        "headers": {k.lower(): v for k, v in out.items()},
    })

with open("/testdata/azure_golden.json", "w") as f:
    json.dump({"urls": urls, "auth": auth}, f, indent=1)
    f.write("\n")
