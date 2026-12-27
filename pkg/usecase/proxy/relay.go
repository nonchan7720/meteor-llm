package proxy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/midstream"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// clientStream is the stream the client gets: the stream of the deployment that served the call,
// passed event by event (translated through a bridge if the deployment serves the other API), and
// assembled for logging. A stream that fails once it started is handled as LiteLLM's router does
// (see midstream): before output, its events are held back, and its failure is the attempt's, for
// the router to retry or send to a fallback; a Responses stream cut after text goes on with a
// fallback that continues it. A Chat Completions stream is the attempt's only until its first chunk
// (see openFailure), and goes on with a fallback until it generated something (see replaceable).
//
// With post_call guardrails to run, the events are held until the stream ends and the guardrails
// have checked the whole response: a clean verdict releases them as they came, a block replaces them
// (nothing of a blocked response reaches the client). Masks are not applied to a stream, as in
// LiteLLM's default streaming mode (block_only).
type clientStream struct {
	c *call
	w Sink
	// started is set once the response's header went out
	started bool
	stitch  *midstream.Stitch
	// ending follows the events sent, for the response.failed (or error) that ends the stream on a
	// failure
	ending *nativeStream
	// postCall are the guardrails that check the whole response; guarded holds its events for them
	postCall []guardrail.Guardrail
	guarded  [][]byte
	// opened is the stream of the attempt that served the call
	opened *hop
	// res is how the router served the call (the last fallback that continued it)
	res router.Result
	// last is the stream opened last; fallbacks the most fallbacks an attempt was made on, and cut
	// whether a stream was cut before output
	last      *hop
	fallbacks int
	cut       bool
	// tried is the last attempt at the call; attempts counts them
	tried    router.Result
	attempts int
	// gone is the failure writing to the client, once it went away: the rest of the stream is read, not
	// sent (see left)
	gone error
	// chain are the streams opened, in order: each took over the one before it
	chain []*hop
	// failing is set while the proxy's own event ending the stream on a failure goes out
	failing bool
	// messageStartSent is set once a Messages stream's message_start went out
	messageStartSent bool
}

// streamStartFailure is a provider's stream that failed before its first event, answered with its
// error.
type streamStartFailure struct {
	err error
	// answer is what the stream says of itself
	answer answer
}

func (e *streamStartFailure) Error() string { return e.err.Error() }
func (e *streamStartFailure) Unwrap() error { return e.err }

func (c *call) newClientStream(w Sink) *clientStream {
	return &clientStream{
		c: c, w: w, stitch: midstream.NewStitch(),
		ending:   &nativeStream{ct: c.in.CallType, model: c.req.Model},
		postCall: c.s.guardrailsFor(c.req, guardrail.PostCall),
	}
}

// streamed is whether the call is answered by the event stream of resp.
func (c *call) streamed(resp *llm.UpstreamResponse) bool {
	return c.req.Stream && hasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
}

func hasPrefix(s, prefix string) bool { return len(s) >= len(prefix) && s[:len(prefix)] == prefix }

// errCut stops reading a stream whose failure is handled by the client's stream.
var errCut = errors.New("stream cut")

// clientGone is a failure writing to the client: the client went away.
type clientGone struct{ err error }

func (e *clientGone) Error() string { return "client gone: " + e.err.Error() }
func (e *clientGone) Unwrap() error { return e.err }

// notStreamed is a fallback that answered the continuation of a stream without a stream.
type notStreamed struct{ provider llm.Provider }

func (e *notStreamed) Error() string {
	return string(e.provider) + ": answered the continuation of a stream without a stream"
}

// cutError is a stream that failed before it sent output, while a retry or a fallback could take
// over: the attempt's failure, for the router.
type cutError struct {
	hop *hop
	err error
}

func (e *cutError) Error() string { return e.err.Error() }
func (e *cutError) Unwrap() error { return e.err }

// openFailure is the failure of a Chat Completions stream before its first chunk, which LiteLLM's router
// reads before it answers: a failure of the attempt as any other, but that it is logged on a copy of the
// call's logging object (see logFailure).
type openFailure struct {
	// err is the failure as the router and the client get it, logged as LiteLLM logs it
	err, logged error
	// counted is the usage of what was read of the stream, nil for none
	counted *callback.CountedUsage
}

func (e *openFailure) Error() string { return e.err.Error() }
func (e *openFailure) Unwrap() error { return e.err }

// hop is the stream of one deployment.
type hop struct {
	cs         *clientStream
	resp       *llm.UpstreamResponse
	deployment llm.Deployment
	reader     *sse.Reader
	tr         *streamTranslation
	ids        *streamIDs
	assembler  *apiformat.StreamAssembler
	progress   midstream.Progress
	// result is how the router answers if the attempt serves the call
	result router.Result
	// holding holds back the events until output (held), as a retry or a fallback could take over; those
	// of a Chat Completions stream until the router answered with it
	holding bool
	held    []sse.Event
	// ended is set once the provider's stream ended (cleanly or not)
	ended bool
	// failure is the first failure an event passed to the client reported
	failure error
	// failed is the failure event a native Responses stream reported, once it did
	failed *responsesFailure
	// cut is the failure the stream was stopped for: retried or sent to a fallback before output,
	// continued after text, else ended with the proxy's own failure event (synthesized)
	cut       error
	synthesis bool
	// cutEvent is the event that reported the cut, if one did
	cutEvent *sse.Event
	// readErr is the failure reading the stream
	readErr error
	// ending is set while the stream's own failure event goes out: it is not a failure to handle
	ending bool
	// path is the path of the provider's API that streams, terminated set once the event ending its
	// stream came
	path       string
	terminated bool
	// lineByLine is whether LiteLLM reads the provider's stream line by line, as it does Anthropic's; over
	// is set once such a stream is read no further
	lineByLine, over bool
	// begun is set once reading the stream began
	begun bool
	// events counts the events the stream sent
	events int
	// partial is the usage of a stream cut short, when known
	partial *midstream.Usage
	// attempt is the number of the attempt that opened the stream
	attempt int
	// started is the usage the provider's stream began with (a Messages stream's message_start), and
	// delivered the output tokens its last message_delta reported
	started   map[string]any
	delivered int
	// asked is the Responses request the stream answers, when its provider speaks that API
	asked map[string]any
	// chat is the chat messages LiteLLM sends for the stream, when it reaches the provider through
	// a chat call
	chat []any
	// wrapped is what LiteLLM's stream wrapper keeps of the chunks, when h translates a chat stream
	wrapped *chatReading
	// reported is set once the attempt that opened the stream logged its failure
	reported bool
	// frames are the frames of a Messages API stream as the provider sent them, which the response
	// cache keeps
	frames []string
	// retryOnly is a Messages stream only a retry may take over (see router.Attempting): its
	// message_start goes out at once
	retryOnly bool
	// opensRead and endsRead are where the provider's event being read stood in its read of the
	// transport, both true when apart is; opensRun whether the next begins a run of frames (see live)
	opensRead, endsRead, opensRun, apart bool
	// repeats is set while the Messages stream may still send the message_start the client already
	// got from a stream before it, which is dropped
	repeats bool
}

// open starts the stream of resp, the attempt at.
func (cs *clientStream) open(resp *llm.UpstreamResponse, at router.Attempting) *hop {
	c := cs.c
	h := &hop{
		cs: cs, resp: resp, deployment: c.deployment, reader: sse.NewReader(resp.Body),
		ids: &streamIDs{c: c}, assembler: apiformat.NewStreamAssembler(c.in.CallType),
		result: at.Result, holding: at.Recoverable, attempt: cs.attempts, path: c.upstreamPath(),
	}
	if c.in.CallType == hook.CallTypeAnthropicMessages {
		// a request that continues a thread names the answering attempt's message id in its next turn
		h.retryOnly = at.RetryOnly && c.req.Body["thread"] == nil
		h.repeats = cs.messageStartSent
	}
	h.holding = h.holding || h.chatCall()
	// a stream LiteLLM makes the frames of, translated or relayed, comes one by one
	_, h.apart = resp.Body.(llm.RelayedBody)
	h.lineByLine = !h.apart && h.path == upstreamPath(hook.CallTypeAnthropicMessages)
	h.apart = h.apart || c.bridge != nil
	h.opensRun = true
	c.serving(at.Result)
	h.tr = c.streamTranslator(h.pass, cs.ending)
	switch {
	case c.bridge == nil && c.in.CallType == hook.CallTypeResponses:
		h.asked = c.req.Body
		if c.continued != nil {
			h.asked = c.continued
		}
	case c.bridge != nil && c.bridge.path == upstreamPath(hook.CallTypeResponses):
		h.asked = c.translated
	case c.bridge != nil && c.bridge.chat != nil:
		h.chat = c.bridge.chat(c.req.Body, c.deployment.UpstreamModel)
	}
	if w, ok := h.tr.stream.(interface{ reading() *chatReading }); ok {
		h.wrapped = w.reading()
		h.wrapped.count, h.wrapped.promptTokens = c.countTokens, h.promptTokens
	}
	cs.last = h
	cs.chain = append(cs.chain, h)
	return h
}

// try notes an attempt at the call.
func (cs *clientStream) try(at router.Attempting) {
	cs.attempts++
	cs.tried = at.Result
	cs.fallbacks = max(cs.fallbacks, at.Result.Fallbacks)
}

func (h *hop) ct() hook.CallType { return h.cs.c.in.CallType }

// serving names the group of the attempt at in the chunks of its Chat Completions stream (see chunkModel).
func (c *call) serving(at router.Result) {
	c.attemptGroup = ""
	if at.Fallbacks > 0 {
		c.attemptGroup = at.Group
	}
}

// fellBack keeps the group of res, which served a Chat Completions stream or took one over, if it is the
// first fallback that did.
func (c *call) fellBack(res router.Result) {
	if res.Fallbacks > 0 && c.fallbackGroup == "" {
		c.fallbackGroup = res.Group
	}
}

// chunkModel is the model the chunks of a Chat Completions stream name: the one the client asked for
// until a fallback serves the stream, then the group of the first that did, though another took over from
// it (async_data_generator keeps the first it reads).
func (c *call) chunkModel() string {
	return cmp.Or(c.fallbackGroup, c.attemptGroup, c.req.Model)
}

// chatCall is whether the client called the Chat Completions API.
func (h *hop) chatCall() bool { return h.ct() == hook.CallTypeCompletion }

// bridged is a stream translated from the other API's.
func (h *hop) bridged() bool { return h.tr.stream != nil }

// pass handles one event of the client's stream.
func (h *hop) pass(ev sse.Event) error {
	raw, data := h.ids.rewrite(ev)
	if h.chatCall() {
		// the usage chunk carries the bill, which the log records too
		if stamped := h.cs.c.stampCost(data); !bytes.Equal(stamped, data) {
			data = stamped
			if len(raw) > 0 {
				raw = sse.Encode(ev.Name, data)
			}
		}
	}
	ev = sse.Event{Name: ev.Name, Data: string(data), Raw: raw}
	if h.cs.c.unpriced {
		if combined := combineUsage(data); !bytes.Equal(combined, data) && len(raw) > 0 {
			// the log has the usage as it came
			ev.Data, ev.Raw = string(combined), sse.Encode(ev.Name, combined)
		}
	}
	if f := h.inBandFailure(data); f != nil && !h.ending && h.stops(f, data) {
		h.cut, h.cutEvent = f, &ev
		return errCut
	}
	defer func() { h.events++ }()
	h.assembler.Add(data)
	if h.cs.c.cache.store && h.ct() == hook.CallTypeAnthropicMessages {
		h.frames = append(h.frames, string(raw))
	}
	if h.failure == nil {
		if h.failure = h.inBandFailure(data); h.failure != nil && h.bridged() {
			// the translation raised it, not the provider's stream
			h.cs.failing = true
		}
	}
	h.progress.See(h.ct(), data)
	if h.repeats {
		// the client has the message_start of a stream this one took over from: LiteLLM drops this
		// one's, ahead of which only keepalives may come
		if isMessageStart(data) {
			h.repeats = false
			return nil
		}
		h.repeats = isKeepalive(ev)
	}
	if h.holding && (h.chatCall() || !h.progress.Output()) {
		if h.ct() == hook.CallTypeAnthropicMessages && h.live(ev) {
			h.cs.send(h, ev)
			return nil
		}
		h.held = append(h.held, ev)
		return nil
	}
	h.flush(ev)
	return nil
}

// live is whether a Messages stream's frame goes out while its frames are held. LiteLLM reads the
// stream of a fallback frame by frame, and sends a ping at once. It reads the first stream as the
// transport delivers it: only a ping that came alone goes out. A stream only a retry may take over is
// read in runs, a read's frames but for its message_start, which stands apart: a keepalive goes out
// when it is a run of its own, and the message_start when no frame is held.
func (h *hop) live(ev sse.Event) bool {
	if h.retryOnly {
		start := isMessageStart([]byte(ev.Data))
		opens := h.opensRun
		h.opensRun = start || h.endsRead
		return start && len(h.held) == 0 || isKeepalive(ev) && opens && h.endsRead
	}
	return isPing([]byte(ev.Data)) && (h.result.Fallbacks > 0 || h.opensRead && h.endsRead)
}

// flush sends the events held, then ev if any.
func (h *hop) flush(ev ...sse.Event) {
	held := h.held
	h.held = nil
	for _, e := range append(held, ev...) {
		h.cs.send(h, e)
	}
}

func isPing(data []byte) bool { return eventType(data) == "ping" }

// isKeepalive is whether ev is a ping, or a comment.
func isKeepalive(ev sse.Event) bool {
	return isPing([]byte(ev.Data)) || ev.Name == "" && ev.Data == "" && bytes.HasPrefix(ev.Raw, []byte(":"))
}

func isMessageStart(data []byte) bool { return eventType(data) == "message_start" }

func eventType(data []byte) string {
	var ev struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(data, &ev)
	return ev.Type
}

// stops is whether the failure an event reports stops the stream for the client's stream to handle:
// before output, one a retry or a fallback may serve (a Chat Completions stream's, see replaceable); after output, a Responses stream's failure
// that it may continue on a fallback, or a provider's own failure event of a Responses stream, which
// the client never gets (the proxy's response.failed replaces it, as LiteLLM's does).
func (h *hop) stops(f error, data []byte) bool {
	status := statusOf(f)
	if h.chatCall() {
		return h.events == 0 || h.replaceable(f)
	}
	if !h.progress.Output() && h.holding && h.passing(status) {
		return !h.raisedAfterFirst()
	}
	if h.ct() != hook.CallTypeResponses {
		return false
	}
	h.partial = failedUsage(data)
	if h.continuable(status) {
		return true
	}
	// a bridge's failure event ends the stream as it is, but for one that begins with another's events
	h.synthesis = !h.bridged() || !h.cs.started && h.cs.lifecycle(h) != h
	return h.synthesis
}

// replaceable is whether a Chat Completions stream that failed with f after its first chunk may go on with
// a fallback: until it generated something, unless the request is to blame (a context window aside, which
// a fallback may have).
func (h *hop) replaceable(f error) bool {
	if !h.chatCall() || h.progress.Output() {
		return false
	}
	class := router.FailureOf(h.tr.classify(f)).Class
	if raised := h.raised(); raised != nil {
		class = raised.Class
	}
	return h.passing(statusOf(f)) || class == "ContextWindowExceededError"
}

// raised is the exception the client gets for the failure of the stream, nil when it is the one logged.
func (h *hop) raised() *hook.ServiceError {
	if s, ok := h.tr.stream.(interface{ Raised() *hook.ServiceError }); ok {
		return s.Raised()
	}
	return nil
}

// raisedAfterFirst is whether a failure of the stream is an exception raised once it sent its first
// event, which LiteLLM does not take over: a Bedrock stream's exceptions (and failures reading it),
// which the proxy relays as error events of the Messages API.
func (h *hop) raisedAfterFirst() bool {
	return !h.bridged() && h.ct() == hook.CallTypeAnthropicMessages && h.deployment.Provider == llm.ProviderBedrock && h.events > 0
}

// continuable is whether the stream, cut after it sent text, may go on with a fallback.
func (h *hop) continuable(status int) bool {
	return h.ct() == hook.CallTypeResponses && h.progress.Output() && h.progress.Text() != "" &&
		!h.progress.ToolCall() && h.passing(status)
}

// passing is whether another deployment may serve the stream that failed with status: a timeout of
// reading a relayed stream, which an event reports, is one as reading another stream is.
func (h *hop) passing(status int) bool {
	re, ok := h.dropped()
	return midstream.Continuable(status) || ok && re.Kind == llm.ReadTimeout
}

func statusOf(err error) int {
	if svc, ok := errors.AsType[*hook.ServiceError](err); ok {
		return svc.StatusCode
	}
	return 0
}

// failedUsage is the usage a Responses failure event reports, nil when it reports none.
func failedUsage(data []byte) *midstream.Usage {
	var ev struct {
		Response *struct {
			Usage *struct {
				Input  int64 `json:"input_tokens"`
				Output int64 `json:"output_tokens"`
				Total  int64 `json:"total_tokens"`
			} `json:"usage"`
		} `json:"response"`
	}
	if json.Unmarshal(data, &ev) != nil || ev.Response == nil || ev.Response.Usage == nil {
		return nil
	}
	u := ev.Response.Usage
	return &midstream.Usage{Input: u.Input, Output: u.Output, Total: u.Total}
}

// opening is whether the stream is its attempt's still: a failure now is the attempt's.
func (h *hop) opening() bool {
	if h.chatCall() {
		return h.events == 0
	}
	return h.holding && !h.progress.Output()
}

// read reads the stream until it ends or is cut; with untilOutput, only until the events held
// back are released (at once when none are).
func (h *hop) read(ctx context.Context, untilOutput bool) {
	c := h.cs.c
	for !h.ended && h.cut == nil {
		if untilOutput && !h.opening() {
			return
		}
		if !h.begun {
			h.begun = true
			if h.stopped(h.tr.start()) {
				return
			}
		}
		var ev sse.Event
		err := io.EOF
		if !h.over {
			ev, err = h.reader.Next()
		}
		var skip, done bool
		if err == nil {
			if ev, skip, done = h.readEvent(ev); done {
				err = io.EOF
			}
		}
		if err != nil {
			h.ended = true
			if errors.Is(err, io.EOF) && h.stopped(h.tr.drain()) {
				return
			}
			if h.readErr = h.endOf(err, errors.Is(err, io.EOF)); h.readErr == nil {
				_ = h.stopped(h.tr.close())
			}
			return
		}
		if skip {
			continue
		}
		if c.completionStart.IsZero() {
			c.completionStart = time.Now()
		}
		if f, ok := h.tr.stream.(interface{ Fragmented() bool }); ok && f.Fragmented() {
			// LiteLLM does not read the event by itself, so not its usage either
		} else if h.started == nil {
			h.started = startUsage([]byte(ev.Data))
		} else if n, ok := deltaOutput([]byte(ev.Data)); ok {
			h.delivered = n
		}
		h.opensRead, h.endsRead = ev.OpensRead || h.apart, ev.EndsRead || h.apart
		if h.stopped(h.tr.event(ev)) {
			return
		}
	}
	_ = ctx
}

// stopped is whether err, of handling an event, stops the reading: the stream cannot be translated.
func (h *hop) stopped(err error) bool {
	if err == nil || errors.Is(err, errCut) {
		return false
	}
	h.ended, h.readErr = true, err
	return true
}

// startUsage is the usage of a Messages stream's message_start event, nil for another event.
func startUsage(data []byte) map[string]any {
	if !bytes.Contains(data, []byte(`"message_start"`)) {
		return nil
	}
	var ev struct {
		Type    string `json:"type"`
		Message struct {
			Usage map[string]any `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(data, &ev) != nil || ev.Type != "message_start" {
		return nil
	}
	return ev.Message.Usage
}

// deltaOutput is the output tokens of a Messages stream's message_delta.
func deltaOutput(data []byte) (int, bool) {
	if !bytes.Contains(data, []byte(`"message_delta"`)) {
		return 0, false
	}
	var ev struct {
		Type  string `json:"type"`
		Usage struct {
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(data, &ev) != nil || ev.Type != "message_delta" {
		return 0, false
	}
	return ev.Usage.OutputTokens, true
}

// exception is the exception the provider ended h's relayed stream with (an exception in Bedrock's
// event stream), once the event that reports it was read; nil else.
func (h *hop) exception() *hook.HTTPError {
	b, ok := h.resp.Body.(llm.RelayedBody)
	if !ok {
		return nil
	}
	he, _ := errors.AsType[*hook.HTTPError](b.Failure())
	return he
}

// inBandFailure is the failure an event of h's stream reports (see inBandFailure); for the event
// that reports the exception a relayed stream ended with, that exception, of which the event tells
// only part.
func (h *hop) inBandFailure(data []byte) error {
	var f error
	if h.ct() == hook.CallTypeResponses && !h.bridged() {
		if rf := readResponsesFailure(h.deployment.Provider, data); rf != nil {
			h.failed, f = rf, rf.err
		}
	} else {
		f = inBandFailure(h.ct(), string(h.deployment.Provider), data)
	}
	if f == nil {
		return nil
	}
	if he := h.exception(); he != nil {
		msg, _ := he.MessageAndFields()
		return &hook.ServiceError{Service: string(h.deployment.Provider), StatusCode: he.StatusCode, Class: he.Class, Message: msg}
	}
	return f
}

// dropped is the failure reading h's stream when its connection broke or timed out: httpx's
// ReadError or ReadTimeout, as LiteLLM logs it. A relayed stream (Bedrock's) reports such a failure
// with an event of its own, which may cut the stream: its body says the event was read.
func (h *hop) dropped() (*llm.ReadError, bool) {
	if b, ok := h.resp.Body.(llm.RelayedBody); ok {
		if re, ok := errors.AsType[*llm.ReadError](b.Failure()); ok && re != nil {
			return re, true
		}
	}
	re, ok := errors.AsType[*llm.ReadError](h.readErr)
	return re, ok && h.cut == nil
}

// logged is the failure err of h's stream as LiteLLM logs it: a broken connection is httpx's
// ReadError (ReadTimeout for a timeout); a native Responses stream's failure is the router's
// MidStreamFallbackError, with the status of the failure, unless LiteLLM's stream logs the
// provider's error itself (see responsesFailure); a translated stream's, the translation's (LiteLLM
// logs the failure of the call in the other API it reads); a relayed stream the provider ended with
// an exception, that exception; a Messages stream cut before its content, an InternalServerError.
func (h *hop) logged(err error) error {
	service := string(h.deployment.Provider)
	switch re, dropped := h.dropped(); {
	case dropped:
		return h.brokenStream(re)
	case h.exception() != nil:
		he := h.exception()
		msg, _ := he.MessageAndFields()
		return &hook.ServiceError{Service: service, StatusCode: he.StatusCode, Class: he.Class, Message: msg}
	case h.failed != nil && !h.failed.midStream:
		return h.failed.logged()
	case h.bridged() && h.failed == nil:
		return h.tr.classify(err)
	case h.ct() == hook.CallTypeResponses || h.failed != nil:
		if h.failed != nil {
			err = h.failed.err
		}
		return &hook.ServiceError{
			Service: service, StatusCode: cmp.Or(statusOf(err), http.StatusInternalServerError),
			Class: "MidStreamFallbackError", Message: err.Error(),
		}
	}
	return &hook.ServiceError{Service: service, StatusCode: http.StatusInternalServerError, Class: "InternalServerError", Message: err.Error()}
}

// counted is the usage of h's stream so far, as LiteLLM logs a stream that failed: the prompt
// tokens its start reported and the output tokens its last message_delta did, else the tokens of
// what it generated; without that start, LiteLLM's
// estimate of a stream that generated something; nil else.
func (h *hop) counted() *callback.CountedUsage {
	if h.wrapped != nil {
		return h.wrapped.counted()
	}
	c := h.cs.c
	generated := h.progress.Generated()
	if h.started != nil {
		read, write := intOf(h.started["cache_read_input_tokens"]), intOf(h.started["cache_creation_input_tokens"])
		completion := h.delivered
		if completion == 0 {
			completion = c.countTokens(generated)
		}
		return &callback.CountedUsage{
			Prompt: intOf(h.started["input_tokens"]) + read + write, CacheRead: read, CacheWrite: write,
			Completion: completion, Details: callback.ReadDetails,
		}
	}
	if generated == "" {
		return nil
	}
	return h.estimate()
}

// estimate is LiteLLM's estimate of the usage of h's stream: the tokens of the request it answers, a
// chat stream's chat messages, else a Responses stream's request (translated or not), and of what it
// generated; nil when it has neither.
func (h *hop) estimate() *callback.CountedUsage {
	c := h.cs.c
	if h.asked == nil && h.chat == nil {
		return nil
	}
	u := &callback.CountedUsage{Prompt: h.promptTokens(), Completion: c.countTokens(h.progress.Generated())}
	if h.chat != nil {
		u.Details = callback.ChatDetails
	}
	return u
}

// promptTokens is the tokens of the request h's stream answers (see estimate).
func (h *hop) promptTokens() int {
	tokens := h.cs.c.s.tokens
	switch {
	case tokens == nil:
		return 0
	case h.chat != nil:
		return tokens.ChatPrompt(h.chat)
	default:
		return tokens.ResponsesPrompt(h.asked)
	}
}

func intOf(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	}
	return 0
}

// cutFailure is the failure the stream was cut for, or failed reading with.
func (h *hop) cutFailure() error {
	if h.cut != nil {
		return h.cut
	}
	if h.readErr != nil {
		return h.readFailure(context.Background())
	}
	return errCut
}

// readFailure is the failure reading the stream, as the client's error.
func (h *hop) readFailure(ctx context.Context) error {
	err := unreachable(ctx, h.deployment.Provider, h.readErr)
	if te, ok := errors.AsType[*translationError](h.readErr); ok {
		err = &hook.ServiceError{Service: te.service, StatusCode: http.StatusInternalServerError, Message: te.Error()}
	}
	return err
}

// beforeOutput reads the stream of an attempt until it sends output. A failure before then, while
// a retry or a fallback could take over, is the attempt's (a *cutError).
func (h *hop) beforeOutput(ctx context.Context) error {
	h.read(ctx, true)
	if !h.opening() || h.cs.gone != nil {
		return nil
	}
	var err error
	switch {
	case h.cut != nil && !h.synthesis:
		err = h.cut
	case h.readErr != nil && !h.raisedAfterFirst():
		err = h.readFailure(ctx)
	default:
		return nil
	}
	_ = h.resp.Body.Close()
	if h.chatCall() {
		logged := h.logged(err)
		if raised := h.raised(); raised != nil {
			return &openFailure{err: raised, logged: logged, counted: h.counted()}
		}
		return &openFailure{err: logged, logged: logged, counted: h.counted()}
	}
	h.cs.cut = true
	return router.AnsweredStream(router.BeforeOutput(&cutError{hop: h, err: err}))
}

// send sends one event to the client, unless it went away.
func (cs *clientStream) send(h *hop, ev sse.Event) {
	c := cs.c
	raw := ev.Raw
	if len(raw) == 0 {
		// read by the proxy alone (translate.Unsent)
		return
	}
	if data, ok := c.asRouter(h.deployment.ModelName, []byte(ev.Data)); ok {
		raw, ev.Data = sse.Encode(ev.Name, data), string(data)
	}
	if c.in.CallType == hook.CallTypeResponses {
		if data := c.stampCost(cs.stitch.Event([]byte(ev.Data))); string(data) != ev.Data {
			raw, ev.Data = sse.Encode(ev.Name, data), string(data)
		}
		cs.ending.see(ev.Data)
	}
	if c.in.CallType == hook.CallTypeAnthropicMessages && isMessageStart([]byte(ev.Data)) {
		cs.messageStartSent = true
	}
	if cs.gone != nil {
		return
	}
	if len(cs.postCall) > 0 {
		cs.guarded = append(cs.guarded, raw)
		return
	}
	cs.start(h)
	if _, err := cs.w.Write(raw); err != nil {
		cs.gone = &clientGone{err}
		return
	}
	cs.w.Flush()
}

// start sends the response's header, once, with what the router says of the attempt h.
func (cs *clientStream) start(h *hop) {
	if cs.started {
		return
	}
	cs.started = true
	if h.result.Fallbacks > 0 {
		cs.c.fallbackStarted = true
	}
	cs.describe(h)
	cs.c.streamHeader(context.Background(), cs.w)
}

// describe sets the headers that say where the stream of h came from.
func (cs *clientStream) describe(h *hop) {
	// LiteLLM names the stream opened last, whichever failure it answers with
	from := cs.last
	if h.result.Deployment.ID != "" {
		from = cs.routed(h)
	}
	cs.c.answerHeaders(cs.w.Header(), from.answer(), true)
}

// answer is what the answer with h says of itself.
func (h *hop) answer() answer {
	group := h.result.Group
	if group == "" {
		group = h.deployment.ModelName
	}
	return answerOf(h.deployment, group, h.resp)
}

// streamHeader sends the header of a stream.
func (c *call) streamHeader(ctx context.Context, w Sink) {
	h := w.Header()
	setHeaders(h, cost.StreamHeaders())
	h.Set("Content-Type", "text/event-stream")
	unbuffered(h)
	c.writeHeader(ctx, w, nil, http.StatusOK)
}

// unbuffered asks the caches and proxies in front not to hold a stream's events back.
func unbuffered(h http.Header) {
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
}

// routed sets the headers that say how the router served the call through h (see call.routed): the
// fallbacks attempted count those a stream failed on before output, but not those that refused the
// call after a cut. Once another stream took over a Responses or Messages stream, they are what
// LiteLLM's stream wrappers carry (see takeoverHeaders). from is the stream the answer names.
func (cs *clientStream) routed(h *hop) (from *hop) {
	cs.c.routed(cs.w, h.result)
	if h.chatCall() {
		return h
	}
	header := cs.w.Header()
	chain := cs.chain[:slices.Index(cs.chain, h)+1]
	if ct := cs.c.in.CallType; len(chain) > 1 && (ct == hook.CallTypeResponses || ct == hook.CallTypeAnthropicMessages) {
		carried := takeoverHeaders(ct, chain, !cs.failing)
		carried.set(header)
		return carried.from
	}
	switch n := cs.fallbacksOf(h); {
	case n > 0 || cs.refused():
		header.Set("x-litellm-attempted-fallbacks", strconv.Itoa(n))
	case cs.cut:
		header.Del("x-litellm-attempted-fallbacks")
	}
	return cs.last
}

// end ends the client's stream after h, its last stream, with the failure err, and logs the call
// (see logStream) unless the post_call guardrails block what the client got, whose verdict end
// returns then.
func (cs *clientStream) end(ctx context.Context, h *hop, err error) error {
	c := cs.c
	c.response = h.assembler.Response()
	c.deployment, c.endpoint = h.deployment, h.resp.URL
	if h.attempt < cs.attempts && c.in.CallType == hook.CallTypeAnthropicMessages {
		// another attempt took over before output: what h held back is not the answer
		h.held = nil
	}
	// begun is set when the client's events are another stream's, which the failure goes on from
	begun := false
	if h.chatCall() && !cs.started && len(cs.guarded) == 0 && !h.sends() {
		return cs.failUnsent(ctx, h, err)
	}
	if !cs.started && c.in.CallType == hook.CallTypeResponses {
		if from := cs.lifecycle(h); from != h {
			from.flush()
			begun = true
		}
	}
	h.flush()
	h.ending = true
	// what goes out from here is the proxy's own failure event (or the provider's that it raised)
	cs.failing = true
	re, read := errors.AsType[*llm.ReadError](h.readErr)
	switch {
	case h.cutEvent != nil && (h.bridged() || c.in.CallType == hook.CallTypeAnthropicMessages):
		// the bridge's own failure event, or a Messages stream's error frame
		ev := *h.cutEvent
		switch {
		case begun:
			ev = cs.ending.goOn(ev)
		case h.chatCall():
			ev.Raw = append(ev.Raw, sse.Encode("", chatDone)...)
		}
		cs.send(h, ev)
	case h.cutEvent == nil && read:
		// a failure reading the rest ends the stream with an error event (response.failed on the
		// Responses API), as LiteLLM's does
		if begun {
			cs.send(h, cs.ending.failure(re.Status(), re.Error(), reportedError{}))
		} else {
			h.tr.fail(re.Status(), re.Error())
		}
		err = &hook.ServiceError{Service: string(h.deployment.Provider), StatusCode: re.Status(), Message: re.Error()}
	default:
		// the provider's failure of a Responses or Chat Completions stream, or one that could not be
		// translated
		status, message := failureOf(err)
		var of reportedError
		if h.cutEvent != nil {
			of = inBandError(h.deployment.Provider, []byte(h.cutEvent.Data))
		}
		cs.send(h, cs.ending.failure(status, message, of))
	}
	err = h.tr.classify(err)
	cs.res.Done(router.Outcome{Err: h.routed(err)})
	if blocked := cs.guard(ctx); blocked != nil {
		return c.blockOr(ctx, cs.w, blocked)
	}
	cs.writeGuarded()
	c.logStream(ctx, h, err)
	return nil
}

// failureOf is the status and message of the failure event that ends a stream with err.
func failureOf(err error) (int, string) {
	if status, message, _, ok := hook.Describe(err); ok {
		return status, message
	}
	return http.StatusInternalServerError, err.Error()
}

// failStarted ends the answer of a call no attempt served, once a stream was its answer, with the
// failure err: one whose response started (a keepalive went out), and one of the Responses API, whose
// last stream's events so far come first. LiteLLM's proxy answers either with a stream.
func (cs *clientStream) failStarted(ctx context.Context, err error) {
	c := cs.c
	status, message := failureOf(err)
	h := cs.last
	if c.in.CallType == hook.CallTypeResponses {
		cs.lifecycle(h).flush()
	}
	cs.failing = true
	cs.send(h, cs.ending.failure(status, message, reportedError{}))
	cs.writeGuarded()
	_ = c.failureHooks(ctx, err)
	c.log(ctx, err)
}

// guard runs the post_call guardrails on the response the client gets: the text of the streams a
// fallback continued, then the last's. It returns their verdict, nil when they let it through.
func (cs *clientStream) guard(ctx context.Context) error {
	c := cs.c
	if len(cs.postCall) == 0 || (c.response == nil && c.continuation == nil) {
		return nil
	}
	if cs.last != nil {
		// a block replaces the events of a stream LiteLLM already answered with
		cs.describe(cs.last)
	}
	// check a copy: a mask is not applied, and the log keeps what the provider sent
	checked := map[string]any{"object": "response", "output": []any{}}
	if c.response != nil {
		checked = deepCopy(c.response)
	}
	if c.continuation != nil {
		prependText(checked, c.continuation.Text())
	}
	for _, g := range cs.postCall {
		if err := apiformat.GuardResponse(ctx, g, c.req, checked, guardrail.PostCall); err != nil {
			return err
		}
	}
	return nil
}

// prependText puts text ahead of a Responses response's text: in its first output text, else as a
// message of its own.
func prependText(resp map[string]any, text string) {
	output, _ := resp["output"].([]any)
	for _, it := range output {
		item, _ := it.(map[string]any)
		if item["type"] != "message" {
			continue
		}
		content, _ := item["content"].([]any)
		for _, p := range content {
			if part, _ := p.(map[string]any); part["type"] == "output_text" {
				t, _ := part["text"].(string)
				part["text"] = text + t
				return
			}
		}
	}
	msg := map[string]any{"type": "message", "role": "assistant", "content": []any{
		map[string]any{"type": "output_text", "text": text},
	}}
	resp["output"] = append([]any{msg}, output...)
}

// left ends a call whose client went away. The provider goes on and bills the whole response, so the
// rest of its stream was read (to no one) for the usage it ends with; the call is logged with the
// client's failure (the deployment did its part) and the cost of the whole response.
func (cs *clientStream) left(ctx context.Context, h *hop) error {
	c := cs.c
	h.held = nil
	_ = h.resp.Body.Close()
	c.response = h.assembler.Response()
	c.deployment, c.endpoint = h.deployment, h.resp.URL
	c.log(ctx, cs.gone)
	return nil
}

// run relays the stream of the attempt that served the call to its end.
func (cs *clientStream) run(ctx context.Context, res router.Result) error {
	h := cs.opened
	cs.res = res
	defer func() { cs.res.Done(router.Outcome{}) }()
	h.result = res
	cs.c.fellBack(res)
	for {
		h.holding = h.holding && !h.chatCall()
		h.flush()
		h.read(ctx, false)
		if cs.gone != nil {
			return cs.left(ctx, h)
		}
		_ = h.resp.Body.Close()
		cut := h.cut
		if _, read := errors.AsType[*llm.ReadError](h.readErr); cut == nil && read && h.bridged() {
			cut = h.readFailure(ctx)
		}
		var next *hop
		var err error
		switch {
		case cut != nil && h.replaceable(cut):
			next, err = cs.replace(ctx, h, cut)
		case cut == nil || h.synthesis || !h.continuable(statusOf(cut)):
			return cs.finish(ctx, h)
		default:
			next, err = cs.continueOn(ctx, h, cut)
		}
		if err != nil {
			if last := cs.last; !h.chatCall() && last != h && last.attempt == cs.attempts {
				// a fallback failed before output: its events so far, then the failure
				h, cut = last, last.cutFailure()
			} else if ns, ok := errors.AsType[*notStreamed](err); ok {
				// the stream ends with the fallback's failure, not the provider's
				h.cutEvent, cut = nil, &hook.ServiceError{Service: string(ns.provider), StatusCode: http.StatusInternalServerError, Message: ns.Error()}
			}
			return cs.end(ctx, h, cut)
		}
		h = next
	}
}

// continueOn goes on with a fallback after h was cut by cut once it sent text. It returns the stream
// of the fallback, or the failure to go on.
func (cs *clientStream) continueOn(ctx context.Context, h *hop, cut error) (*hop, error) {
	c := cs.c
	if c.continuation == nil {
		c.continuation, c.continued = midstream.NewContinuation(c.req.Body), c.req.Body
	}
	// the text of this stream, as the client got it (without the whitespace of a seam)
	text := strings.TrimPrefix(cs.stitch.Text(), c.continuation.Text())
	body, ok := c.continuation.Next(c.continued, cs.stitch.Text(), c.countTokens)
	if !ok {
		return nil, cut
	}
	cs.failedOver(ctx, h, cut)
	partial := h.partial
	if h.bridged() {
		n := int64(c.countTokens(text))
		partial = &midstream.Usage{Output: n, Total: n}
	}
	c.continued = body
	cs.stitch.Adopt(c.continuation.Text(), partial)
	return cs.fallBack(ctx, cut)
}

// replace goes on with a fallback after h, a Chat Completions stream that generated nothing yet, failed
// with cut: the fallback answers the call anew.
func (cs *clientStream) replace(ctx context.Context, h *hop, cut error) (*hop, error) {
	cs.failedOver(ctx, h, cut)
	next, err := cs.fallBack(ctx, cut)
	if err == nil {
		c := cs.c
		if c.unpriced = true; c.takeovers == 0 {
			c.tookOver = next.deployment
		}
		c.takeovers++
		c.fellBack(next.result)
	}
	return next, err
}

// failedOver logs that h failed with cut, as the router does as it falls back, whatever the fallbacks do,
// and counts what the provider billed for it.
func (cs *clientStream) failedOver(ctx context.Context, h *hop, cut error) {
	c := cs.c
	in, p := c.streamFailure(h, cut)
	c.logFailure(ctx, in, p, failedStream, h.readsResponses())
	h.reported = true
	c.chargeCut(in.Counted)
}

// fallBack has a fallback take over from a stream that failed with cut once the router answered with it.
func (cs *clientStream) fallBack(ctx context.Context, cut error) (*hop, error) {
	c := cs.c
	cs.opened = nil
	res, err := cs.res.FallBack(ctx, cut, c.attemptStream)
	if err != nil {
		return nil, err
	}
	cs.res = res
	c.servedGroup = res.Group
	c.done = res.Done
	next := cs.opened
	next.result = res
	return next, nil
}

func (c *call) countTokens(text string) int {
	if c.s.tokens == nil {
		return 0
	}
	return c.s.tokens.Count(text)
}

// finish ends the client's stream after h, its last stream, ended.
func (cs *clientStream) finish(ctx context.Context, h *hop) error {
	c := cs.c
	c.response = h.assembler.Response()
	if h.cut != nil {
		// a failure that is neither retried nor continued
		return cs.end(ctx, h, h.cut)
	}
	if h.readErr != nil {
		err := h.readFailure(ctx)
		if !cs.started && len(cs.guarded) == 0 && !h.sends() && !c.answersFailed() {
			return cs.failUnsent(ctx, h, err)
		}
		return cs.end(ctx, h, err)
	}
	if h.flush(); cs.gone != nil {
		return cs.left(ctx, h)
	}
	c.whole = h.failure == nil
	if err := cs.guard(ctx); err != nil {
		return c.blockOr(ctx, cs.w, err)
	}
	cs.start(h)
	cs.writeGuarded()
	failed := h.tr.classify(h.failure)
	if failed == nil {
		c.done(c.answered(c.response))
		c.storeStream(ctx, h.frames, h.tr.chatCompletion())
		if !h.unlogged() {
			if h.wrapped != nil && h.ct() != hook.CallTypeResponses {
				c.counted = h.wrapped.logged()
			}
			c.log(ctx, nil)
		}
		return nil
	}
	cs.res.Done(router.Outcome{Err: h.routed(failed)})
	c.logStream(ctx, h, failed)
	return nil
}

// routed is the failure err of h's stream as the router counts it against the deployment.
func (h *hop) routed(err error) error {
	if raised := h.raised(); raised != nil {
		return raised
	}
	return err
}

// sends is whether h holds back an event for the client.
func (h *hop) sends() bool {
	return slices.ContainsFunc(h.held, func(ev sse.Event) bool { return len(ev.Raw) > 0 })
}

// failUnsent ends a call whose stream h failed with err before the client got any of it: it is answered
// with the failure, which is logged as the stream's.
func (cs *clientStream) failUnsent(ctx context.Context, h *hop, err error) error {
	c := cs.c
	if h.chatCall() {
		c.routed(cs.w, h.result)
		c.failedStream = new(h.answer())
	} else {
		c.failedStream = new(cs.attempted(cs.fallbacks))
	}
	c.logStream(ctx, h, err)
	c.ended = true
	return err
}

// writeGuarded sends the events held for the post_call guardrails.
func (cs *clientStream) writeGuarded() {
	if len(cs.guarded) == 0 {
		return
	}
	cs.start(cs.last)
	for _, raw := range cs.guarded {
		_, _ = cs.w.Write(raw)
	}
	cs.guarded = nil
	cs.w.Flush()
}

// attempted sets the headers of an error answer that say what the router tried, as LiteLLM's: the
// fallbacks attempted are those of the attempt whose failure is the answer. A Messages call a stream
// answered, which failed with nothing sent, has the headers of the first stream's wrapper (see
// takeoverHeaders). The answer names the stream returned, if one opened.
func (cs *clientStream) attempted(fallbacks int) (from answer) {
	if cs.c.in.CallType == hook.CallTypeAnthropicMessages && len(cs.chain) > 0 {
		carried := takeoverHeaders(cs.c.in.CallType, cs.chain, false)
		carried.set(cs.w.Header())
		return carried.from.answer()
	}
	cs.w.Header().Set("x-litellm-attempted-retries", strconv.Itoa(cs.tried.Retries))
	cs.w.Header().Set("x-litellm-attempted-fallbacks", strconv.Itoa(fallbacks))
	if cs.last != nil {
		from = cs.last.answer()
	}
	return from
}

// refused is whether the last attempt at the call was refused before it opened a stream.
func (cs *clientStream) refused() bool { return cs.last == nil || cs.last.attempt < cs.attempts }

// fallbacksOf is how many fallbacks the answer with h says were attempted: when the last attempt was
// refused, h's own (LiteLLM answers with the failure it fell back from), else the most any attempt
// was made on.
func (cs *clientStream) fallbacksOf(h *hop) int {
	if cs.refused() {
		return h.result.Fallbacks
	}
	return cs.fallbacks
}

// failedBeforeOutput answers a call whose stream failed before output and that no retry or fallback
// served: a Responses stream gets its events so far and response.failed, as LiteLLM's does; a
// Messages stream that sent nothing is answered with the error (handled false), else ends with it.
func (cs *clientStream) failedBeforeOutput(ctx context.Context, ce *cutError) (handled bool, err error) {
	c, h := cs.c, ce.hop
	if c.in.CallType != hook.CallTypeResponses && !cs.started {
		c.failedStream = new(cs.attempted(cs.fallbacksOf(h)))
		return false, nil
	}
	return true, cs.end(ctx, h, ce.err)
}
