package proxy_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

var (
	aliceKey = hook.UserAPIKeyAuth{APIKeyHash: "alice"}
	bobKey   = hook.UserAPIKeyAuth{APIKeyHash: "bob"}
	adminKey = hook.UserAPIKeyAuth{APIKeyHash: "admin", UserID: "default_user_id", UserRole: hook.RoleProxyAdmin}
	ids      = responseid.New(responseid.Settings{SigningKeys: []string{"sk-master"}})
	routedID = llm.EncodeResponseID("openai", "gpt-dep", "resp_up")
)

const storedReply = `{"id":"resp_up","object":"response","model":"gpt-4o","previous_response_id":"resp_before","output":[{"type":"message","content":[{"type":"output_text","text":"a"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`

type ownedEnv struct{ *env }

func newOwnedEnv(t *testing.T, gs []guardrail.Guardrail, opts ...proxy.Option) *ownedEnv {
	t.Helper()
	e := newEnv(t)
	r, err := router.New(deployments.All(), router.DefaultSettings(), router.WithRandom(func() float64 { return 0 }), noWait)
	if err != nil {
		t.Fatal(err)
	}
	e.svc = proxy.New(deployments, e.gw, gs, e.cbs, append([]proxy.Option{proxy.WithRouter(r), proxy.WithResponseIDSecurity(ids)}, opts...)...)
	e.gw.reply = reply(200, "application/json", storedReply)
	return &ownedEnv{e}
}

func (e *ownedEnv) as(auth hook.UserAPIKeyAuth, body string) (*httptest.ResponseRecorder, error) {
	w := httptest.NewRecorder()
	return w, e.svc.Create(context.Background(), proxy.CallInput{CallType: hook.CallTypeResponses, Route: "/v1/responses", Body: []byte(body), Header: http.Header{}, Auth: auth}, w)
}

func (e *ownedEnv) op(auth hook.UserAPIKeyAuth, ct hook.CallType, id string) (*httptest.ResponseRecorder, error) {
	in := map[hook.CallType]proxy.OpInput{
		hook.CallTypeGetResponses:    {Method: http.MethodGet},
		hook.CallTypeDeleteResponses: {Method: http.MethodDelete},
		hook.CallTypeCancelResponses: {Method: http.MethodPost, Suffix: "/cancel"},
		hook.CallTypeListInputItems:  {Method: http.MethodGet, Suffix: "/input_items"},
	}[ct]
	in.CallType, in.ResponseID, in.Header, in.Auth = ct, id, http.Header{}, auth
	w := httptest.NewRecorder()
	return w, e.svc.ResponsesOp(context.Background(), in, w)
}

func (e *ownedEnv) sent() int {
	e.gw.mu.Lock()
	defer e.gw.mu.Unlock()
	return len(e.gw.reqs)
}

// made is the id auth gets for a response it makes.
func (e *ownedEnv) made(t *testing.T, auth hook.UserAPIKeyAuth) string {
	t.Helper()
	w, err := e.as(auth, `{"model":"gpt","input":"hi"}`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := decode(t, w.Body.Bytes())["id"].(string)
	ownedBy(t, id, auth)
	return id
}

// ownedBy checks id is one of auth's for the response of routedID.
func ownedBy(t *testing.T, id string, auth hook.UserAPIKeyAuth) {
	t.Helper()
	got, err := ids.Authorize(id, auth)
	if err != nil || got.ID != routedID || got.Held == "" {
		t.Errorf("id %q: %+v, %v", id, got, err)
	}
	if auth.UserRole != hook.RoleProxyAdmin {
		if _, err := ids.Authorize(id, hook.UserAPIKeyAuth{APIKeyHash: "eve"}); err == nil {
			t.Errorf("id %q is anyone's", id)
		}
	}
}

func forbidden(t *testing.T, w *httptest.ResponseRecorder, err error) {
	t.Helper()
	if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != http.StatusForbidden {
		t.Errorf("err = %v, want a 403", err)
	}
	if w.Body.Len() != 0 || w.Header().Get("x-litellm-model-id") != "" || w.Header().Get("x-litellm-call-id") == "" {
		t.Errorf("refusal %q %v", w.Body, w.Header())
	}
}

func logged(p *callback.StandardLoggingPayload) string {
	id, _ := p.Response.(map[string]any)["id"].(string)
	return id
}

// The two keys of the report: what one made, the other can neither read, delete, cancel, list nor
// continue, and nothing of it is sent to the provider.
func TestAnotherKeysResponse(t *testing.T) {
	t.Parallel()
	e := newOwnedEnv(t, nil)
	id := e.made(t, aliceKey)
	before := e.sent()
	for _, ct := range []hook.CallType{hook.CallTypeGetResponses, hook.CallTypeDeleteResponses, hook.CallTypeCancelResponses, hook.CallTypeListInputItems} {
		for _, id := range []string{id, routedID, "resp_up"} {
			w, err := e.op(bobKey, ct, id)
			forbidden(t, w, err)
		}
	}
	for _, body := range []string{
		`{"model":"gpt","input":"x","previous_response_id":"` + id + `"}`,
		`{"model":"gpt","input":"x","stream":true,"previous_response_id":"` + routedID + `"}`,
		`{"model":"gpt","input":"x","previous_response_id":"resp_up"}`,
		`{"model":"nope","input":"x","previous_response_id":"` + id + `"}`,
		`{"model":"claude","input":"x","previous_response_id":"` + id + `"}`,
		`{"model":"gpt","input":"x","prompt_cache_options":{"comparison_response_id":"` + id + `"}}`,
		`{"model":"gpt","input":"x","extra_body":{"prompt_cache_options":{"comparison_response_id":"` + id + `"}}}`,
	} {
		w, err := e.as(bobKey, body)
		forbidden(t, w, err)
	}
	if n := e.sent(); n != before {
		t.Errorf("%d refused calls were sent", n-before)
	}
	e.flush(t)
	if len(e.rec.failures) != 19 {
		t.Errorf("%d refusals logged", len(e.rec.failures))
	}
	for _, l := range e.rec.failures {
		if p := l.Payload; p.APIBase != "" || p.ModelParameters["previous_response_id"] != nil {
			t.Errorf("logged %q %v", p.APIBase, p.ModelParameters)
		}
	}
}

func TestOwnResponse(t *testing.T) {
	t.Parallel()
	for _, who := range []hook.UserAPIKeyAuth{aliceKey, adminKey} {
		e := newOwnedEnv(t, nil)
		id := e.made(t, aliceKey)
		for ct, path := range map[hook.CallType]string{
			hook.CallTypeGetResponses: "/responses/resp_up", hook.CallTypeCancelResponses: "/responses/resp_up/cancel",
			hook.CallTypeDeleteResponses: "/responses/resp_up", hook.CallTypeListInputItems: "/responses/resp_up/input_items",
		} {
			w, err := e.op(who, ct, id)
			if err != nil {
				t.Fatal(ct, err)
			}
			if req, _ := e.gw.last(t); req.Path != path {
				t.Errorf("%s sent to %s", ct, req.Path)
			}
			// the client keeps the id it has; a list is not a response
			want := id
			if ct == hook.CallTypeListInputItems {
				want = "resp_up"
			}
			if body := decode(t, w.Body.Bytes()); body["id"] != want || body["previous_response_id"] != "resp_before" {
				t.Errorf("%s answered %v", ct, body)
			}
		}
		w, err := e.as(who, `{"model":"gpt","input":"x","previous_response_id":"`+id+`","prompt_cache_options":{"ttl":"1h","comparison_response_id":"`+id+`"}}`)
		if err != nil {
			t.Fatal(err)
		}
		_, sent := e.gw.last(t)
		if o, _ := sent["prompt_cache_options"].(map[string]any); sent["previous_response_id"] != "resp_up" || o["comparison_response_id"] != "resp_up" || o["ttl"] != "1h" {
			t.Errorf("sent %v", sent)
		}
		next, _ := decode(t, w.Body.Bytes())["id"].(string)
		ownedBy(t, next, who)
		e.flush(t)
		continued := false
		for _, l := range e.rec.successes {
			p := l.Payload
			if _, ok := p.ModelParameters["prompt_cache_options"]; ok {
				t.Errorf("logged %v", p.ModelParameters)
			}
			if p.ModelParameters["previous_response_id"] == "resp_up" {
				// the fake provider answers with the id continued, which the client is given as it holds it
				continued = next == id && logged(p) != id
				ownedBy(t, logged(p), who)
			}
			if p.CallType == string(hook.CallTypeGetResponses) {
				// logged with an id made for the caller, not the one it sent
				ownedBy(t, logged(p), who)
				if logged(p) == id {
					t.Errorf("the read is logged with the client's id")
				}
			}
		}
		if !continued {
			t.Error("the continuation is not logged with an id of its own")
		}
	}
}

// A provider that has no such response is no less healthy: the deployment takes the next calls.
func TestMissingResponseIsNoFailureOfTheDeployment(t *testing.T) {
	t.Parallel()
	e := newOwnedEnv(t, nil)
	id := e.made(t, aliceKey)
	made := e.gw.reply
	for _, ct := range []hook.CallType{hook.CallTypeGetResponses, hook.CallTypeDeleteResponses, hook.CallTypeCancelResponses, hook.CallTypeListInputItems} {
		e.gw.reply = reply(404, "application/json", `{"error":{"message":"Response with id 'resp_up' not found.","type":"invalid_request_error"}}`)
		for range 5 {
			_, err := e.op(aliceKey, ct, id)
			if se, ok := errors.AsType[*hook.ServiceError](err); !ok || se.StatusCode != http.StatusNotFound {
				t.Fatalf("%s: %v", ct, err)
			}
		}
		e.gw.reply = made
		if w, err := e.as(aliceKey, `{"model":"gpt","input":"x"}`); err != nil || w.Header().Get("x-litellm-model-id") != "gpt-dep" {
			t.Errorf("after %s: %v, served by %q", ct, err, w.Header().Get("x-litellm-model-id"))
		}
	}
}

// A deletion addressed by an id that is not encrypted is answered with the provider's.
func TestDeletedID(t *testing.T) {
	t.Parallel()
	e := newOwnedEnv(t, nil)
	w, err := e.op(adminKey, hook.CallTypeDeleteResponses, routedID)
	if err != nil || decode(t, w.Body.Bytes())["id"] != "resp_up" {
		t.Errorf("%v %s", err, w.Body)
	}
	if w, err = e.op(adminKey, hook.CallTypeGetResponses, routedID); err != nil {
		t.Fatal(err)
	}
	id, _ := decode(t, w.Body.Bytes())["id"].(string)
	ownedBy(t, id, adminKey)
}

// laid is a request as the provider reads it: with the fields of its extra_body, if it has one, over its own.
func laid(sent map[string]any) map[string]any {
	extra, _ := sent["extra_body"].(map[string]any)
	sent = maps.Clone(sent)
	delete(sent, "extra_body")
	maps.Copy(sent, extra)
	return sent
}

// The comparison extra_body names is the one authorized, so it is the one sent.
func TestComparisonOfExtraBody(t *testing.T) {
	t.Parallel()
	e := newOwnedEnv(t, nil)
	id := e.made(t, aliceKey)
	if _, err := e.as(aliceKey, `{"model":"gpt","input":"x","prompt_cache_options":{"comparison_response_id":"resp_bobs"},`+
		`"extra_body":{"a":1,"prompt_cache_options":{"comparison_response_id":"`+id+`"}}}`); err != nil {
		t.Fatal(err)
	}
	_, sent := e.gw.last(t)
	o, _ := sent["prompt_cache_options"].(map[string]any)
	if o["comparison_response_id"] != "resp_up" || laid(sent)["a"] == nil {
		t.Errorf("sent %v", sent)
	}
}

// An id in extra_body, or in what a fallback of the client's overrides, is checked as the request's own is, and
// what could hide one is not sent.
func TestIDsLaidOverTheRequest(t *testing.T) {
	t.Parallel()
	e := newOwnedEnv(t, nil)
	mine, theirs := e.made(t, bobKey), e.made(t, aliceKey)
	before := e.sent()
	for _, id := range []string{theirs, routedID, "resp_up"} {
		for _, body := range []string{
			`{"model":"gpt","input":"x","extra_body":{"previous_response_id":"%"}}`,
			`{"model":"gpt","input":"x","stream":true,"previous_response_id":"` + mine + `","extra_body":{"previous_response_id":"%"}}`,
			`{"model":"gpt","input":"x","previous_response_id":"%","extra_body":{"previous_response_id":"` + mine + `"}}`,
			`{"model":"gpt","input":"x","fallbacks":[{"model":"claude","previous_response_id":"%"}]}`,
			`{"model":"gpt","input":"x","fallbacks":[{"gpt":["claude",{"model":"claude","previous_response_id":"%"}]}]}`,
			`{"model":"gpt","input":"x","fallbacks":[{"other":[{"previous_response_id":"%"}]}]}`,
			`{"model":"gpt","input":"x","context_window_fallbacks":[{"*":[{"extra_body":{"previous_response_id":"%"}}]}]}`,
			`{"model":"gpt","input":"x","content_policy_fallbacks":[{"model":"gpt","prompt_cache_options":{"comparison_response_id":"%"}}]}`,
			`{"model":"gpt","input":"x","fallbacks":[{"model":"gpt","extra_body":{"prompt_cache_options":{"comparison_response_id":"%"}}}]}`,
			`{"model":"gpt","input":"x","extra_body":{"conversation":"%"}}`,
			`{"model":"gpt","input":"x","extra_body":{"conversation":{"id":"%"}}}`,
		} {
			_, err := e.as(bobKey, strings.ReplaceAll(body, "%", id))
			if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != http.StatusForbidden {
				t.Errorf("%s: %v, want a 403", body, err)
			}
		}
	}
	if n := e.sent(); n != before {
		t.Errorf("%d refused calls were sent", n-before)
	}

	for body, want := range map[string]string{
		`{"extra_body":{"previous_response_id":"%","a":1}}`:                                                  `{"previous_response_id":"resp_up","a":1}`,
		`{"previous_response_id":"%","extra_body":{"previous_response_id":null}}`:                            `{"previous_response_id":null}`,
		`{"extra_body":{"a":1,"extra_body":{"previous_response_id":"resp_up"}}}`:                             `{"a":1}`,
		`{"extra_body":{"extra_body":"{\"previous_response_id\":\"resp_up\"}"}}`:                             `{}`,
		`{"extra_body":"{\"previous_response_id\":\"resp_up\"}"}`:                                            `{}`,
		`{"extra_body":[["previous_response_id","resp_up"]]}`:                                                `{}`,
		`{"conversation":"conv_1"}`:                                                                          `{}`,
		`{"prompt_cache_options":{"comparison_response_id":"x"},"extra_body":{"prompt_cache_options":null}}`: `{"prompt_cache_options":null}`,
	} {
		if _, err := e.as(bobKey, `{"model":"gpt","input":"x",`+strings.ReplaceAll(body, "%", mine)[1:]); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		_, sent := e.gw.last(t)
		sent = laid(sent)
		delete(sent, "model")
		delete(sent, "input")
		if got, _ := json.Marshal(sent); !sameJSON(t, string(got), want) {
			t.Errorf("%s sent as %s", body, got)
		}
	}
	if _, err := e.as(adminKey, `{"model":"gpt","input":"x","extra_body":{"conversation":"conv_1","previous_response_id":"resp_any"}}`); err != nil {
		t.Errorf("the admin: %v", err)
	}
}

// A fallback goes with the response it names, and brings back nothing extra_body kept from being checked.
func TestFallbackContinuesOwnResponse(t *testing.T) {
	t.Parallel()
	e := newOwnedEnv(t, nil)
	mine := e.made(t, bobKey)
	e.gw.reply = reply(500, "application/json", `{"error":{"message":"down"}}`)
	_, err := e.as(bobKey, `{"model":"gpt","input":"x","num_retries":0,"prompt_cache_options":{"comparison_response_id":"resp_theirs"},`+
		`"extra_body":{"prompt_cache_options":{"ttl":"1h"}},"fallbacks":[{"model":"gpt","previous_response_id":"`+mine+`","extra_body":{"a":1}}]}`)
	if err == nil {
		t.Fatal("no error")
	}
	_, sent := e.gw.last(t)
	if sent["previous_response_id"] != "resp_up" || sent["prompt_cache_options"] != nil {
		t.Errorf("the fallback sent %v", sent)
	}
}

func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	return reflect.DeepEqual(decode(t, []byte(a)), decode(t, []byte(b)))
}

var idInEvent = regexp.MustCompile(`"response":\{"id":"([^"]+)"`)

func TestStreamsCarryOneID(t *testing.T) {
	t.Parallel()
	e := newOwnedEnv(t, nil)
	stream := reply(200, "text/event-stream", sseBody(
		`{"type":"response.created","response":{"id":"resp_up","status":"in_progress","output":[]}}`,
		`{"type":"response.output_text.delta","item_id":"msg_1","delta":"hi"}`,
		`{"type":"response.completed","response":{"id":"resp_up","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	))
	one := func(w *httptest.ResponseRecorder, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		found := idInEvent.FindAllStringSubmatch(w.Body.String(), -1)
		if len(found) != 2 || found[0][1] != found[1][1] || !strings.Contains(w.Body.String(), "output_text.delta") {
			t.Fatalf("stream %s", w.Body)
		}
		ownedBy(t, found[0][1], aliceKey)
		return found[0][1]
	}
	e.gw.reply = stream
	id := one(e.as(aliceKey, `{"model":"gpt","input":"x","stream":true}`))
	if read := one(e.op(aliceKey, hook.CallTypeGetResponses, id)); read != id {
		t.Errorf("read as %q, not the id addressed", read)
	}
	e.flush(t)
	if len(e.rec.successes) != 2 {
		t.Fatalf("%d calls logged", len(e.rec.successes))
	}
	for _, l := range e.rec.successes {
		ownedBy(t, logged(l.Payload), aliceKey)
		// the read is logged without the usage, which is the create's
		made := l.Payload.CallType == string(hook.CallTypeResponses)
		if want := map[bool]int{true: 2}[made]; l.Payload.TotalTokens != want {
			t.Errorf("%s logged %d tokens", l.Payload.CallType, l.Payload.TotalTokens)
		}
		if made != (logged(l.Payload) == id) {
			t.Errorf("%s is logged with %q", l.Payload.CallType, logged(l.Payload))
		}
	}
}

// A cached answer is anyone's whose call it answers, with an id of the caller's own.
func TestCacheHitsAreTheCallers(t *testing.T) {
	t.Parallel()
	store := &memStore{m: map[string][]byte{}, ttls: map[string]time.Duration{}}
	settings := responsecache.Settings{Mode: responsecache.ModeDefaultOn, CallTypes: responsecache.DefaultCallTypes,
		MaxMessages: responsecache.DefaultMaxMessages, TTL: 30 * time.Second}
	e := newOwnedEnv(t, nil, proxy.WithResponseCache(settings, store, 0))
	first := e.made(t, aliceKey)
	store.wait(t, 1)
	for _, v := range store.m {
		if s := string(v); !strings.Contains(s, routedID) || strings.Contains(s, first) {
			t.Errorf("stored %s", s)
		}
	}
	if id := e.made(t, aliceKey); id == first || e.sent() != 1 {
		t.Errorf("hit with id %q after %d calls", id, e.sent())
	}
	// the entry continues nothing for another key
	w, err := e.as(bobKey, `{"model":"gpt","input":"hi","previous_response_id":"`+first+`"}`)
	forbidden(t, w, err)
}

// Guardrails see the id the client sent, and one that blocks the call answers before the check.
func TestResponseIDsAreCheckedAfterGuardrails(t *testing.T) {
	t.Parallel()
	block := &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "blocked"}
	g := &guard{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{guardrail.PreCall}},
		apply: func(guardrail.Inputs, guardrail.InputType) (guardrail.Inputs, error) {
			return guardrail.Inputs{}, block
		}}
	e := newOwnedEnv(t, []guardrail.Guardrail{g})
	if _, err := e.as(bobKey, `{"model":"gpt","input":"x","previous_response_id":"resp_up"}`); !errors.Is(err, block) {
		t.Errorf("err = %v", err)
	}
}

// A background response's reads are charged once, whichever id each is answered with.
func TestBackgroundReadsWithOwnersAreChargedOnce(t *testing.T) {
	t.Parallel()
	e := newCostEnvPricing(t, nil, cost.DefaultPricer(), proxy.WithResponseIDSecurity(ids))
	body, _ := json.Marshal(map[string]any{"id": "resp_up", "object": "response", "model": "gpt-4o", "status": "completed", "background": true,
		"output": []any{}, "usage": map[string]any{"input_tokens": 1000, "output_tokens": 100, "total_tokens": 1100}})
	e.gw.reply = reply(200, "application/json", string(body))
	for range 2 {
		in := proxy.OpInput{CallType: hook.CallTypeGetResponses, Method: http.MethodGet, ResponseID: routedID, Header: costHeader(), Auth: adminKey}
		if err := e.svc.ResponsesOp(t.Context(), in, httptest.NewRecorder()); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.spent(t, projectA); !near(got, 0.0035) {
		t.Errorf("spent %v, want 0.0035 once", got)
	}
}

// A background response whose stream was cut goes on at the provider: the first read that finds it finished charges
// it, whole, and the cut nothing. A fallback that took the stream over is charged on its own.
func TestBackgroundStreamCutIsChargedWhenRead(t *testing.T) {
	t.Parallel()
	background := func(s string) string {
		return strings.ReplaceAll(s, `"object":"response"`, `"object":"response","background":true`)
	}
	cutStream := background(sseBody(append(append(responsesStart, responsesText...), responsesServerError)...))
	for name, tc := range map[string]struct {
		next     func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)
		answered bool
	}{
		"with an id":    {reply(200, "text/event-stream", background(responsesBackup)), true},
		"without an id": {reply(200, "text/event-stream", strings.ReplaceAll(responsesBackup, `"id":"resp_b",`, "")), true},
		"refused":       {reply(400, "application/json", `{"error":{"message":"no"}}`), false},
		"cut at once":   {reply(200, "text/event-stream", sseBody(responsesServerError)), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newCostEnvPricing(t, nil, cost.DefaultPricer(), proxy.WithResponseIDSecurity(ids), proxy.WithTokenCounter(tokens.NewCounter(func(s string) int { return len(s) })))
			e.gw.reply = replies(reply(200, "text/event-stream", cutStream), tc.next)
			body := `{"model":"gpt","input":"hi","background":true,"stream":true,"num_retries":0,"fallbacks":["custom"]}`
			in := proxy.CallInput{CallType: hook.CallTypeResponses, Route: "/v1/responses", Body: []byte(body), Header: costHeader(), Auth: aliceKey}
			w := httptest.NewRecorder()
			if err := e.svc.Create(t.Context(), in, w); err != nil {
				t.Fatal(err)
			}
			e.flush(t)
			before := e.spent(t, projectA)
			if (before > 0) != tc.answered {
				t.Errorf("the stream is charged %v", before)
			}
			for _, f := range e.rec.failures {
				if p := f.Payload; p.TotalTokens != 0 || p.CostBreakdown == nil || p.CostBreakdown.TotalCost != 0 {
					t.Errorf("a cut stream logged with %d tokens and %+v", p.TotalTokens, p.CostBreakdown)
				}
			}
			created, _ := events(t, w.Body.String())[0]["response"].(map[string]any)
			id, _ := created["id"].(string)
			for _, read := range []string{`"status":"in_progress","usage":null`,
				`"status":"completed","usage":{"input_tokens":1000,"output_tokens":100,"total_tokens":1100}`,
				`"status":"completed","usage":{"input_tokens":1000,"output_tokens":100,"total_tokens":1100}`} {
				e.gw.reply = reply(200, "application/json", `{"id":"resp_a","object":"response","model":"gpt-4o","background":true,"output":[],`+read+`}`)
				op := proxy.OpInput{CallType: hook.CallTypeGetResponses, Method: http.MethodGet, ResponseID: id, Header: costHeader(), Auth: aliceKey}
				if err := e.svc.ResponsesOp(t.Context(), op, httptest.NewRecorder()); err != nil {
					t.Fatal(err)
				}
			}
			e.flush(t)
			if got := e.spent(t, projectA); !near(got-before, 0.0035) {
				t.Errorf("spent %v, and %v once read, want 0.0035 more", before, got)
			}
		})
	}
}

// A background response at work is not charged, whatever usage it reports: the first read that finds it finished
// charges it whole.
func TestBackgroundResponseIsChargedOnceFinished(t *testing.T) {
	t.Parallel()
	const zeros, part, whole = `{"input_tokens":0,"output_tokens":0,"total_tokens":0}`,
		`{"input_tokens":1000,"output_tokens":10,"total_tokens":1010}`, `{"input_tokens":1000,"output_tokens":100,"total_tokens":1100}`
	for _, last := range []string{"completed", "failed", "cancelled", "incomplete"} {
		t.Run(last, func(t *testing.T) {
			t.Parallel()
			e := newCostEnvPricing(t, nil, cost.DefaultPricer(), proxy.WithResponseIDSecurity(ids))
			answer := func(status, usage string) {
				e.gw.reply = reply(200, "application/json", fmt.Sprintf(`{"id":"resp_a","object":"response","model":"gpt-4o","background":true,"output":[],"status":%q,"usage":%s}`, status, usage))
			}
			answer("queued", zeros)
			w := httptest.NewRecorder()
			if err := e.svc.Create(t.Context(), proxy.CallInput{CallType: hook.CallTypeResponses, Route: "/v1/responses",
				Body: []byte(`{"model":"gpt","input":"hi","background":true}`), Header: costHeader(), Auth: aliceKey}, w); err != nil {
				t.Fatal(err)
			}
			var created struct{ ID string }
			if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
				t.Fatal(err)
			}
			for _, read := range []struct {
				status, usage string
				cost, spent   float64
			}{
				{"queued", zeros, 0, 0}, {"in_progress", "null", 0, 0}, {"in_progress", part, 0, 0}, {"unheard_of", whole, 0, 0},
				{last, whole, 0.0035, 0.0035}, {last, whole, 0.0035, 0.0035},
			} {
				answer(read.status, read.usage)
				op := proxy.OpInput{CallType: hook.CallTypeGetResponses, Method: http.MethodGet, ResponseID: created.ID, Header: costHeader(), Auth: aliceKey}
				if err := e.svc.ResponsesOp(t.Context(), op, httptest.NewRecorder()); err != nil {
					t.Fatal(err)
				}
				e.flush(t)
				if p := e.rec.successes[len(e.rec.successes)-1].Payload; !near(p.ResponseCost, read.cost) || (p.CostBreakdown != nil) != (read.cost > 0) {
					t.Errorf("a read %s logged at %v with %+v", read.status, p.ResponseCost, p.CostBreakdown)
				}
				if got := e.spent(t, projectA); !near(got, read.spent) {
					t.Errorf("spent %v once read %s, want %v", got, read.status, read.spent)
				}
			}
		})
	}
}

// The id of a response is one segment of the path of the provider's API: one that would be more, and reach another
// API of the provider's with the deployment's key, is refused, as it was sent or in an id of the router's.
func TestResponseIDsStayInTheirPath(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"../files/file-abc", "..", ".", "a/b", `a\b`, "a?b=c", "a#b", "a%2Fb", "a\nb", "a\x00b", "a\x7fb"} {
		for _, sent := range []string{id, llm.EncodeResponseID("openai", "gpt-dep", id)} {
			for _, ct := range []hook.CallType{hook.CallTypeGetResponses, hook.CallTypeDeleteResponses, hook.CallTypeCancelResponses, hook.CallTypeListInputItems} {
				e := newOwnedEnv(t, nil)
				_, err := e.op(adminKey, ct, sent)
				if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != http.StatusBadRequest || !strings.Contains(err.Error(), "is not the id") || e.sent() != 0 {
					t.Errorf("%s of %q (%q): err = %v after %d calls", ct, sent, id, err, e.sent())
				}
			}
		}
	}
	e := newOwnedEnv(t, nil)
	if _, err := e.op(adminKey, hook.CallTypeGetResponses, llm.EncodeResponseID("openai", "gpt-dep", "resp_a..b-c==")); err != nil || e.sent() != 1 {
		t.Errorf("err = %v after %d calls", err, e.sent())
	}
}

const (
	storedCreated   = "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"created_at\":1,\"model\":\"gpt-4o\",\"background\":true,\"status\":\"in_progress\",\"output\":[]}}\n\n"
	storedCompleted = "event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":1,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"model\":\"gpt-4o\",\"background\":true,\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":1000,\"output_tokens\":100,\"total_tokens\":1100}}}\n\n"
	storedFailed    = "event: response.failed\ndata: {\"type\":\"response.failed\",\"sequence_number\":1,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"model\":\"gpt-4o\",\"background\":true,\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"boom\"},\"output\":[]}}\n\n"
	storedError     = "event: error\ndata: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"boom\",\"sequence_number\":0}\n\n"
)

// failingReader fails every read with err.
type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

// streams answers with the events of stream, and then fails with broken, if any.
func streams(stream string, broken error) func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
	return func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		var body io.Reader = strings.NewReader(stream)
		if broken != nil {
			body = io.MultiReader(body, failingReader{broken})
		}
		return &llm.UpstreamResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(body)}, nil
	}
}

func storedStream(header http.Header) proxy.OpInput {
	return proxy.OpInput{CallType: hook.CallTypeGetResponses, Method: http.MethodGet, Query: "stream=true",
		ResponseID: llm.EncodeResponseID("openai", "gpt-dep", "resp_1"), Header: header}
}

// How the stream of a stored response ends is logged, and one that breaks off is ended for the client.
func TestStoredStreamEnds(t *testing.T) {
	t.Parallel()
	reset := &llm.ReadError{Kind: llm.ReadFailed, Err: errors.New("connection reset")}
	late := &llm.ReadError{Kind: llm.ReadTimeout, Err: context.DeadlineExceeded}
	for _, tt := range []struct {
		name, stream string
		broken       error
		class, code  string
		// closed is the code of the response.failed the proxy ends the stream with
		closed string
	}{
		{name: "completed", stream: storedCreated + storedCompleted},
		{name: "broken once completed", stream: storedCreated + storedCompleted, broken: reset},
		{name: "from its end on"},
		{name: "failed", stream: storedCreated + storedFailed, class: "InternalServerError", code: "server_error"},
		{name: "error", stream: storedError, class: "MidStreamFallbackError", code: "500"},
		{name: "cut", stream: storedCreated, class: "APIConnectionError", code: "500", closed: "server_error"},
		{name: "broken", stream: storedCreated, broken: reset, class: "ReadError", closed: "server_error"},
		{name: "timed out", stream: storedCreated, broken: late, class: "ReadTimeout", closed: "request_timeout"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.gw.reply = streams(tt.stream, tt.broken)
			w := httptest.NewRecorder()
			if err := e.svc.ResponsesOp(t.Context(), storedStream(http.Header{}), w); err != nil {
				t.Fatal(err)
			}
			out := w.Body.String()
			if got := strings.Contains(out, "event: response.failed") && !strings.Contains(out, "boom"); got != (tt.closed != "") {
				t.Fatalf("answered %s", out)
			}
			if tt.closed != "" {
				for _, want := range []string{`"sequence_number":1`, `"created_at":1`, `"model":"gpt-4o"`, `"code":"` + tt.closed + `"`} {
					if !strings.Contains(out, want) {
						t.Errorf("ended without %s: %s", want, out)
					}
				}
			}
			if strings.Contains(out, `"resp_1"`) {
				t.Errorf("the provider's id is shown: %s", out)
			}
			e.flush(t)
			if tt.class == "" {
				if len(e.rec.failures) != 0 || len(e.rec.successes) != 1 {
					t.Errorf("%d failures and %d successes logged", len(e.rec.failures), len(e.rec.successes))
				}
				return
			}
			if len(e.rec.failures) != 1 || len(e.rec.successes) != 0 {
				t.Fatalf("%d failures and %d successes logged", len(e.rec.failures), len(e.rec.successes))
			}
			if ei := e.rec.failures[0].Payload.ErrorInformation; ei.ErrorClass != tt.class || ei.ErrorCode != tt.code {
				t.Errorf("logged %s %s, want %s %s", ei.ErrorClass, ei.ErrorCode, tt.class, tt.code)
			}
		})
	}
}

// leaving is a client that is gone once it was sent an event with gone in it.
type leaving struct {
	*httptest.ResponseRecorder
	gone string
}

func (l leaving) Write(b []byte) (int, error) {
	if strings.Contains(string(b), l.gone) {
		return 0, errors.New("broken pipe")
	}
	return l.ResponseRecorder.Write(b)
}

// A finished background response is charged by the stream that tells it finished, however that ends, and once.
func TestStoredStreamIsChargedOnceFinished(t *testing.T) {
	t.Parallel()
	reset := errors.New("connection reset")
	for name, tt := range map[string]struct {
		stream string
		broken error
		gone   string
		want   float64
	}{
		"read to its end":                   {storedCreated + storedCompleted, nil, "none", 0.0035},
		"the client leaves at the end":      {storedCreated + storedCompleted, nil, "response.completed", 0.0035},
		"the provider breaks off after it":  {storedCreated + storedCompleted, reset, "none", 0.0035},
		"the client leaves before the end":  {storedCreated + storedCompleted, nil, "response.created", 0},
		"the provider breaks off before it": {storedCreated, reset, "none", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newCostEnvPricing(t, nil, cost.DefaultPricer())
			e.gw.reply = streams(tt.stream, tt.broken)
			if err := e.svc.ResponsesOp(t.Context(), storedStream(costHeader()), leaving{httptest.NewRecorder(), tt.gone}); err != nil {
				t.Fatal(err)
			}
			if got := e.spent(t, projectA); !near(got, tt.want) {
				t.Errorf("spent %v, want %v", got, tt.want)
			}
			// the next read charges what no one has, and nothing twice
			e.gw.reply = streams(storedCreated+storedCompleted, nil)
			if err := e.svc.ResponsesOp(t.Context(), storedStream(costHeader()), httptest.NewRecorder()); err != nil {
				t.Fatal(err)
			}
			if got := e.spent(t, projectA); !near(got, 0.0035) {
				t.Errorf("spent %v with the next read, want 0.0035", got)
			}
		})
	}
}

// A response asked for as a stream is waited for as a stream is.
func TestStoredStreamIsSentAsOne(t *testing.T) {
	t.Parallel()
	for query, want := range map[string]bool{"stream=true": true, "stream=True&starting_after=1": true, "stream=false": false, "": false, "include=a": false} {
		e := newEnv(t)
		e.gw.reply = streams(storedCreated+storedCompleted, nil)
		in := storedStream(http.Header{})
		in.Query = query
		if err := e.svc.ResponsesOp(t.Context(), in, httptest.NewRecorder()); err != nil {
			t.Fatal(err)
		}
		if req, _ := e.gw.last(t); req.Stream != want {
			t.Errorf("?%s: sent as a stream: %v", query, req.Stream)
		}
	}
}
