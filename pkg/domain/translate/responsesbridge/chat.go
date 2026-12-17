package responsesbridge

import (
	"maps"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// The bridge to a chat backend: LiteLLM sends a Responses request to a provider it reaches with
// Chat Completions (Bedrock's Converse) by way of the Chat Completions pivot, whose request and
// response the provider's chat transformation turns into its own. These are the two ends of the
// pivot; the provider's transformation sits between them.

// ToChatRequest is the Chat Completions pivot of a Responses request
// (transform_responses_api_request_to_chat_completion_request): its messages, and its parameters
// for the provider's map_openai_params. The fields litellm.responses() does not name go with the
// parameters as they are (_bridge_kwargs), under the translated ones; a Responses field the bridge
// cannot translate is refused, naming the provider and model as LiteLLM does.
func ToChatRequest(body map[string]any, provider, model string) (messages []any, chat map[string]any, err error) {
	req := pyvalue.CloneObject(body)
	kwargs, err := rbBridgeKwargs(req, provider, model)
	if err != nil {
		return nil, nil, err
	}
	if pyvalue.Truthy(req["previous_response_id"]) {
		return nil, nil, rbExcluded("previous_response_id", "previous_response_id")
	}
	if pyvalue.Truthy(req["context_management"]) {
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
	chat = rbChatParams(req, plan)
	maps.Copy(kwargs, chat)
	return messages, kwargs, nil
}

// rbBridgeKwargs is _bridge_kwargs with no Responses API config for the provider and drop_params off:
// the fields of req litellm.responses() takes as **kwargs, less client_metadata, or the refusal of the
// untranslatable Responses fields among them that are not null.
func rbBridgeKwargs(req map[string]any, provider, model string) (map[string]any, error) {
	kwargs := map[string]any{}
	var untranslatable []string
	for k, v := range req {
		switch {
		case slices.Contains(rbNamedParams, k), slices.Contains(rbNeverBridged, k):
		case slices.Contains(rbUntranslatable, k):
			if v != nil {
				untranslatable = append(untranslatable, k)
			}
		default:
			kwargs[k] = v
		}
	}
	if len(untranslatable) == 0 {
		return kwargs, nil
	}
	slices.Sort(untranslatable)
	fields := make([]any, len(untranslatable))
	for i, f := range untranslatable {
		fields[i] = f
	}
	return nil, rbInvalidRequest(chatparams.Refusal(provider, model, fields,
		"The Responses API to chat completions bridge cannot translate them."), "")
}

// FromChatResponse is the Responses response of a chat response (a ModelResponse dumped, as the
// provider's transformation gives it). req is the client's Responses request; requestModel the model
// name the client asked for.
func FromChatResponse(resp, req map[string]any, requestModel string) map[string]any {
	model := requestModel
	if model == "" {
		model = pyvalue.TextOr(resp["model"], "")
	}
	return rbResponseBody(rbFromChatResponse(resp), pyvalue.CloneObject(req), model)
}

// rbFromChatResponse reads the first choice and the usage of a chat response.
func rbFromChatResponse(resp map[string]any) *rbChatResult {
	result := &rbChatResult{id: pyvalue.TextOr(resp["id"], "")}
	choices, _ := pyvalue.Array(resp["choices"])
	if len(choices) > 0 {
		choice, _ := pyvalue.Object(choices[0])
		message, _ := pyvalue.Object(choice["message"])
		if content, ok := pyvalue.Text(message["content"]); ok {
			result.content = &content
		}
		if calls, ok := pyvalue.Array(message["tool_calls"]); ok {
			for _, c := range calls {
				if call, ok := pyvalue.Object(c); ok {
					result.toolCalls = append(result.toolCalls, call)
				}
			}
		}
		if reasoning, ok := pyvalue.Text(message["reasoning_content"]); ok {
			result.reasoningContent = &reasoning
		}
		result.thinkingBlocks, _ = pyvalue.Array(message["thinking_blocks"])
		result.finishReason = pyvalue.TextOr(choice["finish_reason"], "stop")
	}
	if usage, ok := pyvalue.Object(resp["usage"]); ok {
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
	if details, ok := pyvalue.Object(usage["prompt_tokens_details"]); ok {
		u.cacheRead = rbUsageCount(details["cached_tokens"])
		write := details["cache_write_tokens"]
		if rbUsageCount(write) == 0 {
			write = details["cache_creation_tokens"]
		}
		u.cacheCreation = rbUsageCount(write)
	}
	if details, ok := pyvalue.Object(usage["completion_tokens_details"]); ok {
		if n, ok := pyvalue.Integer(details["reasoning_tokens"]); ok {
			u.reasoningTokens = &n
		}
		if n, ok := pyvalue.Integer(details["text_tokens"]); ok {
			u.textTokens = &n
		}
	}
	return u
}

// rbChatChunkOf reads the first choice's delta of a chat chunk (a ModelResponseStream dumped).
func rbChatChunkOf(chunk map[string]any) *rbChatChunk {
	c := &rbChatChunk{}
	choices, _ := pyvalue.Array(chunk["choices"])
	if len(choices) == 0 {
		return c
	}
	choice, _ := pyvalue.Object(choices[0])
	delta, _ := pyvalue.Object(choice["delta"])
	c.content, _ = pyvalue.Text(delta["content"])
	if calls, ok := pyvalue.Array(delta["tool_calls"]); ok && len(calls) > 0 {
		call, _ := pyvalue.Object(calls[0])
		function, _ := pyvalue.Object(call["function"])
		tc := &rbToolCallDelta{}
		tc.id, tc.hasID = pyvalue.Text(call["id"])
		tc.name, _ = pyvalue.Text(function["name"])
		tc.arguments, _ = pyvalue.Text(function["arguments"])
		if i, ok := pyvalue.Integer(call["index"]); ok {
			tc.index = int(i)
		}
		c.toolCall = tc
	}
	if reasoning, ok := pyvalue.Text(delta["reasoning_content"]); ok {
		c.reasoningContent = &reasoning
	}
	if blocks, ok := pyvalue.Array(delta["thinking_blocks"]); ok {
		for _, b := range blocks {
			if block, ok := pyvalue.Object(b); ok {
				c.thinkingBlocks = append(c.thinkingBlocks, block)
			}
		}
	}
	if fields, ok := pyvalue.Object(delta["provider_specific_fields"]); ok {
		c.fields = fields
	}
	c.refusal, _ = pyvalue.Text(delta["refusal"])
	c.finishReason, _ = pyvalue.Text(choice["finish_reason"])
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
	return &ChatStream{s: NewResponsesStream(body, requestModel, requestModel).(*rbResponsesStream)}
}

// Chunk translates one chunk.
func (c *ChatStream) Chunk(chunk map[string]any, emit translate.Emit) {
	s := c.s
	if s.ended {
		return
	}
	if usage, ok := pyvalue.Object(chunk["usage"]); ok {
		s.parser.usage = rbChatUsageOf(usage)
	}
	if model, ok := pyvalue.Text(chunk["model"]); ok && model != "" {
		s.servedModel = model
	}
	cc := rbChatChunkOf(chunk)
	if cc.finishReason != "" && !cc.carries() {
		// Converse's usage comes in the chunk after the finish (its metadata event): the finish waits
		// for it, as LiteLLM's stream wrapper holds the finish back until the stream ends
		s.receivedFinish = cc.finishReason
		return
	}
	s.feed(cc, emit)
}

// Fail ends the stream with response.failed: the provider's stream raised an error of the status
// and message LiteLLM's exception mapping gives it.
func (c *ChatStream) Fail(emit translate.Emit, status int, message string) {
	if !c.s.ended {
		c.s.fail(emit, FailureCode(status), message)
	}
}

// rbFailureCodes are the codes of LiteLLM's _CLIENT_ERROR_CODES.
var rbFailureCodes = map[int]string{
	401: "authentication_error", 403: "permission_error", 404: "not_found_error", 408: "request_timeout",
	429: "rate_limit_exceeded",
}

// FailureCode is LiteLLM's _response_error_code of a mapped exception of the status (its proxy's
// responses_failure_error): the client error's code, or server_error.
func FailureCode(status int) string {
	if status < 400 || status >= 500 {
		return "server_error"
	}
	if code, ok := rbFailureCodes[status]; ok {
		return code
	}
	return "invalid_request_error"
}

// Close ends the stream.
func (c *ChatStream) Close(emit translate.Emit) error {
	return c.s.Close(emit)
}
