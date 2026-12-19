package spend

import (
	"context"
	"errors"
	"hash/fnv"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
)

// Tracker records the spend of calls in the background and checks calls against their budgets.
//
// Record never waits for the database: a call is priced (see WithPricer), its cost queued in memory
// (summed by scope), and a worker writes the amounts every FlushInterval. A check counts the amounts not written yet, so a budget is held in
// this process at once; other processes see them once written. Limits and stored spends are read at
// most every CacheTTL per scope. When the database fails, the amounts stay queued for the next flush
// and checks let calls through (the failure is logged).
//
// A scope's stored spend is never read while this process writes to it, and what the process wrote
// since it was read is counted on top of it, so an amount being written counts once. What the
// tracker holds of a scope is dropped once nothing of it is queued, being written or cached.
type Tracker struct {
	repo   Repository
	pricer cost.Pricer
	logger *slog.Logger
	now    func() time.Time
	ttl    time.Duration
	every  time.Duration

	mu     sync.Mutex
	scopes map[Scope]*scopeState
	// forgot counts the calls of Forget and ForgetKey: a read that overlaps one is not cached
	forgot uint64
	// stripes keep a read of a scope's stored spend from overlapping a write to it
	stripes [64]sync.Mutex

	flush   chan chan error
	stop    chan struct{}
	stopped chan struct{}
	closing sync.Once
}

// scopeState is what the tracker holds of a scope.
type scopeState struct {
	// queued is not written yet, writing being written; committed is what the tracker wrote while
	// it held the state
	queued, writing, committed float64
	cache                      *cached
	// checks is the number of checks using the state, which is not dropped meanwhile
	checks int
}

type cached struct {
	at     time.Time
	limit  *Limit
	stored Spend
	// committed is the scope's committed when stored was read: what was written since is not in it
	committed float64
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

// WithPricer sets how calls are priced (default: the bundled cost map, with neither discount nor
// margin): as the proxy prices them, so that a call costs its scopes what its answer says.
func WithPricer(p cost.Pricer) TrackerOption { return func(t *Tracker) { t.pricer = p } }

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) TrackerOption { return func(t *Tracker) { t.logger = l } }

// NewTracker starts a tracker over repo; Close stops it.
func NewTracker(repo Repository, opts ...TrackerOption) *Tracker {
	t := &Tracker{
		repo: repo, pricer: cost.DefaultPricer(), logger: slog.Default(), now: time.Now, ttl: 5 * time.Second, every: time.Second,
		scopes: map[Scope]*scopeState{},
		flush:  make(chan chan error), stop: make(chan struct{}), stopped: make(chan struct{}),
	}
	for _, o := range opts {
		o(t)
	}
	go t.run()
	return t
}

// state is the state of s, made if the tracker holds none; t.mu is held.
func (t *Tracker) state(s Scope) *scopeState {
	st := t.scopes[s]
	if st == nil {
		st = &scopeState{}
		t.scopes[s] = st
	}
	return st
}

// Record prices the call and queues its cost to its scopes. It does not wait for the database.
func (t *Tracker) Record(c Call) {
	if len(c.Scopes) == 0 {
		return
	}
	priced, ok := t.pricer.Price(c.Record)
	if !ok || priced.Cost <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range c.Scopes {
		t.state(s).queued += priced.Cost
	}
}

// Check returns an *ExceededError when a scope has spent its budget: its stored spend and the amounts
// not written yet reach its max_budget.
func (t *Tracker) Check(ctx context.Context, scopes []Scope) error {
	if len(scopes) == 0 {
		return nil
	}
	now := t.now()
	t.mu.Lock()
	states := make([]*scopeState, len(scopes))
	var missing []Scope
	for i, s := range scopes {
		st := t.state(s)
		st.checks++
		states[i] = st
		if st.cache == nil || now.Sub(st.cache.at) >= t.ttl {
			missing = append(missing, s)
		}
	}
	t.mu.Unlock()

	read, err := t.read(ctx, missing, now)
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, st := range states {
		st.checks--
	}
	if err != nil {
		// a budget the database cannot tell does not stop the call
		t.logger.ErrorContext(ctx, "spend: reading the budgets failed; the call is let through", "error", err)
		return nil
	}
	for i, s := range scopes {
		st := states[i]
		c := st.cache
		if r, ok := read[s]; ok {
			c = &r
		}
		if c == nil || c.limit == nil {
			continue
		}
		spent := c.stored.Current(now) + (st.committed - c.committed) + st.writing + st.queued
		if spent >= c.limit.MaxBudget {
			return &ExceededError{Scope: s, Spend: spent, MaxBudget: c.limit.MaxBudget}
		}
	}
	return nil
}

// read reads the limits and stored spends of the scopes, whose states the caller holds, and caches
// them unless a Forget overlapped the read.
func (t *Tracker) read(ctx context.Context, scopes []Scope, now time.Time) (map[Scope]cached, error) {
	if len(scopes) == 0 {
		return nil, nil
	}
	unlock := t.lockStripes(scopes)
	defer unlock()
	t.mu.Lock()
	forgot := t.forgot
	t.mu.Unlock()
	limits, err := t.repo.Limits(ctx, scopes)
	if err != nil {
		return nil, err
	}
	spends, err := t.repo.Spends(ctx, scopes)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[Scope]cached, len(scopes))
	for _, s := range scopes {
		st := t.state(s)
		// no write of s committed since the read began: the stripe is held
		c := cached{at: now, stored: Spend{Scope: s}, committed: st.committed}
		if l, ok := Effective(limits, s); ok {
			c.limit = &l
		}
		for _, sp := range spends {
			if sp.Scope == s {
				c.stored = sp
			}
		}
		if t.forgot == forgot {
			cc := c
			st.cache = &cc
		}
		out[s] = c
	}
	return out, nil
}

func stripeOf(s Scope) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s.Key))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(s.Value))
	return int(h.Sum32() % 64)
}

// lockStripes locks the stripes of the scopes, in order; the func returned unlocks them.
func (t *Tracker) lockStripes(scopes []Scope) func() {
	idx := make([]int, 0, len(scopes))
	for _, s := range scopes {
		idx = append(idx, stripeOf(s))
	}
	slices.Sort(idx)
	idx = slices.Compact(idx)
	for _, i := range idx {
		t.stripes[i].Lock()
	}
	return func() {
		for _, i := range idx {
			t.stripes[i].Unlock()
		}
	}
}

// Forget drops what the tracker knows of the scopes' limits and spends, which changed: the next check
// reads them again.
func (t *Tracker) Forget(scopes ...Scope) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.forgot++
	for _, s := range scopes {
		if st := t.scopes[s]; st != nil {
			st.cache = nil
		}
	}
}

// ForgetKey drops what the tracker knows of every scope of the key.
func (t *Tracker) ForgetKey(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.forgot++
	for s, st := range t.scopes {
		if s.Key == key {
			st.cache = nil
		}
	}
}

// sweep drops the states of the scopes nothing is queued, written, cached or checked of.
func (t *Tracker) sweep(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for s, st := range t.scopes {
		if st.checks == 0 && st.queued == 0 && st.writing == 0 && (st.cache == nil || now.Sub(st.cache.at) >= t.ttl) {
			delete(t.scopes, s)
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
			_ = t.writeFor(writeTimeout)
			t.sweep(t.now())
		case done := <-t.flush:
			done <- t.writeFor(writeTimeout)
		case <-t.stop:
			return
		}
	}
}

// writeTimeout bounds a write of the worker: a database that hangs delays the spend, not the worker
// for good.
const writeTimeout = 30 * time.Second

func (t *Tracker) writeFor(d time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return t.write(ctx)
}

// Flush writes the queued amounts now and waits for them, until ctx is done. It returns the failure
// to write them (they stay queued then).
func (t *Tracker) Flush(ctx context.Context) error {
	done := make(chan error, 1)
	select {
	case t.flush <- done:
	case <-t.stopped:
		return t.write(ctx)
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// write writes the queued amounts; those it cannot write are queued again.
func (t *Tracker) write(ctx context.Context) error {
	t.mu.Lock()
	batch := map[Scope]float64{}
	for s, st := range t.scopes {
		if st.queued > 0 {
			batch[s] = st.queued
			st.writing += st.queued
			st.queued = 0
		}
	}
	t.mu.Unlock()
	if len(batch) == 0 {
		return nil
	}

	now := t.now()
	var errs []error
	for s, amount := range batch {
		if err := t.add(ctx, s, amount, now); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		t.logger.ErrorContext(ctx, "spend: writing the spend failed; it is kept for the next write", "error", err)
		return err
	}
	return nil
}

// add writes amount, being written, to the stored spend of s: once written, it counts as committed;
// otherwise it is queued again.
func (t *Tracker) add(ctx context.Context, s Scope, amount float64, now time.Time) error {
	stripe := &t.stripes[stripeOf(s)]
	stripe.Lock()
	defer stripe.Unlock()
	err := t.repo.AddSpend(ctx, s, amount, now)
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.state(s)
	if st.writing -= amount; st.writing < 0 {
		st.writing = 0
	}
	if err != nil {
		st.queued += amount
		return err
	}
	st.committed += amount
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
