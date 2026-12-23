package proxy

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messagesbridge"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// nativeStream follows a provider's stream relayed as it is, for the event ending it on a failure.
type nativeStream struct {
	ct hook.CallType
	// model is the one the last event with a response named (ResponsesStreamErrorState), else the one
	// the client asked for
	model string
	// of a Responses stream: the response's id and creation time, the last sequence number
	id        string
	createdAt any
	sequence  any
}

func (n *nativeStream) see(data string) {
	if n.ct != hook.CallTypeResponses {
		return
	}
	var ev struct {
		Sequence json.RawMessage `json:"sequence_number"`
		Response *struct {
			ID        string          `json:"id"`
			Model     string          `json:"model"`
			CreatedAt json.RawMessage `json:"created_at"`
		} `json:"response"`
	}
	if json.Unmarshal([]byte(data), &ev) != nil {
		return
	}
	if ev.Sequence != nil {
		n.sequence = ev.Sequence
	}
	// the latest response's: a fallback that continued the stream sent its own
	if ev.Response != nil && ev.Response.ID != "" {
		n.id, n.createdAt = ev.Response.ID, ev.Response.CreatedAt
	}
	if ev.Response != nil && ev.Response.Model != "" {
		n.model = ev.Response.Model
	}
}

// failure is the event ending the client's stream with the exception of status and message: the
// Messages API's error event, the Responses API's response.failed (as LiteLLM's proxy formats an
// exception raised while it relays a Responses stream).
// failure is the event that ends the client's stream with the failure of status and message;
// providerCode is the code of the provider's own failure event, if one came with one.
func (n *nativeStream) failure(status int, message, providerCode string) sse.Event {
	if n.ct == hook.CallTypeCompletion {
		data, _ := translate.Marshal(chatError(status, message))
		return sse.Event{Data: string(data), Raw: append(sse.Encode("", data), sse.Encode("", chatDone)...)}
	}
	name := "error"
	var event any = messagesbridge.AnthropicError(status, message)
	if n.ct == hook.CallTypeResponses {
		name = "response.failed"
		event = map[string]any{
			"type":            name,
			"sequence_number": nextSequence(n.sequence),
			"response": map[string]any{
				"id": n.id, "object": "response", "created_at": n.createdAt, "status": "failed", "output": []any{},
				"error": map[string]any{"code": responsesbridge.FailureCode(status), "message": message},
				"model": n.model,
			},
		}
		if providerCode != "" {
			errObj := event.(map[string]any)["response"].(map[string]any)["error"].(map[string]any)
			errObj["provider_specific_fields"] = map[string]any{"code": providerCode}
		}
	}
	data, _ := translate.Marshal(event)
	return sse.Event{Name: name, Data: string(data), Raw: sse.Encode(name, data)}
}

// chatDone is the data of the event that ends a Chat Completions stream.
var chatDone = []byte("[DONE]")

// chatError is the event LiteLLM's proxy ends a Chat Completions stream with when it fails once it
// started (async_data_generator): the error as its ProxyException's dict, followed by [DONE].
func chatError(status int, message string) map[string]any {
	return map[string]any{"error": map[string]any{
		"message": message, "type": openAIErrorType(status), "param": nil, "code": strconv.Itoa(status),
	}}
}

// openAIErrorType is the type of the OpenAI error a stream fails with (openai_error_type): the type
// the exception LiteLLM maps the status to carries (a RateLimitError's throttling_error, an
// InternalServerError's internal_server_error), else the one of its status.
func openAIErrorType(status int) string {
	switch status {
	case http.StatusTooManyRequests:
		return "throttling_error"
	case http.StatusInternalServerError:
		return "internal_server_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	}
	if status < 500 {
		return "invalid_request_error"
	}
	return "internal_server_error"
}

// nextSequence is the sequence number after last, 0 when none came.
func nextSequence(last any) any {
	raw, _ := last.(json.RawMessage)
	var n int64
	if json.Unmarshal(raw, &n) != nil {
		return 0
	}
	return n + 1
}

// anthropicErrorStatus is the status each Anthropic error type stands for.
var anthropicErrorStatus = map[string]int{
	"invalid_request_error": http.StatusBadRequest,
	"authentication_error":  http.StatusUnauthorized,
	"billing_error":         http.StatusPaymentRequired,
	"permission_error":      http.StatusForbidden,
	"not_found_error":       http.StatusNotFound,
	"request_too_large":     http.StatusRequestEntityTooLarge,
	"rate_limit_error":      http.StatusTooManyRequests,
	"api_error":             http.StatusInternalServerError,
	"timeout_error":         http.StatusGatewayTimeout,
	"overloaded_error":      529,
}

// responsesErrorStatus is the status each error code of a Responses stream stands for.
var responsesErrorStatus = map[string]int{
	"invalid_request_error": http.StatusBadRequest,
	"authentication_error":  http.StatusUnauthorized,
	"permission_error":      http.StatusForbidden,
	"not_found_error":       http.StatusNotFound,
	"request_timeout":       http.StatusRequestTimeout,
	"rate_limit_exceeded":   http.StatusTooManyRequests,
}

// streamError is the error object of a failure event.
type streamError struct {
	Type    string `json:"type"`
	Code    any    `json:"code"`
	Message string `json:"message"`
}

// inBandFailure is the failure an event of the client's stream reports (the Messages API's error,
// the Responses API's response.failed or error, a Chat Completions error), nil for any other event.
func inBandFailure(ct hook.CallType, service string, data []byte) error {
	var ev struct {
		Type     string       `json:"type"`
		Code     any          `json:"code"`
		Message  string       `json:"message"`
		Error    *streamError `json:"error"`
		Response *struct {
			Error *streamError `json:"error"`
		} `json:"response"`
	}
	if json.Unmarshal(data, &ev) != nil {
		return nil
	}
	var status int
	var message string
	switch {
	case ct == hook.CallTypeCompletion && ev.Error != nil:
		status, _ = strconv.Atoi(codeOf(ev.Error.Code))
		message = ev.Error.Message
	case ct == hook.CallTypeAnthropicMessages && ev.Type == "error" && ev.Error != nil:
		status, message = anthropicErrorStatus[ev.Error.Type], ev.Error.Message
	case ct == hook.CallTypeResponses && ev.Type == "response.failed" && ev.Response != nil && ev.Response.Error != nil:
		status, message = responsesErrorStatus[codeOf(ev.Response.Error.Code)], ev.Response.Error.Message
	case ct == hook.CallTypeResponses && ev.Type == "error" && ev.Error != nil:
		status, message = responsesErrorStatus[codeOf(ev.Error.Code)], ev.Error.Message
	case ct == hook.CallTypeResponses && ev.Type == "error":
		status, message = responsesErrorStatus[codeOf(ev.Code)], ev.Message
	default:
		return nil
	}
	if status == 0 {
		status = http.StatusInternalServerError
	}
	return &hook.ServiceError{Service: service, StatusCode: status, Message: message}
}

// inBandCode is the code of a Responses stream's failure event, "" when it has none.
func inBandCode(data []byte) string {
	var ev struct {
		Code     any          `json:"code"`
		Error    *streamError `json:"error"`
		Response *struct {
			Error *streamError `json:"error"`
		} `json:"response"`
	}
	if json.Unmarshal(data, &ev) != nil {
		return ""
	}
	switch {
	case ev.Response != nil && ev.Response.Error != nil:
		return codeOf(ev.Response.Error.Code)
	case ev.Error != nil:
		return codeOf(ev.Error.Code)
	}
	return codeOf(ev.Code)
}

func codeOf(v any) string {
	s, _ := v.(string)
	return s
}
