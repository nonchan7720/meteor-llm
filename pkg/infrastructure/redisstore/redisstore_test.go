package redisstore_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisstore"
)

func newStore(t *testing.T, ns string) (*redisstore.Store, *miniredis.Miniredis, *time.Time) {
	t.Helper()
	m := miniredis.RunT(t)
	now := time.Unix(1_765_000_000, 0)
	s, err := redisstore.New(redisstore.Options{Addr: m.Addr(), Namespace: ns}, redisstore.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, m, &now
}

// Keys are written as given, after the namespace (as LiteLLM's RedisCache prefixes them), with
// their time to live in whole seconds.
func TestStore(t *testing.T) {
	t.Parallel()
	s, m, _ := newStore(t, "ns")
	ctx := context.Background()
	if err := s.SetEX(ctx, "deployment:a:cooldown", `{"x": 1}`, 5900*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if v, _ := m.Get("ns:deployment:a:cooldown"); v != `{"x": 1}` || m.TTL("ns:deployment:a:cooldown") != 5*time.Second {
		t.Errorf("stored %q for %v", v, m.TTL("ns:deployment:a:cooldown"))
	}
	if err := s.SetEX(ctx, "k", "v", 500*time.Millisecond); err == nil {
		t.Error("a time to live under a second was taken (LiteLLM's EX 0 fails)")
	}
	_ = m.Set("ns:b", "2")
	got, err := s.MGet(ctx, []string{"deployment:a:cooldown", "b", "missing", "ns:b"})
	if err != nil || len(got) != 3 || got["b"] != "2" || got["ns:b"] != "2" || got["deployment:a:cooldown"] != `{"x": 1}` {
		t.Errorf("MGet = %v, %v", got, err)
	}
}

// IncrBy counts with INCRBYFLOAT and gives the key a time to live only when it has none: the
// window starts with its first count.
func TestIncrBy(t *testing.T) {
	t.Parallel()
	s, m, _ := newStore(t, "")
	ctx := context.Background()
	for i, want := range []float64{1, 2} {
		if i > 0 {
			m.FastForward(2 * time.Second)
		}
		n, err := s.IncrBy(ctx, "deployment:a:allowed_fails", 1, 5*time.Second)
		if err != nil || n != want {
			t.Fatalf("count %d = %v, %v", i, n, err)
		}
	}
	if ttl := m.TTL("deployment:a:allowed_fails"); ttl != 3*time.Second {
		t.Errorf("ttl %v, want the first count's 5 s less the 2 s since", ttl)
	}
	if v, _ := m.Get("deployment:a:allowed_fails"); v != "2" {
		t.Errorf("stored %q", v)
	}
}

// After 5 failures in a row the store stops calling Redis for 60 seconds, then lets one call
// through; a success closes it again.
func TestBreaker(t *testing.T) {
	t.Parallel()
	s, m, now := newStore(t, "")
	ctx := context.Background()
	m.Close()
	for range 5 {
		if _, err := s.MGet(ctx, []string{"k"}); err == nil || errors.Is(err, redisstore.ErrOpen) {
			t.Fatalf("a call to a Redis that is down: %v", err)
		}
	}
	if _, err := s.MGet(ctx, []string{"k"}); !errors.Is(err, redisstore.ErrOpen) {
		t.Fatalf("after 5 failures: %v, want the breaker open", err)
	}
	if err := m.Restart(); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(59 * time.Second)
	if _, err := s.MGet(ctx, []string{"k"}); !errors.Is(err, redisstore.ErrOpen) {
		t.Fatalf("within the minute: %v", err)
	}
	*now = now.Add(time.Second)
	if _, err := s.MGet(ctx, []string{"k"}); err != nil {
		t.Fatalf("the probe after the minute: %v", err)
	}
	if _, err := s.MGet(ctx, []string{"k"}); err != nil {
		t.Fatalf("after a probe that worked: %v", err)
	}
}

// A call its caller gave up on says nothing of Redis: it neither resets the failures counted nor
// closes the breaker as a half-open probe.
func TestBreakerIgnoresCancelledCalls(t *testing.T) {
	t.Parallel()
	s, m, now := newStore(t, "")
	ctx := context.Background()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	m.Close()
	for range 4 {
		_, _ = s.MGet(ctx, []string{"k"})
	}
	_, _ = s.MGet(cancelled, []string{"k"})
	if _, err := s.MGet(ctx, []string{"k"}); errors.Is(err, redisstore.ErrOpen) {
		t.Fatal("open before the fifth failure")
	}
	if _, err := s.MGet(ctx, []string{"k"}); !errors.Is(err, redisstore.ErrOpen) {
		t.Fatalf("a cancelled call reset the failures: %v", err)
	}
	*now = now.Add(time.Minute)
	if _, err := s.MGet(cancelled, []string{"k"}); errors.Is(err, redisstore.ErrOpen) {
		t.Fatal("no probe after the minute")
	}
	if _, err := s.MGet(ctx, []string{"k"}); err == nil || errors.Is(err, redisstore.ErrOpen) {
		t.Fatalf("after a cancelled probe: %v, want another probe (Redis is still down)", err)
	}
	if _, err := s.MGet(ctx, []string{"k"}); !errors.Is(err, redisstore.ErrOpen) {
		t.Fatalf("after the failed probe: %v, want the breaker open again", err)
	}
}

// A URL names the password; a username the URL leaves out comes from the options, as redis-py's
// from_url takes it.
func TestURLUsername(t *testing.T) {
	t.Parallel()
	m := miniredis.RunT(t)
	m.RequireUserAuth("u", "p")
	s, err := redisstore.New(redisstore.Options{URL: "redis://:p@" + m.Addr() + "/0", Username: "u"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Ping(context.Background()); err != nil {
		t.Errorf("ping: %v", err)
	}
}

// IncrFloor is LiteLLM's increment_with_floor Lua script: a count never below 0, its time to live
// set once.
func TestIncrFloor(t *testing.T) {
	t.Parallel()
	s, m, _ := newStore(t, "ns")
	ctx := context.Background()
	if n, err := s.IncrFloor(ctx, "g_request_count:a", 1, time.Hour); err != nil || n != 1 {
		t.Fatalf("%d, %v", n, err)
	}
	m.SetTTL("ns:g_request_count:a", 10*time.Second)
	if n, _ := s.IncrFloor(ctx, "g_request_count:a", -1, time.Hour); n != 0 || m.TTL("ns:g_request_count:a") != 10*time.Second {
		t.Errorf("decremented to %d, ttl %v", n, m.TTL("ns:g_request_count:a"))
	}
	if n, _ := s.IncrFloor(ctx, "g_request_count:a", -1, time.Hour); n != 0 {
		t.Errorf("went below 0: %d", n)
	}
	if v, _ := m.Get("ns:g_request_count:a"); v != "0" {
		t.Errorf("stored %q", v)
	}
}

// IncrMany is LiteLLM's pipelined INCRBYFLOAT and EXPIRE: every key gets the ttl again.
func TestIncrMany(t *testing.T) {
	t.Parallel()
	s, m, _ := newStore(t, "ns")
	ctx := context.Background()
	if err := m.Set("ns:a:openai/m:rpm:05-46", "2"); err != nil {
		t.Fatal(err)
	}
	m.SetTTL("ns:a:openai/m:rpm:05-46", 10*time.Second)
	got, err := s.IncrMany(ctx, map[string]float64{"a:openai/m:rpm:05-46": 1, "b:openai/m:tpm:05-46": 12.5}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got["a:openai/m:rpm:05-46"] != 3 || got["b:openai/m:tpm:05-46"] != 12.5 || len(got) != 2 {
		t.Errorf("totals %v", got)
	}
	for _, k := range []string{"ns:a:openai/m:rpm:05-46", "ns:b:openai/m:tpm:05-46"} {
		if m.TTL(k) != time.Minute {
			t.Errorf("%s: ttl %v, want a minute", k, m.TTL(k))
		}
	}
	if v, _ := m.Get("ns:b:openai/m:tpm:05-46"); v != "12.5" {
		t.Errorf("stored %q", v)
	}
}

// The first to set a key wins, for its time to live.
func TestSetNX(t *testing.T) {
	t.Parallel()
	s, m, _ := newStore(t, "ns")
	ctx := context.Background()
	if _, ok, err := s.Get(ctx, "k"); ok || err != nil {
		t.Errorf("before: %v, %v", ok, err)
	}
	for _, v := range []string{"first", "second"} {
		if err := s.SetNX(ctx, "k", v, time.Hour); err != nil {
			t.Errorf("%s: %v", v, err)
		}
	}
	if v, ok, err := s.Get(ctx, "k"); v != "first" || !ok || err != nil || m.TTL("ns:k") != time.Hour {
		t.Errorf("got %q %v %v for %v", v, ok, err, m.TTL("ns:k"))
	}
	m.Close()
	if err := s.SetNX(ctx, "k", "v", time.Hour); err == nil {
		t.Error("set with Redis down")
	}
}

// The error of a URL that cannot be read, which the proxy logs, does not quote its password.
func TestURLErrorHidesPassword(t *testing.T) {
	t.Parallel()
	for _, url := range []string{"redis://u:hunter2@h:port/0", "redis://:hunter2%zz@h:1/0", "http://u:hunter2@h:1"} {
		_, err := redisstore.New(redisstore.Options{URL: url})
		if err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%v", err)
		}
	}
}
