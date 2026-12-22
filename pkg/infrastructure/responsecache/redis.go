package responsecache

import (
	"context"
	"time"

	domain "github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
)

// RedisTTL is how long Redis keeps an entry when nothing names a ttl (RedisCache's default_ttl).
const RedisTTL = 60 * time.Second

// RedisClient is the part of a Redis store the cache uses (redisstore.Store, which prefixes the
// keys with its namespace).
type RedisClient interface {
	MGet(ctx context.Context, keys []string) (map[string]string, error)
	SetEX(ctx context.Context, key, value string, ttl time.Duration) error
}

// Defaults are the ttls of the settings for a write or a copy that names none; 0 for LiteLLM's own.
type Defaults struct {
	// InProcess (default_in_memory_ttl) is the ttl of whatever goes through the process's layer, and
	// so of what it writes to Redis too.
	InProcess time.Duration
	// Redis (default_redis_ttl) is the ttl of a write to Redis without one: RedisTTL for 0.
	Redis time.Duration
}

// Redis keeps entries in Redis, under an in-process layer as LiteLLM's DualCache does: a lookup
// reads the process first, then Redis, and keeps what Redis had in the process too; a write goes
// to both. The process keeps an entry for the write's ttl or, without one, for MemoryTTL, both a
// write and a copy of what Redis had: longer than Redis does (60 seconds), so an entry may be served
// after it expired in Redis or was deleted there.
type Redis struct {
	client   RedisClient
	local    *Memory
	defaults Defaults
}

// NewRedis is a store in client.
func NewRedis(client RedisClient, defaults Defaults) *Redis {
	if defaults.Redis <= 0 {
		defaults.Redis = RedisTTL
	}
	return &Redis{client: client, local: NewMemory(), defaults: defaults}
}

// layered is the ttl of a write or a copy through the process's layer: default_in_memory_ttl when
// there is none.
func (r *Redis) layered(t domain.TTL) domain.TTL {
	if !t.Given && r.defaults.InProcess > 0 {
		return domain.Seconds(r.defaults.InProcess)
	}
	return t
}

// Get returns the value under key from the process or Redis. A Redis error is returned with no
// value.
func (r *Redis) Get(ctx context.Context, key string, fill domain.TTL) ([]byte, bool, error) {
	if v, ok, _ := r.local.Get(ctx, key, fill); ok {
		return v, true, nil
	}
	got, err := r.client.MGet(ctx, []string{key})
	if err != nil {
		return nil, false, err
	}
	v, ok := got[key]
	if !ok {
		return nil, false, nil
	}
	if err := r.local.Set(ctx, domain.Write{Key: key, Value: []byte(v), TTL: r.layered(fill)}); err != nil {
		return nil, false, err
	}
	return []byte(v), true, nil
}

// Set keeps a value in the process, unless it is for Redis alone, and in Redis.
func (r *Redis) Set(ctx context.Context, w domain.Write) error {
	if !w.RedisOnly {
		w.TTL = r.layered(w.TTL)
		if err := r.local.Set(ctx, w); err != nil {
			return err
		}
	}
	ttl, err := w.TTL.InRedis(r.defaults.Redis)
	if err != nil {
		return err
	}
	return r.client.SetEX(ctx, w.Key, string(w.Value), ttl)
}
