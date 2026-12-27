package proxy

import (
	"bytes"
	"context"
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/threads"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/anthropicbeta"
)

// WithThreadOwners remembers whom the messages of Anthropic's message threads were made for in o,
// instead of in the proxy alone.
func WithThreadOwners(o *threads.Owners) Option { return func(s *Proxy) { s.threads = o } }

func (c *call) threadOwner() string { return threads.Caller(c.req.Auth, c.req.Auth.EndUserID) }

// checkThread refuses a call that continues or compares with a message of another caller (see
// threads.Owners.Check), whichever API it is of: LiteLLM's hook runs on them all. A call it lets
// through is sent with the betas of the message it continues.
func (c *call) checkThread(ctx context.Context) (err error) {
	c.threadBeta, err = c.s.threads.Check(ctx, c.threadOwner(), c.req.Body)
	return err
}

// recordMessage remembers raw, the message a Messages API call is answered with, as the caller's.
func (c *call) recordMessage(ctx context.Context, raw []byte) {
	if !c.recordsMessage() {
		return
	}
	if message, ok := decodeBody(raw); ok {
		c.recordOwner(ctx, message)
	}
}

// recordStreamed remembers the message whose stream's first frame that is no ping is frame, once the
// client was sent it.
func (c *call) recordStreamed(ctx context.Context, frame []byte) {
	if c.streamSettled || !c.recordsMessage() {
		return
	}
	message, settled := threads.StreamedMessage(bytes.TrimSpace(frame))
	c.streamSettled = settled
	c.recordOwner(ctx, message)
}

func (c *call) recordsMessage() bool {
	return c.in.CallType == hook.CallTypeAnthropicMessages && threads.Recorded(c.req.Body)
}

func (c *call) recordOwner(ctx context.Context, message map[string]any) {
	var beta string
	if c.bridge == nil && !c.cache.hit && c.sent != nil {
		beta = c.sent.AnthropicBeta
	}
	c.s.threads.Record(context.WithoutCancel(ctx), c.threadOwner(), beta, message)
}

// threadHeaders are the extra_headers LiteLLM sends a call that continues a thread with: the
// request's own with the betas of the message it continues.
func (c *call) threadHeaders() map[string]any {
	return threads.WithBeta(c.req.Body["extra_headers"], c.threadBeta, anthropicbeta.Merge)
}

// extraHeaders are the extra_headers the call is sent with: its deployment's, or in their place the
// anthropic-beta header of threadHeaders, the one of them the proxy sends from a request.
func (c *call) extraHeaders() map[string]string {
	if c.threadBeta == "" {
		return c.deployment.ExtraHeaders
	}
	beta, _ := c.threadHeaders()["anthropic-beta"].(string)
	return map[string]string{http.CanonicalHeaderKey(anthropicbeta.Header): beta}
}
