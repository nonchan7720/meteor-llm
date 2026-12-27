// Package apierror turns errors into the error responses of the APIs the proxy serves: OpenAI's
// envelope (LiteLLM's ProxyException) and Anthropic's.
package apierror

import (
	"cmp"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"strconv"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// Unauthorized is the error of a request without a valid key.
func Unauthorized(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusUnauthorized, Detail: message}
}

// Parts are the status, message and the structured detail (if any) of err. An error that is none of
// the proxy's is a bare 500: its text (a database address, ...) is for the log, not the client.
func Parts(err error) (status int, message string, fields map[string]any) {
	status, message, fields, ok := described(err)
	if !ok {
		return http.StatusInternalServerError, "Internal Server Error", nil
	}
	return status, message, fields
}

// described is Parts of one of the proxy's errors, ok false for any other error.
func described(err error) (status int, message string, fields map[string]any, ok bool) {
	return hook.Describe(err)
}

// logInternal logs err if it is none of the proxy's errors (the client sees only a bare 500).
func logInternal(err error) {
	if _, _, _, ok := described(err); !ok {
		slog.Error("request failed", "error", err)
	}
}

func orDefault(status, def int) int {
	if status == 0 {
		return def
	}
	return status
}

// OpenAIBody is err as an OpenAI error body, and its status.
func OpenAIBody(err error) (int, map[string]any) {
	status, message, fields := Parts(err)
	e := map[string]any{
		"message": message,
		"type":    openAIType(status),
		"param":   nil,
		"code":    strconv.Itoa(status),
	}
	if he, ok := errors.AsType[*hook.HTTPError](err); ok && he.Param != "" {
		e["param"] = he.Param
	}
	if se, ok := errors.AsType[*hook.ServiceError](err); ok {
		if se.Param != "" {
			e["param"] = se.Param
		}
		// the type the exception LiteLLM raises carries, else the one its status stands for
		e["type"] = cmp.Or(exceptionType(se.Class), se.Type, providerType(status))
	}
	if pe, ok := errors.AsType[*hook.ProxyError](err); ok {
		if pe.Type != "" {
			e["type"] = pe.Type
		}
		if pe.Param != "" {
			e["param"] = pe.Param
		}
	}
	if fields != nil {
		e["provider_specific_fields"] = fields
	}
	return status, map[string]any{"error": e}
}

// WriteOpenAI writes err as an OpenAI error response.
func WriteOpenAI(w http.ResponseWriter, err error) {
	if writeProviderError(w, err, openAIProviderBody) {
		return
	}
	logInternal(err)
	status, body := OpenAIBody(err)
	WriteJSON(w, status, body)
}

// WriteStream writes err as LiteLLM's proxy answers a stream that fails before its first event is out,
// on any API: an OpenAI error as the only event.
func WriteStream(w http.ResponseWriter, err error) {
	logInternal(err)
	status, body := OpenAIBody(err)
	data, mErr := json.Marshal(body)
	if mErr != nil {
		status, data = http.StatusInternalServerError, []byte(`{"error":{}}`)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(status)
	_, _ = w.Write(append(sse.Encode("", data), sse.Encode("", []byte("[DONE]"))...))
}

// AnthropicBody is err as an Anthropic error body, and its status.
func AnthropicBody(err error) (int, map[string]any) {
	status, message, fields := Parts(err)
	e := map[string]any{"type": anthropicType(status), "message": message}
	if _, ok := errors.AsType[*hook.HTTPError](err); ok && fields != nil {
		e["provider_specific_fields"] = fields
	}
	return status, map[string]any{"type": "error", "error": e}
}

// WriteAnthropic writes err as an Anthropic error response.
func WriteAnthropic(w http.ResponseWriter, err error) {
	if writeProviderError(w, err, nil) {
		return
	}
	logInternal(err)
	status, body := AnthropicBody(err)
	WriteJSON(w, status, body)
}

// writeProviderError writes the provider's own error response, if err carries one, as body (if
// set) makes it the client's.
func writeProviderError(w http.ResponseWriter, err error, body func(*hook.ServiceError) []byte) bool {
	e, ok := errors.AsType[*hook.ServiceError](err)
	if !ok || e.Body == nil {
		return false
	}
	raw := e.Body
	if body != nil {
		raw = body(e)
	}
	maps.Copy(w.Header(), e.Header)
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(orDefault(e.StatusCode, http.StatusInternalServerError))
	_, _ = w.Write(raw)
	return true
}

// openAIProviderBody is the provider's OpenAI error response as LiteLLM's proxy answers it: typed
// as the exception it raises for the failure, when that exception carries its own type (see
// exceptionType); as the provider sent it otherwise.
func openAIProviderBody(e *hook.ServiceError) []byte {
	t := exceptionType(e.Class)
	if t == "" {
		return e.Body
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(e.Body, &body) != nil {
		return e.Body
	}
	var detail map[string]json.RawMessage
	if json.Unmarshal(body["error"], &detail) != nil || detail == nil {
		return e.Body
	}
	detail["type"], _ = json.Marshal(t)
	body["error"], _ = json.Marshal(detail)
	raw, err := json.Marshal(body)
	if err != nil {
		return e.Body
	}
	return raw
}

// providerType is the type of a provider's failure whose exception carries none, as LiteLLM's proxy
// types it by its status (openai_error_type_for_status).
func providerType(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	}
	if status < http.StatusInternalServerError {
		return "invalid_request_error"
	}
	return "internal_server_error"
}

// exceptionType is the type LiteLLM's exception for a provider's failure of class carries, which its
// proxy answers in place of the provider's or the status's (openai_error_type): a RateLimitError's
// throttling_error, an InternalServerError's internal_server_error. Empty for a class whose
// exception carries none of its own.
func exceptionType(class string) string {
	switch class {
	case "RateLimitError":
		return "throttling_error"
	case "InternalServerError":
		return "internal_server_error"
	}
	return ""
}

// WriteJSON writes v as JSON with the given status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func openAIType(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "auth_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	}
	if status >= 400 && status < 500 {
		return "invalid_request_error"
	}
	return "api_error"
}

func anthropicType(status int) string {
	switch status {
	case http.StatusPaymentRequired:
		return "billing_error"
	case http.StatusRequestTimeout:
		return "api_error"
	case http.StatusConflict:
		return "conflict_error"
	case http.StatusGatewayTimeout:
		return "timeout_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case 529:
		return "overloaded_error"
	}
	if status >= 400 && status < 500 {
		return "invalid_request_error"
	}
	return "api_error"
}
