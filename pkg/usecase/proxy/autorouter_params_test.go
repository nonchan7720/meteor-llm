package proxy_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

// The log of a fallback has the model parameters the hop sets over the request's, and nothing else it
// sets: a hop may carry credentials, which LiteLLM logs none of either.
func TestFallbackParamsLoggedWithoutCredentials(t *testing.T) {
	t.Parallel()
	for ct, limit := range map[hook.CallType]string{hook.CallTypeCompletion: "max_tokens", hook.CallTypeResponses: "max_output_tokens"} {
		t.Run(string(ct), func(t *testing.T) {
			t.Parallel()
			answer := chatAnswer
			input := `"messages":[{"role":"user","content":"hi"}]`
			if ct == hook.CallTypeResponses {
				input = `"input":"hi"`
				answer = `{"id":"r1","object":"response","status":"completed","model":"gpt-med","output":[]}`
			}
			up := &byModel{answers: map[string]modelAnswer{
				"gpt-big": {status: http.StatusInternalServerError, body: `{"error":{"message":"down"}}`},
				"gpt-med": {body: answer},
			}}
			srv := httptest.NewServer(up)
			t.Cleanup(srv.Close)
			settings := router.DefaultSettings()
			settings.NumRetries = 0
			fallbacks, err := router.ParseFallbacks([]any{map[string]any{"big": []any{map[string]any{
				"model": "med", "temperature": json.Number("0.7"), "api_key": "SECRET-1", "aws_secret_access_key": "SECRET-2",
				"client_secret": "SECRET-3", "extra_headers": map[string]any{"Authorization": "SECRET-4"},
				"tools":   []any{map[string]any{"type": "mcp", "headers": map[string]any{"Authorization": "SECRET-5"}}},
				"timeout": json.Number("30"), "unknown": "SECRET-6",
			}}}})
			if err != nil {
				t.Fatal(err)
			}
			settings.Fallbacks = fallbacks
			e := systemOneEnv(t, srv, settings, tierGroups()...)
			if _, err := e.create(t, ct, `{"model":"big",`+input+`,"`+limit+`":20}`); err != nil {
				t.Fatal(err)
			}
			e.flush(t)
			if len(e.rec.successes) != 1 {
				t.Fatalf("%d successes", len(e.rec.successes))
			}
			ev := e.rec.successes[0]
			if v := ev.Payload.ModelParameters["temperature"]; v != json.Number("0.7") {
				t.Errorf("logged temperature %v", v)
			}
			if _, ok := ev.Payload.ModelParameters["timeout"]; ok {
				t.Error("logged the hop's timeout")
			}
			for name, v := range map[string]any{"payload": ev.Payload, "request": ev.Request.Body} {
				if b, err := json.Marshal(v); err != nil || strings.Contains(string(b), "SECRET") {
					t.Errorf("the %s has a credential (%v): %s", name, err, b)
				}
			}
		})
	}
}

// pinnedEnv is a proxy whose auto router smart, without a classifier, routes to big with an output
// limit of 4096, a temperature and a reasoning effort. big falls back as fallbacks say; next is a
// router too, which routes to med with a top_p.
func pinnedEnv(t *testing.T, up http.Handler, fallbacks []any) *env {
	t.Helper()
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	routed := func(name, group string, params, settings map[string]any) llm.Deployment {
		tier := []any{map[string]any{"model_name": group, "litellm_params": params}}
		raw := map[string]any{"context_compaction": false,
			"tiers": map[string]any{"SIMPLE": tier, "MEDIUM": tier, "COMPLEX": tier, "REASONING": tier}}
		maps.Copy(raw, settings)
		return llm.Deployment{ModelName: name, ID: name + "-dep", Provider: llm.ProviderAutoRouter, UpstreamModel: "complexity_router",
			ComplexityRouter: &llm.ComplexityRouter{Config: raw}}
	}
	ds := append([]llm.Deployment{
		routed("smart", "big", map[string]any{"temperature": 0.3, "reasoning_effort": "low"}, nil),
		routed("next", "med", map[string]any{"top_p": 0.5}, map[string]any{"max_tokens_from_tier_model": false}),
	}, tierGroups()...)
	settings := router.DefaultSettings()
	settings.NumRetries = 0
	list, err := router.ParseFallbacks(fallbacks)
	if err != nil {
		t.Fatal(err)
	}
	settings.Fallbacks = list
	return systemOneEnv(t, srv, settings, ds...)
}

// downThen fails the tier's group and answers for the others.
func downThen(contentType, body string) *byModel {
	return &byModel{answers: map[string]modelAnswer{
		"gpt-big":   {status: http.StatusInternalServerError, body: `{"error":{"message":"down"}}`},
		"gpt-small": {contentType: contentType, body: body},
		"gpt-med":   {contentType: contentType, body: body},
	}}
}

// sent is the body of the nth request, less its messages.
func sent(up *byModel, n int) string {
	up.mu.Lock()
	defer up.mu.Unlock()
	body := maps.Clone(up.bodies[n])
	for _, k := range []string{"messages", "input"} {
		delete(body, k)
	}
	b, _ := json.Marshal(body)
	return string(b)
}

// A fallback of a routed call gets the client's own output limits back, as whole numbers, and none
// when it set none; the rest of what the tier pinned or removed stays.
func TestFallbackGetsTheClientsLimits(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, fields, tier, fallback string }{
		{"one", `"max_tokens":20`,
			`{"max_tokens":4096,"model":"gpt-big","reasoning_effort":"low","temperature":0.3}`,
			`{"max_tokens":20,"model":"gpt-small","reasoning_effort":"low","temperature":0.3}`},
		{"several", `"max_tokens":20,"max_completion_tokens":30.9,"temperature":0.9`,
			`{"max_tokens":4096,"model":"gpt-big","reasoning_effort":"low","temperature":0.3}`,
			`{"max_completion_tokens":30,"max_tokens":20,"model":"gpt-small","reasoning_effort":"low","temperature":0.3}`},
		{"none", `"thinking":{"type":"enabled","budget_tokens":2000},"output_config":{"effort":"high"},"reasoning_effort":"high"`,
			`{"max_tokens":4096,"model":"gpt-big","reasoning_effort":"low","temperature":0.3}`,
			`{"model":"gpt-small","reasoning_effort":"low","temperature":0.3}`},
		{"no-limit", `"max_tokens":null,"max_completion_tokens":"-1"`,
			`{"max_tokens":4096,"model":"gpt-big","reasoning_effort":"low","temperature":0.3}`,
			`{"model":"gpt-small","reasoning_effort":"low","temperature":0.3}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			up := downThen("", chatAnswer)
			e := pinnedEnv(t, up, []any{map[string]any{"big": []any{"small"}}})
			if _, err := e.create(t, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"hi"}],`+tt.fields+`}`); err != nil {
				t.Fatal(err)
			}
			if got := sent(up, 0); got != tt.tier {
				t.Errorf("the tier got %s", got)
			}
			if got := sent(up, 1); got != tt.fallback {
				t.Errorf("the fallback got %s", got)
			}
			e.flush(t)
			for i, p := range []map[string]any{e.rec.failures[0].Payload.ModelParameters, e.rec.successes[0].Payload.ModelParameters} {
				b, _ := json.Marshal(p["max_tokens"])
				if want := `"max_tokens":` + string(b); p["max_tokens"] != nil && !strings.Contains(sent(up, i), want) {
					t.Errorf("attempt %d logged %s", i, want)
				}
			}
		})
	}
}

// A fallback after a stream that failed once it was opened keeps the tier's limit, as LiteLLM's: its
// pre-routing hook does not run again. A Chat Completions stream that failed before its first event
// is an attempt that failed.
func TestFallbackOfAFailedStreamKeepsTheTiersLimit(t *testing.T) {
	t.Parallel()
	const failed = "data: {\"error\":{\"message\":\"boom\",\"type\":\"server_error\",\"code\":500}}\n\n"
	const first = "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-big\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"}}]}\n\n"
	const whole = "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-small\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	for name, tt := range map[string]struct{ stream, limit string }{
		"before-its-first-event": {failed, `"max_tokens":20,`},
		"after-its-first-event":  {first + failed, `"max_tokens":4096,`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			up := downThen("text/event-stream", whole)
			up.answers["gpt-big"] = modelAnswer{contentType: "text/event-stream", body: tt.stream}
			e := pinnedEnv(t, up, []any{map[string]any{"big": []any{"small"}}})
			w, err := e.create(t, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"stream":true}`)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(w.Body.String(), "ok") {
				t.Fatalf("answered %s", w.Body.String())
			}
			if got := sent(up, 1); !strings.Contains(got, tt.limit) {
				t.Errorf("the fallback got %s", got)
			}
		})
	}
}

// A fallback that is an auto router routes the call again, from the client's limits and over what the
// first tier pinned; its headers, decision and name are the answer's.
func TestFallbackToAnAutoRouter(t *testing.T) {
	t.Parallel()
	up := downThen("", chatAnswer)
	e := pinnedEnv(t, up, []any{map[string]any{"big": []any{"next"}}})
	w, err := e.create(t, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"hi"}],"max_tokens":20}`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sent(up, 1), `{"max_tokens":20,"model":"gpt-med","reasoning_effort":"low","temperature":0.3,"top_p":0.5}`; got != want {
		t.Errorf("the second router's tier got %s", got)
	}
	if v := w.Header().Get("x-litellm-complexity-router-tier"); v == "" {
		t.Error("no tier")
	}
	if v := w.Header().Get("x-litellm-complexity-router-reasoning-effort"); v != "" {
		t.Errorf("the first router's effort %q", v)
	}
	e.flush(t)
	p := e.rec.successes[0].Payload
	if d, _ := json.Marshal(p.Metadata.RoutingDecision); p.ModelGroup != "next" || !strings.Contains(string(d), `"next"`) {
		t.Errorf("logged in %s with decision %s", p.ModelGroup, d)
	}
}

// The classifier's call of a fallback that is an auto router is told by the deployment of the group
// asked for, whose metadata LiteLLM's carries, and its cost is not in the headers, which tell the
// first routing's.
func TestClassifierOfAFallback(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		classifier   map[string]any
		answer       scriptedReply
		model, named string
	}{
		"deployment": {map[string]any{"deployment_name": "jev"}, scriptedReply{200, jevComplex}, "openai/gpt-small", "typesafe/jev-latest"},
		"failed":     {map[string]any{"deployment_name": "jev"}, scriptedReply{500, `{"error":{"message":"down"}}`}, "openai/gpt-small", "openai/gpt-small"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			up := &scripted{replies: []scriptedReply{{500, `{"error":{"message":"down"}}`}, tt.answer, {200, chatAnswer}}}
			srv := httptest.NewServer(up)
			t.Cleanup(srv.Close)
			settings := router.DefaultSettings()
			settings.NumRetries = 0
			list, err := router.ParseFallbacks([]any{map[string]any{"small": []any{"smart"}}})
			if err != nil {
				t.Fatal(err)
			}
			settings.Fallbacks = list
			e := systemOneEnv(t, srv, settings, append([]llm.Deployment{smartRouter(t, tt.classifier),
				{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key", APIBase: "/v1"},
			}, tierGroups()...)...)
			w, err := e.create(t, hook.CallTypeCompletion, `{"model":"small","messages":[{"role":"user","content":"design a retry system"}]}`)
			if err != nil {
				t.Fatal(err)
			}
			if v := w.Header().Get("x-litellm-classifier-cost"); v != "" {
				t.Errorf("the classifier's cost %q", v)
			}
			if v := w.Header().Get("x-litellm-complexity-router-tier"); v == "" {
				t.Error("no tier")
			}
			e.flush(t)
			for _, ev := range slices.Concat(e.rec.failures, e.rec.successes) {
				if p := ev.Payload; p.CallType == "adecisions" {
					if p.Model != tt.model || p.ModelGroup != "small" || p.ModelID != "small-dep" || string(p.HiddenParams.LiteLLMModelName) != tt.named {
						t.Errorf("logged %s (%s) in %s, named %s", p.Model, p.ModelID, p.ModelGroup, p.HiddenParams.LiteLLMModelName)
					}
					return
				}
			}
			t.Error("the classifier's call is not logged")
		})
	}
}

// The reasoning effort of a tier is left out when no OpenAI deployment of its group takes it, and sent to the
// others in the form of the API called.
func TestTierEffortTheGroupTakes(t *testing.T) {
	t.Parallel()
	levels := map[string]any{"reasoning_effort_levels": []any{"low"}}
	allowed := []any{"reasoning_effort"}
	for _, tt := range []struct {
		name string
		d    llm.Deployment
		tier map[string]any
		// chat and other are the effort sent in Chat Completions, and in the Responses and Messages APIs;
		// refused is whether the latter refuse it
		chat, other any
		refused     bool
	}{
		{"none", llm.Deployment{UpstreamModel: "gpt-4o"}, nil, nil, nil, false},
		{"taken", llm.Deployment{UpstreamModel: "gpt-5"}, nil, "low", "low", false},
		{"unknown model", llm.Deployment{UpstreamModel: "gpt-big"}, nil, "low", nil, true},
		{"not listed", llm.Deployment{UpstreamModel: "chat-latest"}, nil, nil, nil, false},
		{"base model takes it", llm.Deployment{UpstreamModel: "gpt-4o", BaseModel: "gpt-5"}, nil, nil, nil, false},
		{"base model does not list it", llm.Deployment{UpstreamModel: "gpt-5", BaseModel: "gpt-5-pro"}, nil, "low", "low", false},
		{"levels", llm.Deployment{UpstreamModel: "gpt-4o", Info: levels}, nil, nil, nil, false},
		{"allowed", llm.Deployment{UpstreamModel: "gpt-4o", AllowedOpenAIParams: allowed}, nil, "low", nil, true},
		{"allowed by the tier", llm.Deployment{UpstreamModel: "gpt-4o"}, map[string]any{"allowed_openai_params": allowed}, "low", nil, true},
	} {
		for _, ct := range []hook.CallType{hook.CallTypeCompletion, hook.CallTypeResponses, hook.CallTypeAnthropicMessages} {
			t.Run(tt.name+"/"+string(ct), func(t *testing.T) {
				t.Parallel()
				params := map[string]any{"reasoning_effort": "low"}
				maps.Copy(params, tt.tier)
				tier := []any{map[string]any{"model_name": "big", "litellm_params": params}}
				tt.d.ModelName, tt.d.ID, tt.d.Provider, tt.d.APIBase = "big", "big-dep", llm.ProviderOpenAI, "https://provider.example/v1"
				e := newEnvOf(t, llm.NewDeployments([]llm.Deployment{tt.d, {ModelName: "smart", ID: "smart-dep", Provider: llm.ProviderAutoRouter,
					UpstreamModel: "complexity_router", ComplexityRouter: &llm.ComplexityRouter{Config: map[string]any{"context_compaction": false,
						"tiers": map[string]any{"SIMPLE": tier, "MEDIUM": tier, "COMPLEX": tier, "REASONING": tier}}}}}))
				var sent map[string]any
				e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
					if err := json.Unmarshal(req.Body, &sent); err != nil {
						t.Error(err)
					}
					if req.Path == llm.OpenAIChatPath {
						req.Path = llm.AzureChatPath // it answers alike
					}
					return translatedReply(ctx, req)
				}
				_, err := e.create(t, ct, `{"model":"smart","num_retries":0,"max_tokens":20,"input":"hi","messages":[{"role":"user","content":"hi"}]}`)
				if ct == hook.CallTypeCompletion {
					if err != nil || sent["reasoning_effort"] != tt.chat {
						t.Errorf("sent %v (%v), want %v", sent, err, tt.chat)
					}
					return
				}
				if (err != nil) != tt.refused {
					t.Fatalf("error %v", err)
				}
				reasoning, _ := sent["reasoning"].(map[string]any)
				if reasoning["effort"] != tt.other {
					t.Errorf("sent %v, want %v", sent, tt.other)
				}
			})
		}
	}
}

// A fallback's routing that failed too is not told in the failure's headers.
func TestFailedFallbackRouterTellsNothing(t *testing.T) {
	t.Parallel()
	up := &byModel{answers: map[string]modelAnswer{
		"gpt-small": {status: http.StatusInternalServerError, body: `{"error":{"message":"down"}}`},
		"gpt-med":   {status: http.StatusInternalServerError, body: `{"error":{"message":"down"}}`},
	}}
	e := pinnedEnv(t, up, []any{map[string]any{"small": []any{"next"}}})
	w, err := e.create(t, hook.CallTypeCompletion, `{"model":"small","messages":[{"role":"user","content":"hi"}],"max_tokens":20}`)
	if err == nil {
		t.Fatal("no error")
	}
	if got, _ := up.requests(); len(got) != 2 {
		t.Errorf("upstream got %v", got)
	}
	for k := range w.Header() {
		if strings.Contains(strings.ToLower(k), "complexity-router") {
			t.Errorf("the failure tells %s", k)
		}
	}
}

// Once a stream was opened, the answer keeps the headers of its routing, a failure's too, and an
// auto router among its fallbacks refuses the call: no provider gets it and nothing is logged for it.
func TestRouterRefusesAFailedStream(t *testing.T) {
	t.Parallel()
	up := downThen("", chatAnswer)
	up.answers["gpt-big"] = modelAnswer{contentType: "text/event-stream",
		body: "data: {\"error\":{\"message\":\"boom\",\"type\":\"server_error\",\"code\":500}}\n\n"}
	e := pinnedEnv(t, up, []any{map[string]any{"big": []any{"next"}}})
	w, _ := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"smart","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"stream":true,"drop_params":true}`)
	if got, _ := up.requests(); len(got) != 1 {
		t.Errorf("upstream got %v", got)
	}
	if v := w.Header().Get("x-litellm-complexity-router-tier"); v == "" {
		t.Error("the answer does not tell the routing")
	}
	if v := w.Header().Get("x-litellm-attempted-fallbacks"); v != "0" {
		t.Errorf("attempted fallbacks %q", v)
	}
	e.flush(t)
	if len(e.rec.failures) != 1 || e.rec.failures[0].Payload.ModelGroup != "smart" {
		t.Errorf("logged %d failures", len(e.rec.failures))
	}
}

// A chat stream that fails on its first event is an attempt that failed, whatever may take over: the
// tier's chain goes on, and with none left the client gets the error in place of a stream.
func TestChatStreamFailsOnItsFirstEvent(t *testing.T) {
	t.Parallel()
	const failed = "data: {\"error\":{\"message\":\"boom\",\"type\":\"server_error\",\"code\":500}}\n\n"
	const whole = "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-med\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	for name, tt := range map[string]struct {
		chain []any
		sent  int
		fails bool
	}{
		"the chain goes on": {[]any{"small", "next"}, 3, false},
		"none left":         {[]any{"small"}, 2, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			up := downThen("text/event-stream", whole)
			up.answers["gpt-small"] = modelAnswer{contentType: "text/event-stream", body: failed}
			e := pinnedEnv(t, up, []any{map[string]any{"big": tt.chain}})
			w, err := e.create(t, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"stream":true}`)
			if (err != nil) != tt.fails || strings.Contains(w.Body.String(), "ok") == tt.fails {
				t.Errorf("answered %q (%v)", w.Body.String(), err)
			}
			if !tt.fails && !strings.Contains(w.Body.String(), `"model":"next"`) {
				t.Errorf("the stream names another than the fallback that served it: %q", w.Body.String())
			}
			if got, _ := up.requests(); len(got) != tt.sent {
				t.Errorf("upstream got %v", got)
			}
		})
	}
}
