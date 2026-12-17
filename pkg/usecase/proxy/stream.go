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
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// stream passes a streamed response through, event by event, and assembles it for logging. Through a
// bridge, each event of the provider's stream is first translated into the client's events.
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
	// failure is the first failure the stream reports in an event of its own
	var failure error
	// pass sends one event of the client's stream
	pass := func(ev sse.Event) error {
		raw, data := ids.rewrite(ev)
		assembler.Add(data)
		if failure == nil {
			failure = inBandFailure(c.in.CallType, string(c.deployment.Provider), data)
		}
		if hold {
			held = append(held, raw)
			return nil
		}
		if !started {
			c.writeHeader(ctx, w, resp.Header, nil, http.StatusOK)
			started = true
		}
		if _, err := w.Write(raw); err != nil {
			return err
		}
		w.Flush()
		return nil
	}
	tr := c.streamTranslator(pass)
	var readErr error
	for {
		ev, err := r.Next()
		if errors.Is(err, io.EOF) {
			readErr = tr.close()
			break
		}
		if err != nil {
			readErr = err
			break
		}
		if c.completionStart.IsZero() {
			c.completionStart = time.Now()
		}
		if readErr = tr.event(ev); readErr != nil {
			break
		}
	}
	c.response = assembler.Response()
	if readErr != nil {
		err := unreachable(ctx, c.deployment.Provider, readErr)
		if te, ok := errors.AsType[*translationError](readErr); ok {
			err = &hook.ServiceError{Service: te.service, StatusCode: http.StatusInternalServerError, Message: te.Error()}
		}
		if !started {
			return err
		}
		// the client already has part of the response: a failure reading the rest ends it with an
		// error event (response.failed on the Responses API), as LiteLLM's does
		if re, ok := errors.AsType[*llm.ReadError](readErr); ok {
			tr.fail(re.Status(), re.Error())
			err = &hook.ServiceError{Service: string(c.deployment.Provider), StatusCode: re.Status(), Message: re.Error()}
		}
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
	failed := tr.classify(failure)
	if failed == nil {
		c.done(c.answered(c.response))
	}
	c.log(ctx, failed)
	return nil
}

// streamTranslator hands the provider's events to pass, translated through the call's bridge if any.
func (c *call) streamTranslator(pass func(sse.Event) error) *streamTranslation {
	t := &streamTranslation{pass: pass, native: &nativeStream{ct: c.in.CallType, model: c.req.Model}}
	if c.bridge != nil {
		t.stream = c.bridge.stream(c.req.Body, c.req.Model, c.deployment.UpstreamModel)
		t.service = string(c.deployment.Provider)
	}
	return t
}

// streamTranslation feeds the client's stream from the provider's.
type streamTranslation struct {
	pass    func(sse.Event) error
	stream  translate.Stream
	native  *nativeStream
	service string
	// passErr is the first error of sending a translated event
	passErr error
}

func (t *streamTranslation) emit(name string, data []byte) {
	if t.passErr == nil {
		t.passErr = t.pass(sse.Event{Name: name, Data: string(data), Raw: sse.Encode(name, data)})
	}
}

// event handles one event of the provider's stream.
func (t *streamTranslation) event(ev sse.Event) error {
	if t.stream == nil {
		t.native.see(ev.Data)
		return t.pass(ev)
	}
	if err := t.stream.Event(ev.Name, []byte(ev.Data), t.emit); err != nil {
		return t.failed(err)
	}
	return t.passErr
}

// close ends the client's stream once the provider's has ended.
func (t *streamTranslation) close() error {
	if t.stream == nil {
		return nil
	}
	if err := t.stream.Close(t.emit); err != nil {
		return t.failed(err)
	}
	return t.passErr
}

// fail ends the client's stream with the exception of status and message: reading the provider's
// stream failed.
func (t *streamTranslation) fail(status int, message string) {
	if t.stream == nil {
		_ = t.pass(t.native.failure(status, message))
		return
	}
	if f, ok := t.stream.(translate.Failer); ok {
		_ = f.Fail(t.emit, status, message)
	}
}

// failureReporter is a translation that keeps the error it failed the client's stream with.
type failureReporter interface{ Failure() error }

// classify gives the failure the client's stream reported the LiteLLM exception class of the error
// the translation failed it with: the failure event carries only a status and a message.
func (t *streamTranslation) classify(failure error) error {
	svc, ok := errors.AsType[*hook.ServiceError](failure)
	if !ok {
		return failure
	}
	fr, ok := t.stream.(failureReporter)
	if !ok {
		return failure
	}
	if he, ok := errors.AsType[*hook.HTTPError](fr.Failure()); ok && svc.Class == "" {
		svc.Class = he.Class
	}
	return failure
}

func (t *streamTranslation) failed(err error) error {
	return &translationError{service: t.service, err: err}
}

// translationError is a provider's stream that could not be translated.
type translationError struct {
	service string
	err     error
}

func (e *translationError) Error() string {
	return "translating the " + e.service + " stream: " + e.err.Error()
}

func (e *translationError) Unwrap() error { return e.err }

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
