package spend

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
)

// Tracker records the spend of calls in the background and checks calls against their budgets.
//
// Record never waits: a call is kept in memory as it was, and a worker prices the calls every
// FlushInterval (see WithPricer) and adds what they cost to the stored spends. When the database
// fails, the amounts are kept for the next write. At most MaxPending calls (and amounts) are kept:
// past that, the oldest are dropped, and logged, so that a database down for long costs the spend
// of the calls dropped rather than the memory of the process.
//
// A check reads the limits and stored spends, at most every CacheTTL per scope, and refuses a call
// whose scope has spent its budget. It counts nothing the tracker has not written, nor waits for a
// write: the spends are written in the background, so a budget is a bound kept nearly, not exactly
// (a scope may overspend by what is spent before its spend is written and read again). A write drops
// the cache of the scopes it wrote, so the process sees its own spend at its next check. When the
// database cannot be read, checks let calls through (the failure is logged).
type Tracker struct {
	repo    Repository
	pricer  cost.Pricer
	logger  *slog.Logger
	now     func() time.Time
	ttl     time.Duration
	every   time.Duration
	pending int

	mu     sync.Mutex
	scopes map[Scope]*scopeState
	// changed counts the changes of the stored limits and spends (Forget, ForgetKey and writes): a
	// read that overlaps one is not cached
	changed uint64
	// calls are the calls not written yet, oldest first; unwritten the amounts a failed write left
	calls     []Call
	unwritten map[Scope]float64
	// dropped is the number of calls dropped since it was logged
	dropped int

	flush   chan chan error
	stop    chan struct{}
	stopped chan struct{}
	closing sync.Once
}

// scopeState is what the tracker holds of a scope: what it read of it.
type scopeState struct {
	cache *cached
	// checks is the number of checks using the state, which is not dropped meanwhile
	checks int
}

type cached struct {
	at     time.Time
	limit  *Limit
	stored Spend
}

// TrackerOption sets up a Tracker.
type TrackerOption func(*Tracker)

// WithFlushInterval sets how often the calls are written (default 1s).
func WithFlushInterval(d time.Duration) TrackerOption { return func(t *Tracker) { t.every = d } }

// WithCacheTTL sets how long a scope's limit and stored spend are used before they are read again
// (default 5s).
func WithCacheTTL(d time.Duration) TrackerOption { return func(t *Tracker) { t.ttl = d } }

// WithClock sets the clock.
func WithClock(now func() time.Time) TrackerOption { return func(t *Tracker) { t.now = now } }

// WithPricer sets how calls are priced (default: the bundled cost map, with neither discount nor
// margin): as the proxy prices them, so that a call costs its scopes what its answer says.
func WithPricer(p cost.Pricer) TrackerOption { return func(t *Tracker) { t.pricer = p } }

// WithMaxPending sets how many calls and amounts not written yet are kept at most (default 100000).
func WithMaxPending(n int) TrackerOption { return func(t *Tracker) { t.pending = n } }

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) TrackerOption { return func(t *Tracker) { t.logger = l } }

// NewTracker starts a tracker over repo; Close stops it.
func NewTracker(repo Repository, opts ...TrackerOption) *Tracker {
	t := &Tracker{
		repo: repo, pricer: cost.DefaultPricer(), logger: slog.Default(), now: time.Now, ttl: 5 * time.Second, every: time.Second,
		pending: 100_000, scopes: map[Scope]*scopeState{}, unwritten: map[Scope]float64{},
		flush: make(chan chan error), stop: make(chan struct{}), stopped: make(chan struct{}),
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

// Record keeps the call to write its cost to its scopes. It does not wait for the database.
func (t *Tracker) Record(c Call) {
	if len(c.Scopes) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls = append(t.calls, c)
	t.trim()
}

// trim drops the oldest calls past the pending bound, then amounts; t.mu is held.
func (t *Tracker) trim() {
	over := len(t.calls) + len(t.unwritten) - t.pending
	if over <= 0 {
		return
	}
	n := min(over, len(t.calls))
	clear(t.calls[:n])
	t.calls = t.calls[n:]
	t.dropped += n
	for s := range t.unwritten {
		if n >= over {
			break
		}
		delete(t.unwritten, s)
		t.dropped++
		n++
	}
}

// Check returns an *ExceededError when a scope has spent its budget: its stored spend reaches its
// max_budget.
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
		c := states[i].cache
		if r, ok := read[s]; ok {
			c = &r
		}
		if c == nil || c.limit == nil {
			continue
		}
		if spent := c.stored.Current(now); spent >= c.limit.MaxBudget {
			return &ExceededError{Scope: s, Spend: spent, MaxBudget: c.limit.MaxBudget}
		}
	}
	return nil
}

// read reads the limits and stored spends of the scopes, whose states the caller holds, and caches
// them unless a change overlapped the read.
func (t *Tracker) read(ctx context.Context, scopes []Scope, now time.Time) (map[Scope]cached, error) {
	if len(scopes) == 0 {
		return nil, nil
	}
	t.mu.Lock()
	changed := t.changed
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
		c := cached{at: now, stored: Spend{Scope: s}}
		if l, ok := Effective(limits, s); ok {
			c.limit = &l
		}
		for _, sp := range spends {
			if sp.Scope == s {
				c.stored = sp
			}
		}
		if t.changed == changed {
			cc := c
			t.state(s).cache = &cc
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
	t.changed++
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
	t.changed++
	for s, st := range t.scopes {
		if s.Key == key {
			st.cache = nil
		}
	}
}

// sweep drops the states of the scopes nothing is cached or checked of.
func (t *Tracker) sweep(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for s, st := range t.scopes {
		if st.checks == 0 && (st.cache == nil || now.Sub(st.cache.at) >= t.ttl) {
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

// Flush writes the calls not written yet now and waits for them, until ctx is done. It returns the
// failure to write them (they are kept then).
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

// write prices the calls not written yet and adds what they cost to the stored spends; the amounts
// it cannot write are kept for the next write.
func (t *Tracker) write(ctx context.Context) error {
	t.mu.Lock()
	calls, amounts, dropped := t.calls, t.unwritten, t.dropped
	t.calls, t.unwritten, t.dropped = nil, map[Scope]float64{}, 0
	t.mu.Unlock()
	if dropped > 0 {
		t.logger.ErrorContext(ctx, "spend: calls not written were dropped past the pending bound; their spend is lost", "dropped", dropped)
	}
	for _, c := range calls {
		priced, ok := t.pricer.Price(c.Record)
		if !ok || priced.Cost <= 0 {
			continue
		}
		for _, s := range c.Scopes {
			amounts[s] += priced.Cost
		}
	}
	if len(amounts) == 0 {
		return nil
	}

	now := t.now()
	var errs []error
	failed := map[Scope]float64{}
	for s, amount := range amounts {
		if err := t.repo.AddSpend(ctx, s, amount, now); err != nil {
			failed[s] = amount
			errs = append(errs, err)
		}
	}
	t.mu.Lock()
	t.changed++
	for s := range amounts {
		if _, ok := failed[s]; ok {
			continue
		}
		// the process sees what it wrote at its next check
		if st := t.scopes[s]; st != nil {
			st.cache = nil
		}
	}
	for s, amount := range failed {
		t.unwritten[s] += amount
	}
	t.trim()
	t.mu.Unlock()
	if err := errors.Join(errs...); err != nil {
		t.logger.ErrorContext(ctx, "spend: writing the spend failed; it is kept for the next write", "error", err)
		return err
	}
	return nil
}

// Close stops the worker and writes what is not written yet, until ctx is done.
func (t *Tracker) Close(ctx context.Context) error {
	t.closing.Do(func() { close(t.stop) })
	select {
	case <-t.stopped:
	case <-ctx.Done():
		return ctx.Err()
	}
	return t.write(ctx)
}
