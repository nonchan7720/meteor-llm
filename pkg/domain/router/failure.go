package router

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// Failure is what the router reads of a failed attempt.
type Failure struct {
	Status int
	// Class is LiteLLM's exception class ("RateLimitError", "ContextWindowExceededError", ...).
	Class string
	// RetryAfter is how long the provider asked the caller to wait; 0 for not said.
	RetryAfter time.Duration
	// final is a failure no retry or fallback can serve (a guardrail's verdict, ...).
	final bool
	// unsent is a call refused before it reached the deployment: it says nothing of the
	// deployment's health.
	unsent bool
	// outside is a refusal that says nothing of the deployment's health: the previous response the
	// call names is not on it.
	outside bool
	// hopeless is a failure no retry within the group serves; a fallback may.
	hopeless bool
	// routerCooldown is a deployment the router refused for its own limit: it cools down for the
	// router's cooldown_time, whatever wait the failure asks for.
	routerCooldown bool
	// beforeOutput is a stream that failed before it sent any output (see BeforeOutput).
	beforeOutput bool
	// answered is a stream that failed once the router had answered with it (see AnsweredStream).
	answered bool
}

// classParents are LiteLLM's exception hierarchy (litellm/exceptions.py over the openai SDK's): the
// class each class is a subclass of.
var classParents = map[string]string{
	"ContextWindowExceededError":  "BadRequestError",
	"ContentPolicyViolationError": "BadRequestError",
	"UnsupportedParamsError":      "BadRequestError",
	"PaymentRequiredError":        "BadRequestError",
	"BadRequestError":             "APIStatusError",
	"AuthenticationError":         "APIStatusError",
	"PermissionDeniedError":       "APIStatusError",
	"NotFoundError":               "APIStatusError",
	"UnprocessableEntityError":    "APIStatusError",
	"RateLimitError":              "APIStatusError",
	"InternalServerError":         "APIStatusError",
	"ServiceUnavailableError":     "APIStatusError",
	"BadGatewayError":             "APIStatusError",
	"APIStatusError":              "APIError",
	"Timeout":                     "APITimeoutError",
	"APITimeoutError":             "APIConnectionError",
	"APIConnectionError":          "APIError",
}

// classes are the failure's class and the classes it is a subclass of, most specific first.
func (f Failure) classes() []string {
	var out []string
	for c := f.Class; c != "" && !slices.Contains(out, c); c = classParents[c] {
		out = append(out, c)
	}
	return out
}

// is is whether the failure is of class, or of a subclass of it.
func (f Failure) is(class string) bool { return slices.Contains(f.classes(), class) }

// connection is a provider that did not answer: there is no status to cool down by.
func (f Failure) connection() bool { return f.Class == "APIConnectionError" }

// retryStatus is LiteLLM's should_retry_status: a timeout, a conflict, a rate limit or the
// provider's own failure. A provider that did not answer counts as one.
func (f Failure) retryStatus() bool {
	switch f.Status {
	case http.StatusRequestTimeout, http.StatusConflict, http.StatusTooManyRequests:
		return true
	}
	return f.connection() || f.Status >= http.StatusInternalServerError
}

// retryable is whether a retry may serve the failure: one of retryStatus, or a credential another
// deployment may not share.
func (f Failure) retryable() bool {
	return f.retryStatus() || f.Status == http.StatusUnauthorized || f.Status == http.StatusForbidden
}

// final wraps an error no retry or fallback may serve.
type finalError struct{ error }

func (e finalError) Unwrap() error { return e.error }

// Final marks err as one that ends the call as it is: neither retried nor sent to a fallback (a
// guardrail that rejected the call while it ran, ...).
func Final(err error) error {
	if err == nil {
		return nil
	}
	return finalError{err}
}

// unsentError wraps an error raised before the call reached the deployment.
type unsentError struct{ error }

func (e unsentError) Unwrap() error { return e.error }

// Unsent marks err as raised before the call reached the deployment (a request the provider's API
// cannot express, ...). It is retried and sent to a fallback as its status says, but neither counts
// as the deployment's failure nor cools it down, as LiteLLM does not for an error it raises before
// calling the deployment.
func Unsent(err error) error {
	if err == nil {
		return nil
	}
	return unsentError{err}
}

// beforeOutputError wraps the failure of a stream before its output.
type beforeOutputError struct{ error }

func (e beforeOutputError) Unwrap() error { return e.error }

// BeforeOutput marks err as the failure of a stream before it sent any output, which LiteLLM's
// router core retries with the budget of a stream: a request num_retries that is no count of
// retries counts as none was given.
func BeforeOutput(err error) error {
	if err == nil {
		return nil
	}
	return beforeOutputError{err}
}

// answeredError wraps the failure of a stream the router had answered with.
type answeredError struct{ error }

func (e answeredError) Unwrap() error { return e.error }

// AnsweredStream marks err as the failure, before any output, of a stream LiteLLM's router had
// answered the call with: the call ends with what the retries and fallbacks of the stream's own level
// make of it, and the levels above go on no further.
func AnsweredStream(err error) error {
	if err == nil {
		return nil
	}
	return answeredError{err}
}

// IsFinal is whether err ends the call as it is (see Final): a verdict on the call, not a failure
// of the attempt.
func IsFinal(err error) bool { return FailureOf(err).final }

// FailureOf reads a failed attempt's error.
func FailureOf(err error) Failure {
	if _, ok := err.(finalError); ok {
		return Failure{final: true}
	}
	if ae, ok := errors.AsType[answeredError](err); ok {
		f := FailureOf(ae.error)
		f.answered = true
		return f
	}
	if be, ok := errors.AsType[beforeOutputError](err); ok {
		f := FailureOf(be.error)
		f.beforeOutput = true
		return f
	}
	if ue, ok := errors.AsType[unsentError](err); ok {
		f := FailureOf(ue.error)
		f.unsent = true
		return f
	}
	if _, ok := errors.AsType[finalError](err); ok {
		return Failure{final: true}
	}
	if _, ok := errors.AsType[*hook.GuardrailRaisedError](err); ok {
		return Failure{final: true}
	}
	if _, ok := errors.AsType[*hook.ModifyResponseError](err); ok {
		return Failure{final: true}
	}
	if e, ok := errors.AsType[*LimitError](err); ok {
		return Failure{
			Status: e.StatusCode, Class: llm.StatusClass(e.StatusCode), RetryAfter: e.RetryAfter,
			hopeless: e.hopeless, routerCooldown: e.cools,
		}
	}
	if e, ok := errors.AsType[*hook.ServiceError](err); ok {
		f := Failure{Status: e.StatusCode, Class: e.Class, outside: e.ProviderParam() == "previous_response_id"}
		if f.Class == "" {
			f.Class = llm.StatusClass(f.Status)
		}
		if e.Header != nil {
			f.RetryAfter = retryAfter(cmp.Or(e.Header.Get("Retry-After"), e.Header.Get("Llm_provider-Retry-After")))
		}
		return f
	}
	if e, ok := errors.AsType[*hook.HTTPError](err); ok {
		f := Failure{Status: e.StatusCode, Class: e.Class}
		if f.Class == "" {
			f.Class = llm.StatusClass(f.Status)
		}
		return f
	}
	if e, ok := errors.AsType[*hook.ProxyError](err); ok {
		return Failure{Status: e.StatusCode, Class: llm.StatusClass(e.StatusCode)}
	}
	// a failure that is none of the proxy's (the call's context ended, ...)
	return Failure{final: true}
}

// retryAfter is a Retry-After header in whole seconds; 0 when absent or not a number of seconds.
func retryAfter(v string) time.Duration {
	n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || n <= 0 {
		return 0
	}
	return time.Duration(n * float64(time.Second))
}
