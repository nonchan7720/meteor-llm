// Package responsesbridge serves an OpenAI Responses API request (POST /v1/responses) from an
// Anthropic Messages upstream. It is the Go port of LiteLLM's Responses-to-Chat-Completions bridge
// (litellm/responses/litellm_completion_transformation) composed with LiteLLM's Anthropic chat
// transformation (litellm/llms/anthropic/chat/transformation.py and the anthropic_messages_pt prompt
// factory): a Responses request is turned into an internal Chat Completions pivot, the pivot into an
// Anthropic Messages request, and the Anthropic response back through the pivot into a Responses
// response. The pivot never leaves the package.
//
// The pivot's two ends are also exported (ToChatRequest, FromChatResponse, ChatStream) for a provider
// LiteLLM reaches with Chat Completions and whose chat transformation is ported elsewhere (Bedrock's
// Converse, package converse). There the fields litellm.responses() does not name go to the chat call
// as they are (_bridge_kwargs), and the Responses fields the bridge cannot translate are refused.
//
// Model capabilities (default max_tokens, adaptive thinking, sampling parameters, forced tool use,
// native structured output, ...) come from a snapshot of the Anthropic rows and the Claude
// fallback_generalizations rules of LiteLLM's model cost map. LiteLLM's drop_params and modify_params
// are taken as their defaults (False): a parameter Anthropic cannot take is rejected, never dropped.
//
// Not ported:
//   - previous_response_id and the session store behind it (rejected with a 400), cold storage;
//   - compaction items and context_management (rejected with a 400);
//   - tool_search / client tool search and MCP tools (rejected with a 400);
//   - providers other than Anthropic and Bedrock Converse, and Anthropic beta headers (only the body
//     is built);
//   - the in-process TOOL_CALLS_CACHE that rebuilds a missing function_call from a cached response;
//   - replaying the web search results of a turn Claude ran searches in: web_search_call items go
//     back as server tool calls without their results, so thinking blocks are not interleaved
//     with the searches that ran (a paused turn keeps only its last pending call, as LiteLLM does);
//   - empty_user_turn_for_model_turn_end (no empty user turn is added after a final assistant turn);
//   - http:// image and PDF downloads and PDF link probing (both need the network): every URL is
//     sent as a URL source;
//   - splitting concatenated tool-call arguments ("__concat_" ids): unparseable arguments are a 400;
//   - code_interpreter_call items for Anthropic code-execution results (those server tool calls
//     are left out of the output) and image_generation_call items;
//   - the prompt-caching cache_control cap, automatic cache-control injection points and
//     tool-call-id recovery (modify_params);
//   - in the stream (NewResponsesStream): annotation (citation) events, the accumulation of event data
//     that is not complete JSON until it parses (such data is an error here), encoded or affinity response ids, the usage billed for a client that disconnects,
//     the caller field of server tool calls, and the provider_specific_fields (the thinking blocks of
//     the chunks) of the completed response.
//
// Stream approximations: events keep the nulls LiteLLM leaves out on the wire, as the
// non-streaming response does (response.failed has none); a stream that ends before a finish
// reason, or that sends nothing, emits response.failed with the plain message "Stream ended before
// a finish_reason was received" and the stream's chatcmpl- id; an Anthropic error event is worded as
// LiteLLM's InternalServerError for every error type; data that is not a JSON object is skipped.
//
// Approximations: JSON that LiteLLM writes with Python's json.dumps (tool-call arguments, custom
// tool arguments, schema notes) keeps the key order of a decoded Go map, i.e. sorted keys;
// reasoning tokens Anthropic does not report are estimated as one token per four characters of
// visible thinking instead of with a tokenizer; Responses usage fields LiteLLM leaves null are left
// out; an Anthropic error body returned as the response is a 502; JSON parse errors quote Go's
// decoder message where LiteLLM quotes Python's.
package responsesbridge
