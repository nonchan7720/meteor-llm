package translate_test

import (
	"errors"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
)

// Each error answers with LiteLLM's status and names LiteLLM's class, with the message as given.
func TestErrorsCarryStatusAndClass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err    error
		status int
		class  string
	}{
		{translate.BadRequest("m"), 400, "BadRequestError"},
		{translate.UnsupportedParams("m"), 400, "UnsupportedParamsError"},
		{translate.Internal("m"), 500, "APIConnectionError"},
		{translate.ServerError("m"), 500, ""},
	} {
		he, ok := errors.AsType[*hook.HTTPError](tc.err)
		if !ok || he.StatusCode != tc.status || he.Class != tc.class || he.Detail != "m" {
			t.Errorf("%#v, want %d %q", tc.err, tc.status, tc.class)
		}
	}
}

// Every Bedrock route refuses an unknown reasoning_effort with the same message, the value shown as JSON.
func TestInvalidReasoningEffort(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		effort any
		want   string
	}{
		{"extreme", `reasoning_effort must be one of minimal, low, medium, high, xhigh, max or none, got "extreme"`},
		{3.0, `reasoning_effort must be one of minimal, low, medium, high, xhigh, max or none, got 3`},
		{nil, `reasoning_effort must be one of minimal, low, medium, high, xhigh, max or none, got null`},
	} {
		he, ok := errors.AsType[*hook.HTTPError](translate.InvalidReasoningEffort(tc.effort))
		if !ok || he.StatusCode != 400 || he.Class != "BadRequestError" || he.Detail != tc.want {
			t.Errorf("InvalidReasoningEffort(%#v) = %#v, want 400 BadRequestError %q", tc.effort, he, tc.want)
		}
	}
}
