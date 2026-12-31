package hook

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// HTTPError is an error with the HTTP status and detail the client receives (FastAPI's HTTPException,
// as LiteLLM hooks raise it). Detail is a string or a JSON object.
type HTTPError struct {
	StatusCode int
	Detail     any
	// Param names the request field the error is about, if any: the OpenAI envelope's param.
	Param string
	// Class is the LiteLLM exception class the error stands for (UnsupportedParamsError,
	// APIConnectionError, ...), which the logs report it as; empty, the logs go by the status.
	Class string
	// Refused is how far LiteLLM gets with a call it refuses so, which its logs show.
	Refused Refusal
	// NamesProvider is an UnsupportedParamsError LiteLLM raises naming the provider (most name none).
	NamesProvider bool
}

// ClassHTTPException is the Class of an error LiteLLM raises as FastAPI's HTTPException and logs so: a
// guardrail's block or failure, among others. Its text is Python's: "400: " and the detail.
const ClassHTTPException = "HTTPException"

// Refusal is how far LiteLLM gets with a call before it refuses it.
type Refusal int

const (
	// RefusedLate: once it prepared the provider's request, or by the provider (the zero value).
	RefusedLate Refusal = iota
	// RefusedBeforeDefaults: by the proxy's own checks, before it filled in the defaults of the
	// parameters (a Messages request's stream).
	RefusedBeforeDefaults
	// RefusedBeforeParams: before it prepared the provider's parameters; its log has none, nor an
	// api_base.
	RefusedBeforeParams
	// RefusedBeforeProvider: before it named the provider either; its log names none. An
	// UnsupportedParamsError is refused so.
	RefusedBeforeProvider
	// RefusedByHook: by a hook of the proxy, before it routed the call: its log has the stream of the
	// request alone, as the client sent it, and no api_base.
	RefusedByHook
)

// ProxyClass is whether class is one of LiteLLM's ProxyException family: a refusal of the proxy's
// own checks (a missing required parameter, ...), which LiteLLM raises before it routes the call.
func ProxyClass(class string) bool { return strings.HasPrefix(class, "Proxy") }

// RefusalOf is how far LiteLLM gets with a call it refuses with err.
func RefusalOf(err error) Refusal {
	he, ok := errors.AsType[*HTTPError](err)
	switch {
	case !ok:
		return RefusedLate
	case he.Refused == RefusedLate && he.Class == "UnsupportedParamsError":
		return RefusedBeforeProvider
	}
	return he.Refused
}

func (e *HTTPError) Error() string {
	msg, fields := e.MessageAndFields()
	if e.Class == ClassHTTPException && fields != nil {
		msg = pytext.ReprOrdered(fields, detailKeys)
	}
	return fmt.Sprintf("%d: %s", e.StatusCode, msg)
}

// detailKeys is the order in which LiteLLM writes the keys of a guardrail's detail.
var detailKeys = []string{
	"error", "reason", "bedrock_guardrail_response", "guardrailIdentifier", "guardrailVersion", "assessments",
	"guardrail_name", "guardrail_mode",
	"policy", "matches", "category", "name", "type", "confidence", "filterStrength", "threshold", "score", "regex", "match", "action",
}

// MessageAndFields splits Detail into the human-readable message and the structured fields
// (LiteLLM's serialize_http_exception_detail): the message is detail.error (a string),
// detail.error.message, or detail.message; a JSON object detail is kept whole as the fields.
func (e *HTTPError) MessageAndFields() (string, map[string]any) {
	switch d := e.Detail.(type) {
	case nil:
		return "", nil
	case string:
		return d, nil
	case map[string]any:
		if s, ok := d["error"].(string); ok {
			return s, d
		}
		if m, ok := d["error"].(map[string]any); ok {
			if s, ok := m["message"].(string); ok {
				return s, d
			}
		}
		if s, ok := d["message"].(string); ok {
			return s, d
		}
		b, err := json.Marshal(d)
		if err != nil {
			return fmt.Sprint(d), d
		}
		return string(b), d
	default:
		return fmt.Sprint(d), nil
	}
}

// ModifyResponseError is a passthrough block: instead of an error, the client receives a successful
// response whose output is Message (LiteLLM's ModifyResponseException).
type ModifyResponseError struct {
	Message       string
	Model         string
	GuardrailName string
	// OriginalResponse is the upstream response the block replaced, if any; its usage is reported.
	OriginalResponse map[string]any
}

func (e *ModifyResponseError) Error() string {
	return fmt.Sprintf("guardrail %s modified the response: %s", e.GuardrailName, e.Message)
}

// GuardrailRaisedError is a block raised by a guardrail with a plain message (LiteLLM's
// GuardrailRaisedException); the client receives StatusCode (400 unless set).
type GuardrailRaisedError struct {
	GuardrailName string
	Message       string
	StatusCode    int
}

func (e *GuardrailRaisedError) Error() string {
	return e.Message
}

// ServiceError is a failure of a service the call depends on: a guardrail provider or the model
// provider answered with an error, or could not be reached. It is not a guardrail's verdict. The
// client receives StatusCode.
type ServiceError struct {
	Service    string
	StatusCode int
	Message    string
	// Class is the LiteLLM exception class the failure stands for, as on HTTPError; empty, the logs
	// go by the status.
	Class string
	// Body, when set, is the provider's own error response, sent to the client as it is (with Header)
	// instead of the proxy's error envelope.
	Body   []byte
	Header http.Header
	// Code is the provider's own error code, kept for the logs when its body is not passed on.
	Code string
	// Param and Fields, when the body is not passed on, are the param and the provider_specific_fields
	// of the client's OpenAI error (as LiteLLM's proxy answers an Azure OpenAI error).
	Param  string
	Fields map[string]any
	// Type, when set, is the type of the client's OpenAI error: the type of LiteLLM's exception
	// (throttling_error, ...) instead of the status's.
	Type string
}

func (e *ServiceError) Error() string {
	if e.Class == ClassHTTPException {
		return fmt.Sprintf("%d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("%s: %d: %s", e.Service, e.StatusCode, e.Message)
}

// ProviderCode is the provider's own error code: Code, else the code of its error body
// ({"error": {"code": ...}}); empty if it has none.
func (e *ServiceError) ProviderCode() string {
	if e.Code != "" || len(e.Body) == 0 {
		return e.Code
	}
	var body struct {
		Error struct {
			Code any `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(e.Body, &body) != nil {
		return ""
	}
	code, _ := body.Error.Code.(string)
	return code
}

// ProviderParam is the request field the provider's error is about: Param, else the param of its error
// body ({"error": {"param": ...}}); empty if it names none.
func (e *ServiceError) ProviderParam() string {
	if e.Param != "" || len(e.Body) == 0 {
		return e.Param
	}
	var body struct {
		Error struct {
			Param any `json:"param"`
		} `json:"error"`
	}
	if json.Unmarshal(e.Body, &body) != nil {
		return ""
	}
	param, _ := body.Error.Param.(string)
	return param
}

// ProxyError is an error the proxy raises with its own error type and param (LiteLLM's
// ProxyException); the client receives StatusCode.
type ProxyError struct {
	StatusCode int
	Message    string
	// Type is the error's type ("bad_request_error", "not_found_error", ...); empty for the type of
	// the status.
	Type string
	// Param names the request field the error is about, if any.
	Param string
	// Class is the LiteLLM exception class the logs report it as; empty, ProxyException.
	Class string
}

func (e *ProxyError) Error() string {
	return fmt.Sprintf("%d: %s", e.StatusCode, e.Message)
}

// Describe is the status, message and structured detail (if any) the client gets of one of the
// proxy's errors; ok is false for any other error.
func Describe(err error) (status int, message string, fields map[string]any, ok bool) {
	if e, ok := errors.AsType[*HTTPError](err); ok {
		msg, f := e.MessageAndFields()
		return orDefault(e.StatusCode, http.StatusBadRequest), msg, f, true
	}
	if e, ok := errors.AsType[*GuardrailRaisedError](err); ok {
		return orDefault(e.StatusCode, http.StatusBadRequest), e.Message, nil, true
	}
	if e, ok := errors.AsType[*ServiceError](err); ok {
		return orDefault(e.StatusCode, http.StatusInternalServerError), e.Message, e.Fields, true
	}
	if e, ok := errors.AsType[*ProxyError](err); ok {
		return orDefault(e.StatusCode, http.StatusInternalServerError), e.Message, nil, true
	}
	return 0, "", nil, false
}

func orDefault(status, def int) int {
	if status == 0 {
		return def
	}
	return status
}
