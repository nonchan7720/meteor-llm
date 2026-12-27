package decisions

import (
	"net/http"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
)

// The errors of this package carry the status and class LiteLLM answers the same failure with;
// the message is meteor-llm's own. A message keeps the words "field required" wherever pydantic's
// would say "Field required": LiteLLM's logs classify the error by them
// (400_MISSING_REQUIRED_PARAMETER), and meteor-llm's logs do the same with its message.

// invalidRequestPrefix starts the message of a request that fails validation (LiteLLM's
// "Invalid Decisions request: ...").
const invalidRequestPrefix = "Invalid Decisions request: "

// issue is one thing wrong with a value: where (a dotted path) and what.
type issue struct {
	loc string
	msg string
}

// issues collects what is wrong with a value, as pydantic reports every error it finds.
type issues []issue

func (is *issues) add(loc, msg string) { *is = append(*is, issue{loc, msg}) }

// missing records a required field that is absent.
func (is *issues) missing(loc string) { is.add(loc, "field required") }

func (is issues) text() string {
	parts := make([]string, len(is))
	for i, x := range is {
		if x.loc == "" {
			parts[i] = x.msg
		} else {
			parts[i] = x.loc + ": " + x.msg
		}
	}
	return strings.Join(parts, "; ")
}

// badRequest is a request LiteLLM refuses with a BadRequestError (400) once it routed it, before it
// prepared the provider's parameters.
func badRequest(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "BadRequestError",
		Refused: hook.RefusedBeforeParams, Detail: message}
}

// invalid is a request that fails validation.
func (is issues) invalid() error { return badRequest(invalidRequestPrefix + is.text()) }

// unsupportedParams is LiteLLM's UnsupportedParamsError for the parameters names of provider.
func unsupportedParams(provider, model string, names []string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "UnsupportedParamsError", NamesProvider: true,
		Refused: hook.RefusedBeforeParams,
		Detail:  provider + " does not support parameters: " + pyList(names) + ", for model=" + model + ". " + translate.DropParamsHint}
}

// nothingLeft is the request whose unsupported parameters, once dropped, leave no question.
func nothingLeft(provider, model string, names []string) error {
	return badRequest(provider + " does not support parameters: " + pyList(names) + ", for model=" + model +
		", and dropping them leaves no questions to answer")
}

// unexpectedResponse is a provider's response LiteLLM cannot read (its
// DecisionsResponseValidationError, raised to the client as an InternalServerError, 500).
func unexpectedResponse(provider, detail string) error {
	return &hook.HTTPError{StatusCode: http.StatusInternalServerError, Class: "InternalServerError",
		Detail: "Decisions provider '" + provider + "' returned an unexpected response: " + detail}
}

// notSent is httpx's refusal of a body with the infinity f.
func notSent(f float64) error {
	repr := "inf"
	if f < 0 {
		repr = "-inf"
	}
	return &hook.HTTPError{StatusCode: http.StatusInternalServerError, Class: "APIConnectionError",
		Detail: "Out of range float values are not JSON compliant: " + repr}
}

// pyList is a list of names as Python prints it: ['a', 'b'].
func pyList(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = "'" + n + "'"
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// kind names the JSON type of v for a message.
func kind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "a boolean"
	case string:
		return "a string"
	case []any:
		return "an array"
	case object:
		return "an object"
	}
	return "a number"
}

// joinLoc is the path of the member key of the value at loc.
func joinLoc(loc, key string) string {
	if loc == "" {
		return key
	}
	return loc + "." + key
}
