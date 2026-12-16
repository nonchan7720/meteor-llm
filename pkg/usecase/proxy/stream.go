package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// stream passes a streamed response through, event by event, and assembles it for logging.
//
// With post_call guardrails to run, the events are held until the stream ends and the guardrails
// have checked the whole response: a clean verdict releases them as they came, a block replaces them
// (nothing of a blocked response reaches the client). Masks are not applied to a stream, as in
// LiteLLM's default streaming mode (block_only).
func (c *call) stream(ctx context.Context, w Sink, resp *llm.UpstreamResponse) error {
	postCall := c.s.guardrailsFor(c.req, guardrail.PostCall)
	hold := len(postCall) > 0
	r := sse.NewReader(resp.Body)
	assembler := apiformat.NewStreamAssembler(c.in.CallType)
	ids := &streamIDs{c: c}
	var held [][]byte
	started := false
	var readErr error
	for {
		ev, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			readErr = err
			break
		}
		if c.completionStart.IsZero() {
			c.completionStart = time.Now()
		}
		raw, data := ids.rewrite(ev)
		assembler.Add(data)
		if hold {
			held = append(held, raw)
			continue
		}
		if !started {
			c.writeHeader(ctx, w, resp.Header, nil, http.StatusOK)
			started = true
		}
		if _, err := w.Write(raw); err != nil {
			readErr = err
			break
		}
		w.Flush()
	}
	c.response = assembler.Response()
	if readErr != nil {
		err := unreachable(ctx, c.deployment.Provider, readErr)
		if !started {
			return err
		}
		// the client already has part of the response: there is nothing more to send
		c.log(ctx, err)
		return nil
	}
	if hold && c.response != nil {
		// check a copy: a mask is not applied, and the log keeps what the provider sent
		checked := deepCopy(c.response)
		for _, g := range postCall {
			if err := apiformat.GuardResponse(ctx, g, c.req, checked, guardrail.PostCall); err != nil {
				return c.blockOr(ctx, w, err)
			}
		}
	}
	if !started {
		c.writeHeader(ctx, w, resp.Header, nil, http.StatusOK)
	}
	for _, raw := range held {
		_, _ = w.Write(raw)
	}
	w.Flush()
	c.logSuccess(ctx)
	return nil
}

// streamIDs rewrites the provider's response id in the events of a Responses stream.
type streamIDs struct {
	c        *call
	original []byte
	encoded  []byte
}

func (s *streamIDs) rewrite(ev sse.Event) (raw, data []byte) {
	raw, data = ev.Raw, []byte(ev.Data)
	if s.c.in.CallType != hook.CallTypeResponses {
		return raw, data
	}
	if s.original == nil {
		var e struct {
			Response struct {
				ID string `json:"id"`
			} `json:"response"`
		}
		if json.Unmarshal(data, &e) != nil || e.Response.ID == "" {
			return raw, data
		}
		s.original = quoted(e.Response.ID)
		s.encoded = quoted(s.c.responseID(e.Response.ID))
	}
	return bytes.ReplaceAll(raw, s.original, s.encoded), bytes.ReplaceAll(data, s.original, s.encoded)
}

func quoted(s string) []byte {
	b, _ := json.Marshal(s)
	return b
}

func deepCopy(m map[string]any) map[string]any {
	b, err := json.Marshal(m)
	if err != nil {
		return m
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	var out map[string]any
	if dec.Decode(&out) != nil {
		return m
	}
	return out
}
