package spend_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

// chanQueue is a queue in memory that delivers each message twice (at least once), and fails to
// publish while down is set.
type chanQueue struct {
	ch   chan []byte
	down atomic.Bool
	mu   sync.Mutex
	ids  []string
}

func newChanQueue() *chanQueue { return &chanQueue{ch: make(chan []byte, 100)} }

func (q *chanQueue) Publish(_ context.Context, b spend.Batch) error {
	if q.down.Load() {
		return errDown
	}
	q.mu.Lock()
	q.ids = append(q.ids, b.ID)
	q.mu.Unlock()
	data, err := b.Encode()
	if err != nil {
		return err
	}
	q.ch <- data
	q.ch <- data
	return nil
}

func (q *chanQueue) Consume(ctx context.Context, handle func(context.Context, spend.Batch) error) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case data := <-q.ch:
			b, err := spend.DecodeBatch(data)
			if err != nil {
				return err
			}
			if err := handle(ctx, b); err != nil {
				q.ch <- data
			}
		}
	}
}

func (q *chanQueue) Close() error { return nil }

func TestTrackerThroughAQueue(t *testing.T) {
	ctx := t.Context()
	repo := spend.NewMemory()
	must(t, set(repo, spend.Limit{Key: "project", MaxBudget: 1}))
	q := newChanQueue()
	tr := newTracker(t, repo, spend.WithQueue(q), spend.WithCacheTTL(time.Hour))
	a := []spend.Scope{{Key: "project", Value: "a"}}
	must(t, tr.Check(ctx, a)) // the stored spend is read (and cached) before the amount is sent

	// a queue that is down keeps the batch, sent again with its ID
	q.down.Store(true)
	tr.Record(a, 0.6)
	if err := tr.Flush(ctx); err == nil {
		t.Fatal("Flush hid the failure to publish")
	}
	must(t, tr.Check(ctx, a))
	q.down.Store(false)
	tr.Record(a, 0.6)
	must(t, tr.Flush(ctx))
	if len(q.ids) != 2 || q.ids[0] == q.ids[1] {
		t.Fatalf("published %v", q.ids)
	}
	// sent but not written by a consumer yet: still counted
	var exceeded *spend.ExceededError
	if err := tr.Check(ctx, a); !errors.As(err, &exceeded) {
		t.Fatalf("check after publishing 1.2 of 1: %v", err)
	}
	if s, _ := repo.Spends(ctx, a); len(s) != 0 {
		t.Fatalf("written without a consumer: %+v", s)
	}

	consumed, stop := context.WithCancel(ctx)
	done := make(chan error)
	go func() { done <- spend.Consume(consumed, q, repo, quiet) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s, _ := repo.Spends(ctx, a)
		if len(s) == 1 && s[0].Amount == 1.2 && len(q.ch) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("consumed spends %+v", s)
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// each batch delivered twice, counted once
	if s, _ := repo.Spends(ctx, a); s[0].Amount != 1.2 {
		t.Fatalf("spend %v", s[0].Amount)
	}
}

func TestBatchEncoding(t *testing.T) {
	b := spend.Batch{ID: "b1", At: time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC), Amounts: []spend.Amount{{Key: "k", Value: "v", Amount: 0.25}}}
	data, err := b.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"v":1,"id":"b1","at":"2026-01-02T03:04:05.000000006Z","spends":[{"key":"k","value":"v","amount":0.25}]}`; string(data) != want {
		t.Fatalf("encoded %s", data)
	}
	got, err := spend.DecodeBatch(data)
	if err != nil || got.ID != b.ID || !got.At.Equal(b.At) || len(got.Amounts) != 1 || got.Amounts[0] != b.Amounts[0] {
		t.Fatalf("decoded %+v %v", got, err)
	}
	for _, bad := range []string{`{`, `{"v":2,"id":"b","at":"2026-01-02T03:04:05Z"}`, `{"v":1,"at":"2026-01-02T03:04:05Z"}`} {
		if _, err := spend.DecodeBatch([]byte(bad)); err == nil {
			t.Errorf("%s decoded", bad)
		}
	}
}

// Through a queue, an amount sent is remembered for the checks for a while, then dropped.
func TestTrackerForgetsWhatItPublishedLongAgo(t *testing.T) {
	ctx := t.Context()
	var mu sync.Mutex
	now := time.Now()
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	q := newChanQueue()
	tr := newTracker(t, spend.NewMemory(), spend.WithQueue(q), spend.WithCacheTTL(time.Second), spend.WithClock(clock))
	a := []spend.Scope{{Key: "session", Value: "s1"}}
	tr.Record(a, 0.5)
	must(t, tr.Flush(ctx))
	spend.Sweep(tr, now.Add(30*time.Second))
	if n := spend.HeldScopes(tr); n != 1 {
		t.Fatalf("%d scopes held while the amount sent is remembered", n)
	}
	spend.Sweep(tr, now.Add(2*time.Minute))
	if n := spend.HeldScopes(tr); n != 0 {
		t.Fatalf("%d scopes held long after", n)
	}
}
