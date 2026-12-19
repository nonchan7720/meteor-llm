package router

import (
	"context"
	"sync"
	"testing"
	"time"
)

// The map LiteLLM writes (here as its probe read it, and as its sync path's Python repr) is read
// with the current minute's counts; the other minutes' are of no use.
func TestDecodeLatencyMap(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 7, 24, 30, 0, time.Local)
	for _, v := range []string{
		`{"a": {"latency_normalized": [0.0013464], "2026-12-17-07-24": {"tpm": 0, "rpm": 1}}, ` +
			`"b": {"latency_normalized": [0, 0.014886], "2026-12-17-07-23": {"tpm": 5, "rpm": 2}, "2026-12-17-07-24": {"tpm": 7, "rpm": 1}, "time_to_first_token_seconds": [0.014843]}}`,
		`{'a': {'latency_normalized': [0.0013464], '2026-12-17-07-24': {'tpm': 0, 'rpm': 1}}, ` +
			`'b': {'latency_normalized': [0, 0.014886], '2026-12-17-07-23': {'tpm': 5, 'rpm': 2}, '2026-12-17-07-24': {'tpm': 7, 'rpm': 1}, 'time_to_first_token_seconds': [0.014843]}}`,
	} {
		got, err := decodeLatencies(v, now)
		if err != nil {
			t.Fatal(err)
		}
		a, b := got["a"], got["b"]
		if a == nil || b == nil || len(got) != 2 {
			t.Fatalf("%s: decoded %v", v, got)
		}
		m := unixMinute(now)
		if a.minute != m || a.tpm != 0 || a.rpm != 1 || len(a.latency) != 1 || a.latency[0] != 0.0013464 || a.ttft != nil {
			t.Errorf("a: %+v", *a)
		}
		if b.minute != m || b.tpm != 7 || b.rpm != 1 || len(b.latency) != 2 || b.latency[0] != 0 || b.latency[1] != 0.014886 ||
			len(b.ttft) != 1 || b.ttft[0] != 0.014843 {
			t.Errorf("b: %+v", *b)
		}
	}
	for _, bad := range []string{`[]`, `{"a": []}`, `{"a": {"latency_normalized": ["x"]}}`, `nope`} {
		if _, err := decodeLatencies(bad, now); err == nil {
			t.Errorf("%s: decoded", bad)
		}
	}
}

// writes is a fake sharedLatencies that holds the first write until released.
type writes struct {
	mu      sync.Mutex
	values  []string
	started chan struct{}
	release chan struct{}
}

func (w *writes) Latencies(context.Context, string) (string, bool) { return "", false }

func (w *writes) SetLatencies(_ context.Context, _, value string, _ time.Duration) {
	w.mu.Lock()
	first := len(w.values) == 0
	w.values = append(w.values, value)
	w.mu.Unlock()
	if first {
		close(w.started)
		<-w.release
	}
}

// The instance writes a group once at a time, the latest samples last: samples learned while a
// write is on its way are written after it, those in between are skipped.
func TestLatencyWritesInOrder(t *testing.T) {
	t.Parallel()
	w := &writes{started: make(chan struct{}), release: make(chan struct{})}
	l := newLatencies()
	l.shared = w
	l.inUse.Store(true)
	done := make(chan struct{})
	l.background = func(f func()) {
		go func() {
			defer close(done)
			f()
		}()
	}
	ctx := context.Background()
	now := time.Unix(1_765_000_000, 0)
	l.served(ctx, "g", "a", 1, nil, 0, now, StrategyArgs{})
	<-w.started
	l.served(ctx, "g", "a", 2, nil, 0, now, StrategyArgs{})
	l.served(ctx, "g", "a", 3, nil, 0, now, StrategyArgs{})
	close(w.release)
	<-done
	minute := now.Local().Format(latencyMinute)
	want := []string{
		`{"a": {"latency_normalized": [1.0], "` + minute + `": {"tpm": 0, "rpm": 1}}}`,
		`{"a": {"latency_normalized": [1.0, 2.0, 3.0], "` + minute + `": {"tpm": 0, "rpm": 3}}}`,
	}
	if len(w.values) != 2 || w.values[0] != want[0] || w.values[1] != want[1] {
		t.Errorf("wrote %q, want %q", w.values, want)
	}
}
