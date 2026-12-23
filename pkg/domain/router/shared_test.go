package router_test

import (
	"context"
	"errors"
	"maps"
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

// IncrFloor is LiteLLM's increment_with_floor: add delta, never below 0, and set ttl when the key
// has none.
func (s *store) IncrFloor(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		return 0, errDown
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	n := int64(mustFloat(s.values[key])) + delta
	n = max(n, 0)
	s.values[key] = strconv.FormatInt(n, 10)
	if _, ok := s.ttls[key]; !ok {
		s.ttls[key] = ttl
	}
	return n, nil
}

// IncrMany is LiteLLM's pipelined INCRBYFLOAT and EXPIRE: every key gets ttl again.
func (s *store) IncrMany(ctx context.Context, by map[string]float64, ttl time.Duration) (map[string]float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		return nil, errDown
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for k, n := range by {
		n += mustFloat(s.values[k])
		s.values[k], s.ttls[k] = formatFloat(n), ttl
		out[k] = n
	}
	return out, nil
}

func (s *store) ttl(key string) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ttls[key]
}

func (s *store) value(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.values[key]
	return v, ok
}

// eventually waits for the key to hold want (a call's end is counted in the background).
func (s *store) eventually(t *testing.T, key, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if v, _ := s.value(key); v == want {
			return
		}
		if time.Now().After(deadline) {
			v, _ := s.value(key)
			t.Fatalf("%s = %q, want %q", key, v, want)
		}
		time.Sleep(time.Millisecond)
	}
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

// Least-busy counts the calls it picks in flight under LiteLLM's {group}_request_count:{id}, which
// every instance reads, taking the larger of the shared count and its own.
func TestSharedLeastBusy(t *testing.T) {
	t.Parallel()
	st := newStore()
	deps := []llm.Deployment{dep("g", "a"), dep("g", "b")}
	newShared := func(s router.Settings) *router.Router {
		r, err := router.New(deps, s, router.WithState(router.NewSharedState(st)))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	one, two := newShared(leastBusy()), newShared(leastBusy())
	// a call that is not sent (a hit of the response cache) is no other instance's concern
	hit, err := one.Run(context.Background(), router.Call{Group: "g"}, func(context.Context, llm.Deployment, map[string]any) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	hit.Done(router.Outcome{Answered: true})
	if v, ok := st.value("g_request_count:a"); ok {
		t.Fatalf("a call not sent counted %q", v)
	}
	first := served(t, one, router.Call{Group: "g"})
	if v, _ := st.value("g_request_count:a"); first.Deployment.ID != "a" || v != "1" || st.ttls["g_request_count:a"] != time.Hour {
		t.Fatalf("picked %s; count %q for %v", first.Deployment.ID, v, st.ttls["g_request_count:a"])
	}
	second := served(t, two, router.Call{Group: "g"})
	if second.Deployment.ID != "b" {
		t.Errorf("the other instance picked %s, want b (a is busy on the first)", second.Deployment.ID)
	}
	first.Done(router.Outcome{})
	second.Done(router.Outcome{})
	st.eventually(t, "g_request_count:a", "0")
	st.eventually(t, "g_request_count:b", "0")

	// with the store down, an instance still counts its own calls
	st.down = true
	busy := served(t, one, router.Call{Group: "g"})
	if next := served(t, one, router.Call{Group: "g"}); busy.Deployment.ID != "a" || next.Deployment.ID != "b" {
		t.Errorf("with the store down picked %s then %s, want a then b", busy.Deployment.ID, next.Deployment.ID)
	}
}

// Like LiteLLM, only the calls least-busy picked are counted in the store.
func TestSharedLeastBusyOnlyItsPicks(t *testing.T) {
	t.Parallel()
	st := newStore()
	r, err := router.New([]llm.Deployment{dep("g", "a"), dep("g", "b")}, router.DefaultSettings(),
		router.WithState(router.NewSharedState(st)), router.WithRandom(func() float64 { return 0 }))
	if err != nil {
		t.Fatal(err)
	}
	res := served(t, r, router.Call{Group: "g"})
	defer res.Done(router.Outcome{})
	if len(st.values) != 0 {
		t.Errorf("a simple-shuffle call wrote %v", st.values)
	}
	picked := served(t, r, router.Call{Group: "g", Strategy: router.LeastBusy})
	defer picked.Done(router.Outcome{})
	if v, _ := st.value("g_request_count:" + picked.Deployment.ID); v != "1" {
		t.Errorf("a call least-busy picked counted %q", v)
	}
}

// Usage-based routing counts the deployments' requests and tokens of the minute under LiteLLM's
// keys ({id}:{model}:rpm|tpm:{HH-MM} in UTC, for its ttl), and an instance reads the counts of
// the deployments it has none of: the other instance's tokens steer it away.
func TestSharedUsage(t *testing.T) {
	t.Parallel()
	st := newStore()
	c := &clock{at: t0}
	deps := []llm.Deployment{dep("g", "a"), dep("g", "b")}
	newShared := func() *router.Router {
		r, err := router.New(deps, strategy(router.UsageBasedV2), router.WithState(router.NewSharedState(st)),
			router.WithClock(c.now, c.sleep), router.WithRandom(func() float64 { return 0 }))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	one, two := newShared(), newShared()
	call := router.Call{Group: "g"}
	if got := answer(t, one, c, call, 0, router.Outcome{TotalTokens: 100}); got != "a" {
		t.Fatalf("picked %s, want a", got)
	}
	minute := t0.UTC().Format("15-04")
	rpm, tpm := "a:openai/a:rpm:"+minute, "a:openai/a:tpm:"+minute
	st.eventually(t, rpm, "1")
	st.eventually(t, tpm, "100")
	if st.ttl(rpm) != time.Minute || st.ttl(tpm) != time.Minute {
		t.Errorf("ttl %v and %v, want a minute", st.ttl(rpm), st.ttl(tpm))
	}
	if got := answer(t, two, c, call, 0, router.Outcome{TotalTokens: 10}); got != "b" {
		t.Errorf("the other instance picked %s, want b (a served 100 tokens on the first)", got)
	}
	st.eventually(t, "b:openai/b:tpm:"+minute, "10")

	// with the store down, an instance still counts its own calls
	st.mu.Lock()
	st.down = true
	st.mu.Unlock()
	if got := answer(t, two, c, call, 0, router.Outcome{TotalTokens: 1000}); got != "b" {
		t.Errorf("with the store down picked %s, want b", got)
	}
	if got := answer(t, two, c, call, 0, router.Outcome{}); got != "a" {
		t.Errorf("with the store down picked %s, want a", got)
	}
}

// Like LiteLLM, a usage count is read from the store at most once every 10 seconds.
func TestSharedUsageReads(t *testing.T) {
	t.Parallel()
	st := newStore()
	st.values["a:openai/a:tpm:05-46"] = "100"
	s := router.NewSharedState(st)
	ctx := context.Background()
	keys := []string{"a:openai/a:tpm:05-46", "b:openai/b:tpm:05-46"}
	if got := s.ReadUsage(ctx, keys, t0); got["a:openai/a:tpm:05-46"] != 100 || len(got) != 1 {
		t.Fatalf("read %v", got)
	}
	s.ReadUsage(ctx, keys, t0.Add(9*time.Second))
	s.ReadUsage(ctx, keys, t0.Add(10*time.Second))
	want := []string{strings.Join(keys, ","), strings.Join(keys, ",")}
	if got := st.readKeys(); !slices.Equal(got, want) {
		t.Errorf("reads %q, want %q", got, want)
	}
}

// Latency-based routing writes what it learned of a group under LiteLLM's {group}_map, in its
// encoding (the minute in local time), for its ttl; another instance with nothing learned of the
// group starts from it.
func TestSharedLatency(t *testing.T) {
	t.Parallel()
	st := newStore()
	c := &clock{at: t0}
	deps := []llm.Deployment{dep("g", "a"), dep("g", "b")}
	s := strategy(router.LatencyBased)
	s.DisableCooldowns = true
	newShared := func() *router.Router {
		r, err := router.New(deps, s, router.WithState(router.NewSharedState(st)),
			router.WithClock(c.now, c.sleep), router.WithRandom(func() float64 { return 0 }))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	one, two := newShared(), newShared()
	call := router.Call{Group: "g"}
	answer(t, one, c, call, 2*time.Second, router.Outcome{OutputTokens: 10, TotalTokens: 30})
	answer(t, one, c, call, time.Second, router.Outcome{OutputTokens: 10, TotalTokens: 20})
	minute := c.at.Local().Format("2006-01-02-15-04")
	st.eventually(t, "g_map", `{"a": {"latency_normalized": [0.2], "`+minute+`": {"tpm": 30, "rpm": 1}}, `+
		`"b": {"latency_normalized": [0.1], "`+minute+`": {"tpm": 20, "rpm": 1}}}`)
	if st.ttl("g_map") != time.Hour {
		t.Errorf("ttl %v, want an hour", st.ttl("g_map"))
	}
	if got := answer(t, two, c, call, 0, router.Outcome{}); got != "b" {
		t.Errorf("the other instance picked %s, want b, the fastest on the first", got)
	}
	// it writes the samples it started from with its own: the last writer's are the ones kept
	st.eventually(t, "g_map", `{"a": {"latency_normalized": [0.2], "`+minute+`": {"tpm": 30, "rpm": 1}}, `+
		`"b": {"latency_normalized": [0.1, 0.0], "`+minute+`": {"tpm": 20, "rpm": 2}}}`)

	// a timeout is written too, by the first instance with its own samples
	sc := &script{errs: []error{failClass(408, "Timeout")}}
	if _, err := one.Run(context.Background(), call, sc.attempt); err != nil || !equal(sc.got, []string{"b", "a"}) {
		t.Fatalf("%v, went to %v", err, sc.got)
	}
	st.eventually(t, "g_map", `{"a": {"latency_normalized": [0.2], "`+minute+`": {"tpm": 30, "rpm": 1}}, `+
		`"b": {"latency_normalized": [0.1, 1000.0], "`+minute+`": {"tpm": 20, "rpm": 1}}}`)
}

// Like LiteLLM, which builds a strategy's counters only for the router's strategy and the ones
// calls asked for, the counts of latency- and usage-based routing are shared only once the
// strategy is in use; from then on every answered call is counted.
func TestSharedOnlyStrategiesInUse(t *testing.T) {
	t.Parallel()
	st := newStore()
	c := &clock{at: t0}
	r, err := router.New([]llm.Deployment{dep("g", "a")}, router.DefaultSettings(), router.WithState(router.NewSharedState(st)),
		router.WithClock(c.now, c.sleep), router.WithRandom(func() float64 { return 0 }))
	if err != nil {
		t.Fatal(err)
	}
	answer(t, r, c, router.Call{Group: "g"}, 0, router.Outcome{TotalTokens: 5})
	time.Sleep(100 * time.Millisecond) // writes are in the background
	if v := st.snapshot(); len(v) != 0 {
		t.Fatalf("a simple-shuffle router wrote %v", v)
	}
	answer(t, r, c, router.Call{Group: "g", Strategy: router.LatencyBased}, 0, router.Outcome{TotalTokens: 5})
	waitKey(t, st, "g_map")
	answer(t, r, c, router.Call{Group: "g", Strategy: router.UsageBasedV2}, 0, router.Outcome{TotalTokens: 5})
	answer(t, r, c, router.Call{Group: "g"}, 0, router.Outcome{TotalTokens: 5})
	st.eventually(t, "a:openai/a:tpm:05-46", "10")
	st.eventually(t, "a:openai/a:rpm:05-46", "1")
}

// The counts and samples of a call are shared even when its client went away before it ended.
func TestSharedAfterTheClientLeft(t *testing.T) {
	t.Parallel()
	st := newStore()
	c := &clock{at: t0}
	r, err := router.New([]llm.Deployment{dep("g", "a")}, leastBusy(), router.WithState(router.NewSharedState(st)),
		router.WithClock(c.now, c.sleep), router.WithRandom(func() float64 { return 0 }))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{router.LatencyBased, router.UsageBasedV2} {
		answer(t, r, c, router.Call{Group: "g", Strategy: s}, 0, router.Outcome{})
	}
	st.eventually(t, "a:openai/a:rpm:05-46", "1")
	ctx, cancel := context.WithCancel(context.Background())
	res, err := r.Run(ctx, router.Call{Group: "g"}, (&script{}).attempt)
	if err != nil {
		t.Fatal(err)
	}
	st.eventually(t, "g_request_count:a", "1")
	cancel()
	res.Done(router.Outcome{Answered: true, OutputTokens: 1, TotalTokens: 7})
	st.eventually(t, "g_request_count:a", "0")
	st.eventually(t, "a:openai/a:tpm:05-46", "7")
	waitValueContaining(t, st, "g_map", "[0.0, 0.0, 0.0]")
}

func (s *store) snapshot() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.values)
}

func waitKey(t *testing.T, s *store, key string) {
	t.Helper()
	waitValueContaining(t, s, key, "")
}

// waitValueContaining waits for the key to hold a value with part in it.
func waitValueContaining(t *testing.T, s *store, key, part string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if v, ok := s.value(key); ok && strings.Contains(v, part) {
			return
		}
		if time.Now().After(deadline) {
			v, _ := s.value(key)
			t.Fatalf("%s = %q, want it to hold %q", key, v, part)
		}
		time.Sleep(time.Millisecond)
	}
}

// A usage read that fails is tried again on the next pick, as LiteLLM gives the throttle back.
func TestSharedUsageReadFailed(t *testing.T) {
	t.Parallel()
	st := newStore()
	st.values["a:openai/a:tpm:05-46"] = "100"
	s := router.NewSharedState(st)
	keys := []string{"a:openai/a:tpm:05-46"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := s.ReadUsage(ctx, keys, t0); got != nil {
		t.Fatalf("read %v with the call gone", got)
	}
	if got := s.ReadUsage(context.Background(), keys, t0.Add(time.Second)); got["a:openai/a:tpm:05-46"] != 100 {
		t.Errorf("read %v after a failed read, want the count", got)
	}
}
