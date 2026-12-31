"""Writes model_prices_gen.json: LiteLLM's model cost map (litellm.model_cost with
LITELLM_LOCAL_MODEL_COST_MAP=True, the map bundled with LiteLLM), cut down to the rows of the providers the proxy
calls and the fields package cost reads: the prices, and what the rows say of reasoning (capabilities.go), with
the map's rules for the models it has no row of (fallback_generalizations).

scripts/cost-map.sh (mise run gen:cost) runs it, with the LiteLLM and the cost map litellm.env pins: the cost map
of the pinned commit in place of the one bundled.
"""

import json
import sys

import litellm
from litellm.litellm_core_utils.fallback_generalizations import get_fallback_generalization_rules

# LiteLLM prints a hint for each name it finds no provider for, on the standard output the map goes to
litellm.suppress_debug_info = True

# the proxy calls no azure_ai, Cohere or Mistral, but their models: a base_model names them, and an azure/ deployment
# with a name of Cohere's or Mistral's is called through OpenAI (is_non_openai_azure_model)
PROVIDERS = {"openai", "anthropic", "bedrock", "bedrock_converse", "azure", "typesafe", "azure_ai", "cohere_chat", "mistral"}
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

# what LiteLLM reads of the rows of an OpenAI or Azure deployment's model before it sends it a Responses API call
REASONING_PROVIDERS = {"openai", "azure", "azure_ai"}
REASONING_FIELDS = {
    "mode",
    "supports_reasoning",
    "supports_none_reasoning_effort",
    "supports_minimal_reasoning_effort",
    "supports_low_reasoning_effort",
    "supports_xhigh_reasoning_effort",
    "supports_max_reasoning_effort",
    "reasoning_effort_levels",
    "default_reasoning_effort",
}


def reasons_by_name(key, row):
    """Whether the bare name key, of another provider's model, is one LiteLLM knows to reason: an Azure deployment so
    named is taken for an o-series model (supports_reasoning(model), without a provider)."""
    if row.get("litellm_provider") in REASONING_PROVIDERS or "/" in key or "gpt" in key.lower():
        return False
    return litellm.supports_reasoning(key)


def reasoning(key, row):
    if reasons_by_name(key, row):
        return {"supports_reasoning": True}
    if row.get("litellm_provider") not in REASONING_PROVIDERS:
        return {}
    fields = {k: v for k, v in row.items() if k in REASONING_FIELDS}
    # an alias shares the row of the model it stands for, which the map as published names in alias_of
    names = getattr(row, "names", ())
    return fields | {"alias_of": names[0]} if names and names[0] != key else fields


def kept(key):
    if key in FIELDS or key.startswith("regional_processing_uplift_multiplier_"):
        return True
    if key.endswith("_batches") or key.endswith("_decisions"):
        return False
    return any(key == p or key.startswith(p + "_") for p in PRICE_PREFIXES)


rows = {}
for key, row in sorted(litellm.model_cost.items()):
    if not isinstance(row, dict):
        continue
    fields = reasoning(key, row)
    if row.get("litellm_provider") in PROVIDERS:
        fields |= {k: v for k, v in row.items() if kept(k)}
    if fields:
        rows[key] = {"litellm_provider": row.get("litellm_provider"), **fields}
# LiteLLM's rules in its own format, a rule's model_info cut down as the rows are
rules = [
    {
        **{k: rule[k] for k in ("name", "pattern", "fill_missing_for_providers") if k in rule},
        "model_info": {
            k: v for k, v in rule["model_info"].items() if k == "litellm_provider" or k in REASONING_FIELDS
        },
    }
    for rule in get_fallback_generalization_rules()
]
rows["fallback_generalizations"] = {"rules": rules}
json.dump(rows, sys.stdout, separators=(",", ":"), sort_keys=True)
print()
