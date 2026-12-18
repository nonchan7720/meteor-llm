package spend

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
)

// Tracker records the spend of calls in the background and checks calls against their budgets.
//
// Record never waits: amounts are queued in memory (summed by scope), and a worker sends them every
// FlushInterval as one Batch: to the Repository, or with WithQueue to a queue whose consumers write
// it to the Repository. A batch that cannot be sent is sent again, with the same ID, at the next
// flush (a consumer counts it once).
//
// A check counts the stored spend and the amounts this process has not written yet, so a budget is
// held in this process at once; other processes see the amounts once written. Through a queue, an
// amount sent after the stored spend was read is counted until the spend is read again (Limits and
// stored spends are read at most every CacheTTL per scope); a consumer that lags longer than that
// lets a scope overspend by what it has not written. When the Repository cannot be read, checks let
// calls through (the failure is logged).
type Tracker struct {
	repo   Repository
	queue  Queue
	logger *slog.Logger
	now    func() time.Time
	ttl    time.Duration
	every  time.Duration

	mu sync.Mutex
	// queued are the amounts of no batch yet; unsent the batches to send again; unconfirmed the
	// amounts of the batches not sent yet (unsent, or being sent)
	queued      map[Scope]float64
	unsent      []Batch
	unconfirmed map[Scope]float64
	// published are the amounts sent to the queue lately, by when
	published map[Scope][]sent
	cache     map[Scope]cached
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

type sent struct {
	at     time.Time
	amount float64
}

// TrackerOption sets up a Tracker.
type TrackerOption func(*Tracker)

// WithFlushInterval sets how often queued amounts are sent (default 1s).
func WithFlushInterval(d time.Duration) TrackerOption { return func(t *Tracker) { t.every = d } }

// WithCacheTTL sets how long a scope's limit and stored spend are used before they are read again
// (default 5s).
func WithCacheTTL(d time.Duration) TrackerOption { return func(t *Tracker) { t.ttl = d } }

// WithClock sets the clock.
func WithClock(now func() time.Time) TrackerOption { return func(t *Tracker) { t.now = now } }

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) TrackerOption { return func(t *Tracker) { t.logger = l } }

// WithQueue sends the batches to q instead of writing them to the Repository: q's consumers write
// them (see Consume).
func WithQueue(q Queue) TrackerOption { return func(t *Tracker) { t.queue = q } }

// NewTracker starts a tracker over repo; Close stops it.
func NewTracker(repo Repository, opts ...TrackerOption) *Tracker {
	t := &Tracker{
		repo: repo, logger: slog.Default(), now: time.Now, ttl: 5 * time.Second, every: time.Second,
		queued: map[Scope]float64{}, unconfirmed: map[Scope]float64{}, published: map[Scope][]sent{},
		cache: map[Scope]cached{}, gen: map[Scope]uint64{},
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
		spent := st.stored.Current(now) + t.queued[s] + t.unconfirmed[s]
		for _, p := range t.published[s] {
			if p.at.After(st.at) {
				// sent after the stored spend was read: not in it
				spent += p.amount
			}
		}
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
	// read before the reads: an amount sent from now on may not be in what they return
	read := t.now()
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
		c := cached{at: read, stored: Spend{Scope: s}}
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

// writeTimeout bounds a write of the worker: a database or queue that hangs delays the spend, not
// the worker for good.
const writeTimeout = 30 * time.Second

func (t *Tracker) writeFor(d time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	_ = t.write(ctx)
}

// Flush sends the queued amounts now and waits for them, until ctx is done.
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

// publishedTTL is how long an amount sent to the queue is remembered for the checks: longer than a
// stored spend is cached.
func (t *Tracker) publishedTTL() time.Duration { return max(2*t.ttl, time.Minute) }

// write sends the batches not sent yet and a batch of the queued amounts; those it cannot send are
// kept for the next write.
func (t *Tracker) write(ctx context.Context) error {
	now := t.now()
	t.mu.Lock()
	batches := t.unsent
	t.unsent = nil
	if len(t.queued) > 0 {
		b := Batch{ID: ids.UUID(), At: now.UTC()}
		for s, a := range t.queued {
			b.Amounts = append(b.Amounts, Amount{Key: s.Key, Value: s.Value, Amount: a})
			t.unconfirmed[s] += a
		}
		slices.SortFunc(b.Amounts, func(x, y Amount) int {
			return cmp.Or(cmp.Compare(x.Key, y.Key), cmp.Compare(x.Value, y.Value))
		})
		t.queued = map[Scope]float64{}
		batches = append(batches, b)
	}
	if t.queue != nil {
		for s, ps := range t.published {
			ps = slices.DeleteFunc(ps, func(p sent) bool { return now.Sub(p.at) > t.publishedTTL() })
			if len(ps) == 0 {
				delete(t.published, s)
			} else {
				t.published[s] = ps
			}
		}
	}
	t.mu.Unlock()

	var errs []error
	for _, b := range batches {
		err := t.send(ctx, b)
		t.mu.Lock()
		if err != nil {
			t.unsent = append(t.unsent, b)
			errs = append(errs, err)
			t.mu.Unlock()
			continue
		}
		at := t.now()
		for _, a := range b.Amounts {
			s := a.Scope()
			if t.unconfirmed[s] -= a.Amount; t.unconfirmed[s] <= 1e-12 {
				delete(t.unconfirmed, s)
			}
			if t.queue != nil {
				t.published[s] = append(t.published[s], sent{at: at, amount: a.Amount})
				continue
			}
			// the stored spend has it now
			delete(t.cache, s)
			t.gen[s]++
		}
		t.mu.Unlock()
	}
	if err := errors.Join(errs...); err != nil {
		t.logger.ErrorContext(ctx, "spend: sending the spend failed; it is kept for the next flush", "error", err)
		return err
	}
	return nil
}

func (t *Tracker) send(ctx context.Context, b Batch) error {
	if t.queue != nil {
		return t.queue.Publish(ctx, b)
	}
	return t.repo.ApplyBatch(ctx, b)
}

// Close stops the worker and sends what is queued, until ctx is done.
func (t *Tracker) Close(ctx context.Context) error {
	t.closing.Do(func() { close(t.stop) })
	select {
	case <-t.stopped:
	case <-ctx.Done():
		return ctx.Err()
	}
	return t.write(ctx)
}
