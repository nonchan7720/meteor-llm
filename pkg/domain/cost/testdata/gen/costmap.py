"""Writes model_prices_gen.json: LiteLLM's model cost map (litellm.model_cost with
LITELLM_LOCAL_MODEL_COST_MAP=True, the map bundled with LiteLLM), cut down to the rows of the providers the proxy
calls and the fields package cost prices with.

Run it with LiteLLM v1.113.0 (the version test/compat pins) installed from a clone of its repository, offline, from
the repository root (see golden.py for setting LiteLLM up):

    LITELLM_LOCAL_MODEL_COST_MAP=True python -I pkg/domain/cost/testdata/gen/costmap.py > pkg/domain/cost/model_prices_gen.json
"""

import json
import sys

import litellm

PROVIDERS = {"openai", "anthropic", "bedrock", "bedrock_converse"}
# the token meters package cost prices, as the flat keys of the cost map spell them
PRICE_PREFIXES = (
    "input_cost_per_token",
    "input_cost_per_audio_token",
    "input_cost_per_image_token",
    "input_cost_per_video_token",
    "output_cost_per_token",
    "output_cost_per_audio_token",
    "output_cost_per_image_token",
    "output_cost_per_video_token",
    "output_cost_per_reasoning_token",
    "cache_read_input_token_cost",
    "cache_read_input_audio_token_cost",
    "cache_read_input_image_token_cost",
    "explicit_cache_read_input_token_cost",
    "cache_creation_input_token_cost",
)
FIELDS = {"litellm_provider", "provider_specific_entry", "search_context_cost_per_query", "fedramp_uplift_multiplier"}


def kept(key):
    if key in FIELDS or key.startswith("regional_processing_uplift_multiplier_"):
        return True
    if key.endswith("_batches") or key.endswith("_decisions"):
        return False
    return any(key == p or key.startswith(p + "_") for p in PRICE_PREFIXES)


rows = {}
for key, row in sorted(litellm.model_cost.items()):
    if not isinstance(row, dict) or row.get("litellm_provider") not in PROVIDERS:
        continue
    rows[key] = {k: v for k, v in sorted(row.items()) if kept(k)}
json.dump(rows, sys.stdout, separators=(",", ":"), sort_keys=True)
print()
