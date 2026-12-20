package responsecache

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	domain "github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisstore"
)

func TestMemoryExpiry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	m := NewMemory(0)
	m.now = func() time.Time { return now }

	_ = m.Set(ctx, "k", []byte("v1"), 0)
	now = now.Add(MemoryTTL - time.Second)
	if v, ok, _ := m.Get(ctx, "k"); !ok || string(v) != "v1" {
		t.Fatalf("Get before the default ttl = %q, %v", v, ok)
	}
	// a write without a ttl keeps the live entry's expiry
	_ = m.Set(ctx, "k", []byte("v2"), 0)
	now = now.Add(time.Second)
	if _, ok, _ := m.Get(ctx, "k"); ok {
		t.Fatal("a rewrite without a ttl extended the entry")
	}
	// a ttl replaces the expiry
	_ = m.Set(ctx, "k", []byte("v3"), 5*time.Second)
	_ = m.Set(ctx, "k", []byte("v4"), 20*time.Second)
	now = now.Add(10 * time.Second)
	if v, ok, _ := m.Get(ctx, "k"); !ok || string(v) != "v4" {
		t.Fatalf("Get after a longer ttl = %q, %v", v, ok)
	}
}

func TestMemoryEvictsTheSoonestToExpire(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	m := NewMemory(0)
	m.now = func() time.Time { return now }
	for i := range MemoryMaxEntries {
		_ = m.Set(ctx, fmt.Sprint("k", i), []byte("v"), time.Duration(i+10)*time.Second)
	}
	_ = m.Set(ctx, "new", []byte("v"), time.Hour)
	if _, ok, _ := m.Get(ctx, "k0"); ok {
		t.Error("the entry that expires soonest was kept")
	}
	if _, ok, _ := m.Get(ctx, "k1"); !ok {
		t.Error("an entry was evicted with room left")
	}
	if _, ok, _ := m.Get(ctx, "new"); !ok {
		t.Error("the new entry was not kept")
	}
	if err := m.Set(ctx, "big", []byte(strings.Repeat("x", MemoryMaxValue+1)), 0); !errors.Is(err, domain.ErrTooLarge) {
		t.Errorf("Set of a value over the limit = %v, want ErrTooLarge", err)
	}
}

func TestRedis(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mr := miniredis.RunT(t)
	client, err := redisstore.New(redisstore.Options{Addr: mr.Addr(), Namespace: "litellm.caching"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	r := NewRedis(client, 0)
	if err := r.Set(ctx, "litellm.caching:abc", []byte(`{"a":1}`), 0); err != nil {
		t.Fatal(err)
	}
	if got := mr.TTL("litellm.caching:abc"); got != RedisTTL {
		t.Errorf("TTL = %v, want the default %v (the key is not prefixed twice)", got, RedisTTL)
	}
	_ = r.Set(ctx, "ns1:abc", []byte(`{"b":2}`), 5*time.Second)
	if got := mr.TTL("litellm.caching:ns1:abc"); got != 5*time.Second {
		t.Errorf("TTL under a request namespace = %v, want 5s", got)
	}

	// another process reads it from Redis, then from its own layer once Redis is gone
	other := NewRedis(client, 0)
	if v, ok, err := other.Get(ctx, "litellm.caching:abc"); err != nil || !ok || string(v) != `{"a":1}` {
		t.Fatalf("Get from Redis = %q, %v, %v", v, ok, err)
	}
	mr.Close()
	if v, ok, _ := other.Get(ctx, "litellm.caching:abc"); !ok || string(v) != `{"a":1}` {
		t.Fatalf("Get from the process layer with Redis down = %q, %v", v, ok)
	}
	if _, ok, err := other.Get(ctx, "litellm.caching:missing"); ok || err == nil {
		t.Fatalf("Get of a key only Redis could have = %v, %v; want a miss with the error", ok, err)
	}
}
