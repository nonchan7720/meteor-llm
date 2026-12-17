package config

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisstore"
)

// Redis is the Redis the router shares its state through.
type Redis struct {
	Options redisstore.Options
	// Inferred is a Redis only the REDIS_* variables name: like LiteLLM, the proxy uses it only if
	// it answers at start, and keeps its state in the process otherwise.
	Inferred bool
}

// defaultRedisPort is redis-py's.
const defaultRedisPort = "6379"

// Redis is the Redis the router shares its state through, as LiteLLM's router finds it:
// router_settings' redis_url, or redis_host and redis_port, with redis_password, redis_db and
// cache_kwargs; the REDIS_* variables fill in what those leave out. Without one, the Redis REDIS_HOST
// or REDIS_URL names (LiteLLM's last resort for its coordination Redis). nil when there is none.
// env looks a variable up.
func (c *Config) Redis(env func(string) (string, bool)) (*Redis, error) {
	rs := c.RouterSettings
	if rs.RedisURL != "" || rs.RedisHost != "" && rs.RedisPort != nil {
		return explicitRedis(rs, env)
	}
	for _, name := range []string{"REDIS_CLUSTER_NODES", "REDIS_SENTINEL_NODES"} {
		if _, ok := env(name); ok {
			return nil, fmt.Errorf("%s: a Redis cluster or Sentinel is not supported", name)
		}
	}
	host, hasHost := env("REDIS_HOST")
	url, hasURL := env("REDIS_URL")
	if !hasHost && !hasURL {
		return nil, nil
	}
	var o redisstore.Options
	if hasHost {
		port, ok := env("REDIS_PORT")
		if !ok {
			port = defaultRedisPort
		}
		o.Addr = net.JoinHostPort(host, port)
	} else {
		o.URL = url
	}
	if err := redisEnv(&o, env); err != nil {
		return nil, err
	}
	return &Redis{Options: o, Inferred: true}, nil
}

func explicitRedis(rs RouterSettings, env func(string) (string, bool)) (*Redis, error) {
	var o redisstore.Options
	if rs.RedisURL != "" {
		o.URL = rs.RedisURL
	} else {
		port, err := redisInt("router_settings.redis_port", rs.RedisPort)
		if err != nil {
			return nil, err
		}
		o.Addr = net.JoinHostPort(rs.RedisHost, strconv.Itoa(port))
		if err := redisEnv(&o, env); err != nil {
			return nil, err
		}
		if rs.RedisPassword != "" {
			o.Password = rs.RedisPassword
		}
		if rs.RedisDB != nil {
			if o.DB, err = redisInt("router_settings.redis_db", rs.RedisDB); err != nil {
				return nil, err
			}
		}
	}
	if o.URL != "" {
		// a URL names everything but these (LiteLLM drops host, port, db and password next to it)
		var envOnly redisstore.Options
		if err := redisEnv(&envOnly, env); err != nil {
			return nil, err
		}
		o.TLS, o.Timeout = envOnly.TLS, envOnly.Timeout
	}
	if err := cacheKwargs(&o, rs.CacheKwargs); err != nil {
		return nil, err
	}
	return &Redis{Options: o}, nil
}

// redisEnv sets what the REDIS_* variables name, as LiteLLM layers them under its settings.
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
		flag, ok := llm.ParseFlag(v)
		if !ok {
			return fmt.Errorf("REDIS_SSL %q is not true or false", v)
		}
		o.TLS = flag
	}
	if v, ok := env("REDIS_SOCKET_TIMEOUT"); ok {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return fmt.Errorf("REDIS_SOCKET_TIMEOUT %q is not a number", v)
		}
		o.Timeout = time.Duration(f * float64(time.Second))
	}
	return nil
}

// cacheKwargs sets the RedisCache arguments of router_settings.cache_kwargs meteor-llm connects
// with; any other is an error, not a setting left out silently.
func cacheKwargs(o *redisstore.Options, kw map[string]any) error {
	var errs []error
	for k, v := range kw {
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
			flag, ok := llm.ParseFlag(fmt.Sprint(v))
			if !ok {
				err = fmt.Errorf("%s %v is not true or false", name, v)
			}
			o.TLS = flag
		case "socket_timeout":
			f, ok := redisNumber(v)
			if !ok {
				err = fmt.Errorf("%s %v is not a number", name, v)
			}
			o.Timeout = time.Duration(f * float64(time.Second))
		case "startup_nodes", "sentinel_nodes", "service_name", "sentinel_password":
			err = fmt.Errorf("%s: a Redis cluster or Sentinel is not supported", name)
		default:
			err = fmt.Errorf("%s is not supported", name)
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
