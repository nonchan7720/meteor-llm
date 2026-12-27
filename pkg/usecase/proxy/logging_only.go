package proxy

import (
	"context"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
)

// scanLogged is what the logging_only guardrails do before the success ev is logged, nil when there
// are none: they check copies of the request and of the response, and only the log tells what they
// found (CustomGuardrail.async_logging_hook). Their cost is not the call's.
func (c *call) scanLogged(ev *callback.LogEvent) func(context.Context) {
	guards := c.s.guardrailsFor(c.req, guardrail.LoggingOnly)
	if len(guards) == 0 || c.sys != nil {
		return nil
	}
	req := c.snapshot()
	response := deepCopy(c.response)
	return func(ctx context.Context) {
		for _, g := range guards {
			logged := *req
			logged.GuardrailInformation = nil
			apiformat.GuardLogged(ctx, g, &logged, deepCopy(response))
			guardrail.Price(logged.GuardrailInformation, c.s.costs)
			ev.Payload.GuardrailInfo = append(slices.Clip(ev.Payload.GuardrailInfo), logged.GuardrailInformation...)
		}
	}
}
