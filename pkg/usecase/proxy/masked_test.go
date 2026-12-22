package proxy_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// private is what the guardrail masks.
const private = "Zoe-7f3a"

// masker masks private as {NAME}, after wait, and tells what it matched as Bedrock does.
type masker struct {
	base guardrail.Base
	wait time.Duration
}

func (m *masker) Base() *guardrail.Base { return &m.base }

func (m *masker) ApplyGuardrail(ctx context.Context, in guardrail.Inputs, _ *hook.Request, _ guardrail.InputType) (guardrail.Inputs, error) {
	time.Sleep(m.wait)
	out := in
	out.Texts = nil
	for _, text := range in.Texts {
		out.Texts = append(out.Texts, strings.ReplaceAll(text, private, "{NAME}"))
	}
	if strings.Contains(strings.Join(in.Texts, ""), private) {
		guardrail.Record(ctx, guardrail.Finding{Response: map[string]any{"assessments": []any{map[string]any{"sensitiveInformationPolicy": map[string]any{
			"piiEntities": []any{map[string]any{"type": "NAME", "match": private, "action": "ANONYMIZED"}}}}}}})
	}
	return out, nil
}

// privateCalls are, of each API, a request of the text %s and answers with it: a whole one and a stream.
var privateCalls = map[hook.CallType][3]string{
	hook.CallTypeResponses: {
		`{"model":"gpt","input":"I am %s"}`,
		`{"id":"resp_1","object":"response","status":"completed","model":"gpt-4o","output":[{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"hi %s"}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`,
		`data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"hi %[1]s"}` + "\n\n" +
			`data: {"type":"response.completed","response":{"id":"resp_1","object":"response","status":"completed","model":"gpt-4o","output":[{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"hi %[1]s"}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}` + "\n\n",
	},
	hook.CallTypeCompletion: {
		`{"model":"gpt","messages":[{"role":"user","content":"I am %s"}]}`,
		`{"id":"c1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hi %s"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`,
		`data: {"id":"c1","model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"hi %s"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n",
	},
	hook.CallTypeAnthropicMessages: {
		`{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"I am %s"}]}`,
		`{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"hi %s"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":2}}`,
		strings.ReplaceAll(anthropicStream, "secret", "hi %s"),
	},
}

// The variables of a stored prompt are checked as the input is: masked where they are sent from and logged, and
// refused.
func TestPromptVariablesAreGuarded(t *testing.T) {
	t.Parallel()
	for ct, texts := range privateCalls {
		for _, mode := range []guardrail.EventHook{guardrail.PreCall, guardrail.DuringCall, guardrail.LoggingOnly} {
			body := strings.Replace(texts[0], "I am %s", "hi", 1)
			body = strings.TrimSuffix(body, "}") + `,"prompt":{"id":"pmpt_1","variables":{"who":"` + private + `","also":{"type":"input_text","text":"of ` + private + `"}}}}`
			e := newEnv(t, &masker{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{mode}}})
			e.gw.reply = reply(http.StatusOK, "application/json", fmt.Sprintf(texts[1], "you"))
			if _, err := e.create(t, ct, body); err != nil {
				t.Fatal(err)
			}
			if req, _ := e.gw.last(t); mode == guardrail.PreCall && strings.Contains(string(req.Body), private) {
				t.Errorf("%s: sent %s", ct, req.Body)
			}
			e.flush(t)
			ev := e.rec.successes[0]
			if b, err := json.Marshal([]any{ev.Payload, ev.Request}); err != nil || strings.Contains(string(b), private) {
				t.Errorf("%s, %s: logged %s %v", ct, mode, b, err)
			}
			if mode == guardrail.LoggingOnly {
				continue
			}
			e = newEnv(t, &guard{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{mode}}, apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
				if slices.Contains(in.Texts, private) {
					return in, &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "no"}
				}
				return in, nil
			}})
			e.gw.reply = reply(http.StatusOK, "application/json", fmt.Sprintf(texts[1], "you"))
			if w, err := e.create(t, ct, body); err == nil {
				t.Errorf("%s, %s: answered %s", ct, mode, w.Body)
			}
		}
	}
}

// What a guardrail masks is in no log, error or cache, whenever it runs and whatever the provider makes of it;
// nor in the answer, when that is what it checks.
func TestMaskedTextStaysMasked(t *testing.T) {
	t.Parallel()
	for ct, texts := range privateCalls {
		for _, mode := range []guardrail.EventHook{guardrail.PreCall, guardrail.DuringCall, guardrail.PostCall, guardrail.LoggingOnly} {
			for _, stream := range []bool{false, true} {
				for _, outcome := range []string{"answered", "failed", "retried"} {
					if outcome != "answered" && mode != guardrail.PreCall && mode != guardrail.DuringCall {
						continue // it checks no failure
					}
					t.Run(fmt.Sprintf("%s/%s/stream=%v/%s", ct, mode, stream, outcome), func(t *testing.T) {
						t.Parallel()
						e := newCacheEnv(t, 0, &masker{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{mode}}, wait: 20 * time.Millisecond})
						body, answer, contentType := fmt.Sprintf(texts[0], private), texts[1], "application/json"
						if stream {
							body, answer, contentType = strings.TrimSuffix(body, "}")+`,"stream":true}`, texts[2], "text/event-stream"
						}
						failures := map[string]int{"failed": 100, "retried": 1}[outcome]
						e.gw.reply = func(_ context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
							said := "{NAME}"
							if strings.Contains(string(req.Body), private) {
								said = private
							}
							resp := &llm.UpstreamResponse{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {contentType}},
								Body: io.NopCloser(strings.NewReader(fmt.Sprintf(answer, said)))}
							if failures > 0 {
								failures--
								resp.StatusCode, resp.Header = http.StatusInternalServerError, http.Header{"Content-Type": {"application/json"}}
								resp.Body = io.NopCloser(strings.NewReader(`{"error":{"message":"cannot read ` + said + `"}}`))
							}
							return resp, nil
						}
						w := httptest.NewRecorder()
						err := e.svc.Create(t.Context(), proxy.CallInput{CallType: ct, Route: "/route", Header: http.Header{}, Body: []byte(body),
							Auth: hook.UserAPIKeyAuth{APIKeyHash: "k"}}, w)
						if (err != nil) != (outcome == "failed") {
							t.Fatalf("%v: %s", err, w.Body)
						}
						if se := fmt.Sprintf("%+v %#v", err, err); strings.Contains(se, private) {
							t.Errorf("error %s", se)
						}
						if (mode == guardrail.PreCall || mode == guardrail.PostCall) && strings.Contains(w.Body.String(), private) {
							t.Errorf("answered %s", w.Body)
						}
						e.flush(t)
						events := append(e.rec.successes, e.rec.failures...)
						if len(events) == 0 {
							t.Fatal("nothing logged")
						}
						for _, ev := range events {
							b, err := json.Marshal([]any{ev.Payload, ev.Request, ev.Response})
							if err != nil {
								t.Fatal(err)
							}
							if all := fmt.Sprintf("%s %+v", b, ev.Err); strings.Contains(all, private) {
								t.Errorf("logged %s", all)
							} else if outcome == "answered" && !strings.Contains(all, "{NAME}") && !strings.Contains(all, "[REDACTED]") {
								t.Errorf("nothing masked in %s", all)
							}
						}
						for _, kept := range e.store.values() {
							if mode != guardrail.LoggingOnly && strings.Contains(kept, private) {
								t.Errorf("cached %s", kept)
							}
						}
					})
				}
			}
		}
	}
}
