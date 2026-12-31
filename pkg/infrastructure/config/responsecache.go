package config

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"slices"
	"strconv"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisstore"
)

// ResponseCache is the proxy's response cache (litellm_settings.cache and cache_params).
type ResponseCache struct {
	Settings responsecache.Settings
	// Redis is where the entries are kept; nil keeps them in the process.
	Redis *redisstore.Options
	// DefaultTTL is how long an entry lives when neither the request nor ttl names how long: the
	// in-process store's (default_in_memory_ttl) or Redis' (default_redis_ttl); 0 for the store's own.
	DefaultTTL time.Duration
	// Warnings are about the settings of a Redis cache that another has no use for.
	Warnings []string
	// LeftOut are the settings meteor-llm has no equivalent of. A key may be written in the place of one.
	LeftOut []string
}

// cacheTypes are the cache types LiteLLM knows (LiteLLMCacheType), and whether meteor-llm has them.
var cacheTypes = map[string]bool{
	"local": true, "redis": true, "redis-semantic": false, "valkey-semantic": false,
	"qdrant-semantic": false, "s3": false, "gcs": false, "azure-blob": false, "disk": false,
}

// cacheRedisKeys are the cache_params that connect to Redis.
var cacheRedisKeys = []string{"host", "port", "password", "url", "username", "db", "ssl", "socket_timeout"}

// ResponseCache is the response cache the config turns on, as LiteLLM's load_config and Cache read
// it, or nil without one. With no cache_params at all the entries are kept in the Redis REDIS_HOST,
// REDIS_PORT and REDIS_PASSWORD name; with cache_params and no type, in the process. env looks a
// variable up.
func (c *Config) ResponseCache(env func(string) (string, bool)) (*ResponseCache, error) {
	ls := c.LiteLLMSettings
	if !bool(ls.Cache) {
		return nil, nil
	}
	params := maps.Clone(ls.CacheParams)
	typ := "local"
	if len(params) == 0 {
		// LiteLLM's proxy fills in the Redis of the environment
		typ, params = "redis", map[string]any{}
		for k, name := range map[string]string{"host": "REDIS_HOST", "port": "REDIS_PORT", "password": "REDIS_PASSWORD"} {
			if v, ok := env(name); ok {
				params[k] = v
			}
		}
	}
	if v, ok := params["type"]; ok {
		s, ok := v.(string)
		supported, known := cacheTypes[s]
		switch {
		case !ok || !known:
			return nil, errors.New("litellm_settings.cache_params.type: not a cache type")
		case !supported:
			return nil, fmt.Errorf("litellm_settings.cache_params.type %s is not supported (local and redis are)", s)
		}
		typ = s
	}
	rc := &ResponseCache{Settings: responsecache.Settings{
		Mode: responsecache.ModeDefaultOn, CallTypes: responsecache.DefaultCallTypes, MaxMessages: responsecache.DefaultMaxMessages,
	}}
	s := &rc.Settings
	var errs []error
	fail := func(err error) { errs = append(errs, err) }
	for _, k := range slices.Sorted(maps.Keys(params)) {
		v := params[k]
		name := "litellm_settings.cache_params." + k
		switch k {
		case "type":
		case "mode":
			switch m := responsecache.Mode(fmt.Sprint(v)); m {
			case responsecache.ModeDefaultOn, responsecache.ModeDefaultOff:
				s.Mode = m
			default:
				fail(fmt.Errorf("%s: not default_on or default_off", name))
			}
		case "ttl":
			d, err := cacheSeconds(name, v)
			fail(err)
			s.TTL = d
		case "namespace":
			ns, err := redisText(name, v)
			fail(err)
			s.Namespace = ns
		case "supported_call_types":
			if v == nil {
				// None: every call type
				s.CallTypes = responsecache.DefaultCallTypes
				continue
			}
			list, err := cacheList(name, v)
			fail(err)
			s.CallTypes = list
		case "excluded_call_types":
		case "max_messages":
			if v == nil {
				s.MaxMessages = -1
				continue
			}
			n, err := redisInt(name, v)
			fail(err)
			s.MaxMessages = n
		case "default_in_memory_ttl", "default_in_redis_ttl", "default_redis_ttl":
		case "redis_startup_nodes":
			fail(fmt.Errorf("%s: a Redis cluster is not supported", name))
		default:
			if !slices.Contains(cacheRedisKeys, k) {
				rc.LeftOut = append(rc.LeftOut, name)
			}
		}
	}
	if v, ok := params["excluded_call_types"]; ok && v != nil {
		excluded, err := cacheList("litellm_settings.cache_params.excluded_call_types", v)
		fail(err)
		s.CallTypes = slices.DeleteFunc(slices.Clone(s.CallTypes), func(ct string) bool { return slices.Contains(excluded, ct) })
	}
	// the TTLs that replace ttl for the store the entries are kept in (Cache.__init__)
	ttlKey := "default_in_memory_ttl"
	if typ == "redis" {
		ttlKey = "default_in_redis_ttl"
	}
	if v, ok := params[ttlKey]; ok && v != nil {
		d, err := cacheSeconds("litellm_settings.cache_params."+ttlKey, v)
		fail(err)
		s.TTL = d
	}
	defaultKey := "default_in_memory_ttl"
	if typ == "redis" {
		defaultKey = "default_redis_ttl"
	}
	if v, ok := params[defaultKey]; ok && v != nil {
		d, err := cacheSeconds("litellm_settings.cache_params."+defaultKey, v)
		fail(err)
		rc.DefaultTTL = d
	}
	if typ == "redis" {
		o, err := cacheRedis(params, env)
		fail(err)
		rc.Redis = o
	} else {
		for _, k := range cacheRedisKeys {
			if _, ok := params[k]; ok {
				rc.Warnings = append(rc.Warnings, "litellm_settings.cache_params."+k+" is for a Redis cache: left out")
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return rc, nil
}

// cacheRedis is the Redis of a cache's params, with the REDIS_* variables under them as redis-py
// is given them (_redis.py): the variables fill in what the params leave out, and REDIS_URL names
// the Redis only when the params name no host.
func cacheRedis(params map[string]any, env func(string) (string, bool)) (*redisstore.Options, error) {
	if err := clusterEnv(env); err != nil {
		return nil, err
	}
	o := &redisstore.Options{}
	if err := redisEnv(o, env); err != nil {
		return nil, err
	}
	var errs []error
	text := func(k string) string {
		v, ok := params[k]
		if !ok || v == nil {
			return ""
		}
		if n, ok := redisNumber(v); ok && k == "port" {
			return strconv.Itoa(int(n))
		}
		s, err := redisText("litellm_settings.cache_params."+k, v)
		errs = append(errs, err)
		return s
	}
	host, url := text("host"), text("url")
	if v := text("username"); v != "" {
		o.Username = v
	}
	if v := text("password"); v != "" {
		o.Password = v
	}
	if v, ok := params["db"]; ok && v != nil {
		n, err := redisInt("litellm_settings.cache_params.db", v)
		errs = append(errs, err)
		o.DB = n
	}
	if v, ok := params["ssl"]; ok {
		o.TLS = redisBool(v)
	}
	if v, ok := params["socket_timeout"]; ok && v != nil {
		f, ok := redisNumber(v)
		if !ok {
			errs = append(errs, errors.New("litellm_settings.cache_params.socket_timeout is not a number"))
		}
		o.Timeout = time.Duration(f * float64(time.Second))
	}
	if ns, ok := params["namespace"].(string); ok {
		o.Namespace = ns
	}
	switch {
	case url != "":
		o.URL = url
	case host != "":
		port := text("port")
		if port == "" {
			port = defaultRedisPort
		}
		o.Addr = net.JoinHostPort(host, port)
	default:
		if v, ok := env("REDIS_URL"); ok {
			o.URL = v
			break
		}
		h, ok := env("REDIS_HOST")
		if !ok {
			return nil, errors.New("litellm_settings.cache: a Redis cache with no host, url, REDIS_HOST or REDIS_URL")
		}
		port, ok := env("REDIS_PORT")
		if !ok {
			port = defaultRedisPort
		}
		o.Addr = net.JoinHostPort(h, port)
	}
	if o.URL != "" {
		// a URL names its password and db, and TLS by its scheme
		o.Password, o.DB, o.TLS = "", 0, false
	}
	return o, errors.Join(errs...)
}

// cacheSeconds is a number of seconds that must be positive.
func cacheSeconds(name string, v any) (time.Duration, error) {
	f, ok := redisNumber(v)
	if !ok || f <= 0 {
		return 0, fmt.Errorf("%s is not a positive number of seconds", name)
	}
	return time.Duration(f * float64(time.Second)), nil
}

// cacheList is a list of strings.
func cacheList(name string, v any) ([]string, error) {
	items, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s is not a list", name)
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s: an item is not a call type", name)
		}
		out = append(out, s)
	}
	return out, nil
}

// CacheHitCostRatio is the share of its price a response served from the cache is charged
// (general_settings.cache_hit_cost_ratio): 0, LiteLLM's, unless set.
func (c *Config) CacheHitCostRatio() (float64, error) {
	r := float64(c.GeneralSettings.CacheHitCostRatio)
	if r < 0 || math.IsNaN(r) || math.IsInf(r, 0) {
		return 0, fmt.Errorf("general_settings.cache_hit_cost_ratio %v: not a number of 0 or more", r)
	}
	return r, nil
}
