package router_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

// store is a fake shared store: values with their time to live, the reads it answered, and an
// error to answer every call with while down.
type store struct {
	mu     sync.Mutex
	values map[string]string
	ttls   map[string]time.Duration
	reads  [][]string
	down   bool
	// duringRead runs while MGet reads, as another call of the instance would.
	duringRead func()
}

func newStore() *store { return &store{values: map[string]string{}, ttls: map[string]time.Duration{}} }

var errDown = errors.New("store down")

func (s *store) MGet(ctx context.Context, keys []string) (map[string]string, error) {
	s.mu.Lock()
	if s.down {
		s.mu.Unlock()
		return nil, errDown
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.reads = append(s.reads, keys)
	out := map[string]string{}
	for _, k := range keys {
		if v, ok := s.values[k]; ok {
			out[k] = v
		}
	}
	during := s.duringRead
	s.duringRead = nil
	s.mu.Unlock()
	if during != nil {
		during() // after the values were read, before they arrive
	}
	return out, nil
}

func (s *store) SetEX(ctx context.Context, key, value string, ttl time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		return errDown
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.values[key], s.ttls[key] = value, ttl
	return nil
}

func (s *store) IncrBy(ctx context.Context, key string, by float64, ttl time.Duration) (float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		return 0, errDown
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var n float64
	if v, ok := s.values[key]; ok {
		n = mustFloat(v)
	}
	n += by
	s.values[key] = formatFloat(n)
	if _, ok := s.ttls[key]; !ok {
		s.ttls[key] = ttl
	}
	return n, nil
}

func mustFloat(s string) float64 {
	n, _ := strconv.ParseFloat(s, 64)
	return n
}

func formatFloat(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }

func (s *store) readKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, r := range s.reads {
		out = append(out, strings.Join(r, ","))
	}
	return out
}

var t0 = time.Unix(1_765_000_000, 0)

// A cooldown is written under LiteLLM's key for its whole seconds, and another instance sharing
// the store sees it; one under a second stays in the process, as LiteLLM's SET EX 0 fails.
func TestSharedCooldown(t *testing.T) {
	st := newStore()
	a, b := router.NewSharedState(st), router.NewSharedState(st)
	ctx := context.Background()
	c := router.Cooldown{ExceptionReceived: "boom", StatusCode: "429", Timestamp: float64(t0.Unix()), CooldownTime: 5.5}
	a.SetCooldown(ctx, "d1", c)
	if st.values["deployment:d1:cooldown"] != c.Encode() || st.ttls["deployment:d1:cooldown"] != 5*time.Second {
		t.Fatalf("stored %q for %v", st.values["deployment:d1:cooldown"], st.ttls["deployment:d1:cooldown"])
	}
	if got := b.Cooldowns(ctx, []string{"d1", "d2"}, t0.Add(time.Second)); got["d1"] != c || len(got) != 1 {
		t.Errorf("the other instance sees %v", got)
	}
	short := c
	short.CooldownTime = 0.5
	a.SetCooldown(ctx, "d3", short)
	if _, ok := st.values["deployment:d3:cooldown"]; ok {
		t.Error("a cooldown under a second was stored")
	}
	if got := a.Cooldowns(ctx, []string{"d3"}, t0); len(got) != 1 {
		t.Errorf("the instance itself lost its short cooldown: %v", got)
	}
	// a cooldown over by now is not taken, nor one the store holds in the sync path's repr form
	st.values["deployment:d4:cooldown"] = router.Cooldown{Timestamp: float64(t0.Unix()) - 10, CooldownTime: 5}.Encode()
	st.values["deployment:d5:cooldown"] = "{'exception_received': 'x', 'status_code': '500', 'timestamp': " +
		formatFloat(float64(t0.Unix())) + ", 'cooldown_time': 60}"
	got := b.Cooldowns(ctx, []string{"d4", "d5"}, t0.Add(2*time.Second))
	if _, ok := got["d4"]; ok || got["d5"].CooldownTime != 60 {
		t.Errorf("read %v, want only d5", got)
	}
}

// Like LiteLLM, an instance reads the store for the deployments it holds no cooldown of, at most
// once a second each, and never for one it holds.
func TestSharedCooldownReads(t *testing.T) {
	st := newStore()
	s := router.NewSharedState(st)
	ctx := context.Background()
	s.Cooldowns(ctx, []string{"a", "b"}, t0)
	s.Cooldowns(ctx, []string{"a", "b"}, t0.Add(500*time.Millisecond))
	s.SetCooldown(ctx, "a", router.Cooldown{Timestamp: float64(t0.Unix()), CooldownTime: 60})
	s.Cooldowns(ctx, []string{"a", "b"}, t0.Add(time.Second))
	want := []string{"deployment:a:cooldown,deployment:b:cooldown", "deployment:b:cooldown"}
	if got := st.readKeys(); !slices.Equal(got, want) {
		t.Errorf("reads %q, want %q", got, want)
	}
}

// A cooldown the instance sets while it reads the store wins over what the read brings back (an
// older one of another instance), as LiteLLM keeps memory written since the read began.
func TestSharedCooldownSetDuringARead(t *testing.T) {
	st := newStore()
	s := router.NewSharedState(st)
	ctx := context.Background()
	other := router.Cooldown{StatusCode: "500", Timestamp: float64(t0.Unix()) - 3, CooldownTime: 5}
	st.values["deployment:d1:cooldown"] = other.Encode()
	own := router.Cooldown{StatusCode: "429", Timestamp: float64(t0.Unix()), CooldownTime: 60}
	st.duringRead = func() { s.SetCooldown(ctx, "d1", own) }
	if got := s.Cooldowns(ctx, []string{"d1"}, t0); got["d1"] != own {
		t.Errorf("read %v, want the instance's own %v", got["d1"], own)
	}
	if got := s.Cooldowns(ctx, []string{"d1"}, t0.Add(10*time.Second)); got["d1"] != own {
		t.Errorf("after the other's ended: %v, want the instance's own", got)
	}
}

// A call that ends (its client went away) still shares the cooldown and the failure it caused.
func TestSharedWritesOutliveTheCall(t *testing.T) {
	st := newStore()
	s := router.NewSharedState(st)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.SetCooldown(ctx, "d1", router.Cooldown{Timestamp: float64(t0.Unix()), CooldownTime: 5})
	if _, ok := st.values["deployment:d1:cooldown"]; !ok {
		t.Error("the cooldown of a cancelled call was not shared")
	}
	s.AddFailure(ctx, "deployment:d1:allowed_fails", 5*time.Second, t0)
	if st.values["deployment:d1:allowed_fails"] != "1" {
		t.Error("the failure of a cancelled call was not shared")
	}
}

// Failures are counted in the store, for every instance, from the window's first; with the store
// down each instance counts its own.
func TestSharedFailures(t *testing.T) {
	st := newStore()
	a, b := router.NewSharedState(st), router.NewSharedState(st)
	ctx := context.Background()
	key := "deployment:d1:allowed_fails"
	if n := a.AddFailure(ctx, key, 5*time.Second, t0); n != 1 {
		t.Errorf("first failure counted %d", n)
	}
	if n := b.AddFailure(ctx, key, 5*time.Second, t0); n != 2 || st.ttls[key] != 5*time.Second {
		t.Errorf("second failure counted %d, window %v", n, st.ttls[key])
	}
	st.down = true
	if n := b.AddFailure(ctx, key, 5*time.Second, t0); n != 2 {
		t.Errorf("with the store down counted %d, want b's own 2", n)
	}
	if got := b.Cooldowns(ctx, []string{"d1"}, t0); len(got) != 0 {
		t.Errorf("with the store down read %v", got)
	}
	b.SetCooldown(ctx, "d1", router.Cooldown{Timestamp: float64(t0.Unix()), CooldownTime: 5})
	if got := b.Cooldowns(ctx, []string{"d1"}, t0); len(got) != 1 {
		t.Errorf("with the store down the instance lost its own cooldown: %v", got)
	}
}

// Two routers sharing a store: a deployment one cools down is left out by the other.
func TestRoutersShareCooldowns(t *testing.T) {
	st := newStore()
	deps := []llm.Deployment{dep("g", "a"), dep("g", "b")}
	now := func() time.Time { return t0 }
	newShared := func() *router.Router {
		r, err := router.New(deps, router.DefaultSettings(), router.WithState(router.NewSharedState(st)),
			router.WithClock(now, func(context.Context, time.Duration) error { return nil }),
			router.WithRandom(func() float64 { return 0 }))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	one, two := newShared(), newShared()
	sc := &script{errs: []error{failClass(429, "RateLimitError")}}
	if _, err := one.Run(context.Background(), router.Call{Group: "g"}, sc.attempt); err != nil || !equal(sc.got, []string{"a", "b"}) {
		t.Fatalf("%v, went to %v", err, sc.got)
	}
	sc = &script{}
	if _, err := two.Run(context.Background(), router.Call{Group: "g"}, sc.attempt); err != nil || !equal(sc.got, []string{"b"}) {
		t.Errorf("%v: the other router went to %v, want b (a cooling down)", err, sc.got)
	}
}
