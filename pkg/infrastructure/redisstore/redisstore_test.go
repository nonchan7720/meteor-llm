package redisstore_test

import (
	"context"
	"errors"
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
