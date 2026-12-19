package spendqueue_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend/spendtest"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// unique names the resources of one test run, so that a broker other runs share does not mix them.
func unique(t *testing.T) string {
	return fmt.Sprintf("meteor-test-%s-%d", strings.ToLower(strings.NewReplacer("/", "-", "_", "-").Replace(t.Name())), time.Now().UnixNano())
}

// flaky is a repository that fails the first write of every batch: the queue delivers it again.
type flaky struct {
	*spend.Memory
	mu     sync.Mutex
	failed map[string]bool
	fails  atomic.Int64
}

func (f *flaky) Apply(ctx context.Context, b spend.Tally) error {
	f.mu.Lock()
	first := !f.failed[b.ID]
	f.failed[b.ID] = true
	f.mu.Unlock()
	if first {
		f.fails.Add(1)
		return fmt.Errorf("database down")
	}
	return f.Memory.Apply(ctx, b)
}

// conformance checks a queue: what publisher publishes (a batch twice, and a message that is no
// batch, which raw publishes) reaches the consumers that newConsumer makes, two at once, and is
// counted once; with failing, the first write of each batch fails and the batch is delivered again.
func conformance(t *testing.T, publisher spend.Queue, newConsumer func() spend.Queue, raw func([]byte), failing bool) {
	t.Helper()
	// a broker that does not answer fails the test rather than holding it
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	const n = 12
	at := time.Now().UTC().Truncate(time.Second)
	for i := range n {
		// two calls of 0.5 of the session i: its consumer prices them
		all, session := spend.Scope{Key: "project", Value: "all"}, spend.Scope{Key: "session", Value: fmt.Sprint(i)}
		b := spend.NewBatch(fmt.Sprintf("batch-%d", i), at, fmt.Sprintf("session-%d", i),
			[]spend.Call{spendtest.Call(0.5, all, session), spendtest.Call(0.5, all)})
		if err := publisher.Publish(ctx, b); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			// delivered at least once: a batch published again counts once
			if err := publisher.Publish(ctx, b); err != nil {
				t.Fatal(err)
			}
		}
	}
	if raw != nil {
		raw([]byte(`not a batch`))
	}

	mem := spend.NewMemory()
	var repo spend.Repository = mem
	f := &flaky{Memory: mem, failed: map[string]bool{}}
	if failing {
		repo = f
	}
	consuming, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for range 2 {
		q := newConsumer()
		wg.Go(func() {
			if err := spend.Consume(consuming, q, repo, cost.DefaultPricer(), quiet); err != nil {
				t.Error(err)
			}
			_ = q.Close()
		})
	}
	defer func() {
		stop()
		wg.Wait()
	}()

	all := spend.Scope{Key: "project", Value: "all"}
	deadline := time.Now().Add(60 * time.Second)
	for {
		s, _ := mem.Spends(ctx, []spend.Scope{all})
		if len(s) == 1 && s[0].Amount == n {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("consumed %+v of %d", s, n)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// nothing more arrives: each batch counted once
	time.Sleep(300 * time.Millisecond)
	stop()
	wg.Wait()
	scopes := []spend.Scope{all}
	for i := range n {
		scopes = append(scopes, spend.Scope{Key: "session", Value: fmt.Sprint(i)})
	}
	spends, _ := mem.Spends(ctx, scopes)
	if len(spends) != n+1 {
		t.Fatalf("%d spends, want %d", len(spends), n+1)
	}
	for _, s := range spends {
		want := 0.5
		if s.Scope == all {
			want = n
		}
		if math.Abs(s.Amount-want) > 1e-9 || !s.UpdatedAt.Equal(at) {
			t.Errorf("%s: %v at %v, want %v at %v", s.Scope, s.Amount, s.UpdatedAt, want, at)
		}
	}
	if failing && f.fails.Load() < n {
		t.Errorf("%d first writes failed, want %d", f.fails.Load(), n)
	}
}
