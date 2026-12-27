"""Writes model_info_gen.json: what LiteLLM's get_model_info reads to resolve a model's context window and mode
(the /v1/models listing's max_input_tokens, max_output_tokens and mode), with LITELLM_LOCAL_MODEL_COST_MAP=True:

- rows: every row of litellm.model_cost (every provider's, as a model group may be named after any model), cut
  down to litellm_provider, mode, max_input_tokens and max_output_tokens, their values as the map writes them;
- aliases: the rows that alias another model (the "latest" aliases), by key, with the model they name;
- providers: litellm.provider_list, and those of them in litellm.model_list_set, LlmProvidersSet and the JSON
  providers, which decide how get_llm_provider reads a "<provider>/<model>" name;
- known: the provider get_llm_provider infers for each name of its per-provider model lists that it reads
  without a provider prefix;
- the fallback generalization rules of the map, classified as fallback_generalizations.py does: the routing
  rules, and the capability rules with the fields of theirs the listing reads;
- the few name lists get_llm_provider and get_model_info special-case (azure_llms, ...).

scripts/cost-map.sh (mise run gen:cost) runs it, with the LiteLLM and the cost map litellm.env pins: the cost map
of the pinned commit in place of the one bundled.
"""

import json
import sys

import litellm
from litellm.litellm_core_utils.fallback_generalizations import (
    _CapabilityRule,
    _compile_rule,
    _RoutingRule,
    get_fallback_generalization_rules,
)
from litellm.litellm_core_utils.get_llm_provider_logic import get_llm_provider
from litellm.litellm_core_utils.get_model_cost_map import AliasedCostEntry
from litellm.llms.bedrock_mantle.common_utils import BEDROCK_REGIONS
from litellm.llms.fireworks_ai.common_utils import (
    AZURE_FOUNDRY_FIREWORKS_MODEL_ID_PREFIX,
    FIREROUTER,
    ROUTER_SHORT_NAMES,
)
from litellm.llms.openai_like.json_loader import JSONProviderRegistry
from litellm.types.utils import LlmProvidersSet


FIELDS = ("litellm_provider", "mode", "max_input_tokens", "max_output_tokens")
# the fields of a capability rule the listing reads
LISTING_FIELDS = ("mode", "max_input_tokens", "max_output_tokens")

mc = litellm.model_cost
# a row is [litellm_provider, mode, max_input_tokens, max_output_tokens], null for a field the row leaves out (no
# row of the map sets one to null)
assert not any(f in row and row[f] is None for row in mc.values() for f in FIELDS)
rows = {key: [row.get(f) for f in FIELDS] for key, row in sorted(mc.items())}
aliases = {
    key: row.names[0]
    for key, row in sorted(mc.items())
    if isinstance(row, AliasedCostEntry) and row.names[:1] not in ((), (key,))
}

providers = list(litellm.provider_list)
json_providers = sorted({p for p in providers + list(LlmProvidersSet) if JSONProviderRegistry.exists(p)})


def prefix_read(name):
    """Whether get_llm_provider reads name by its "<provider>/" prefix, before its model lists."""
    head = name.split("/", 1)[0]
    return "/" in name and (head == "azure" or JSONProviderRegistry.exists(head) or head in litellm.provider_list)


# the lists get_llm_provider looks a name without a provider prefix up in
LISTS = (
    "open_ai_chat_completion_models",
    "openai_video_generation_models",
    "open_ai_text_completion_models",
    "anthropic_models",
    "cohere_models",
    "cohere_embedding_models",
    "cohere_chat_models",
    "replicate_models",
    "openrouter_models",
    "maritalk_models",
    "vertex_chat_models",
    "vertex_code_chat_models",
    "vertex_text_models",
    "vertex_code_text_models",
    "vertex_language_models",
    "vertex_embedding_models",
    "vertex_vision_models",
    "vertex_ai_image_models",
    "vertex_ai_video_models",
    "ai21_chat_models",
    "ai21_models",
    "aleph_alpha_models",
    "baseten_models",
    "nlp_cloud_models",
    "petals_models",
    "bedrock_models",
    "bedrock_embedding_models",
    "bedrock_converse_models",
    "watsonx_models",
    "open_ai_embedding_models",
    "empower_models",
    "gradient_ai_models",
)
names = sorted({str(n) for attr in LISTS for n in getattr(litellm, attr)})
known = {}
for name in names:
    if prefix_read(name):
        continue
    try:
        known[name] = get_llm_provider(model=name)[1]
    except Exception:
        pass

routing, capability = [], []
for raw in get_fallback_generalization_rules():
    rule = _compile_rule(raw)
    if isinstance(rule, _RoutingRule):
        routing.append({"pattern": rule.pattern.pattern, "provider": rule.provider})
    elif isinstance(rule, _CapabilityRule):
        # every capability rule counts, as a name any of them matches is a generalized model (whose info
        # then carries only what the rules set)
        capability.append(
            {
                "pattern": rule.pattern.pattern,
                "model_info": {f: rule.model_info[f] for f in LISTING_FIELDS if f in rule.model_info},
                "fill_missing_for_providers": sorted(rule.fill_missing_for_providers),
            }
        )

# is_non_openai_azure_model: azure/<model> of a Cohere or Mistral chat model goes to the OpenAI-compatible route
azure_non_openai = sorted(
    set(litellm.cohere_chat_models) | {m.split("/", 1)[1] for m in litellm.mistral_chat_models if m.startswith("mistral/")}
)

out = {
    "rows": rows,
    "aliases": aliases,
    "providers": providers,
    "providers_in_model_list": sorted(p for p in providers if p in litellm.model_list_set),
    "provider_enum": sorted(LlmProvidersSet),
    "json_providers": json_providers,
    "known": known,
    "routing_rules": routing,
    "capability_rules": capability,
    "azure_llms": {**litellm.azure_llms, **litellm.azure_embedding_models},
    "azure_non_openai": azure_non_openai,
    "cohere_chat_models": sorted(litellm.cohere_chat_models),
    "ai21_chat_models": sorted(litellm.ai21_chat_models),
    "mantle_regions": sorted(BEDROCK_REGIONS),
    "fireworks": {
        "router_short_names": sorted(ROUTER_SHORT_NAMES),
        "firerouter": FIREROUTER,
        "azure_foundry_prefix": AZURE_FOUNDRY_FIREWORKS_MODEL_ID_PREFIX,
    },
}
json.dump(out, sys.stdout, separators=(",", ":"), sort_keys=True)
print()
