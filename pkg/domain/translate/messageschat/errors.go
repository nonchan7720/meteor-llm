package messageschat

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// LiteLLM's proxy answers an exception the /v1/messages route raises as handle_llm_api_exception maps it: an
// AttributeError anywhere in its chain is a 400 "Invalid request format: ..."; an exception carrying a 4xx or 5xx
// status_code keeps it; anything else is a 500. The detail is the exception's message.

// mcError is an error answered with status and LiteLLM's message.
func mcError(status int, detail string) error {
	return &hook.HTTPError{StatusCode: status, Detail: detail}
}

// mcBadRequest is litellm.BadRequestError.
func mcBadRequest(message string) error {
	return mcError(http.StatusBadRequest, "litellm.BadRequestError: "+message)
}

// mcUnsupportedParams is litellm.UnsupportedParamsError (400).
func mcUnsupportedParams(message string) error {
	return mcError(http.StatusBadRequest, "litellm.UnsupportedParamsError: "+message)
}

// mcServerError is an exception without a status (ValueError, KeyError, TypeError, ...): a 500 with its str().
func mcServerError(message string) error {
	return mcError(http.StatusInternalServerError, message)
}

// mcAttributeError is Python's AttributeError for value.attr, which the proxy answers 400.
func mcAttributeError(value any, attr string) error {
	return mcError(http.StatusBadRequest,
		fmt.Sprintf("Invalid request format: '%s' object has no attribute '%s'", pyvalue.PyTypeName(value), attr))
}

// mcKeyError is Python's KeyError for a missing dict key.
func mcKeyError(key string) error {
	return mcServerError(pyvalue.PyStrRepr(key))
}

// mcNotIterable is Python's TypeError for iterating a value that is not iterable.
func mcNotIterable(value any) error {
	return mcServerError(fmt.Sprintf("'%s' object is not iterable", pyvalue.PyTypeName(value)))
}

// mcSubscriptError is Python's TypeError for value["key"] on a value that is not a dict.
func mcSubscriptError(value any) error {
	switch value.(type) {
	case string:
		return mcServerError("string indices must be integers, not 'str'")
	case []any:
		return mcServerError("list indices must be integers or slices, not str")
	}
	return mcServerError(fmt.Sprintf("'%s' object is not subscriptable", pyvalue.PyTypeName(value)))
}

// mcNoLen is Python's TypeError for len() of a value that has no length.
func mcNoLen(value any) error {
	return mcServerError(fmt.Sprintf("object of type '%s' has no len()", pyvalue.PyTypeName(value)))
}

// mcPydanticError is the str() of a pydantic ValidationError with one error, at field of model.
func mcPydanticError(model, field, message, errorType string, input any) error {
	return mcServerError(fmt.Sprintf("1 validation error for %s\n%s\n  %s [type=%s, input_value=%s, input_type=%s]\n"+
		"    For further information visit https://errors.pydantic.dev/2.13/v/%s",
		model, field, message, errorType, mcPydanticRepr(input), pyvalue.PyTypeName(input), errorType))
}

// mcPydanticRepr is the input_value pydantic prints: the value's repr, its middle cut when it is longer than 50
// characters.
func mcPydanticRepr(value any) string {
	repr := []rune(pyvalue.PyRepr(value))
	if len(repr) <= 50 {
		return string(repr)
	}
	var b strings.Builder
	b.WriteString(string(repr[:25]))
	b.WriteString("...")
	b.WriteString(string(repr[len(repr)-24:]))
	return b.String()
}
