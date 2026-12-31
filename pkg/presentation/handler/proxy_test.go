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
		{ModelName: "gpt", ID: "gpt", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"},
		{ModelName: "claude", ID: "claude", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-x"},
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
	gw.last = llm.UpstreamRequest{}
	if w := do(h, "DELETE", "/v1/responses/resp_1", "sk-1", "{"); w.Code != 400 || !strings.Contains(w.Body.String(), `"param":"request_body"`) || gw.last.Path != "" {
		t.Errorf("delete with a body that is no JSON: %d %s", w.Code, w.Body.String())
	}
	// as LiteLLM lists them: created at its default time, with the mode and context window its
	// model cost map has for gpt-4o, and none for a model it does not know
	w := do(h, "GET", "/v1/models", "sk-1", "")
	want := `{"data":[{"created":1677610602,"id":"gpt","max_input_tokens":128000,"max_output_tokens":16384,"mode":"chat","object":"model","owned_by":"openai"},` +
		`{"created":1677610602,"id":"claude","object":"model","owned_by":"openai"}],"object":"list"}`
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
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
	deps := llm.NewDeployments([]llm.Deployment{{ModelName: "gpt", ID: "gpt", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"}})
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
