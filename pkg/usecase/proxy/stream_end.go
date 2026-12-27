package proxy

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// How LiteLLM reads the end of a provider's stream goes by the reader of the provider's API, whatever
// API the client called: its Responses API iterator, or the reader of another API's.

// readsResponses is whether the provider answers with a stream of the Responses API.
func (h *hop) readsResponses() bool { return h.path == upstreamPath(hook.CallTypeResponses) }

// readEvent is the event of a Responses stream as LiteLLM's iterator reads it (_process_chunk), noting
// one that ends the stream: data that is no JSON object is skipped, "[DONE]" ends the reading, an error
// without a type is an error event, and a response that ended without usage gets LiteLLM's estimate. An
// event of another API is read as it is.
func (h *hop) readEvent(ev sse.Event) (read sse.Event, skip, done bool) {
	if !h.readsResponses() {
		// the openai SDK reads no further than "[DONE]" either
		done = h.readByOpenAI() && ev.Data == "[DONE]"
		if !done && h.lineByLine && h.wrapsFinished() {
			// LiteLLM ends an Anthropic stream that finished at its next line that is no data: ahead of an
			// event's data, or after it
			h.over = true
			done = ev.Name != "" || ev.Data == ""
		}
		return ev, done, done
	}
	if ev.Data == "[DONE]" {
		return ev, true, true
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(ev.Data), &fields) != nil || fields == nil {
		return ev, true, false
	}
	if raw, failed := fields["error"]; failed && isNull(fields["type"]) {
		// only an object tells what the error is
		if obj := map[string]any(nil); json.Unmarshal(raw, &obj) != nil || obj == nil {
			delete(fields, "error")
		}
		fields["type"] = json.RawMessage(`"error"`)
		ev = rewritten(ev, fields)
	}
	switch typ := eventType([]byte(ev.Data)); typ {
	case "response.completed", "response.incomplete", "response.failed":
		h.terminated = true
		if typ != "response.failed" {
			ev = h.estimated(ev, fields)
		}
	}
	if h.bridged() {
		if rf := readResponsesFailure(h.deployment.Provider, []byte(ev.Data)); rf != nil {
			// LiteLLM reads no further
			h.failed, h.terminated = rf, true
		}
	}
	return ev, false, false
}

// estimated is ev, the end of a response, with LiteLLM's estimate of its usage if it states none.
func (h *hop) estimated(ev sse.Event, fields map[string]json.RawMessage) sse.Event {
	var resp map[string]json.RawMessage
	if json.Unmarshal(fields["response"], &resp) != nil || resp == nil || !isNull(resp["usage"]) {
		return ev
	}
	u := h.estimate()
	if u == nil {
		return ev
	}
	resp["usage"], _ = json.Marshal(map[string]int{
		"input_tokens": u.Prompt, "output_tokens": u.Completion, "total_tokens": u.Prompt + u.Completion,
	})
	b, err := translate.Marshal(resp)
	if err != nil {
		return ev
	}
	fields["response"] = b
	h.cs.c.counted = u
	return rewritten(ev, fields)
}

// wrapsFinished is whether the chat stream LiteLLM reads finished the answer.
func (h *hop) wrapsFinished() bool {
	w, ok := h.tr.stream.(chatWrapped)
	return ok && w.Finished()
}

func isNull(raw json.RawMessage) bool { return raw == nil || string(raw) == "null" }

func rewritten(ev sse.Event, fields map[string]json.RawMessage) sse.Event {
	b, err := translate.Marshal(fields)
	if err != nil {
		return ev
	}
	ev.Data, ev.Raw = string(b), sse.Encode(ev.Name, b)
	return ev
}

// endOf is how the provider's stream ended when reading it gave err (io.EOF for a clean end): nil for
// the end of a whole stream, which a connection that breaks once the terminal event came is too; a
// Responses stream that ends without one failed (_raise_if_ended_without_terminal_event).
func (h *hop) endOf(err error, eof bool) error {
	if w, ok := h.tr.stream.(chatWrapped); ok {
		return h.endOfChat(w, err, eof)
	}
	if !h.readsResponses() {
		if eof {
			return nil
		}
		return err
	}
	if _, read := errors.AsType[*llm.ReadError](err); h.terminated && (eof || read) {
		return nil
	}
	if eof {
		return &llm.ReadError{Kind: llm.ReadEnded, Err: errors.New(string(h.deployment.Provider) +
			" closed the responses stream before any terminal event (response.completed, response.incomplete or response.failed)")}
	}
	return err
}

// brokenStream is the failure re of reading a provider's stream as LiteLLM logs it: httpx's ReadError,
// ReadTimeout or RemoteProtocolError, or the openai SDK's APIConnectionError or APITimeoutError where that reads the
// stream, an exception of no provider; an APIConnectionError of its own for a Responses stream that
// ended early.
func (h *hop) brokenStream(re *llm.ReadError) *hook.ServiceError {
	class := "ReadError"
	switch {
	case re.Kind == llm.ReadTimeout && h.readByOpenAI():
		class = "APITimeoutError"
	case re.Kind == llm.ReadTimeout:
		class = "ReadTimeout"
	case re.Kind == llm.ReadUnfinished:
		class = "RemoteProtocolError"
	case re.Kind == llm.ReadEnded, h.readByOpenAI():
		class = "APIConnectionError"
	}
	return &hook.ServiceError{
		Service: string(h.deployment.Provider), StatusCode: re.Status(), Class: class, Message: re.Error(),
		Unmapped: re.Kind != llm.ReadEnded,
	}
}

// answersFailed is whether a stream that failed before it sent anything is still answered with a
// stream, which holds the failure alone: LiteLLM's proxy starts the answer of a Responses stream once
// the first event or the failure reached it.
func (c *call) answersFailed() bool { return c.in.CallType == hook.CallTypeResponses }

// lifecycle is the stream whose events so far a Responses stream that failed with h begins with: h's,
// or those of the one it fell back from when h sent none. A retry's stream replaces the one it retried.
func (cs *clientStream) lifecycle(h *hop) *hop {
	for i := slices.Index(cs.chain, h); i > 0 && len(cs.chain[i].held) == 0; i-- {
		if cs.chain[i].result.SameLevel(cs.chain[i-1].result) {
			break
		}
		if len(cs.chain[i-1].held) > 0 {
			return cs.chain[i-1]
		}
	}
	return h
}
