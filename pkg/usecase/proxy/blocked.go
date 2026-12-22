package proxy

import (
	"slices"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/blockedtext"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
)

// WithBlockedTexts stores the texts of the calls a guardrail refuses, which are in no log, with w.
func WithBlockedTexts(w blockedtext.Store) Option { return func(s *Proxy) { s.blocked = w } }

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

// release sends the logs held, which know by now whether a guardrail refused the call, and what one masked of
// it, and stores the texts of one that was refused.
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
	if c.req.Block == nil || c.s.blocked == nil {
		return
	}
	c.s.blocked.Add(blockedtext.Of(c.req, time.Now()))
}
