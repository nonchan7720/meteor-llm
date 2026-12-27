package config_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisstore"
)

// The response cache is LiteLLM's: on only with cache: true; in the Redis of the environment
// without cache_params, in the process with cache_params and no type.
func TestResponseCache(t *testing.T) {
	t.Parallel()
	defaults := responsecache.Settings{Mode: responsecache.ModeDefaultOn, CallTypes: responsecache.DefaultCallTypes,
		MaxMessages: responsecache.DefaultMaxMessages}
	cases := []struct {
		name, settings string
		env            map[string]string
		want           *responsecache.Settings
		redis          *redisstore.Options
		inProcess, ttl time.Duration
	}{
		{name: "off", settings: "cache: false"},
		{name: "unset"},
		{name: "environment Redis", settings: "cache: true",
			env:  map[string]string{"REDIS_HOST": "r", "REDIS_PORT": "6380", "REDIS_PASSWORD": "pw", "REDIS_DB": "2"},
			want: &defaults, redis: &redisstore.Options{Addr: "r:6380", Password: "pw", DB: 2}},
		{name: "local", settings: "cache: true\n  cache_params: {ttl: 30}", env: map[string]string{"REDIS_HOST": "r"},
			want: &responsecache.Settings{Mode: responsecache.ModeDefaultOn, TTL: 30 * time.Second,
				CallTypes: responsecache.DefaultCallTypes, MaxMessages: 4}},
		{name: "redis", settings: `cache: true
  cache_params:
    type: redis
    host: cache
    port: 6390
    password: secret
    namespace: litellm.caching
    mode: default_off
    ttl: 600
    default_in_redis_ttl: 120
    default_redis_ttl: 30
    max_messages: null
    supported_call_types: [acompletion, anthropic_messages, aresponses]
    excluded_call_types: [acompletion]`,
			env: map[string]string{"REDIS_URL": "redis://ignored"},
			want: &responsecache.Settings{Mode: responsecache.ModeDefaultOff, TTL: 120 * time.Second, Namespace: "litellm.caching",
				CallTypes: []string{"anthropic_messages", "aresponses"}, MaxMessages: -1},
			redis: &redisstore.Options{Addr: "cache:6390", Password: "secret", Namespace: "litellm.caching"},
			ttl:   30 * time.Second},
		{name: "redis with the process's ttl", settings: "cache: true\n  cache_params: {type: redis, host: r, default_in_memory_ttl: 90}",
			want: &defaults, redis: &redisstore.Options{Addr: "r:6379"}, inProcess: 90 * time.Second},
		{name: "redis with redis-py's arguments", settings: "cache: true\n  cache_params: {type: redis, host: r, max_connections: 3, client_name: cn, redis_flush_size: null}",
			env:  map[string]string{"REDIS_HEALTH_CHECK_INTERVAL": "3"},
			want: &defaults, redis: &redisstore.Options{Addr: "r:6379", MaxConnections: 3, ClientName: "cn", HealthCheck: 3 * time.Second}},
		{name: "redis URL from the environment", settings: "cache: true\n  cache_params: {type: redis}",
			env:  map[string]string{"REDIS_URL": "rediss://u:p@r:1/3", "REDIS_PASSWORD": "dropped"},
			want: &defaults, redis: &redisstore.Options{URL: "rediss://u:p@r:1/3"}},
	}
	for _, c := range cases {
		cfg := load(t, "model_list: []\nlitellm_settings:\n  "+orEmptySettings(c.settings)+"\n")
		got, err := cfg.ResponseCache(env(c.env))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if c.want == nil {
			if got != nil {
				t.Errorf("%s: %+v, want no cache", c.name, got)
			}
			continue
		}
		if got == nil || !reflect.DeepEqual(got.Settings, *c.want) || !reflect.DeepEqual(got.Redis, c.redis) ||
			got.InProcessTTL != c.inProcess || got.RedisTTL != c.ttl {
			t.Errorf("%s: %+v (redis %+v), want %+v (redis %+v, default ttls %v and %v)", c.name, got, redisOf(got), *c.want, c.redis, c.inProcess, c.ttl)
		}
	}
}

func orEmptySettings(s string) string {
	if s == "" {
		return "drop_params: true"
	}
	return s
}

func redisOf(rc *config.ResponseCache) *redisstore.Options {
	if rc == nil {
		return nil
	}
	return rc.Redis
}

func TestResponseCacheErrors(t *testing.T) {
	t.Parallel()
	for _, params := range []string{
		"{type: s3}", "{type: memcached}", "{type: local, mode: sometimes}", "{type: local, ttl: 0}",
		"{type: redis, redis_startup_nodes: []}", "{type: redis}", "{type: redis, host: h, foo: 1}",
	} {
		cfg := load(t, "model_list: []\nlitellm_settings: {cache: true, cache_params: "+params+"}\n")
		if got, err := cfg.ResponseCache(env(nil)); err == nil {
			t.Errorf("%s: %+v, want an error", params, got)
		}
	}
	cfg := load(t, "model_list: []\nlitellm_settings: {cache: true, cache_params: {type: local, host: h, similarity_threshold: 0.8}}\n")
	got, err := cfg.ResponseCache(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Warnings) != 2 || !slices.ContainsFunc(got.Warnings, func(w string) bool { return strings.Contains(w, "similarity_threshold") }) {
		t.Errorf("warnings = %v", got.Warnings)
	}
}
