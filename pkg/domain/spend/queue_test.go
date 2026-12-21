package spend_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend/spendtest"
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
	tr.Record(spendtest.Call(0.6, a...))
	if err := tr.Flush(ctx); err == nil {
		t.Fatal("Flush hid the failure to publish")
	}
	must(t, tr.Check(ctx, a))
	q.down.Store(false)
	tr.Record(spendtest.Call(0.6, a...))
	must(t, tr.Flush(ctx))
	if len(q.ids) != 2 || q.ids[0] == q.ids[1] {
		t.Fatalf("published %v", q.ids)
	}
	// sent but not written by a consumer yet: not counted
	must(t, tr.Check(ctx, a))
	if s, _ := repo.Spends(ctx, a); len(s) != 0 {
		t.Fatalf("written without a consumer: %+v", s)
	}

	consumed, stop := context.WithCancel(ctx)
	done := make(chan error)
	go func() { done <- spend.Consume(consumed, q, repo, cost.DefaultPricer(), quiet) }()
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
	// written by another process, the spend counts once the cache is read again
	tr.Forget(a...)
	var exceeded *spend.ExceededError
	if err := tr.Check(ctx, a); !errors.As(err, &exceeded) {
		t.Fatalf("check after writing 1.2 of 1: %v", err)
	}
}

func TestBatchEncoding(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	call := spend.Call{ID: "c1", At: at, Session: "s1", Scopes: []spend.Scope{{Key: "k", Value: "v"}}, Record: cost.Record{
		API: cost.MessagesAPI, Provider: "anthropic", Models: []string{"claude-x"},
		Response: map[string]any{"usage": map[string]any{"input_tokens": 3}},
	}}
	b := spend.NewBatch("b1", at, "s1", []spend.Call{call})
	data, err := b.Encode()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"v":1,"id":"b1","at":"2026-01-02T03:04:05.000000006Z","session":"s1","calls":[{"id":"c1","at":"2026-01-02T03:04:05.000000006Z",` +
		`"scopes":[{"key":"k","value":"v"}],"record":{"api":"messages","provider":"anthropic","models":["claude-x"],"response":{"usage":{"input_tokens":3}}}}]}`
	if string(data) != want {
		t.Fatalf("encoded %s", data)
	}
	got, err := spend.DecodeBatch(data)
	if err != nil || got.ID != b.ID || !got.At.Equal(b.At) || got.Group() != "s1" || len(got.Calls) != 1 {
		t.Fatalf("decoded %+v %v", got, err)
	}
	if c := got.Calls[0]; c.ID != "c1" || c.Session != "s1" || c.Scopes[0] != call.Scopes[0] ||
		c.Record.Response["usage"].(map[string]any)["input_tokens"] != json.Number("3") {
		t.Fatalf("decoded call %+v", c)
	}
	if none := spend.NewBatch("b2", at, "", nil); none.Group() != "b2" {
		t.Errorf("group of a batch of no session: %q", none.Group())
	}
	for _, bad := range []string{`{`, `{"v":0,"id":"b","at":"2026-01-02T03:04:05Z"}`, `{"v":3,"id":"b","at":"2026-01-02T03:04:05Z"}`,
		`{"v":1,"at":"2026-01-02T03:04:05Z"}`} {
		if _, err := spend.DecodeBatch([]byte(bad)); err == nil {
			t.Errorf("%s decoded", bad)
		}
	}
}

// A batch with a call carrying a settled price is sent as version 2, which a reader of version 1
// refuses rather than count it without that price; one with none still as version 1.
func TestBatchVersion(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	plain := spend.Call{ID: "c1", At: at, Scopes: []spend.Scope{{Key: "k", Value: "v"}}, Record: cost.Record{API: cost.ChatAPI}}
	settled := plain
	settled.ID, settled.Record.Settled = "c2", &cost.Priced{Cost: 0.25}
	for _, c := range []struct {
		calls []spend.Call
		want  int
	}{{nil, 1}, {[]spend.Call{plain}, 1}, {[]spend.Call{plain, settled}, 2}} {
		data, err := spend.NewBatch("b", at, "", c.calls).Encode()
		if err != nil {
			t.Fatal(err)
		}
		var v struct {
			V int `json:"v"`
		}
		if err := json.Unmarshal(data, &v); err != nil || v.V != c.want {
			t.Errorf("%d calls: version %d, want %d (%v)", len(c.calls), v.V, c.want, err)
		}
		got, err := spend.DecodeBatch(data)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(got.Calls); n != len(c.calls) || (n == 2 && (got.Calls[1].Record.Settled == nil || got.Calls[1].Record.Settled.Cost != 0.25)) {
			t.Errorf("decoded %+v", got.Calls)
		}
	}
}

// A batch is of one session; the calls of none are a batch of their own.
func TestTrackerBatchesBySession(t *testing.T) {
	q := newChanQueue()
	tr := newTracker(t, spend.NewMemory(), spend.WithQueue(q))
	a := spend.Scope{Key: "project", Value: "a"}
	for _, session := range []string{"s1", "s2", "s1", "", ""} {
		c := spendtest.Call(0.1, a)
		c.Session = session
		tr.Record(c)
	}
	must(t, tr.Flush(t.Context()))
	calls := map[string]int{}
	for range 3 {
		b, err := spend.DecodeBatch(<-q.ch)
		<-q.ch // delivered twice
		if err != nil {
			t.Fatal(err)
		}
		calls[b.Session] += len(b.Calls)
		if b.Group() != cmp.Or(b.Session, b.ID) {
			t.Errorf("group %q of %+v", b.Group(), b)
		}
	}
	if len(q.ch) != 0 || calls["s1"] != 2 || calls["s2"] != 1 || calls[""] != 2 {
		t.Errorf("calls by session %v, %d messages left", calls, len(q.ch))
	}
}

// The calls carrying a settled price go in batches of their own (version 2): a reader of version 1
// drops those, and the session's other calls, in a batch of version 1, are still counted.
func TestTrackerBatchesSettledApart(t *testing.T) {
	q := newChanQueue()
	tr := newTracker(t, spend.NewMemory(), spend.WithQueue(q))
	a := spend.Scope{Key: "project", Value: "a"}
	for _, settled := range []bool{false, true, false, true} {
		c := spendtest.Call(0.1, a)
		c.Session = "s1"
		if settled {
			c.Record.Settled = &cost.Priced{Cost: 0.25}
		}
		tr.Record(c)
	}
	must(t, tr.Flush(t.Context()))
	byVersion, batches := map[int]int{}, 0
	for len(q.ch) > 0 {
		data := <-q.ch
		<-q.ch // delivered twice
		batches++
		var v struct {
			V int `json:"v"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			t.Fatal(err)
		}
		b, err := spend.DecodeBatch(data)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range b.Calls {
			if (c.Record.Settled != nil) != (v.V == 2) {
				t.Errorf("a call settled %v in a batch of version %d", c.Record.Settled != nil, v.V)
			}
		}
		if b.Session != "s1" {
			t.Errorf("session %q", b.Session)
		}
		byVersion[v.V] += len(b.Calls)
	}
	if batches != 2 || byVersion[1] != 2 || byVersion[2] != 2 {
		t.Errorf("calls by version %v in %d batches", byVersion, batches)
	}
}

// The calls of a session past what a message holds are sent in more batches.
func TestTrackerSplitsALargeSession(t *testing.T) {
	q := newChanQueue()
	q.ch = make(chan []byte, 1000)
	tr := newTracker(t, spend.NewMemory(), spend.WithQueue(q))
	for range 1000 {
		c := spendtest.Call(0.001, spend.Scope{Key: "project", Value: "a"})
		c.Session = "s1"
		tr.Record(c)
	}
	must(t, tr.Flush(t.Context()))
	n, ids := 0, map[string]bool{}
	for len(q.ch) > 0 {
		data := <-q.ch
		<-q.ch
		if len(data) > 256<<10 {
			t.Errorf("a message of %d bytes", len(data))
		}
		b, err := spend.DecodeBatch(data)
		if err != nil {
			t.Fatal(err)
		}
		n += len(b.Calls)
		ids[b.ID] = true
	}
	if n != 1000 || len(ids) < 2 {
		t.Errorf("%d calls in %d batches", n, len(ids))
	}
}

// The queue's consumer prices the calls, as its config says: not as the process that published them.
func TestConsumerPricesTheCalls(t *testing.T) {
	ctx := t.Context()
	repo := spend.NewMemory()
	q := newChanQueue()
	tr := newTracker(t, repo, spend.WithQueue(q))
	a := spend.Scope{Key: "project", Value: "a"}
	tr.Record(spendtest.Call(1, a))
	must(t, tr.Flush(ctx))
	half := cost.Pricer{Map: cost.Default(), Adjustments: cost.Adjustments{Discounts: []cost.Discount{{Key: "openai", Fraction: 0.5}}}}
	consumed, stop := context.WithCancel(ctx)
	done := make(chan error)
	go func() { done <- spend.Consume(consumed, q, repo, half, quiet) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if s, _ := repo.Spends(ctx, []spend.Scope{a}); len(s) == 1 && len(q.ch) == 0 {
			if s[0].Amount != 0.5 {
				t.Errorf("spend %v, want 0.5", s[0].Amount)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not consumed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	must(t, <-done)
}
