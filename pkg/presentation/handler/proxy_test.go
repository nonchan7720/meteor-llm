package handler_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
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
		{ModelName: "azure", ID: "azure", Provider: llm.ProviderAzure, UpstreamModel: "gpt-dep"},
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
	if w := do(h, "POST", "/v1/responses/resp_1/cancel", "sk-1", ""); w.Code != 200 || gw.last.Path != "/responses/resp_1/cancel" || string(gw.last.Body) != "{}" {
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
	// the refusal names the route's endpoint, in the fields too
	for path, endpoint := range map[string]string{"/v1/responses": "/responses", "/v1/messages": "anthropic_messages"} {
		var body struct {
			Error struct {
				Fields map[string]string `json:"provider_specific_fields"`
			}
		}
		w = do(h, "POST", path, "sk-1", `{"model":"nope"}`)
		if _ = json.Unmarshal(w.Body.Bytes(), &body); !strings.HasPrefix(body.Error.Fields["error"], endpoint+": Invalid model name passed in model=nope.") {
			t.Errorf("%s: %s", path, w.Body.String())
		}
	}
}

// A provider's error as LiteLLM's proxy answers it: the status as its code, what
// else the provider said in provider_specific_fields, and the type its exception carries.
func TestProviderErrorEnvelope(t *testing.T) {
	t.Parallel()
	const (
		openAI  = `POST /v1/responses {"model":"gpt","input":"hi"}`
		chat    = `POST /v1/chat/completions {"model":"gpt","messages":[{"role":"user","content":"hi"}]}`
		azure   = `POST /v1/responses {"model":"azure","input":"hi"}`
		message = `POST /v1/messages {"model":"azure","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`
		claude  = `POST /v1/responses {"model":"claude","input":"hi"}`
		stored  = `GET /v1/responses/resp_1 `
		native  = `POST /v1/messages {"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`
	)
	limited := `{"error":{"message":"m","type":"tokens","param":null,"code":"rate_limit_exceeded"}}`
	limitedWant := `{"message":"m","type":"throttling_error","param":null,"code":"429","provider_specific_fields":{"code":"rate_limit_exceeded"}}`
	for _, tt := range []struct {
		name, req string
		status    int
		body      string
		answered  int
		want      string
	}{
		{"429", openAI, 429, limited, 429, limitedWant},
		{"chat 429", chat, 429, limited, 429, limitedWant},
		{"stored 429", stored, 429, limited, 429, limitedWant},
		{"azure 429", azure, 429, limited, 429, limitedWant},
		{"own type", openAI, 400, `{"error":{"message":"m","type":"image_error","param":"input","code":null}}`, 400,
			`{"message":"m","type":"image_error","param":"input","code":"400"}`},
		{"type of a class", openAI, 400, `{"error":{"message":"m","type":"BadRequestError","param":"None","code":400}}`, 400,
			`{"message":"m","type":"invalid_request_error","param":null,"code":"400"}`},
		{"type of the status", openAI, 402, `{"error":{"message":"m","type":"own_type","param":null,"code":""}}`, 402,
			`{"message":"m","type":"invalid_request_error","param":null,"code":"402"}`},
		{"401 of an invalid request", openAI, 401, `{"error":{"message":"m","type":"invalid_request_error","param":null,"code":"c"}}`, 401,
			`{"message":"m","type":"invalid_request_error","param":null,"code":"401","provider_specific_fields":{"code":"c"}}`},
		{"401 of a wrong key", openAI, 401, `{"error":{"message":"Incorrect API key provided","type":"invalid_request_error","param":null,"code":"invalid_api_key"}}`, 401,
			`{"message":"Incorrect API key provided","type":"authentication_error","param":null,"code":"401","provider_specific_fields":{"code":"invalid_api_key"}}`},
		{"chat 401", chat, 401, `{"error":{"message":"m","type":"invalid_request_error","param":null,"code":"c"}}`, 401,
			`{"message":"m","type":"invalid_request_error","param":null,"code":"401","provider_specific_fields":{"code":"c"}}`},
		{"rate limit of another status", chat, 400, `{"error":{"message":"The rate limit is reached","type":"t","param":null,"code":null}}`, 429,
			`{"message":"The rate limit is reached","type":"throttling_error","param":null,"code":"429"}`},
		{"azure 422", azure, 422, `{"error":{"message":"m","type":"own_type","param":null,"code":"c"}}`, 422,
			`{"message":"m","type":"invalid_request_error","param":null,"code":"422","provider_specific_fields":{"code":"c"}}`},
		{"extra fields", openAI, 400, `{"error":{"object":"error","message":"m","code":1234,"inner":{"a":[1,2.5]}}}`, 400,
			`{"message":"m","type":"invalid_request_error","param":null,"code":"400","provider_specific_fields":{"code":1234,"inner":{"a":[1,2.5]}}}`},
		{"declared fields", openAI, 400, `{"error":{"message":"m","code":"c","inner":1,"provider_specific_fields":{"z":1}}}`, 400,
			`{"message":"m","type":"invalid_request_error","param":null,"code":"400","provider_specific_fields":{"z":1}}`},
		{"without a message", openAI, 400, `{"error":{"code":"c","inner":1}}`, 400,
			`{"message":"{\"error\":{\"code\":\"c\",\"inner\":1}}","type":"invalid_request_error","param":null,"code":"400","provider_specific_fields":{"code":"c"}}`},
		{"no object", openAI, 400, `{"error":"m","code":"c"}`, 400,
			`{"message":"{\"error\":\"m\",\"code\":\"c\"}","type":"invalid_request_error","param":null,"code":"400"}`},
		{"no JSON", openAI, 500, `down`, 500, `{"message":"down","type":"internal_server_error","param":null,"code":"500"}`},
		{"overloaded", openAI, 529, `{"error":{"message":"m","type":"t","param":"p","code":"c"}}`, 503,
			`{"message":"m","type":"service_unavailable_error","param":null,"code":"server_is_overloaded","provider_specific_fields":{"code":"c"}}`},
		{"overloaded claude", claude, 529, `{"type":"error","error":{"type":"overloaded_error","message":"m"}}`, 503,
			`{"message":"m","type":"service_unavailable_error","param":null,"code":"server_is_overloaded"}`},
		{"overloaded for a stored response", stored, 529, `{"error":{"message":"m","type":"t","param":"p","code":"c"}}`, 529,
			`{"message":"m","type":"internal_server_error","param":"p","code":"529","provider_specific_fields":{"code":"c"}}`},
		{"overloaded claude for messages", native, 529, `{"type":"error","error":{"type":"overloaded_error","message":"busy"},"request_id":"r"}`, 529,
			`{"message":"busy","type":"overloaded_error"}`},
		{"too large for messages", native, 413, `{"type":"error","error":{"type":"request_too_large","message":"m","details":{"a":1}}}`, 400,
			`{"message":"m","type":"invalid_request_error","details":{"a":1}}`},
		{"messages", message, 429, limited, 429, `{"message":"litellm.RateLimitError: AzureException RateLimitError - m","type":"rate_limit_error","provider_specific_fields":{"code":"rate_limit_exceeded"}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			method, rest, _ := strings.Cut(tt.req, " ")
			path, body, _ := strings.Cut(rest, " ")
			w := do(newProxy(t, &fakeGateway{status: tt.status, ctype: "application/json", body: tt.body}), method, path, "sk-1", body)
			var got struct {
				Error map[string]any `json:"error"`
			}
			var want map[string]any
			if err := errors.Join(json.Unmarshal(w.Body.Bytes(), &got), json.Unmarshal([]byte(tt.want), &want)); err != nil {
				t.Fatal(err)
			}
			if w.Code != tt.answered || !reflect.DeepEqual(got.Error, want) {
				t.Errorf("%d %s\nwant %d %s", w.Code, w.Body.String(), tt.answered, tt.want)
			}
		})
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
