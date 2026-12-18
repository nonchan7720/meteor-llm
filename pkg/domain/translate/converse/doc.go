// Package converse translates between the OpenAI Chat Completions API and the AWS Bedrock
// Converse API, as LiteLLM v1.113.0 does (litellm/llms/bedrock/chat/converse_transformation.py,
// the Converse helpers of litellm/litellm_core_utils/prompt_templates/factory.py and
// AWSEventStreamDecoder.converse_chunk_parser in invoke_handler.py).
//
// The package does no I/O and holds no AWS client: the caller signs and sends the request body
// and decodes the event stream.
//
//   - MapParams is map_openai_params: Chat Completions parameters to the optional params.
//   - Request is transform_request: messages and optional params to the /converse body.
//   - Response is transform_response: a /converse body to a chat.completion.
//   - NewStream and Stream.Chunk are converse_chunk_parser: one /converse-stream event payload to
//     one chat.completion.chunk.
//
// model is the Bedrock model id without the "bedrock/" or "bedrock/converse/" route prefix:
// "anthropic.claude-sonnet-4-5-20250929-v1:0", a cross-region id ("us.", "eu.", "apac.",
// "global.", ...) or an ARN. Model capabilities come from capabilities_gen.go, a snapshot of
// LiteLLM's model cost map and Bedrock capability tables written by testdata/gen/gen.py.
//
// Errors the client caused are *hook.HTTPError with status 400 and LiteLLM's message
// ("litellm.BadRequestError: ...", "litellm.UnsupportedParamsError: ..."). Errors that LiteLLM
// raises as a plain Python exception (ValueError, KeyError) reach its client as a 500
// "litellm.APIConnectionError: ..." and do here too, without the Python traceback LiteLLM appends.
//
// # Generated values
//
// Response and Chunk set id to "chatcmpl-" plus a random uuid4 (Chunk uses messageStart's
// conversationId when the first event carries one) and created to the current Unix time, like
// LiteLLM's ModelResponse. A text reply that apply_tool_call_transformation turns into a tool call
// gets a uuid4 id. The golden tests replace these values before comparing.
//
// # Network URLs (not fetched)
//
// LiteLLM downloads these during the transform; this package refuses them with a 400 instead, and
// the caller can fetch and inline them as base64 data URLs first:
//
//   - http:// and https:// image_url / file / video_url URLs (convert_url_to_base64);
//   - s3:// URIs, which LiteLLM passes as Bedrock s3Location.
//
// # Not ported
//
//   - guardrailConfig in the optional params, with which LiteLLM wraps the trailing user turns in
//     guardContent: Request refuses it with a 400 (guarded_text parts are translated). Guardrails
//     belong to the gateway.
//   - Computer-use and other Anthropic hosted tools on Bedrock (hosted MCP tools are dropped).
//   - context_management (dropped), cache_control_injection_points, and capping the number of
//     cache points at MAX_CACHE_CONTROL_BLOCKS.
//   - Inlining "$ref" in tool schemas: a tool schema with "$ref" is a 400. Unreferenced "$defs" are
//     dropped as LiteLLM does. (Output schemas need no inlining: one whose refs all resolve to root
//     definitions without a cycle goes native as is, like LiteLLM's.)
//   - Splitting a tool call whose arguments hold several concatenated JSON objects into several
//     calls: such arguments are a 400.
//   - modify_params, user_continue_message and the assistant-prefill placeholder messages.
//   - Deployment configuration: base_model, model_info, aws_* credentials and region resolution,
//     requestMetadata from litellm_metadata.
//   - Anthropic beta headers (thinking, eager input streaming, header betas); only the
//     anthropic_beta list in additionalModelRequestFields is written.
//   - get_optional_params' check that every parameter is supported: SupportedParams returns the
//     list for the caller; provider passthrough parameters are merged by the caller.
//   - EventStreamTally's "no recognized events" case (a body whose events are all of types the
//     stream does not know), and the :event-type error statuses of a stream exception.
//
// # Approximations
//
//   - MapParams applies the OpenAI parameters in get_optional_params' signature order, as LiteLLM
//     does, and then the provider-specific ones (output_config, context_management,
//     requestMetadata, service_tier) in that fixed order, where LiteLLM keeps the client's order;
//     none of these interact.
//   - JSON serialised into strings (tool arguments, the native output schema, encrypted reasoning)
//     has sorted keys, because a decoded map[string]any has no order; Python keeps the client's
//     order. The same applies to Python reprs in error messages, where "role" and "type" come
//     first.
//   - Reasoning tokens of a <think> block found in response text are estimated as
//     ceil(characters/4); LiteLLM counts them with token_counter (tiktoken).
//   - Tool names Bedrock could not take are restored from the request's tools (the optional
//     params), not from LiteLLM's process-wide name cache.
//   - An event with NaN or Infinity (Python's json reads them, JSON has not) ends the stream with an
//     error; LiteLLM relays it.
//   - BrokenStream.Received counts the bytes the decoder read, where LiteLLM counts the network
//     chunks it fed the parser: for a body that stops decoding the two differ when more of the body
//     came in the same chunk. A connection failure other than an incomplete body carries Go's error
//     text where LiteLLM has aiohttp's.
//   - A model absent from the snapshot gets the capabilities of its family (the
//     "<family>zz-unlisted-v1:0" probe recorded by the generator) or of an unknown model.
package converse
