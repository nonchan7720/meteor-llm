package proxy

import (
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
)

// heldLog is a log that waits for the end of its call.
type heldLog struct {
	ev   *callback.LogEvent
	send func()
}

// hold sends the log ev of the call with send, once the call ends when a guardrail may still refuse it: an
// attempt that failed, and an auto router's classifier call, are logged with the request, which must not be
// in the logs then.
func (c *call) hold(ev *callback.LogEvent, send func()) {
	of := c
	if c.classifies != nil {
		of = c.classifies
	}
	if !of.holding || len(of.s.guardrailsFor(of.req, guardrail.DuringCall)) == 0 && len(of.s.guardrailsFor(of.req, guardrail.PostCall)) == 0 {
		send()
		return
	}
	of.held = append(of.held, heldLog{ev, send})
}

// release sends the logs held, which know by now whether a guardrail refused the call, and what one masked of it.
func (c *call) release() {
	held := c.held
	c.holding, c.held = false, nil
	for _, l := range held {
		if l.ev.Request != nil {
			l.ev.Request.Block = c.req.Block
			l.ev.Request.Masked = slices.Concat(l.ev.Request.Masked, c.req.Masked)
		}
		l.send()
	}
}
