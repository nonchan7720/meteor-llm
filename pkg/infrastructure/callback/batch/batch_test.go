package batch_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/batch"
)

type sink struct {
	mu      sync.Mutex
	batches [][]int
	fail    int // the number of sends that requeue
	sent    chan struct{}
}

func (s *sink) send(_ context.Context, items []int) []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail > 0 {
		s.fail--
		return items
	}
	s.batches = append(s.batches, slices.Clone(items))
	if s.sent != nil {
		s.sent <- struct{}{}
	}
	return nil
}

func (s *sink) got() [][]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.batches)
}

func TestFlushOnBatchSize(t *testing.T) {
	t.Parallel()
	s := &sink{}
	b := batch.New(s.send, batch.Options{Size: 2, Interval: time.Hour})
	ctx := t.Context()
	b.Add(ctx, 1)
	if len(s.got()) != 0 {
		t.Fatal("sent before the batch was full")
	}
	b.Add(ctx, 2)
	b.Add(ctx, 3)
	if got := s.got(); len(got) != 1 || !slices.Equal(got[0], []int{1, 2}) {
		t.Fatalf("batches: %v", got)
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if got := s.got(); len(got) != 2 || !slices.Equal(got[1], []int{3}) {
		t.Fatalf("close did not send the rest: %v", got)
	}
	b.Add(ctx, 4) // after Close: sent at once
	if got := s.got(); len(got) != 3 {
		t.Fatalf("add after close: %v", got)
	}
}

func TestPeriodicFlush(t *testing.T) {
	t.Parallel()
	s := &sink{sent: make(chan struct{}, 1)}
	b := batch.New(s.send, batch.Options{Size: 100, Interval: 10 * time.Millisecond})
	defer func() { _ = b.Close(context.Background()) }()
	b.Add(t.Context(), 7)
	select {
	case <-s.sent:
	case <-time.After(5 * time.Second):
		t.Fatal("no periodic flush")
	}
	if got := s.got(); !slices.Equal(got[0], []int{7}) {
		t.Fatalf("batches: %v", got)
	}
}

func TestRequeueKeepsOrderAndCap(t *testing.T) {
	t.Parallel()
	s := &sink{fail: 1}
	b := batch.New(s.send, batch.Options{Size: 10, Interval: time.Hour, MaxQueue: 3})
	ctx := t.Context()
	for i := range 4 {
		b.Add(ctx, i)
	}
	b.Flush(ctx) // requeued: [0 1 2 3] capped to the newest three
	if b.Len() != 3 {
		t.Fatalf("queue after a failed send: %d", b.Len())
	}
	b.Flush(ctx)
	if got := s.got(); len(got) != 1 || !slices.Equal(got[0], []int{1, 2, 3}) {
		t.Fatalf("batches: %v", got)
	}
}

func TestDefaults(t *testing.T) {
	t.Setenv("DEFAULT_BATCH_SIZE", "7")
	t.Setenv("DEFAULT_FLUSH_INTERVAL_SECONDS", "2")
	if batch.DefaultSize() != 7 || batch.DefaultInterval() != 2*time.Second {
		t.Errorf("defaults: %d %s", batch.DefaultSize(), batch.DefaultInterval())
	}
	t.Setenv("DEFAULT_BATCH_SIZE", "x")
	if batch.DefaultSize() != 512 {
		t.Errorf("invalid env: %d", batch.DefaultSize())
	}
}

// A send that hangs must not hold Close past its deadline, also when the periodic flush started it.
func TestCloseKeepsItsDeadline(t *testing.T) {
	t.Parallel()
	started := make(chan struct{}, 1)
	hang := func(ctx context.Context, items []int) []int {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil
	}
	b := batch.New(hang, batch.Options{Size: 10, Interval: 10 * time.Millisecond})
	b.Add(t.Context(), 1)
	<-started // the periodic flush is sending

	b.Add(t.Context(), 2)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	begin := time.Now()
	if err := b.Close(ctx); err == nil {
		t.Error("Close returned no error past its deadline")
	}
	if d := time.Since(begin); d > time.Second {
		t.Errorf("Close took %v", d)
	}
}
