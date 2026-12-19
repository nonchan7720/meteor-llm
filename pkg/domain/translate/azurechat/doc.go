// Package azurechat is LiteLLM's Azure OpenAI Chat Completions transformation: the step after its
// Messages to Chat Completions adapter (package messageschat) when the Messages API reaches an
// Azure deployment, as LiteLLM's /v1/messages sends it (azure is none of its
// RESPONSES_API_PROVIDERS).
//
// It is ported from LiteLLM (the release pkg/domain/cost/testdata/gen/litellm.env pins):
//
//   - Request: litellm.completion's get_optional_params for azure (_check_valid_arg against the
//     family's supported params, then the family's map_openai_params) and the family's
//     transform_request. The family is _get_azure_config's, by base_model else the deployment's
//     name: AzureOpenAIO1Config for o1 / o3 / o4 (and o_series/), AzureOpenAIGPT5Config for the
//     GPT-5 reasoning series (and gpt5_series/), AzureOpenAIConfig else
//     (litellm/llms/azure/chat/*.py). What the family does not take is refused with LiteLLM's
//     UnsupportedParamsError (the proxy's own wording), or dropped with drop_params.
//   - The tools' JSON schemas: flatten_combinators_and_drop_non_python_regex_patterns, with
//     Python's regular expression syntax checked by package pyregex.
//   - Response: convert_to_model_response_object, dumped without its null fields; StreamChunk:
//     the chunks LiteLLM's stream wrapper passes on.
//   - MapError: _map_azure_exception (litellm/litellm_core_utils/exception_mapping_utils.py).
//   - The capabilities of each Azure model (capabilities_gen.go), from LiteLLM's model cost map
//     and its supports_* checks.
//
// The URL and credentials of the call are pkg/infrastructure/upstream's (AzureChatURL).
//
// The expected values are LiteLLM's own: testdata/gen runs LiteLLM in its official image, offline,
// against a local recorder of what it sends Azure (requests.json, responses.json, streams.json,
// messages.json for the whole /v1/messages call, schemas.json for the schema sanitizing), and the
// tests compare this package, package upstream and the proxy with them.
//
// Not ported, or ported only in part:
//   - o-series models LiteLLM fakes a stream for (a model its cost map says streams none): the
//     stream is asked of Azure.
//   - prompt_cache_breakpoint markers under drop_params.
//   - \N{name} escapes in a schema's pattern are taken as valid whatever the name (Go has no
//     table of Unicode names); Python rejects an unknown name.
//   - An error event in Azure's stream fails the stream as a 500 of LiteLLM's mapping of its body
//     (the openai SDK raises it without a status).
package azurechat
