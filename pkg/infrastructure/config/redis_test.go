package config_test

import (
	"reflect"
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
// Redis REDIS_URL or REDIS_HOST names, if it answers.
func TestRedis(t *testing.T) {
	t.Parallel()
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
		// a URL names TLS by its scheme alone; its password and db are its own, a username it may leave out
		{"url and the rest", `{redis_url: "redis://h:1/0", redis_password: p, cache_kwargs: {ssl: true}}`,
			map[string]string{"REDIS_SSL": "true", "REDIS_USERNAME": "u", "REDIS_PASSWORD": "e", "REDIS_DB": "3"},
			&config.Redis{Options: redisstore.Options{URL: "redis://h:1/0", Username: "u"}}},
		{"cache_kwargs", `{redis_host: r, redis_port: "6379", cache_kwargs: {namespace: litellm, ssl: true, password: kw, socket_timeout: 2.5}}`,
			map[string]string{"REDIS_SSL": "false"},
			&config.Redis{Options: redisstore.Options{Addr: "r:6379", Password: "kw", TLS: true, Namespace: "litellm", Timeout: 2500 * time.Millisecond}}},
		// RedisCache passes its own socket_timeout (5 s): REDIS_SOCKET_TIMEOUT does not reach it
		{"socket timeout from env", `{redis_host: r, redis_port: 1}`, map[string]string{"REDIS_SOCKET_TIMEOUT": "1"},
			&config.Redis{Options: redisstore.Options{Addr: "r:1"}}},
		// LiteLLM reads REDIS_SSL as true for true, 1 and yes alone, and anything else as false
		{"ssl words", `{redis_host: r, redis_port: 1}`, map[string]string{"REDIS_SSL": "on"},
			&config.Redis{Options: redisstore.Options{Addr: "r:1"}}},
		{"ssl yes", `{redis_host: r, redis_port: 1, cache_kwargs: {ssl: "Yes"}}`, nil,
			&config.Redis{Options: redisstore.Options{Addr: "r:1", TLS: true}}},
		// connection tuning meteor-llm has no equivalent of is left out, with a warning
		{"other cache_kwargs", `{redis_host: r, redis_port: 1, cache_kwargs: {max_connections: 3}}`, nil,
			&config.Redis{Options: redisstore.Options{Addr: "r:1"}, Warnings: []string{"router_settings.cache_kwargs.max_connections is not supported: left out"}}},
		{"env host", ``, map[string]string{"REDIS_HOST": "e", "REDIS_PASSWORD": "p", "REDIS_SSL": "True"},
			&config.Redis{Options: redisstore.Options{Addr: "e:6379", Password: "p", TLS: true}, Inferred: true}},
		{"env url", ``, map[string]string{"REDIS_URL": "redis://e:7/1"},
			&config.Redis{Options: redisstore.Options{URL: "redis://e:7/1"}, Inferred: true}},
		// redis-py takes the URL over the host
		{"env url and host", ``, map[string]string{"REDIS_URL": "redis://e:7/1", "REDIS_HOST": "h"},
			&config.Redis{Options: redisstore.Options{URL: "redis://e:7/1"}, Inferred: true}},
	} {
		cfg := load(t, "model_list: []\nrouter_settings: "+orEmpty(tc.settings)+"\n")
		got, err := cfg.Redis(env(tc.env))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
		if keys := cfg.UnsupportedKeys(); len(keys) != 0 {
			t.Errorf("%s: unsupported %v", tc.name, keys)
		}
	}
}

// What meteor-llm cannot connect to (a cluster, Sentinel), when the config names it, is an error,
// not a Redis left unshared.
func TestRedisUnsupported(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		settings string
		env      map[string]string
	}{
		{`{redis_host: r, redis_port: 1, cache_kwargs: {startup_nodes: [{host: a, port: 1}]}}`, nil},
		{`{redis_host: r, redis_port: 1, cache_kwargs: {sentinel_nodes: [[a, 1]]}}`, nil},
		{`{redis_host: r, redis_port: nope}`, nil},
		// LiteLLM's router builds a cluster from REDIS_CLUSTER_NODES even next to a host
		{`{redis_host: r, redis_port: 1}`, map[string]string{"REDIS_CLUSTER_NODES": `[{"host": "a", "port": 1}]`}},
		{`{redis_url: "redis://r:1"}`, map[string]string{"REDIS_SENTINEL_NODES": `[["a", 1]]`}},
	} {
		cfg := load(t, "model_list: []\nrouter_settings: "+tc.settings+"\n")
		if got, err := cfg.Redis(env(tc.env)); err == nil {
			t.Errorf("%s: %+v, want an error", tc.settings, got)
		}
	}
}

// A Redis only the environment names, which meteor-llm cannot use, leaves the state in the process
// (with a warning) instead of stopping the proxy, as LiteLLM's inferred coordination Redis does.
// So does a coordination Redis LiteLLM would take over the variables, which meteor-llm does not read.
func TestRedisInferredUnusable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		config string
		env    map[string]string
	}{
		{"", map[string]string{"REDIS_CLUSTER_NODES": "[]"}},
		{"", map[string]string{"REDIS_HOST": "h", "REDIS_DB": "x"}},
		{"general_settings: {coordination_redis: {host: c}}\n", map[string]string{"REDIS_HOST": "h"}},
		{"general_settings: {coordination_redis: {host: c}}\n", nil},
	} {
		cfg := load(t, "model_list: []\n"+tc.config)
		got, err := cfg.Redis(env(tc.env))
		if err != nil || got == nil || !got.Inferred || got.Unusable == nil {
			t.Errorf("%q %v: %+v, %v; want an inferred Redis that is not usable", tc.config, tc.env, got, err)
		}
	}
	// the Redis of the response cache is LiteLLM's coordination Redis
	cfg := load(t, "model_list: []\nlitellm_settings: {cache: true}\n")
	if got, err := cfg.Redis(env(map[string]string{"REDIS_HOST": "h"})); err != nil || got == nil || got.Inferred || got.Options.Addr != "h:6379" {
		t.Errorf("redis cache: %+v, %v; want the cache's Redis", got, err)
	}
	// a cache in S3 is not LiteLLM's coordination Redis: the variables name it
	cfg = load(t, "model_list: []\nlitellm_settings: {cache: true, cache_params: {type: s3}}\n")
	if got, err := cfg.Redis(env(map[string]string{"REDIS_HOST": "h"})); err != nil || got == nil || got.Unusable != nil {
		t.Errorf("s3 cache: %+v, %v", got, err)
	}
}

func orEmpty(s string) string {
	if s == "" {
		return "{}"
	}
	return s
}

// What the proxy itself remembers is shared through the coordination Redis, never the router's own;
// LiteLLM does not ask whether one the variables name answers when the responses are cached elsewhere.
func TestCoordinationRedis(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, config string
		env          map[string]string
		want         *config.Redis
	}{
		{"the router's own", "router_settings: {redis_host: r, redis_port: 1}\n", nil, nil},
		{"the router's own and the variables", "router_settings: {redis_host: r, redis_port: 1}\n", map[string]string{"REDIS_HOST": "e"},
			&config.Redis{Options: redisstore.Options{Addr: "e:6379"}, Inferred: true}},
		{"the router's own and the cache", "router_settings: {redis_url: 'redis://r:1'}\nlitellm_settings: {cache: true, cache_params: {type: redis, host: c, port: 2}}\n", nil,
			&config.Redis{Options: redisstore.Options{Addr: "c:2"}}},
		{"a local cache", "litellm_settings: {cache: true, cache_params: {type: local}}\n", map[string]string{"REDIS_HOST": "e"},
			&config.Redis{Options: redisstore.Options{Addr: "e:6379"}, Inferred: true, Unchecked: true}},
	} {
		got, err := load(t, "model_list: []\n"+tc.config).CoordinationRedis(env(tc.env))
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
	}
}
