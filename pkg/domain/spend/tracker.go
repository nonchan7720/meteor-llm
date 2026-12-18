package spend

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"sync"
	"time"
)

// Tracker records the spend of calls in the background and checks calls against their budgets.
//
// Record never waits for the database: amounts are queued in memory (summed by scope) and a worker
// writes them every FlushInterval. A check counts the amounts not written yet, so a budget is held in
// this process at once; other processes see them once written. Limits and stored spends are read at
// most every CacheTTL per scope. When the database fails, the amounts stay queued for the next flush
// and checks let calls through (the failure is logged).
type Tracker struct {
	repo   Repository
	logger *slog.Logger
	now    func() time.Time
	ttl    time.Duration
	every  time.Duration

	mu sync.Mutex
	// queued are amounts not written yet, writing those being written
	queued  map[Scope]float64
	writing map[Scope]float64
	cache   map[Scope]cached
	// gen counts the writes of each scope: a spend read before a write is not cached after it
	gen map[Scope]uint64

	flush   chan chan struct{}
	stop    chan struct{}
	stopped chan struct{}
	closing sync.Once
}

type cached struct {
	at     time.Time
	limit  *Limit
	stored Spend
}

// TrackerOption sets up a Tracker.
type TrackerOption func(*Tracker)

// WithFlushInterval sets how often queued amounts are written (default 1s).
func WithFlushInterval(d time.Duration) TrackerOption { return func(t *Tracker) { t.every = d } }

// WithCacheTTL sets how long a scope's limit and stored spend are used before they are read again
// (default 5s).
func WithCacheTTL(d time.Duration) TrackerOption { return func(t *Tracker) { t.ttl = d } }

// WithClock sets the clock.
func WithClock(now func() time.Time) TrackerOption { return func(t *Tracker) { t.now = now } }

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) TrackerOption { return func(t *Tracker) { t.logger = l } }

// NewTracker starts a tracker over repo; Close stops it.
func NewTracker(repo Repository, opts ...TrackerOption) *Tracker {
	t := &Tracker{
		repo: repo, logger: slog.Default(), now: time.Now, ttl: 5 * time.Second, every: time.Second,
		queued: map[Scope]float64{}, writing: map[Scope]float64{}, cache: map[Scope]cached{}, gen: map[Scope]uint64{},
		flush: make(chan chan struct{}), stop: make(chan struct{}), stopped: make(chan struct{}),
	}
	for _, o := range opts {
		o(t)
	}
	go t.run()
	return t
}

// Record queues the cost of a call to the scopes. It does not wait.
func (t *Tracker) Record(scopes []Scope, cost float64) {
	if cost <= 0 || len(scopes) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range scopes {
		t.queued[s] += cost
	}
}

// Check returns an *ExceededError when a scope has spent its budget: its stored spend and the amounts
// not written yet reach its max_budget.
func (t *Tracker) Check(ctx context.Context, scopes []Scope) error {
	if len(scopes) == 0 {
		return nil
	}
	now := t.now()
	states, err := t.states(ctx, scopes, now)
	if err != nil {
		// a budget the database cannot tell does not stop the call
		t.logger.ErrorContext(ctx, "spend: reading the budgets failed; the call is let through", "error", err)
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range scopes {
		st := states[s]
		if st.limit == nil {
			continue
		}
		spent := st.stored.Current(now) + t.queued[s] + t.writing[s]
		if spent >= st.limit.MaxBudget {
			return &ExceededError{Scope: s, Spend: spent, MaxBudget: st.limit.MaxBudget}
		}
	}
	return nil
}

// states are the limit and stored spend of each scope, from the cache when fresh.
func (t *Tracker) states(ctx context.Context, scopes []Scope, now time.Time) (map[Scope]cached, error) {
	out := make(map[Scope]cached, len(scopes))
	var missing []Scope
	gens := map[Scope]uint64{}
	t.mu.Lock()
	for _, s := range scopes {
		gens[s] = t.gen[s]
		c, ok := t.cache[s]
		if ok && now.Sub(c.at) < t.ttl {
			out[s] = c
		} else {
			missing = append(missing, s)
		}
	}
	t.mu.Unlock()
	if len(missing) == 0 {
		return out, nil
	}
	limits, err := t.repo.Limits(ctx, missing)
	if err != nil {
		return nil, err
	}
	spends, err := t.repo.Spends(ctx, missing)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range missing {
		c := cached{at: now, stored: Spend{Scope: s}}
		if l, ok := Effective(limits, s); ok {
			c.limit = &l
		}
		for _, sp := range spends {
			if sp.Scope == s {
				c.stored = sp
			}
		}
		if t.gen[s] == gens[s] {
			t.cache[s] = c
		}
		out[s] = c
	}
	return out, nil
}

// Forget drops what the tracker knows of the scopes' limits and spends, which changed: the next check
// reads them again.
func (t *Tracker) Forget(scopes ...Scope) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range scopes {
		delete(t.cache, s)
		t.gen[s]++
	}
}

// ForgetKey drops what the tracker knows of every scope of the key.
func (t *Tracker) ForgetKey(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	maps.DeleteFunc(t.cache, func(s Scope, _ cached) bool { return s.Key == key })
	for s := range t.gen {
		if s.Key == key {
			t.gen[s]++
		}
	}
}

func (t *Tracker) run() {
	defer close(t.stopped)
	tick := time.NewTicker(t.every)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			t.writeFor(writeTimeout)
		case done := <-t.flush:
			t.writeFor(writeTimeout)
			close(done)
		case <-t.stop:
			return
		}
	}
}

// writeTimeout bounds a write of the worker: a database that hangs delays the spend, not the worker
// for good.
const writeTimeout = 30 * time.Second

func (t *Tracker) writeFor(d time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	_ = t.write(ctx)
}

// Flush writes the queued amounts now and waits for them, until ctx is done.
func (t *Tracker) Flush(ctx context.Context) error {
	done := make(chan struct{})
	select {
	case t.flush <- done:
	case <-t.stopped:
		return t.write(ctx)
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// write writes the queued amounts; those it cannot write are queued again.
func (t *Tracker) write(ctx context.Context) error {
	t.mu.Lock()
	if len(t.queued) == 0 {
		t.mu.Unlock()
		return nil
	}
	batch := t.queued
	t.queued = map[Scope]float64{}
	for s, a := range batch {
		t.writing[s] += a
	}
	t.mu.Unlock()

	now := t.now()
	var errs []error
	for s, amount := range batch {
		err := t.repo.AddSpend(ctx, s, amount, now)
		t.mu.Lock()
		t.writing[s] -= amount
		if t.writing[s] <= 0 {
			delete(t.writing, s)
		}
		if err != nil {
			t.queued[s] += amount
			errs = append(errs, err)
		} else {
			// the stored spend has it now
			delete(t.cache, s)
			t.gen[s]++
		}
		t.mu.Unlock()
	}
	if err := errors.Join(errs...); err != nil {
		t.logger.ErrorContext(ctx, "spend: writing the spend failed; it is kept for the next write", "error", err)
		return err
	}
	return nil
}

// Close stops the worker and writes what is queued, until ctx is done.
func (t *Tracker) Close(ctx context.Context) error {
	t.closing.Do(func() { close(t.stop) })
	select {
	case <-t.stopped:
	case <-ctx.Done():
		return ctx.Err()
	}
	return t.write(ctx)
}
