package responsecache

import (
	"context"
	"time"
)

// RedisTTL is how long Redis keeps an entry when neither the call nor the settings name a ttl
// (RedisCache's default_ttl).
const RedisTTL = 60 * time.Second

// RedisClient is the part of a Redis store the cache uses (redisstore.Store, which prefixes the
// keys with its namespace).
type RedisClient interface {
	MGet(ctx context.Context, keys []string) (map[string]string, error)
	SetEX(ctx context.Context, key, value string, ttl time.Duration) error
}

// Redis keeps entries in Redis, under an in-process layer as LiteLLM's DualCache does: a lookup
// reads the process first, then Redis, and keeps what Redis had in the process too; a write goes
// to both. Unlike LiteLLM's layer (600 seconds), the process keeps an entry no longer than Redis
// does, so an entry is not served after it expired in Redis.
type Redis struct {
	client RedisClient
	local  *Memory
	ttl    time.Duration
}

// NewRedis is a store in client whose entries live ttl by default (RedisTTL for 0).
func NewRedis(client RedisClient, ttl time.Duration) *Redis {
	if ttl <= 0 {
		ttl = RedisTTL
	}
	return &Redis{client: client, local: NewMemory(ttl), ttl: ttl}
}

// Get returns the value under key from the process or Redis. A Redis error is returned with no
// value.
func (r *Redis) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if v, ok, _ := r.local.Get(ctx, key); ok {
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
	_ = r.local.Set(ctx, key, []byte(v), 0)
	return []byte(v), true, nil
}

// Set keeps value under key in the process and in Redis, for ttl (the default for 0).
func (r *Redis) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = r.ttl
	}
	_ = r.local.Set(ctx, key, value, ttl)
	return r.client.SetEX(ctx, key, string(value), ttl)
}
