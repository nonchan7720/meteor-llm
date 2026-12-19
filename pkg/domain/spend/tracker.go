package spend

import (
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
)

// Tracker records the spend of calls in the background and checks calls against their budgets.
//
// Record never waits: calls are queued in memory as they were, and a worker sends them every
// FlushInterval in Batches, one a session: to the Repository, priced as a queue's consumer prices
// them, or with WithQueue to a queue whose consumers price them and write what they cost to the
// Repository. A batch that cannot be sent is sent again, with the same ID, at the next flush (a
// consumer counts it once). The tracker prices a call itself only to count it in its checks until
// it is written.
//
// A check counts the stored spend and the amounts this process has not written yet, so a budget is
// held in this process at once; other processes see the amounts once written. Limits and stored
// spends are read at most every CacheTTL per scope. Written to the Repository, a scope's stored spend
// is never read while this process writes to it, and what the process wrote since it was read is
// counted on top of it, so an amount being written counts once. Through a queue, an amount sent after
// the stored spend was read is counted until the spend is read again; a consumer that lags longer
// than the amounts are remembered (see publishedTTL) lets a scope overspend by what it has not
// written. When the Repository cannot be read, checks let calls through (the failure is logged).
//
// What the tracker holds of a scope is dropped once nothing of it is queued, being sent, remembered
// or cached.
type Tracker struct {
	repo   Repository
	pricer cost.Pricer
	queue  Queue
	logger *slog.Logger
	now    func() time.Time
	ttl    time.Duration
	every  time.Duration

	mu     sync.Mutex
	scopes map[Scope]*scopeState
	// calls are the calls of no batch yet, by session; unsent the batches to send again
	calls  map[string][]Call
	unsent []outgoing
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
	// queued is what the calls of no batch yet cost (as the tracker prices them); unconfirmed in the batches not sent yet (unsent, or being sent);
	// committed is what the tracker wrote to the Repository while it held the state
	queued, unconfirmed, committed float64
	// published are the amounts sent to the queue lately, by when
	published []sent
	cache     *cached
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

// outgoing is a batch to send, and what the tracker counts its calls to cost.
type outgoing struct {
	batch   Batch
	amounts map[Scope]float64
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

// WithPricer sets how calls are priced (default: the bundled cost map, with neither discount nor
// margin): as the proxy and the queue's consumers price them, so that a call costs its scopes what
// its answer says.
func WithPricer(p cost.Pricer) TrackerOption { return func(t *Tracker) { t.pricer = p } }

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) TrackerOption { return func(t *Tracker) { t.logger = l } }

// WithQueue sends the batches to q instead of writing them to the Repository: q's consumers write
// them (see Consume).
func WithQueue(q Queue) TrackerOption { return func(t *Tracker) { t.queue = q } }

// NewTracker starts a tracker over repo; Close stops it.
func NewTracker(repo Repository, opts ...TrackerOption) *Tracker {
	t := &Tracker{
		repo: repo, pricer: cost.DefaultPricer(), logger: slog.Default(), now: time.Now, ttl: 5 * time.Second, every: time.Second,
		scopes: map[Scope]*scopeState{}, calls: map[string][]Call{},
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

// Record queues the call, to send it to the Repository or the queue. It does not wait.
func (t *Tracker) Record(c Call) {
	if len(c.Scopes) == 0 {
		return
	}
	// what it costs until it is written, as its consumer will price it
	priced, ok := t.pricer.Price(c.Record)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls[c.Session] = append(t.calls[c.Session], c)
	if ok && priced.Cost > 0 {
		for _, s := range c.Scopes {
			t.state(s).queued += priced.Cost
		}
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

	read, err := t.read(ctx, missing)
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
		spent := c.stored.Current(now) + (st.committed - c.committed) + st.unconfirmed + st.queued
		for _, p := range st.published {
			if p.at.After(c.at) {
				// sent after the stored spend was read: not in it
				spent += p.amount
			}
		}
		if spent >= c.limit.MaxBudget {
			return &ExceededError{Scope: s, Spend: spent, MaxBudget: c.limit.MaxBudget}
		}
	}
	return nil
}

// read reads the limits and stored spends of the scopes, whose states the caller holds, and caches
// them unless a Forget overlapped the read.
func (t *Tracker) read(ctx context.Context, scopes []Scope) (map[Scope]cached, error) {
	if len(scopes) == 0 {
		return nil, nil
	}
	unlock := t.lockStripes(scopes)
	defer unlock()
	t.mu.Lock()
	forgot := t.forgot
	t.mu.Unlock()
	// read before the reads: an amount sent to the queue from now on may not be in what they return
	at := t.now()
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
		c := cached{at: at, stored: Spend{Scope: s}, committed: st.committed}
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

// publishedTTL is how long an amount sent to the queue is remembered for the checks: longer than a
// stored spend is cached.
func (t *Tracker) publishedTTL() time.Duration { return max(2*t.ttl, time.Minute) }

// sweep forgets the amounts sent to the queue too long ago, and drops the states of the scopes
// nothing is queued, being sent, remembered, cached or checked of.
func (t *Tracker) sweep(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for s, st := range t.scopes {
		st.published = slices.DeleteFunc(st.published, func(p sent) bool { return now.Sub(p.at) > t.publishedTTL() })
		if st.checks == 0 && st.queued == 0 && st.unconfirmed == 0 && len(st.published) == 0 &&
			(st.cache == nil || now.Sub(st.cache.at) >= t.ttl) {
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

// writeTimeout bounds a write of the worker: a database or queue that hangs delays the spend, not
// the worker for good.
const writeTimeout = 30 * time.Second

func (t *Tracker) writeFor(d time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return t.write(ctx)
}

// Flush sends the queued amounts now and waits for them, until ctx is done. It returns the failure
// to send them (they are sent again at the next flush then).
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

// maxBatchBytes bounds the JSON of the calls of a batch, below what every queue takes in a message
// (SNS and SQS 256 KiB, Kafka 1 MB by default): a session's calls past it are sent in more batches.
const maxBatchBytes = 128 << 10

// write sends the batches not sent yet and batches of the queued calls; those it cannot send are
// kept for the next write.
func (t *Tracker) write(ctx context.Context) error {
	t.mu.Lock()
	batches := t.unsent
	t.unsent = nil
	calls := t.calls
	t.calls = map[string][]Call{}
	for _, st := range t.scopes {
		st.unconfirmed += st.queued
		st.queued = 0
	}
	t.mu.Unlock()
	batches = append(batches, t.batches(calls)...)

	var errs []error
	for _, o := range batches {
		if err := t.send(ctx, o); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		t.logger.ErrorContext(ctx, "spend: sending the spend failed; it is kept for the next flush", "error", err)
		return err
	}
	return nil
}

// batches are the batches of the calls, by session, each at most maxBatchBytes of calls.
func (t *Tracker) batches(calls map[string][]Call) []outgoing {
	at := t.now()
	sessions := slices.Sorted(maps.Keys(calls))
	var out []outgoing
	for _, session := range sessions {
		var part []Call
		size := 0
		flush := func() {
			if len(part) > 0 {
				out = append(out, t.outgoing(NewBatch(ids.UUID(), at, session, part)))
				part, size = nil, 0
			}
		}
		for _, c := range calls[session] {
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

// outgoing is b, with what the tracker counts its calls to cost.
func (t *Tracker) outgoing(b Batch) outgoing {
	o := outgoing{batch: b, amounts: map[Scope]float64{}}
	for _, a := range b.Tally(t.pricer).Amounts {
		o.amounts[a.Scope()] = a.Amount
	}
	return o
}

// send sends o, whose amounts are unconfirmed: once sent, they count as committed (written) or
// published (sent to the queue); otherwise o is kept to send again.
func (t *Tracker) send(ctx context.Context, o outgoing) error {
	var err error
	if t.queue != nil {
		err = t.queue.Publish(ctx, o.batch)
	} else {
		unlock := t.lockStripes(slices.Collect(maps.Keys(o.amounts)))
		defer unlock()
		// priced here as a queue's consumer prices it
		err = t.repo.Apply(ctx, o.batch.Tally(t.pricer))
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err != nil {
		t.unsent = append(t.unsent, o)
		return err
	}
	at := t.now()
	for s, amount := range o.amounts {
		st := t.state(s)
		if st.unconfirmed -= amount; st.unconfirmed <= 1e-12 {
			st.unconfirmed = 0
		}
		if t.queue != nil {
			st.published = append(st.published, sent{at: at, amount: amount})
		} else {
			st.committed += amount
		}
	}
	return nil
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
