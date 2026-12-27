// Package redisstore is the Redis the proxy's instances share the router's state through, read and
// written as LiteLLM's RedisCache does: keys under an optional namespace, times to live in whole
// seconds, counters by INCRBYFLOAT, and a circuit breaker that stops calling a Redis that keeps
// failing so the router goes on with what each instance keeps.
package redisstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Options are how to reach the Redis.
type Options struct {
	// URL is a redis:// or rediss:// URL; it takes the place of Addr, Username, Password and DB.
	URL string
	// Addr is host:port.
	Addr     string
	Username string
	Password string
	DB       int
	// TLS connects over TLS.
	TLS bool
	// Namespace prefixes every key with "namespace:".
	Namespace string
	// Timeout bounds each read and write (redis-py's socket_timeout), 5 seconds by default, and
	// ConnectTimeout the connecting (socket_connect_timeout), as long by default.
	Timeout        time.Duration
	ConnectTimeout time.Duration
	// MaxConnections is the size of the pool: 50, LiteLLM's, by default, and no limit when negative. A
	// call waits PoolTimeout for a free connection.
	MaxConnections int
	PoolTimeout    time.Duration
	// ClientName names the connections (CLIENT SETNAME). LibName and LibVersion replace what they say
	// of the library (CLIENT SETINFO); an empty one is not sent.
	ClientName string
	LibName    *string
	LibVersion *string
	// Protocol is the RESP version, 2 by default.
	Protocol int
	// HealthCheck sends a PING before a command on a connection idle for longer; 0 is never.
	HealthCheck time.Duration
	// Retry repeats a call once, at once, when it times out (retry_on_timeout).
	Retry bool
	// KeepAlive turns TCP keep-alive on, with the system's times.
	KeepAlive bool
	// TLSOptions are how a TLS connection is made; nil is the default.
	TLSOptions *TLSOptions
	// Fail is what every call fails with, if anything: a setting LiteLLM starts with but redis-py
	// connects with none.
	Fail error
}

// DefaultTimeout is LiteLLM's REDIS_SOCKET_TIMEOUT, and how long it waits for a free connection.
const DefaultTimeout = 5 * time.Second

// LiteLLM's pool of 50 connections, and one with more than a host has ports to call Redis from, which is
// what a larger max_connections comes to as well (go-redis panics on one over an int32).
const (
	defaultConnections   = 50
	unlimitedConnections = 1 << 16
)

// The breaker's thresholds, LiteLLM's REDIS_CIRCUIT_BREAKER_* defaults.
const (
	breakerFailures = 5
	breakerOpen     = 60 * time.Second
)

// ErrOpen is a call the breaker refused: Redis failed too often lately.
var ErrOpen = errors.New("redis: circuit breaker open")

// Store is a Redis the router's state is shared through.
type Store struct {
	client    *redis.Client
	namespace string
	fail      error
	log       *slog.Logger
	now       func() time.Time

	mu        sync.Mutex
	failures  int
	openUntil time.Time
	probing   bool
}

// Option sets up a Store.
type Option func(*Store)

// WithClock makes the breaker read the time from now.
func WithClock(now func() time.Time) Option { return func(s *Store) { s.now = now } }

// WithLogger logs the breaker's opening and closing to log.
func WithLogger(log *slog.Logger) Option { return func(s *Store) { s.log = log } }

// New is a store on the Redis o names. It does not connect until it is used.
func New(o Options, opts ...Option) (*Store, error) {
	var ro *redis.Options
	if o.URL != "" {
		var err error
		if ro, err = redis.ParseURL(o.URL); err != nil {
			if _, ok := errors.AsType[*url.Error](err); ok {
				// its text quotes the URL, password and all
				err = errors.New("not a valid URL")
			}
			return nil, fmt.Errorf("redis url: %w", err)
		}
		if ro.Username == "" {
			ro.Username = o.Username
		}
	} else {
		ro = &redis.Options{Addr: o.Addr, Username: o.Username, Password: o.Password, DB: o.DB}
	}
	ro.ReadTimeout = cmp.Or(o.Timeout, DefaultTimeout)
	ro.WriteTimeout = ro.ReadTimeout
	ro.DialTimeout = cmp.Or(o.ConnectTimeout, ro.ReadTimeout)
	ro.PoolSize = cmp.Or(o.MaxConnections, defaultConnections)
	if ro.PoolSize < 0 || ro.PoolSize > unlimitedConnections {
		ro.PoolSize = unlimitedConnections
	}
	ro.PoolTimeout = cmp.Or(o.PoolTimeout, DefaultTimeout)
	ro.MaxActiveConns = ro.PoolSize
	ro.PipelinePoolSize = -1 // pipelines take their connection from the same pool, as redis-py's do
	ro.ClientName, ro.Protocol = o.ClientName, cmp.Or(o.Protocol, 2)
	ro.AuthEmptyPassword = true // redis-py logs a username in without a password too
	identify(ro, o)
	dial(ro, o)
	// a failed call or dial is not retried (the breaker counts it), but by the hook of o.Retry
	ro.MaxRetries, ro.DialerRetries = -1, 1
	// a caller's deadline (the 2 s ping at start) bounds the call, not only the timeouts above
	ro.ContextTimeoutEnabled = true
	s := &Store{client: redis.NewClient(ro), namespace: o.Namespace, fail: o.Fail, log: slog.New(slog.DiscardHandler), now: time.Now}
	if o.Retry {
		s.client.AddHook(retryHook{})
	}
	for _, opt := range opts {
		opt(s)
	}
	return s, nil
}

// Close closes the connections.
func (s *Store) Close() error { return s.client.Close() }

// Ping checks that Redis answers.
func (s *Store) Ping(ctx context.Context) error {
	if s.fail != nil {
		return s.fail
	}
	return s.client.Ping(ctx).Err()
}

// key is the key under the namespace, unless it already is (LiteLLM's check_and_fix_namespace).
func (s *Store) key(k string) string {
	if s.namespace == "" || strings.HasPrefix(k, s.namespace+":") {
		return k
	}
	return s.namespace + ":" + k
}

func (s *Store) MGet(ctx context.Context, keys []string) (map[string]string, error) {
	full := make([]string, len(keys))
	for i, k := range keys {
		full[i] = s.key(k)
	}
	var values []any
	err := s.call(func() error {
		var err error
		values, err = s.client.MGet(ctx, full...).Result()
		return err
	})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for i, v := range values {
		if text, ok := v.(string); ok {
			out[keys[i]] = text
		}
	}
	return out, nil
}

func (s *Store) SetEX(ctx context.Context, key, value string, ttl time.Duration) error {
	ttl = ttl.Truncate(time.Second)
	if ttl < time.Second {
		// LiteLLM's SET EX 0, which Redis refuses
		return fmt.Errorf("redis: time to live %v under a second", ttl)
	}
	return s.call(func() error { return s.client.Set(ctx, s.key(key), value, ttl).Err() })
}

func (s *Store) IncrBy(ctx context.Context, key string, by float64, ttl time.Duration) (float64, error) {
	key = s.key(key)
	var total float64
	err := s.call(func() error {
		var incr *redis.FloatCmd
		var left *redis.DurationCmd
		if _, err := s.client.Pipelined(ctx, func(p redis.Pipeliner) error {
			incr = p.IncrByFloat(ctx, key, by)
			left = p.TTL(ctx, key)
			return nil
		}); err != nil {
			return err
		}
		total = incr.Val()
		if left.Val() == -1 { // no time to live yet: the window starts now
			return s.client.Expire(ctx, key, ttl.Truncate(time.Second)).Err()
		}
		return nil
	})
	return total, err
}

// IncrMany adds to the keys and gives each the ttl again, in one pipeline (LiteLLM's
// async_increment_pipeline), and returns their totals.
func (s *Store) IncrMany(ctx context.Context, by map[string]float64, ttl time.Duration) (map[string]float64, error) {
	cmds := make(map[string]*redis.FloatCmd, len(by))
	err := s.call(func() error {
		_, err := s.client.Pipelined(ctx, func(p redis.Pipeliner) error {
			for k, n := range by {
				cmds[k] = p.IncrByFloat(ctx, s.key(k), n)
				p.Expire(ctx, s.key(k), ttl.Truncate(time.Second))
			}
			return nil
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	totals := make(map[string]float64, len(cmds))
	for k, c := range cmds {
		totals[k] = c.Val()
	}
	return totals, nil
}

// incrementWithFloor is LiteLLM's _INCREMENT_WITH_FLOOR_LUA, byte for byte.
const incrementWithFloor = "local count = redis.call('INCRBY', KEYS[1], ARGV[1]) " +
	"if count < 0 then count = redis.call('INCRBY', KEYS[1], -count) end " +
	"if redis.call('TTL', KEYS[1]) < 0 then redis.call('EXPIRE', KEYS[1], ARGV[2]) end " +
	"return count"

// IncrFloor adds delta to the key, never below 0, and gives a key without a time to live ttl, in
// one script (EVAL) as LiteLLM does.
func (s *Store) IncrFloor(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	var n int64
	err := s.call(func() error {
		var err error
		n, err = s.client.Eval(ctx, incrementWithFloor, []string{s.key(key)}, delta, int64(ttl/time.Second)).Int64()
		return err
	})
	return n, err
}

// call runs f unless the breaker is open, and counts its failure.
func (s *Store) call(f func() error) error {
	if !s.allow() {
		return ErrOpen
	}
	err := s.fail
	if err == nil {
		err = f()
	}
	s.done(err)
	return err
}

func (s *Store) allow() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.openUntil.IsZero() {
		return true
	}
	if s.now().Before(s.openUntil) || s.probing {
		return false
	}
	s.probing = true // half open: one call goes through
	return true
}

func (s *Store) done(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if errors.Is(err, context.Canceled) {
		// the caller gave up: says nothing of Redis, and a probe it was lets the next call probe
		s.probing = false
		return
	}
	if err == nil {
		if !s.openUntil.IsZero() {
			s.log.Info("redis answers again: the router shares its state again")
		}
		s.failures, s.openUntil, s.probing = 0, time.Time{}, false
		return
	}
	s.failures++
	if s.probing || s.failures >= breakerFailures {
		if !s.probing {
			s.log.Warn("redis keeps failing: the router keeps its state in this process for a while", "err", err)
		}
		s.openUntil, s.probing = s.now().Add(breakerOpen), false
	}
}
