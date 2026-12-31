package proxy_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/blockedtext"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// marker is what the client or the model wrote in a refused call; no log may hold it.
const marker = "MARKER-7f3a"

// encoded is the marker as a client may write it where a log looks for it, to have it logged all the same.
var encoded = strings.TrimRight(base64.StdEncoding.EncodeToString([]byte(marker)), "=")

// markedBodies are requests of each API with the marker wherever the client writes.
var markedBodies = map[hook.CallType]string{
	hook.CallTypeResponses: `{"model":"gpt","prompt":{"id":"pmpt_1","variables":{"name":"MARKER-7f3a","MARKER-7f3a":{"type":"input_text","text":"MARKER-7f3a"}}},"input":[{"role":"user","content":[{"type":"input_text","text":"MARKER-7f3a"}]},
		{"type":"function_call","call_id":"c","name":"f","arguments":"{\"q\":\"MARKER-7f3a\"}"},{"type":"function_call_output","call_id":"c","output":"tool MARKER-7f3a"}],
		"instructions":"system MARKER-7f3a","tools":[{"type":"function","name":"f","description":"MARKER-7f3a","parameters":{}}],
		"metadata":{"k":"MARKER-7f3a"},"litellm_metadata":{"tags":["MARKER-7f3a"],"note":"MARKER-7f3a"},"user":"marker-7F3A","temperature":0.5}`,
	hook.CallTypeCompletion: `{"model":"gpt","prompt":{"id":"pmpt_1","variables":{"name":"MARKER-7f3a","MARKER-7f3a":{"type":"input_text","text":"MARKER-7f3a"}}},"messages":[{"role":"system","content":"system MARKER-7f3a"},{"role":"user","content":"MARKER-7f3a"}],
		"tools":[{"type":"function","function":{"name":"f","description":"MARKER-7f3a","parameters":{}}}],"stop":["MARKER-7f3a"],
		"metadata":{"k":"MARKER-7f3a","tags":["MARKER-7f3a"]},"user":"MARKER-7f3a","temperature":0.5}`,
	hook.CallTypeAnthropicMessages: `{"model":"claude","prompt":{"id":"pmpt_1","variables":{"name":"MARKER-7f3a","MARKER-7f3a":{"type":"input_text","text":"MARKER-7f3a"}}},"max_tokens":5,"system":[{"type":"text","text":"system MARKER-7f3a"}],
		"messages":[{"role":"user","content":[{"type":"text","text":"MARKER-7f3a"},{"type":"document","title":"MARKER-7f3a","source":{"type":"text","media_type":"text/plain","data":"doc MARKER-7f3a"}}]}],
		"stop_sequences":["MARKER-7f3a"],"metadata":{"user_id":"MARKER-7f3a"},"litellm_metadata":{"tags":["MARKER-7f3a"]},"temperature":0.5}`,
}

// markedAnswers are answers of each API with the marker: a whole one and a stream.
var markedAnswers = map[hook.CallType][2]string{
	hook.CallTypeResponses: {
		`{"id":"resp_1","object":"response","status":"completed","model":"gpt-4o","instructions":"MARKER-7f3a","output":[{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"out MARKER-7f3a"}]},{"type":"function_call","id":"f","call_id":"c","name":"f","arguments":"{\"q\":\"MARKER-7f3a\"}"}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`,
		sseBody(`{"type":"response.completed","response":{"id":"resp_1","object":"response","status":"completed","model":"gpt-4o","output":[{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"out MARKER-7f3a"}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`),
	},
	hook.CallTypeCompletion: {
		`{"id":"c1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"out MARKER-7f3a"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`,
		`data: {"id":"c1","model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"out MARKER-7f3a"},"finish_reason":"stop"}]}` + "\n\n" +
			`data: {"id":"c1","model":"gpt-4o","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}` + "\n\ndata: [DONE]\n\n",
	},
	hook.CallTypeAnthropicMessages: {
		`{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"out MARKER-7f3a"}],"stop_reason":"stop_sequence","stop_sequence":"MARKER-7f3a","usage":{"input_tokens":3,"output_tokens":2}}`,
		strings.ReplaceAll(anthropicStream, "secret", "out MARKER-7f3a"),
	},
}

func markedCall(ct hook.CallType, stream bool) (body string, answer func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)) {
	body, answers := markedBodies[ct], markedAnswers[ct]
	if !stream {
		return body, reply(http.StatusOK, "application/json", answers[0])
	}
	return strings.TrimSuffix(body, "}") + `,"stream":true}`, reply(http.StatusOK, "text/event-stream", answers[1])
}

// refuser refuses, in mode, the texts that hold the marker, and quotes them in the refusal.
func refuser(mode guardrail.EventHook, soft bool) *guard {
	return &guard{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{mode}},
		apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
			for _, text := range in.Texts {
				if strings.Contains(text, marker) && soft {
					return in, &hook.ModifyResponseError{Message: "not allowed: " + text, GuardrailName: "g", OriginalResponse: map[string]any{"text": text}}
				} else if strings.Contains(text, marker) {
					return in, &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: map[string]any{"error": "not allowed", "outputs": []any{text}}}
				}
			}
			return in, nil
		}}
}

// everything is all that a callback can read of the events, as text.
func everything(t *testing.T, events ...*callback.LogEvent) string {
	t.Helper()
	var out strings.Builder
	for _, ev := range events {
		b, err := json.Marshal([]any{ev.Payload, ev.Request, ev.Response})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, "%s %v %#v %+v\n", b, ev.Err, ev.Err, ev.Request.Block)
	}
	return out.String()
}

// logTo sends the program's log to a buffer until the test ends: such a test must not be parallel.
func logTo(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(before) })
	return &out
}

// Nothing the client or the model wrote in a call that a guardrail refused is in a log: neither in what the
// callbacks get nor in the program's own. The refusal is. The client of a call that a logging_only guardrail
// refused gets its answer all the same.
func TestBlockedTextIsNotLogged(t *testing.T) { //nolint:paralleltest // reads the default logger
	program := logTo(t)
	settings := 0
	for ct := range markedBodies {
		for _, mode := range []guardrail.EventHook{guardrail.PreCall, guardrail.DuringCall, guardrail.PostCall, guardrail.LoggingOnly} {
			for _, soft := range []bool{false, true} {
				for _, stream := range []bool{false, true} {
					for _, retried := range []bool{false, true} {
						if retried && mode == guardrail.PreCall {
							continue // nothing is sent
						}
						t.Run(fmt.Sprintf("%s/%s/soft=%v/stream=%v/retried=%v", ct, mode, soft, stream, retried), func(t *testing.T) {
							e := newEnv(t, refuser(mode, soft))
							body, answer := markedCall(ct, stream)
							body = strings.TrimSuffix(body, "}") + `,"service_tier":"` + encoded + `","session_id":"` + encoded + `","seed":19140571}`
							e.gw.reply = answer
							if retried {
								first := true
								e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
									if first {
										first = false
										return &llm.UpstreamResponse{StatusCode: 500, Header: http.Header{"Content-Type": {"application/json"}},
											Body: io.NopCloser(strings.NewReader(`{"error":{"message":"cannot read in MARKER-7f3a"}}`))}, nil
									}
									return answer(ctx, req)
								}
							}
							w := httptest.NewRecorder()
							err := e.svc.Create(t.Context(), proxy.CallInput{CallType: ct, Route: "/route", Body: []byte(body), Auth: hook.UserAPIKeyAuth{APIKeyHash: "h"},
								Header: http.Header{"X-Litellm-Tags": {marker}, "User-Agent": {"agent Marker-7F3A"}, "X-Note": {"part of it: 7f3a"}, "X-Marker-7f3a": {"1"}, "X-Litellm-Trace-Id": {marker}, "X-Litellm-Session-Id": {marker},
									"X-Vendor-Session-Id": {encoded}, "X-Request-Id": {encoded}, "Accept": {encoded}, "X-Stainless-Os": {encoded}, "X-" + encoded: {"1"}}}, w)
							if mode == guardrail.LoggingOnly && (err != nil || !strings.Contains(w.Body.String(), marker)) {
								t.Fatalf("the client got %v: %s", err, w.Body)
							}
							if mode != guardrail.LoggingOnly && soft != (err == nil) && !stream {
								t.Fatalf("err %v: %s", err, w.Body)
							}
							e.flush(t)
							events := append(e.rec.successes, e.rec.failures...)
							if len(events) == 0 {
								t.Fatal("nothing logged")
							}
							logged := everything(t, events...)
							if i := strings.Index(strings.ToUpper(logged), strings.ToUpper(marker)); i >= 0 {
								t.Errorf("logged: …%s…", logged[max(0, i-200):min(len(logged), i+100)])
							}
							if strings.Contains(strings.ToUpper(logged), strings.ToUpper(encoded)) || strings.Contains(logged, "19140571") {
								t.Errorf("an encoded text is logged: %s", logged)
							}
							if strings.Contains(logged, "part of it") {
								t.Errorf("the client's own header is logged: %s", logged)
							}
							// of a call retried on some APIs only the attempt that failed is logged
							if !retried && (!strings.Contains(logged, "not allowed") || !strings.Contains(logged, "guardrail_intervened")) {
								t.Errorf("the log lacks the refusal: %s", logged)
							}
							for _, ev := range events {
								if ev.Payload.ModelParameters["temperature"] != nil {
									settings++
								}
								if got, _ := json.Marshal(ev.Payload.Messages); string(got) != `[{"content":"`+callback.Blocked+`","role":"user"}]` {
									t.Errorf("messages %s", got)
								}
							}
						})
					}
				}
			}
		}
	}
	if settings == 0 {
		t.Error("no log says the temperature")
	}
	if strings.Contains(program.String(), marker) {
		t.Errorf("the program logged %s", program)
	}
}

// The Host header and the names of guardrails there are not are the client's words too.
func TestBlockedCallNamesNoGuardrailOfTheClient(t *testing.T) {
	t.Parallel()
	for ct := range markedBodies {
		for _, mode := range []guardrail.EventHook{guardrail.PreCall, guardrail.PostCall} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%v", ct, mode, stream), func(t *testing.T) {
					t.Parallel()
					e := newEnv(t, refuser(mode, false), &guard{base: guardrail.Base{Name: "idle", Mode: guardrail.Mode{guardrail.LoggingOnly}}})
					body, answer := markedCall(ct, stream)
					e.gw.reply = answer
					body = strings.TrimSuffix(body, "}") + `,"guardrails":["NAMED-9z9z secret words","g","idle","NAMED-9z9z"]}`
					err := e.svc.Create(t.Context(), proxy.CallInput{CallType: ct, Route: "/route", Body: []byte(body), Host: marker,
						Auth: hook.UserAPIKeyAuth{APIKeyHash: "h"}}, httptest.NewRecorder())
					if err == nil && !stream {
						t.Fatal("not refused")
					}
					e.flush(t)
					events := append(e.rec.successes, e.rec.failures...)
					if len(events) == 0 {
						t.Fatal("nothing logged")
					}
					if logged := everything(t, events...); strings.Contains(logged, "9z9z") || strings.Contains(logged, marker) {
						t.Errorf("logged %s", logged)
					}
					for _, ev := range events {
						names := slices.Sorted(slices.Values(ev.Request.AppliedGuardrails))
						if !slices.Equal(names, []string{"g", "idle"}) {
							t.Errorf("applied %q, want the two of the config", names)
						}
						// the payload of a Chat Completions call refused before it is sent lists none
						if ct == hook.CallTypeCompletion && mode == guardrail.PreCall {
							names = nil
						}
						if logged := slices.Sorted(slices.Values(ev.Payload.Metadata.AppliedGuardrails)); !slices.Equal(logged, names) {
							t.Errorf("logged as applied %q, want %q", logged, names)
						}
						if ev.Request.Host != callback.Blocked {
							t.Errorf("host %q", ev.Request.Host)
						}
					}
				})
			}
		}
	}
}

// What one guardrail masked of a call that another refused is in no log of it, wherever the client repeats it: in
// what it says of itself, in another case, or in a name.
func TestMaskedTextOfABlockedCallIsNotLogged(t *testing.T) {
	t.Parallel()
	for ct, texts := range privateCalls {
		for _, mode := range []guardrail.EventHook{guardrail.PreCall, guardrail.DuringCall, guardrail.PostCall} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%v", ct, mode, stream), func(t *testing.T) {
					t.Parallel()
					e := newEnv(t, &masker{base: guardrail.Base{Name: "m", DefaultOn: true, Mode: guardrail.Mode{guardrail.PreCall, guardrail.PostCall}}},
						&guard{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{mode}}, apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
							return in, &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "not allowed, " + private}
						}})
					body, answer, contentType := fmt.Sprintf(texts[0], private), texts[1], "application/json"
					more := `,"user":"ZOE-7F3A","metadata":{"user_id":"zoe-7f3a","Zoe-7f3a":"1"},"litellm_metadata":{"tags":["Zoe-7f3a"]},"prompt":{"id":"p","variables":{"zoe-7f3a":"Zoe-7f3a"}}}`
					if stream {
						more, answer, contentType = `,"stream":true`+more, texts[2], "text/event-stream"
					}
					e.gw.reply = reply(http.StatusOK, contentType, fmt.Sprintf(answer, private))
					err := e.svc.Create(t.Context(), proxy.CallInput{CallType: ct, Route: "/route", Body: []byte(strings.TrimSuffix(body, "}") + more), Host: "zoe-7f3a.example.com",
						Auth: hook.UserAPIKeyAuth{APIKeyHash: "h"}, Header: http.Header{"X-Litellm-Tags": {"zoe-7f3a"}, "User-Agent": {"cli of Zoe-7F3A"}, "X-Zoe-7f3a": {"1"},
							"X-Litellm-Trace-Id": {private}, "X-Litellm-Session-Id": {private}}}, httptest.NewRecorder())
					if err == nil && !stream {
						t.Fatal("not refused")
					}
					e.flush(t)
					events := append(e.rec.successes, e.rec.failures...)
					if len(events) == 0 {
						t.Fatal("nothing logged")
					}
					for _, ev := range events {
						if ev.Request.Block == nil {
							t.Error("logged as allowed")
						}
						b, err := json.Marshal([]any{ev.Payload, ev.Response, ev.Request.Body, ev.Request.Metadata, ev.Request.Headers, ev.Request.Host, ev.Request.TraceID, ev.Request.Auth, ev.Request.Block})
						if err != nil {
							t.Fatal(err)
						}
						if logged := strings.ToLower(fmt.Sprintf("%s %+v", b, ev.Err)); strings.Contains(logged, "zoe") || !strings.Contains(logged, "not allowed") {
							t.Errorf("logged %s", logged)
						}
					}
				})
			}
		}
	}
}

// A refusal that quotes a short text of the call, or a number out of a longer one, is logged without it.
func TestBlockedShortTextIsNotLogged(t *testing.T) {
	t.Parallel()
	for ct := range markedBodies {
		for _, text := range []string{"4711", "my PIN is 4711"} {
			for _, soft := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/soft=%v", ct, text, soft), func(t *testing.T) {
					t.Parallel()
					e := newEnv(t, &guard{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{guardrail.PreCall}},
						apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
							if soft {
								return in, &hook.ModifyResponseError{Message: "4711 is not allowed", GuardrailName: "g"}
							}
							return in, &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "4711 is not allowed"}
						}})
					_, _ = e.create(t, ct, strings.ReplaceAll(markedBodies[ct], marker, text))
					e.flush(t)
					events := append(e.rec.successes, e.rec.failures...)
					if len(events) != 1 {
						t.Fatalf("%d events", len(events))
					}
					p := events[0].Payload
					for i := range p.GuardrailInfo {
						// a time may have any digits
						p.GuardrailInfo[i].StartTime, p.GuardrailInfo[i].EndTime, p.GuardrailInfo[i].Duration = 0, 0, 0
					}
					b, err := json.Marshal([]any{p.Messages, p.Response, p.GuardrailInfo, p.ErrorStr, p.ErrorInformation, p.ModelParameters, p.RequestTags,
						p.Metadata, p.EndUser, events[0].Request.Body, events[0].Response})
					if err != nil {
						t.Fatal(err)
					}
					if logged := string(b) + fmt.Sprint(events[0].Err); strings.Contains(logged, "4711") || !strings.Contains(logged, "is not allowed") {
						t.Errorf("logged %s", logged)
					}
				})
			}
		}
	}
}

// A cached answer that a guardrail refuses, or whose question it does, is not logged either; nor is its key.
func TestBlockedCacheHitIsNotLogged(t *testing.T) {
	t.Parallel()
	for ct := range markedBodies {
		for _, mode := range []guardrail.EventHook{guardrail.DuringCall, guardrail.PostCall} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%v", ct, mode, stream), func(t *testing.T) {
					t.Parallel()
					g := refuser(mode, false)
					g.base.DefaultOn = false
					e := newCacheEnv(t, 0, g)
					body, answer := markedCall(ct, stream)
					e.gw.reply = answer
					e.callAs(t, ct, "/route", "key", body, nil)
					e.store.wait(t, 1)
					_ = e.svc.Create(t.Context(), proxy.CallInput{CallType: ct, Route: "/route", Header: http.Header{}, Auth: hook.UserAPIKeyAuth{APIKeyHash: "key"},
						Body: []byte(strings.TrimSuffix(body, "}") + `,"guardrails":["g"]}`)}, httptest.NewRecorder())
					if n := e.upstreamCalls(); n != 1 {
						t.Fatalf("%d upstream calls", n)
					}
					e.flush(t)
					if len(e.rec.failures) != 1 {
						t.Fatalf("%d failures logged", len(e.rec.failures))
					}
					if p := e.rec.failures[0].Payload; p.CacheKey != nil || p.HiddenParams.CacheKey != nil {
						t.Errorf("cache key %v %v", p.CacheKey, p.HiddenParams.CacheKey)
					}
					if logged := everything(t, e.rec.failures...); strings.Contains(logged, marker) {
						t.Errorf("logged %s", logged)
					}
				})
			}
		}
	}
}

// The call an auto router makes to classify the request waits for the guardrails of the request.
func TestBlockedTextIsNotLoggedByTheClassifier(t *testing.T) {
	t.Parallel()
	for _, mode := range []guardrail.EventHook{guardrail.DuringCall, guardrail.PostCall} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			e := classifiedEnv(t, []guardrail.Guardrail{refuser(mode, false)}, nil)
			if _, err := e.create(t, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"design MARKER-7f3a"}]}`); err == nil {
				t.Fatal("not refused")
			}
			e.flush(t)
			if len(e.rec.successes) != 1 || len(e.rec.failures) != 1 {
				t.Fatalf("%d successes, %d failures", len(e.rec.successes), len(e.rec.failures))
			}
			if logged := everything(t, append(e.rec.successes, e.rec.failures...)...); strings.Contains(logged, marker) {
				t.Errorf("logged %s", logged)
			}
		})
	}
}

// The call that classifies another is logged in its trace, and counted in its session: neither says what the client
// wrote in them when a guardrail refuses or masks something of the other, and the two logs still say the same trace.
func TestIDsOfAClassifiedCallAreNotLogged(t *testing.T) {
	t.Parallel()
	for _, mode := range []guardrail.EventHook{guardrail.DuringCall, guardrail.PostCall, guardrail.LoggingOnly, "mask", ""} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			q := &spendQueue{}
			tracker := spend.NewTracker(spend.NewMemory(), spend.WithQueue(q), spend.WithFlushInterval(time.Hour), spend.WithLogger(slog.New(slog.DiscardHandler)))
			gs := []guardrail.Guardrail{&namer{base: guardrail.Base{Name: "namer", DefaultOn: true, Mode: guardrail.Mode{guardrail.PreCall}}}}
			switch mode {
			case "":
			case "mask":
				gs = append(gs, &masker{base: guardrail.Base{Name: "m", DefaultOn: true, Mode: guardrail.Mode{guardrail.PreCall}}})
			default:
				gs = append(gs, refuser(mode, false))
			}
			e := classifiedEnv(t, gs, []proxy.Option{proxy.WithSpend(tracker, spend.DefaultHeaders())})
			header := costHeader()
			header.Set("X-Litellm-Session-Id", encoded)
			_ = e.svc.Create(t.Context(), proxy.CallInput{CallType: hook.CallTypeCompletion, Route: "/route", Header: header,
				Body: []byte(`{"model":"smart","messages":[{"role":"user","content":"design MARKER-7f3a for ` + private + `"}]}`)}, httptest.NewRecorder())
			e.flush(t)
			if err := tracker.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			events := append(e.rec.successes, e.rec.failures...)
			if len(events) != 2 || len(q.calls) == 0 {
				t.Fatalf("%d logs, %d calls counted", len(events), len(q.calls))
			}
			kept := mode == ""
			if a, b := events[0].Payload.TraceID, events[1].Payload.TraceID; a != b || (a == chosenID) != kept {
				t.Errorf("the traces are %q and %q", a, b)
			}
			for _, ev := range events {
				if v := ev.Request.Headers.Get("X-Litellm-Session-Id"); (v == encoded) != kept {
					t.Errorf("logged in the session %q", v)
				}
			}
			for _, c := range q.calls {
				if (c.Session == encoded) != kept || c.Session != events[0].Request.Headers.Get("X-Litellm-Session-Id") {
					t.Errorf("counted in the session %q", c.Session)
				}
			}
		})
	}
}

// A call that no guardrail refused is logged as it was written, its failed attempts too.
func TestAllowedTextIsLogged(t *testing.T) {
	t.Parallel()
	for ct := range markedBodies {
		t.Run(string(ct), func(t *testing.T) {
			t.Parallel()
			allow := func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) { return in, nil }
			e := newEnv(t, &guard{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{guardrail.PreCall, guardrail.DuringCall, guardrail.PostCall}}, apply: allow})
			body, answer := markedCall(ct, false)
			e.gw.reply = answer
			if _, err := e.create(t, ct, body); err != nil {
				t.Fatal(err)
			}
			e.flush(t)
			p := e.rec.successes[0].Payload
			for name, v := range map[string]any{"messages": p.Messages, "response": p.Response, "parameters": p.ModelParameters} {
				if b, _ := json.Marshal(v); !strings.Contains(string(b), marker) || strings.Contains(string(b), callback.Blocked) {
					t.Errorf("%s logged as %s", name, b)
				}
			}
		})
	}
}

// blockedTexts keeps what it is given to store.
type blockedTexts struct {
	mu    sync.Mutex
	calls []blockedtext.Call
	texts []blockedtext.Texts
}

func (b *blockedTexts) Add(c blockedtext.Call, texts blockedtext.Texts) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls, b.texts = append(b.calls, c), append(b.texts, texts)
}

// newStoringEnv is newEnv with the refused texts stored in stored.
func newStoringEnv(t *testing.T, stored *blockedTexts, gs ...guardrail.Guardrail) *env {
	t.Helper()
	e := newEnv(t)
	r, err := router.New(deployments.All(), router.DefaultSettings(), router.WithRandom(func() float64 { return 0 }), noWait)
	if err != nil {
		t.Fatal(err)
	}
	e.svc = proxy.New(deployments, e.gw, gs, e.cbs, proxy.WithRouter(r), proxy.WithBlockedTexts(stored))
	return e
}

// What no log says of a refused call is stored: once a call, with what tells it from others in the clear.
func TestBlockedTextIsStored(t *testing.T) {
	t.Parallel()
	for ct := range markedBodies {
		for _, mode := range []guardrail.EventHook{guardrail.PreCall, guardrail.DuringCall, guardrail.PostCall} {
			for _, soft := range []bool{false, true} {
				for _, stream := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%s/soft=%v/stream=%v", ct, mode, soft, stream), func(t *testing.T) {
						t.Parallel()
						stored := &blockedTexts{}
						e := newStoringEnv(t, stored, refuser(mode, soft))
						body, answer := markedCall(ct, stream)
						e.gw.reply = answer
						w, _ := e.create(t, ct, body)
						if len(stored.calls) != 1 {
							t.Fatalf("%d calls stored", len(stored.calls))
						}
						c, texts := stored.calls[0], stored.texts[0]
						direction := blockedtext.Input
						if mode == guardrail.PostCall {
							direction = blockedtext.Output
						}
						want := blockedtext.Call{ID: w.Header().Get("x-litellm-call-id"), At: c.At, KeyHash: "h", GuardrailName: "g", Mode: string(mode),
							Direction: direction, CallType: string(ct), Model: map[bool]string{true: "claude", false: "gpt"}[ct == hook.CallTypeAnthropicMessages]}
						// LiteLLM names no call on some of these answers
						if want.ID == "" {
							want.ID = c.ID
						}
						if c != want || c.ID == "" {
							t.Errorf("stored as %+v, want %+v", c, want)
						}
						if refused := strings.Join(texts.Refused, "\n"); !strings.Contains(refused, marker) || strings.Contains(refused, "out ") != (direction == blockedtext.Output) {
							t.Errorf("texts %q", texts.Refused)
						}
						if b, _ := json.Marshal(texts.Request); !strings.Contains(string(b), marker) {
							t.Errorf("request %s", b)
						}
					})
				}
			}
		}
	}
}

// A call that no guardrail refused is not stored, nor is the hash of a master key. A model that is none of the
// proxy's, which is the client's own word, is refused before a guardrail runs.
func TestStoredInTheClear(t *testing.T) {
	t.Parallel()
	stored := &blockedTexts{}
	e := newStoringEnv(t, stored, refuser(guardrail.PreCall, false))
	e.gw.reply = reply(200, "application/json", `{"id":"resp_1","object":"response","output":[]}`)
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"fine"}`); err != nil || len(stored.calls) != 0 {
		t.Errorf("err %v, %d calls stored", err, len(stored.calls))
	}
	for _, model := range []string{marker, "gpt"} {
		_ = e.svc.Create(t.Context(), proxy.CallInput{CallType: hook.CallTypeResponses, Header: http.Header{}, Body: []byte(`{"model":"` + model + `","input":"MARKER-7f3a"}`),
			Auth: hook.UserAPIKeyAuth{APIKeyHash: "hash of the master key", UserRole: hook.RoleProxyAdmin}}, httptest.NewRecorder())
	}
	if len(stored.calls) != 1 || stored.calls[0].KeyHash != callback.MasterKeyHash || stored.calls[0].Model != "gpt" {
		t.Errorf("stored %+v", stored.calls)
	}
}

// What a logging_only guardrail refuses is stored too: the request and the answer each as a call refused. The call
// that another guardrail stopped is stored once.
func TestLoggingOnlyRefusalIsStored(t *testing.T) {
	t.Parallel()
	for ct := range markedBodies {
		for name, c := range map[string]struct {
			base guardrail.Base
			also []guardrail.Guardrail
			want string
		}{
			"request": {want: "logging_only input"},
			"both":    {base: guardrail.Base{LoggingOnlyContinue: true}, want: "logging_only input, logging_only output"},
			"answer":  {base: guardrail.Base{LoggingOnlyScope: "output"}, want: "logging_only output"},
			"stopped": {also: []guardrail.Guardrail{refuser(guardrail.PostCall, false)}, want: "post_call output"},
		} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%v", ct, name, stream), func(t *testing.T) {
					t.Parallel()
					stored := &blockedTexts{}
					g := refuser(guardrail.LoggingOnly, false)
					g.base.Name, g.base.LoggingOnlyContinue, g.base.LoggingOnlyScope = "l", c.base.LoggingOnlyContinue, c.base.LoggingOnlyScope
					e := newStoringEnv(t, stored, append(c.also, g)...)
					body, answer := markedCall(ct, stream)
					e.gw.reply = answer
					_, _ = e.create(t, ct, body)
					e.flush(t)
					var got []string
					for i, call := range stored.calls {
						got = append(got, call.Mode+" "+string(call.Direction))
						refused := strings.Join(stored.texts[i].Refused, "\n")
						if !strings.Contains(refused, marker) || strings.Contains(refused, "out ") != (call.Direction == blockedtext.Output) {
							t.Errorf("texts %q", refused)
						}
						if b, _ := json.Marshal(stored.texts[i].Request); !strings.Contains(string(b), marker) || call.ID == "" || call.KeyHash != "h" {
							t.Errorf("stored %+v with the request %s", call, b)
						}
					}
					if strings.Join(got, ", ") != c.want {
						t.Errorf("stored %q, want %s", got, c.want)
					}
				})
			}
		}
	}
}

// A logging_only guardrail checks the request of a stream that a post_call guardrail could not check: what it
// refuses is not in the log of that failure.
func TestLoggingOnlyRefusalOfAFailedStream(t *testing.T) {
	t.Parallel()
	for ct := range markedBodies {
		t.Run(string(ct), func(t *testing.T) {
			t.Parallel()
			broken := &guard{base: guardrail.Base{Name: "broken", DefaultOn: true, Mode: guardrail.Mode{guardrail.PostCall}},
				apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
					return in, &hook.ServiceError{Service: "g", StatusCode: http.StatusForbidden, Message: "denied"}
				}}
			e := newEnv(t, broken, refuser(guardrail.LoggingOnly, false))
			body, answer := markedCall(ct, true)
			e.gw.reply = answer
			_, _ = e.create(t, ct, body)
			e.flush(t)
			if len(e.rec.failures) != 1 {
				t.Fatalf("%d failures", len(e.rec.failures))
			}
			if logged := everything(t, e.rec.failures...); strings.Contains(strings.ToUpper(logged), strings.ToUpper(marker)) || !strings.Contains(logged, "denied") {
				t.Errorf("logged %s", logged)
			}
		})
	}
}

// What a logging_only guardrail masks of a call is masked in the log of its failed attempt too.
func TestLoggingOnlyMaskOfAFailedAttempt(t *testing.T) {
	t.Parallel()
	for ct, texts := range privateCalls {
		t.Run(string(ct), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, &masker{base: guardrail.Base{Name: "m", Mode: guardrail.Mode{guardrail.LoggingOnly}}})
			var calls int
			e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
				if calls++; calls == 1 {
					return reply(http.StatusInternalServerError, "application/json", `{"error":{"message":"no"}}`)(ctx, req)
				}
				return reply(http.StatusOK, "application/json", fmt.Sprintf(texts[1], private))(ctx, req)
			}
			w, err := e.create(t, ct, fmt.Sprintf(texts[0], private))
			if err != nil || !strings.Contains(w.Body.String(), private) {
				t.Fatalf("the client got %v: %s", err, w.Body)
			}
			e.flush(t)
			if len(e.rec.failures) != 1 {
				t.Fatalf("%d failures", len(e.rec.failures))
			}
			if logged := everything(t, append(e.rec.successes, e.rec.failures...)...); strings.Contains(logged, private) || strings.Contains(logged, callback.Blocked) {
				t.Errorf("logged %s", logged)
			}
		})
	}
}

// crasher is a logging_only guardrail that panics with the text it checks: in its own check, or, when late, once that
// is over, in what the proxy makes of it.
type crasher struct {
	base guardrail.Base
	late bool
}

func (c *crasher) Base() *guardrail.Base { return &c.base }

func (c *crasher) ApplyGuardrail(_ context.Context, in guardrail.Inputs, _ *hook.Request, _ guardrail.InputType) (guardrail.Inputs, error) {
	if !c.late {
		panic(strings.Join(in.Texts, " "))
	}
	return in, lateCrash{}
}

// lateCrash is an error that panics once it is looked into: where the run is recorded, after the check, and never in
// another call.
type lateCrash struct{}

func (lateCrash) Error() string { return "late" }
func (lateCrash) As(any) bool   { panic(marker) }

// crashing are the logging_only guardrails of a call: one that refuses the marker and one that panics, in either order.
func crashing(late, first bool) []guardrail.Guardrail {
	gs := []guardrail.Guardrail{refuser(guardrail.LoggingOnly, false),
		&crasher{base: guardrail.Base{Name: "crasher", Mode: guardrail.Mode{guardrail.LoggingOnly}}, late: late}}
	if first {
		slices.Reverse(gs)
	}
	return gs
}

// eachCrash runs test for every way the guardrails of a call can go, of which refused says whether the one that
// refuses got to do so.
func eachCrash(t *testing.T, name string, test func(t *testing.T, gs []guardrail.Guardrail, late, refused bool)) {
	t.Helper()
	for _, late := range []bool{false, true} {
		for _, first := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/late=%v/first=%v", name, late, first), func(t *testing.T) {
				t.Parallel()
				test(t, crashing(late, first), late, !late || !first)
			})
		}
	}
}

// checkCrashed fails unless events are the logs of calls that say nothing of what was written in them, and, when a
// guardrail refused them, of which one did, which stored holds a row of for each call.
func checkCrashed(t *testing.T, refused bool, stored *blockedTexts, events ...*callback.LogEvent) {
	t.Helper()
	calls := map[string]int{}
	for _, ev := range events {
		for _, info := range ev.Payload.GuardrailInfo {
			if info.GuardrailName == "g" && info.GuardrailStatus == hook.GuardrailIntervened {
				calls[ev.Request.CallID] = 1
			}
		}
	}
	rows := map[string]int{}
	for i, call := range stored.calls {
		rows[call.ID]++
		if !strings.Contains(strings.Join(stored.texts[i].Refused, "\n"), marker) || call.GuardrailName != "g" || call.Mode != "logging_only" {
			t.Errorf("stored %+v %+v", call, stored.texts[i])
		}
	}
	if wrong := !maps.Equal(rows, calls); wrong && refused || !refused && len(rows) > 0 {
		t.Errorf("the rows of each call are %v, want %v", rows, calls)
	}
	if logged := everything(t, events...); strings.Contains(strings.ToUpper(logged), strings.ToUpper(marker)) {
		t.Errorf("logged %s", logged)
	}
	for _, ev := range events {
		if got, _ := json.Marshal(ev.Payload.Messages); string(got) != `[{"content":"`+callback.Blocked+`","role":"user"}]` {
			t.Errorf("messages %s", got)
		}
		if b := ev.Request.Block; b == nil || (b.GuardrailName == "g") != refused {
			t.Errorf("the block is %+v", b)
		}
	}
}

// What a logging_only guardrail refused is in no log when another one panics, before it or after it: that is a failure
// of the other alone. When the check of the log itself fails, the log is that of a refused call.
func TestLoggingOnlyRefusalOutlivesAPanic(t *testing.T) {
	t.Parallel()
	for ct := range markedBodies {
		for _, stream := range []bool{false, true} {
			for _, retried := range []bool{false, true} {
				eachCrash(t, fmt.Sprintf("%s/stream=%v/retried=%v", ct, stream, retried), func(t *testing.T, gs []guardrail.Guardrail, late, refused bool) {
					t.Helper()
					stored := &blockedTexts{}
					e := newStoringEnv(t, stored, gs...)
					body, answer := markedCall(ct, stream)
					var calls int
					e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
						if calls++; retried && calls == 1 {
							return reply(http.StatusInternalServerError, "application/json", `{"error":{"message":"cannot read `+marker+`"}}`)(ctx, req)
						}
						return answer(ctx, req)
					}
					w, err := e.create(t, ct, body)
					if err != nil || !strings.Contains(w.Body.String(), marker) {
						t.Fatalf("the client got %v: %s", err, w.Body)
					}
					e.flush(t)
					if len(e.rec.failures) != map[bool]int{true: 1}[retried] || !retried && len(e.rec.successes) != 1 {
						t.Fatalf("%d successes, %d failures", len(e.rec.successes), len(e.rec.failures))
					}
					checkCrashed(t, refused, stored, append(e.rec.successes, e.rec.failures...)...)
					for _, ev := range e.rec.successes {
						runs := map[string]hook.GuardrailStatus{}
						for _, info := range ev.Payload.GuardrailInfo {
							runs[info.GuardrailName] = info.GuardrailStatus
						}
						if want := map[string]hook.GuardrailStatus{"g": hook.GuardrailIntervened, "crasher": hook.GuardrailFailedToRespond}; !late && !maps.Equal(runs, want) {
							t.Errorf("runs %v", runs)
						}
					}
				})
			}
		}
	}
}

func TestLoggingOnlyPanicOfACacheHit(t *testing.T) {
	t.Parallel()
	for ct := range markedBodies {
		for _, stream := range []bool{false, true} {
			eachCrash(t, fmt.Sprintf("%s/stream=%v", ct, stream), func(t *testing.T, gs []guardrail.Guardrail, _, refused bool) {
				t.Helper()
				stored := &blockedTexts{}
				e := newCacheEnv(t, 0, gs...)
				proxy.WithBlockedTexts(stored)(e.svc)
				body, answer := markedCall(ct, stream)
				e.gw.reply = answer
				e.callAs(t, ct, "/route", "key", body, nil)
				e.store.wait(t, 1)
				e.callAs(t, ct, "/route", "key", body, nil)
				if n := e.upstreamCalls(); n != 1 {
					t.Fatalf("%d upstream calls", n)
				}
				e.flush(t)
				if len(e.rec.successes) != 2 {
					t.Fatalf("%d successes", len(e.rec.successes))
				}
				checkCrashed(t, refused, stored, e.rec.successes...)
			})
		}
	}
}

// A guardrail that panics while the client waits ends the call, whose earlier attempts are logged as those of a refused
// one: what it would have found is not known.
func TestPanicWithholdsTheEarlierAttempts(t *testing.T) {
	t.Parallel()
	for ct := range markedBodies {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%v", ct, stream), func(t *testing.T) {
				t.Parallel()
				stored := &blockedTexts{}
				e := newStoringEnv(t, stored, &crasher{base: guardrail.Base{Name: "crasher", DefaultOn: true, Mode: guardrail.Mode{guardrail.PostCall}}})
				body, answer := markedCall(ct, stream)
				var calls int
				e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
					if calls++; calls == 1 {
						return reply(http.StatusInternalServerError, "application/json", `{"error":{"message":"cannot read `+marker+`"}}`)(ctx, req)
					}
					return answer(ctx, req)
				}
				func() {
					defer func() {
						if recover() == nil {
							t.Error("no panic")
						}
					}()
					_, _ = e.create(t, ct, body)
				}()
				e.flush(t)
				if len(e.rec.failures) != 1 || len(e.rec.successes) != 0 {
					t.Fatalf("%d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
				}
				checkCrashed(t, false, stored, e.rec.failures...)
			})
		}
	}
}

// The call that classifies another is not checked by itself: its log goes by what is found of the other's.
func TestLoggingOnlyPanicOfTheClassifier(t *testing.T) {
	t.Parallel()
	eachCrash(t, "smart", func(t *testing.T, gs []guardrail.Guardrail, _, refused bool) {
		t.Helper()
		stored := &blockedTexts{}
		e := classifiedEnv(t, gs, []proxy.Option{proxy.WithBlockedTexts(stored)})
		if _, err := e.create(t, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"design MARKER-7f3a"}]}`); err != nil {
			t.Fatal(err)
		}
		e.flush(t)
		if len(e.rec.successes) != 2 {
			t.Fatalf("%d successes", len(e.rec.successes))
		}
		checkCrashed(t, refused, stored, e.rec.successes...)
	})
}

// classifiedEnv is the proxy of an auto router "smart", whose classifier is a model of its own, and whose answer has
// the marker.
func classifiedEnv(t *testing.T, gs []guardrail.Guardrail, opts []proxy.Option) *env {
	t.Helper()
	up := &scripted{replies: []scriptedReply{{200, jevComplex}, {200, strings.ReplaceAll(chatAnswer, `"ok"`, `"MARKER-7f3a"`)}}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	ds := append([]llm.Deployment{
		smartRouter(t, map[string]any{"deployment_name": "jev"}),
		{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key", APIBase: "/v1"},
	}, tierGroups()...)
	return systemOneEnvGuarded(t, srv, router.DefaultSettings(), gs, opts, ds...)
}

// brokenBody is an answer that panics once it is closed, after its call is logged.
type brokenBody struct{ io.Reader }

func (brokenBody) Close() error { panic("closed") }

// What a logging_only guardrail refuses of a call is stored too when a panic ends the call after its answer.
func TestLoggingOnlyRefusalIsStoredAfterAPanic(t *testing.T) {
	t.Parallel()
	stored := &blockedTexts{}
	e := newStoringEnv(t, stored, refuser(guardrail.LoggingOnly, false))
	e.gw.reply = func(ctx context.Context, r llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		resp, err := reply(200, "application/json", chatAnswer)(ctx, r)
		resp.Body = brokenBody{resp.Body}
		return resp, err
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("no panic")
			}
		}()
		_, _ = e.create(t, hook.CallTypeCompletion, `{"model":"gpt","messages":[{"role":"user","content":"MARKER-7f3a"}]}`)
	}()
	e.flush(t)
	if len(e.rec.successes) != 1 || len(stored.calls) != 1 {
		t.Fatalf("%d successes, stored %+v", len(e.rec.successes), stored.calls)
	}
	if call := stored.calls[0]; call.GuardrailName != "g" || !strings.Contains(strings.Join(stored.texts[0].Refused, "\n"), marker) {
		t.Errorf("stored %+v %+v", call, stored.texts)
	}
	if logged := everything(t, e.rec.successes...); strings.Contains(logged, marker) {
		t.Errorf("logged %s", logged)
	}
}

// namer gives a call the id a client may choose for it, with the marker in it.
type namer struct{ base guardrail.Base }

const chosenID = "call of " + marker

func (n *namer) Base() *guardrail.Base { return &n.base }

func (n *namer) ApplyGuardrail(_ context.Context, in guardrail.Inputs, req *hook.Request, _ guardrail.InputType) (guardrail.Inputs, error) {
	req.CallID = chosenID
	return in, nil
}

// spendQueue keeps the calls that are published.
type spendQueue struct {
	mu    sync.Mutex
	calls []spend.Call
}

func (q *spendQueue) Publish(_ context.Context, b spend.Batch) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.calls = append(q.calls, b.Calls...)
	return nil
}

func (q *spendQueue) Consume(ctx context.Context, _ func(context.Context, spend.Batch) error) error {
	<-ctx.Done()
	return nil
}

func (q *spendQueue) Close() error { return nil }

// What is counted of a refused or masked call goes to a queue, which must not have what a client wrote in the ids of the
// call and its session, or in place of a setting that has a price, either: also when a logging_only guardrail finds it, once the call is counted.
func TestSpendOfAGuardedCallHasNoTextOfTheClient(t *testing.T) {
	t.Parallel()
	for ct := range map[hook.CallType]bool{hook.CallTypeResponses: true, hook.CallTypeCompletion: true} {
		for _, mode := range []guardrail.EventHook{guardrail.DuringCall, guardrail.PostCall, guardrail.LoggingOnly, "mask", ""} {
			for _, soft := range []bool{false, true} {
				for _, stream := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%s/soft=%v/stream=%v", ct, mode, soft, stream), func(t *testing.T) {
						t.Parallel()
						q := &spendQueue{}
						tracker := spend.NewTracker(spend.NewMemory(), spend.WithQueue(q), spend.WithFlushInterval(time.Hour), spend.WithLogger(slog.New(slog.DiscardHandler)))
						gs := []guardrail.Guardrail{&namer{base: guardrail.Base{Name: "namer", DefaultOn: true, Mode: guardrail.Mode{guardrail.PreCall}}}}
						switch mode {
						case "":
						case "mask":
							gs = append(gs, &masker{base: guardrail.Base{Name: "m", DefaultOn: true, Mode: guardrail.Mode{guardrail.PostCall}}})
						default:
							gs = append(gs, refuser(mode, soft))
						}
						e := newCostEnvWith(t, gs, proxy.WithSpend(tracker, spend.DefaultHeaders()))
						body, answer := markedCall(ct, stream)
						e.gw.reply = answer
						if mode == "mask" {
							texts := privateCalls[ct]
							body, answer = fmt.Sprintf(texts[0], private), reply(http.StatusOK, "application/json", fmt.Sprintf(texts[1], private))
							if stream {
								body, answer = strings.TrimSuffix(body, "}")+`,"stream":true}`, reply(http.StatusOK, "text/event-stream", fmt.Sprintf(texts[2], private))
							}
							e.gw.reply = answer
						}
						body = strings.TrimSuffix(body, "}") + `,"service_tier":"` + encoded + `","web_search_options":{"search_context_size":"` + encoded + `"}}`
						header := costHeader()
						header.Set("X-Litellm-Session-Id", encoded)
						_ = e.call(t.Context(), ct, body, header, httptest.NewRecorder())
						e.flush(t)
						if err := tracker.Close(t.Context()); err != nil {
							t.Fatal(err)
						}
						if len(q.calls) == 0 && (mode == guardrail.DuringCall || mode == "mask" && stream) {
							return // refused before the provider answered, or an answer without its usage
						}
						if len(q.calls) != 1 {
							t.Fatalf("%d calls counted", len(q.calls))
						}
						if id := q.calls[0].ID; (id == chosenID) != (mode == "") {
							t.Errorf("counted as %q", id)
						}
						if session := q.calls[0].Session; (session == encoded) != (mode == "") || session == "" {
							t.Errorf("counted in the session %q", session)
						}
						if record, _ := json.Marshal(q.calls[0].Record); strings.Contains(string(record), encoded) {
							t.Errorf("counted %s", record)
						}
						for _, ev := range append(e.rec.successes, e.rec.failures...) {
							if logged := string(ev.Payload.LiteLLMCallID); logged != q.calls[0].ID {
								t.Errorf("logged as %q, counted as %q", logged, q.calls[0].ID)
							}
							if logged := ev.Request.Headers.Get("X-Litellm-Session-Id"); logged != q.calls[0].Session {
								t.Errorf("logged in the session %q, counted in %q", logged, q.calls[0].Session)
							}
						}
					})
				}
			}
		}
	}
}

// quoter is a guardrail that says what it reads in its findings, and answers with made of it.
func quoter(mode guardrail.EventHook, made func([]string) []string) *finder {
	return &finder{base: guardrail.Base{Name: "q", DefaultOn: true, Mode: guardrail.Mode{mode}}, made: made}
}

type finder struct {
	base guardrail.Base
	made func([]string) []string
}

func (f *finder) Base() *guardrail.Base { return &f.base }

func (f *finder) ApplyGuardrail(ctx context.Context, in guardrail.Inputs, _ *hook.Request, _ guardrail.InputType) (guardrail.Inputs, error) {
	guardrail.Record(ctx, guardrail.Finding{Response: map[string]any{"reason": "it says: " + strings.Join(in.Texts, " and ")}})
	in.Texts = f.made(in.Texts)
	return in, nil
}

// The findings of a guardrail that quote the call are logged without the quote when another refuses the call, also when
// the first masked what it quotes.
func TestQuoteInTheFindingsOfAnotherGuardrailIsNotLogged(t *testing.T) {
	t.Parallel()
	e := newEnv(t, quoter(guardrail.LoggingOnly, func(texts []string) []string {
		out := make([]string, len(texts))
		for i := range out {
			out[i] = "something that is wicked"
		}
		return out
	}), &guard{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{guardrail.LoggingOnly}}, apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
		return in, &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "no"}
	}})
	e.gw.reply = reply(http.StatusOK, "application/json", strings.ReplaceAll(markedAnswers[hook.CallTypeCompletion][0], "out MARKER-7f3a", "an answer of plain words"))
	if _, err := e.create(t, hook.CallTypeCompletion, `{"model":"gpt","messages":[{"role":"user","content":"a request of plain words"}]}`); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	logged := everything(t, e.rec.successes...)
	if strings.Contains(logged, "plain words") || !strings.Contains(logged, "it says: ") {
		t.Errorf("logged %s", logged)
	}
}

// A Messages stream that broke off, of which a guardrail masked the answer, is refused: its log holds neither the
// request nor the answer.
func TestMaskedStreamThatBrokeOffIsLoggedAsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t, &guard{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{guardrail.PostCall}}, apply: upper})
	e.gw.reply = reply(http.StatusOK, "text/event-stream", strings.Replace(anthropicStream, `{"type":"message_stop"}`, `{"type":"ping"}`, 1))
	w, _ := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"a request of plain words"}]}`)
	if !strings.Contains(w.Body.String(), "guardrail_error") {
		t.Fatalf("the client got %s", w.Body)
	}
	e.flush(t)
	events := append(e.rec.successes, e.rec.failures...)
	if len(events) != 1 {
		t.Fatalf("%d events", len(events))
	}
	if logged := everything(t, events...); strings.Contains(logged, "plain words") || strings.Contains(strings.ToLower(logged), "secret") {
		t.Errorf("logged %s", logged)
	}
	if b := events[0].Request.Block; b == nil || b.GuardrailName != "g" || !b.Answer {
		t.Errorf("the block is %+v", b)
	}
}

// What a stream cost that a fallback goes on with is counted while a guardrail may still refuse the call: not in the
// session that the client names, in which it may write a text.
func TestSpendOfAContinuedStreamHasNoTextOfTheClient(t *testing.T) {
	t.Parallel()
	q := &spendQueue{}
	tracker := spend.NewTracker(spend.NewMemory(), spend.WithQueue(q), spend.WithFlushInterval(time.Hour), spend.WithLogger(slog.New(slog.DiscardHandler)))
	namer := &namer{base: guardrail.Base{Name: "namer", DefaultOn: true, Mode: guardrail.Mode{guardrail.PreCall}}}
	e := newCostEnvWith(t, []guardrail.Guardrail{namer, refuser(guardrail.PostCall, false)}, proxy.WithSpend(tracker, spend.DefaultHeaders()),
		proxy.WithTokenCounter(tokens.NewCounter(func(s string) int { return len(s) })))
	e.gw.reply = replies(
		reply(200, "text/event-stream", sseBody(append(append(responsesStart, responsesText...), responsesServerError)...)),
		reply(200, "text/event-stream", markedAnswers[hook.CallTypeResponses][1]),
	)
	header := costHeader()
	header.Set("X-Litellm-Session-Id", encoded)
	_ = e.call(t.Context(), hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["custom"]}`, header, httptest.NewRecorder())
	e.flush(t)
	if err := tracker.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(q.calls) != 2 {
		t.Fatalf("%d calls counted", len(q.calls))
	}
	for _, c := range q.calls {
		if c.Session == encoded || c.Session != q.calls[0].Session || c.ID == chosenID || c.ID != q.calls[0].ID {
			t.Errorf("counted as %q in the session %q", c.ID, c.Session)
		}
	}
}

// A request that a logging_only guardrail masked in a way that cannot be put back is not logged.
func TestLoggingOnlyMaskThatCannotBePutBack(t *testing.T) {
	t.Parallel()
	for ct := range markedBodies {
		for _, goesOn := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/continue=%v", ct, goesOn), func(t *testing.T) {
				t.Parallel()
				g := quoter(guardrail.LoggingOnly, func([]string) []string { return []string{} })
				g.base.LoggingOnlyScope, g.base.LoggingOnlyContinue = "input", goesOn
				e := newEnv(t, g)
				body, answer := markedCall(ct, false)
				e.gw.reply = answer
				if w, err := e.create(t, ct, body); err != nil || !strings.Contains(w.Body.String(), marker) {
					t.Fatalf("the client got %v: %s", err, w.Body)
				}
				e.flush(t)
				if len(e.rec.successes) != 1 {
					t.Fatalf("%d successes", len(e.rec.successes))
				}
				if logged := everything(t, e.rec.successes...); strings.Contains(strings.ToUpper(logged), strings.ToUpper(marker)) {
					t.Errorf("logged %s", logged)
				}
				if b := e.rec.successes[0].Request.Block; b == nil || b.GuardrailName != "q" || b.Answer {
					t.Errorf("the block is %+v", b)
				}
			})
		}
	}
}
