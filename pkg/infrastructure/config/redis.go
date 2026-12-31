package config

import (
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisstore"
)

// Redis is the Redis the router shares its state through.
type Redis struct {
	Options redisstore.Options
	// Inferred is a Redis only the REDIS_* variables name: like LiteLLM, the proxy uses it only if
	// it answers at start, and keeps its state in the process otherwise.
	Inferred bool
	// Unusable is why an inferred Redis is not used (a cluster, a variable that does not parse, a
	// coordination Redis LiteLLM would take instead): the proxy warns and keeps its state in the
	// process, as LiteLLM never fails to start for an inferred Redis.
	Unusable error
	// Warnings are the settings left out, and those that make every call to the Redis fail.
	Warnings []string
}

// defaultRedisPort is redis-py's.
const defaultRedisPort = "6379"

// Redis is the Redis the router shares its state through, as LiteLLM's router finds it:
// router_settings' redis_url, or redis_host and redis_port, with redis_password, redis_db and
// cache_kwargs; the REDIS_* variables fill in what those leave out. Without one, the Redis REDIS_URL
// or REDIS_HOST names (LiteLLM's last resort for its coordination Redis). nil when there is none.
// env looks a variable up.
func (c *Config) Redis(env func(string) (string, bool)) (*Redis, error) {
	rs := c.RouterSettings
	if rs.RedisURL != nil || rs.RedisHost != nil && rs.RedisPort != nil {
		return explicitRedis(rs, env)
	}
	if c.LiteLLMSettings.Cache && c.GeneralSettings.Unsupported["coordination_redis"] == nil {
		// LiteLLM coordinates through the Redis of its response cache
		// (a cache that does not load stops the proxy on its own)
		if rc, err := c.ResponseCache(env); err == nil && rc != nil && rc.Redis != nil {
			return &Redis{Options: *rc.Redis}, nil
		}
	}
	if err := c.coordinationRedis(); err != nil {
		return &Redis{Inferred: true, Unusable: err}, nil
	}
	if err := clusterEnv(env); err != nil {
		return &Redis{Inferred: true, Unusable: err}, nil
	}
	_, hasURL := env("REDIS_URL")
	_, hasHost := env("REDIS_HOST")
	if !hasHost && !hasURL {
		return nil, nil
	}
	r := &Redis{Inferred: true}
	r.Options, r.Warnings, r.Unusable = newRedisArgs(nil, env, redisEnvName).options()
	return r, nil
}

// redisEnvName is the variable an argument of the Redis the environment names is read from.
func redisEnvName(arg string) string { return "REDIS_" + strings.ToUpper(arg) }

// coordinationRedis is why the REDIS_* variables are not LiteLLM's coordination Redis: a
// general_settings.coordination_redis, which LiteLLM takes first and meteor-llm does not read.
func (c *Config) coordinationRedis() error {
	if v := c.GeneralSettings.Unsupported["coordination_redis"]; v != nil {
		return errors.New("general_settings.coordination_redis is not supported")
	}
	return nil
}

// clusterEnv is the error of a Redis cluster or Sentinel the variables name, which LiteLLM connects
// to in place of a single Redis.
func clusterEnv(env func(string) (string, bool)) error {
	for _, name := range []string{"REDIS_CLUSTER_NODES", "REDIS_SENTINEL_NODES"} {
		if _, ok := env(name); ok {
			return fmt.Errorf("%s: a Redis cluster or Sentinel is not supported", name)
		}
	}
	return nil
}

func explicitRedis(rs RouterSettings, env func(string) (string, bool)) (*Redis, error) {
	if err := clusterEnv(env); err != nil {
		return nil, err
	}
	settings := map[string]any{}
	if rs.RedisURL != nil {
		settings["url"] = *rs.RedisURL
	}
	if rs.RedisHost != nil {
		settings["host"] = *rs.RedisHost
	}
	// the router hands these two over as text (redis_cache_for)
	if rs.RedisPort != nil {
		settings["port"] = fmt.Sprint(rs.RedisPort)
	}
	if rs.RedisDB != nil {
		settings["db"] = fmt.Sprint(rs.RedisDB)
	}
	if rs.RedisPassword != nil {
		settings["password"] = *rs.RedisPassword
	}
	maps.Copy(settings, rs.CacheKwargs)
	if settings["url"] == nil && settings["host"] == "" {
		return nil, errors.New("router_settings: a Redis with no host and no url") // LiteLLM's router refuses it
	}
	r := &Redis{}
	var err error
	r.Options, r.Warnings, err = newRedisArgs(settings, env, func(arg string) string {
		if _, ok := rs.CacheKwargs[arg]; ok {
			return "router_settings.cache_kwargs." + arg
		}
		if _, ok := settings[arg]; ok {
			return "router_settings.redis_" + arg
		}
		return redisEnvName(arg)
	}).options()
	if err != nil {
		return nil, err
	}
	return r, nil
}

// redisBool is LiteLLM's reading of ssl: a string is true for true, 1 and yes, any other value by
// its truth.
func redisBool(v any) bool {
	switch v := v.(type) {
	case string:
		switch strings.ToLower(v) {
		case "true", "1", "yes":
			return true
		}
		return false
	case bool:
		return v
	case int:
		return v != 0
	case float64:
		return v != 0
	}
	return v != nil
}

func redisText(name string, v any) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s %v is not a string", name, v)
	}
	return s, nil
}

func redisNumber(v any) (float64, bool) {
	switch v := v.(type) {
	case int:
		return float64(v), true
	case float64:
		return v, true
	case string:
		f, err := strconv.ParseFloat(v, 64)
		return f, err == nil
	}
	return 0, false
}

// redisInt is a whole number, written as one or as a string holding one (as os.environ/ gives it).
func redisInt(name string, v any) (int, error) {
	f, ok := redisNumber(v)
	if !ok || f != float64(int(f)) {
		return 0, fmt.Errorf("%s %v is not a whole number", name, v)
	}
	return int(f), nil
}
