package responsesbridge

import (
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
)

// The bridge to a chat backend: LiteLLM sends a Responses request to a provider it reaches with
// Chat Completions (Bedrock's Converse) by way of the Chat Completions pivot, whose request and
// response the provider's chat transformation turns into its own. These are the two ends of the
// pivot; the provider's transformation sits between them.

// ToChatRequest is the Chat Completions pivot of a Responses request
// (transform_responses_api_request_to_chat_completion_request): its messages, and its parameters
// for the provider's map_openai_params.
func ToChatRequest(body map[string]any) (messages []any, chat map[string]any, err error) {
	req := rbCloneObject(body)
	if rbTruthy(req["previous_response_id"]) {
		return nil, nil, rbExcluded("previous_response_id", "previous_response_id")
	}
	if rbTruthy(req["context_management"]) {
		return nil, nil, rbExcluded("context_management", "context_management")
	}
	if err := rbCheckMessageRoles(req["input"]); err != nil {
		return nil, nil, err
	}
	plan, err := rbPlanTools(req["tools"])
	if err != nil {
		return nil, nil, err
	}
	pivot, err := rbInputToMessages(req, plan)
	if err != nil {
		return nil, nil, err
	}
	messages = make([]any, len(pivot))
	for i, m := range pivot {
		messages[i] = m
	}
	return messages, rbChatParams(req, plan), nil
}

// FromChatResponse is the Responses response of a chat response (a ModelResponse dumped, as the
// provider's transformation gives it). req is the client's Responses request; requestModel the model
// name the client asked for.
func FromChatResponse(resp, req map[string]any, requestModel string) map[string]any {
	model := requestModel
	if model == "" {
		model = rbTextOr(resp["model"], "")
	}
	return rbResponseBody(rbFromChatResponse(resp), rbCloneObject(req), model)
}

// rbFromChatResponse reads the first choice and the usage of a chat response.
func rbFromChatResponse(resp map[string]any) *rbChatResult {
	result := &rbChatResult{id: rbTextOr(resp["id"], "")}
	choices, _ := rbArray(resp["choices"])
	if len(choices) > 0 {
		choice, _ := rbObject(choices[0])
		message, _ := rbObject(choice["message"])
		if content, ok := rbText(message["content"]); ok {
			result.content = &content
		}
		if calls, ok := rbArray(message["tool_calls"]); ok {
			for _, c := range calls {
				if call, ok := rbObject(c); ok {
					result.toolCalls = append(result.toolCalls, call)
				}
			}
		}
		if reasoning, ok := rbText(message["reasoning_content"]); ok {
			result.reasoningContent = &reasoning
		}
		result.thinkingBlocks, _ = rbArray(message["thinking_blocks"])
		result.finishReason = rbTextOr(choice["finish_reason"], "stop")
	}
	if usage, ok := rbObject(resp["usage"]); ok {
		result.usage = rbChatUsageOf(usage)
	}
	return result
}

// rbChatUsageOf reads a chat response's Usage.
func rbChatUsageOf(usage map[string]any) *rbChatUsage {
	u := &rbChatUsage{
		promptTokens:     rbUsageCount(usage["prompt_tokens"]),
		completionTokens: rbUsageCount(usage["completion_tokens"]),
	}
	if details, ok := rbObject(usage["prompt_tokens_details"]); ok {
		u.cacheRead = rbUsageCount(details["cached_tokens"])
		write := details["cache_write_tokens"]
		if rbUsageCount(write) == 0 {
			write = details["cache_creation_tokens"]
		}
		u.cacheCreation = rbUsageCount(write)
	}
	if details, ok := rbObject(usage["completion_tokens_details"]); ok {
		if n, ok := rbInteger(details["reasoning_tokens"]); ok {
			u.reasoningTokens = &n
		}
		if n, ok := rbInteger(details["text_tokens"]); ok {
			u.textTokens = &n
		}
	}
	return u
}

// rbChatChunkOf reads the first choice's delta of a chat chunk (a ModelResponseStream dumped).
func rbChatChunkOf(chunk map[string]any) *rbChatChunk {
	c := &rbChatChunk{}
	choices, _ := rbArray(chunk["choices"])
	if len(choices) == 0 {
		return c
	}
	choice, _ := rbObject(choices[0])
	delta, _ := rbObject(choice["delta"])
	c.content, _ = rbText(delta["content"])
	if calls, ok := rbArray(delta["tool_calls"]); ok && len(calls) > 0 {
		call, _ := rbObject(calls[0])
		function, _ := rbObject(call["function"])
		tc := &rbToolCallDelta{}
		tc.id, tc.hasID = rbText(call["id"])
		tc.name, _ = rbText(function["name"])
		tc.arguments, _ = rbText(function["arguments"])
		if i, ok := rbInteger(call["index"]); ok {
			tc.index = int(i)
		}
		c.toolCall = tc
	}
	if reasoning, ok := rbText(delta["reasoning_content"]); ok {
		c.reasoningContent = &reasoning
	}
	if blocks, ok := rbArray(delta["thinking_blocks"]); ok {
		for _, b := range blocks {
			if block, ok := rbObject(b); ok {
				c.thinkingBlocks = append(c.thinkingBlocks, block)
			}
		}
	}
	if fields, ok := rbObject(delta["provider_specific_fields"]); ok {
		c.fields = fields
	}
	c.refusal, _ = rbText(delta["refusal"])
	c.finishReason, _ = rbText(choice["finish_reason"])
	return c
}

// ChatStream translates a chat backend's stream (its chunks, ModelResponseStream dumped as the
// provider's chunk parser gives them) into the Responses API's events.
type ChatStream struct {
	s *rbResponsesStream
}

// NewChatStream is the stream answering a Responses request (body is the client's request;
// requestModel the model name the client asked for).
func NewChatStream(body map[string]any, requestModel string) *ChatStream {
	return &ChatStream{s: NewResponsesStream(body, requestModel).(*rbResponsesStream)}
}

// Chunk translates one chunk.
func (c *ChatStream) Chunk(chunk map[string]any, emit translate.Emit) {
	s := c.s
	if s.ended {
		return
	}
	if usage, ok := rbObject(chunk["usage"]); ok {
		s.parser.usage = rbChatUsageOf(usage)
	}
	if model, ok := rbText(chunk["model"]); ok && model != "" {
		s.servedModel = model
	}
	s.feed(rbChatChunkOf(chunk), emit)
}

// Fail ends the stream with response.failed: the provider's stream raised.
func (c *ChatStream) Fail(emit translate.Emit, message string) {
	if !c.s.ended {
		c.s.fail(emit, message)
	}
}

// Close ends the stream.
func (c *ChatStream) Close(emit translate.Emit) error {
	return c.s.Close(emit)
}
