package proxy_test

import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/complexityrouter"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

// jevComplex is TypeSafe's answer that the request is COMPLEX.
const jevComplex = `{"model":"jev-1.14.0","answers":{"tier":{"type":"choice","choice":"COMPLEX","probabilities":{"COMPLEX":0.7,"SIMPLE":0.3},"confidence":0.6}},"usage":{"input_tokens":1000,"output_tokens":3}}`

// chatAnswer is an OpenAI chat completion of the routed model.
const chatAnswer = `{"id":"c1","object":"chat.completion","model":"gpt-big","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`

// smartRouter is an auto_router/complexity_router deployment named smart, with the classifier the
// config names, routing to small, med, big and deep.
func smartRouter(t *testing.T, classifier map[string]any) llm.Deployment {
	t.Helper()
	raw := map[string]any{
		"classifier_type": "jev", "opensource_classifier_config": classifier, "context_compaction": false,
		"tiers": map[string]any{"SIMPLE": "small", "MEDIUM": "med", "COMPLEX": "big", "REASONING": "deep"},
	}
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
