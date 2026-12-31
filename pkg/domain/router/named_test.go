package router_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

// namedCall runs a call that names d, whose attempts fail with errs in turn (nil serves it), and returns the
// deployments it was sent to.
func namedCall(t *testing.T, r *router.Router, call router.Call, d llm.Deployment, errs ...error) ([]string, router.Result, error) {
	t.Helper()
	call.Named = &d
	var sent []string
	res, err := r.Run(t.Context(), call, func(ctx context.Context, d llm.Deployment, _ map[string]any) error {
		if at, ok := router.AttemptingOf(ctx); ok && len(sent) == 0 && at.Result.Group != d.ID {
			t.Errorf("attempted as %q", at.Result.Group)
		}
		sent = append(sent, d.ID)
		if len(errs) == 0 {
			return nil
		}
		e := errs[0]
		errs = errs[1:]
		return e
	})
	res.Done(router.Outcome{Answered: true})
	return sent, res, err
}

func status(code int) error {
	return &hook.ServiceError{Service: "openai", StatusCode: code, Message: "up"}
}

// A call that names a deployment stays on it, cooling down or not, and is sent once whatever num_retries says.
func TestNamedDeployment(t *testing.T) {
	t.Parallel()
	a, b := dep("gpt", "a"), dep("gpt", "b")
	s := router.DefaultSettings()
	s.NumRetries = 2
	r, _ := newRouter(t, []llm.Deployment{a, b}, s)
	for range 2 {
		sent, res, err := namedCall(t, r, router.Call{NumRetries: new(3)}, b, status(http.StatusTooManyRequests))
		if err == nil || !slices.Equal(sent, []string{"b"}) {
			t.Fatalf("sent to %v, %v", sent, err)
		}
		if res.Retries != 0 {
			t.Errorf("%d retries", res.Retries)
		}
	}
	sent, res, err := namedCall(t, r, router.Call{}, b)
	if err != nil || !slices.Equal(sent, []string{"b"}) || res.Group != "b" || res.Deployment.ID != "b" {
		t.Errorf("sent to %v as %q, %v", sent, res.Group, err)
	}
	// the 429 keeps the calls on the group off it
	for range 5 {
		res, err := r.Run(t.Context(), router.Call{Group: "gpt"}, func(context.Context, llm.Deployment, map[string]any) error { return nil })
		if err != nil || res.Deployment.ID != "a" {
			t.Fatalf("the group's call went to %q, %v", res.Deployment.ID, err)
		}
	}
}

// cools is whether the group's calls leave b out.
func cools(t *testing.T, r *router.Router) bool {
	t.Helper()
	b := false
	_, err := r.Run(t.Context(), router.Call{Group: "gpt", NumRetries: new(0), DisableFallbacks: true}, func(_ context.Context, d llm.Deployment, _ map[string]any) error {
		b = d.ID == "b"
		return router.Unsent(status(http.StatusBadRequest))
	})
	if err == nil {
		t.Fatal("no error")
	}
	return !b
}

func TestNamedDeploymentCounts(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		err   error
		calls int
		want  bool
	}{
		{"unauthorized", status(http.StatusUnauthorized), 1, true},
		{"rate limit", status(http.StatusTooManyRequests), 1, true},
		{"bad request", status(http.StatusBadRequest), 9, false},
		{"four server errors", status(http.StatusInternalServerError), 4, false},
		{"five server errors", status(http.StatusInternalServerError), 5, true},
		{"not found, which is not counted", router.Uncounted(status(http.StatusNotFound)), 9, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			a, b := dep("gpt", "a"), dep("gpt", "b")
			a.Routing.Weight, b.Routing.Weight = 0, 1
			r, _ := newRouter(t, []llm.Deployment{a, b}, router.DefaultSettings())
			for range tt.calls {
				if _, _, err := namedCall(t, r, router.Call{}, b, tt.err); err == nil {
					t.Fatal("no error")
				}
			}
			if got := cools(t, r); got != tt.want {
				t.Errorf("cools down: %v, want %v", got, tt.want)
			}
		})
	}
}

// The fallbacks and the retry policy of a named deployment are those its id has, not its group's.
func TestNamedDeploymentFallsBackByID(t *testing.T) {
	t.Parallel()
	a, b, c := dep("gpt", "a"), dep("gpt", "b"), dep("backup", "c")
	s := router.DefaultSettings()
	s.Fallbacks = list(t, `[{"gpt": ["gpt"]}, {"a": ["backup"]}]`)
	r, _ := newRouter(t, []llm.Deployment{a, b, c}, s)
	for _, code := range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusInternalServerError} {
		sent, res, err := namedCall(t, r, router.Call{}, a, status(code))
		if err != nil || !slices.Equal(sent, []string{"a", "c"}) || res.Group != "backup" || res.Fallbacks != 1 {
			t.Errorf("%d: sent to %v as %q, %v", code, sent, res.Group, err)
		}
	}
	if sent, _, err := namedCall(t, r, router.Call{}, b, status(http.StatusInternalServerError)); err == nil || !slices.Equal(sent, []string{"b"}) {
		t.Errorf("without a fallback of its id: sent to %v, %v", sent, err)
	}
	if sent, _, err := namedCall(t, r, router.Call{DisableFallbacks: true}, a, status(http.StatusInternalServerError)); err == nil || !slices.Equal(sent, []string{"a"}) {
		t.Errorf("disable_fallbacks: sent to %v, %v", sent, err)
	}
}

func TestNamedDeploymentRetryPolicy(t *testing.T) {
	t.Parallel()
	a, b := dep("gpt", "a"), dep("gpt", "b")
	s := router.DefaultSettings()
	s.RetryPolicy = router.RetryPolicy{"InternalServerErrorRetries": 2}
	r, clock := newRouter(t, []llm.Deployment{a, b}, s)
	sent, res, err := namedCall(t, r, router.Call{}, a, status(500), status(500))
	if err != nil || !slices.Equal(sent, []string{"a", "a", "a"}) || res.Retries != 2 || res.MaxRetries != 2 {
		t.Errorf("sent to %v, retries %d of %d, %v", sent, res.Retries, res.MaxRetries, err)
	}
	if want := []time.Duration{500 * time.Millisecond, time.Second}; !slices.Equal(clock.slept, want) {
		t.Errorf("waited %v, want %v", clock.slept, want)
	}
	if sent, _, err := namedCall(t, r, router.Call{NumRetries: new(0)}, a, status(500)); err == nil || len(sent) != 1 {
		t.Errorf("num_retries 0: sent to %v, %v", sent, err)
	}
}

// A deployment whose id is the name of the group it is alone in is called as the group is; one that shares its id's
// name with others keeps the call.
func TestNamedDeploymentThatIsAGroup(t *testing.T) {
	t.Parallel()
	alone, x, y := dep("alone", "alone"), dep("x", "x"), dep("x", "y")
	r, _ := newRouter(t, []llm.Deployment{alone, x, y}, router.DefaultSettings())
	if sent, _, err := namedCall(t, r, router.Call{NumRetries: new(1)}, alone, status(500)); err != nil || !slices.Equal(sent, []string{"alone", "alone"}) {
		t.Errorf("a group of its own: sent to %v, %v", sent, err)
	}
	if _, _, err := namedCall(t, r, router.Call{}, alone, status(http.StatusUnauthorized)); err == nil {
		t.Fatal("no error")
	}
	sent, _, err := namedCall(t, r, router.Call{}, alone)
	if _, ok := errors.AsType[*router.NoDeploymentsError](err); !ok || len(sent) != 0 {
		t.Errorf("while the group cools down: sent to %v, %v", sent, err)
	}
	if sent, _, err := namedCall(t, r, router.Call{NumRetries: new(1)}, x, status(500)); err == nil || !slices.Equal(sent, []string{"x"}) {
		t.Errorf("a shared name: sent to %v, %v", sent, err)
	}
}

// An id that is the group's name only because the configuration gives none has nothing of what is set for the group.
func TestNamedDeploymentWithoutAnID(t *testing.T) {
	t.Parallel()
	alone, c := dep("gpt", "gpt"), dep("backup", "c")
	alone.NamedByGroup = true
	s := router.DefaultSettings()
	s.Fallbacks = list(t, `[{"gpt": ["backup"]}]`)
	s.GroupRetryPolicy = map[string]router.RetryPolicy{"gpt": {"InternalServerErrorRetries": 2}}
	r, _ := newRouter(t, []llm.Deployment{alone, c}, s)
	if sent, _, err := namedCall(t, r, router.Call{}, alone, status(500)); err == nil || !slices.Equal(sent, []string{"gpt"}) {
		t.Errorf("sent to %v, %v", sent, err)
	}
	if _, _, err := namedCall(t, r, router.Call{}, alone, status(http.StatusUnauthorized)); err == nil {
		t.Fatal("no error")
	}
	if sent, res, err := namedCall(t, r, router.Call{}, alone); err != nil || len(sent) != 1 || res.Group != "gpt" {
		t.Errorf("while it cools down: sent to %v as %q, %v", sent, res.Group, err)
	}
	s.Fallbacks = list(t, `[{"*": ["backup"]}]`)
	r, _ = newRouter(t, []llm.Deployment{alone, c}, s)
	if sent, _, err := namedCall(t, r, router.Call{}, alone, status(500)); err != nil || !slices.Equal(sent, []string{"gpt", "c"}) {
		t.Errorf("with a fallback of any group: sent to %v, %v", sent, err)
	}
}

// The limits of the deployment hold for a call that names it, and its answers teach latency-based routing nothing.
func TestNamedDeploymentLimits(t *testing.T) {
	t.Parallel()
	a, b := dep("gpt", "a"), dep("gpt", "b")
	a.Routing.MaxParallelRequests = new(1)
	b.Routing.RPM = new(1.0)
	s := router.DefaultSettings()
	s.Strategy = router.UsageBasedV2
	r, _ := newRouter(t, []llm.Deployment{a, b}, s)
	res, err := r.Run(t.Context(), router.Call{Named: &a}, func(context.Context, llm.Deployment, map[string]any) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if sent, _, err := namedCall(t, r, router.Call{}, a); router.FailureOf(err).Status != http.StatusTooManyRequests || len(sent) != 0 {
		t.Errorf("a full deployment: sent to %v, %v", sent, err)
	}
	res.Done(router.Outcome{})
	if sent, _, err := namedCall(t, r, router.Call{}, a); err != nil || len(sent) != 1 {
		t.Errorf("once it is free: sent to %v, %v", sent, err)
	}
	if _, _, err := namedCall(t, r, router.Call{}, b); err != nil {
		t.Fatal(err)
	}
	if sent, _, err := namedCall(t, r, router.Call{}, b); router.FailureOf(err).Status != http.StatusTooManyRequests || len(sent) != 0 {
		t.Errorf("over its rpm: sent to %v, %v", sent, err)
	}
}
