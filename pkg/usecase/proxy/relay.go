package proxy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/midstream"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// clientStream is the stream the client gets: the stream of the deployment that served the call,
// passed event by event (translated through a bridge if the deployment serves the other API), and
// assembled for logging. A stream that fails once it started is handled as LiteLLM's router does
// (see midstream): before output, its events are held back, and its failure is the attempt's, for
// the router to retry or send to a fallback; a Responses stream cut after text goes on with a
// fallback that continues it.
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
	// detached is set once the client went away: the rest of the stream is read, not sent
	detached bool
	// continued are the tokens of the streams cut short that a fallback continued
	continued int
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
	// opened tells the router LiteLLM's attempt would return the stream now, which is when it reads
	// what the group has left of its limits (left)
	opened func()
	left   router.Remaining
	// holding holds back the events until output (held), as a retry or a fallback could take over
	holding bool
	held    []sse.Event
	// ended is set once the provider's stream ended (cleanly or not)
	ended bool
	// failure is the first failure an event passed to the client reported
	failure error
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
	// events counts the events the stream sent
	events int
	// partial is the usage of a stream cut short, when known
	partial *midstream.Usage
	// attempt is the number of the attempt that opened the stream
	attempt int
	// gone is set once the client went away; watched once the stream's slot waits for that
	gone    error
	watched bool
	// started is the usage the provider's stream began with (a Messages stream's message_start), and
	// delivered the output tokens its last message_delta reported
	started   map[string]any
	delivered int
	// asked is the Responses request the stream answers, when its provider speaks that API
	asked map[string]any
	// chat is the chat messages LiteLLM sends for the stream, when it reaches the provider through
	// a chat call
	chat []any
	// reported is set once the attempt that opened the stream logged its failure
	reported bool
	// frames are the frames of a Messages API stream as the provider sent them, which the response
	// cache keeps
	frames []string
	// chunked is whether the provider sent a chat chunk (or an event that makes one) and metered
	// whether one had a usage; finished is whether its stream reached its end: a Responses stream's
	// terminal event, a chat stream's finish reason
	chunked, metered, finished bool
	// continues is clientStream.continued when h opened
	continues int
}

// open starts the stream of resp, the attempt at.
func (cs *clientStream) open(ctx context.Context, resp *llm.UpstreamResponse, at router.Attempting) *hop {
	c := cs.c
	h := &hop{
		cs: cs, resp: resp, deployment: c.deployment, reader: sse.NewReader(resp.Body),
		ids: &streamIDs{c: c}, assembler: apiformat.NewStreamAssembler(c.in.CallType),
		result: at.Result, holding: at.Recoverable, attempt: cs.attempts,
		continues: cs.continued,
	}
	before := cs.last
	h.opened = sync.OnceFunc(func() {
		h.result.Opened()
		switch {
		case !before.retriedBy(h):
			h.left = h.result.Remaining(ctx, c.groupOf(h.result.Group))
		case c.in.CallType == hook.CallTypeAnthropicMessages:
			// LiteLLM reads no limits for a stream it retries another with within the client's: its
			// Messages stream keeps what the first one told, its Responses stream tells none
			h.left = before.left
		}
	})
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
	cs.last = h
	return h
}

// try notes an attempt at the call.
func (cs *clientStream) try(at router.Attempting) {
	cs.attempts++
	cs.tried = at.Result
	cs.fallbacks = max(cs.fallbacks, at.Result.Fallbacks)
}

func (h *hop) ct() hook.CallType { return h.cs.c.in.CallType }

// bridged is a stream translated from the other API's.
func (h *hop) bridged() bool { return h.tr.stream != nil }

// pass handles one event of the client's stream.
func (h *hop) pass(ev sse.Event) error {
	raw, data := h.ids.rewrite(ev)
	if h.ct() == hook.CallTypeCompletion {
		// the usage chunk carries the bill, which the log records too
		if stamped := h.cs.c.stampCost(data); !bytes.Equal(stamped, data) {
			data = stamped
			if len(raw) > 0 {
				raw = sse.Encode(ev.Name, data)
			}
		}
	}
	ev = sse.Event{Name: ev.Name, Data: string(data), Raw: raw}
	defer func() { h.events++ }()
	f := h.inBandFailure(data)
	if f == nil && h.ct() == hook.CallTypeCompletion {
		h.opened()
	}
	if f != nil && !h.ending && h.stops(f, data) {
		h.cut, h.cutEvent = f, &ev
		return errCut
	}
	h.assembler.Add(data)
	if h.cs.c.cache.store && h.ct() == hook.CallTypeAnthropicMessages {
		h.frames = append(h.frames, string(raw))
	}
	if h.failure == nil {
		h.failure = f
	}
	h.progress.See(h.ct(), data)
	if h.holding && !h.progress.Output() {
		if h.ct() == hook.CallTypeAnthropicMessages && isPing(data) && (len(h.held) == 0 || h.result.Fallbacks > 0) {
			// a keepalive goes out at once, unless it would overtake the frames held: LiteLLM reads a
			// fallback's stream frame by frame, the first stream as the transport delivers it, where a
			// ping comes alone only ahead of the other frames
			return h.cs.send(h, ev)
		}
		h.held = append(h.held, ev)
		return nil
	}
	return h.flush(ev)
}

// flush sends the events held, then ev if any.
func (h *hop) flush(ev ...sse.Event) error {
	held := h.held
	h.held = nil
	for _, e := range append(held, ev...) {
		if err := h.cs.send(h, e); err != nil {
			return err
		}
	}
	return nil
}

func isPing(data []byte) bool {
	var ev struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(data, &ev) == nil && ev.Type == "ping"
}

// stops is whether the failure an event reports stops the stream for the client's stream to handle:
// before output, one a retry or a fallback may serve; after output, a Responses stream's failure
// that it may continue on a fallback, or a provider's own failure event of a Responses stream, which
// the client never gets (the proxy's response.failed replaces it, as LiteLLM's does).
func (h *hop) stops(f error, data []byte) bool {
	status := statusOf(f)
	if !h.progress.Output() && h.holding && midstream.Continuable(status) {
		return !h.raisedAfterFirst()
	}
	if h.ct() != hook.CallTypeResponses {
		return false
	}
	h.partial = failedUsage(data)
	if h.continuable(status) {
		return true
	}
	h.synthesis = !h.bridged()
	return h.synthesis
}

// raisedAfterFirst is whether a failure of the stream is an exception raised once it sent its first
// event, which LiteLLM does not take over: a Bedrock stream's exceptions (and failures reading it),
// which the proxy relays as error events of the Messages API.
func (h *hop) raisedAfterFirst() bool {
	return h.ct() == hook.CallTypeAnthropicMessages && h.deployment.Provider == llm.ProviderBedrock && h.events > 0
}

// continuable is whether the stream, cut after it sent text, may go on with a fallback: LiteLLM does
// not see a chat stream fail whose connection broke once it gave its finish reason.
func (h *hop) continuable(status int) bool {
	return h.ct() == hook.CallTypeResponses && h.progress.Output() && h.progress.Text() != "" &&
		!h.progress.ToolCall() && !h.passedOn() && midstream.Continuable(status)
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

// read reads the stream until it ends or is cut; with untilOutput, only until the events held
// back are released (at once when none are).
func (h *hop) read(ctx context.Context, untilOutput bool) {
	c := h.cs.c
	for !h.ended && h.cut == nil {
		if untilOutput && (!h.holding || h.progress.Output()) {
			return
		}
		ev, err := h.reader.Next()
		if errors.Is(err, io.EOF) {
			h.ended = true
			if err := h.tr.close(); err != nil && !errors.Is(err, errCut) {
				h.readErr = err
			}
			if h.readErr == nil && h.cut == nil {
				h.opened() // a stream of no chunk
			}
			return
		}
		if err != nil {
			h.ended, h.readErr = true, err
			return
		}
		if c.completionStart.IsZero() {
			c.completionStart = time.Now()
		}
		h.watch(ctx)
		h.follow(ev.Name, []byte(ev.Data))
		if h.started == nil {
			h.started = startUsage([]byte(ev.Data))
		} else if n, ok := deltaOutput([]byte(ev.Data)); ok {
			h.delivered = n
		}
		if err := h.tr.event(ev); err != nil && !errors.Is(err, errCut) {
			if gone, ok := errors.AsType[*clientGone](err); ok {
				// the provider's stream goes on: see clientStream.left
				h.gone = gone
				return
			}
			h.ended, h.readErr = true, err
			return
		}
	}
}

// follow notes how far the provider's stream got by one of its events: whether it reached its end, and
// that a chat stream opened, which it does with a chunk the client may not get (Azure's prompt
// filtering results).
func (h *hop) follow(name string, data []byte) {
	var ev struct {
		Type    string `json:"type"`
		Choices *[]struct {
			FinishReason *string `json:"finish_reason"`
		} `json:"choices"`
		Usage   any `json:"usage"`
		Message struct {
			Usage any `json:"usage"`
		} `json:"message"`
		Delta struct {
			StopReason *string `json:"stop_reason"`
		} `json:"delta"`
	}
	if json.Unmarshal(data, &ev) != nil {
		return
	}
	switch {
	case h.asked != nil:
		h.finished = h.finished || ev.Type == "response.completed" || ev.Type == "response.incomplete"
	case ev.Choices != nil:
		h.chunked, h.metered = true, h.metered || ev.Usage != nil
		for _, c := range *ev.Choices {
			h.finished = h.finished || c.FinishReason != nil
		}
		if h.ct() == hook.CallTypeCompletion && len(*ev.Choices) == 0 && ev.Usage == nil {
			h.opened()
		}
	case h.bridged() && ev.Type != "":
		// Claude's events: its chat stream finishes with the stop reason
		h.chunked = h.chunked || ev.Type == "content_block_delta"
		h.metered = h.metered || ev.Usage != nil || ev.Message.Usage != nil
		h.finished = h.finished || ev.Delta.StopReason != nil
	case h.chat != nil:
		// Converse's events, of which messageStart makes no chunk
		h.chunked, h.metered = h.chunked || name != "messageStart", h.metered || ev.Usage != nil
		h.finished = h.finished || name == "messageStop"
	}
}

// unfinished is whether the provider closed its stream before the end LiteLLM waits for, which it
// counts as a failure: a Responses stream's terminal event, a chat stream's finish reason unless it
// sent no chunk.
func (h *hop) unfinished() bool {
	return (h.asked != nil || h.chunked) && !h.finished
}

// watch gives back the slot of a chat stream's deployment once the client goes away: LiteLLM closes
// the stream then, while meteor-llm reads it to the end for what it costs. Like LiteLLM's, a stream
// whose client left before its first chunk holds the slot until that comes.
func (h *hop) watch(ctx context.Context) {
	if h.watched || h.ct() != hook.CallTypeCompletion {
		return
	}
	h.watched = true
	context.AfterFunc(ctx, h.result.FreeSlot)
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
	f := inBandFailure(h.ct(), string(h.deployment.Provider), data)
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
// MidStreamFallbackError, with the status of the failure; a translated stream's, the translation's
// (LiteLLM logs the failure of the call in the other API it reads); a relayed stream the provider
// ended with an exception, that exception; a Messages stream cut before its content, an
// InternalServerError.
func (h *hop) logged(err error) error {
	service := string(h.deployment.Provider)
	switch re, dropped := h.dropped(); {
	case dropped:
		class := "ReadError"
		if re.Kind == llm.ReadTimeout {
			class = "ReadTimeout"
		}
		return &hook.ServiceError{Service: service, StatusCode: re.Status(), Class: class, Message: re.Error()}
	case h.exception() != nil:
		he := h.exception()
		msg, _ := he.MessageAndFields()
		return &hook.ServiceError{Service: service, StatusCode: he.StatusCode, Class: he.Class, Message: msg}
	case h.bridged():
		return h.tr.classify(err)
	case h.ct() == hook.CallTypeResponses:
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
// estimate of a stream that generated something, from the request it answers: a chat stream's chat
// messages, else a Responses stream's request (translated or not); nil else.
func (h *hop) counted() *callback.CountedUsage {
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
	if (h.asked == nil && h.chat == nil) || generated == "" {
		return nil
	}
	u := &callback.CountedUsage{Completion: c.countTokens(generated)}
	if h.chat != nil {
		u.Details = callback.ChatDetails
	}
	switch {
	case c.s.tokens == nil:
	case h.chat != nil:
		u.Prompt = c.s.tokens.ChatPrompt(h.chat)
	default:
		u.Prompt = c.s.tokens.ResponsesPrompt(h.asked)
	}
	return u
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
	if h.progress.Output() || !h.holding {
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
	h.cs.cut = true
	return router.BeforeOutput(&cutError{hop: h, err: err})
}

// send sends one event to the client.
func (cs *clientStream) send(h *hop, ev sse.Event) error {
	c := cs.c
	raw := ev.Raw
	if data, ok := c.asRouter(h.deployment.ModelName, []byte(ev.Data)); ok {
		raw, ev.Data = sse.Encode(ev.Name, data), string(data)
	}
	if c.in.CallType == hook.CallTypeResponses {
		if data := c.stampCost(cs.stitch.Event([]byte(ev.Data))); string(data) != ev.Data {
			raw, ev.Data = sse.Encode(ev.Name, data), string(data)
		}
		cs.ending.see(ev.Data)
	}
	if cs.detached {
		return nil
	}
	if len(cs.postCall) > 0 {
		cs.guarded = append(cs.guarded, raw)
		return nil
	}
	cs.start(h)
	if _, err := cs.w.Write(raw); err != nil {
		return &clientGone{err}
	}
	cs.w.Flush()
	return nil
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
	if h.result.Deployment.ID != "" {
		cs.routed(h)
	}
	// LiteLLM names the stream opened last, whichever failure it answers with
	cs.c.answerHeaders(cs.w.Header(), cs.last.answer(), true)
}

// retriedBy is whether next retries the stream of h on its group.
func (h *hop) retriedBy(next *hop) bool {
	return h != nil && h.result.Group == next.result.Group && h.result.Fallbacks == next.result.Fallbacks
}

// answer is what the answer with h says of itself.
func (h *hop) answer() answer {
	group := h.result.Group
	if group == "" {
		group = h.deployment.ModelName
	}
	a := answerOf(h.deployment, group, h.resp)
	a.left = h.left
	return a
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
// call after a cut; a stream retried after it failed so has no fallback count, as LiteLLM's.
func (cs *clientStream) routed(h *hop) {
	cs.c.routed(cs.w, h.result)
	header := cs.w.Header()
	switch n := cs.fallbacksOf(h); {
	case n > 0 || cs.refused():
		header.Set("x-litellm-attempted-fallbacks", strconv.Itoa(n))
	case cs.cut:
		header.Del("x-litellm-attempted-fallbacks")
	}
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
	_ = h.flush()
	h.ending = true
	re, read := errors.AsType[*llm.ReadError](h.readErr)
	switch {
	case h.cutEvent != nil && (h.bridged() || c.in.CallType == hook.CallTypeAnthropicMessages):
		// the bridge's own failure event, or a Messages stream's error frame
		_ = cs.send(h, *h.cutEvent)
	case h.cutEvent == nil && read:
		// a failure reading the rest ends the stream with an error event (response.failed on the
		// Responses API), as LiteLLM's does
		h.tr.fail(re.Status(), re.Error())
		err = &hook.ServiceError{Service: string(h.deployment.Provider), StatusCode: re.Status(), Message: re.Error()}
	case h.cutEvent != nil || c.in.CallType == hook.CallTypeResponses:
		status, message := failureOf(err)
		code := ""
		if h.cutEvent != nil {
			code = inBandCode([]byte(h.cutEvent.Data))
		}
		_ = cs.send(h, cs.ending.failure(status, message, code))
	}
	err = h.tr.classify(err)
	cs.res.Done(router.Outcome{Err: err, PassedOn: h.passedOn(), Counted: h.total()})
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

// failStarted ends a stream whose response started (a keepalive went out) when no attempt served the
// call: with an error event, as the answer can no longer be an error response.
func (cs *clientStream) failStarted(ctx context.Context, err error) {
	c := cs.c
	status, message := failureOf(err)
	h := cs.last
	_ = cs.send(h, cs.ending.failure(status, message, ""))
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
// rest of its stream is read (to no one) for the usage it ends with; the call is logged with the
// client's failure (the deployment did its part) and the cost of the whole response.
func (cs *clientStream) left(ctx context.Context, h *hop) error {
	c := cs.c
	cs.detached, h.held = true, nil
	h.read(ctx, false)
	_ = h.resp.Body.Close()
	c.response = h.assembler.Response()
	c.deployment, c.endpoint = h.deployment, h.resp.URL
	c.log(ctx, h.gone)
	return nil
}

// run relays the stream of the attempt that served the call to its end.
func (cs *clientStream) run(ctx context.Context, res router.Result) error {
	h := cs.opened
	cs.res = res
	defer func() { cs.res.Done(router.Outcome{}) }()
	h.result = res
	for {
		if err := h.flush(); err != nil {
			h.gone = err
		}
		if h.gone == nil {
			h.read(ctx, false)
		}
		if h.gone != nil {
			return cs.left(ctx, h)
		}
		_ = h.resp.Body.Close()
		cut := h.cut
		if _, read := errors.AsType[*llm.ReadError](h.readErr); cut == nil && read && h.bridged() {
			cut = h.readFailure(ctx)
		}
		if cut == nil || h.synthesis || !h.continuable(statusOf(cut)) {
			return cs.finish(ctx, h)
		}
		next, err := cs.continueOn(ctx, h, cut)
		if err != nil {
			if last := cs.last; last != h && last.attempt == cs.attempts {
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
	// the router logs the cut as it falls back, whatever the fallbacks do
	in, p := c.streamFailure(h, cut)
	c.logFailure(ctx, in, p, failedStream)
	c.chargeCut(in.Counted)
	partial := h.partial
	if h.bridged() {
		n := int64(c.countTokens(text))
		partial = &midstream.Usage{Output: n, Total: n}
	}
	c.continued = body
	if partial != nil {
		cs.continued += int(partial.Total)
	}
	cs.stitch.Adopt(c.continuation.Text(), partial)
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
		if !cs.started && len(cs.guarded) == 0 && len(h.held) == 0 {
			// answered with the failure, which is logged as the stream's
			cs.attempted(cs.fallbacks)
			c.failedStream = new(cs.last.answer())
			cs.res.Done(router.Outcome{Err: err})
			c.logStream(ctx, h, err)
			c.ended = true
			return err
		}
		return cs.end(ctx, h, err)
	}
	if err := h.flush(); err != nil {
		h.gone = err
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
		o := c.answered(c.response)
		o.Counted, o.Unfinished = h.total(), h.unfinished()
		c.done(o)
		c.storeStream(ctx, h.frames, h.tr.chatCompletion())
		c.log(ctx, nil)
		return nil
	}
	cs.res.Done(router.Outcome{Err: failed, PassedOn: h.passedOn(), Counted: h.total()})
	c.logStream(ctx, h, failed)
	return nil
}

// passedOn is whether LiteLLM's router does not see the failure of h: a chat stream whose connection
// broke once it gave its finish reason; for a Messages stream, an error event of a provider's own, which
// it relays as any other, or any failure of a stream translated from the Responses API, which the
// translation logs before the router does.
func (h *hop) passedOn() bool {
	if _, dropped := h.dropped(); dropped && h.finished {
		return true
	}
	if h.ct() != hook.CallTypeAnthropicMessages {
		return false
	}
	return h.asked != nil || !h.bridged() && h.readErr == nil && h.exception() == nil
}

// total are the tokens LiteLLM's router counts for the stream (see countedTokens): with those of the
// streams a fallback continued, and estimated for a chat stream that reported none.
func (h *hop) total() int {
	c := h.cs.c
	if h.readErr != nil && h.started != nil && h.bridged() {
		// a stream of Claude's whose response was not completed
		u := h.counted()
		return u.Prompt + u.Completion + h.continues
	}
	if h.chunked && !h.metered && c.s.tokens != nil {
		prompt := h.chat
		if prompt == nil {
			// a Responses request LiteLLM sends Claude through its bridge to Chat Completions
			prompt, _, _ = responsesbridge.ToChatRequest(c.req.Body, string(h.deployment.Provider), h.deployment.UpstreamModel)
		}
		return c.s.tokens.ChatPrompt(prompt) + c.countTokens(h.progress.Generated()) + h.continues
	}
	return c.countedTokens(c.response) + h.continues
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
// fallbacks attempted are those of the attempt whose failure is the answer.
func (cs *clientStream) attempted(fallbacks int) {
	cs.w.Header().Set("x-litellm-attempted-retries", strconv.Itoa(cs.tried.Retries))
	cs.w.Header().Set("x-litellm-attempted-fallbacks", strconv.Itoa(fallbacks))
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
		cs.attempted(cs.fallbacksOf(h))
		c.failedStream = new(cs.last.answer())
		return false, nil
	}
	return true, cs.end(ctx, h, ce.err)
}
