package responsesbridge

import (
	"maps"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// The bridge to a chat backend: LiteLLM sends a Responses request to a provider it reaches with
// Chat Completions (Bedrock's Converse) by way of the Chat Completions pivot, whose request and
// response the provider's chat transformation turns into its own. These are the two ends of the
// pivot; the provider's transformation sits between them.

// ToChatRequest is the Chat Completions pivot of a Responses request
// (transform_responses_api_request_to_chat_completion_request): its messages, and its parameters
// for the provider's map_openai_params. The fields litellm.responses() does not name go with the
// parameters as they are (_bridge_kwargs), under the translated ones, and so does its extra_body, which
// is one more field to completion(); a Responses field the bridge cannot translate is refused, naming
// the provider and model as LiteLLM does.
func ToChatRequest(body map[string]any, provider, model string) (messages []any, chat map[string]any, err error) {
	req := jsonvalue.CloneObject(body)
	kwargs, err := bridgedKwargs(req, provider, model, false)
	if err != nil {
		return nil, nil, err
	}
	if jsonvalue.Truthy(req["previous_response_id"]) {
		return nil, nil, excluded("previous_response_id", "previous_response_id")
	}
	if jsonvalue.Truthy(req["context_management"]) {
		return nil, nil, excluded("context_management", "context_management")
	}
	items, _ := jsonvalue.Array(req["input"])
	for _, v := range items {
		item, _ := jsonvalue.Object(v)
		if _, isStr := item["role"].(string); !isStr && jsonvalue.Truthy(item["role"]) {
			// the provider's transformation refuses the message; one without a role is the user's
			return nil, nil, hook.RefusedAt(hook.RefusedUnsent,
				translate.BadRequest("cannot translate a message with the role "+describe(item["role"])))
		}
	}
	plan, err := planChatTools(req["tools"], "mcp")
	if err != nil {
		return nil, nil, unconverted(err)
	}
	pivot, err := inputToMessages(req, plan)
	if err != nil {
		return nil, nil, unconverted(err)
	}
	messages = make([]any, len(pivot))
	for i, m := range pivot {
		messages[i] = m
	}
	chat = chatParams(req, plan)
	maps.Copy(kwargs, chat)
	if extra := req["extra_body"]; extra != nil {
		kwargs["extra_body"] = extra
	}
	return messages, kwargs, nil
}

// bridgedKwargs is _bridge_kwargs with no Responses API config for the provider: the fields of req
// litellm.responses() takes as **kwargs, less client_metadata, or the refusal of the untranslatable
// Responses fields among them that are not null; with drop, those are left out instead.
// One the call allows (allowed_openai_params) goes with the kwargs.
func bridgedKwargs(req map[string]any, provider, model string, drop bool) (map[string]any, error) {
	kwargs := map[string]any{}
	allowed := chatparams.Allowed(req)
	var untranslatable []string
	for k, v := range req {
		switch {
		case slices.Contains(namedParams, k), slices.Contains(neverBridged, k):
		case slices.Contains(untranslatableFields, k) && !slices.Contains(allowed, k):
			if v != nil {
				untranslatable = append(untranslatable, k)
			}
		default:
			kwargs[k] = v
		}
	}
	if len(untranslatable) == 0 || drop {
		return kwargs, nil
	}
	slices.Sort(untranslatable)
	// LiteLLM raises it as an UnsupportedParamsError of the provider
	return nil, unsupportedOfProvider("the Responses API to Chat Completions bridge cannot translate " +
		strings.Join(untranslatable, ", ") + " for " + provider + " model " + model)
}

// FromChatResponse is the Responses response of a chat response (a ModelResponse dumped, as the
// provider's transformation gives it). req is the client's Responses request; requestModel the model
// name the client asked for.
func FromChatResponse(resp, req map[string]any, requestModel string) map[string]any {
	model := requestModel
	if model == "" {
		model = jsonvalue.TextOr(resp["model"], "")
	}
	return responseBody(fromChatResponse(resp), jsonvalue.CloneObject(req), model)
}

// fromChatResponse reads the first choice and the usage of a chat response.
func fromChatResponse(resp map[string]any) *chatResult {
	result := &chatResult{id: jsonvalue.TextOr(resp["id"], "")}
	choices, _ := jsonvalue.Array(resp["choices"])
	if len(choices) > 0 {
		choice, _ := jsonvalue.Object(choices[0])
		message, _ := jsonvalue.Object(choice["message"])
		if content, ok := jsonvalue.Text(message["content"]); ok {
			result.content = &content
		}
		if calls, ok := jsonvalue.Array(message["tool_calls"]); ok {
			for _, c := range calls {
				if call, ok := jsonvalue.Object(c); ok {
					result.toolCalls = append(result.toolCalls, call)
				}
			}
		}
		if reasoning, ok := jsonvalue.Text(message["reasoning_content"]); ok {
			result.reasoningContent = &reasoning
		}
		result.thinkingBlocks, _ = jsonvalue.Array(message["thinking_blocks"])
		result.finishReason = jsonvalue.TextOr(choice["finish_reason"], "stop")
	}
	if usage, ok := jsonvalue.Object(resp["usage"]); ok {
		result.usage = chatUsageOf(usage)
	}
	return result
}

// chatUsageOf reads a chat response's Usage.
func chatUsageOf(usage map[string]any) *chatUsage {
	u := &chatUsage{
		promptTokens:     usageCount(usage["prompt_tokens"]),
		completionTokens: usageCount(usage["completion_tokens"]),
	}
	if details, ok := jsonvalue.Object(usage["prompt_tokens_details"]); ok {
		u.cacheRead = usageCount(details["cached_tokens"])
		write := details["cache_write_tokens"]
		if usageCount(write) == 0 {
			write = details["cache_creation_tokens"]
		}
		u.cacheCreation = usageCount(write)
	}
	if details, ok := jsonvalue.Object(usage["completion_tokens_details"]); ok {
		if n, ok := jsonvalue.Integer(details["reasoning_tokens"]); ok {
			u.reasoningTokens = &n
		}
		if n, ok := jsonvalue.Integer(details["text_tokens"]); ok {
			u.textTokens = &n
		}
	}
	return u
}

// chatChunkOf reads the first choice's delta of a chat chunk (a ModelResponseStream dumped).
func chatChunkOf(chunk map[string]any) *chatChunk {
	c := &chatChunk{}
	c.chunkFields, _ = jsonvalue.Object(chunk["provider_specific_fields"])
	choices, _ := jsonvalue.Array(chunk["choices"])
	if len(choices) == 0 {
		return c
	}
	choice, _ := jsonvalue.Object(choices[0])
	delta, _ := jsonvalue.Object(choice["delta"])
	c.content, _ = jsonvalue.Text(delta["content"])
	// every tool call of the delta, as _queue_tool_call_delta_events reads them: a replayed
	// response's delta carries them all
	calls, _ := jsonvalue.Array(delta["tool_calls"])
	for _, v := range calls {
		call, _ := jsonvalue.Object(v)
		function, _ := jsonvalue.Object(call["function"])
		tc := &toolCallDelta{}
		tc.id, tc.hasID = jsonvalue.Text(call["id"])
		tc.name, _ = jsonvalue.Text(function["name"])
		tc.arguments, _ = jsonvalue.Text(function["arguments"])
		if i, ok := jsonvalue.Integer(call["index"]); ok {
			tc.index = int(i)
		}
		c.toolCalls = append(c.toolCalls, tc)
	}
	if reasoning, ok := jsonvalue.Text(delta["reasoning_content"]); ok {
		c.reasoningContent = &reasoning
	}
	if blocks, ok := jsonvalue.Array(delta["thinking_blocks"]); ok {
		for _, b := range blocks {
			if block, ok := jsonvalue.Object(b); ok {
				c.thinkingBlocks = append(c.thinkingBlocks, block)
			}
		}
	}
	if fields, ok := jsonvalue.Object(delta["provider_specific_fields"]); ok {
		c.fields = fields
	}
	c.refusal, _ = jsonvalue.Text(delta["refusal"])
	c.finishReason, _ = jsonvalue.Text(choice["finish_reason"])
	return c
}

// ChatStream translates a chat backend's stream (its chunks, ModelResponseStream dumped as the
// provider's chunk parser gives them) into the Responses API's events.
type ChatStream struct {
	s *responsesStream
}

// NewChatStream is the stream answering a Responses request (body is the client's request;
// requestModel the model name the client asked for).
func NewChatStream(body map[string]any, requestModel string) *ChatStream {
	return &ChatStream{s: NewResponsesStream(body, requestModel, requestModel, translate.RequestOptions{DropParams: true}).(*responsesStream)}
}

// Chunk translates one chunk.
func (c *ChatStream) Chunk(chunk map[string]any, emit translate.Emit) {
	s := c.s
	if s.ended {
		return
	}
	if usage, ok := jsonvalue.Object(chunk["usage"]); ok {
		s.parser.usage = chatUsageOf(usage)
	}
	if model, ok := jsonvalue.Text(chunk["model"]); ok && model != "" {
		s.servedModel = model
	}
	cc := chatChunkOf(chunk)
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

// failureCodes are the codes of LiteLLM's _CLIENT_ERROR_CODES.
var failureCodes = map[int]string{
	401: "authentication_error", 403: "permission_error", 404: "not_found_error", 408: "request_timeout",
	429: "rate_limit_exceeded",
}

// FailureCode is LiteLLM's _response_error_code of a mapped exception of the status (its proxy's
// responses_failure_error): the client error's code, or server_error.
func FailureCode(status int) string {
	if status < 400 || status >= 500 {
		return "server_error"
	}
	if code, ok := failureCodes[status]; ok {
		return code
	}
	return "invalid_request_error"
}

// Close ends the stream.
func (c *ChatStream) Close(emit translate.Emit) error {
	return c.s.Close(emit)
}
