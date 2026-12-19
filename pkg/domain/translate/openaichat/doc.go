// Package openaichat is LiteLLM's OpenAI Chat Completions transformation: what
// litellm.completion(model="openai/<model>", ...) sends POST https://api.openai.com/v1/chat/completions,
// and what it makes of OpenAI's answer.
//
// It is ported from LiteLLM (the release pkg/domain/cost/testdata/gen/litellm.env pins):
//
//   - Request: litellm.completion's get_optional_params for openai (_check_valid_arg against the
//     config's supported params, then the config's map_openai_params) and the config's
//     transform_request. The config is ProviderConfigManager.get_provider_chat_config's, by the
//     model's name: OpenAIOSeriesConfig for an o-series model of the OpenAI catalog,
//     OpenAIGPT5Config for the GPT-5 reasoning series (gpt-5*, gpt-6*, the chat-latest names),
//     OpenAIUnknownModelConfig for a name the catalog does not list, OpenAIGPTConfig else
//     (litellm/llms/openai/chat/*.py). A base_model only adds its parameters to the ones the model
//     takes (get_supported_openai_params); it does not pick the config. What the config does not
//     take is refused with LiteLLM's UnsupportedParamsError (the proxy's own wording), or dropped
//     with drop_params; so is a reasoning_effort level the model's cost-map row refuses, and a
//     temperature, top_p or logprobs a reasoning model takes only without reasoning.
//   - The messages: a developer message is a system one for a model that is no o-series model,
//     and an o-series model without system messages takes a system message as a user one; tool
//     results' media hoisted into a user message, tool_reference parts left out, user content
//     parts in OpenAI's form (an image_url as {"url"}, a file without its format), the prompt
//     cache markers in the dialect the model reads (prompt_cache_breakpoint for gpt-5.6 and later,
//     else none: cache_control is never sent), null fields left out as the OpenAI SDK does.
//   - The tools' JSON schemas: flatten_combinators_and_drop_non_python_regex_patterns, which
//     LiteLLM applies to what it sends api.openai.com (package azurechat's port).
//   - Response: convert_to_model_response_object, dumped without its null fields, with
//     handle_invalid_parallel_tool_calls; StreamChunk: the chunks LiteLLM's stream wrapper passes
//     on.
//   - MapError: exception_type and _map_openai_exception
//     (litellm/litellm_core_utils/exception_mapping_utils.py) for the openai SDK's APIStatusError.
//   - The capabilities of each OpenAI model (capabilities_gen.go), from LiteLLM's model cost map,
//     its OpenAI catalog and its supports_* checks.
//
// The expected values are LiteLLM's own: testdata/gen runs LiteLLM in its official image, offline,
// against a local recorder it reaches as api.openai.com (requests.json, responses.json,
// errors.json, streams.json, supported.json), and the tests compare this package with them.
// Regenerate them with the command in testdata/gen/gen.py, then go test -update for the
// messages of meteor-llm's own refusals (testdata/messages.golden.json).
//
// Not ported, or ported only in part:
//   - The Responses API bridge: LiteLLM sends some Chat Completions calls to /v1/responses (a model
//     whose cost-map row is mode "responses", such as o1-pro, gpt-5-pro or the codex models;
//     gpt-5.4 and later with function tools and reasoning; gpt-5.6 and later with function tools
//     while they reason by default). Request builds the Chat Completions body for them all.
//   - An api_base other than api.openai.com (LiteLLM keeps cache_control there and sanitizes the
//     schemas less), and a deployment's model_info (its reasoning_effort_levels, base model info,
//     prompt cache options); allowed_openai_params.
//   - The summary of a reasoning_effort object is sent as it came: LiteLLM refuses one a model's
//     Responses config does not take.
//   - A file part whose file_id is a URL: LiteLLM downloads it.
//   - Streaming LiteLLM fakes for a model that cannot stream, and the stream wrapper's own work:
//     it holds back a chunk with nothing it passes on (a delta of refusal text only, say), and
//     sets each chunk's created time, the model the caller named and the usage's cost and token
//     details.
//   - An error object in a 200 answer, the redaction of secrets and internal details in error
//     texts, and a malformed multi_tool_use.parallel call (LiteLLM fails the answer; it stays as
//     it came here).
//   - litellm.openai_system_messages_first, and the dropping of PDF parts for a model whose row
//     says supports_pdf_input false (no OpenAI row does).
package openaichat
