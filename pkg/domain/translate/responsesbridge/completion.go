package responsesbridge

import (
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// The chat response a bridged stream assembled: LiteLLM's cache stores, for a streamed Responses
// call it bridged to Chat Completions, the ModelResponse its stream wrapper builds from the chat
// chunks (stream_chunk_builder), and replays a hit of it as Chat Completions chunks through the
// bridge's streaming iterator again (LLMCachingHandler._convert_cached_stream_response).

// ChatCompletion is the chat response (a ModelResponse dumped) the stream assembled from its chat
// chunks, nil until the stream completed.
func (s *responsesStream) ChatCompletion() map[string]any { return s.completion }

// ChatCompletion is the chat response (a ModelResponse dumped) the stream assembled from the
// chunks, nil until the stream completed.
func (c *ChatStream) ChatCompletion() map[string]any { return c.s.ChatCompletion() }

// modelResponse is the result dumped as a ModelResponse with the id, created and model of the
// stream: the fields a replay of it gives the bridge back (chatChunkOf), the others null.
func (r *chatResult) modelResponse(model string, created int64) map[string]any {
	message := map[string]any{"content": nil, "role": "assistant", "tool_calls": nil, "function_call": nil}
	if r.content != nil && *r.content != "" {
		message["content"] = *r.content
	}
	if r.reasoningContent != nil {
		message["reasoning_content"] = *r.reasoningContent
	}
	if len(r.thinkingBlocks) > 0 {
		message["thinking_blocks"] = r.thinkingBlocks
	}
	if len(r.toolCalls) > 0 {
		calls := make([]any, 0, len(r.toolCalls))
		for _, c := range r.toolCalls {
			calls = append(calls, c)
		}
		message["tool_calls"] = calls
	}
	if r.refusal != "" {
		message["refusal"] = r.refusal
	}
	fields := map[string]any{}
	if len(r.serverToolCalls) > 0 {
		fields["server_tool_calls"] = r.serverToolCalls
	}
	if len(r.webSearchCalls) > 0 {
		fields["web_search_calls"] = r.webSearchCalls
	}
	if r.stopReason != "" {
		fields["stop_reason"] = r.stopReason
	}
	if len(fields) > 0 {
		message["provider_specific_fields"] = fields
	}
	var finish any
	if r.finishReason != "" {
		finish = r.finishReason
	}
	resp := map[string]any{
		"id": r.id, "created": created, "model": model, "object": "chat.completion", "system_fingerprint": nil,
		"choices": []any{map[string]any{"finish_reason": finish, "index": 0, "message": message}},
	}
	if r.usage != nil {
		resp["usage"] = r.usage.dump()
	}
	return resp
}

// dump is the usage as a chat response's Usage, which chatUsageOf reads back.
func (u *chatUsage) dump() map[string]any {
	usage := map[string]any{
		"completion_tokens": u.completionTokens, "prompt_tokens": u.promptTokens,
		"total_tokens":            u.promptTokens + u.completionTokens,
		"prompt_tokens_details":   map[string]any{"cached_tokens": u.cacheRead, "cache_creation_tokens": u.cacheCreation},
		"cache_read_input_tokens": u.cacheRead, "cache_creation_input_tokens": u.cacheCreation,
	}
	completion := map[string]any{}
	if u.reasoningTokens != nil {
		completion["reasoning_tokens"] = *u.reasoningTokens
	}
	if u.textTokens != nil {
		completion["text_tokens"] = *u.textTokens
	}
	if len(completion) > 0 {
		usage["completion_tokens_details"] = completion
	}
	return usage
}

// objectList is a list of JSON objects, as the stream keeps them or as JSON decodes them (a replay
// gives the provider_specific_fields of a stored response back decoded).
func objectList(v any) []map[string]any {
	switch list := v.(type) {
	case []map[string]any:
		return list
	case []any:
		out := make([]map[string]any, 0, len(list))
		for _, it := range list {
			if o, ok := jsonvalue.Object(it); ok {
				out = append(out, o)
			}
		}
		return out
	}
	return nil
}
