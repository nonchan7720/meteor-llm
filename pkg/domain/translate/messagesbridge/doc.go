// Package messagesbridge serves the Anthropic Messages API from an OpenAI Responses API model: it translates a
// Messages request into a Responses request and the Responses reply back into a Messages response, as LiteLLM's
// LiteLLMMessagesToResponsesAPIHandler and LiteLLMAnthropicToResponsesAPIAdapter do, and translates the Responses
// API event stream into the Messages API's (NewMessagesStream), as LiteLLM's AnthropicResponsesStreamWrapper does.
//
// The request side covers text, the system prompt (sent as a leading developer message, with Claude Code's
// per-turn billing header removed), mid-conversation system messages, images, documents, tool results with
// images and documents, tools and tool_choice, web search with its domain filters, user location and max_uses, MCP
// servers with their mcp_toolset entries, thinking and output_config.effort as reasoning, structured output as a
// strict json_schema text format when the schema allows it, replayed thinking and MCP calls, OpenAI
// prompt_cache_breakpoint marks, compaction context management, metadata.user_id as user and Claude Code's session
// as prompt_cache_key, speed as the priority service tier, and LiteLLM's 400s for malformed roles and text and for
// fields the Responses API has no equivalent for. The response side covers text, refusals, reasoning (its encrypted
// content riding the thinking signature so the next turn replays it), function calls, MCP calls, stop reasons and
// usage with cache reads and writes.
//
// The stream side sends message_start first (with a fresh msg_ id, the client's model and zero usage), then text,
// refusal and thinking deltas (reasoning summaries and raw reasoning text, summary parts separated, a block opened on
// the first non-empty delta, its encrypted reasoning streamed as the signature before it closes, a whole reasoning
// item no delta streamed replayed as one block, or as a redacted_thinking block), tool_use blocks with their
// input_json_delta streamed once whether the arguments come as deltas or only whole, MCP calls as their
// mcp_tool_use and mcp_tool_result blocks, and message_delta with the stop reason and usage, then message_stop.
// response.failed and the Responses API's error event end the stream with an Anthropic error event whose type
// follows the upstream error code; a stream that ends without its terminal event closes with LiteLLM's
// incomplete-stream api_error.
//
// LiteLLM's behaviour is followed with drop_params off (the proxy's default) and reasoning auto summary off.
//
// Not ported:
//   - the context-management edits LiteLLM emulates (clear_tool_uses, clear_thinking, ...); only the
//     compaction edit the Responses API runs natively is sent;
//   - deferred tools and tool search: deferred tools are sent as plain functions (LiteLLM's "drop" mode);
//   - LiteLLM's MCP gateway, message threads, response cache, safeguards and retries;
//   - reasoning adjustments read from LiteLLM's model cost map (degrading an effort the model lacks, lowering
//     the off switch, dropping unknown efforts); the client's effort is sent as asked;
//   - the cache_control to prompt_cache_breakpoint rewrite for models that read breakpoints, which needs model
//     info; cache_control is dropped and prompt_cache_breakpoint marks the client wrote are sent as they are;
//   - preserve_system_instructions and the forwarding of conversation, truncation and unknown request fields;
//   - drop_params, which is always off;
//   - routing requests with stop_sequences to Chat Completions, as LiteLLM does; they answer 400 instead;
//   - provider branches other than OpenAI;
//   - in the stream: the client tool-search tool (tool_search_call items stream nothing), the context-management
//     edits reported on message_delta, safeguard results, the failure and billing hooks (stream_failure, partial
//     usage on a client disconnect), router fallbacks, the provider prefix LiteLLM strips from the reported model
//     (the client's model is reported as given), and the redaction of secrets in error messages.
//
// LiteLLM's Responses stream raises on response.failed and error events, and on a stream that ends without its
// terminal event, and its Messages stream reports the raised exception's message; here the error event carries the
// upstream error's own message (as LiteLLM's Messages stream does for a response.failed it reads itself) and a
// stream cut short carries LiteLLM's incomplete-stream message. Undecodable event data ends the stream with an error
// where LiteLLM skips it; an item id that is not a string is taken as missing.
//
// Go maps keep no key order, so where LiteLLM follows insertion order (the "required" list of a strict schema, an
// MCP toolset's tool names, json.dumps of tool arguments, repr of objects) keys are sorted. Values LiteLLM would
// crash on (a tools field that is not a list of objects, a tool_choice that is not an object, a compaction trigger
// that is not an integer) answer 400 here.
package messagesbridge
