package proxy_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// sequence is what the provider and the model info servers were sent, in order: "call <path>",
// "ask <model>".
type sequence struct {
	mu  sync.Mutex
	got []string
	// failing are the models whose server answers 500
	failing map[string]bool
}

func (s *sequence) add(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, v)
}

// take is what was sent since the last take.
func (s *sequence) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.got
	s.got = nil
	return out
}

func (s *sequence) Send(_ context.Context, req cost.ServerRequest) (cost.ServerResponse, error) {
	model := ""
	if strings.HasSuffix(req.URL, "/api/show") {
		var body struct{ Name string }
		_ = json.Unmarshal(req.Body, &body)
		model = body.Name
	} else {
		model = req.URL[strings.LastIndex(req.URL, "/")+1:]
	}
	s.add("ask " + model)
	if s.failing[model] {
		return cost.ServerResponse{StatusCode: http.StatusInternalServerError, Body: []byte(`{}`)}, nil
	}
	return cost.ServerResponse{StatusCode: http.StatusOK, Body: []byte(`{"model_info":{"x.context_length":4096}}`)}, nil
}

var lookupDeployments = llm.NewDeployments([]llm.Deployment{
	{ModelName: "c-mi", ID: "c-mi", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o",
		BaseModel: "ollama/c-mi", ConfiguredModelInfo: map[string]any{"base_model": "ollama/c-mi"}},
	{ModelName: "c-lp", ID: "c-lp", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o",
		BaseModel: "ollama/c-lp", ParamsBaseModel: "ollama/c-lp"},
	{ModelName: "c-both", ID: "c-both", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o",
		BaseModel: "ollama/c-both-mi", ParamsBaseModel: "ollama/c-both-lp", ConfiguredModelInfo: map[string]any{"base_model": "ollama/c-both-mi"}},
	{ModelName: "c-two", ID: "c-two-a", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o",
		ConfiguredModelInfo: map[string]any{"base_model": "ollama/c-two-a"}},
	{ModelName: "c-two", ID: "c-two-b", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o",
		ConfiguredModelInfo: map[string]any{"base_model": "lemonade/c-two-b"}},
	{ModelName: "c-src", ID: "c-src", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-fail",
		ConfiguredModelInfo: map[string]any{"base_model": "ollama/c-src"}},
	{ModelName: "c-dst", ID: "c-dst", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o",
		ConfiguredModelInfo: map[string]any{"base_model": "ollama/c-dst"}},
	{ModelName: "c-custom", ID: "c-custom", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o",
		BaseModel: "ollama/c-custom", ParamsBaseModel: "ollama/c-custom", Prices: map[string]any{"input_cost_per_token": 1e-6}},
	{ModelName: "c-priced", ID: "c-priced", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o",
		BaseModel: "ollama/c-priced", ParamsBaseModel: "ollama/c-priced", PricingProvider: "openai", Prices: map[string]any{"output_cost_per_token": 1e-6}},
	{ModelName: "c-a", ID: "c-a", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", ConfiguredModelInfo: map[string]any{"base_model": "ollama/c-a"}},
	{ModelName: "c-b", ID: "c-b", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", ConfiguredModelInfo: map[string]any{"base_model": "ollama/c-b"}},
	{ModelName: "c-c", ID: "c-c", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", ConfiguredModelInfo: map[string]any{"base_model": "ollama/c-c"}},
	{ModelName: "c-d", ID: "c-d", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", ConfiguredModelInfo: map[string]any{"base_model": "ollama/c-d"}},
})

func newLookupEnv(t *testing.T, settings router.Settings) (*proxy.Proxy, *sequence) {
	t.Helper()
	seq := &sequence{failing: map[string]bool{}}
	gw := &gateway{reply: func(_ context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		seq.add("call " + req.Path)
		if req.Deployment.UpstreamModel == "gpt-fail" {
			return reply(500, "application/json", `{"error":{"message":"down"}}`)(context.Background(), req)
		}
		if strings.Contains(string(req.Body), `"stream":true`) {
			return reply(200, "text/event-stream", "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")(context.Background(), req)
		}
		if req.Path == "/responses" {
			return reply(200, "application/json", `{"id":"resp_1","object":"response","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)(context.Background(), req)
		}
		return reply(200, "application/json", `{"id":"c1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`)(context.Background(), req)
	}}
	r, err := router.New(lookupDeployments.All(), settings, router.WithRandom(func() float64 { return 0 }), noWait)
	if err != nil {
		t.Fatal(err)
	}
	cbs := callback.NewManager(slog.New(slog.DiscardHandler))
	svc := proxy.New(lookupDeployments, gw, nil, cbs, proxy.WithRouter(r),
		proxy.WithModelInfoServers(seq, cost.ServerSettings{OllamaAPIBase: "http://ollama", LemonadeAPIBase: "http://lemonade/api/v1", CacheSize: cost.DefaultCacheSize}))
	return svc, seq
}

func lookupCall(t *testing.T, svc *proxy.Proxy, ct hook.CallType, body string) {
	t.Helper()
	w := httptest.NewRecorder()
	_ = svc.Create(context.Background(), proxy.CallInput{CallType: ct, Route: "/route", Body: []byte(body), Auth: hook.UserAPIKeyAuth{APIKeyHash: "h"}}, w)
}

func TestCallLookups(t *testing.T) {
	t.Parallel()
	settings := router.DefaultSettings()
	settings.NumRetries = 0
	fallbacks, err := router.ParseFallbacks([]any{map[string]any{"c-src": []any{"c-dst"}}})
	if err != nil {
		t.Fatal(err)
	}
	settings.Fallbacks = fallbacks
	svc, seq := newLookupEnv(t, settings)
	// startup asks for the base model of a custom-priced deployment, not under its own provider
	if got := seq.take(); !slices.Equal(got, []string{"ask c-custom"}) {
		t.Errorf("startup %v", got)
	}
	steps := []struct {
		name string
		ct   hook.CallType
		body string
		want []string
	}{
		// the auth judges the group before the call, once
		{"judged", hook.CallTypeCompletion, `{"model":"c-mi","messages":[]}`, []string{"ask c-mi", "call /chat/completions"}},
		{"judged-once", hook.CallTypeCompletion, `{"model":"c-mi","messages":[]}`, []string{"call /chat/completions"}},
		// a chat completion is priced under litellm_params.base_model, once answered
		{"params-base", hook.CallTypeCompletion, `{"model":"c-lp","messages":[]}`, []string{"call /chat/completions", "ask c-lp"}},
		{"params-base-responses", hook.CallTypeResponses, `{"model":"c-lp","input":"hi"}`, []string{"call /responses"}},
		{"both", hook.CallTypeCompletion, `{"model":"c-both","messages":[]}`, []string{"ask c-both-mi", "call /chat/completions", "ask c-both-lp"}},
		{"both-responses", hook.CallTypeResponses, `{"model":"c-both","input":"hi"}`, []string{"call /responses"}},
		{"group", hook.CallTypeCompletion, `{"model":"c-two","messages":[]}`, []string{"ask c-two-a", "ask c-two-b", "call /chat/completions"}},
		// a fallback's group is judged before the call goes to it
		{"fallback", hook.CallTypeCompletion, `{"model":"c-src","messages":[]}`, []string{"ask c-src", "call /chat/completions", "ask c-dst", "call /chat/completions"}},
		// custom prices price the call with no base model
		{"custom", hook.CallTypeCompletion, `{"model":"c-custom","messages":[]}`, []string{"call /chat/completions"}},
		// the auth judges the first model the body names, before the route reads it
		{"refused", hook.CallTypeCompletion, `{"model":"c-a, c-b"}`, []string{"ask c-a"}},
		{"list", hook.CallTypeCompletion, `{"model":["c-b","c-a"],"messages":[]}`, []string{"ask c-b"}},
		{"target", hook.CallTypeCompletion, `{"model":"","target_model_names":"c-c,c-d","messages":[]}`, []string{"ask c-c"}},
		{"unknown", hook.CallTypeCompletion, `{"model":"c-none","messages":[]}`, nil},
		{"unreadable", hook.CallTypeCompletion, `{"model":"c-d"`, nil},
	}
	for _, s := range steps {
		lookupCall(t, svc, s.ct, s.body)
		if got := seq.take(); !slices.Equal(got, s.want) {
			t.Errorf("%s: %v, want %v", s.name, got, s.want)
		}
	}
	// what startup asked is not what the listing finds
	svc.ListedModels()
	if got := seq.take(); !slices.Contains(got, "ask c-custom") {
		t.Errorf("listing %v", got)
	}
}

func TestCallLookupsStream(t *testing.T) {
	t.Parallel()
	svc, seq := newLookupEnv(t, router.DefaultSettings())
	seq.take()
	lookupCall(t, svc, hook.CallTypeCompletion, `{"model":"c-lp","messages":[],"stream":true}`)
	if got := seq.take(); !slices.Equal(got, []string{"call /chat/completions", "ask c-lp"}) {
		t.Errorf("%v", got)
	}
}

func TestCallLookupsRefusedKey(t *testing.T) {
	t.Parallel()
	svc, seq := newLookupEnv(t, router.DefaultSettings())
	seq.take()
	w := httptest.NewRecorder()
	_ = svc.Refuse(context.Background(), proxy.CallInput{CallType: hook.CallTypeCompletion, Route: "/route", Body: []byte(`{"model":"c-mi","messages":[]}`)},
		w, &hook.HTTPError{StatusCode: http.StatusUnauthorized, Detail: "no key"})
	if got := seq.take(); len(got) != 0 {
		t.Errorf("a call whose key did not authenticate asked %v", got)
	}
}
