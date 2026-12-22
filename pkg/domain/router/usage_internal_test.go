package router

import (
	"context"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// The check within the slot counts a request to the deployment, and refuses one over its rpm with
// a 429 that asks for a minute; the refusal cools the deployment down for the router's cooldown
// time, not the minute. A deployment without an rpm is counted, never refused.
func TestUsageAdmit(t *testing.T) {
	t.Parallel()
	u := newUsage()
	now := time.Unix(1_765_000_000, 0)
	d := llm.Deployment{ID: "a", ModelName: "g", Routing: llm.Routing{RPM: new(1.0)}}
	if err := u.admit(context.Background(), d, now, StrategyArgs{}); err != nil {
		t.Fatal(err)
	}
	err := u.admit(context.Background(), d, now, StrategyArgs{})
	f := FailureOf(err)
	if f.Status != 429 || f.RetryAfter != time.Minute || !f.routerCooldown || f.unsent {
		t.Fatalf("%v: %+v", err, f)
	}
	r := &Router{settings: DefaultSettings()}
	if got := r.cooldownTime(d, f, nil); got != DefaultCooldownTime {
		t.Errorf("cools down for %v, want %v", got, DefaultCooldownTime)
	}
	free := llm.Deployment{ID: "b"}
	for range 3 {
		if err := u.admit(context.Background(), free, now, StrategyArgs{}); err != nil {
			t.Fatal(err)
		}
	}
	if n, _ := u.get("b", requests, now); n != 3 {
		t.Errorf("counted %v, want 3", n)
	}
}

// sharedCounts is a fake sharedUsage: the counts of every instance.
type sharedCounts struct {
	mu     sync.Mutex
	counts map[string]float64
	// duringAdd runs while an add is on its way, as another call of the instance would.
	duringAdd func()
}

func (s *sharedCounts) ReadUsage(_ context.Context, keys []string, _ time.Time) map[string]float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]float64{}
	for _, k := range keys {
		if n, ok := s.counts[k]; ok {
			out[k] = n
		}
	}
	return out
}

func (s *sharedCounts) AddUsage(_ context.Context, by map[string]float64, _ time.Duration) map[string]float64 {
	s.mu.Lock()
	for k, n := range by {
		s.counts[k] += n
	}
	out := maps.Clone(s.counts)
	during := s.duringAdd
	s.duringAdd = nil
	s.mu.Unlock()
	if during != nil {
		during()
	}
	return out
}

// Like LiteLLM's sync of its queued increments, the requests the instance counts are added to the
// shared count, whose total then replaces the instance's own, plus what it counted meanwhile: the
// rpm limit holds for the calls of every instance.
func TestUsageSharesRequests(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_765_000_000, 0)
	key := "a:openai/m:rpm:" + now.UTC().Format("15-04")
	shared := &sharedCounts{counts: map[string]float64{}}
	u := newUsage()
	u.shared, u.background = shared, func(f func()) { f() }
	u.inUse.Store(true)
	d := llm.Deployment{ID: "a", ModelName: "g", Provider: llm.ProviderOpenAI, UpstreamModel: "m", Routing: llm.Routing{RPM: new(4.0)}}
	ctx := context.Background()
	if err := u.admit(ctx, d, now, StrategyArgs{}); err != nil {
		t.Fatal(err)
	}
	shared.counts[key]++ // another instance's call
	// a call counted while the count is on its way is added to the total that comes back
	shared.duringAdd = func() {
		if err := u.admit(ctx, d, now, StrategyArgs{}); err != nil {
			t.Error(err)
		}
	}
	if err := u.admit(ctx, d, now, StrategyArgs{}); err != nil {
		t.Fatal(err)
	}
	if n, _ := u.get("a", requests, now); n != 4 || shared.counts[key] != 4 {
		t.Fatalf("counted %v here and %v in all, want 4 and 4", n, shared.counts[key])
	}
	if err := u.admit(ctx, d, now, StrategyArgs{}); FailureOf(err).Status != 429 {
		t.Errorf("a fifth call in the minute: %v, want a 429", err)
	}
}

// The writes run in the order they were added, also where the background runs them at once.
func TestInOrder(t *testing.T) {
	t.Parallel()
	var q inOrder
	var got []int
	for i := range 3 {
		q.add(func(f func()) { f() }, func() {
			got = append(got, i)
			if i == 0 {
				q.add(func(func()) { t.Error("a second run started") }, func() { got = append(got, 10) })
			}
		})
	}
	if !slices.Equal(got, []int{0, 10, 1, 2}) {
		t.Errorf("ran %v", got)
	}
}
