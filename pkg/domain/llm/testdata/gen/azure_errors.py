"""Golden cases for llm.ProviderErrorClass of an Azure deployment, written by LiteLLM itself: the class
of the exception litellm's exception mapping (exception_type with custom_llm_provider "azure") makes
of an Azure OpenAI error response of each status and body, as the Responses API raises it
(AzureOpenAIResponsesAPIConfig's RelayOnlyBodyLLMException).

Run it inside the pinned LiteLLM image (v1.113.0, test/compat's), offline, from the repository root:

    docker run --rm --network none -e LITELLM_LOCAL_MODEL_COST_MAP=True -e LITELLM_LOG=ERROR \
      -v "$PWD/pkg/domain/llm/testdata:/testdata" --entrypoint python \
      ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
      -I /testdata/gen/azure_errors.py

It writes /testdata/azure_errors.json.
"""

import json

import httpx
import litellm
from litellm.litellm_core_utils.exception_mapping_utils import exception_type
from litellm.llms.azure.responses.transformation import AzureOpenAIResponsesAPIConfig

litellm.suppress_debug_info = True


def err(code, message, typ="invalid_request_error", **extra):
    return json.dumps({"error": {"message": message, "type": typ, "param": None, "code": code, **extra}})


BODIES = [
    err("invalid_value", "Invalid value for 'temperature': must be at most 2."),
    err("DeploymentNotFound", "The API deployment for this resource does not exist.", typ=None),
    err("context_length_exceeded", "This model's maximum context length is 128000 tokens. However, your messages resulted in 200000 tokens."),
    err(None, "Your input exceeds the context window of this model.", typ="invalid_request_error"),
    err("content_filter", "The response was filtered due to the prompt triggering Azure OpenAI's content management policy.",
        inner_error={"code": "ResponsibleAIPolicyViolation", "content_filter_result": {"hate": {"filtered": True, "severity": "high"}}}),
    err("content_policy_violation", "Your request was rejected as a result of our safety system."),
    err("invalid_encrypted_content", "The encrypted content for item rs_1 could not be verified."),
    err("429", "Requests to the Responses API have exceeded token rate limit of your current pricing tier.", typ=None),
    err(None, "Rate limit reached for requests", typ="requests"),
    err("401", "Access denied due to invalid subscription key or wrong API endpoint.", typ=None),
    err("PermissionDenied", "Principal does not have access to API/Operation.", typ=None),
    err(None, "Internal server error", typ="server_error"),
    err(None, "The server had an error while processing your request.", typ="server_error"),
    err("unsupported_parameter", "Unsupported parameter: 'context_management' is not supported with this model."),
    '{"code":"content_filter","message":"Your task failed as a result of our safety system."}',
    "upstream connect error or disconnect/reset before headers",
]
STATUSES = [400, 401, 403, 404, 408, 409, 422, 429, 500, 502, 503, 504]

config = AzureOpenAIResponsesAPIConfig()
cases = []
for status in STATUSES:
    for body in BODIES:
        try:
            config.get_error_class(error_message=body, status_code=status, headers=httpx.Headers())
        except Exception as raised:  # noqa: BLE001 - get_error_class raises the provider's exception
            e = raised
        try:
            exception_type(model="azure/dep", original_exception=e, custom_llm_provider="azure")
        except Exception as mapped:  # noqa: BLE001 - every mapped exception is a case
            cases.append({"status": status, "body": body, "class": type(mapped).__name__})

with open("/testdata/azure_errors.json", "w") as f:
    json.dump(cases, f, indent=1)
    f.write("\n")
