package proxy_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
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

func newCacheEnv(t *testing.T, share float64) *cacheEnv {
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
	svc := proxy.New(deployments, gw, nil, cbs, proxy.WithRouter(r), proxy.WithResponseCache(settings, store, share))
	return &cacheEnv{env: &env{svc: svc, gw: gw, rec: rec, cbs: cbs}, store: store}
}

func (e *cacheEnv) call(t *testing.T, keyHash, body string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	if header == nil {
		header = http.Header{}
	}
	err := e.svc.Create(context.Background(), proxy.CallInput{
		CallType: hook.CallTypeResponses, Route: "/v1/responses", Body: []byte(body), Header: header,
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
	if hit.Body.String() != miss.Body.String() {
		t.Errorf("hit body %s, want the miss's %s", hit.Body, miss.Body)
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
	m, h := logs[0].Payload, logs[1].Payload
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
	h := e.rec.successes[1].Payload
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
