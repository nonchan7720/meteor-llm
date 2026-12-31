package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// streamTranslator hands the provider's events to pass, translated through the call's bridge if any;
// model is the model the translated events name ("" for the provider's; see translatedModel).
func (c *call) streamTranslator(pass func(sse.Event) error, native *nativeStream, model string) *streamTranslation {
	t := &streamTranslation{pass: pass, native: native}
	if c.bridge != nil {
		t.stream = c.bridge.stream(c.req.Body, model, c.deployment.UpstreamModel)
		t.service = string(c.deployment.Provider)
		t.sniff = c.in.CallType == hook.CallTypeAnthropicMessages
		if m, ok := t.stream.(answeredModeler); ok {
			// the call is priced by the model the stream names so far
			t.answered = func() { c.answeredModel = m.AnsweredModel() }
		}
		if u, ok := t.stream.(chatUsager); ok {
			t.reported = func() { c.chatUsage = u.ChatUsage() }
		}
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
	// answered, if set, keeps the model the provider's stream named for the call
	answered func()
	// reported, if set, keeps the usage the provider's stream reported for the call's log
	reported func()
	// sniff is set when providerModel is kept: the model the provider's chunks named last, which
	// the log of a translated Messages stream names (see loggedModel)
	sniff         bool
	providerModel string
}

func (t *streamTranslation) emit(name string, data []byte) {
	if t.passErr != nil {
		return
	}
	if name == translate.Unsent {
		// read by the proxy, never written to the client
		t.passErr = t.pass(sse.Event{Data: string(data)})
		return
	}
	t.passErr = t.pass(sse.Event{Name: name, Data: string(data), Raw: sse.Encode(name, data)})
}

// event handles one event of the provider's stream.
func (t *streamTranslation) event(ev sse.Event) error {
	if t.stream == nil {
		return t.pass(ev)
	}
	if t.sniff {
		if m := eventModel(ev.Data); m != "" {
			t.providerModel = m
		}
	}
	err := t.stream.Event(ev.Name, []byte(ev.Data), t.emit)
	if t.answered != nil {
		t.answered()
	}
	if t.reported != nil {
		t.reported()
	}
	if err != nil {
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
		_ = t.pass(t.native.failure(status, message, ""))
		return
	}
	if f, ok := t.stream.(translate.Failer); ok {
		_ = f.Fail(t.emit, status, message)
	}
}

// eventModel is the model a chunk of a provider's Chat Completions stream names.
func eventModel(data string) string {
	var ev struct {
		Model string `json:"model"`
	}
	if json.Unmarshal([]byte(data), &ev) != nil {
		return ""
	}
	return ev.Model
}

// chatCompletion is the chat response the translation assembled, if it is a bridge to Chat
// Completions that keeps it (nil otherwise).
func (t *streamTranslation) chatCompletion() map[string]any {
	if cc, ok := t.stream.(chatCompleter); ok {
		return cc.ChatCompletion()
	}
	return nil
}

// chatCompleter is a translation that keeps the chat response it assembled.
type chatCompleter interface{ ChatCompletion() map[string]any }

// answeredModeler is a translation that keeps the model the provider's stream named.
type answeredModeler interface{ AnsweredModel() string }

// chatUsager is a translation of a Chat Completions stream that keeps the usage it reported, nil for none.
type chatUsager interface{ ChatUsage() map[string]any }

// loggedModeler is a translation whose log may name another model than its last event.
type loggedModeler interface{ LoggedModel() string }

// failureReporter is a translation that keeps the error it failed the client's stream with.
type failureReporter interface{ Failure() error }

// classify gives the failure the client's stream reported the status and LiteLLM exception class of
// the error the translation failed it with: the failure event carries only a status and a message.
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
		// the event's status may stand for several (a Responses failure's code)
		svc.StatusCode, svc.Class = he.StatusCode, he.Class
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

// streamIDs rewrites the provider's response id in the events of a Responses stream, to the one id the
// client gets for it.
type streamIDs struct {
	c        *call
	original []byte
	sent     []byte
	// encoded is the id the router made for the response, and logged the one it is logged with
	encoded, logged string
}

func (s *streamIDs) rewrite(ev sse.Event) (raw, data []byte) {
	raw, data = ev.Raw, []byte(ev.Data)
	if s.c.in.CallType != hook.CallTypeResponses && s.c.in.CallType != hook.CallTypeGetResponses {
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
		var sent string
		s.encoded = s.c.responseID(e.Response.ID)
		sent, s.logged = s.c.advertise(s.encoded)
		s.sent = quoted(sent)
	}
	return bytes.ReplaceAll(raw, s.original, s.sent), bytes.ReplaceAll(data, s.original, s.sent)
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
