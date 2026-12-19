// Package messageschat serves the Anthropic Messages API from a model reached through OpenAI Chat Completions: it
// translates a Messages request into Chat Completions messages and parameters (RequestToChat) and the Chat
// Completions reply back into a Messages response (ResponseFromChat), as LiteLLM's
// LiteLLMMessagesToCompletionTransformationHandler and LiteLLMAnthropicMessagesAdapter do, and translates the Chat
// Completions stream into the Messages API's server-sent events (NewStreamWrapper), as LiteLLM's
// AnthropicStreamWrapper with its _CombinedChunkSplitter does.
//
// The target is a Bedrock model LiteLLM reaches through Converse (Amazon Nova, Meta Llama, Mistral, and Claude where
// a deployment routes it that way): custom_llm_provider is "bedrock"; or an Azure OpenAI deployment
// (custom_llm_provider "azure", the model "azure/<deployment>"), which LiteLLM serves the same way, without what is
// Bedrock's alone (tool_use ids renamed for Bedrock's pattern, mcp_servers stripped), and with what Azure's cost-map
// entries answer: the reasoning efforts a deployment takes (see package azurechat) and the prompt_cache_key of
// Claude Code's session. The Chat Completions to Converse step, and the Chat Completions call to Azure, are other
// packages'.
//
// The request side follows LiteLLM's whole path from litellm.anthropic.messages.acreate to the acompletion call,
// including its order of checks: the missing max_tokens and messages arguments, metadata that is not an object, the
// native message preparation (non-string user and system text rejected, empty text and empty unsigned thinking
// blocks stripped, tool_use and tool_result ids sanitized, unencrypted web search results flattened into text),
// metadata validation, message threads (refused as neither Bedrock nor Azure has any), audio output, malformed text and tool_result
// text, client-side compaction blocks (the summary prepended to the system prompt), MCP servers (refused on Bedrock without
// drop_params, passed on to Azure), unsignable thinking stripped for Claude targets, and the translation itself: messages (images,
// documents, tool results, replayed thinking, encrypted reasoning dropped, mid-conversation system turns), the system
// prompt with Claude Code's billing header removed, tools (truncated names, web search as web_search_options,
// provider-native and OpenAI-shaped tools passed through, eager_input_streaming, cache_control for Claude targets),
// tool_choice, thinking and output_config.effort as reasoning_effort, output_format as a strict json_schema
// response_format, stop sequences, metadata.user_id as user (with Claude Code's session as Azure's prompt_cache_key), stream_options with include_usage when streaming, and
// the forwarding of request fields LiteLLM does not know. Errors are *hook.HTTPError values with the status LiteLLM's
// proxy answers (ProxyBaseLLMRequestProcessing.handle_llm_api_exception) and the class of LiteLLM's exception, if it
// raises one of its own; the message is meteor-llm's.
//
// The response side covers compaction blocks, thinking and redacted thinking (reasoning_content as an unsigned
// thinking block), text, refusals (message.refusal or the provider's refusal, with stop_details), tool_use blocks
// (the client's tool name restored, the thought signature split off the call id, truncated arguments repaired),
// pause_turn and refusal stop reasons the provider parked in provider_specific_fields, and usage with cache reads,
// cache writes and web search requests. The model reported is the client's, as the proxy restamps it.
//
// The stream side sends message_start first (a fresh msg_ id, the client's model, zero usage), then splits chunks
// as _CombinedChunkSplitter does (content and finish_reason in one chunk, several payload kinds in one delta,
// several thinking blocks in one delta, signed thinking chunks that still carry text, parallel tool calls held and
// written whole one after another) and runs AnthropicStreamWrapper's state machine over them: one content block
// per text, thinking, redacted thinking or tool_use run, blank deltas skipped, an empty signature_delta before a
// thinking block that closes unsigned, and the message_delta held until the usage chunk merges into it, then
// message_stop.
//
// LiteLLM's behaviour is followed with drop_params off (the proxy's default).
//
// Not ported:
//   - the context_management polyfill (clear_tool_uses, clear_thinking, compaction edits); context_management is
//     ignored, and the polyfill's compaction block and iteration usage are never added;
//   - the advisor tool and LiteLLM's MCP gateway tools; a request carrying one answers 400;
//   - safeguards, message threads (refused as LiteLLM refuses them for Bedrock and Azure), retries on rejected reasoning,
//     router fallbacks, the response cache and the pre-request hooks (web search interception);
//   - deferred tools and their emulation from model_info;
//   - server tool blocks in responses (provider_specific_fields.server_tool_calls with their results) and
//     reasoning_items turned into thinking blocks;
//   - lookups in LiteLLM's model cost map for Bedrock: reasoning efforts are always normalized (max and xhigh to
//     high, minimal to low); cache_control_injection_points are never applied;
//   - drop_params and additional_drop_params, which are always off; the empty-user-turn fix (Gemini only);
//   - in the stream: the initial input-token estimate (message_start reports zero input tokens), usage carried in
//     a chunk's hidden params, and the mid-stream error event LiteLLM writes when its stream raises.
//
// Approximations:
//   - Go maps keep no key order, so where LiteLLM follows insertion order (json.dumps of tool input and of
//     error bodies, repr of objects, the "required" list of a strict schema) keys are sorted;
//   - JSON is read as Go reads it: NaN and Infinity are not accepted, and the error text in the message for tool
//     arguments that cannot be repaired is Go's, not Python's;
//   - whitespace is Python's (str.strip), but booleans used as integer indexes are not read as 0 and 1;
//   - LiteLLM's stream raises (and ends with an error event) on a thinking block that fails validation or on a
//     tool call whose fields have the wrong types; here such values are read as missing.
package messageschat
