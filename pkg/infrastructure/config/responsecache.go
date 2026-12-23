package config

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisstore"
)

// ResponseCache is the proxy's response cache (litellm_settings.cache and cache_params).
type ResponseCache struct {
	Settings responsecache.Settings
	// Redis is where the entries are kept; nil keeps them in the process.
	Redis *redisstore.Options
	// InProcessTTL (default_in_memory_ttl) and RedisTTL (default_redis_ttl) are how long the process's
	// layer over Redis and Redis keep an entry when neither the request nor ttl names how long; 0 for
	// the store's own.
	InProcessTTL time.Duration
	RedisTTL     time.Duration
	// Warnings are the settings left out.
	Warnings []string
}

// cacheTypes are the cache types LiteLLM knows (LiteLLMCacheType), and whether meteor-llm has them.
var cacheTypes = map[string]bool{
	"local": true, "redis": true, "redis-semantic": false, "valkey-semantic": false,
	"qdrant-semantic": false, "s3": false, "gcs": false, "azure-blob": false, "disk": false,
}

// cacheOwnKeys are the cache_params LiteLLM's Cache takes itself, for other types of cache or for
// more than the connection. It hands every other one to the Redis of a redis cache.
var cacheOwnKeys = []string{
	"type", "mode", "namespace", "ttl", "default_in_memory_ttl", "default_in_redis_ttl", "default_redis_ttl",
	"similarity_threshold", "supported_call_types", "azure_account_url", "azure_blob_container",
	"s3_bucket_name", "s3_region_name", "s3_api_version", "s3_use_ssl", "s3_verify", "s3_endpoint_url",
	"s3_aws_access_key_id", "s3_aws_secret_access_key", "s3_aws_session_token", "s3_config", "s3_path",
	"gcs_bucket_name", "gcs_path_service_account", "gcs_path", "redis_semantic_cache_embedding_model",
	"redis_semantic_cache_index_name", "valkey_semantic_cache_embedding_model",
	"valkey_semantic_cache_index_name", "redis_flush_size", "redis_startup_nodes", "disk_cache_dir",
	"qdrant_api_base", "qdrant_api_key", "qdrant_collection_name", "qdrant_quantization_config",
	"qdrant_semantic_cache_embedding_model", "qdrant_semantic_cache_vector_size",
	"semantic_cache_embedding_max_input_tokens", "semantic_cache_embedding_timeout", "semantic_cache_scope",
	"max_messages", "excluded_call_types",
}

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
			return nil, fmt.Errorf("litellm_settings.cache_params.type %v: not a cache type", v)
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
				fail(fmt.Errorf("%s %v: not default_on or default_off", name, v))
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
			if slices.Contains(cacheOwnKeys, k) {
				rc.Warnings = append(rc.Warnings, name+" is not supported: left out")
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
	for k, ttl := range map[string]*time.Duration{"default_in_memory_ttl": &rc.InProcessTTL, "default_redis_ttl": &rc.RedisTTL} {
		if v, ok := params[k]; ok && v != nil && typ == "redis" {
			d, err := cacheSeconds("litellm_settings.cache_params."+k, v)
			fail(err)
			*ttl = d
		}
	}
	if typ == "redis" {
		o, warnings, err := cacheRedis(params, env)
		fail(err)
		rc.Redis, rc.Warnings = o, append(rc.Warnings, warnings...)
	} else {
		for _, k := range slices.Sorted(maps.Keys(params)) {
			if !slices.Contains(cacheOwnKeys, k) {
				rc.Warnings = append(rc.Warnings, "litellm_settings.cache_params."+k+" is for a Redis cache: left out")
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return rc, nil
}

// cacheRedis is the Redis of a cache's params, which LiteLLM connects to as to the router's.
func cacheRedis(params map[string]any, env func(string) (string, bool)) (*redisstore.Options, []string, error) {
	if err := clusterEnv(env); err != nil {
		return nil, nil, err
	}
	settings := maps.Clone(params)
	maps.DeleteFunc(settings, func(k string, _ any) bool { return slices.Contains(cacheOwnKeys, k) })
	o, warnings, err := newRedisArgs(settings, env, func(arg string) string {
		if _, ok := params[arg]; ok {
			return "litellm_settings.cache_params." + arg
		}
		return redisEnvName(arg)
	}).options()
	if err != nil {
		return nil, nil, err
	}
	if ns, ok := params["namespace"].(string); ok {
		o.Namespace = ns
	}
	return &o, warnings, nil
}

// cacheSeconds is a number of seconds that must be positive.
func cacheSeconds(name string, v any) (time.Duration, error) {
	f, ok := redisNumber(v)
	if !ok || f <= 0 {
		return 0, fmt.Errorf("%s %v is not a positive number of seconds", name, v)
	}
	return time.Duration(f * float64(time.Second)), nil
}

// cacheList is a list of strings.
func cacheList(name string, v any) ([]string, error) {
	items, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s %v is not a list", name, v)
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s: %v is not a call type", name, item)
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
