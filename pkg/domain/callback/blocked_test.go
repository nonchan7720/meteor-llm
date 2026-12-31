package callback_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// sink keeps the events it is given.
type sink struct{ events []*callback.LogEvent }

func (s *sink) LogSuccessEvent(_ context.Context, ev *callback.LogEvent) error {
	s.events = append(s.events, ev)
	return nil
}

func (s *sink) LogFailureEvent(_ context.Context, ev *callback.LogEvent) error {
	s.events = append(s.events, ev)
	return nil
}

const traceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

// refusedEvent is the log of a call whose request says text and that a guardrail refused with verdict; it failed
// with err.
func refusedEvent(text string, verdict, err error) *callback.LogEvent {
	req := &hook.Request{CallType: hook.CallTypeCompletion, Model: "gpt", CallID: "call-1",
		Body: map[string]any{"model": "gpt", "messages": []any{map[string]any{"role": "user", "content": text}},
			"max_tokens": json.Number("7"), "temperature": text, "own": text, "stream_options": map[string]any{"include_usage": true, "x": text}},
		Headers:         http.Header{"X-Own": {text}, "User-Agent": {"curl/8"}, "Traceparent": {traceparent}, "Authorization": {"Bearer k"}},
		RoutingDecision: map[string]any{"tier": "SIMPLE", "matched_keyword": text},
		GuardrailInformation: []hook.GuardrailInformation{
			{GuardrailName: "mask", GuardrailStatus: hook.GuardrailSuccess, GuardrailResponse: map[string]any{"action": "GUARDRAIL_INTERVENED",
				"outputs": []any{map[string]any{"text": "rest of the text"}}}},
			{GuardrailName: "block", GuardrailStatus: hook.GuardrailIntervened, GuardrailResponse: map[string]any{"outputs": []any{map[string]any{"text": "Sorry: " + text}}}},
		},
		Block: &hook.Block{GuardrailName: "block", Mode: "during_call", Texts: []string{text}, Err: verdict},
	}
	resp := map[string]any{"id": "c1", "choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"content": text}}}, "own": text}
	ev := &callback.LogEvent{Request: req, Response: resp, Err: err}
	ev.Payload = callback.NewPayload(callback.PayloadInput{Request: req, Response: resp, Err: err})
	ev.Payload.CacheKey, ev.Payload.HiddenParams.CacheKey = new("k"), new("k")
	ev.Payload.Metadata.RoutingDecision = req.RoutingDecision
	return ev
}

// sent is the event as a callback gets it.
func sent(t *testing.T, ev *callback.LogEvent) *callback.LogEvent {
	t.Helper()
	got := &sink{}
	m := callback.NewManager(slog.New(slog.DiscardHandler))
	m.Add(got, callback.EventBoth)
	m.LogFailure(t.Context(), ev)
	if err := m.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(got.events) != 1 {
		t.Fatalf("%d events", len(got.events))
	}
	return got.events[0]
}

func TestBlockedCall(t *testing.T) {
	t.Parallel()
	const text = "the secret plan"
	verdict := &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: map[string]any{"error": "no: the secret plan"}}
	provider := &hook.ServiceError{Service: "openai", StatusCode: 500, Message: "bad: the secret plan", Class: "InternalServerError",
		Body: []byte(text), Fields: map[string]any{"message": text}}
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"refusal", fmt.Errorf("call: %w", verdict), "no: " + callback.Blocked},
		{"earlier attempt", provider, callback.Blocked},
		{"another error", errors.New(text), callback.Blocked},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ev := refusedEvent(text, verdict, c.err)
			got := sent(t, ev)
			b, err := json.Marshal([]any{got.Payload, got.Request, got.Response})
			if err != nil {
				t.Fatal(err)
			}
			if all := fmt.Sprintf("%s %#v %v", b, got.Err, got.Err); strings.Contains(all, text) || strings.Contains(all, "rest of the text") {
				t.Errorf("logged %s", all)
			}
			p := got.Payload
			if !strings.Contains(p.ErrorInformation.ErrorMessage, c.want) || !strings.Contains(*p.ErrorStr, c.want) {
				t.Errorf("error %q %q", *p.ErrorStr, p.ErrorInformation.ErrorMessage)
			}
			params, _ := json.Marshal(p.ModelParameters)
			if want := `{"max_tokens":7,"stream":false,"stream_options":{"include_usage":true},"temperature":"[blocked by guardrail]"}`; string(params) != want {
				t.Errorf("parameters %s", params)
			}
			if p.CacheKey != nil || p.HiddenParams.CacheKey != nil {
				t.Error("the cache key is logged")
			}
			if h := got.Request.Headers; h.Get("Traceparent") != traceparent || h.Get("User-Agent") != "curl/8" || h["X-Own"] != nil || !slices.Equal(h[callback.Blocked], []string{callback.Blocked}) {
				t.Errorf("headers %v", h)
			}
			if p.Metadata.RoutingDecision["tier"] != "SIMPLE" || p.GuardrailInfo[1].GuardrailName != "block" {
				t.Errorf("decision %v, guardrails %v", p.Metadata.RoutingDecision, p.GuardrailInfo)
			}
			// the call goes on with what it has
			if before, _ := json.Marshal([]any{ev.Request.Body, ev.Response, ev.Request.GuardrailInformation}); strings.Contains(string(before), callback.Blocked) {
				t.Errorf("the call itself was changed: %s", before)
			}
		})
	}
}

// The statements that Bedrock's automated reasoning makes of a text say it in other words, or quote parts of it:
// they are in no log, of the refusal nor of a run before it.
func TestBlockedStatements(t *testing.T) {
	t.Parallel()
	const text = "I was hired in spring and I want nine weeks of leave"
	statement := map[string]any{"logic": "(= weeks nine)", "naturalLanguage": "nine weeks of leave are asked for"}
	translation := map[string]any{"premises": []any{statement}, "claims": []any{statement}, "confidence": 0.9,
		"untranslatedPremises": []any{map[string]any{"text": "hired in spring"}}, "untranslatedClaims": []any{map[string]any{"text": "I want nine weeks"}}}
	assessments := []any{map[string]any{"automatedReasoningPolicy": map[string]any{"findings": []any{
		map[string]any{"invalid": map[string]any{"translation": translation, "contradictingRules": []any{map[string]any{"identifier": "RULE1"}},
			"logicWarning": map[string]any{"type": "ALWAYS_FALSE", "premises": []any{statement}, "claims": []any{statement}}}},
		map[string]any{"satisfiable": map[string]any{"claimsTrueScenario": map[string]any{"statements": []any{statement}}}},
		map[string]any{"translationAmbiguous": map[string]any{"options": []any{map[string]any{"translations": []any{translation}}},
			"differenceScenarios": []any{map[string]any{"statements": []any{statement}}}}},
	}}}}
	verdict := &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: map[string]any{"error": "Violated guardrail policy", "assessments": assessments}}
	ev := refusedEvent(text, verdict, verdict)
	for i := range ev.Payload.GuardrailInfo {
		ev.Payload.GuardrailInfo[i].GuardrailResponse = map[string]any{"assessments": assessments}
	}
	got := sent(t, ev)
	b, err := json.Marshal([]any{got.Payload, got.Request, got.Response})
	if err != nil {
		t.Fatal(err)
	}
	logged := fmt.Sprintf("%s %v %v", b, got.Err, got.Err.(*hook.HTTPError).Detail) //nolint:errcheck,forcetypeassert // what the test gave
	for _, said := range []string{"weeks", "spring", "leave"} {
		if strings.Contains(logged, said) {
			t.Errorf("%q is logged: %s", said, logged)
		}
	}
	for _, kept := range []string{"Violated guardrail policy", "RULE1", "ALWAYS_FALSE", "0.9"} {
		if !strings.Contains(logged, kept) {
			t.Errorf("%q is not logged: %s", kept, logged)
		}
	}
}

// A refusal may quote a call: what it quotes is not logged, however short, and its other words are.
func TestBlockedQuote(t *testing.T) {
	t.Parallel()
	const b = callback.Blocked
	for _, c := range []struct{ text, says, want string }{
		{"1234", "the PIN 1234 is not allowed", "the PIN " + b + " is not allowed"},
		{"1234", "PIN=1234, or x1234y", "PIN=" + b + ", or x" + b + "y"},
		{"my PIN is 0471, keep it", "0471 is a PIN", b + " is a PIN"},
		{"login bob hunter2", "found: 'hunter2'.", "found: '" + b + "'."},
		{"swordf", "the password swordf", "the password " + b},
		{"秘密です", "「秘密です」は使えません", "「" + b + "」は使えません"},
		{"暗証番号0471", "番号0471は使えません", "番号" + b + "は使えません"},
		{"hi", "hidden: this is not allowed", "hidden: this is not allowed"},
		{"は", "これは使えません", "これは使えません"},
		// a word of the placeholder is not looked for in it
		{"by", "by 12345678: by", b + " 12345678: " + b},
		{"no", "no\x00: 12", b + ": 12"},
	} {
		verdict := &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: map[string]any{"error": c.says, "action": c.text, "guardrail_name": c.text}}
		got := sent(t, refusedEvent(c.text, verdict, verdict))
		detail := got.Err.(*hook.HTTPError).Detail.(map[string]any) //nolint:errcheck,forcetypeassert // what the test gave
		if detail["error"] != c.want {
			t.Errorf("%q in %q: %q", c.text, c.says, detail["error"])
		}
		// the guardrail's own names are not quotes: a text that says one does not hide it
		if detail["action"] != c.text || detail["guardrail_name"] != c.text {
			t.Errorf("%q: the guardrail's names are %v", c.text, detail)
		}
		if b, _ := json.Marshal(got.Payload.Messages); strings.Contains(string(b), c.text) && c.text != "by" {
			t.Errorf("messages %s", b)
		}
	}
}

// An event whose check panicked is logged as that of a refused call, and what the panic says is in no log.
func TestLogOfAFailedCheck(t *testing.T) {
	t.Parallel()
	const text = "the secret plan"
	var program bytes.Buffer
	got := &sink{}
	m := callback.NewManager(slog.New(slog.NewTextHandler(&program, nil)))
	m.Add(got, callback.EventBoth)
	ev := refusedEvent(text, nil, nil)
	ev.Request.Block, ev.Request.GuardrailInformation, ev.Payload.GuardrailInfo = nil, nil, nil
	m.LogSuccessAfter(t.Context(), ev, func(context.Context) { panic(text) })
	if err := m.Close(t.Context()); err != nil || len(got.events) != 1 {
		t.Fatalf("%v, %d events", err, len(got.events))
	}
	b, err := json.Marshal([]any{got.events[0].Payload, got.events[0].Request, got.events[0].Response})
	if err != nil {
		t.Fatal(err)
	}
	if all := string(b) + program.String(); strings.Contains(all, text) || !strings.Contains(all, callback.Blocked) || !strings.Contains(all, "panic with a string") {
		t.Errorf("logged %s", all)
	}
}

// A client can choose the id of its call, and write in it what a guardrail refuses or masks: such an id is in no log,
// which names the call by one of the proxy's. As the text may be encoded, only a uuid is left.
func TestLoggedCallID(t *testing.T) {
	t.Parallel()
	const text, own = "the secret plan", "0b6e7a1c-3f52-4d0e-9a51-2f7f0a3c9d11"
	form := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	verdict := &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "no"}
	for _, c := range []struct {
		name, text, id  string
		blocked, masked bool
		kept            bool
	}{
		{name: "blocked", text: text, id: "of " + text, blocked: true},
		{name: "blocked, a short text", text: "0471", id: "pin0471x", blocked: true},
		{name: "blocked, a uuid as text", text: own, id: own, blocked: true},
		{name: "blocked, no uuid", text: text, id: "call-1", blocked: true},
		{name: "blocked, a uuid", text: text, id: own, blocked: true, kept: true},
		{name: "masked", text: text, id: "of The Secret  Plan", masked: true},
		{name: "blocked and masked", text: text, id: "of " + text, blocked: true, masked: true},
		{name: "masked, encoded", text: text, id: base64.StdEncoding.EncodeToString([]byte(text)), masked: true},
		{name: "masked, no uuid", text: text, id: "call-1", masked: true},
		{name: "masked, a uuid as text", text: own, id: own, masked: true},
		{name: "masked, a uuid", text: text, id: own, masked: true, kept: true},
		{name: "neither", text: text, id: "of " + text, kept: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			event := func(at int64, trace string) *callback.LogEvent {
				ev := refusedEvent(c.text, verdict, verdict)
				req := ev.Request
				req.Headers = http.Header{"X-Litellm-Call-Id": {c.id}, "X-Request-Id": {"r"}}
				req.CallID, req.TraceID, req.StartTime = c.id, trace, time.Unix(0, at)
				if !c.blocked {
					req.Block = nil
				}
				if c.masked {
					req.Masked = []string{c.text}
				}
				ev.Payload = callback.NewPayload(callback.PayloadInput{Request: req, Err: verdict})
				return ev
			}
			ev := event(1, "")
			got := sent(t, ev)
			id := got.Request.CallID
			if (id == c.id) != c.kept || !c.kept && !form.MatchString(id) {
				t.Errorf("logged as %q", id)
			}
			if p := got.Payload; p.ID != id || string(p.LiteLLMCallID) != id || p.TraceID != id {
				t.Errorf("ids %q, %q, trace %q; want %q", p.ID, p.LiteLLMCallID, p.TraceID, id)
			}
			// the client's header says no other
			meta := got.Payload.Metadata
			headers, _ := meta.RequesterMetadata["headers"].(map[string]any)
			for where, v := range map[string]any{"request": got.Request.Headers.Get("X-Litellm-Call-Id"), "custom": meta.RequesterCustomHeaders["x-litellm-call-id"], "metadata": headers["x-litellm-call-id"]} {
				if v != id {
					t.Errorf("the header is %v in the %s, want %q", v, where, id)
				}
			}
			if ev.Request.CallID != c.id || ev.Payload.ID != c.id || ev.Request.Headers.Get("X-Litellm-Call-Id") != c.id || ev.Payload.Metadata.RequesterCustomHeaders["x-litellm-call-id"] != c.id {
				t.Error("the call itself changed")
			}
			if again := callback.CallID(ev.Request); again != id {
				t.Errorf("another id of the same call: %q, %q", again, id)
			}
			trace := callback.SessionID(ev.Request, "trace-1")
			if other := sent(t, event(2, "trace-1")); (other.Payload.ID == id) != c.kept || other.Payload.TraceID != trace || other.Request.TraceID != trace {
				t.Errorf("another call is %q of trace %q", other.Payload.ID, other.Payload.TraceID)
			}
		})
	}
}

// A client names its session and its trace as it likes too, and may write a text in them, encoded or not: the log of a
// refused or masked call has a uuid in their place wherever it says them, the same for all the calls of the session.
func TestLoggedSession(t *testing.T) {
	t.Parallel()
	const text, own = "the secret plan", "0b6e7a1c-3f52-4d0e-9a51-2f7f0a3c9d11"
	verdict := &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "no"}
	for _, id := range []string{base64.StdEncoding.EncodeToString([]byte(text)), "s1", own} {
		for _, state := range []string{"blocked", "masked", "neither"} {
			t.Run(id+"/"+state, func(t *testing.T) {
				t.Parallel()
				kept := state == "neither" || id == own
				event := func(call string) *callback.LogEvent {
					ev := refusedEvent(text, verdict, verdict)
					req := ev.Request
					req.CallID, req.TraceID, req.Auth.EndUserID = call, id, "bob in "+id
					req.Headers = http.Header{"X-Litellm-Session-Id": {id}, "X-Litellm-Trace-Id": {id}, "X-Opencode-Session-Id": {id}, "Session_id": {id},
						"X-Request-Id": {id}, "Traceparent": {traceparent}, "Tracestate": {id}, "X-Litellm-Tags": {"session:" + id}, "User-Agent": {"cli (" + id + ")"}}
					req.Body["litellm_session_id"] = id
					req.Body["metadata"] = map[string]any{"session_id": id, "nested": map[string]any{"traceId": []any{id}}}
					req.Metadata = map[string]any{"trace_id": id, "tags": []any{"session:" + id}}
					switch state {
					case "masked":
						req.Masked = []string{text}
						fallthrough
					case "neither":
						req.Block = nil
					}
					ev.Response = map[string]any{"id": "r", "metadata": map[string]any{"session_id": id}}
					ev.Payload = callback.NewPayload(callback.PayloadInput{Request: req, Response: ev.Response.(map[string]any), Err: verdict}) //nolint:errcheck,forcetypeassert // set above
					ev.Payload.SessionID = id
					return ev
				}
				ev := event("0b6e7a1c-3f52-4d0e-9a51-2f7f0a3c9d12")
				got := sent(t, ev)
				b, err := json.Marshal([]any{got.Payload, got.Request, got.Response})
				if err != nil {
					t.Fatal(err)
				}
				word := regexp.MustCompile(`(^|[^0-9A-Za-z])` + regexp.QuoteMeta(id) + `($|[^0-9A-Za-z])`)
				if word.Match(b) != kept {
					t.Errorf("logged %s", b)
				}
				logged := callback.SessionID(ev.Request, id)
				p, h := got.Payload, got.Request.Headers
				for where, v := range map[string]string{"trace": p.TraceID, "session": p.SessionID, "request": got.Request.TraceID, "header": h.Get("X-Litellm-Session-Id"),
					"trace header": h.Get("X-Litellm-Trace-Id"), "custom header": p.Metadata.RequesterCustomHeaders["x-litellm-session-id"], "request id": h.Get("X-Request-Id")} {
					if v != logged {
						t.Errorf("%q in the %s, want %q", v, where, logged)
					}
				}
				if !slices.Contains(p.RequestTags, "session:"+logged) || string(p.EndUser) != "bob in "+logged || string(p.UserAgent) != "cli ("+logged+")" {
					t.Errorf("tags %q, end user %q, user agent %q", p.RequestTags, p.EndUser, p.UserAgent)
				}
				if h.Get("Traceparent") != traceparent {
					t.Errorf("traceparent %q", h.Get("Traceparent"))
				}
				if other := sent(t, event("0b6e7a1c-3f52-4d0e-9a51-2f7f0a3c9d13")); other.Payload.SessionID != logged {
					t.Errorf("another call of the session is of %q, want %q", other.Payload.SessionID, logged)
				}
				if after, _ := json.Marshal([]any{ev.Payload, ev.Request, ev.Response}); !word.Match(after) || !kept && bytes.Contains(after, []byte(logged)) {
					t.Errorf("the call itself changed: %s", after)
				}
			})
		}
	}
}

// Instances that share a key give a session the same id, and the key is needed to tell it.
func TestSetIDKey(t *testing.T) { //nolint:paralleltest // sets the key of the process
	req := &hook.Request{}
	of := func(key string) string {
		callback.SetIDKey([]byte(key))
		return callback.SafeSessionID(req, "s1")
	}
	if a, b, again := of("key a"), of("key b"), of("key a"); a == b || a != again || a == "s1" {
		t.Errorf("%q, %q, %q", a, b, again)
	}
}

// The log of a refused call says a header only in the form that clients and proxies send it in: a client may write a
// text, encoded, in any.
func TestLoggedHeaders(t *testing.T) {
	t.Parallel()
	encoded := base64.StdEncoding.EncodeToString([]byte("the secret plan"))
	plain := http.Header{"Accept": {"application/json, text/event-stream"}, "Accept-Encoding": {"gzip, deflate, br"}, "Connection": {"keep-alive"},
		"Content-Type": {"application/json; charset=utf-8"}, "Content-Length": {"1234"}, "X-Forwarded-For": {"203.0.113.7, 2001:db8::1"}, "X-Forwarded-Proto": {"https"},
		"Anthropic-Version": {"2023-06-01"}, "X-Stainless-Retry-Count": {"0"}, "X-Litellm-Timeout": {"2.5"}, "User-Agent": {"curl/8"},
		"X-Amzn-Trace-Id": {"Root=1-67891233-abcdef012345678912345678"}, "Traceparent": {traceparent}}
	req := refusedEvent("the secret plan", nil, nil).Request
	for _, own := range []bool{false, true} {
		req.Headers = plain.Clone()
		if own {
			for name := range req.Headers {
				if name != "User-Agent" {
					req.Headers[name] = []string{encoded}
				}
			}
			for _, name := range []string{"Accept-Language", "Anthropic-Beta", "Forwarded", "Openai-Organization", "Via", "X-App", "X-Real-Ip", "X-Stainless-Lang", "X-Stainless-" + encoded, "X-" + encoded} {
				req.Headers[name] = []string{encoded}
			}
		}
		ev := &callback.LogEvent{Request: req, Err: errors.New("no")}
		ev.Payload = callback.NewPayload(callback.PayloadInput{Request: req, Err: ev.Err})
		got := sent(t, ev)
		b, err := json.Marshal([]any{got.Payload, got.Request})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), encoded) {
			t.Errorf("logged %s", b)
		}
		if !own {
			for name, want := range plain {
				if h := got.Request.Headers[name]; !slices.Equal(h, want) {
					t.Errorf("%s is %q, want %q", name, h, want)
				}
			}
		}
	}
}

// The events of a call stay in their order though a guardrail refused it in between, so that they are logged with two
// ids; those of another call with the same id, which a client can choose, do not wait for them.
func TestLoggedCallIDKeepsTheOrder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := &slow{release: map[string]chan struct{}{"first": make(chan struct{})}}
		m := callback.NewManager(slog.New(slog.DiscardHandler))
		m.Add(s, callback.EventFailure)
		log := func(err string, start int64, block *hook.Block) {
			ev := &callback.LogEvent{Request: &hook.Request{CallID: "chosen", StartTime: time.Unix(0, start), Block: block}, Err: errors.New(err)}
			if block != nil {
				block.Err = ev.Err
			}
			m.LogFailure(t.Context(), ev)
		}
		log("first", 1, nil)
		log("refused", 1, &hook.Block{GuardrailName: "g", Mode: "post_call"})
		log("other", 2, nil)
		synctest.Wait()
		if want := []string{"other"}; !slices.Equal(s.logged, want) {
			t.Errorf("logged %q beside a slow call, want %q", s.logged, want)
		}
		close(s.release["first"])
		if err := m.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if want := []string{"other", "first", "refused"}; !slices.Equal(s.logged, want) {
			t.Errorf("logged %q, want %q", s.logged, want)
		}
	})
}

// What a guardrail says of the answer is logged without a quote of it, though it is the request that was refused.
func TestQuoteOfTheAnswer(t *testing.T) {
	t.Parallel()
	const said, argument = "the harbour freezes over in winter", "a warm coat"
	arguments, _ := json.Marshal(map[string]any{"name": argument})
	block := map[string]any{"type": "tool_use", "id": "t", "name": "buy", "input": map[string]any{"name": argument}}
	for ct, resp := range map[hook.CallType]map[string]any{
		hook.CallTypeCompletion: {"choices": []any{map[string]any{"finish_reason": "stop",
			"logprobs": map[string]any{"content": []any{map[string]any{"token": "the"}, map[string]any{"token": "quotes"}}},
			"message":  map[string]any{"content": said, "tool_calls": []any{map[string]any{"function": map[string]any{"name": "buy", "arguments": string(arguments)}}}}}}},
		hook.CallTypeAnthropicMessages: {"type": "message", "content": []any{map[string]any{"type": "text", "text": said}, block}},
		hook.CallTypeResponses: {"status": "completed", "output": []any{
			map[string]any{"type": "message", "content": []any{map[string]any{"type": "output_text", "text": said}}},
			map[string]any{"type": "function_call", "name": "buy", "arguments": string(arguments)}}},
		hook.CallTypePassThrough: {"response": map[string]any{"outputs": []any{said, argument}}},
	} {
		req := &hook.Request{CallType: ct, Body: map[string]any{"messages": []any{map[string]any{"role": "user", "content": "hi"}}},
			GuardrailInformation: []hook.GuardrailInformation{{GuardrailName: "judge", GuardrailStatus: hook.GuardrailSuccess,
				GuardrailResponse: map[string]any{"reason": "the message quotes: " + said + "; it asks for " + argument}}},
			Block: &hook.Block{GuardrailName: "block", Mode: "logging_only", Texts: []string{"hi"}},
		}
		ev := &callback.LogEvent{Request: req, Response: resp}
		ev.Payload = callback.NewPayload(callback.PayloadInput{Request: req, Response: resp})
		got := sent(t, ev)
		b, err := json.Marshal([]any{got.Payload, got.Request, got.Response})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), said) || strings.Contains(string(b), argument) || !strings.Contains(string(b), "the message quotes: "+callback.Blocked) {
			t.Errorf("%s: logged %s", ct, b)
		}
	}
}

// The search of a log for the texts of its call takes no longer than its client waits, however many texts, tags and
// findings there are; what is not searched is not logged.
func TestManyBlockedTexts(t *testing.T) {
	t.Parallel()
	const many = 100_000
	messages, tags, findings := make([]any, many), make([]string, many), make([]any, 2000)
	for i := range messages {
		messages[i] = map[string]any{"role": "user", "content": fmt.Sprintf("message %d", i)}
		tags[i] = fmt.Sprintf("tag %d", i)
	}
	for i := range findings {
		findings[i] = fmt.Sprintf("it says message %d", i)
	}
	req := &hook.Request{CallType: hook.CallTypeCompletion, Body: map[string]any{"messages": messages},
		GuardrailInformation: []hook.GuardrailInformation{{GuardrailName: "block", GuardrailStatus: hook.GuardrailIntervened, GuardrailResponse: findings}},
		Block:                &hook.Block{GuardrailName: "block", Mode: "pre_call", Texts: []string{"message 1"}}}
	ev := &callback.LogEvent{Request: req, Payload: callback.NewPayload(callback.PayloadInput{Request: req})}
	ev.Payload.RequestTags = tags
	start := time.Now()
	got := sent(t, ev)
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("it took %v", took)
	}
	b, err := json.Marshal([]any{got.Payload, got.Request})
	if err != nil {
		t.Fatal(err)
	}
	if i := strings.Index(string(b), "message 1"); i >= 0 {
		t.Errorf("logged %s", b[max(0, i-100):min(len(b), i+100)])
	}
}
