package router

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// Store is a store the proxy's instances share (Redis), as the router's state uses it. Its errors
// are never a call's: the state falls back to what it keeps in the process.
type Store interface {
	// MGet reads the keys: the value of each one present.
	MGet(ctx context.Context, keys []string) (map[string]string, error)
	// SetEX writes the key for ttl (in whole seconds).
	SetEX(ctx context.Context, key, value string, ttl time.Duration) error
	// IncrBy adds by to the key and returns its total; a key that has no time to live yet gets ttl
	// (in whole seconds).
	IncrBy(ctx context.Context, key string, by float64, ttl time.Duration) (float64, error)
	// IncrMany adds to the keys in one round trip, giving each the ttl again (in whole seconds), and
	// returns their totals.
	IncrMany(ctx context.Context, by map[string]float64, ttl time.Duration) (map[string]float64, error)
	// IncrFloor adds delta to the key, never taking it below 0, and returns its total; a key that
	// has no time to live yet gets ttl (LiteLLM's increment_with_floor).
	IncrFloor(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error)
}

// inFlightTTL is how long a shared count of calls in flight lives from its first call
// (IN_FLIGHT_COUNT_TTL_SECONDS).
const inFlightTTL = time.Hour

// cooldownReadEvery is how often an instance reads the store for a deployment it holds no
// cooldown of (DEFAULT_COOLDOWN_REDIS_READ_INTERVAL_SECONDS).
const cooldownReadEvery = time.Second

// usageReadEvery is how often an instance reads the store for a usage count it holds none of
// (DEFAULT_REDIS_BATCH_CACHE_EXPIRY_SECONDS).
const usageReadEvery = 10 * time.Second

// SharedState keeps the router's state in the process and shares cooldowns and failure counts
// with the proxy's other instances through a Store, under LiteLLM's keys and in its encoding, so
// that LiteLLM proxies can share it too. Like LiteLLM it reads the process first: a cooldown it
// holds is not read again, one it does not is read at most once a second. The minute's calls and
// failures stay in each process, as LiteLLM keeps them.
type SharedState struct {
	store  Store
	memory *MemoryState
	mu     sync.Mutex
	// read is when the store was last read for a deployment's cooldown, usageRead for a usage count.
	read, usageRead map[string]time.Time
	// ended are the calls in flight that ended and are not yet counted out, by key; ending is set
	// while they are being counted out.
	ended  map[string]int64
	ending bool
}

// NewSharedState is a state shared through store.
func NewSharedState(store Store) *SharedState {
	return &SharedState{store: store, memory: NewMemoryState(), read: map[string]time.Time{}, usageRead: map[string]time.Time{},
		ended: map[string]int64{},
	}
}

func cooldownKey(id string) string { return "deployment:" + id + ":cooldown" }

func (s *SharedState) Cooldowns(ctx context.Context, ids []string, now time.Time) map[string]Cooldown {
	out := s.memory.Cooldowns(ctx, ids, now)
	var keys []string
	s.mu.Lock()
	for _, id := range ids {
		if _, held := out[id]; held || now.Sub(s.read[id]) < cooldownReadEvery {
			continue
		}
		s.read[id] = now
		keys = append(keys, cooldownKey(id))
	}
	s.mu.Unlock()
	if len(keys) == 0 {
		return out
	}
	values, err := s.store.MGet(ctx, keys)
	if err != nil {
		return out
	}
	for _, id := range ids {
		v, ok := values[cooldownKey(id)]
		if !ok {
			continue
		}
		c, err := DecodeCooldown(v)
		if err != nil || c.remaining(now) <= 0 {
			continue
		}
		out[id] = s.memory.backfill(id, c, now)
	}
	return out
}

// SetCooldown shares the cooldown even when the call that caused it has ended (its client went
// away), as LiteLLM writes it from its own task.
func (s *SharedState) SetCooldown(ctx context.Context, id string, c Cooldown) {
	s.memory.SetCooldown(ctx, id, c)
	// LiteLLM's SET EX takes whole seconds: a cooldown under one fails there and stays in the process
	if ttl := time.Duration(c.CooldownTime) * time.Second; ttl >= time.Second {
		_ = s.store.SetEX(context.WithoutCancel(ctx), cooldownKey(id), c.Encode(), ttl)
	}
}

// AddFailure counts the failure in the store even when its call has ended, like SetCooldown.
func (s *SharedState) AddFailure(ctx context.Context, key string, window time.Duration, now time.Time) int {
	own := s.memory.AddFailure(ctx, key, window, now)
	n, err := s.store.IncrBy(context.WithoutCancel(ctx), key, 1, window)
	if err != nil {
		return own
	}
	return int(n)
}

func (s *SharedState) Outcome(ctx context.Context, id string, failed bool, now time.Time) (int, int) {
	return s.memory.Outcome(ctx, id, failed, now)
}

func inFlightKey(group, id string) string { return group + "_request_count:" + id }

// InFlight reads the calls in flight every instance counted for the group's deployments, as
// least-busy shares them; nil when the store cannot be read.
func (s *SharedState) InFlight(ctx context.Context, group string, ids []string) map[string]int {
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = inFlightKey(group, id)
	}
	values, err := s.store.MGet(ctx, keys)
	if err != nil {
		return nil
	}
	out := make(map[string]int, len(ids))
	for i, id := range ids {
		if v, ok := values[keys[i]]; ok {
			n, err := strconv.Atoi(v)
			if err == nil {
				out[id] = n
			}
		}
	}
	return out
}

// AddInFlight counts a call least-busy picked in or out of flight for every instance.
func (s *SharedState) AddInFlight(ctx context.Context, group, id string, delta int) {
	_, _ = s.store.IncrFloor(context.WithoutCancel(ctx), inFlightKey(group, id), int64(delta), inFlightTTL)
}

// EndInFlight counts a call least-busy picked out of flight, in the background: the calls that end
// while others are being counted out are counted out together, one store call per key.
func (s *SharedState) EndInFlight(group, id string) {
	s.mu.Lock()
	s.ended[inFlightKey(group, id)]++
	start := !s.ending
	s.ending = true
	s.mu.Unlock()
	if start {
		go s.countOut()
	}
}

func (s *SharedState) countOut() {
	for {
		s.mu.Lock()
		ended := s.ended
		if len(ended) == 0 {
			s.ending = false
			s.mu.Unlock()
			return
		}
		s.ended = map[string]int64{}
		s.mu.Unlock()
		for key, n := range ended {
			// the floor applies once to the sum as it would to each call in turn
			_, _ = s.store.IncrFloor(context.Background(), key, -n, inFlightTTL)
		}
	}
}

// ReadUsage reads the usage counts of the keys it has not read in the last usageReadEvery; nil when
// there are none or the store cannot be read.
func (s *SharedState) ReadUsage(ctx context.Context, keys []string, now time.Time) map[string]float64 {
	var due []string
	s.mu.Lock()
	for k, at := range s.usageRead {
		if now.Sub(at) >= usageReadEvery {
			delete(s.usageRead, k)
		}
	}
	for _, k := range keys {
		if _, read := s.usageRead[k]; !read {
			s.usageRead[k] = now
			due = append(due, k)
		}
	}
	s.mu.Unlock()
	if len(due) == 0 {
		return nil
	}
	values, err := s.store.MGet(ctx, due)
	if err != nil {
		// a failed read is tried again on the next pick, as LiteLLM gives the throttle back
		s.mu.Lock()
		for _, k := range due {
			if s.usageRead[k].Equal(now) {
				delete(s.usageRead, k)
			}
		}
		s.mu.Unlock()
		return nil
	}
	out := make(map[string]float64, len(values))
	for k, v := range values {
		if n, err := strconv.ParseFloat(v, 64); err == nil {
			out[k] = n
		}
	}
	return out
}

// AddUsage adds to the usage counts even when the call has ended; nil when the store fails.
func (s *SharedState) AddUsage(ctx context.Context, by map[string]float64, ttl time.Duration) map[string]float64 {
	totals, err := s.store.IncrMany(context.WithoutCancel(ctx), by, ttl)
	if err != nil {
		return nil
	}
	return totals
}

// routerUsageTTL is how long the router-wide usage of a minute is kept (RoutingArgs.ttl).
const routerUsageTTL = time.Minute

// routerUsageKey is the key of the deployment's router-wide usage this minute (UTC).
func routerUsageKey(d llm.Deployment, kind usageKind, now time.Time) string {
	return "global_router:" + sharedUsageKey(d, kind, now)
}

// AddServed adds to the deployment's router-wide usage, giving both counts their time to live again;
// it writes nothing for no usage (router_usage's increment_deployment).
func (s *SharedState) AddServed(ctx context.Context, d llm.Deployment, tokens, calls int, now time.Time) (tpm, rpm *float64) {
	if tokens == 0 && calls == 0 {
		return nil, nil
	}
	tpmKey, rpmKey := routerUsageKey(d, tokensUsed, now), routerUsageKey(d, requests, now)
	totals, err := s.store.IncrMany(ctx, map[string]float64{tpmKey: float64(tokens), rpmKey: float64(calls)}, routerUsageTTL)
	if err != nil {
		return nil, nil
	}
	return new(totals[tpmKey]), new(totals[rpmKey])
}

// AddFailed adds a failed call to the deployment's router-wide usage; a count that has a time to live
// keeps it (router_usage's increment).
func (s *SharedState) AddFailed(ctx context.Context, d llm.Deployment, now time.Time) (rpm *float64) {
	total, err := s.store.IncrBy(ctx, routerUsageKey(d, requests, now), 1, routerUsageTTL)
	if err != nil {
		return nil
	}
	return &total
}

func latencyKey(group string) string { return group + "_map" }

// Latencies reads the group's latency map; ok false when there is none or the store cannot be read.
func (s *SharedState) Latencies(ctx context.Context, group string) (string, bool) {
	values, err := s.store.MGet(ctx, []string{latencyKey(group)})
	if err != nil {
		return "", false
	}
	v, ok := values[latencyKey(group)]
	return v, ok
}

// SetLatencies writes the group's latency map even when the call has ended.
func (s *SharedState) SetLatencies(ctx context.Context, group, value string, ttl time.Duration) {
	_ = s.store.SetEX(context.WithoutCancel(ctx), latencyKey(group), value, ttl)
}
