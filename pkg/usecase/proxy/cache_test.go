package proxy_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cachereplay"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// memStore is a fake cache store.
type memStore struct {
	mu   sync.Mutex
	m    map[string][]byte
	ttls map[string]time.Duration
}

func (s *memStore) Get(_ context.Context, key string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[key]
	return v, ok, nil
}

func (s *memStore) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[key], s.ttls[key] = value, ttl
	return nil
}

// values are the entries the store holds.
func (s *memStore) values() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, v := range s.m {
		out = append(out, string(v))
	}
	return out
}

// wait waits for the store to hold n entries (a write does not hold the call up).
func (s *memStore) wait(t *testing.T, n int) {
	t.Helper()
	for range 200 {
		s.mu.Lock()
		got := len(s.m)
		s.mu.Unlock()
		if got >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the store holds fewer than %d entries", n)
}

type cacheEnv struct {
	*env
	store *memStore
}

func newCacheEnv(t *testing.T, share float64, gs ...guardrail.Guardrail) *cacheEnv {
	t.Helper()
	rec := &recorder{}
	cbs := callback.NewManager(slog.New(slog.DiscardHandler))
	cbs.Add(rec, callback.EventBoth)
	gw := &gateway{reply: reply(200, "application/json",
		`{"id":"resp_up","object":"response","model":"gpt-4o","output":[{"type":"message","content":[{"type":"output_text","text":"cached answer"}]}],"usage":{"input_tokens":1000,"output_tokens":1000,"total_tokens":2000}}`)}
	r, err := router.New(deployments.All(), router.DefaultSettings(), router.WithRandom(func() float64 { return 0 }), noWait)
	if err != nil {
		t.Fatal(err)
	}
	store := &memStore{m: map[string][]byte{}, ttls: map[string]time.Duration{}}
	settings := responsecache.Settings{Mode: responsecache.ModeDefaultOn, CallTypes: responsecache.DefaultCallTypes,
		MaxMessages: responsecache.DefaultMaxMessages, TTL: 30 * time.Second}
	svc := proxy.New(deployments, gw, gs, cbs, proxy.WithRouter(r), proxy.WithResponseCache(settings, store, share))
	return &cacheEnv{env: &env{svc: svc, gw: gw, rec: rec, cbs: cbs}, store: store}
}

func (e *cacheEnv) call(t *testing.T, keyHash, body string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	return e.callAs(t, hook.CallTypeResponses, "/v1/responses", keyHash, body, header)
}

func (e *cacheEnv) callAs(t *testing.T, ct hook.CallType, route, keyHash, body string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	if header == nil {
		header = http.Header{}
	}
	err := e.svc.Create(context.Background(), proxy.CallInput{
		CallType: ct, Route: route, Body: []byte(body), Header: header,
		Auth: hook.UserAPIKeyAuth{APIKeyHash: keyHash},
	}, w)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func (e *cacheEnv) upstreamCalls() int {
	e.gw.mu.Lock()
	defer e.gw.mu.Unlock()
	return len(e.gw.reqs)
}

const cachedBody = `{"model":"gpt","input":"hello"}`

// The guardrails check a call the cache answers as one the provider does: the call that stored the answer
// may have named none.
func TestResponseCacheHitIsGuarded(t *testing.T) {
	t.Parallel()
	for _, mode := range []guardrail.EventHook{guardrail.PreCall, guardrail.DuringCall, guardrail.PostCall} {
		for _, stream := range []string{"", `,"stream":true`} {
			t.Run(string(mode)+stream, func(t *testing.T) {
				t.Parallel()
				e := newCacheEnv(t, 0, &billed{guardrail.Base{Name: "b", Mode: guardrail.Mode{mode}}})
				input, output := "bad", "fine"
				if mode == guardrail.PostCall {
					input, output = "fine", "bad"
				}
				answer := `{"id":"resp_up","object":"response","model":"gpt-4o","output":[{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"` +
					output + `"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
				e.gw.reply = reply(200, "application/json", answer)
				if stream != "" {
					e.gw.reply = reply(200, "text/event-stream", "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":"+answer+"}\n\n")
				}
				e.call(t, "key-a", `{"model":"gpt","input":"`+input+`"`+stream+`}`, nil)
				e.store.wait(t, 1)
				w := httptest.NewRecorder()
				err := e.svc.Create(t.Context(), proxy.CallInput{CallType: hook.CallTypeResponses, Route: "/v1/responses", Header: http.Header{},
					Body: []byte(`{"model":"gpt","input":"` + input + `"` + stream + `,"guardrails":["b"]}`), Auth: hook.UserAPIKeyAuth{APIKeyHash: "key-a"}}, w)
				if n := e.upstreamCalls(); n != 1 {
					t.Errorf("%d upstream calls", n)
				}
				if err == nil && !strings.Contains(w.Body.String(), "response.failed") || strings.Contains(w.Body.String(), "output_text") {
					t.Errorf("%v: %s", err, w.Body)
				}
			})
		}
	}
}

// A call answered before is served from the cache, to the key that made it only: with its key in
// a header, at no cost, and logged as a hit with the price it saved.
func TestResponseCacheHit(t *testing.T) {
	t.Parallel()
	e := newCacheEnv(t, 0)
	miss := e.call(t, "key-a", cachedBody, nil)
	e.store.wait(t, 1)
	hit := e.call(t, "key-a", cachedBody, nil)
	if n := e.upstreamCalls(); n != 1 {
		t.Fatalf("upstream calls = %d, want 1", n)
	}
	// the stored response is served as LiteLLM's ResponsesAPIResponse dumps it: with the null fields
	// of its output models
	var served map[string]any
	if err := json.Unmarshal(miss.Body.Bytes(), &served); err != nil {
		t.Fatal(err)
	}
	cachereplay.ServedResponse(served)
	want, _ := json.Marshal(served)
	if hit.Body.String() != string(want) {
		t.Errorf("hit body %s, want %s", hit.Body, want)
	}
	if hit.Header().Get("x-litellm-cache-key") == "" || miss.Header().Get("x-litellm-cache-key") != "" {
		t.Errorf("cache key headers: miss %q, hit %q", miss.Header().Get("x-litellm-cache-key"), hit.Header().Get("x-litellm-cache-key"))
	}
	if got := hit.Header().Get("x-litellm-response-cost"); got != "0.0" {
		t.Errorf("hit x-litellm-response-cost = %q, want 0.0", got)
	}
	if got := miss.Header().Get("x-litellm-response-cost"); got == "" || got == "0.0" {
		t.Errorf("miss x-litellm-response-cost = %q, want its price", got)
	}
	for ttl := range e.store.ttls {
		if e.store.ttls[ttl] != 30*time.Second {
			t.Errorf("stored for %v, want the settings' 30s", e.store.ttls[ttl])
		}
	}
	// another key is not served the first key's answer
	e.call(t, "key-b", cachedBody, nil)
	if n := e.upstreamCalls(); n != 2 {
		t.Fatalf("upstream calls after another key = %d, want 2", n)
	}
	e.flush(t)
	logs := e.rec.successes
	if len(logs) != 3 {
		t.Fatalf("logged %d calls, want 3", len(logs))
	}
	h, m := hitAndMiss(t, logs)
	if m.CacheHit != nil && *m.CacheHit || h.CacheHit == nil || !*h.CacheHit {
		t.Errorf("cache_hit: miss %v, hit %v", m.CacheHit, h.CacheHit)
	}
	if h.ResponseCost != 0 || h.SavedCacheCost != m.ResponseCost || m.ResponseCost == 0 {
		t.Errorf("hit response_cost %v saved_cache_cost %v, miss response_cost %v", h.ResponseCost, h.SavedCacheCost, m.ResponseCost)
	}
	if h.CacheKey == nil || *h.CacheKey != hit.Header().Get("x-litellm-cache-key") {
		t.Errorf("hit cache_key = %v", h.CacheKey)
	}
	if !strings.Contains(h.ID, "_cache_hit") {
		t.Errorf("hit id = %q, want the response id with _cache_hit", h.ID)
	}
}

// hitAndMiss are the first logged hit and miss: the logs of calls a test made one after the other
// may come in either order.
func hitAndMiss(t *testing.T, logs []*callback.LogEvent) (hit, miss *callback.StandardLoggingPayload) {
	t.Helper()
	for _, l := range logs {
		switch p := l.Payload; {
		case p.CacheHit != nil && *p.CacheHit:
			if hit == nil {
				hit = p
			}
		case miss == nil:
			miss = p
		}
	}
	if hit == nil || miss == nil {
		t.Fatalf("logged no hit or no miss: %d logs", len(logs))
	}
	return hit, miss
}

// A hit can be charged the price it would have cost, though no provider was paid.
func TestResponseCacheHitCharged(t *testing.T) {
	t.Parallel()
	e := newCacheEnv(t, 1)
	miss := e.call(t, "key-a", cachedBody, nil)
	e.store.wait(t, 1)
	hit := e.call(t, "key-a", cachedBody, nil)
	if got, want := hit.Header().Get("x-litellm-response-cost"), miss.Header().Get("x-litellm-response-cost"); got != want {
		t.Errorf("hit x-litellm-response-cost = %q, want the miss's %q", got, want)
	}
	e.flush(t)
	h, _ := hitAndMiss(t, e.rec.successes)
	if h.ResponseCost == 0 || h.ResponseCost != h.SavedCacheCost {
		t.Errorf("hit response_cost %v, saved_cache_cost %v: want both the price", h.ResponseCost, h.SavedCacheCost)
	}
}

// The request's controls: no-cache asks the provider and stores its answer, no-store leaves it out.
func TestResponseCacheControls(t *testing.T) {
	t.Parallel()
	e := newCacheEnv(t, 0)
	e.call(t, "k", `{"model":"gpt","input":"x","cache":{"no-store":true}}`, nil)
	e.call(t, "k", `{"model":"gpt","input":"y"}`, http.Header{"Cache-Control": {"no-store"}})
	e.call(t, "k", `{"model":"gpt","input":"z"}`, nil)
	e.store.wait(t, 1)
	e.call(t, "k", `{"model":"gpt","input":"z"}`, http.Header{"Cache-Control": {"no-cache"}})
	if n := e.upstreamCalls(); n != 4 {
		t.Errorf("upstream calls = %d, want 4 (no hit)", n)
	}
	e.store.mu.Lock()
	n := len(e.store.m)
	e.store.mu.Unlock()
	if n != 1 {
		t.Errorf("stored %d entries, want 1", n)
	}
}

// A stream that ended well is stored, and replayed as a stream to the next call.
func TestResponseCacheStream(t *testing.T) {
	t.Parallel()
	e := newCacheEnv(t, 0)
	e.gw.reply = reply(200, "text/event-stream", anthropicStream)
	body := `{"model":"claude","stream":true,"max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`
	miss := e.callAs(t, hook.CallTypeAnthropicMessages, "/v1/messages", "k", body, nil)
	e.store.wait(t, 1)
	hit := e.callAs(t, hook.CallTypeAnthropicMessages, "/v1/messages", "k", body, nil)
	if n := e.upstreamCalls(); n != 1 {
		t.Fatalf("upstream calls = %d, want 1", n)
	}
	// the replay names the model the client asked for in message_start, as LiteLLM's restamps it
	want := strings.Replace(miss.Body.String(), `"output_tokens":1}}}`, `"output_tokens":1},"model":"claude"}}`, 1)
	if hit.Body.String() != want {
		t.Errorf("hit stream %q, want %q", hit.Body, want)
	}
	if hit.Header().Get("Content-Type") != "text/event-stream" || hit.Header().Get("x-litellm-cache-key") == "" {
		t.Errorf("hit headers %v", hit.Header())
	}
	// a stream and a call that is not one are different entries
	e.gw.reply = reply(200, "application/json", `{"id":"msg_2","type":"message","role":"assistant","content":[{"type":"text","text":"x"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	e.callAs(t, hook.CallTypeAnthropicMessages, "/v1/messages", "k", strings.Replace(body, `"stream":true,`, "", 1), nil)
	if n := e.upstreamCalls(); n != 2 {
		t.Errorf("upstream calls after a call that is not a stream = %d, want 2", n)
	}
	e.flush(t)
	hits := 0
	for _, l := range e.rec.successes {
		if h := l.Payload; h.CacheHit != nil && *h.CacheHit {
			hits++
			if !bool(h.Stream) || h.CacheKey != nil {
				t.Errorf("hit log: stream %v cache_key %v", h.Stream, h.CacheKey)
			}
		}
	}
	if hits != 1 {
		t.Errorf("logged %d hits, want 1", hits)
	}
}

// An answer that a guardrail refused in the events of its stream is not stored.
func TestResponseCacheRefusedStream(t *testing.T) {
	t.Parallel()
	refuse := true
	g := &guard{base: guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.PostCall}, DefaultOn: true, MaskResponseContent: true},
		apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
			if refuse {
				return in, &hook.HTTPError{StatusCode: 400, Detail: map[string]any{"error": "refused"}}
			}
			return in, nil
		}}
	e := newCacheEnv(t, 0, g)
	e.gw.reply = reply(200, "text/event-stream", anthropicStream)
	body := `{"model":"claude","stream":true,"max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`
	call := func() string {
		return e.callAs(t, hook.CallTypeAnthropicMessages, "/v1/messages", "k", body, nil).Body.String()
	}
	if got := call(); !strings.Contains(got, "guardrail_error") {
		t.Fatalf("not refused: %s", got)
	}
	refuse = false
	if got := call(); strings.Contains(got, "guardrail_error") || e.upstreamCalls() != 2 {
		t.Errorf("%d calls of the provider, answer %s", e.upstreamCalls(), got)
	}
	e.store.wait(t, 1)
}

// A stored answer an Anthropic tier gave an auto router's Responses stream is replayed naming what the
// stream did: the router, or, returning the raw model name, the tier's model.
func TestResponseCacheRoutedTranslatedStream(t *testing.T) {
	t.Parallel()
	claudeStream := ""
	for _, data := range []string{
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-deep-1","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"proof"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`,
		`{"type":"message_stop"}`,
	} {
		claudeStream += "data: " + data + "\n\n"
	}
	for name, tc := range map[string]struct {
		raw  bool
		want string
	}{"as the router": {false, "smart"}, "raw": {true, "claude-deep"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			up := &byModel{answers: map[string]modelAnswer{
				"jev-latest":  {body: strings.Replace(jevComplex, `"choice":"COMPLEX"`, `"choice":"REASONING"`, 1)},
				"claude-deep": {contentType: "text/event-stream", body: claudeStream},
			}}
			srv := httptest.NewServer(up)
			t.Cleanup(srv.Close)
			ds := []llm.Deployment{
				smartRouterWith(t, map[string]any{"deployment_name": "jev"}, map[string]any{"return_raw_model_name": tc.raw}),
				{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key", APIBase: "/v1"},
			}
			for _, d := range tierGroups() {
				if d.ModelName == "deep" {
					d.Provider, d.UpstreamModel, d.APIBase = llm.ProviderAnthropic, "claude-deep", ""
				}
				ds = append(ds, d)
			}
			store := &memStore{m: map[string][]byte{}, ttls: map[string]time.Duration{}}
			settings := responsecache.Settings{Mode: responsecache.ModeDefaultOn, CallTypes: responsecache.DefaultCallTypes,
				MaxMessages: responsecache.DefaultMaxMessages, TTL: 30 * time.Second}
			e := systemOneEnvWith(t, srv, router.DefaultSettings(), []proxy.Option{proxy.WithResponseCache(settings, store, 0)}, ds...)
			for i, call := range []string{"the call", "its replay"} {
				w, err := e.create(t, hook.CallTypeResponses, `{"model":"smart","input":"prove it","stream":true}`)
				if err != nil {
					t.Fatal(err)
				}
				named := regexp.MustCompile(`"model":"([^"]*)"`).FindAllStringSubmatch(w.Body.String(), -1)
				if len(named) == 0 {
					t.Fatalf("%s names no model: %s", call, w.Body)
				}
				for _, m := range named {
					if m[1] != tc.want {
						t.Errorf("%s names %q, want %q", call, m[1], tc.want)
					}
				}
				if i == 0 {
					store.wait(t, 1)
				}
			}
			// both calls are classified, the first alone is asked of the tier
			if asked, _ := up.requests(); len(asked) != 3 {
				t.Errorf("asked %v", asked)
			}
		})
	}
}
