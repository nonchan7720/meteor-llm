package proxy_test

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/complexityrouter"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// jevComplex is TypeSafe's answer that the request is COMPLEX.
const jevComplex = `{"model":"jev-1.14.0","answers":{"tier":{"type":"choice","choice":"COMPLEX","probabilities":{"COMPLEX":0.7,"SIMPLE":0.3},"confidence":0.6}},"usage":{"input_tokens":1000,"output_tokens":3}}`

// chatAnswer is an OpenAI chat completion of the routed model.
const chatAnswer = `{"id":"c1","object":"chat.completion","model":"gpt-big","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`

// smartRouter is an auto_router/complexity_router deployment named smart, with the classifier the
// config names, routing to small, med, big and deep.
func smartRouter(t *testing.T, classifier map[string]any) llm.Deployment {
	t.Helper()
	return smartRouterWith(t, classifier, nil)
}

// smartRouterWith is smartRouter with the other settings of its config.
func smartRouterWith(t *testing.T, classifier, settings map[string]any) llm.Deployment {
	t.Helper()
	raw := map[string]any{
		"classifier_type": "jev", "opensource_classifier_config": classifier, "context_compaction": false,
		"tiers": map[string]any{"SIMPLE": "small", "MEDIUM": "med", "COMPLEX": "big", "REASONING": "deep"},
	}
	maps.Copy(raw, settings)
	if _, err := complexityrouter.ParseConfig(raw, ""); err != nil {
		t.Fatal(err)
	}
	return llm.Deployment{ModelName: "smart", ID: "smart-dep", Provider: llm.ProviderAutoRouter, UpstreamModel: "complexity_router",
		ComplexityRouter: &llm.ComplexityRouter{Config: raw}}
}

func tierGroups() []llm.Deployment {
	limit := 4096
	return []llm.Deployment{
		{ModelName: "small", ID: "small-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-small", APIBase: "/v1"},
		{ModelName: "med", ID: "med-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-med", APIBase: "/v1"},
		{ModelName: "big", ID: "big-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-big", APIBase: "/v1", MaxOutputTokens: &limit},
		{ModelName: "deep", ID: "deep-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-deep", APIBase: "/v1"},
	}
}

// A call to the router's model group is classified by Jev through the deployment the config names,
// and sent to the tier's model group with its output limit; the client is answered as the router,
// and the classifier's call is logged on its own in the call's trace and model group.
func TestAutoRouterThroughADeployment(t *testing.T) {
	t.Parallel()
	up := &scripted{replies: []scriptedReply{{200, jevComplex}, {200, chatAnswer}}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	ds := append([]llm.Deployment{
		smartRouter(t, map[string]any{"deployment_name": "jev"}),
		{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key", APIBase: "/v1"},
	}, tierGroups()...)
	e := systemOneEnv(t, srv, router.DefaultSettings(), ds...)
	w, err := e.create(t, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"design a retry system"}],"max_tokens":100}`)
	if err != nil {
		t.Fatal(err)
	}
	got := up.requests()
	if len(got) != 2 {
		t.Fatalf("upstream got %d requests: %+v", len(got), got)
	}
	if got[0].path != "/v1/systemone" || got[0].body["model"] != "jev-latest" ||
		got[0].body["state"] != "\nClassify this message:\ndesign a retry system" || got[0].body["num_retries"] != nil {
		t.Errorf("classifier got %+v", got[0])
	}
	if got[1].path != "/v1/chat/completions" || got[1].body["model"] != "gpt-big" || got[1].body["max_tokens"] != float64(4096) {
		t.Errorf("routed call got %+v", got[1])
	}
	if resp := decode(t, w.Body.Bytes()); resp["model"] != "smart" {
		t.Errorf("answered as %v", resp["model"])
	}
	for k, want := range map[string]string{"x-litellm-complexity-router-tier": "COMPLEX", "x-litellm-complexity-router-cause": "jev_classifier",
		"x-litellm-classifier-cost": "4.2e-05", "x-litellm-model-id": "big-dep"} {
		if v := w.Header().Get(k); v != want {
			t.Errorf("%s: %q, want %q", k, v, want)
		}
	}
	e.flush(t)
	if len(e.rec.successes) != 2 || len(e.rec.failures) != 0 {
		t.Fatalf("%d successes, %d failures", len(e.rec.successes), len(e.rec.failures))
	}
	classifier, routed := e.rec.successes[0].Payload, e.rec.successes[1].Payload
	if classifier.CallType != "adecisions" || classifier.ModelGroup != "smart" || classifier.Model != "typesafe/jev-latest" ||
		math.Abs(classifier.ResponseCost-4.2e-05) > 1e-12 || classifier.TraceID != routed.TraceID || classifier.ID == routed.ID ||
		classifier.Metadata.RoutingDecision != nil {
		t.Errorf("classifier logged %s group %s model %s cost %v trace %s (call %s)", classifier.CallType, classifier.ModelGroup,
			classifier.Model, classifier.ResponseCost, classifier.TraceID, routed.TraceID)
	}
	rd := routed.Metadata.RoutingDecision
	if routed.ModelGroup != "smart" || routed.Model != "openai/gpt-big" || rd["cause"] != "jev_classifier" || rd["routed_model"] != "big" ||
		rd["classifier_model"] != "typesafe/jev-1.14.0" {
		b, _ := json.Marshal(rd)
		t.Errorf("routed call logged group %s model %s decision %s", routed.ModelGroup, routed.Model, b)
	}
}

// Without a deployment the classifier asks TypeSafe directly, with the config's key; a failed call
// falls back to the heuristic scorer, and is logged as a failure of its own.
func TestAutoRouterDirect(t *testing.T) {
	t.Parallel()
	up := &scripted{replies: []scriptedReply{{200, jevComplex}, {200, chatAnswer}, {500, `{"error":"down"}`}, {200, chatAnswer}}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	ds := append([]llm.Deployment{smartRouter(t, map[string]any{"api_key": "ts-key", "api_base": srv.URL, "circuit_breaker_enabled": false})},
		tierGroups()...)
	e := systemOneEnv(t, srv, router.DefaultSettings(), ds...)
	if _, err := e.create(t, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"design a retry system"}]}`); err != nil {
		t.Fatal(err)
	}
	w, err := e.create(t, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"hi"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	got := up.requests()
	if len(got) != 4 || got[0].path != "/v1/systemone" || got[0].header.Get("Authorization") != "Bearer ts-key" ||
		got[0].body["model"] != "jev-latest" || got[1].body["model"] != "gpt-big" || got[3].body["model"] != "gpt-small" {
		t.Fatalf("upstream got %+v", got)
	}
	if v := w.Header().Get("x-litellm-complexity-router-cause"); v != "heuristic_scorer" {
		t.Errorf("cause %q", v)
	}
	if v := w.Header().Get("x-litellm-complexity-router-score"); v == "" {
		t.Error("no score")
	}
	e.flush(t)
	if len(e.rec.successes) != 3 || len(e.rec.failures) != 1 {
		t.Fatalf("%d successes, %d failures", len(e.rec.successes), len(e.rec.failures))
	}
	rd := e.rec.successes[2].Payload.Metadata.RoutingDecision
	if rd["classifier_failure_reason"] != "classifier_error" || rd["classifier_error_type"] != "HTTPStatusError" {
		b, _ := json.Marshal(rd)
		t.Errorf("decision %s", b)
	}
	if f := e.rec.failures[0].Payload; f.ModelGroup != "smart" || f.CallType != "adecisions" {
		t.Errorf("failure logged %s in %s", f.CallType, f.ModelGroup)
	}
}

// byModel is an upstream that answers each request by the model its body names, and keeps the
// models it was asked for.
type byModel struct {
	mu      sync.Mutex
	asked   []string
	bodies  []map[string]any
	headers []http.Header
	answers map[string]modelAnswer
}

type modelAnswer struct {
	contentType string
	body        string
	// status is the answer's status, 200 when unset
	status int
	// hang holds the answer until the request ends, then reports it on ended
	hang  bool
	ended chan struct{}
}

func (b *byModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	model, _ := body["model"].(string)
	b.mu.Lock()
	b.asked = append(b.asked, model)
	b.bodies = append(b.bodies, body)
	b.headers = append(b.headers, r.Header.Clone())
	a, ok := b.answers[model]
	b.mu.Unlock()
	if !ok {
		http.Error(w, `{"error":{"message":"no such model"}}`, http.StatusNotFound)
		return
	}
	if a.hang {
		select {
		case <-r.Context().Done():
			close(a.ended)
		case <-time.After(10 * time.Second):
		}
		return
	}
	w.Header().Set("Content-Type", cmpOr(a.contentType, "application/json"))
	if a.status != 0 {
		w.WriteHeader(a.status)
	}
	_, _ = w.Write([]byte(a.body))
}

func (b *byModel) requests() ([]string, []map[string]any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.asked...), append([]map[string]any(nil), b.bodies...)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// calls notes the call type of each call its moderation hook checks.
type calls struct {
	mu    sync.Mutex
	types []hook.CallType
}

func (c *calls) Moderation(_ context.Context, req *hook.Request) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.types = append(c.types, req.CallType)
	return nil
}

// The classifier's call runs none of the call's during_call checks: the call it is made for runs
// them, once.
func TestAutoRouterClassifierIsNotModerated(t *testing.T) {
	t.Parallel()
	up := &scripted{replies: []scriptedReply{{200, jevComplex}, {200, chatAnswer}}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	ds := append([]llm.Deployment{
		smartRouter(t, map[string]any{"deployment_name": "jev"}),
		{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key", APIBase: "/v1"},
	}, tierGroups()...)
	e := systemOneEnv(t, srv, router.DefaultSettings(), ds...)
	checked := &calls{}
	e.cbs.Add(checked, callback.EventBoth)
	if _, err := e.create(t, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"design a retry system"}]}`); err != nil {
		t.Fatal(err)
	}
	if got := checked.types; len(got) != 1 || got[0] != hook.CallTypeCompletion {
		t.Errorf("moderation checked %v", got)
	}
}

// A classifier on a LocalJev deployment gives up on its chat call when it times out: the call is
// routed by the heuristic scorer without waiting for the chat call's answer.
func TestAutoRouterLocalJevClassifierTimesOut(t *testing.T) {
	t.Parallel()
	ended := make(chan struct{})
	up := &byModel{answers: map[string]modelAnswer{
		"gpt-4o-mini": {hang: true, ended: ended},
		"gpt-small":   {body: chatAnswer}, "gpt-med": {body: chatAnswer}, "gpt-big": {body: chatAnswer}, "gpt-deep": {body: chatAnswer},
	}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	ds := append([]llm.Deployment{
		smartRouter(t, map[string]any{"deployment_name": "jev-local", "timeout_ms": 100}),
		{ModelName: "gpt-mini", ID: "mini-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o-mini", APIKey: "sk", APIBase: "/v1"},
		{ModelName: "jev-local", ID: "local-dep", Provider: llm.ProviderLocalJev, UpstreamModel: "gpt-mini"},
	}, tierGroups()...)
	e := systemOneEnv(t, srv, router.DefaultSettings(), ds...)
	start := time.Now()
	w, err := e.create(t, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"hi"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the call took %v", d)
	}
	if v := w.Header().Get("x-litellm-complexity-router-cause"); v != "heuristic_scorer" {
		t.Errorf("cause %q", v)
	}
	if asked, _ := up.requests(); !slices.Contains(asked, "gpt-4o-mini") {
		// a loaded machine spent the classifier's time before its chat call reached the provider
		return
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the classifier's chat call was not canceled")
	}
}

// A Responses call that continues a response stays on the deployment holding it when it is routed
// to that deployment's model group, as LiteLLM's router pins it within the group it routes to
// (responses_api_deployment_check).
func TestAutoRouterKeepsThePreviousResponsesDeployment(t *testing.T) {
	t.Parallel()
	answer := `{"id":"resp_2","object":"response","model":"gpt-big-2","status":"completed","output":[],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}`
	up := &byModel{answers: map[string]modelAnswer{"jev-latest": {body: jevComplex}, "gpt-big": {body: answer}, "gpt-big-2": {body: answer}}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	ds := append([]llm.Deployment{
		smartRouter(t, map[string]any{"deployment_name": "jev"}),
		{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key", APIBase: "/v1"},
	}, tierGroups()...)
	ds = append(ds, llm.Deployment{ModelName: "big", ID: "big-dep-2", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-big-2", APIBase: "/v1"})
	settings := router.DefaultSettings()
	settings.ResponsesAffinity = true
	e := systemOneEnv(t, srv, settings, ds...)
	prev := llm.EncodeResponseID("openai", "big-dep-2", "resp_1")
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"smart","input":"design a retry system","previous_response_id":"`+prev+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	asked, bodies := up.requests()
	if len(asked) != 2 || asked[1] != "gpt-big-2" || bodies[1]["previous_response_id"] != "resp_1" {
		t.Errorf("upstream asked for %v: %v", asked, bodies)
	}
	if v := w.Header().Get("x-litellm-model-id"); v != "big-dep-2" {
		t.Errorf("model id %q", v)
	}
}

// The client is answered as the router: in a stream's events and in a response whose format the
// proxy does not translate. With return_raw_model_name the routed model's own name is kept.
func TestAutoRouterAnswersAsItself(t *testing.T) {
	t.Parallel()
	chatStream := "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-big\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\n" +
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-big\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	responsesStream := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"model\":\"gpt-big\",\"status\":\"in_progress\",\"output\":[]}}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"model\":\"gpt-big\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":3,\"output_tokens\":1,\"total_tokens\":4}}}\n\n"
	messagesStream := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-big\",\"content\":[],\"usage\":{\"input_tokens\":3,\"output_tokens\":0}}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	message := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-big","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":1}}`
	for _, tt := range []struct {
		name      string
		ct        hook.CallType
		body      string
		answer    modelAnswer
		raw       bool
		anthropic bool
		want      string
	}{
		{name: "chat/stream", ct: hook.CallTypeCompletion, body: `{"model":"smart","messages":[{"role":"user","content":"design a retry system"}],"stream":true}`,
			answer: modelAnswer{contentType: "text/event-stream", body: chatStream}, want: `"model":"smart"`},
		{name: "responses/stream", ct: hook.CallTypeResponses, body: `{"model":"smart","input":"design a retry system","stream":true}`,
			answer: modelAnswer{contentType: "text/event-stream", body: responsesStream}, want: `"model":"smart"`},
		{name: "messages/stream", ct: hook.CallTypeAnthropicMessages, anthropic: true,
			body:   `{"model":"smart","max_tokens":10,"messages":[{"role":"user","content":"design a retry system"}],"stream":true}`,
			answer: modelAnswer{contentType: "text/event-stream", body: messagesStream}, want: `"model":"smart"`},
		{name: "messages", ct: hook.CallTypeAnthropicMessages, anthropic: true,
			body:   `{"model":"smart","max_tokens":10,"messages":[{"role":"user","content":"design a retry system"}]}`,
			answer: modelAnswer{body: message}, want: `"model":"smart"`},
		{name: "chat/raw", ct: hook.CallTypeCompletion, raw: true, body: `{"model":"smart","messages":[{"role":"user","content":"design a retry system"}]}`,
			answer: modelAnswer{body: chatAnswer}, want: `"model":"gpt-big"`},
		// translated for an OpenAI tier, a raw answer names the model OpenAI answered with, a raw
		// stream the deployment's model, as LiteLLM's translation names them
		{name: "messages/raw", ct: hook.CallTypeAnthropicMessages, raw: true,
			body:   `{"model":"smart","max_tokens":10,"messages":[{"role":"user","content":"design a retry system"}]}`,
			answer: modelAnswer{body: responsesAnswer}, want: `"model":"gpt-4o-2024-08-06"`},
		{name: "messages/raw/stream", ct: hook.CallTypeAnthropicMessages, raw: true,
			body:   `{"model":"smart","max_tokens":10,"messages":[{"role":"user","content":"design a retry system"}],"stream":true}`,
			answer: modelAnswer{contentType: "text/event-stream", body: responsesStream}, want: `"model":"gpt-big"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			upstreamModel := "gpt-big"
			if tt.anthropic {
				upstreamModel = "claude-big"
			}
			up := &byModel{answers: map[string]modelAnswer{"jev-latest": {body: jevComplex}, upstreamModel: tt.answer}}
			srv := httptest.NewServer(up)
			t.Cleanup(srv.Close)
			ds := []llm.Deployment{
				smartRouterWith(t, map[string]any{"deployment_name": "jev"}, map[string]any{"return_raw_model_name": tt.raw}),
				{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key", APIBase: "/v1"},
			}
			for _, d := range tierGroups() {
				if d.ModelName == "big" && tt.anthropic {
					d.Provider, d.UpstreamModel, d.APIBase, d.APIKey = llm.ProviderAnthropic, "claude-big", "", "sk-ant"
				}
				ds = append(ds, d)
			}
			e := systemOneEnv(t, srv, router.DefaultSettings(), ds...)
			w, err := e.create(t, tt.ct, tt.body)
			if err != nil {
				t.Fatal(err)
			}
			got := w.Body.String()
			if !strings.Contains(got, tt.want) || strings.Contains(got, `"model":"`+upstreamModel+`"`) && !tt.raw ||
				strings.Contains(got, `"model":"smart"`) && tt.raw {
				t.Errorf("answered %s, want %s", got, tt.want)
			}
		})
	}
}

// responsesAnswer is OpenAI's Responses answer, naming the model that answered.
const responsesAnswer = `{"id":"resp_1","object":"response","created_at":1,"status":"completed","model":"gpt-4o-2024-08-06",` +
	`"output":[{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"ok","annotations":[]}]}],` +
	`"usage":{"input_tokens":1000,"output_tokens":100,"total_tokens":1100}}`

// A routed call is priced by the model the provider answered with, though the client is answered
// as the router: the tier's deployment names a model no price is known for.
func TestAutoRouterIsPricedByTheAnsweringModel(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		ct   hook.CallType
		body string
		// the price of the usage at gpt-4o's 2.5e-6 an input token and 1e-5 an output one, or at
		// Claude Sonnet 4.5's 3e-6 and 1.5e-5
		want float64
	}{
		{name: "responses", ct: hook.CallTypeResponses, body: `{"model":"smart","input":"design a retry system"}`, want: 0.0035},
		{name: "chat", ct: hook.CallTypeCompletion, body: `{"model":"smart","messages":[{"role":"user","content":"design a retry system"}]}`, want: 2.25e-5},
		{name: "messages", ct: hook.CallTypeAnthropicMessages,
			body: `{"model":"smart","max_tokens":10,"messages":[{"role":"user","content":"design a retry system"}]}`, want: 0.0045},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			answer, upstreamModel := responsesAnswer, "gpt-big"
			switch tt.ct {
			case hook.CallTypeCompletion:
				answer = strings.Replace(chatAnswer, `"model":"gpt-big"`, `"model":"gpt-4o-2024-08-06"`, 1)
			case hook.CallTypeAnthropicMessages:
				// a native Messages call of an Anthropic tier
				answer, upstreamModel = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5-20250929",`+
					`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1000,"output_tokens":100}}`, "claude-big"
			}
			up := &byModel{answers: map[string]modelAnswer{"jev-latest": {body: jevComplex}, upstreamModel: {body: answer}}}
			srv := httptest.NewServer(up)
			t.Cleanup(srv.Close)
			ds := []llm.Deployment{
				smartRouter(t, map[string]any{"deployment_name": "jev"}),
				{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key", APIBase: "/v1"},
			}
			for _, d := range tierGroups() {
				if d.ModelName == "big" && upstreamModel == "claude-big" {
					d.Provider, d.UpstreamModel, d.APIBase, d.APIKey = llm.ProviderAnthropic, "claude-big", "", "sk-ant"
				}
				ds = append(ds, d)
			}
			e := systemOneEnv(t, srv, router.DefaultSettings(), ds...)
			w, err := e.create(t, tt.ct, tt.body)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(w.Body.String(), `"model":"smart"`) {
				t.Errorf("answered %s", w.Body.String())
			}
			e.flush(t)
			if len(e.rec.successes) != 2 {
				t.Fatalf("%d successes", len(e.rec.successes))
			}
			if routed := e.rec.successes[1].Payload; math.Abs(routed.ResponseCost-tt.want) > 1e-12 {
				t.Errorf("routed call cost %v, want %v", routed.ResponseCost, tt.want)
			}
		})
	}
}

// LiteLLM retries none of the attempts on the group the router routed to, however many deployments
// it has and whatever retries the router allows: its failure, with no fallback, answers the call,
// which tells the classifier's cost and none of the routing.
func TestAutoRouterRetriesNotTheTier(t *testing.T) {
	t.Parallel()
	up := &byModel{answers: map[string]modelAnswer{
		"jev-latest": {body: jevComplex},
		"gpt-big":    {status: http.StatusInternalServerError, body: `{"error":{"message":"down"}}`},
	}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	ds := append([]llm.Deployment{
		smartRouter(t, map[string]any{"deployment_name": "jev"}),
		{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key", APIBase: "/v1"},
		{ModelName: "big", ID: "big-dep-2", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-big", APIBase: "/v1"},
	}, tierGroups()...)
	settings := router.DefaultSettings()
	settings.NumRetries = 2
	e := systemOneEnv(t, srv, settings, ds...)
	w, err := e.create(t, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"design a retry system"}]}`)
	if err == nil {
		t.Fatalf("answered %s", w.Body.String())
	}
	up.mu.Lock()
	asked := slices.Clone(up.asked)
	up.mu.Unlock()
	if !slices.Equal(asked, []string{"jev-latest", "gpt-big"}) {
		t.Errorf("asked %v", asked)
	}
	if v := w.Header().Get("x-litellm-complexity-router-tier"); v != "" {
		t.Errorf("tier %q", v)
	}
	if v := w.Header().Get("x-litellm-classifier-cost"); v == "" {
		t.Error("no classifier cost")
	}
}

// The classifier's call sends the deployment's headers alone: LiteLLM forwards none of the
// client's danger-zone headers to it, as it does to a System One call the client makes.
func TestAutoRouterClassifierSendsNoClientHeaders(t *testing.T) {
	t.Parallel()
	up := &byModel{answers: map[string]modelAnswer{
		"jev-latest": {body: jevComplex},
		"gpt-big":    {body: chatAnswer},
	}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	ds := append([]llm.Deployment{
		smartRouter(t, map[string]any{"deployment_name": "jev"}),
		{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key", APIBase: "/v1"},
	}, tierGroups()...)
	e := systemOneEnv(t, srv, router.DefaultSettings(), ds...)
	err := e.svc.Create(context.Background(), proxy.CallInput{
		CallType: hook.CallTypeCompletion, Route: "/route",
		Body:   []byte(`{"model":"smart","messages":[{"role":"user","content":"design a retry system"}]}`),
		Header: http.Header{"Typesafe-Danger-Zone-Long-Context": {"true"}, "Authorization": {"Bearer client-key"}},
		Auth:   hook.UserAPIKeyAuth{APIKeyHash: "h"},
	}, httptest.NewRecorder())
	if err != nil {
		t.Fatal(err)
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	if !slices.Equal(up.asked, []string{"jev-latest", "gpt-big"}) {
		t.Fatalf("asked %v", up.asked)
	}
	if v := up.headers[0].Get("Typesafe-Danger-Zone-Long-Context"); v != "" {
		t.Errorf("the classifier got the client's danger-zone header %q", v)
	}
}

// A stream a fallback serves is named as LiteLLM names a fallback's: by its model group, not as the
// router, each of its chunks alike, the first one too.
func TestAutoRouterStreamOfAFallback(t *testing.T) {
	t.Parallel()
	e, w := fallbackStream(t, 0)
	got := w.Body.String()
	if !strings.Contains(got, "then") || strings.Count(got, `"model":"med"`) != 3 {
		t.Errorf("answered %s", got)
	}
	// a fallback's answer tells only the classifier's cost, and its row no decision
	if v := w.Header().Get("x-litellm-complexity-router-tier"); v != "" {
		t.Errorf("tier %q", v)
	}
	if v := w.Header().Get("x-litellm-classifier-cost"); v == "" {
		t.Error("no classifier cost")
	}
	e.flush(t)
	if len(e.rec.successes) != 2 || len(e.rec.failures) != 1 {
		t.Fatalf("%d successes, %d failures", len(e.rec.successes), len(e.rec.failures))
	}
	if f := e.rec.failures[0].Payload; f.ModelGroup != "smart" || f.Metadata.RoutingDecision == nil {
		t.Errorf("failure logged in %s with decision %v", f.ModelGroup, f.Metadata.RoutingDecision)
	}
	if s := e.rec.successes[1].Payload; s.ModelGroup != "med" || s.Metadata.RoutingDecision != nil {
		t.Errorf("fallback logged in %s with decision %v", s.ModelGroup, s.Metadata.RoutingDecision)
	}
}

// A fallback's stream that a retry could still take over starts the client's before the router
// returns it: its answer tells the router's decision no more than one it returned does.
func TestAutoRouterHeldStreamOfAFallback(t *testing.T) {
	t.Parallel()
	_, w := fallbackStream(t, 1)
	if got := w.Body.String(); !strings.Contains(got, "then") || strings.Count(got, `"model":"med"`) != 3 {
		t.Errorf("answered %s", got)
	}
	for _, k := range []string{"x-litellm-complexity-router-tier", "x-litellm-complexity-router-cause",
		"x-litellm-complexity-router-score", "x-litellm-complexity-router-reasoning-effort"} {
		if v := w.Header().Get(k); v != "" {
			t.Errorf("%s: %q", k, v)
		}
	}
	if v := w.Header().Get("x-litellm-classifier-cost"); v == "" {
		t.Error("no classifier cost")
	}
}

// fallbackStream streams an auto router's call whose tier fails, which its fallback serves, with
// retries retries a group.
func fallbackStream(t *testing.T, retries int) (*env, *httptest.ResponseRecorder) {
	t.Helper()
	medStream := "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-med\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\n" +
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-med\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\" then\"}}]}\n\n" +
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-med\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	up := &byModel{answers: map[string]modelAnswer{
		"jev-latest": {body: jevComplex},
		"gpt-big":    {status: http.StatusInternalServerError, body: `{"error":{"message":"down"}}`},
		"gpt-med":    {contentType: "text/event-stream", body: medStream},
	}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	ds := append([]llm.Deployment{
		smartRouter(t, map[string]any{"deployment_name": "jev"}),
		{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key", APIBase: "/v1"},
	}, tierGroups()...)
	settings := router.DefaultSettings()
	fallbacks, err := router.ParseFallbacks([]any{map[string]any{"big": []any{"med"}}})
	if err != nil {
		t.Fatal(err)
	}
	settings.Fallbacks, settings.NumRetries = fallbacks, retries
	e := systemOneEnv(t, srv, settings, ds...)
	w, err := e.create(t, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"design a retry system"}],"stream":true}`)
	if err != nil {
		t.Fatal(err)
	}
	return e, w
}
