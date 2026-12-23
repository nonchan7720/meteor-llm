package responsecache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	domain "github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisstore"
)

// write is a write of value under key with the ttl.
func write(key, value string, ttl domain.TTL) domain.Write {
	return domain.Write{Key: key, Value: []byte(value), TTL: ttl}
}

// asked is the ttl of a request's cache controls.
func asked(v any) domain.TTL {
	return domain.Settings{}.TTLFor(map[string]any{"cache": map[string]any{"ttl": v}})
}

func TestMemoryExpiry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	m := NewMemory()
	m.now = func() time.Time { return now }

	_ = m.Set(ctx, write("k", "v1", domain.TTL{}))
	now = now.Add(MemoryTTL - time.Second)
	if v, ok, _ := m.Get(ctx, "k", domain.TTL{}); !ok || string(v) != "v1" {
		t.Fatalf("Get before the default ttl = %q, %v", v, ok)
	}
	// a write whose ttl is not the request's keeps the live entry's expiry
	_ = m.Set(ctx, write("k", "v2", domain.TTL{}))
	_ = m.Set(ctx, write("k", "v2", domain.Seconds(time.Hour)))
	now = now.Add(1001 * time.Millisecond)
	if _, ok, _ := m.Get(ctx, "k", domain.TTL{}); ok {
		t.Fatal("a rewrite without the request's ttl extended the entry")
	}
	// the request's replaces it
	_ = m.Set(ctx, write("k", "v3", asked(5.0)))
	_ = m.Set(ctx, write("k", "v4", asked(20.0)))
	now = now.Add(10 * time.Second)
	if v, ok, _ := m.Get(ctx, "k", domain.TTL{}); !ok || string(v) != "v4" {
		t.Fatalf("Get after a longer ttl = %q, %v", v, ok)
	}
}

func TestMemoryEvictsTheSoonestToExpire(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	m := NewMemory()
	m.now = func() time.Time { return now }
	// a ttl that cannot be read leaves an entry that never expires: evicted once no other is left
	if err := m.Set(ctx, write("never", "v", asked("abc"))); !errors.Is(err, domain.ErrTTL) {
		t.Errorf("Set with a ttl that is no number = %v, want ErrTTL", err)
	}
	for i := range MemoryMaxEntries - 1 {
		_ = m.Set(ctx, write(fmt.Sprint("k", i), "v", domain.Seconds(time.Duration(i+10)*time.Second)))
	}
	_ = m.Set(ctx, write("new", "v", domain.Seconds(time.Hour)))
	if _, ok, _ := m.Get(ctx, "k0", domain.TTL{}); ok {
		t.Error("the entry that expires soonest was kept")
	}
	if _, ok, _ := m.Get(ctx, "k1", domain.TTL{}); !ok {
		t.Error("an entry was evicted with room left")
	}
	if _, ok, _ := m.Get(ctx, "new", domain.TTL{}); !ok {
		t.Error("the new entry was not kept")
	}
	if _, ok, _ := m.Get(ctx, "never", domain.TTL{}); !ok {
		t.Error("the entry that never expires was evicted before one that does")
	}
	// a large response is kept like any other
	big := strings.Repeat("x", 3<<20)
	_ = m.Set(ctx, write("big", big, domain.TTL{}))
	if v, ok, _ := m.Get(ctx, "big", domain.TTL{}); !ok || len(v) != len(big) {
		t.Error("a 3 MiB response was not kept")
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

	r := NewRedis(client, Defaults{})
	if err := r.Set(ctx, write("litellm.caching:abc", `{"a":1}`, domain.TTL{})); err != nil {
		t.Fatal(err)
	}
	if got := mr.TTL("litellm.caching:abc"); got != RedisTTL {
		t.Errorf("TTL = %v, want the default %v (the key is not prefixed twice)", got, RedisTTL)
	}
	_ = r.Set(ctx, write("ns1:abc", `{"b":2}`, asked(5.0)))
	if got := mr.TTL("litellm.caching:ns1:abc"); got != 5*time.Second {
		t.Errorf("TTL under a request namespace = %v, want 5s", got)
	}
	// a Messages response is written to Redis alone
	only := write("litellm.caching:only", `{"c":3}`, domain.TTL{})
	only.RedisOnly = true
	_ = r.Set(ctx, only)
	if _, ok, _ := r.local.Get(ctx, only.Key, domain.TTL{}); ok {
		t.Error("a write to Redis alone reached the process's layer")
	}

	// another process reads it from Redis, then from its own layer once Redis is gone
	other := NewRedis(client, Defaults{})
	if v, ok, err := other.Get(ctx, "litellm.caching:abc", domain.TTL{}); err != nil || !ok || string(v) != `{"a":1}` {
		t.Fatalf("Get from Redis = %q, %v, %v", v, ok, err)
	}
	mr.Close()
	if v, ok, _ := other.Get(ctx, "litellm.caching:abc", domain.TTL{}); !ok || string(v) != `{"a":1}` {
		t.Fatalf("Get from the process layer with Redis down = %q, %v", v, ok)
	}
	if _, ok, err := other.Get(ctx, "litellm.caching:missing", domain.TTL{}); ok || err == nil {
		t.Fatalf("Get of a key only Redis could have = %v, %v; want a miss with the error", ok, err)
	}
}

// TestRedisTTLs is how long LiteLLM v1.113.0 kept a response in the process and in Redis, read from
// its InMemoryCache's ttl_dict and by PTTL after acompletion with each setting: in seconds, 0 for
// not kept and never for no expiry.
func TestRedisTTLs(t *testing.T) {
	t.Parallel()
	never := math.Inf(1)
	settings := func(ttl int) domain.Settings { return domain.Settings{TTL: time.Duration(ttl) * time.Second} }
	cache := func(ttl any) map[string]any { return map[string]any{"cache": map[string]any{"ttl": ttl}} }
	for _, tt := range []struct {
		name            string
		s               domain.Settings
		d               Defaults
		bodies          []map[string]any
		inProcess, inRD float64
	}{
		{name: "default", inProcess: 600, inRD: 60},
		{name: "ttl", s: settings(5), inProcess: 5, inRD: 5},
		{name: "default_in_memory_ttl", d: Defaults{InProcess: 7 * time.Second}, inProcess: 7, inRD: 7},
		{name: "default_redis_ttl", d: Defaults{Redis: 7 * time.Second}, inProcess: 600, inRD: 7},
		{name: "both defaults", d: Defaults{InProcess: 7 * time.Second, Redis: 9 * time.Second}, inProcess: 7, inRD: 7},
		{name: "default_in_memory_ttl and ttl", s: settings(9), d: Defaults{InProcess: 7 * time.Second}, inProcess: 9, inRD: 9},
		{name: "5", bodies: []map[string]any{cache(json.Number("5"))}, inProcess: 5, inRD: 5},
		{name: "5.9", bodies: []map[string]any{cache(json.Number("5.9"))}, inProcess: 5.9, inRD: 5},
		{name: "'5'", bodies: []map[string]any{cache("5")}, inProcess: 5, inRD: 5},
		{name: "'5.9'", bodies: []map[string]any{cache("5.9")}, inProcess: 5.9, inRD: 60},
		{name: "'abc'", bodies: []map[string]any{cache("abc")}, inProcess: never},
		{name: "null", bodies: []map[string]any{cache(nil)}, inProcess: 600, inRD: 60},
		{name: "null over the settings", s: settings(3), d: Defaults{InProcess: 7 * time.Second},
			bodies: []map[string]any{cache(nil)}, inProcess: 600, inRD: 60},
		{name: "0", bodies: []map[string]any{cache(json.Number("0"))}},
		{name: "-1", bodies: []map[string]any{cache(json.Number("-1"))}},
		{name: "0.5", bodies: []map[string]any{cache(json.Number("0.5"))}, inProcess: 0.5},
		{name: "true", bodies: []map[string]any{cache(true)}, inProcess: 1, inRD: 1},
		{name: "a list", bodies: []map[string]any{cache([]any{json.Number("1")})}, inProcess: never},
		{name: "'nan'", bodies: []map[string]any{cache("nan")}, inProcess: never, inRD: 60},
		{name: "'1e400'", bodies: []map[string]any{cache("1e400")}, inProcess: never, inRD: 60},
		{name: "100 then 20", bodies: []map[string]any{cache(json.Number("100")), cache(json.Number("20"))}, inProcess: 20, inRD: 20},
		{name: "100 then none", bodies: []map[string]any{cache(json.Number("100")), {}}, inProcess: 100, inRD: 60},
		{name: "100 then the settings'", s: settings(5), bodies: []map[string]any{cache(json.Number("100")), {}}, inProcess: 100, inRD: 5},
		{name: "100 then true", s: settings(5), bodies: []map[string]any{cache(json.Number("100")), cache(true)}, inProcess: 100, inRD: 1},
		{name: "the body's own", bodies: []map[string]any{{"ttl": json.Number("9")}}, inProcess: 9, inRD: 9},
		{name: "the settings' over the body's own", s: settings(5), bodies: []map[string]any{{"ttl": json.Number("9")}}, inProcess: 5, inRD: 5},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rd := &fakeRedis{}
			r := NewRedis(rd, tt.d)
			now := time.Unix(1_700_000_000, 0)
			r.local.now = func() time.Time { return now }
			if tt.bodies == nil {
				tt.bodies = []map[string]any{{}}
			}
			for _, body := range tt.bodies {
				_ = r.Set(ctx, domain.Write{Key: "k", Value: []byte("v"), TTL: tt.s.TTLFor(body)})
			}
			if got := rd.ttl.Seconds(); got != tt.inRD {
				t.Errorf("Redis keeps it %v s, want %v", got, tt.inRD)
			}
			has := func(after float64) bool {
				at := now
				r.local.now = func() time.Time { return at.Add(time.Duration(after * float64(time.Second))) }
				_, ok, _ := r.local.Get(ctx, "k", domain.TTL{})
				return ok
			}
			if tt.inProcess == never {
				if !has(1e6) {
					t.Error("the process's entry expired, want never")
				}
				return
			}
			if (tt.inProcess > 0 && !has(tt.inProcess-0.001)) || has(tt.inProcess+0.001) {
				t.Errorf("the process does not keep it %v s", tt.inProcess)
			}
		})
	}
}

// A copy of what Redis had is kept for the process's default, or the ttl of the request's own body.
func TestRedisCopies(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		d    Defaults
		fill domain.TTL
		want time.Duration
	}{
		{want: 600 * time.Second},
		{d: Defaults{InProcess: 7 * time.Second, Redis: 9 * time.Second}, want: 7 * time.Second},
		{d: Defaults{InProcess: 7 * time.Second}, fill: domain.BodyTTL(map[string]any{"ttl": 5.0}), want: 5 * time.Second},
	} {
		ctx := context.Background()
		r := NewRedis(&fakeRedis{value: "v"}, tt.d)
		now := time.Unix(1_700_000_000, 0)
		r.local.now = func() time.Time { return now }
		if v, ok, err := r.Get(ctx, "k", tt.fill); err != nil || !ok || string(v) != "v" {
			t.Fatalf("Get = %q, %v, %v", v, ok, err)
		}
		now = now.Add(tt.want - time.Millisecond)
		if _, ok, _ := r.local.Get(ctx, "k", domain.TTL{}); !ok {
			t.Errorf("%+v: the copy expired before %v", tt.d, tt.want)
		}
		now = now.Add(2 * time.Millisecond)
		if _, ok, _ := r.local.Get(ctx, "k", domain.TTL{}); ok {
			t.Errorf("%+v: the copy outlived %v", tt.d, tt.want)
		}
	}
}

// fakeRedis is a RedisClient holding one value.
type fakeRedis struct {
	value string
	ttl   time.Duration
}

func (f *fakeRedis) MGet(_ context.Context, keys []string) (map[string]string, error) {
	return map[string]string{keys[0]: f.value}, nil
}

func (f *fakeRedis) SetEX(_ context.Context, _, value string, ttl time.Duration) error {
	f.value, f.ttl = value, ttl
	return nil
}
