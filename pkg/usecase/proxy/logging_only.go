package proxy

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/blockedtext"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// scanLogged is what the logging_only guardrails do before the success ev is logged, nil when there
// are none: they check copies of the request and of the response, and only the log tells what they
// found and is masked (CustomGuardrail.async_logging_hook). Their cost is not the call's. ev is nil for a call that is
// not logged as a success.
//
// Of a stream that a post_call guardrail replaced they check the answer it replaced, and of one it could
// not check the request alone, as LiteLLM does. LiteLLM logs a whole answer that a guardrail replaced as
// a failure, which they do not check.
func (c *call) scanLogged(ev *callback.LogEvent) func(context.Context, *scanned) {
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
	return func(ctx context.Context, found *scanned) {
		// a guardrail that masks them may quote them as they were
		slots, _ := apiformat.RequestSlots(req.CallType, req.Body)
		found.said = append(apiformat.Texts(slots), apiformat.Texts(apiformat.ResponseSlots(req.CallType, response))...)
		var request, answer bool
		check := func(g guardrail.Guardrail) {
			logged := *req
			logged.GuardrailInformation, logged.Masked = nil, nil
			// what is found counts even if the rest fails
			defer func() {
				refused := logged.LogRefusals[len(req.LogRefusals):]
				req.LogRefusals = logged.LogRefusals
				found.refused = logged.LogRefusals
				found.masked = append(found.masked, logged.Masked...)
				if ev != nil {
					ev.Payload.GuardrailInfo = append(slices.Clip(ev.Payload.GuardrailInfo), logged.GuardrailInformation...)
				}
				of := req
				if ev != nil {
					of = ev.Request
				}
				if of.Block == nil || of.Block.GuardrailName == "" {
					// a call that another guardrail stopped is stored as such, not one that only a panic ended
					blockedtext.Keep(c.s.blocked, req, time.Now(), refused...)
				}
			}()
			inRequest, inAnswer := apiformat.GuardLogged(ctx, g, &logged, response)
			request, answer = request || inRequest, answer || inAnswer
			guardrail.Price(logged.GuardrailInformation, c.s.costs)
		}
		for _, g := range guards {
			check(g)
		}
		if ev == nil {
			return
		}
		r := *ev.Request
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

// scanned is what the logging_only guardrails found of a call. The client got it as it was; the log has neither what
// they masked nor what they refused.
type scanned struct {
	masked []string
	// said are the texts of the call as they were before any was masked, to find them where the log quotes them
	said    []string
	refused []hook.Block
	// failed is whether they did not get to the end of it, but for a failure of their own
	failed bool
}

// apply sets on ev, a log of the call, what is not to be in it.
func (s scanned) apply(ev *callback.LogEvent) {
	req := *ev.Request
	req.Masked = append(slices.Clip(req.Masked), s.masked...)
	if req.Block == nil {
		req.Block = hook.LoggedBlock(s.refused)
	}
	if req.Block != nil {
		block := *req.Block
		block.Texts = slices.Concat(block.Texts, s.said)
		req.Block = &block
	}
	ev.Request = &req
	if s.failed {
		callback.Withhold(ev)
	}
}

// scanRefused has the logging_only guardrails check the request of a stream a post_call guardrail
// refused, or could not check. LiteLLM runs them, and pays for them, though it logs nothing of what they find.
func (c *call) scanRefused(ctx context.Context) {
	c.unchecked = true
	if scan := c.scanLogged(nil); scan != nil {
		c.hold(ctx, heldLog{scan: scan, send: func() {}})
	}
}

// loggingOnly are the logging_only guardrails of the call.
func (c *call) loggingOnly() []guardrail.Guardrail {
	if c.sys != nil {
		return nil
	}
	return c.s.guardrailsFor(c.req, guardrail.LoggingOnly)
}
