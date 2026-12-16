// Package messagesbridge serves the Anthropic Messages API from an OpenAI Responses API model: it translates a
// Messages request into a Responses request and the Responses reply back into a Messages response, as LiteLLM's
// LiteLLMMessagesToResponsesAPIHandler and LiteLLMAnthropicToResponsesAPIAdapter do (non-streaming).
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
// LiteLLM's behaviour is followed with drop_params off (the proxy's default) and reasoning auto summary off.
//
// Not ported:
//   - streaming;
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
//   - provider branches other than OpenAI.
//
// Go maps keep no key order, so where LiteLLM follows insertion order (the "required" list of a strict schema, an
// MCP toolset's tool names, json.dumps of tool arguments, repr of objects) keys are sorted. Values LiteLLM would
// crash on (a tools field that is not a list of objects, a tool_choice that is not an object, a compaction trigger
// that is not an integer) answer 400 here.
package messagesbridge
