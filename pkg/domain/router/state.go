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
	// Outcome counts a call of the deployment and returns its calls and failures of about a minute: its
	// successes and its failures are counted apart, each for a minute from the first. LiteLLM counts
	// these in each process, even with a shared store.
	Outcome(ctx context.Context, id string, failed bool, now time.Time) (calls, failures int)
}

// MemoryState keeps the router's state in the process.
type MemoryState struct {
	mu        sync.Mutex
	cooldowns map[string]Cooldown
	failures  map[string]window
	outcomes  map[string]outcomeWindows
}

type window struct {
	count int
	end   time.Time
}

// add counts one more, in a new window of d once the last one is over.
func (w window) add(d time.Duration, now time.Time) window {
	if !now.Before(w.end) {
		w = window{end: now.Add(d)}
	}
	w.count++
	return w
}

// at is the count at now.
func (w window) at(now time.Time) int {
	if !now.Before(w.end) {
		return 0
	}
	return w.count
}

// outcomeWindow is how long LiteLLM counts a deployment's successes, and its failures, from the first
// (increment_deployment_successes_for_current_minute): not the minute of the clock.
const outcomeWindow = time.Minute

type outcomeWindows struct{ successes, failures window }

// NewMemoryState is a state kept in the process.
func NewMemoryState() *MemoryState {
	return &MemoryState{cooldowns: map[string]Cooldown{}, failures: map[string]window{}, outcomes: map[string]outcomeWindows{}}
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
	w := m.failures[key].add(d, now)
	m.failures[key] = w
	return w.count
}

func (m *MemoryState) Outcome(_ context.Context, id string, failed bool, now time.Time) (calls, failures int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o := m.outcomes[id]
	if failed {
		o.failures = o.failures.add(outcomeWindow, now)
	} else {
		o.successes = o.successes.add(outcomeWindow, now)
	}
	m.outcomes[id] = o
	failures = o.failures.at(now)
	return o.successes.at(now) + failures, failures
}
