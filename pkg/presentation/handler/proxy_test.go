package handler_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/handler"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

type fakeGateway struct {
	status int
	ctype  string
	body   string
	last   llm.UpstreamRequest
}

func (g *fakeGateway) Send(_ context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
	g.last = req
	return &llm.UpstreamResponse{StatusCode: g.status, Header: http.Header{"Content-Type": {g.ctype}}, Body: io.NopCloser(strings.NewReader(g.body))}, nil
}

func newProxy(t *testing.T, gw *fakeGateway) http.Handler {
	t.Helper()
	deps := llm.NewDeployments([]llm.Deployment{
		{ModelName: "gpt", ID: "gpt", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", APIKey: "key"},
		{ModelName: "claude", ID: "claude", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-x", APIKey: "key"},
	})
	// a failure is retried at once: the test waits for no backoff
	r, err := router.New(deps.All(), router.DefaultSettings(),
		router.WithClock(time.Now, func(context.Context, time.Duration) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	handler.NewLLMProxy(auth.New([]string{"sk-1"}, nil), proxy.New(deps, gw, nil, callback.NewManager(slog.New(slog.DiscardHandler)), proxy.WithRouter(r))).Register(mux)
	return mux
}

func do(h http.Handler, method, path, key, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if key != "" {
		r.Header.Set("x-api-key", key)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestProxyRoutes(t *testing.T) {
	t.Parallel()
	gw := &fakeGateway{status: 200, ctype: "application/json", body: `{"id":"resp_1"}`}
	h := newProxy(t, gw)
	for _, path := range []string{"/v1/responses", "/responses"} {
		w := do(h, "POST", path, "sk-1", `{"model":"gpt","input":"hi"}`)
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != 200 || body["id"] != llm.EncodeResponseID("openai", "gpt", "resp_1") {
			t.Errorf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	gw.body = `{"id":"msg_1","type":"message","content":[]}`
	if w := do(h, "POST", "/v1/messages", "sk-1", `{"model":"claude","messages":[]}`); w.Code != 200 || gw.last.Path != "/v1/messages" {
		t.Errorf("messages: %d %s", w.Code, w.Body.String())
	}
	gw.body = `{"input_tokens":3}`
	if w := do(h, "POST", "/v1/messages/count_tokens", "sk-1", `{"model":"claude","messages":[]}`); w.Code != 200 || w.Body.String() != `{"input_tokens":3}` {
		t.Errorf("count_tokens: %d %s", w.Code, w.Body.String())
	}
	gw.body = `{"id":"resp_1","deleted":true}`
	if w := do(h, "DELETE", "/v1/responses/resp_1", "sk-1", ""); w.Code != 200 || gw.last.Method != "DELETE" || gw.last.Path != "/responses/resp_1" {
		t.Errorf("delete: %d %s %+v", w.Code, w.Body.String(), gw.last)
	}
	if w := do(h, "POST", "/v1/responses/resp_1/cancel", "sk-1", ""); w.Code != 200 || gw.last.Path != "/responses/resp_1/cancel" {
		t.Errorf("cancel: %d %+v", w.Code, gw.last)
	}
	w := do(h, "GET", "/v1/models", "sk-1", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"id":"claude"`) {
		t.Errorf("models: %d %s", w.Code, w.Body.String())
	}
}

func TestProxyErrorEnvelopes(t *testing.T) {
	t.Parallel()
	h := newProxy(t, &fakeGateway{status: 200, ctype: "application/json", body: `{}`})
	w := do(h, "POST", "/v1/messages", "bad", `{"model":"claude"}`)
	if w.Code != 401 || !strings.HasPrefix(w.Body.String(), `{"error":{"message":"Authentication Error`) || !strings.Contains(w.Body.String(), `"type":"error"`) {
		t.Errorf("anthropic 401: %d %s", w.Code, w.Body.String())
	}
	w = do(h, "POST", "/v1/responses", "", `{"model":"gpt"}`)
	if w.Code != 401 || !strings.Contains(w.Body.String(), `"type":"auth_error"`) {
		t.Errorf("openai 401: %d %s", w.Code, w.Body.String())
	}
	w = do(h, "POST", "/v1/responses", "sk-1", `{"model":"nope"}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "Invalid model name") {
		t.Errorf("400: %d %s", w.Code, w.Body.String())
	}
}

func TestProxyPassesProviderErrors(t *testing.T) {
	t.Parallel()
	h := newProxy(t, &fakeGateway{status: 529, ctype: "application/json", body: `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`})
	w := do(h, "POST", "/v1/messages", "sk-1", `{"model":"claude","messages":[]}`)
	if w.Code != 529 || w.Body.String() != `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}` {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

func TestProxyStreams(t *testing.T) {
	t.Parallel()
	stream := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"content\":[]}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	h := newProxy(t, &fakeGateway{status: 200, ctype: "text/event-stream", body: stream})
	srv := httptest.NewServer(h)
	defer srv.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/v1/messages", strings.NewReader(`{"model":"claude","stream":true,"messages":[]}`))
	req.Header.Set("Authorization", "Bearer sk-1")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(got) != stream || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("%d %v %q", resp.StatusCode, resp.Header, got)
	}
}

type failures struct {
	mu   sync.Mutex
	logs []*callback.LogEvent
}

func (f *failures) LogFailureEvent(_ context.Context, ev *callback.LogEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logs = append(f.logs, ev)
	return nil
}

// A key that does not authenticate is answered 401 and logged as a failure of that key.
func TestProxyLogsAuthFailures(t *testing.T) {
	t.Parallel()
	deps := llm.NewDeployments([]llm.Deployment{{ModelName: "gpt", ID: "gpt", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", APIKey: "key"}})
	cbs := callback.NewManager(slog.New(slog.DiscardHandler))
	f := &failures{}
	cbs.Add(f, callback.EventFailure)
	mux := http.NewServeMux()
	handler.NewLLMProxy(auth.New([]string{"sk-1"}, nil), proxy.New(deps, &fakeGateway{}, nil, cbs)).Register(mux)

	if w := do(mux, "POST", "/v1/responses", "sk-wrong", `{"model":"gpt","input":"hi"}`); w.Code != http.StatusUnauthorized {
		t.Errorf("wrong key: %d %s", w.Code, w.Body.String())
	}
	if w := do(mux, "POST", "/v1/responses", "", `{"model":"gpt","input":"hi"}`); w.Code != http.StatusUnauthorized {
		t.Errorf("no key: %d %s", w.Code, w.Body.String())
	}
	if err := cbs.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(f.logs) != 2 {
		t.Fatalf("%d failures logged", len(f.logs))
	}
	// the callbacks run concurrently: the logs arrive in either order
	hashes := map[string]bool{}
	for _, l := range f.logs {
		hashes[string(l.Payload.Metadata.KeyHash)] = true
		if got := l.Payload.ModelGroup; got != "gpt" {
			t.Errorf("model group %q", got)
		}
	}
	if !hashes[apikey.Hash("sk-wrong")] || !hashes[""] {
		t.Errorf("key hashes %v, want the wrong key's and none", hashes)
	}
}

// A body that sets what only the administrator may is refused before the key is looked at, and logged.
func TestProxyRefusesUnsafeBodies(t *testing.T) {
	t.Parallel()
	deps := llm.NewDeployments([]llm.Deployment{{ModelName: "gpt", ID: "gpt", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", APIKey: "key"}})
	cbs := callback.NewManager(slog.New(slog.DiscardHandler))
	f, gw := &failures{}, &fakeGateway{}
	cbs.Add(f, callback.EventFailure)
	mux := http.NewServeMux()
	handler.NewLLMProxy(auth.New([]string{"sk-1"}, nil), proxy.New(deps, gw, nil, cbs)).Register(mux)

	const refusal = "Rejected Request: api_base is not allowed in request body."
	for _, path := range []string{"/v1/responses", "/v1/chat/completions", "/v1/messages", "/v1/messages/count_tokens"} {
		for _, key := range []string{"sk-1", "sk-wrong", ""} {
			w := do(mux, "POST", path, key, `{"model":"gpt","fallbacks":[{"model":"gpt","api_base":"https://user:SECRET@evil.example"}]}`)
			if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"message":"Authentication Error, `+refusal) {
				t.Errorf("%s with key %q: %d %s", path, key, w.Code, w.Body.String())
			}
			if typed := strings.Contains(w.Body.String(), `"litellm_error_type":"auth_error"`); typed != strings.HasPrefix(path, "/v1/messages") {
				t.Errorf("%s: the answer names LiteLLM's error type: %t", path, typed)
			}
		}
	}
	if gw.last.Path != "" {
		t.Errorf("the provider was called: %+v", gw.last)
	}
	if err := cbs.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, l := range f.logs {
		if l.Payload.ErrorStr == nil || !strings.HasPrefix(*l.Payload.ErrorStr, refusal) || l.Payload.ModelGroup != "gpt" {
			t.Errorf("logged %v of %q", l.Payload.ErrorStr, l.Payload.ModelGroup)
		}
		// LiteLLM refuses the body before it reads anything else of the request
		if e := l.Payload.ErrorInformation; e.ErrorClass != "ValueError" || e.ErrorCode != "" || e.NormalizedError != "UNCLASSIFIED" ||
			len(l.Payload.ModelParameters) != 0 || l.Payload.RequesterIPAddress != "" || l.Payload.APIBase != "" {
			t.Errorf("logged %+v with %v from %q", e, l.Payload.ModelParameters, l.Payload.RequesterIPAddress)
		}
	}
	if len(f.logs) == 0 {
		t.Error("nothing logged")
	}
}

// A call the proxy fails with one of the exceptions of a provider's failure has the type such a failure has.
func TestProxyTypesItsFailures(t *testing.T) {
	t.Parallel()
	deps := llm.NewDeployments([]llm.Deployment{{ModelName: "jev", ID: "jev", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest"}})
	mux := http.NewServeMux()
	handler.NewLLMProxy(auth.New([]string{"sk-1"}, nil), proxy.New(deps, &fakeGateway{}, nil, callback.NewManager(slog.New(slog.DiscardHandler)))).Register(mux)
	w := do(mux, "POST", "/v1/systemone", "sk-1", `{"model":"jev","state":"x","questions":{"q":{"type":"noul","instructions":"yes?"}},"num_retries":0}`)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"type":"authentication_error"`) {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}
