package spend

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
	"github.com/nonchan7720/meteor-llm/pkg/shared/safego"
)

// Tracker records the spend of calls in the background and checks calls against their budgets.
//
// Record never waits: a call is kept in memory as it was, and a worker publishes the calls every
// FlushInterval to a Queue, in Batches, one a session. The queue's consumers price the calls and
// write what they cost to the Repository (see Consume). With WithQueue, they are other processes;
// without it, the queue is in the process (a LocalQueue), which the tracker consumes itself, writing
// to its Repository: such a tracker counts the spend of its process only, and does not scale past
// it. A batch that cannot be published is published again, with the same ID, at the next flush (a
// consumer counts it once). At most MaxPending calls are kept: past that, the oldest are dropped,
// and logged, so that a queue down for long costs the spend of the calls dropped rather than the
// memory of the process.
//
// A check reads the limits and stored spends, at most every CacheTTL per scope, and refuses a call
// whose scope has spent its budget. It counts nothing not written yet, nor waits for a write: the
// spends are written in the background, so a budget is a bound kept nearly, not exactly (a scope may
// overspend by what is spent before its spend is written and read again). When the tracker writes a
// batch itself, it drops the cache of the scopes written, so the process sees its own spend at its
// next check. When the database cannot be read, checks let calls through (the failure is logged).
type Tracker struct {
	repo    Repository
	pricer  cost.Pricer
	queue   Queue
	logger  *slog.Logger
	now     func() time.Time
	ttl     time.Duration
	every   time.Duration
	pending int

	// local is the queue in the process the tracker consumes, without WithQueue; consumed is closed
	// once its consumer ends, which cancel stops
	local    *LocalQueue
	consumed chan struct{}
	cancel   context.CancelFunc

	mu     sync.Mutex
	scopes map[Scope]*scopeState
	// changed counts the changes of the stored limits and spends (Forget, ForgetKey and the writes
	// of the tracker): a read that overlaps one is not cached
	changed uint64
	// calls are the calls of no batch yet, and unsent the batches to publish again, oldest first;
	// unsentCalls counts the calls of unsent
	calls       []Call
	unsent      []Batch
	unsentCalls int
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

// WithFlushInterval sets how often the calls are published (default 1s).
func WithFlushInterval(d time.Duration) TrackerOption { return func(t *Tracker) { t.every = d } }

// WithCacheTTL sets how long a scope's limit and stored spend are used before they are read again
// (default 5s).
func WithCacheTTL(d time.Duration) TrackerOption { return func(t *Tracker) { t.ttl = d } }

// WithClock sets the clock.
func WithClock(now func() time.Time) TrackerOption { return func(t *Tracker) { t.now = now } }

// WithPricer sets how the tracker prices the calls it writes itself, without WithQueue (default: the
// bundled cost map, with neither discount nor margin): as the proxy prices them, so that a call
// costs its scopes what its answer says.
func WithPricer(p cost.Pricer) TrackerOption { return func(t *Tracker) { t.pricer = p } }

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) TrackerOption { return func(t *Tracker) { t.logger = l } }

// WithMaxPending sets how many calls not published yet are kept at most, and, without WithQueue,
// how many calls published are kept until they are written (default 100000).
func WithMaxPending(n int) TrackerOption { return func(t *Tracker) { t.pending = n } }

// WithQueue publishes the batches to q, whose consumers write them (see Consume), instead of a queue
// in the process the tracker consumes itself.
func WithQueue(q Queue) TrackerOption { return func(t *Tracker) { t.queue = q } }

// NewTracker starts a tracker over repo; Close stops it.
func NewTracker(repo Repository, opts ...TrackerOption) *Tracker {
	t := &Tracker{
		repo: repo, pricer: cost.DefaultPricer(), logger: slog.Default(), now: time.Now, ttl: 5 * time.Second, every: time.Second,
		pending: 100_000, scopes: map[Scope]*scopeState{},
		flush: make(chan chan error), stop: make(chan struct{}), stopped: make(chan struct{}),
	}
	for _, o := range opts {
		o(t)
	}
	if t.queue == nil {
		t.local = NewLocalQueue(t.pending)
		t.queue = t.local
		ctx, cancel := context.WithCancel(context.Background())
		t.cancel, t.consumed = cancel, make(chan struct{})
		safego.Go(func() {
			defer close(t.consumed)
			_ = t.local.Consume(ctx, t.apply)
		})
	}
	safego.Go(t.run)
	return t
}

// apply writes a batch of the queue in the process, priced as a queue's consumer prices it.
func (t *Tracker) apply(ctx context.Context, b Batch) error {
	tally := b.Tally(t.pricer)
	if err := t.repo.Apply(ctx, tally); err != nil {
		t.logger.ErrorContext(ctx, "spend: writing a batch failed; it is written again later", "batch", b.ID, "error", err)
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.changed++
	for _, a := range tally.Amounts {
		// the process sees what it wrote at its next check
		if st := t.scopes[a.Scope()]; st != nil {
			st.cache = nil
		}
	}
	return nil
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

// Record keeps the call to publish it. It does not wait for the queue.
func (t *Tracker) Record(c Call) {
	if len(c.Scopes) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls = append(t.calls, c)
	t.trim()
}

// trim drops the oldest batches not published, then the oldest calls, past the pending bound; t.mu
// is held.
func (t *Tracker) trim() {
	for len(t.calls)+t.unsentCalls > t.pending && len(t.unsent) > 0 {
		n := len(t.unsent[0].Calls)
		t.unsent[0] = Batch{}
		t.unsent = t.unsent[1:]
		t.unsentCalls -= n
		t.dropped += n
	}
	if over := len(t.calls) + t.unsentCalls - t.pending; over > 0 {
		clear(t.calls[:over])
		t.calls = t.calls[over:]
		t.dropped += over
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

// writeTimeout bounds a publish of the worker: a queue that hangs delays the spend, not the worker
// for good.
const writeTimeout = 30 * time.Second

func (t *Tracker) writeFor(d time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return t.write(ctx)
}

// Flush publishes the calls now and waits for them, until ctx is done: without WithQueue, until
// they are written. It returns the failure to publish (or write) them; they are kept then.
func (t *Tracker) Flush(ctx context.Context) error {
	done := make(chan error, 1)
	var err error
	select {
	case t.flush <- done:
		select {
		case err = <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	case <-t.stopped:
		err = t.write(ctx)
	case <-ctx.Done():
		return ctx.Err()
	}
	if err == nil && t.local != nil {
		err = t.local.Wait(ctx)
	}
	return err
}

// write publishes the calls, in batches by session; what it cannot publish is published again at
// the next write.
func (t *Tracker) write(ctx context.Context) error {
	t.mu.Lock()
	out := append(t.unsent, t.batches(t.calls)...)
	t.calls, t.unsent, t.unsentCalls = nil, nil, 0
	dropped := t.dropped
	t.dropped = 0
	t.mu.Unlock()
	if dropped > 0 {
		t.logger.ErrorContext(ctx, "spend: calls not published were dropped past the pending bound; their spend is lost", "dropped", dropped)
	}
	for i, b := range out {
		if err := t.queue.Publish(ctx, b); err != nil {
			left := out[i:len(out):len(out)]
			t.mu.Lock()
			// kept ahead of the batches failed meanwhile: the oldest
			t.unsent = append(left, t.unsent...)
			for _, k := range left {
				t.unsentCalls += len(k.Calls)
			}
			t.trim()
			t.mu.Unlock()
			t.logger.ErrorContext(ctx, "spend: publishing the spend failed; it is published again later", "error", err)
			return err
		}
	}
	return nil
}

// maxBatchBytes bounds the JSON of the calls of a batch, below what every queue takes in a message
const maxBatchBytes = 128 << 10

// batchGroup is the calls a batch may hold together: those of one session, and either all or none
// of them carrying a settled price, so that a batch of version 2, which a reader of version 1
// drops, holds none of the calls a batch of version 1 would carry.
type batchGroup struct {
	session string
	settled bool
}

// batches are the batches of the calls, by session and whether they carry a settled price (in the
// order such a group first appears), each at most maxBatchBytes of calls.
func (t *Tracker) batches(calls []Call) []Batch {
	if len(calls) == 0 {
		return nil
	}
	at := t.now()
	var groups []batchGroup
	byGroup := map[batchGroup][]Call{}
	for _, c := range calls {
		g := batchGroup{c.Session, c.Record.Settled != nil}
		if _, ok := byGroup[g]; !ok {
			groups = append(groups, g)
		}
		byGroup[g] = append(byGroup[g], c)
	}
	var out []Batch
	for _, g := range groups {
		session := g.session
		var part []Call
		size := 0
		flush := func() {
			if len(part) > 0 {
				out = append(out, NewBatch(ids.UUID(), at, session, slices.Clip(part)))
				part, size = nil, 0
			}
		}
		for _, c := range byGroup[g] {
			n := maxBatchBytes
			if data, err := json.Marshal(c); err == nil {
				n = len(data)
			}
			if size+n > maxBatchBytes {
				flush()
			}
			part = append(part, c)
			size += n
		}
		flush()
	}
	return out
}

// Close stops the worker and publishes what is left, until ctx is done: without WithQueue, it writes
// what was published, and stops the queue in the process.
func (t *Tracker) Close(ctx context.Context) error {
	t.closing.Do(func() { close(t.stop) })
	select {
	case <-t.stopped:
	case <-ctx.Done():
		return ctx.Err()
	}
	err := t.write(ctx)
	if t.local == nil {
		return err
	}
	_ = t.local.Close()
	select {
	case <-t.consumed:
	case <-ctx.Done():
		t.cancel()
		<-t.consumed
		return errors.Join(err, ctx.Err())
	}
	t.cancel()
	return err
}
