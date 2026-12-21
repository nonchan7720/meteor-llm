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
// Not ported:
//   - the options transform (messages_count_options runs the deployment's /v1/messages transform on thinking,
//     tool_choice and output_config, which reads LiteLLM's model cost map: adaptive thinking dropped or turned into
//     a budget for a model without it, an effort the model lacks dropped, ...): the options are sent as the
//     client wrote them, as meteor-llm's native /v1/messages relay sends them;
//   - a deployment's drop_params (deployment_drops_params: non-string texts dropped instead of refused, a tool's
//     custom field dropped) and additional_drop_params: drop_params is always off here, as on meteor-llm's native
//     /v1/messages relay;
//   - image_url URLs LiteLLM downloads (convert_url_to_base64): they are refused with a 400, only data URLs are
//     converted;
//   - an OAuth token as the deployment's key (the oauth beta merged in) and a client's OAuth token forwarded for a
//     deployment without one;
//   - the token_count_model and framing settings of LiteLLM's cost map and model_info (no Anthropic row of the
//     map sets one) and the local estimate LiteLLM falls back to without a deployment that counts.
package counttokens
