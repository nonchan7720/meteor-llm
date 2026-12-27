// Package cachereplay replays a response LiteLLM's response cache holds as the stream LiteLLM's
// proxy sends for a stream=true request that hits the cache, byte for byte: the events a client
// gets, which a proxy writes as they are (sse.Event's Raw).
//
// It ports, from LiteLLM (the version test/compat/harness_test.go pins):
//
//   - Chat Completions (Chat): LLMCachingHandler._convert_cached_stream_response
//     (litellm/caching/caching_handler.py), convert_to_streaming_response_async and its replay
//     helpers _replay_frames, _replay_chunks, _first_replay_delta and _replayed_usage
//     (litellm/litellm_core_utils/llm_response_utils/convert_dict_to_response.py), and what
//     CustomStreamWrapper (custom_llm_provider "cached_response",
//     litellm/litellm_core_utils/streaming_handler.py) and the proxy's async_data_generator
//     (_restamp_streaming_chunk_model, litellm/proxy/proxy_server.py) do to those chunks. The chunks
//     are made here rather than through package chatstream: the wrapper's handling of a cached
//     response (the replay's own created, a finish chunk with an empty delta, the usage chunk of the
//     stored usage) is not that of a provider's stream, and the chunks keep LiteLLM's field order.
//   - Responses API (Responses): CachedResponsesAPIStreamingIterator and
//     build_synthetic_response_events, with opening_item_payload, opening_part_payload,
//     _add_text_like_part_events and _build_content_part_done_event
//     (litellm/responses/streaming_iterator.py), and the proxy's model restamp of each event and of
//     the response it carries.
//   - Messages API (Messages): CachedAnthropicMessagesStreamIterator and get_cached_stream_events
//     (litellm/llms/anthropic/messages/native/response_cache.py), with AnthropicStreamModelRestamper
//     (litellm/proxy/anthropic_endpoints/streaming_model_restamp.py).
//
// The proxy's restamps of the model (RestampResponsesEvent, MessagesRestamper) are those it does to
// every stream it sends, and the proxy uses them on the streams of providers too.
//
// The goldens (testdata/*.json) are LiteLLM's proxy itself, run by testdata/gen/gen.py: each case
// is the entry its cache stored for a stream and the body it sent for the same request on the
// cache hit that followed.
//
// What the caller supplies: the model the client asked for, the time of the replay (Chat), and the
// bill (Cost) the proxy writes into the usage, which it prices from the replayed usage. The key
// order of the stored JSON is kept wherever LiteLLM keeps the stored response's: LiteLLM stores a
// response in its models' field order, so a response stored by LiteLLM, or in that order, replays
// byte for byte; the envelope of every chunk and event, a chat delta, its tool calls and the chat
// usage are written in LiteLLM's order whatever the stored one.
//
// Not ported:
//   - a stored chat response without usage: LiteLLM counts its tokens for the usage chunk; this
//     package sends no usage chunk then. A chat stream LiteLLM stores always has its usage.
//   - in a chat replay: the phases of a content LiteLLM's Responses bridge assembled
//     (phased_message_texts), vLLM's prompt and choice fields (prompt_token_ids, prompt_text,
//     token_ids), custom tool calls, a made-up id for a stored response without one, the logprobs of
//     a response with several choices and the finish of a choice that has no finish_reason; and the
//     replay of a text completion.
//   - in a Responses replay: LiteLLM validates the output items as typed models and dumps an item
//     its models do not take (a field they reject) as a dict, keeping its nulls in
//     response.completed; this package drops the nulls of every item as of a typed one. A cache
//     entry of the Responses API that holds a chat.completion (_is_chat_completion_cached_dict),
//     which LiteLLM replays as Chat Completions chunks, is the caller's to send to Chat. The
//     re-encryption of the response id per user (ResponsesIDSecurity) is the proxy's.
package cachereplay
