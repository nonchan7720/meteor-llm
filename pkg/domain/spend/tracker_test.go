package spend_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend/spendtest"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func newTracker(t *testing.T, repo spend.Repository, opts ...spend.TrackerOption) *spend.Tracker {
	t.Helper()
	// the tests flush themselves
	tr := spend.NewTracker(repo, append([]spend.TrackerOption{spend.WithFlushInterval(time.Hour), spend.WithLogger(quiet)}, opts...)...)
	t.Cleanup(func() { _ = tr.Close(context.Background()) })
	return tr
}

func TestTrackerChecksBudgets(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repo := spend.NewMemory()
	must(t, set(repo, spend.Limit{Key: "project", MaxBudget: 1}))
	must(t, set(repo, spend.Limit{Key: "project", Value: "big", MaxBudget: 100}))
	tr := newTracker(t, repo, spend.WithCacheTTL(time.Hour))

	a := spend.Scope{Key: "project", Value: "a"}
	big := spend.Scope{Key: "project", Value: "big"}
	free := spend.Scope{Key: "session", Value: "s"}
	must(t, tr.Check(ctx, []spend.Scope{a, big, free}))

	// the calls count once written, not before
	tr.Record(spendtest.Call(0.6, a, big, free))
	tr.Record(spendtest.Call(0.4, a, big, free))
	must(t, tr.Check(ctx, []spend.Scope{a}))
	// once written, the stored spend counts (the cache is dropped by the write)
	must(t, tr.Flush(ctx))
	var exceeded *spend.ExceededError
	if err := tr.Check(ctx, []spend.Scope{free, big, a}); !errors.As(err, &exceeded) || exceeded.Scope != a || exceeded.MaxBudget != 1 {
		t.Fatalf("check at the budget: %v", err)
	}
	if want := "Budget has been exceeded! project=a Current cost: 1, Max budget: 1"; exceeded.Error() != want {
		t.Fatalf("error %q, want %q", exceeded.Error(), want)
	}
	must(t, tr.Check(ctx, []spend.Scope{big, free}))
	spends, err := repo.Spends(ctx, []spend.Scope{a, free})
	must(t, err)
	if len(spends) != 2 || spends[0].Amount != 1 || spends[1].Amount != 1 {
		t.Fatalf("written spends: %+v", spends)
	}
	if err := tr.Check(ctx, []spend.Scope{a}); !errors.As(err, &exceeded) {
		t.Fatalf("check after the write: %v", err)
	}

	// a reset is seen once the tracker forgets the scope
	must(t, repo.ResetSpend(ctx, a, time.Now()))
	tr.Forget(a)
	must(t, tr.Check(ctx, []spend.Scope{a}))

	// a raised default is seen once the tracker forgets the key
	must(t, repo.AddSpend(ctx, a, 5, time.Now()))
	tr.ForgetKey("project")
	if err := tr.Check(ctx, []spend.Scope{a}); err == nil {
		t.Fatal("spent 5 of 1")
	}
	must(t, set(repo, spend.Limit{Key: "project", MaxBudget: 10}))
	tr.ForgetKey("project")
	must(t, tr.Check(ctx, []spend.Scope{a}))
}

func TestTrackerResetsWithTheBudgetDuration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	var clock atomic.Pointer[time.Time]
	clock.Store(&now)
	repo := spend.NewMemory()
	must(t, set(repo, spend.Limit{Key: "project", MaxBudget: 1, BudgetDuration: "1d"}))
	tr := newTracker(t, repo, spend.WithClock(func() time.Time { return *clock.Load() }))
	a := []spend.Scope{{Key: "project", Value: "a"}}

	tr.Record(spendtest.Call(2, a...))
	must(t, tr.Flush(ctx))
	if err := tr.Check(ctx, a); err == nil {
		t.Fatal("spent 2 of 1")
	}
	next := now.Add(25 * time.Hour)
	clock.Store(&next)
	must(t, tr.Check(ctx, a))
}

// failing fails every call while it is set.
type failing struct {
	spend.Repository
	fail atomic.Bool
}

var errDown = errors.New("database down")

func (f *failing) Limits(ctx context.Context, s []spend.Scope) ([]spend.Limit, error) {
	if f.fail.Load() {
		return nil, errDown
	}
	return f.Repository.Limits(ctx, s)
}

func (f *failing) AddSpend(ctx context.Context, s spend.Scope, amount float64, now time.Time) error {
	if f.fail.Load() {
		return errDown
	}
	return f.Repository.AddSpend(ctx, s, amount, now)
}

func TestTrackerKeepsWhatItCannotWrite(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mem := spend.NewMemory()
	must(t, set(mem, spend.Limit{Key: "project", MaxBudget: 1}))
	repo := &failing{Repository: mem}
	repo.fail.Store(true)
	tr := newTracker(t, repo)
	a := []spend.Scope{{Key: "project", Value: "a"}}

	// a database that cannot tell the budget lets the call through
	must(t, tr.Check(ctx, a))
	tr.Record(spendtest.Call(2, a...))
	if err := tr.Flush(ctx); err == nil {
		t.Fatal("Flush hid the failure to write")
	}
	if s, _ := mem.Spends(ctx, a); len(s) != 0 {
		t.Fatalf("written while down: %+v", s)
	}
	repo.fail.Store(false)
	// what is not written does not count
	must(t, tr.Check(ctx, a))
	must(t, tr.Close(ctx))
	if s, _ := mem.Spends(ctx, a); len(s) != 1 || s[0].Amount != 2 {
		t.Fatalf("written on close: %+v", s)
	}
}

func TestTrackerWritesOnItsOwn(t *testing.T) {
	t.Parallel()
	mem := spend.NewMemory()
	tr := spend.NewTracker(mem, spend.WithFlushInterval(10*time.Millisecond), spend.WithLogger(quiet))
	defer func() { _ = tr.Close(context.Background()) }()
	a := []spend.Scope{{Key: "k", Value: "v"}}
	tr.Record(spendtest.Call(0.5, a...))
	tr.Record(spendtest.Call(0, a...)) // nothing
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if s, _ := mem.Spends(t.Context(), a); len(s) == 1 && s[0].Amount == 0.5 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the worker did not write the spend")
}

func TestTrackerDropsWhatItNoLongerNeeds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mem := spend.NewMemory()
	now := time.Now()
	tr := newTracker(t, mem, spend.WithCacheTTL(time.Minute), spend.WithClock(func() time.Time { return now }))
	for i := range 100 {
		s := []spend.Scope{{Key: "session", Value: strconv.Itoa(i)}}
		must(t, tr.Check(ctx, s))
		tr.Record(spendtest.Call(0.01, s...))
	}
	if n := spend.HeldScopes(tr); n != 100 {
		t.Fatalf("%d scopes held", n)
	}
	// cached for a minute
	spend.Sweep(tr, now)
	if n := spend.HeldScopes(tr); n != 100 {
		t.Fatalf("%d scopes held before the cache expires", n)
	}
	spend.Sweep(tr, now.Add(time.Minute))
	if n := spend.HeldScopes(tr); n != 0 {
		t.Fatalf("%d scopes held once nothing is cached", n)
	}
	// dropping what it held does not lose what was spent
	must(t, tr.Flush(ctx))
	must(t, set(mem, spend.Limit{Key: "session", MaxBudget: 0.01}))
	if err := tr.Check(ctx, []spend.Scope{{Key: "session", Value: "7"}}); err == nil {
		t.Fatal("the written spend does not count")
	}
}

// Past the pending bound, the oldest calls are dropped (and the amounts a failed write left).
func TestTrackerBoundsWhatItKeeps(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mem := spend.NewMemory()
	repo := &failing{Repository: mem}
	tr := newTracker(t, repo, spend.WithMaxPending(3))
	scope := func(i int) spend.Scope { return spend.Scope{Key: "session", Value: strconv.Itoa(i)} }
	for i := range 5 {
		tr.Record(spendtest.Call(1, scope(i)))
	}
	repo.fail.Store(true)
	if err := tr.Flush(ctx); err == nil {
		t.Fatal("Flush hid the failure to write")
	}
	// the 3 amounts left take the bound: a new call is dropped until they are written
	tr.Record(spendtest.Call(1, scope(5)))
	repo.fail.Store(false)
	must(t, tr.Flush(ctx))
	for i := range 6 {
		got, err := mem.Spends(ctx, []spend.Scope{scope(i)})
		must(t, err)
		if kept := i >= 2 && i <= 4; (len(got) == 1) != kept {
			t.Fatalf("call %d: written %+v, kept %v", i, got, kept)
		}
	}
}

// committing writes to the stored spend and waits for release before it returns.
type committing struct {
	spend.Repository
	committed chan struct{}
	release   chan struct{}
}

func (c *committing) AddSpend(ctx context.Context, s spend.Scope, amount float64, now time.Time) error {
	err := c.Repository.AddSpend(ctx, s, amount, now)
	c.committed <- struct{}{}
	<-c.release
	return err
}

// A check does not wait for a write in flight, and sees it once it lands.
func TestTrackerDoesNotWaitForAWrite(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mem := spend.NewMemory()
	a := []spend.Scope{{Key: "project", Value: "a"}}
	must(t, mem.AddSpend(ctx, a[0], 9.9, time.Now()))
	must(t, set(mem, spend.Limit{Key: "project", MaxBudget: 10}))
	repo := &committing{Repository: mem, committed: make(chan struct{}, 10), release: make(chan struct{})}
	tr := newTracker(t, repo, spend.WithCacheTTL(time.Hour))
	must(t, tr.Check(ctx, a))
	tr.Record(spendtest.Call(0.2, a...))
	flushed := make(chan error, 1)
	go func() { flushed <- tr.Flush(ctx) }()
	<-repo.committed
	checked := make(chan error, 1)
	go func() { checked <- tr.Check(ctx, a) }()
	select {
	case err := <-checked:
		// the cached spend, from before the write
		must(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the check waited for the write")
	}
	close(repo.release)
	must(t, <-flushed)
	// the write dropped the cache: 10.1 of 10
	if err := tr.Check(ctx, a); err == nil {
		t.Fatal("the written spend does not count")
	}
}

func set(repo spend.Repository, l spend.Limit) error {
	_, err := repo.SetLimit(context.Background(), l)
	return err
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
