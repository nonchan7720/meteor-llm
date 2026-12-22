package config

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisstore"
)

// Redis is the Redis the router shares its state through.
type Redis struct {
	Options redisstore.Options
	// Inferred is a Redis only the REDIS_* variables name: like LiteLLM, the proxy uses it only if
	// it answers at start, and keeps its state in the process otherwise.
	Inferred bool
	// Unchecked is an inferred Redis next to a response cache kept elsewhere: LiteLLM connects to it
	// without asking whether it answers at start.
	Unchecked bool
	// Unusable is why an inferred Redis is not used (a cluster, a variable that does not parse, a
	// coordination Redis LiteLLM would take instead): the proxy warns and keeps its state in the
	// process, as LiteLLM never fails to start for an inferred Redis.
	Unusable error
	// Warnings are the settings left out (cache_kwargs meteor-llm has no equivalent of).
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
	if c.RouterHasOwnRedis() {
		return explicitRedis(c.RouterSettings, env)
	}
	return c.CoordinationRedis(env)
}

// RouterHasOwnRedis is whether router_settings names the router's Redis, which nothing else of the
// proxy uses.
func (c *Config) RouterHasOwnRedis() bool {
	rs := c.RouterSettings
	return rs.RedisURL != "" || rs.RedisHost != "" && rs.RedisPort != nil
}

// CoordinationRedis is the Redis the proxy's instances share what the proxy itself remembers through
// (LiteLLM's redis_usage_cache, the one of its internal usage cache): the response cache's, else the
// one REDIS_URL or REDIS_HOST names, as Redis finds it. nil when there is none.
func (c *Config) CoordinationRedis(env func(string) (string, bool)) (*Redis, error) {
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
	url, hasURL := env("REDIS_URL")
	host, hasHost := env("REDIS_HOST")
	if !hasHost && !hasURL {
		return nil, nil
	}
	r := &Redis{Inferred: true, Unchecked: bool(c.LiteLLMSettings.Cache)}
	o := &r.Options
	if err := redisEnv(o, env); err != nil {
		r.Unusable = err
		return r, nil
	}
	if hasURL {
		// redis-py takes a URL over a host, and the URL's password and db over the others
		o.URL, o.Password, o.DB, o.TLS = url, "", 0, false
		return r, nil
	}
	port, ok := env("REDIS_PORT")
	if !ok {
		port = defaultRedisPort
	}
	o.Addr = net.JoinHostPort(host, port)
	return r, nil
}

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
	r := &Redis{}
	o := &r.Options
	if err := redisEnv(o, env); err != nil {
		return nil, err
	}
	if rs.RedisURL != "" {
		o.URL = rs.RedisURL
	} else {
		port, err := redisInt("router_settings.redis_port", rs.RedisPort)
		if err != nil {
			return nil, err
		}
		o.Addr = net.JoinHostPort(rs.RedisHost, strconv.Itoa(port))
		if rs.RedisPassword != "" {
			o.Password = rs.RedisPassword
		}
		if rs.RedisDB != nil {
			if o.DB, err = redisInt("router_settings.redis_db", rs.RedisDB); err != nil {
				return nil, err
			}
		}
	}
	if err := cacheKwargs(r, rs.CacheKwargs); err != nil {
		return nil, err
	}
	if o.URL != "" {
		// a URL names its password and db (LiteLLM drops the others next to it), and TLS by its scheme
		o.Password, o.DB, o.TLS = "", 0, false
	}
	return r, nil
}

// redisEnv sets what the REDIS_* variables name, as LiteLLM layers them under its settings
// (REDIS_SOCKET_TIMEOUT never reaches RedisCache, which passes its own 5 s).
func redisEnv(o *redisstore.Options, env func(string) (string, bool)) error {
	if v, ok := env("REDIS_USERNAME"); ok {
		o.Username = v
	}
	if v, ok := env("REDIS_PASSWORD"); ok {
		o.Password = v
	}
	if v, ok := env("REDIS_DB"); ok {
		n, err := redisInt("REDIS_DB", v)
		if err != nil {
			return err
		}
		o.DB = n
	}
	if v, ok := env("REDIS_SSL"); ok {
		o.TLS = redisBool(v)
	}
	return nil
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

// cacheKwargs sets the RedisCache arguments of router_settings.cache_kwargs meteor-llm connects
// with. A cluster or Sentinel is an error; any other argument (connection tuning such as
// max_connections) is left out with a warning.
func cacheKwargs(r *Redis, kw map[string]any) error {
	o := &r.Options
	var errs []error
	for _, k := range slices.Sorted(maps.Keys(kw)) {
		v := kw[k]
		name := "router_settings.cache_kwargs." + k
		var err error
		switch k {
		case "namespace":
			o.Namespace, err = redisText(name, v)
		case "username":
			o.Username, err = redisText(name, v)
		case "password":
			o.Password, err = redisText(name, v)
		case "db":
			o.DB, err = redisInt(name, v)
		case "ssl":
			o.TLS = redisBool(v)
		case "socket_timeout":
			f, ok := redisNumber(v)
			if !ok {
				err = fmt.Errorf("%s %v is not a number", name, v)
			}
			o.Timeout = time.Duration(f * float64(time.Second))
		case "startup_nodes", "sentinel_nodes", "service_name", "sentinel_password":
			err = fmt.Errorf("%s: a Redis cluster or Sentinel is not supported", name)
		default:
			r.Warnings = append(r.Warnings, name+" is not supported: left out")
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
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
