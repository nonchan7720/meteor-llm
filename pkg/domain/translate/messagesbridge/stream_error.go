package messagesbridge

import (
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// errorCodeStatus is LiteLLM's _ERROR_CODE_HTTP_STATUS: the HTTP status of a Responses API error code or type.
var errorCodeStatus = map[string]int{
	"server_error":                   500,
	"rate_limit_exceeded":            429,
	"insufficient_quota":             429,
	"resource_unavailable":           429,
	"flex_unavailable":               429,
	"vector_store_timeout":           504,
	"invalid_prompt":                 400,
	"invalid_image":                  400,
	"invalid_image_format":           400,
	"invalid_base64_image":           400,
	"invalid_image_url":              400,
	"image_too_large":                400,
	"image_too_small":                400,
	"image_parse_error":              400,
	"image_content_policy_violation": 400,
	"invalid_image_mode":             400,
	"image_file_too_large":           400,
	"unsupported_image_media_type":   400,
	"empty_image_file":               400,
	"failed_to_download_image":       400,
	"image_file_not_found":           400,
	"invalid_request_error":          400,
	"invalid_api_key":                401,
	"context_length_exceeded":        400,
	"content_policy_violation":       400,
	"cyber_policy":                   400,
	"model_not_found":                400,
}

// anthropicErrorTypes is LiteLLM's ANTHROPIC_ERROR_TYPE_MAP: the Anthropic error type of an HTTP status.
var anthropicErrorTypes = map[int]string{
	400: "invalid_request_error",
	401: "authentication_error",
	403: "permission_error",
	404: "not_found_error",
	413: "request_too_large",
	429: "rate_limit_error",
	500: "api_error",
	529: "overloaded_error",
}

// errorEventError is LiteLLM's _error_event_error_object: the error of a Responses API error event, nested or
// its own message, code and param.
func errorEventError(event map[string]any) any {
	if nested := event["error"]; nested != nil {
		return nested
	}
	out := map[string]any{}
	for _, field := range []string{"message", "code", "param"} {
		if v, ok := errorFieldValue(event[field]); ok {
			out[field] = v
		}
	}
	return out
}

// errorFieldValue is v when Python would take it as an error field: a str or an int, never a bool.
func errorFieldValue(v any) (any, bool) {
	switch v.(type) {
	case string:
		return v, true
	case bool, nil:
		return nil, false
	}
	return v, jsonvalue.IsInt(v)
}

// streamErrorStatusAndMessage is LiteLLM's stream_error_status_and_message: the HTTP status and message of a
// Responses API error object.
func streamErrorStatusAndMessage(errObj any) (int, string) {
	fields := jsonvalue.Map(errObj)
	message := "Response API in-stream error"
	if raw := fields["message"]; raw != nil {
		message = name(raw)
	}
	var candidates []string
	if code, ok := errorFieldValue(fields["code"]); ok {
		candidates = append(candidates, name(code))
	}
	if errType, ok := fields["type"].(string); ok {
		candidates = append(candidates, errType)
	}
	for _, field := range candidates {
		if strings.HasPrefix(field, "rate_limit") || field == "insufficient_quota" {
			return 429, message
		}
	}
	for _, field := range candidates {
		if status, ok := errorFieldStatus(field); ok {
			return status, message
		}
	}
	return 500, message
}

// errorFieldStatus is LiteLLM's _status_code_for_error_field: an HTTP error status written as digits, or the
// status of a known code.
func errorFieldStatus(field string) (int, bool) {
	if field != "" && strings.Trim(field, "0123456789") == "" {
		if status, err := strconv.Atoi(field); err == nil && status >= 400 && status <= 599 {
			return status, true
		}
	}
	status, ok := errorCodeStatus[field]
	return status, ok
}

// AnthropicError is LiteLLM's AnthropicExceptionMapping.transform_to_anthropic_error: the Anthropic error event
// for a failure's status and message. A message that is an Anthropic error already passes through; a JSON message
// gives its own message; the details of an Anthropic error quoted inside the message are kept.
func AnthropicError(status int, rawMessage string) map[string]any {
	errType, ok := anthropicErrorTypes[status]
	if !ok {
		errType = "api_error"
	}
	return AnthropicErrorOf(errType, rawMessage)
}

// AnthropicErrorOf is AnthropicError for a failure whose error type is known.
func AnthropicErrorOf(errType, rawMessage string) map[string]any {
	parsed, isObject := loadJSON(rawMessage).(map[string]any)
	if isObject && isAnthropicError(parsed) {
		return parsed
	}
	var message any = rawMessage
	if isObject {
		message = errorBodyMessage(parsed, rawMessage)
	}
	detail := map[string]any{"type": errType, "message": message}
	if details := embeddedErrorDetails(rawMessage); details != nil {
		detail["details"] = details
	}
	return map[string]any{"type": "error", "error": detail}
}

// loadJSON is LiteLLM's safe_json_loads: s decoded, or nil when it is not JSON.
func loadJSON(s string) any {
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil
	}
	return v
}

// isAnthropicError is whether an error body is in Anthropic's shape.
func isAnthropicError(body map[string]any) bool {
	if body["type"] != "error" {
		return false
	}
	inner, ok := body["error"].(map[string]any)
	if !ok {
		return false
	}
	_, hasType := inner["type"]
	_, hasMessage := inner["message"]
	return hasType && hasMessage
}

// errorBodyMessage is LiteLLM's _extract_message_from_dict: the message of a provider's JSON error body.
func errorBodyMessage(body map[string]any, rawMessage string) any {
	if detail, ok := body["detail"].(map[string]any); ok {
		return jsonvalue.Get(detail, "message", rawMessage)
	}
	return or(or(body["Message"], body["message"]), rawMessage)
}

// embeddedErrorDetails is LiteLLM's embedded_error_details: the error.details of the Anthropic error body quoted
// inside a message, or nil.
func embeddedErrorDetails(rawMessage string) map[string]any {
	start := strings.IndexByte(rawMessage, '{')
	if start < 0 {
		return nil
	}
	d := json.NewDecoder(strings.NewReader(rawMessage[start:]))
	d.UseNumber()
	var envelope map[string]any
	if err := d.Decode(&envelope); err != nil || envelope["type"] != "error" {
		return nil
	}
	details, _ := jsonvalue.Map(envelope["error"])["details"].(map[string]any)
	return details
}
