package proxy

import (
	"bytes"
	"cmp"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/midstream"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messagesbridge"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// nativeStream follows a provider's stream relayed as it is, for the event ending it on a failure.
type nativeStream struct {
	ct    hook.CallType
	model string
	// of a Responses stream: the response's id and creation time, the last sequence number, and
	// whether a response named its model
	id        string
	createdAt any
	sequence  any
	modeled   bool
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
	// the latest response's: a fallback that continued the stream sent its own (as LiteLLM's
	// ResponsesStreamErrorState, a value an event leaves out keeps the one before)
	if r := ev.Response; r != nil {
		if r.ID != "" {
			n.id = r.ID
		}
		if r.CreatedAt != nil && string(r.CreatedAt) != "null" {
			n.createdAt = r.CreatedAt
		}
		n.modeled = n.modeled || r.Model != ""
	}
}

// failure is the event that ends the client's stream with the failure of status and message: the
// Messages API's error event, the Responses API's response.failed (as LiteLLM's proxy formats an
// exception raised while it relays a Responses stream). of is the error of the provider's own failure
// event, zero without one.
func (n *nativeStream) failure(status int, message string, of reportedError) sse.Event {
	if n.ct == hook.CallTypeCompletion {
		data, _ := translate.Marshal(chatError(status, message))
		return sse.Event{Data: string(data), Raw: append(sse.Encode("", data), sse.Encode("", chatDone)...)}
	}
	name := "error"
	var event any = messagesbridge.AnthropicError(status, message)
	if n.ct == hook.CallTypeResponses {
		name = "response.failed"
		errObj := map[string]any{"code": of.clientCode(status), "message": message}
		if of.named() {
			errObj["provider_specific_fields"] = map[string]any{"code": of.code}
		}
		// the response the client's events named; before any did, LiteLLM names one of its own, made
		// now, with no model (format_failure leaves out what is None)
		response := map[string]any{
			"id": n.id, "object": "response", "created_at": n.createdAt, "status": "failed", "output": []any{},
			"error": errObj,
		}
		if n.id == "" {
			response["id"] = "resp_" + strings.ReplaceAll(ids.UUID(), "-", "")
		}
		if n.createdAt == nil {
			response["created_at"] = time.Now().Unix()
		}
		if n.modeled {
			response["model"] = n.model
		}
		event = map[string]any{"type": name, "sequence_number": nextSequence(n.sequence), "response": response}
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

// streamError is the error of a failure event as LiteLLM reads it (_error_event_fields): a message
// that is no string is written as one, a type that is none is no type, and an error that is no object
// says nothing. Code is a string, a number or another value, which is no code.
type streamError struct {
	Type    string
	Code    any
	Message any
	// Untyped is whether the error is no object or has no string as its type: LiteLLM's Messages stream
	// does not take it for a failure (parse_anthropic_error_event).
	Untyped bool
}

func (e *streamError) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return err
	}
	obj, ok := v.(map[string]any)
	if !ok {
		*e = streamError{Code: "", Untyped: true}
		return nil
	}
	*e = streamError{Code: obj["code"], Message: obj["message"]}
	if e.Type, ok = obj["type"].(string); !ok {
		e.Untyped = true
	}
	return nil
}

// text is the message as text, empty when the error has none.
func (e *streamError) text() string {
	if e.Message == nil {
		return ""
	}
	return pytext.Str(e.Message)
}

// failureEvent is an event that may report a failure: its type, its error and its response's.
type failureEvent struct {
	Type     string       `json:"type"`
	Error    *streamError `json:"error"`
	Response *struct {
		Error *streamError `json:"error"`
	} `json:"response"`
}

// flatError is the error an error event is, without an error object: its message and code are strings
// or integers (_error_event_error_object).
func flatError(data []byte) streamError {
	var e streamError
	_ = json.Unmarshal(data, &e)
	switch e.Message.(type) {
	case string, json.Number:
	default:
		e.Message = nil
	}
	e.Type = ""
	return e
}

// inBandFailure is the failure an event of the client's stream reports (the Messages API's error,
// the Responses API's response.failed or error, a Chat Completions error), nil for any other event.
func inBandFailure(ct hook.CallType, service string, data []byte) error {
	var ev failureEvent
	if json.Unmarshal(data, &ev) != nil {
		return nil
	}
	var status int
	var message string
	switch {
	case ct == hook.CallTypeCompletion && ev.Error != nil:
		status, _ = strconv.Atoi(codeOf(ev.Error.Code))
		message = ev.Error.text()
	case ct == hook.CallTypeAnthropicMessages && ev.Type == "error" && ev.Error != nil && !ev.Error.Untyped:
		status = anthropicErrorStatus[ev.Error.Type]
		var ok bool
		if message, ok = ev.Error.Message.(string); !ok {
			message = ev.Error.Type
		}
	case ct == hook.CallTypeResponses && ev.Type == "response.failed" && ev.Response != nil && ev.Response.Error != nil:
		status, message = responsesErrorStatus[codeOf(ev.Response.Error.Code)], ev.Response.Error.text()
	case ct == hook.CallTypeResponses && ev.Type == "error" && ev.Error != nil:
		status, message = responsesErrorStatus[codeOf(ev.Error.Code)], ev.Error.text()
	case ct == hook.CallTypeResponses && ev.Type == "error":
		flat := flatError(data)
		status, message = responsesErrorStatus[codeOf(flat.Code)], flat.text()
	default:
		return nil
	}
	if status == 0 {
		status = http.StatusInternalServerError
	}
	return &hook.ServiceError{Service: service, StatusCode: status, Message: message}
}

// inStreamStatus is the status LiteLLM gives each error code or type of a provider's Responses
// stream (_ERROR_CODE_HTTP_STATUS); one it does not name is a 500.
var inStreamStatus = map[string]int{
	"rate_limit_exceeded":            http.StatusTooManyRequests,
	"insufficient_quota":             http.StatusTooManyRequests,
	"resource_unavailable":           http.StatusTooManyRequests,
	"flex_unavailable":               http.StatusTooManyRequests,
	"vector_store_timeout":           http.StatusGatewayTimeout,
	"server_error":                   http.StatusInternalServerError,
	"invalid_prompt":                 http.StatusBadRequest,
	"invalid_image":                  http.StatusBadRequest,
	"invalid_image_format":           http.StatusBadRequest,
	"invalid_base64_image":           http.StatusBadRequest,
	"invalid_image_url":              http.StatusBadRequest,
	"image_too_large":                http.StatusBadRequest,
	"image_too_small":                http.StatusBadRequest,
	"image_parse_error":              http.StatusBadRequest,
	"image_content_policy_violation": http.StatusBadRequest,
	"invalid_image_mode":             http.StatusBadRequest,
	"image_file_too_large":           http.StatusBadRequest,
	"unsupported_image_media_type":   http.StatusBadRequest,
	"empty_image_file":               http.StatusBadRequest,
	"failed_to_download_image":       http.StatusBadRequest,
	"image_file_not_found":           http.StatusBadRequest,
	"invalid_request_error":          http.StatusBadRequest,
	"context_length_exceeded":        http.StatusBadRequest,
	"content_policy_violation":       http.StatusBadRequest,
	"cyber_policy":                   http.StatusBadRequest,
	"model_not_found":                http.StatusBadRequest,
}

// responsesFailure is the failure a provider's own Responses stream reports with an event.
type responsesFailure struct {
	err *hook.ServiceError
	// class and code are the exception LiteLLM maps the provider's error to, and its code
	class, code string
	// midStream is whether LiteLLM logs the MidStreamFallbackError its router handles rather than that
	// exception: it does for an error event another deployment may serve, while it logs a failed
	// response before the router sees it
	midStream bool
}

// logged is the failure as LiteLLM logs it, once it logs the provider's error.
func (f *responsesFailure) logged() error {
	se := *f.err
	se.Class, se.Code = f.class, f.code
	return &se
}

// readResponsesFailure is the failure an event of a provider's own Responses stream reports (error
// or response.failed) as LiteLLM's map_stream_error_to_exception reads it; nil for another event.
func readResponsesFailure(p llm.Provider, data []byte) *responsesFailure {
	var ev failureEvent
	if json.Unmarshal(data, &ev) != nil {
		return nil
	}
	var e streamError
	switch {
	case ev.Type == "response.failed" && ev.Response != nil:
		if ev.Response.Error != nil {
			e = *ev.Response.Error
		}
	case ev.Type == "error" && ev.Error != nil:
		e = *ev.Error
		if e.Code == nil {
			e.Code = unknownCode
		}
	case ev.Type == "error":
		e = flatError(data)
	default:
		return nil
	}
	code := errorCodeText(e.Code)
	status := inStreamStatusOf(code, e.Type)
	message := cmp.Or(e.text(), "Response API in-stream error")
	body, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message, "type": e.Type, "code": code}})
	class := llm.ProviderErrorClass(p, status, string(body))
	switch {
	case code == "context_length_exceeded":
		class = "ContextWindowExceededError"
	case code == "cyber_policy":
		class = "ContentPolicyViolationError"
	case class == "UnprocessableEntityError":
		class = "BadRequestError"
	}
	if class == "Timeout" {
		code = "" // raised without the provider's code
	}
	return &responsesFailure{
		err:   &hook.ServiceError{Service: string(p), StatusCode: status, Message: message},
		class: class, code: code,
		midStream: ev.Type == "error" && (midstream.Continuable(status) || class == "ContentPolicyViolationError"),
	}
}

// inStreamStatusOf is LiteLLM's _status_code_for_error_fields: a rate limit first, then the status
// of the code, else of the type.
func inStreamStatusOf(code, typ string) int {
	fields := []string{code, typ}
	for _, f := range fields {
		if strings.HasPrefix(f, "rate_limit") || f == "insufficient_quota" {
			return http.StatusTooManyRequests
		}
	}
	for _, f := range fields {
		if n, err := strconv.Atoi(f); err == nil && n >= 400 && n <= 599 {
			return n
		}
		if n := inStreamStatus[f]; n != 0 {
			return n
		}
	}
	return http.StatusInternalServerError
}

// unknownCode is the code LiteLLM gives the error of an error event that has none.
const unknownCode = "unknown_error"

// uncoded are the codes LiteLLM maps to an exception that does not keep them: the failure event names
// the code of its status.
var uncoded = map[string]bool{"context_length_exceeded": true, "vector_store_timeout": true}

// reportedError is the code and the type of the error a provider's failure event reports.
type reportedError struct{ code, typ string }

// named is whether the code is a name, not a status.
func (e reportedError) named() bool {
	_, err := strconv.Atoi(e.code)
	return e.code != "" && err != nil
}

// clientCode is the code the client's failure event names (_response_error_code): that of a quota or a
// rate limit if the provider's code or, else, its type is one, else the provider's code, else the
// status's.
func (e reportedError) clientCode(status int) string {
	if uncoded[e.code] {
		return responsesbridge.FailureCode(status)
	}
	// without a code of the provider's, LiteLLM's exception has the status as its code
	for _, v := range []string{cmp.Or(e.code, strconv.Itoa(status)), e.typ} {
		switch {
		case v == "insufficient_quota":
			return v
		case v == "429" || strings.HasPrefix(v, "rate_limit"):
			return "rate_limit_exceeded"
		}
	}
	if e.named() {
		return e.code
	}
	return responsesbridge.FailureCode(status)
}

// errorCodeText is an error's code, a string or an integer, as text; "" for another value.
func errorCodeText(v any) string {
	if n, ok := v.(json.Number); ok {
		if i, ok := pytext.Int(n); ok {
			return strconv.FormatInt(i, 10)
		}
		return ""
	}
	return codeOf(v)
}

// inBandError is the error a Responses stream's failure event reports, zero when it has none.
func inBandError(data []byte) reportedError {
	var ev failureEvent
	if json.Unmarshal(data, &ev) != nil {
		return reportedError{}
	}
	switch {
	case ev.Response != nil && ev.Response.Error != nil:
		return reportedError{errorCodeText(ev.Response.Error.Code), ev.Response.Error.Type}
	case ev.Error != nil && ev.Error.Code == nil:
		return reportedError{unknownCode, ev.Error.Type}
	case ev.Error != nil:
		return reportedError{errorCodeText(ev.Error.Code), ev.Error.Type}
	}
	return reportedError{code: errorCodeText(flatError(data).Code)}
}

func codeOf(v any) string {
	s, _ := v.(string)
	return s
}
