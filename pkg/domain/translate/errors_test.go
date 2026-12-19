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

// Every Bedrock route refuses a message thread with the same message: a thread to continue cannot be
// served at all (404), a new one is served without it only with drop_params. LiteLLM's Messages
// handler refuses either before it prepares the provider's parameters (and a new one before its log
// names the provider).
func TestRefuseThread(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		continues, drop bool
		status          int
		class, want     string
		refused         hook.Refusal
	}{
		{"continue", true, false, 404, "NotFoundError",
			"Bedrock does not support message threads, so this thread cannot be continued. Send the full conversation instead.", hook.RefusedBeforeParams},
		{"continue with drop", true, true, 404, "NotFoundError",
			"Bedrock does not support message threads, so this thread cannot be continued. Send the full conversation instead.", hook.RefusedBeforeParams},
		{"new", false, false, 400, "BadRequestError",
			"Bedrock does not support message threads. Send the request without thread. " + translate.DropParamsHint, hook.RefusedBeforeProvider},
	} {
		he, ok := errors.AsType[*hook.HTTPError](translate.RefuseThread("Bedrock", tc.continues, tc.drop))
		if !ok || he.StatusCode != tc.status || he.Class != tc.class || he.Detail != tc.want || he.Refused != tc.refused {
			t.Errorf("%s: %#v, want %d %s %q", tc.name, he, tc.status, tc.class, tc.want)
		}
	}
	if err := translate.RefuseThread("Bedrock", false, true); err != nil {
		t.Errorf("new thread with drop: %v, want it served without the thread", err)
	}
}
