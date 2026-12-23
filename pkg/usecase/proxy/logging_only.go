package proxy

import (
	"context"
	"maps"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
)

// scanLogged is what the logging_only guardrails do before the success ev is logged, nil when there
// are none: they check copies of the request and of the response, and only the log tells what they
// found and is masked (CustomGuardrail.async_logging_hook). Their cost is not the call's. ev is nil for a call that is
// not logged as a success.
//
// Of a stream that a post_call guardrail replaced they check the answer it replaced, and of one it could
// not check the request alone, as LiteLLM does. LiteLLM logs a whole answer that a guardrail replaced as
// a failure, which they do not check.
func (c *call) scanLogged(ev *callback.LogEvent) func(context.Context) {
	guards := c.loggingOnly()
	if len(guards) == 0 || c.replaced && c.refusedAnswer != nil {
		return nil
	}
	req := c.snapshot()
	var response map[string]any
	if !c.unchecked {
		response = c.response
		if c.refusedAnswer != nil {
			response = c.refusedAnswer
		}
		response = deepCopy(response)
	}
	own := c.refusedAnswer == nil
	return func(ctx context.Context) {
		var request, answer bool
		var masked []string
		for _, g := range guards {
			logged := *req
			logged.GuardrailInformation, logged.Masked = nil, nil
			inRequest, inAnswer := apiformat.GuardLogged(ctx, g, &logged, response)
			request, answer = request || inRequest, answer || inAnswer
			masked = append(masked, logged.Masked...)
			guardrail.Price(logged.GuardrailInformation, c.s.costs)
			if ev == nil {
				continue
			}
			ev.Payload.GuardrailInfo = append(slices.Clip(ev.Payload.GuardrailInfo), logged.GuardrailInformation...)
		}
		if ev == nil {
			return
		}
		// what they masked is masked in the log, though the client got it
		r := *ev.Request
		r.Masked = append(slices.Clip(r.Masked), masked...)
		if request {
			r.Body = req.Body
			ev.Payload.Messages = callback.LoggedMessages(&r)
			if ev.Payload.ModelParameters["prompt"] != nil {
				params := maps.Clone(ev.Payload.ModelParameters)
				params["prompt"] = r.Body["prompt"]
				ev.Payload.ModelParameters = params
			}
		}
		if answer && own {
			r.AnswerMasked = true
			ev.Response = response
			ev.Payload.Response = callback.LoggedResponse(r.CallType, response)
		}
		ev.Request = &r
	}
}

// scanRefused has the logging_only guardrails check the request of a stream a post_call guardrail
// refused. LiteLLM runs them, and pays for them, though it logs nothing of what they find.
func (c *call) scanRefused(ctx context.Context) {
	c.unchecked = true
	if scan := c.scanLogged(nil); scan != nil {
		c.s.callbacks.Go(ctx, scan)
	}
}

// loggingOnly are the logging_only guardrails of the call.
func (c *call) loggingOnly() []guardrail.Guardrail {
	if c.sys != nil {
		return nil
	}
	return c.s.guardrailsFor(c.req, guardrail.LoggingOnly)
}
