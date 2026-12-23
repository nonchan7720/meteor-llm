package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// StreamError is the error of a stream a post_call guardrail refused. It is answered with its status, as
// the only event of a stream.
type StreamError struct{ Err error }

func (e *StreamError) Error() string { return e.Err.Error() }
func (e *StreamError) Unwrap() error { return e.Err }

// refuse ends the client's stream after h with the verdict err of a guardrail (h is nil for a stream
// replayed from the cache). Nothing of the stream was sent.
func (cs *clientStream) refuse(ctx context.Context, h *hop, err error) error {
	c := cs.c
	cs.guarded = nil
	if h != nil {
		cs.routedHeaders(h)
	}
	if _, ok := errors.AsType[*hook.ModifyResponseError](err); ok {
		c.blockedStream = true
		c.streamCostHeaders(cs.w.Header())
		return c.blockOr(ctx, cs.w, err)
	}
	if h == nil {
		c.hitHeaders(cs.w.Header())
		cs.w.Header().Set("x-litellm-response-cost", "0.0")
	}
	if se, ok := errors.AsType[*hook.ServiceError](err); ok && se.Unreached {
		return cs.uncheckedStream(ctx, err)
	}
	c.guardRefused = true
	c.scanRefused(ctx)
	if c.in.CallType != hook.CallTypeResponses {
		return &StreamError{Err: err}
	}
	out := c.failureHooks(ctx, err)
	c.streamFailed = true
	cs.writeFailed(out, "")
	c.log(ctx, err)
	return nil
}

// uncheckedStream answers a stream whose guardrail could not be reached, and so gave no verdict, with
// that failure err: as any failure of the proxy, not as a stream (but for a Responses stream). LiteLLM
// logs the call as the success it was for the provider.
func (cs *clientStream) uncheckedStream(ctx context.Context, err error) error {
	c := cs.c
	c.unchecked = true
	if c.in.CallType == hook.CallTypeResponses {
		cs.writeFailed(c.failureHooks(ctx, err), "")
		c.log(ctx, nil)
		return nil
	}
	c.log(ctx, nil)
	c.ended = true
	return err
}

// failsGuarded is whether a stream that failed is answered with its failure alone: LiteLLM's post_call
// guardrails read a Responses or a Chat Completions stream to its end before the client gets any of
// it, and check none of one that fails.
func (cs *clientStream) failsGuarded() bool {
	return len(cs.postCall) > 0 && !cs.started && cs.c.in.CallType != hook.CallTypeAnthropicMessages
}

// failGuarded answers the stream h, which failed with err (see failsGuarded).
func (cs *clientStream) failGuarded(ctx context.Context, h *hop, err error) error {
	c := cs.c
	cs.guarded = nil
	for _, g := range cs.postCall {
		c.req.AddAppliedGuardrail(g.Base().Name)
	}
	cs.routedHeaders(h)
	c.logStream(ctx, h, err)
	if c.in.CallType == hook.CallTypeResponses {
		code := ""
		if h.cutEvent != nil {
			code = inBandCode([]byte(h.cutEvent.Data))
		}
		cs.writeFailed(err, code)
		return nil
	}
	c.ended = true
	if se, ok := errors.AsType[*hook.ServiceError](err); ok && se.Type == "" && se.StatusCode >= http.StatusInternalServerError {
		typed := *se
		typed.Type = "internal_server_error"
		err = &typed
	}
	return &streamStartFailure{err}
}

// routedHeaders sets the headers that say how the router served the stream h.
func (cs *clientStream) routedHeaders(h *hop) {
	if h.result.Deployment.ID != "" {
		cs.routed(h)
	}
}

// writeFailed answers with a stream of one response.failed. It tells the failure in the words of the
// exception, and the provider's code of it, if any.
func (cs *clientStream) writeFailed(err error, code string) {
	status, message := failureOf(err)
	if he, ok := errors.AsType[*hook.HTTPError](err); ok {
		message = he.Error()
	}
	if se, ok := errors.AsType[*hook.ServiceError](err); ok && se.Class == hook.ClassHTTPException {
		message = se.Error()
	}
	created, _ := json.Marshal(time.Now().Unix())
	ev := (&nativeStream{ct: cs.c.in.CallType, id: "resp_" + ids.UUID(), createdAt: json.RawMessage(created)}).failure(status, cs.c.masked().Text(message), code)
	cs.guarded = append(cs.guarded, ev)
	cs.w.Header().Set("Content-Type", "text/event-stream")
	cs.writeGuarded()
}

// unended is the failure of a stream that ended before its answer did, nil when it ended with it.
func (cs *clientStream) unended(h *hop) error {
	chat := cs.c.in.CallType == hook.CallTypeCompletion
	if slices.ContainsFunc(cs.guarded, func(ev sse.Event) bool { return endsAnswer(chat, ev) }) {
		return nil
	}
	message := string(h.deployment.Provider) +
		" closed the responses stream before any terminal event (response.completed, response.incomplete or response.failed)"
	if chat {
		message = "APIConnectionError: " + exceptionNames[h.deployment.Provider] + " - Stream ended before a finish_reason was received"
	}
	return &hook.ServiceError{
		Service: string(h.deployment.Provider), StatusCode: http.StatusInternalServerError,
		Class: "APIConnectionError", Message: "litellm.APIConnectionError: " + message,
	}
}

// exceptionNames is how LiteLLM names the exceptions of each provider.
var exceptionNames = map[llm.Provider]string{
	llm.ProviderOpenAI: "OpenAIException", llm.ProviderAzure: "AzureException",
	llm.ProviderAnthropic: "AnthropicException", llm.ProviderBedrock: "BedrockException",
}

// endsAnswer is whether ev ends an answer: the final event of a Responses stream, or a chunk with a
// finish_reason.
func endsAnswer(chat bool, ev sse.Event) bool {
	var data struct {
		Type    string `json:"type"`
		Choices []struct {
			FinishReason *string `json:"finish_reason"`
		} `json:"choices"`
	}
	if json.Unmarshal([]byte(ev.Data), &data) != nil {
		return false
	}
	if !chat {
		return data.Type == "response.completed" || data.Type == "response.incomplete" || data.Type == "response.failed"
	}
	for _, c := range data.Choices {
		if c.FinishReason != nil {
			return true
		}
	}
	return false
}

// guard runs the post_call guardrails on the stream the client gets: the streams a fallback
// continued, then the last's. It returns their verdict, nil when they let it through, masked as they
// want it; the call is logged with the response as the client gets it.
func (cs *clientStream) guard(ctx context.Context) error {
	c := cs.c
	if len(cs.postCall) == 0 || (c.response == nil && c.continuation == nil) {
		return nil
	}
	stream := &apiformat.Stream{Events: cs.guarded}
	if c.response != nil {
		stream.Response = deepCopy(c.response)
	}
	if c.continuation != nil {
		stream.Earlier = c.continuation.Text()
	}
	for _, g := range cs.postCall {
		if err := stream.Guard(ctx, g, c.req); err != nil {
			return err
		}
	}
	cs.guarded, c.response, cs.refusedAnswer = stream.Events, stream.Response, stream.Refused
	return nil
}

// writeGuarded sends the events held for the post_call guardrails.
func (cs *clientStream) writeGuarded() {
	if len(cs.guarded) == 0 {
		return
	}
	if !cs.started {
		cs.started = true
		cs.c.streamCostHeaders(cs.w.Header())
		cs.c.writeHeader(context.Background(), cs.w, nil, nil, http.StatusOK)
	}
	for _, ev := range cs.guarded {
		_, _ = cs.w.Write(ev.Raw)
	}
	cs.guarded = nil
	cs.w.Flush()
}
