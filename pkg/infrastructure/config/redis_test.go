package config_test

import (
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisstore"
)

// env is a fake environment.
func env(vars map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := vars[name]
		return v, ok
	}
}

// The router shares its state through the Redis router_settings names (a URL, or a host and a
// port), with cache_kwargs over it and the REDIS_* variables under it; without one, through the
// Redis REDIS_HOST or REDIS_URL names, if it answers.
func TestRedis(t *testing.T) {
	for _, tc := range []struct {
		name     string
		settings string
		env      map[string]string
		want     *config.Redis
	}{
		{"none", ``, nil, nil},
		{"a host without a port", `{redis_host: r}`, nil, nil},
		{"host and port", `{redis_host: r, redis_port: 6380, redis_password: p, redis_db: 2}`,
			map[string]string{"REDIS_PASSWORD": "env", "REDIS_USERNAME": "u", "REDIS_URL": "redis://ignored"},
			&config.Redis{Options: redisstore.Options{Addr: "r:6380", Username: "u", Password: "p", DB: 2}}},
		{"url", `{redis_url: "rediss://h:1/0"}`, nil, &config.Redis{Options: redisstore.Options{URL: "rediss://h:1/0"}}},
		{"cache_kwargs", `{redis_host: r, redis_port: "6379", cache_kwargs: {namespace: litellm, ssl: true, password: kw, socket_timeout: 2.5}}`,
			map[string]string{"REDIS_SSL": "false"},
			&config.Redis{Options: redisstore.Options{Addr: "r:6379", Password: "kw", TLS: true, Namespace: "litellm", Timeout: 2500 * time.Millisecond}}},
		{"env host", ``, map[string]string{"REDIS_HOST": "e", "REDIS_PASSWORD": "p", "REDIS_SSL": "True"},
			&config.Redis{Options: redisstore.Options{Addr: "e:6379", Password: "p", TLS: true}, Inferred: true}},
		{"env url", ``, map[string]string{"REDIS_URL": "redis://e:7/1"},
			&config.Redis{Options: redisstore.Options{URL: "redis://e:7/1"}, Inferred: true}},
	} {
		cfg := load(t, "model_list: []\nrouter_settings: "+orEmpty(tc.settings)+"\n")
		got, err := cfg.Redis(env(tc.env))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
		if keys := cfg.UnsupportedKeys(); len(keys) != 0 {
			t.Errorf("%s: unsupported %v", tc.name, keys)
		}
	}
}

// What meteor-llm cannot connect to (a cluster, Sentinel, a cache_kwargs it does not know) is an
// error, not a Redis left unshared.
func TestRedisUnsupported(t *testing.T) {
	for _, settings := range []string{
		`{redis_host: r, redis_port: 1, cache_kwargs: {startup_nodes: [{host: a, port: 1}]}}`,
		`{redis_host: r, redis_port: 1, cache_kwargs: {sentinel_nodes: [[a, 1]]}}`,
		`{redis_host: r, redis_port: 1, cache_kwargs: {max_connections: 3}}`,
		`{redis_host: r, redis_port: nope}`,
	} {
		cfg := load(t, "model_list: []\nrouter_settings: "+settings+"\n")
		if got, err := cfg.Redis(env(nil)); err == nil {
			t.Errorf("%s: %+v, want an error", settings, got)
		}
	}
	cfg := load(t, "model_list: []\n")
	if got, err := cfg.Redis(env(map[string]string{"REDIS_CLUSTER_NODES": "[]"})); err == nil {
		t.Errorf("REDIS_CLUSTER_NODES: %+v, want an error", got)
	}
}

func orEmpty(s string) string {
	if s == "" {
		return "{}"
	}
	return s
}
