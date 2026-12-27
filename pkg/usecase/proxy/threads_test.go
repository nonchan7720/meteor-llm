package proxy_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// threadCall is a Messages call of the caller, and the status it was answered with: 200, or that of
// its error.
func (e *env) threadCall(t *testing.T, auth hook.UserAPIKeyAuth, fields string) int {
	t.Helper()
	w := httptest.NewRecorder()
	err := e.svc.Create(context.Background(), proxy.CallInput{
		CallType: hook.CallTypeAnthropicMessages, Route: "/v1/messages", Auth: auth, Header: http.Header{},
		Body: []byte(`{"max_tokens":5,"messages":[{"role":"user","content":"hi"}],` + fields + `}`),
	}, w)
	if err == nil {
		return w.Code
	}
	status, message, _, _ := hook.Describe(err)
	if auth.APIKeyHash != "" && strings.Contains(message, auth.APIKeyHash) {
		t.Errorf("the error names the key: %s", message)
	}
	return status
}

const continueMsg1 = `"model":"claude","thread":{"type":"continue","previous_message_id":"msg_1"}`

var (
	alice = hook.UserAPIKeyAuth{APIKeyHash: "hash-alice"}
	bob   = hook.UserAPIKeyAuth{APIKeyHash: "hash-bob"}
)

func threadReply(id string) func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
	return reply(200, "application/json", `{"id":"`+id+`","type":"message","role":"assistant","content":[{"type":"text","text":"secret"}],"usage":{}}`)
}

// TestThreadOwnerRecorded: a message is its caller's once the caller got it, streamed or not, whatever the
// hooks and guardrails before the proxy's own did.
func TestThreadOwnerRecorded(t *testing.T) {
	t.Parallel()
	block := &hook.HTTPError{StatusCode: 400, Detail: "blocked"}
	passthrough := &hook.ModifyResponseError{Message: "no", Model: "claude"}
	stream := reply(200, "text/event-stream", ": hello\n\nevent: ping\ndata: {\"type\":\"ping\"}\n\n"+anthropicStream)
	for _, tt := range []struct {
		name    string
		verdict error
		reply   func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)
		fields  string
		// answered is the status of alice's call, then what her and bob's next calls are answered
		answered, alice, bob int
	}{
		{"answer", nil, threadReply("msg_1"), "", 200, 200, 404},
		{"stream", nil, stream, `"stream":true,`, 200, 200, 404},
		{"answer blocked", block, threadReply("msg_1"), "", 400, 404, 404},
		{"answer replaced", passthrough, threadReply("msg_1"), "", 200, 404, 404},
		{"stream blocked", block, stream, `"stream":true,`, 400, 404, 404},
		{"provider failed", nil, reply(400, "application/json", `{"type":"error","error":{"type":"invalid_request_error","message":"no"}}`), "", 400, 404, 404},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := &guard{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{guardrail.PostCall}},
				apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
					// the thread's first answer alone is judged
					if tt.verdict != nil && strings.Contains(strings.Join(in.Texts, ""), "secret") {
						return in, tt.verdict
					}
					return in, nil
				}}
			e := newEnv(t, g)
			e.gw.reply = tt.reply
			got := e.threadCall(t, alice, tt.fields+`"model":"claude","thread":{"type":"create"}`)
			if got != tt.answered {
				t.Errorf("alice's call: %d", got)
			}
			e.gw.reply = reply(200, "application/json", `{"id":"msg_2","type":"message","content":[],"usage":{}}`)
			if a, b := e.threadCall(t, alice, continueMsg1), e.threadCall(t, bob, continueMsg1); a != tt.alice || b != tt.bob {
				t.Errorf("alice continues: %d, bob %d; want %d, %d", a, b, tt.alice, tt.bob)
			}
		})
	}
}

// TestThreadCheckedAfterGuardrails: LiteLLM's own hooks run after the config's guardrails, on the request
// they left.
func TestThreadCheckedAfterGuardrails(t *testing.T) {
	t.Parallel()
	block := &hook.HTTPError{StatusCode: 418, Detail: "blocked"}
	e := newEnv(t, &guard{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{guardrail.PreCall}},
		apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) { return in, block }})
	if got := e.threadCall(t, alice, continueMsg1); got != 418 {
		t.Errorf("blocked call answered %d", got)
	}
}

// TestThreadIdentity: a caller without a key owns its messages by the end user it names.
func TestThreadIdentity(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = threadReply("msg_1")
	if got := e.threadCall(t, hook.UserAPIKeyAuth{}, `"model":"claude","metadata":{"user_id":"a"},"thread":{"type":"create"}`); got != 200 {
		t.Fatalf("created: %d", got)
	}
	e.gw.reply = threadReply("msg_2")
	for fields, want := range map[string]int{
		`"metadata":{"user_id":"a"},`: 200, `"user":"a",`: 200, `"metadata":{"user_id":"b"},`: 404, "": 404,
	} {
		if got := e.threadCall(t, hook.UserAPIKeyAuth{}, fields+continueMsg1); got != want {
			t.Errorf("%s answered %d, want %d", fields, got, want)
		}
	}
	if got := e.threadCall(t, alice, `"metadata":{"user_id":"a"},`+continueMsg1); got != 404 {
		t.Errorf("a key's call: %d", got)
	}
}

// TestCountTokensThread: a count is of no thread but the caller's own, and nothing is sent for another's.
func TestCountTokensThread(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = threadReply("msg_1")
	if got := e.threadCall(t, alice, `"model":"claude","thread":{"type":"create"}`); got != 200 {
		t.Fatalf("created: %d", got)
	}
	e.gw.reply = reply(200, "application/json", `{"input_tokens":3}`)
	const compareMsg1 = `"model":"claude","diagnostics":{"previous_message_id":"msg_1"}`
	for _, tt := range []struct {
		name   string
		auth   hook.UserAPIKeyAuth
		fields string
		want   int
	}{
		{"own thread", alice, continueMsg1, 200},
		{"another's thread", bob, continueMsg1, 404},
		{"another's thread in extra_body", bob, `"model":"claude","extra_body":{"thread":{"type":"continue","previous_message_id":"msg_1"}}`, 404},
		{"no one's thread", alice, `"model":"claude","thread":{"type":"continue","previous_message_id":"msg_9"}`, 404},
		{"own comparison", alice, compareMsg1, 200},
		{"another's comparison", bob, compareMsg1, 403},
	} {
		sent := len(e.gw.reqs)
		err := e.svc.CountTokens(context.Background(), proxy.CallInput{
			CallType: hook.CallTypeAnthropicCountTokens, Route: "/v1/messages/count_tokens", Auth: tt.auth, Header: http.Header{},
			Body: []byte(`{"messages":[{"role":"user","content":"hi"}],` + tt.fields + `}`),
		}, httptest.NewRecorder())
		status := 200
		if err != nil {
			status, _, _, _ = hook.Describe(err)
		}
		if reached := len(e.gw.reqs) > sent; status != tt.want || reached != (tt.want == 200) {
			t.Errorf("%s: answered %d (%v), sent %v, want %d", tt.name, status, err, reached, tt.want)
		}
	}
}

// TestThreadBetaOnEveryAttempt: the betas a thread was started with go with each attempt at a call that
// continues it, in place of the deployment's extra_headers.
func TestThreadBetaOnEveryAttempt(t *testing.T) {
	t.Parallel()
	e := newEnvOf(t, llm.NewDeployments([]llm.Deployment{
		{ModelName: "claude", ID: "a", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-x", ExtraHeaders: map[string]string{"X-Team": "a", "anthropic-beta": "beta-a"}},
		{ModelName: "claude-b", ID: "b", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-y", ExtraHeaders: map[string]string{"X-Team": "b", "anthropic-beta": "beta-b"}},
	}))
	sent := threadReply("msg_1")
	e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		// what the gateway does: it says which betas it sent
		req.Sent.AnthropicBeta = req.Header.Get("Anthropic-Beta")
		return sent(ctx, req)
	}
	if got := e.threadCall(t, alice, `"model":"claude","thread":{"type":"create"}`); got != 200 {
		t.Fatalf("created: %d", got)
	}
	if req, _ := e.gw.last(t); req.Header.Get("Anthropic-Beta") != "beta-a,message-threads-2026-08-12" || len(req.Deployment.ExtraHeaders) != 1 {
		t.Errorf("created with %v, extra headers %v", req.Header, req.Deployment.ExtraHeaders)
	}
	e.gw.reqs = nil
	e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		if req.Deployment.ID == "a" {
			return nil, errors.New("connection refused")
		}
		return threadReply("msg_2")(ctx, req)
	}
	if got := e.threadCall(t, alice, `"num_retries":0,"fallbacks":["claude-b"],`+continueMsg1); got != 200 {
		t.Fatalf("continued: %d", got)
	}
	var got []string
	for _, r := range e.gw.reqs {
		got = append(got, fmt.Sprint(r.Deployment.ID, " ", r.Header.Get("Anthropic-Beta"), " ", len(r.Deployment.ExtraHeaders)))
	}
	if want := "a beta-a,message-threads-2026-08-12 0|b beta-a,message-threads-2026-08-12 0"; strings.Join(got, "|") != want {
		t.Errorf("sent %q, want %q", got, want)
	}
}

// TestResponsesOpThread: a call on a stored response that names another's thread in its body is refused.
func TestResponsesOpThread(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = reply(200, "application/json", `{"id":"resp_1","object":"response"}`)
	op := func(body string) error {
		return e.svc.ResponsesOp(context.Background(), proxy.OpInput{CallType: hook.CallTypeGetResponses, Method: "GET", Auth: bob,
			ResponseID: llm.EncodeResponseID("openai", "gpt-b-dep", "resp_1"), Header: http.Header{}, Body: []byte(body)}, httptest.NewRecorder())
	}
	if status, _, _, _ := hook.Describe(op(`{` + strings.TrimPrefix(continueMsg1, `"model":"claude",`) + `}`)); status != 404 || len(e.gw.reqs) != 0 {
		t.Errorf("status %d after %d calls", status, len(e.gw.reqs))
	}
	for _, body := range []string{"", "not json", "{}"} {
		if err := op(body); err != nil {
			t.Errorf("%q: %v", body, err)
		}
	}
}
