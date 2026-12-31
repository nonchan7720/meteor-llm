package proxy_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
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
	// held are the models whose server answers once their channel is closed
	held map[string]chan struct{}
	// broken are the models whose lookup panics
	broken map[string]bool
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

// peek is what was sent since the last take, which stays.
func (s *sequence) peek() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got)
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
	if held := s.held[model]; held != nil {
		<-held
	}
	if s.broken[model] {
		panic("lookup of " + model)
	}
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
	return newLookupEnvOf(t, lookupDeployments, settings)
}

func newLookupEnvOf(t *testing.T, deployments *llm.Deployments, settings router.Settings) (*proxy.Proxy, *sequence) {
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
	r, err := router.New(deployments.All(), settings, router.WithRandom(func() float64 { return 0 }), noWait)
	if err != nil {
		t.Fatal(err)
	}
	cbs := callback.NewManager(slog.New(slog.DiscardHandler))
	svc := proxy.New(deployments, gw, nil, cbs, proxy.WithRouter(r),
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
	if _, err := svc.ListedModels(context.Background()); err != nil {
		t.Fatal(err)
	}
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

// A model info server that does not answer holds up the calls of its model, which ask it once between
// them, and no other's.
func TestCallLookupsHeld(t *testing.T) {
	t.Parallel()
	svc, seq := newLookupEnv(t, router.DefaultSettings())
	lookupCall(t, svc, hook.CallTypeCompletion, `{"model":"c-b","messages":[]}`)
	seq.take()
	release := make(chan struct{})
	seq.held = map[string]chan struct{}{"c-mi": release}
	var held sync.WaitGroup
	for range 2 {
		held.Go(func() { lookupCall(t, svc, hook.CallTypeCompletion, `{"model":"c-mi","messages":[]}`) })
	}
	for !slices.Contains(seq.peek(), "ask c-mi") {
		time.Sleep(time.Millisecond)
	}
	others := make(chan struct{})
	go func() {
		defer close(others)
		// a group judged before, one that is not, and one that does not exist
		lookupCall(t, svc, hook.CallTypeCompletion, `{"model":"c-b","messages":[]}`)
		lookupCall(t, svc, hook.CallTypeCompletion, `{"model":"c-lp","messages":[]}`)
		lookupCall(t, svc, hook.CallTypeCompletion, `{"model":"c-a","messages":[]}`)
		lookupCall(t, svc, hook.CallTypeCompletion, `{"model":"c-none","messages":[]}`)
	}()
	select {
	case <-others:
	case <-time.After(10 * time.Second):
		t.Error("calls of other models wait for the lookup of c-mi")
	}
	const call = "call /chat/completions"
	if want := []string{"ask c-mi", call, call, "ask c-lp", "ask c-a", call}; !t.Failed() && !slices.Equal(seq.peek(), want) {
		t.Errorf("while c-mi is held: %v, want %v", seq.peek(), want)
	}
	close(release)
	held.Wait()
	<-others
	got := seq.take()
	if n := len(slices.DeleteFunc(got, func(v string) bool { return v != "ask c-mi" })); n != 1 {
		t.Errorf("asked for c-mi %d times", n)
	}
}

// A call that waits for another's lookup gives up when its client goes away; the lookup goes on, and
// the group is asked no more once it ended.
func TestCallLookupsClientGone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		deployments *llm.Deployments
		body, model string
	}{
		"judged group": {lookupDeployments,
			`{"model":"c-mi","messages":[]}`, "c-mi"},
		"savings baseline": {autoRouterLookupDeployments(),
			`{"model":"smart","messages":[{"role":"user","content":"hi"}]}`, "t-hard"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			svc, seq := newLookupEnvOf(t, tc.deployments, router.DefaultSettings())
			seq.take()
			release := make(chan struct{})
			seq.held = map[string]chan struct{}{tc.model: release}
			call := func(ctx context.Context) {
				_ = svc.Create(ctx, proxy.CallInput{CallType: hook.CallTypeCompletion, Route: "/route", Body: []byte(tc.body), Auth: hook.UserAPIKeyAuth{APIKeyHash: "h"}}, httptest.NewRecorder())
			}
			var first, waiting sync.WaitGroup
			first.Go(func() { call(context.Background()) })
			for !slices.Contains(seq.peek(), "ask "+tc.model) {
				time.Sleep(time.Millisecond)
			}
			ctx, leave := context.WithCancel(t.Context())
			for range 5 {
				waiting.Go(func() { call(ctx) })
			}
			leave()
			gone := make(chan struct{})
			go func() { waiting.Wait(); close(gone) }()
			select {
			case <-gone:
			case <-time.After(10 * time.Second):
				t.Error("calls whose clients went away wait for the lookup")
			}
			close(release)
			first.Wait()
			<-gone
			call(context.Background())
			if n := len(slices.DeleteFunc(seq.take(), func(v string) bool { return v != "ask "+tc.model })); n != 1 {
				t.Errorf("asked for %s %d times", tc.model, n)
			}
		})
	}
}

// A listing that waits for another listing, or for a call's lookup, gives up when its client goes away;
// the lookup goes on, and no listing asks for the model again.
func TestListedModelsClientGone(t *testing.T) {
	t.Parallel()
	list := func(ctx context.Context, svc *proxy.Proxy) error {
		_, err := svc.ListedModels(ctx)
		return err
	}
	for name, first := range map[string]func(*proxy.Proxy) error{
		"behind a listing": func(svc *proxy.Proxy) error { return list(context.Background(), svc) },
		"behind a call": func(svc *proxy.Proxy) error {
			return svc.Create(context.Background(), proxy.CallInput{CallType: hook.CallTypeCompletion, Route: "/route",
				Body: []byte(`{"model":"c-mi","messages":[]}`), Auth: hook.UserAPIKeyAuth{APIKeyHash: "h"}}, httptest.NewRecorder())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			svc, seq := newLookupEnv(t, router.DefaultSettings())
			seq.take()
			release := make(chan struct{})
			seq.held = map[string]chan struct{}{"c-mi": release}
			var holder sync.WaitGroup
			holder.Go(func() {
				if err := first(svc); err != nil {
					t.Error(err)
				}
			})
			for !slices.Contains(seq.peek(), "ask c-mi") {
				time.Sleep(time.Millisecond)
			}
			ctx, leave := context.WithCancel(t.Context())
			gone := make(chan error, 5)
			for range cap(gone) {
				go func() { gone <- list(ctx, svc) }()
			}
			leave()
			timeout := time.After(10 * time.Second)
			for range cap(gone) {
				select {
				case err := <-gone:
					if !errors.Is(err, context.Canceled) {
						t.Errorf("a listing whose client went away: %v", err)
					}
				case <-timeout:
					t.Fatal("a listing whose client went away waits for the lookup")
				}
			}
			close(release)
			holder.Wait()
			if err := list(context.Background(), svc); err != nil {
				t.Error(err)
			}
			if n := len(slices.DeleteFunc(seq.take(), func(v string) bool { return v != "ask c-mi" })); n != 1 {
				t.Errorf("asked for c-mi %d times", n)
			}
		})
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

// autoRouterLookupDeployments are complexity routers (the heuristic scorer, which routes "hi" to
// SIMPLE) and their tiers' groups.
func autoRouterLookupDeployments() *llm.Deployments {
	router := func(name string, tiers map[string]any, order ...string) llm.Deployment {
		raw := map[string]any{"context_compaction": false, "tiers": tiers}
		if order != nil {
			raw["classifier_type"] = "jev"
			raw["opensource_classifier_config"] = map[string]any{"deployment_name": "jev"}
			raw["tier_definitions"] = []any{map[string]any{"name": "A", "description": "easy"}, map[string]any{"name": "B", "description": "hard"}}
			raw["fallback_tier"] = "A"
		}
		return llm.Deployment{ModelName: name, ID: name, Provider: llm.ProviderAutoRouter, UpstreamModel: "complexity_router",
			ComplexityRouter: &llm.ComplexityRouter{Config: raw, TierOrder: order}}
	}
	group := func(name, model string, info map[string]any) llm.Deployment {
		base, _ := info["base_model"].(string)
		return llm.Deployment{ModelName: name, ID: name + "-" + model, Provider: llm.ProviderOpenAI, UpstreamModel: model, ConfiguredModelInfo: info,
			BaseModel: base}
	}
	return llm.NewDeployments([]llm.Deployment{
		router("smart", map[string]any{"SIMPLE": "t-s", "MEDIUM": "t-s", "COMPLEX": "t-s", "REASONING": []any{"t-hard", "t-two"}}),
		router("smart-same", map[string]any{"SIMPLE": "t-plain", "MEDIUM": "t-plain", "COMPLEX": "t-plain", "REASONING": "t-hard"}),
		router("smart-fb", map[string]any{"SIMPLE": "t-fail", "MEDIUM": "t-fail", "COMPLEX": "t-fail", "REASONING": "t-fail"}),
		router("smart-custom", map[string]any{"A": "t-ca", "B": "t-cb"}, "B", "A"),
		router("smart-limit", map[string]any{"SIMPLE": "t-limit", "MEDIUM": "t-limit", "COMPLEX": "t-limit", "REASONING": "t-limit"}),
		{ModelName: "jev", ID: "jev", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest"},
		group("t-s", "gpt-s", map[string]any{"base_model": "ollama/t-s"}),
		group("t-plain", "gpt-plain", nil),
		group("t-hard", "gpt-hard", map[string]any{"base_model": "lemonade/t-hard"}),
		group("t-two", "gpt-two-a", map[string]any{"base_model": "ollama/t-two-a"}),
		{ModelName: "t-two", ID: "t-two-b", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-two-b", ParamsBaseModel: "ollama/t-two-b", BaseModel: "ollama/t-two-b"},
		group("t-fail", "gpt-fail", map[string]any{"base_model": "ollama/t-fail"}),
		group("t-fb", "gpt-fb", map[string]any{"base_model": "ollama/t-fb"}),
		group("t-ca", "gpt-ca", map[string]any{"base_model": "lemonade/t-ca"}),
		group("t-cb", "gpt-cb", map[string]any{"base_model": "ollama/t-cb"}),
		// the output limit is gpt-4o's own: a base model other than an Azure deployment's sets none
		group("t-limit", "gpt-4o", map[string]any{"base_model": "gpt-3.5-turbo"}),
	})
}

// An auto router's first routing decision asks for the base models of its hardest tier (its savings
// baseline), once; the group it routes to is no fallback, and is not judged; a fallback is.
// A panic in the lookups of a router's savings baseline, which run apart from the call that starts them,
// ends neither the process nor the calls that wait for them, nor holds up the next lookup of the model.
func TestCallLookupsBaselinePanics(t *testing.T) {
	t.Parallel()
	svc, seq := newLookupEnvOf(t, autoRouterLookupDeployments(), router.DefaultSettings())
	seq.take()
	seq.broken = map[string]bool{"t-hard": true}
	const call = "call /chat/completions"
	for range 2 {
		lookupCall(t, svc, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"hi"}]}`)
	}
	if got, want := seq.take(), []string{"ask t-hard", call, "ask t-s", call}; !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	seq.broken = nil
	lookupCall(t, svc, hook.CallTypeCompletion, `{"model":"t-hard","messages":[]}`)
	if got, want := seq.take(), []string{"ask t-hard", call}; !slices.Equal(got, want) {
		t.Errorf("after the panic: %v, want %v", got, want)
	}
}

func TestCallLookupsAutoRouter(t *testing.T) {
	t.Parallel()
	deps := autoRouterLookupDeployments()
	seq := &sequence{failing: map[string]bool{}}
	var maxTokens []any
	var mu sync.Mutex
	gw := &gateway{reply: func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		seq.add("call " + req.Deployment.UpstreamModel)
		var body map[string]any
		_ = json.Unmarshal(req.Body, &body)
		mu.Lock()
		maxTokens = append(maxTokens, body["max_tokens"])
		mu.Unlock()
		if req.Deployment.UpstreamModel == "gpt-fail" {
			return reply(500, "application/json", `{"error":{"message":"down"}}`)(ctx, req)
		}
		if req.Deployment.Provider == llm.ProviderTypeSafe {
			return reply(200, "application/json", `{"model":"jev-1.14.0","answers":{"tier":{"type":"choice","choice":"B"}},"usage":{"input_tokens":1,"output_tokens":1}}`)(ctx, req)
		}
		return reply(200, "application/json", `{"id":"c1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`)(ctx, req)
	}}
	settings := router.DefaultSettings()
	settings.NumRetries = 0
	fallbacks, err := router.ParseFallbacks([]any{map[string]any{"t-fail": []any{"t-fb"}}})
	if err != nil {
		t.Fatal(err)
	}
	settings.Fallbacks = fallbacks
	r, err := router.New(deps.All(), settings, router.WithRandom(func() float64 { return 0 }), noWait)
	if err != nil {
		t.Fatal(err)
	}
	svc := proxy.New(deps, gw, nil, callback.NewManager(slog.New(slog.DiscardHandler)), proxy.WithRouter(r),
		proxy.WithModelInfoServers(seq, cost.ServerSettings{OllamaAPIBase: "http://ollama", LemonadeAPIBase: "http://lemonade/api/v1", CacheSize: cost.DefaultCacheSize}))
	seq.take()
	steps := []struct {
		name, model string
		want        []string
	}{
		{"routed", "smart", []string{"ask t-hard", "ask t-two-a", "ask t-two-b", "call gpt-s", "ask t-s"}},
		{"routed-again", "smart", []string{"call gpt-s"}},
		{"same-baseline", "smart-same", []string{"call gpt-plain"}},
		{"fallback", "smart-fb", []string{"ask t-fail", "call gpt-fail", "ask t-fb", "call gpt-fb"}},
		// a custom tier set's baseline is every tier's, in the order of the config's tiers
		{"custom", "smart-custom", []string{"ask t-cb", "ask t-ca", "call gpt-ca"}},
	}
	for _, s := range steps {
		lookupCall(t, svc, hook.CallTypeCompletion, `{"model":"`+s.model+`","messages":[{"role":"user","content":"hi"}]}`)
		if got := seq.take(); !slices.Equal(got, s.want) {
			t.Errorf("%s: %v, want %v", s.name, got, s.want)
		}
	}
	mu.Lock()
	maxTokens = nil
	mu.Unlock()
	lookupCall(t, svc, hook.CallTypeCompletion, `{"model":"smart-limit","messages":[{"role":"user","content":"hi"}]}`)
	if want := []any{float64(16384)}; !slices.Equal(maxTokens, want) {
		t.Errorf("max_tokens %v, want %v", maxTokens, want)
	}
}

// A hit is charged a share of what the provider's answer cost, under the call's own base model, while
// saved_cache_cost is priced as LiteLLM's proxy prices a hit: under model_info.base_model alone.
func TestCacheHitChargedUnderTheCallsBaseModel(t *testing.T) {
	t.Parallel()
	const price = 0.0125 // 1000 input and 1000 output tokens of gpt-4o
	params := llm.Deployment{ParamsBaseModel: "gpt-4o"}
	info := llm.Deployment{ConfiguredModelInfo: map[string]any{"base_model": "gpt-4o"}}
	cases := []struct {
		name  string
		d     llm.Deployment
		share float64
		saved float64
	}{
		{"litellm_params, charged", params, 1, 0},
		{"litellm_params, half", params, 0.5, 0},
		{"litellm_params, free", params, 0, 0},
		{"model_info, charged", info, 1, price},
		{"model_info, free", info, 0, price},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := c.d
			d.ModelName, d.ID, d.Provider, d.UpstreamModel, d.BaseModel = "m", "m", llm.ProviderOpenAI, "my-deploy", "gpt-4o"
			ds := llm.NewDeployments([]llm.Deployment{d})
			rec := &recorder{}
			cbs := callback.NewManager(slog.New(slog.DiscardHandler))
			cbs.Add(rec, callback.EventBoth)
			gw := &gateway{reply: reply(200, "application/json", `{"id":"c1","object":"chat.completion","model":"my-deploy",`+
				`"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],`+
				`"usage":{"prompt_tokens":1000,"completion_tokens":1000,"total_tokens":2000}}`)}
			r, err := router.New(ds.All(), router.DefaultSettings(), noWait)
			if err != nil {
				t.Fatal(err)
			}
			store := &memStore{m: map[string][]byte{}, ttls: map[string]time.Duration{}}
			settings := responsecache.Settings{Mode: responsecache.ModeDefaultOn, CallTypes: responsecache.DefaultCallTypes,
				MaxMessages: responsecache.DefaultMaxMessages, TTL: time.Minute}
			e := &cacheEnv{env: &env{svc: proxy.New(ds, gw, nil, cbs, proxy.WithRouter(r), proxy.WithResponseCache(settings, store, c.share)),
				gw: gw, rec: rec, cbs: cbs}, store: store}
			const body = `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
			e.callAs(t, hook.CallTypeCompletion, "/v1/chat/completions", "k", body, nil)
			store.wait(t, 1)
			e.callAs(t, hook.CallTypeCompletion, "/v1/chat/completions", "k", body, nil)
			if n := e.upstreamCalls(); n != 1 {
				t.Fatalf("upstream calls = %d, want 1", n)
			}
			e.flush(t)
			hit, miss := hitAndMiss(t, rec.successes)
			if miss.ResponseCost != price || hit.ResponseCost != price*c.share || hit.SavedCacheCost != c.saved {
				t.Errorf("miss %v, hit %v, saved %v; want %v, %v, %v", miss.ResponseCost, hit.ResponseCost, hit.SavedCacheCost,
					price, price*c.share, c.saved)
			}
		})
	}
}

// A tier's output limit is the one general_settings.cost_map gives the deployment's model, else the
// model info's.
func TestTierOutputLimitOfTheCostMap(t *testing.T) {
	t.Parallel()
	costs := cost.Default().With(map[string]map[string]any{
		"my-ft":  {"litellm_provider": "openai", "max_output_tokens": json.Number("4096")},
		"gpt-4o": {"input_cost_per_token": json.Number("0.1")},
	})
	for model, want := range map[string]float64{"my-ft": 4096, "gpt-4o": 16384, "gpt-unknown": 100000} {
		t.Run(model, func(t *testing.T) {
			t.Parallel()
			up := &scripted{replies: []scriptedReply{{200, chatAnswer}}}
			srv := httptest.NewServer(up)
			t.Cleanup(srv.Close)
			smart := llm.Deployment{ModelName: "smart", ID: "smart", Provider: llm.ProviderAutoRouter, UpstreamModel: "complexity_router",
				ComplexityRouter: &llm.ComplexityRouter{Config: map[string]any{"classifier_type": "heuristic", "context_compaction": false,
					"tiers": map[string]any{"SIMPLE": "t", "MEDIUM": "t", "COMPLEX": "t", "REASONING": "t"}}}}
			e := systemOneEnvWith(t, srv, router.DefaultSettings(), []proxy.Option{proxy.WithCostMap(costs)}, smart,
				llm.Deployment{ModelName: "t", ID: "t", Provider: llm.ProviderOpenAI, UpstreamModel: model, APIBase: "/v1"})
			if _, err := e.create(t, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"hi"}],"max_tokens":100000}`); err != nil {
				t.Fatal(err)
			}
			if got := up.requests(); len(got) != 1 || got[0].body["max_tokens"] != want {
				t.Errorf("sent %+v, want max_tokens %v", got, want)
			}
		})
	}
}
