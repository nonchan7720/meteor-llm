package router

import (
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// The check within the slot counts a request to the deployment, and refuses one over its rpm with
// a 429 that asks for a minute; the refusal cools the deployment down for the router's cooldown
// time, not the minute. A deployment without an rpm is counted, never refused.
func TestUsageAdmit(t *testing.T) {
	u := newUsage()
	now := time.Unix(1_765_000_000, 0)
	d := llm.Deployment{ID: "a", ModelName: "g", Routing: llm.Routing{RPM: new(1.0)}}
	if err := u.admit(d, now, StrategyArgs{}); err != nil {
		t.Fatal(err)
	}
	err := u.admit(d, now, StrategyArgs{})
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
		if err := u.admit(free, now, StrategyArgs{}); err != nil {
			t.Fatal(err)
		}
	}
	if n, _ := u.get("b", requests, now); n != 3 {
		t.Errorf("counted %v, want 3", n)
	}
}
