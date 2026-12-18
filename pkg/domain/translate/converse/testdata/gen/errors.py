"""Golden cases for converse.MapError, written by LiteLLM itself: what litellm's exception mapping
(exception_type with custom_llm_provider "bedrock") makes of a BedrockError of each status and message.

Run it inside the pinned LiteLLM image (v1.113.0), offline, from the repository root:

    docker run --rm --network none --user "$(id -u):$(id -g)" -e LITELLM_LOCAL_MODEL_COST_MAP=True -e LITELLM_LOG=ERROR \
      -v "$PWD/pkg/domain/translate/converse:/pkg" --entrypoint python \
      ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
      -I /pkg/testdata/gen/errors.py

It writes /pkg/testdata/golden/errors.json: each case's status and message, and the class, status and
str() of the exception LiteLLM raises for it.
"""

import json

from litellm.litellm_core_utils.exception_mapping_utils import exception_type
from litellm.llms.bedrock.common_utils import BedrockError

MESSAGES = [
    'throttlingException {"message":"Too many tokens, please wait before trying again."}',
    '{"message":"ThrottlingException: Rate exceeded"}',
    'validationException {"message":"Malformed input request: bad"}',
    'validationException {"message":"too many tokens in prompt"}',
    'validationException {"message":"Input is too long for requested model."}',
    '{"message":"prompt is too long: 300000 tokens"}',
    '{"message":"expected maxLength: 10"}',
    '{"message":"prompt: length: 1.. is required"}',
    '{"message":"Too many input tokens"}',
    'validationException {"message":"some other validation"}',
    'internalServerException {"message":"Internal error"}',
    'serviceUnavailableException {"message":"Unavailable"}',
    'modelStreamErrorException {"message":"stream broke"}',
    'validationException {"message":"A conversation must start with a user message."}',
    'validationException {"message":"Conversation blocks and tool result blocks cannot be provided in the same turn."}',
    '{"message":"AccessDeniedException: no"}',
    '{"message":"The security token included in the request is invalid."}',
    '{"message":"Unable to locate credentials"}',
    'internalServerException {"message":"Could not process image"}',
    '{"message":"Read timed out"}',
    '{"message":"Connect timeout on endpoint URL"}',
    "plain text",
]
STATUSES = [400, 401, 402, 403, 404, 408, 409, 413, 422, 424, 429, 500, 502, 503, 504]


def main():
    cases = []
    for status in STATUSES:
        for message in MESSAGES:
            try:
                exception_type(
                    model="amazon.nova-lite-v1:0",
                    original_exception=BedrockError(status_code=status, message=message),
                    custom_llm_provider="bedrock",
                    completion_kwargs={},
                    extra_kwargs={},
                )
            except Exception as e:  # the mapped exception
                want = {"class": type(e).__name__, "status": e.status_code, "message": str(e)}
            else:
                raise AssertionError("exception_type did not raise")
            cases.append({"status": status, "message": message, "want": want})
    with open("/pkg/testdata/golden/errors.json", "w") as f:
        json.dump(cases, f, indent=1, ensure_ascii=False)
        f.write("\n")


main()
