package router

import (
	"context"
	"sync"
	"time"
)

// Cooldown is a deployment's cooldown, as LiteLLM keeps it (deployment:<id>:cooldown).
type Cooldown struct {
	// ExceptionReceived is the failure that caused it, cut short.
	ExceptionReceived string `json:"exception_received"`
	// StatusCode is the failure's status, as text.
	StatusCode string `json:"status_code"`
	// Timestamp is when it started, in Unix seconds.
	Timestamp float64 `json:"timestamp"`
	// CooldownTime is how long it lasts, in seconds.
	CooldownTime float64 `json:"cooldown_time"`
}

// remaining is how long the cooldown still lasts at now; 0 or less once it is over.
func (c Cooldown) remaining(now time.Time) time.Duration {
	end := c.Timestamp + c.CooldownTime
	return time.Duration((end - float64(now.UnixNano())/1e9) * float64(time.Second))
}

// State is where the router keeps the health of the deployments: in the process, or shared between
// the proxy's instances.
type State interface {
	// Cooldowns are the cooldowns of ids still running at now, by id.
	Cooldowns(ctx context.Context, ids []string, now time.Time) map[string]Cooldown
	// SetCooldown cools the deployment down for c.CooldownTime.
	SetCooldown(ctx context.Context, id string, c Cooldown)
	// AddFailure counts a failure under key within window (the window starts with the first) and
	// returns the count.
	AddFailure(ctx context.Context, key string, window time.Duration, now time.Time) int
	// Outcome counts a call of the deployment in the current minute and returns the minute's calls and
	// failures. LiteLLM counts these in each process, even with a shared store.
	Outcome(ctx context.Context, id string, failed bool, now time.Time) (calls, failures int)
}

// MemoryState keeps the router's state in the process.
type MemoryState struct {
	mu        sync.Mutex
	cooldowns map[string]Cooldown
	failures  map[string]window
	outcomes  map[string]minute
}

type window struct {
	count int
	end   time.Time
}

type minute struct {
	at              int64
	calls, failures int
}

// NewMemoryState is a state kept in the process.
func NewMemoryState() *MemoryState {
	return &MemoryState{cooldowns: map[string]Cooldown{}, failures: map[string]window{}, outcomes: map[string]minute{}}
}

func (m *MemoryState) Cooldowns(_ context.Context, ids []string, now time.Time) map[string]Cooldown {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]Cooldown{}
	for _, id := range ids {
		c, ok := m.cooldowns[id]
		switch {
		case !ok:
		case c.remaining(now) > 0:
			out[id] = c
		default:
			delete(m.cooldowns, id)
		}
	}
	return out
}

func (m *MemoryState) SetCooldown(_ context.Context, id string, c Cooldown) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cooldowns[id] = c
}

// backfill keeps c, read from a shared store, unless the process holds a cooldown of the deployment
// still running (one it set while the store was read), and returns the one it holds.
func (m *MemoryState) backfill(id string, c Cooldown, now time.Time) Cooldown {
	m.mu.Lock()
	defer m.mu.Unlock()
	if held, ok := m.cooldowns[id]; ok && held.remaining(now) > 0 {
		return held
	}
	m.cooldowns[id] = c
	return c
}

func (m *MemoryState) AddFailure(_ context.Context, key string, d time.Duration, now time.Time) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	w := m.failures[key]
	if !now.Before(w.end) {
		w = window{end: now.Add(d)}
	}
	w.count++
	m.failures[key] = w
	return w.count
}

func (m *MemoryState) Outcome(_ context.Context, id string, failed bool, now time.Time) (int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	at := now.Unix() / 60
	o := m.outcomes[id]
	if o.at != at {
		o = minute{at: at}
	}
	o.calls++
	if failed {
		o.failures++
	}
	m.outcomes[id] = o
	return o.calls, o.failures
}
