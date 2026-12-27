package config_test

import (
	"crypto/tls"
	"math"
	"reflect"
	"strings"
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
		// a port or a db that is no number is redis-py's default
		{"port and db words", `{redis_host: r, redis_port: nope, redis_db: x}`, nil,
			&config.Redis{Options: redisstore.Options{Addr: "r:6379"}}},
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
		{"", map[string]string{"REDIS_HOST": "h", "REDIS_MAX_CONNECTIONS": "-1"}},
		{"", map[string]string{"REDIS_HOST": "h", "REDIS_URL": ""}},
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

// LiteLLM hands cache_kwargs to redis-py, each argument also from the variable REDIS_ and its name.
// What each value does was read off LiteLLM's pool on a Redis (CLIENT LIST and the answers).
func TestRedisCacheKwargs(t *testing.T) {
	t.Parallel()
	const host, url = `redis_host: r, redis_port: 1`, `redis_url: "redis://r:1"`
	type o = redisstore.Options
	text := func(s string) *string { return &s }
	sec := time.Second
	for _, tc := range []struct {
		redis  string
		kwargs string
		env    map[string]string
		want   o
	}{
		{host, `max_connections: 3`, nil, o{MaxConnections: 3}},
		{host, `max_connections: "3"`, nil, o{MaxConnections: 3}},
		{host, `max_connections: x`, nil, o{}},
		// a number of Python's has no largest
		{host, `max_connections: "99999999999999999999999"`, nil, o{MaxConnections: math.MaxInt}},
		{host, `max_connections: 0`, nil, o{MaxConnections: -1}},
		{host, `max_connections: null`, nil, o{MaxConnections: -1}},
		{url, `max_connections: null`, nil, o{}},
		{host, `max_connections: true`, nil, o{MaxConnections: 1}},
		{host, ``, map[string]string{"REDIS_MAX_CONNECTIONS": "3"}, o{MaxConnections: 3}},
		{host, `client_name: cn`, map[string]string{"REDIS_CLIENT_NAME": "en"}, o{ClientName: "cn"}},
		{host, `client_name: null`, map[string]string{"REDIS_CLIENT_NAME": "en"}, o{}},
		{host, ``, map[string]string{"REDIS_CLIENT_NAME": "en"}, o{ClientName: "en"}},
		{host, `client_name: 7`, nil, o{ClientName: "7"}},
		{host, `client_name: 1.5`, nil, o{ClientName: "1.5"}},
		{url, `client_name: cn`, nil, o{ClientName: "cn"}},
		{host, `lib_name: ln`, nil, o{LibName: text("ln")}},
		{host, `lib_name: null`, nil, o{LibName: text("")}},
		{host, `lib_version: 5`, nil, o{LibVersion: text("5")}},
		{host, `lib_name: 5, lib_version: ""`, nil, o{LibName: text("5"), LibVersion: text("")}},
		{host, `protocol: "2"`, nil, o{Protocol: 2}},
		{host, `protocol: 3`, nil, o{Protocol: 3}},
		{host, `protocol: "3.0"`, nil, o{}},
		{host, `health_check_interval: 5`, nil, o{HealthCheck: 5 * sec}},
		{host, `health_check_interval: 0.5`, nil, o{HealthCheck: sec / 2}},
		{host, `health_check_interval: "0.5"`, nil, o{}},
		{host, `health_check_interval: 99999999999, socket_timeout: 1.0e+20`, nil, o{HealthCheck: 876000 * time.Hour, Timeout: 876000 * time.Hour}},
		{host, `retry_on_timeout: true`, nil, o{Retry: true}},
		{host, `retry_on_timeout: x`, nil, o{}},
		{host, `retry_on_timeout: true, retry_on_error: []`, nil, o{Retry: true}},
		{host, `retry_on_timeout: true, retry_on_error: [TimeoutError]`, nil, o{}},
		{host, `retry_on_error: null`, nil, o{}},
		{host, `retry_on_error: x`, nil, o{}},
		{host, `socket_keepalive: "false"`, nil, o{}},
		{host, `socket_keepalive: true, socket_keepalive_options: null`, nil, o{KeepAlive: true}},
		{host, `socket_keepalive_options: {"4": 30}`, nil, o{}},
		{host, `socket_connect_timeout: 1`, nil, o{ConnectTimeout: sec}},
		{host, `socket_connect_timeout: x`, nil, o{}},
		{host, `socket_connect_timeout: null`, nil, o{}},
		{host, `socket_timeout: x`, nil, o{}},
		{host, `socket_timeout: null`, map[string]string{"REDIS_SOCKET_TIMEOUT": "2"}, o{Timeout: 2 * sec}},
		{host, `db: "2"`, nil, o{DB: 2}},
		{host, `db: null`, map[string]string{"REDIS_DB": "3"}, o{}},
		{host, `username: null, password: null`, map[string]string{"REDIS_USERNAME": "u", "REDIS_PASSWORD": "p"}, o{Password: "p"}},
		{host, `password: 5`, nil, o{Password: "5"}},
		{host, `decode_responses: true, encoding: UTF8, encoding_errors: ignore, redis_flush_size: 10`, nil, o{}},
		{host, `aws_iam_auth: false, azure_redis_ad_token: false, gcp_service_account: null, credential_provider: null, startup_nodes: null`, nil, o{}},
		// what redis-py 5.3.1 does not know is no variable of LiteLLM's either
		{host, ``, map[string]string{"REDIS_LEGACY_RESPONSES": "x", "REDIS_SOCKET_READ_SIZE": "x"}, o{}},
		{host, ``, map[string]string{"REDIS_CONNECTION_POOL_TIMEOUT": "2"}, o{PoolTimeout: 2 * sec}},
		// next to a URL, or without ssl, what only the other connection takes is not used
		{url, `unix_socket_path: /x, foo: 1, db: 4, host: h, single_connection_client: true, ssl_cert_reqs: none, driver_info: x, ssl_ca_path: /x`, nil, o{}},
		{url, `socket_read_size: 100, socket_type: x`, nil, o{}},
		// these LiteLLM's RedisCache takes itself, with a URL too
		{host, `namespace: n`, nil, o{Namespace: "n"}},
		{url, `namespace: n, redis_flush_size: 10`, nil, o{Namespace: "n"}},
		{url, `namespace: null, startup_nodes: [], sentinel_nodes: null, service_name: m`, nil, o{}},
		{host, `ssl_cert_reqs: none, ssl_ca_certs: /x, ssl_ciphers: x`, nil, o{}},
		{host, `ssl: true, ssl_cert_reqs: none, ssl_check_hostname: false`, nil, o{TLS: true, TLSOptions: &redisstore.TLSOptions{NoVerify: true}}},
		{host, `ssl: true, ssl_check_hostname: "yes"`, nil, o{TLS: true}},
		// the host's name is checked unless the config says not to
		{host, `ssl: true, ssl_check_hostname: null`, nil, o{TLS: true}},
		{host, `ssl: true, ssl_check_hostname: ""`, nil, o{TLS: true}},
		{host, `ssl: true, ssl_check_hostname: false`, nil, o{TLS: true, TLSOptions: &redisstore.TLSOptions{AnyHost: true}}},
		{host, `ssl: true, ssl_check_hostname: "false"`, nil, o{TLS: true, TLSOptions: &redisstore.TLSOptions{AnyHost: true}}},
		{host, `ssl: true`, map[string]string{"REDIS_SSL_CHECK_HOSTNAME": "false"}, o{TLS: true, TLSOptions: &redisstore.TLSOptions{AnyHost: true}}},
		{host, `ssl: true, ssl_cert_reqs: none`, nil, o{TLS: true, TLSOptions: &redisstore.TLSOptions{NoVerify: true}}},
		{host, `ssl: true, ssl_cert_reqs: null`, nil, o{TLS: true, TLSOptions: &redisstore.TLSOptions{NoVerify: true}}},
		{host, `ssl: true, ssl_cert_reqs: optional, ssl_ca_certs: /ca, ssl_certfile: /c, ssl_keyfile: /k, ssl_min_version: 772`, nil,
			o{TLS: true, TLSOptions: &redisstore.TLSOptions{CAFile: "/ca", CertFile: "/c", KeyFile: "/k", MinVersion: tls.VersionTLS13}}},
		{host, `ssl: true, ssl_certfile: /c`, nil, o{TLS: true}},
		{host, `ssl: true`, map[string]string{"REDIS_SSL_CERT_REQS": "none"}, o{TLS: true, TLSOptions: &redisstore.TLSOptions{NoVerify: true}}},
	} {
		if tc.redis == url {
			tc.want.URL = "redis://r:1"
		} else {
			tc.want.Addr = "r:1"
		}
		cfg := load(t, "model_list: []\nrouter_settings: {"+tc.redis+", cache_kwargs: {"+tc.kwargs+"}}\n")
		got, err := cfg.Redis(env(tc.env))
		if err != nil {
			t.Errorf("%s %v: %v", tc.kwargs, tc.env, err)
			continue
		}
		if !reflect.DeepEqual(got.Options, tc.want) || len(got.Warnings) != 0 {
			t.Errorf("%s %s %v: %+v, want %+v", tc.redis, tc.kwargs, tc.env, got, tc.want)
		}
	}
}

// The options of a URL win over the arguments, and its path names a database by its digits.
func TestRedisURLOptions(t *testing.T) {
	t.Parallel()
	type o = redisstore.Options
	name := "A"
	for _, tc := range []struct {
		url    string
		kwargs string
		want   o
		fails  bool
	}{
		{url: "redis://r:1/x", want: o{URL: "redis://r:1"}},
		{url: "redis://r:1/1/2", want: o{URL: "redis://r:1/12"}},
		{url: "redis://r:1/2?db=3", want: o{URL: "redis://r:1/3"}},
		{url: "redis://:p@r:1?client_name=q&max_connections=3&protocol=3", kwargs: "client_name: k, max_connections: 7", want: o{URL: "redis://:p@r:1", ClientName: "q", MaxConnections: 3, Protocol: 3}},
		{url: "redis://r:1?lib_name=%2541&client_name=&health_check_interval=3&timeout=1.5", want: o{URL: "redis://r:1", LibName: &name, HealthCheck: 3 * time.Second, PoolTimeout: 1500 * time.Millisecond}},
		{url: "redis://r:1?socket_keepalive=no&retry_on_timeout=on&socket_connect_timeout=2", want: o{URL: "redis://r:1", Retry: true, ConnectTimeout: 2 * time.Second}},
		{url: "redis://r:1?host=h&port=2&password=p&username=u", want: o{URL: "redis://u:p@r:1"}},
		{url: "redis://?host=h&port=7000", want: o{URL: "redis://h:7000"}},
		{url: "redis://:p@/3?port=7000&host=h", want: o{URL: "redis://:p@h:7000/3"}},
		{url: "redis://?host=::1&port=7000", want: o{URL: "redis://[::1]:7000"}},
		{url: "redis://?host=h", want: o{URL: "redis://h:6379"}},
		{url: "redis://h?port=7000", want: o{URL: "redis://h:7000"}},
		{url: "redis://?port=7000", want: o{URL: "redis://:7000"}},
		{url: "redis://:7000?host=h", want: o{URL: "redis://h:7000"}},
		// a port of 0 is none to redis-py
		{url: "redis://h:0?port=7000", want: o{URL: "redis://h:7000"}},
		{url: "redis://h:0", want: o{URL: "redis://h:6379"}},
		{url: "redis://?host=h&port=x", fails: true},
		{url: "redis://u:p@r:1?password=q&username=v", want: o{URL: "redis://u:p@r:1"}},
		{url: "rediss://r:1?ssl_cert_reqs=none", want: o{URL: "rediss://r:1", TLSOptions: &redisstore.TLSOptions{NoVerify: true}}},
		{url: "rediss://r:1?ssl_check_hostname=true&ssl_ca_certs=/ca", want: o{URL: "rediss://r:1", TLSOptions: &redisstore.TLSOptions{CAFile: "/ca"}}},
		{url: "rediss://r:1?ssl_check_hostname=false", want: o{URL: "rediss://r:1", TLSOptions: &redisstore.TLSOptions{AnyHost: true}}},
		{url: "rediss://r:1?ssl_cert_reqs=none&ssl_check_hostname=true", fails: true},
		{url: "rediss://r:1", want: o{URL: "rediss://r:1"}},
		{url: "redis://r:1?ssl_cert_reqs=none", fails: true},
		{url: "redis://r:1?foo=1", fails: true},
		{url: "redis://r:1?protocol=x", fails: true},
		{url: "redis://r:1?socket_timeout=0", fails: true},
		{url: "rediss://r:1?ssl_min_version=772", fails: true},
	} {
		cfg := load(t, "model_list: []\nrouter_settings: {redis_url: \""+tc.url+"\", cache_kwargs: {"+tc.kwargs+"}}\n")
		got, err := cfg.Redis(env(nil))
		if err != nil {
			t.Errorf("%s: %v", tc.url, err)
			continue
		}
		if tc.fails != (got.Options.Fail != nil) || !tc.fails && !reflect.DeepEqual(got.Options, tc.want) {
			t.Errorf("%s: %+v, want %+v, failing %v", tc.url, got, tc.want, tc.fails)
		}
	}
	for _, url := range []string{"redis://r:1?max_connections=x", "redis://r:1?health_check_interval=1.5"} {
		cfg := load(t, "model_list: []\nrouter_settings: {redis_url: \""+url+"\"}\n")
		if got, err := cfg.Redis(env(nil)); err == nil {
			t.Errorf("%s: %+v, want an error", url, got)
		}
	}
}

// LiteLLM starts with these, and redis-py then fails every call: the state stays in the process.
func TestRedisCacheKwargsFail(t *testing.T) {
	t.Parallel()
	for _, kwargs := range []string{
		`protocol: 4`, `protocol: true`, `protocol: null`, `protocol: 3.0`, `client_name: true`, `client_name: [a]`, `lib_name: true`,
		`health_check_interval: -1`, `retry_on_error: 5`, `retry_on_timeout: true, retry_on_error: null`,
		`socket_keepalive: true, socket_keepalive_options: {"4": 30}`, `socket_connect_timeout: 0`, `socket_timeout: -1`,
		`socket_timeout: [a]`, `encoding: null`, `encoding_errors: null`, `unix_socket_path: null`,
		`single_connection_client: false`, `cache_config: null`, `connection_pool: null`, `charset: utf-8`, `errors: null`,
		`ssl_validate_ocsp: false`, `ssl_ca_path: /x`, `ssl: true, ssl_password: secret`, `db: -1`, `db: 2.0`, `db: true`,
		`port: 1.5`, `username: [a]`, `redis_connect_func: x`, `ssl: true, ssl_cert_reqs: NONE`,
		`ssl: true, ssl_cert_reqs: 0`, `ssl: true, ssl_cert_reqs: none, ssl_check_hostname: true`,
		`ssl: true, ssl_min_version: "772"`, `ssl: true, ssl_min_version: 5`, `ssl: true, ssl_ciphers: 5`,
	} {
		cfg := load(t, "model_list: []\nrouter_settings: {redis_host: r, redis_port: 1, cache_kwargs: {"+kwargs+"}}\n")
		got, err := cfg.Redis(env(nil))
		if err != nil || got.Options.Fail == nil || len(got.Warnings) == 0 || strings.Contains(got.Warnings[0], "secret") {
			t.Errorf("%s: %+v, %v; want a Redis whose calls fail", kwargs, got, err)
		}
	}
}

// LiteLLM does not start with these.
func TestRedisCacheKwargsErrors(t *testing.T) {
	t.Parallel()
	for _, kwargs := range []string{
		`max_connections: -1`, `max_connections: 2.5`, `max_connections: [a]`, `foo: 1`, `timeout: 3`, `ssl_foo: 1`,
		`auto_close_connection_pool: true`, `event_dispatcher: x`, `driver_info: null`, `maint_notifications_config: null`,
		`legacy_responses: false`, `socket_read_size: 100`, `metadata_resolver: null`, `ssl_include_verify_flags: [32]`,
		`retry_on_timeout: true, retry_on_error: x`,
		`socket_keepalive_options: {4: 30}`, `aws_iam_auth: true`, `sentinel_nodes: null`, `namespace: 5`, `namespace: 0`,
	} {
		cfg := load(t, "model_list: []\nrouter_settings: {redis_host: r, redis_port: 1, cache_kwargs: {"+kwargs+"}}\n")
		if got, err := cfg.Redis(env(nil)); err == nil {
			t.Errorf("%s: %+v, want an error", kwargs, got)
		}
	}
}

// An empty URL or host, as a variable that is set but empty gives, is not left out: LiteLLM refuses it, and
// a host next to such a URL is not the Redis it would have connected to.
func TestRedisEmptyTarget(t *testing.T) {
	t.Parallel()
	for _, settings := range []string{
		`router_settings: {redis_url: ""}`,
		`router_settings: {redis_url: "", redis_host: h, redis_port: 1, redis_password: hunter2}`,
		`router_settings: {redis_host: h, redis_port: 1, cache_kwargs: {url: ""}}`,
		`router_settings: {redis_url: "redis://r:1", cache_kwargs: {url: ""}}`,
		`router_settings: {redis_url: " "}`,
		`router_settings: {redis_url: "hunter2@h:1"}`,
		`router_settings: {redis_url: "REDIS://:hunter2@h:1"}`,
		`router_settings: {redis_host: "", redis_port: 1}`,
		`litellm_settings: {cache: true, cache_params: {type: redis, url: "", host: h, password: hunter2}}`,
		`router_settings: {redis_host: h, redis_port: 1, cache_kwargs: {host: ""}}`,
	} {
		cfg := load(t, "model_list: []\n"+settings+"\n")
		var err error
		if strings.HasPrefix(settings, "router") {
			_, err = cfg.Redis(env(nil))
		} else {
			_, err = cfg.ResponseCache(env(nil))
		}
		if err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: err = %v", settings, err)
		}
	}
	// but the cache starts with an empty host, and its calls fail
	cfg := load(t, `{model_list: [], litellm_settings: {cache: true, cache_params: {type: redis, host: ""}}}`)
	if got, err := cfg.ResponseCache(env(nil)); err != nil || got.Redis.Fail == nil {
		t.Errorf("a cache with an empty host: %+v, %v", got, err)
	}
	// cache_kwargs win over an empty URL, and an empty password hides the variable's
	cfg = load(t, `{model_list: [], router_settings: {redis_url: "", cache_kwargs: {url: "redis://r:1"}}}`)
	if got, err := cfg.Redis(env(nil)); err != nil || got == nil || got.Options != (redisstore.Options{URL: "redis://r:1"}) {
		t.Errorf("a URL of cache_kwargs: %+v, %v", got, err)
	}
	cfg = load(t, `{model_list: [], router_settings: {redis_host: r, redis_port: 1, redis_password: ""}}`)
	if got, err := cfg.Redis(env(map[string]string{"REDIS_PASSWORD": "p"})); err != nil || got.Options != (redisstore.Options{Addr: "r:1"}) {
		t.Errorf("an empty password: %+v, %v", got, err)
	}
}

// A cluster is the Redis LiteLLM connects to even next to a URL, and a URL of the environment gives way to
// a cluster or Sentinel of the settings.
func TestRedisClusterNextToURL(t *testing.T) {
	t.Parallel()
	nodes := `[{host: c, port: 1}]`
	for _, settings := range []string{
		`router_settings: {redis_url: "redis://r:1", cache_kwargs: {startup_nodes: ` + nodes + `}}`,
		`router_settings: {redis_url: "redis://r:1", cache_kwargs: {namespace: 5}}`,
		`router_settings: {redis_url: "redis://r:1", cache_kwargs: {sentinel_nodes: "x"}}`,
		`litellm_settings: {cache: true, cache_params: {type: redis, startup_nodes: ` + nodes + `}}`,
		`litellm_settings: {cache: true, cache_params: {type: redis, sentinel_nodes: [[s, 1]], service_name: m}}`,
	} {
		cfg := load(t, "model_list: []\n"+settings+"\n")
		vars := env(map[string]string{"REDIS_URL": "redis://e:1"})
		var err error
		if strings.HasPrefix(settings, "router") {
			_, err = cfg.Redis(vars)
		} else {
			_, err = cfg.ResponseCache(vars)
		}
		if err == nil || strings.Contains(err.Error(), "no host") {
			t.Errorf("%s: err = %v", settings, err)
		}
	}
	// next to a URL LiteLLM uses no Sentinel
	cfg := load(t, `{model_list: [], router_settings: {redis_url: "redis://r:1", cache_kwargs: {sentinel_nodes: [[s, 1]], service_name: m}}}`)
	got, err := cfg.Redis(env(nil))
	if err != nil || got.Options != (redisstore.Options{URL: "redis://r:1"}) || len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "sentinel_nodes") {
		t.Errorf("a Sentinel next to a URL: %+v, %v", got, err)
	}
}

// What meteor-llm has no equivalent of is left out, with a warning.
func TestRedisCacheKwargsUnsupported(t *testing.T) {
	t.Parallel()
	for _, kwargs := range []string{
		`gcp_service_account: s`, `azure_redis_ad_token: true`, `ssl: true, aws_iam_auth: true`, `encoding: latin-1`,
		`ssl: true, ssl_ciphers: DEFAULT`,
	} {
		cfg := load(t, "model_list: []\nrouter_settings: {redis_host: r, redis_port: 1, cache_kwargs: {"+kwargs+"}}\n")
		got, err := cfg.Redis(env(nil))
		if err != nil || len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "not supported") {
			t.Errorf("%s: %+v, %v; want a warning", kwargs, got, err)
		}
	}
}

func orEmpty(s string) string {
	if s == "" {
		return "{}"
	}
	return s
}
