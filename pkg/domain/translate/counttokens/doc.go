// Package counttokens is LiteLLM's token counting of POST /v1/messages/count_tokens on an Anthropic deployment:
// the request AnthropicTokenCounter sends Anthropic's count_tokens API (the body
// AnthropicCountTokensConfig.transform_request_to_count_tokens builds from the messages _counted_request_messages
// prepared, and the anthropic-beta header get_count_tokens_headers merges), the proxy's answer (count_tokens in
// proxy/anthropic_endpoints/endpoints.py: the provider's input_tokens, its context_management and
// litellm_count_source) and the error envelope every failure of the route is answered with
// (_anthropic_error_json_response, whose content AnthropicExceptionMapping.transform_to_anthropic_error builds).
//
// The request is rebuilt, not forwarded: only model, messages, system, tools, context_management (when it has
// edits) and the count options thinking, tool_choice and output_config reach Anthropic. A leading run of
// system-role messages is counted through system, provider_specific_fields are dropped from content blocks,
// unsignable thinking blocks are stripped for a Claude model, image_url blocks (in a message or inside a
// tool_result) become Anthropic image or document blocks, and a tool's custom.defer_loading is hoisted for a Claude
// model. The anthropic-beta header is LiteLLM's sorted, de-duplicated merge of the token-counting beta with the
// betas the request needs (a signed compaction block, a fallback block, context_management edits, thinking display
// updates and block binding); the client's own anthropic-beta and anthropic-version are not sent.
//
// The count options are what LiteLLM's /v1/messages transform makes of them for the model (messages_count_options):
// adaptive thinking and an effort become a thinking budget for a model without them, a budget becomes adaptive
// thinking and an effort for a model that takes no budget, and thinking disabled is left out for a model that always
// thinks. drop_params drops a budget that is no number and a tool's custom field.
//
// A model the proxy has no deployment of is estimated (Estimate) with OpenAI's encodings. LiteLLM counts some of
// them with another tokenizer (the Claude models of its model map, DeepSeek's, Llama's), with tokens the model's
// row or chat template adds, or after it reads a PDF, fetches an image of high detail or runs an edit of
// context_management: those are refused as an unknown model, not estimated with numbers that differ.
//
// testdata/golden.json is LiteLLM's own output (testdata/gen/gen.py).
//
// Not ported:
//   - with drop_params, the texts that are no strings are refused, not dropped; and additional_drop_params;
//   - image_url URLs LiteLLM downloads (convert_url_to_base64): they are refused with a 400, only data URLs are
//     converted;
//   - an OAuth token as the deployment's key (the oauth beta merged in) and a client's OAuth token forwarded for a
//     deployment without one;
//   - the token_count_model and framing settings of model_info (no Anthropic row of the map sets one) and the local
//     estimate LiteLLM falls back to for a deployment that counts no tokens.
package counttokens
