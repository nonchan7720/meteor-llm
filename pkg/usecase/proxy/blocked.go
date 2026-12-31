package proxy

import (
	"context"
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
	// ev is nil for a scan of a call that logs nothing by itself
	ev *callback.LogEvent
	// scan has the logging_only guardrails check the call before it is logged, nil when there are none
	scan func(context.Context, *scanned)
	send func()
}

// hold sends the log l of the call once the call ends when a guardrail may still refuse it, or its log: an
// attempt that failed, and an auto router's classifier call, are logged with the request, which must not be
// in the logs then.
func (c *call) hold(ctx context.Context, l heldLog) {
	of := c
	if c.classifies != nil {
		of = c.classifies
	}
	if of.holding && of.mayRefuse() {
		of.held = append(of.held, l)
		return
	}
	if of != c {
		of.tell(l)
	}
	of.sendLogs(ctx, []heldLog{l})
}

// mayRefuse is whether the call has guardrails that check it once it is sent.
func (c *call) mayRefuse() bool {
	return slices.ContainsFunc([]guardrail.EventHook{guardrail.DuringCall, guardrail.PostCall, guardrail.LoggingOnly},
		func(event guardrail.EventHook) bool { return len(c.s.guardrailsFor(c.req, event)) > 0 })
}

// tell has the log l of the call, of an attempt of it or of the call that classifies it, know what the guardrails of
// the call found.
func (c *call) tell(l heldLog) {
	if l.ev == nil || l.ev.Request == nil || l.ev.Request == c.req {
		return
	}
	req := l.ev.Request
	req.Block = c.req.Block
	req.Masked = slices.Concat(req.Masked, c.req.Masked)
	req.AnswerMasked, req.SentUnmasked = req.AnswerMasked || c.req.AnswerMasked, req.SentUnmasked || c.req.SentUnmasked
}

// release sends the logs held, which know by now whether a guardrail refused the call, and what one masked of
// it, and stores the texts of one that was refused.
func (c *call) release(ctx context.Context) {
	held := c.held
	c.holding, c.held = false, nil
	for _, l := range held {
		c.tell(l)
		if !c.returned && l.ev != nil {
			// a panic ended the call, maybe that of a guardrail: what it would have refused is not known
			callback.Withhold(l.ev)
		}
	}
	c.sendLogs(ctx, held)
	if c.req.Block != nil {
		blockedtext.Keep(c.s.blocked, c.req, time.Now(), *c.req.Block)
	}
}

// sendLogs sends logs in their order. When logging_only guardrails check one of them first, what they find is kept
// out of all: a failed attempt has the request of the call that a later one served.
func (c *call) sendLogs(ctx context.Context, logs []heldLog) {
	send := func(checked bool) {
		for _, l := range logs {
			if !checked && l.ev != nil {
				callback.Withhold(l.ev)
			}
			c.trace(l.ev)
			l.send()
		}
	}
	if !slices.ContainsFunc(logs, func(l heldLog) bool { return l.scan != nil }) {
		send(true)
		return
	}
	c.s.callbacks.After(ctx, func(ctx context.Context) {
		found := make([]scanned, len(logs))
		for i, l := range logs {
			if l.scan != nil {
				found[i].failed = !c.s.callbacks.Try(func() { l.scan(ctx, &found[i]) })
			}
		}
		for i, l := range logs {
			if l.ev == nil || l.ev.Request == nil {
				continue
			}
			// what its own guardrails refused is the refusal its log tells first
			found[i].apply(l.ev)
			for j := range found {
				if j != i {
					found[j].apply(l.ev)
				}
			}
		}
	}, send)
}

// trace has ev, the log of a call made for the call, say the id that the call's own log says of it.
func (c *call) trace(ev *callback.LogEvent) {
	if ev == nil || ev.Request == nil || ev.Request.TraceID == "" || ev.Request.TraceID != c.req.CallID || !callback.Guarded(ev.Request) {
		return
	}
	of, made := *c.req, *ev.Request
	of.Block, of.Masked = made.Block, made.Masked
	made.TraceID = callback.SafeCallID(&of)
	ev.Request = &made
	if ev.Payload != nil {
		ev.Payload.TraceID = made.TraceID
	}
}
