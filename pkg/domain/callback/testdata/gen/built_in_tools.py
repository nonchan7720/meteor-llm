"""Prints the golden cases of builtintools_test.go: the standard_built_in_tools_params LiteLLM's Logging object has
of a request's body.

  python -I built_in_tools.py > ../built_in_tools.json

with the LiteLLM pkg/domain/cost/testdata/gen/litellm.env pins.
"""

import datetime
import json

from litellm.litellm_core_utils.litellm_logging import Logging

SEARCH = {"type": "web_search", "search_context_size": "low", "user_location": {"type": "approximate", "city": "Tokyo"}, "filters": {"allowed_domains": ["a.example"]}}
FILES = {"type": "file_search", "vector_store_ids": ["vs_1"], "filters": {"type": "eq", "key": "k", "value": "v"}}
FUNCTION = {"type": "function", "name": "web_search", "parameters": {"type": "object", "properties": {}}}
BODIES = [
    {}, {"tools": None}, {"tools": []}, {"tools": "web_search"}, {"tools": {"type": "web_search"}},
    {"tools": [SEARCH]}, {"tools": [{"type": "web_search_preview"}]}, {"tools": [FILES]},
    {"tools": [{"type": "web_search_preview_2025_03_11"}]}, {"tools": [{"type": "web_search_2025_08_26"}]},
    {"tools": [{"type": "web_search_20250305", "name": "web_search", "max_uses": 2}]},
    {"tools": [{"type": "web_search_20250305", "name": "web_search", "search_context_size": "low"}]},
    {"tools": [FUNCTION]}, {"tools": [{"type": "function", "function": FUNCTION}]},
    {"tools": [{**FUNCTION, "search_context_size": None}]}, {"tools": [{"type": ["web_search"]}]},
    {"tools": [FUNCTION, SEARCH, {"type": "web_search_preview"}, FILES, {**FILES, "vector_store_ids": ["vs_2"]}]},
    {"tools": ["x", 3, None, SEARCH]},
    {"web_search_options": {"search_context_size": "low"}}, {"web_search_options": {}}, {"web_search_options": "x"},
    {"web_search_options": None, "tools": [SEARCH]}, {"web_search_options": "x", "tools": [SEARCH]},
    {"web_search_options": {"user_location": None}, "tools": [SEARCH, FILES]},
    {"extra_body": {"tools": [SEARCH], "web_search_options": {}}},
]


def params(body):
    log = Logging(
        model="m", messages=[], stream=False, call_type="acompletion", start_time=datetime.datetime.now(),
        litellm_call_id="c", function_id="f", kwargs=body,
    )
    return log.standard_built_in_tools_params


print("[\n" + ",\n".join(json.dumps({"body": b, "params": params(b)}) for b in BODIES) + "\n]")
