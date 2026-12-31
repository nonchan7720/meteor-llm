package router_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

// attempting records what each attempt was told of itself.
type attempting struct {
	seen []router.Attempting
}

func (a *attempting) attempt(errs ...error) router.Attempt {
	return func(ctx context.Context, d llm.Deployment, _ map[string]any) error {
		at, ok := router.AttemptingOf(ctx)
		if !ok {
			return errors.New("no attempt in the context")
		}
		a.seen = append(a.seen, at)
		if len(errs) == 0 {
			return nil
		}
		err := errs[0]
		errs = errs[1:]
		return err
	}
}

// An attempt knows whether a retry or a fallback could still take over if it fails, and how the
// router would answer if it serves the call.
func TestAttemptingRecoverable(t *testing.T) {
	t.Parallel()
	s := router.DefaultSettings()
	s.DisableCooldowns = true
	s.Fallbacks = list(t, `[{"a": ["b"]}]`)
	r, _ := newRouter(t, []llm.Deployment{dep("a", "a1"), dep("a", "a2"), dep("b", "b1")}, s)
	a := &attempting{}
	if _, err := r.Run(context.Background(), router.Call{Group: "a", NumRetries: new(1)}, a.attempt(fail(500), fail(500))); err != nil {
		t.Fatal(err)
	}
	if len(a.seen) != 3 {
		t.Fatalf("%d attempts", len(a.seen))
	}
	// the first may be retried; the retry may fall back; the fallback may be retried in its group
	want := []struct {
		recoverable           bool
		retries, fallbacks    int
		deploymentGroup       string
		maxRetriesWhenRetried int
	}{{true, 0, 0, "a", 0}, {true, 1, 0, "a", 1}, {true, 0, 1, "b", 0}}
	for i, w := range want {
		at := a.seen[i]
		if at.Recoverable != w.recoverable || at.Result.Retries != w.retries || at.Result.Fallbacks != w.fallbacks ||
			at.Result.Group != w.deploymentGroup || at.Result.MaxRetries != w.maxRetriesWhenRetried || at.Result.Deployment.ID == "" {
			t.Errorf("attempt %d: %+v", i, at)
		}
	}
}

// Nothing takes over a call with no retries and no fallbacks; a request's own list of groups
// always may (as LiteLLM's stream policy reads a client-side list).
func TestAttemptingNothingLeft(t *testing.T) {
	t.Parallel()
	r, _ := newRouter(t, []llm.Deployment{dep("a", "a1"), dep("b", "b1")}, router.DefaultSettings())
	a := &attempting{}
	_, _ = r.Run(context.Background(), router.Call{Group: "a", NumRetries: new(0)}, a.attempt())
	if a.seen[0].Recoverable {
		t.Error("no retries and no fallbacks: recoverable")
	}
	a = &attempting{}
	fallbacks := list(t, `["b"]`)
	_, _ = r.Run(context.Background(), router.Call{Group: "a", NumRetries: new(0), Fallbacks: &fallbacks}, a.attempt(fail(500)))
	if len(a.seen) != 2 || !a.seen[0].Recoverable || !a.seen[1].Recoverable {
		t.Errorf("%+v, want both recoverable", a.seen)
	}
	a = &attempting{}
	_, _ = r.Run(context.Background(), router.Call{Group: "a", NumRetries: new(0), Fallbacks: &fallbacks, DisableFallbacks: true}, a.attempt())
	if a.seen[0].Recoverable {
		t.Error("fallbacks disabled: recoverable")
	}
}

// Only a retry may take over the fallback of a call when its group's chains name no group but its own and
// the call's, which were tried; at the call's own level any chain could still take over, one that names no
// group too (as LiteLLM's stream policy reads them).
func TestAttemptingRetryOnly(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		contextWindow, contentPolicy string
		called, fallback             bool
	}{
		{`[]`, `[]`, true, true},
		{`[{"b": ["a"]}]`, `[]`, true, true},
		{`[{"b": ["b"]}, {"a": ["a"]}]`, `[]`, false, true},
		{`[{"b": []}, {"a": []}]`, `[]`, false, true},
		{`[{"b": ["c"]}]`, `[]`, true, false},
		{`[]`, `[{"b": ["a"]}]`, true, true},
		{`[]`, `[{"b": ["c"]}]`, true, false},
	} {
		for group, want := range map[string]bool{"a": tt.called, "b": tt.fallback} {
			s := router.DefaultSettings()
			s.DisableCooldowns = true
			s.ContextWindowFallbacks, s.ContentPolicyFallbacks = list(t, tt.contextWindow), list(t, tt.contentPolicy)
			if group == "b" {
				s.Fallbacks = list(t, `[{"a": ["b"]}]`)
			}
			r, _ := newRouter(t, []llm.Deployment{dep("a", "a1"), dep("b", "b1"), dep("c", "c1")}, s)
			a := &attempting{}
			_, _ = r.Run(context.Background(), router.Call{Group: "a", NumRetries: new(1)}, a.attempt(fail(500), fail(500)))
			at := a.seen[0]
			if group == "b" {
				at = a.seen[2]
			}
			if at.Result.Group != group || at.RetryOnly != want {
				t.Errorf("context window %s, content policy %s, group %s: retry only %v of %s", tt.contextWindow, tt.contentPolicy, group, at.RetryOnly, at.Result.Group)
			}
		}
	}
}

// A served call whose response fails once under way falls back from where it was served: the
// deployment counts the failure, the group's own retries do not run again, and the walk goes on
// past the targets it already tried.
func TestFallBackAfterServed(t *testing.T) {
	t.Parallel()
	s := router.DefaultSettings()
	s.Fallbacks = list(t, `[{"a": ["b", "c"]}]`)
	r, _ := newRouter(t, []llm.Deployment{dep("a", "a1"), dep("a", "a2"), dep("b", "b1"), dep("c", "c1")}, s)
	sc := &script{}
	call := router.Call{Group: "a", NumRetries: new(0)}
	res, err := r.Run(context.Background(), call, sc.attempt)
	if err != nil {
		t.Fatal(err)
	}
	cut := &hook.ServiceError{StatusCode: 429, Header: http.Header{"Retry-After": {"30"}}}
	sc2 := &script{errs: []error{fail(500)}}
	next, err := res.FallBack(context.Background(), cut, sc2.attempt)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sc2.got, []string{"b1", "c1"}) || next.Group != "c" || next.Fallbacks != 1 {
		t.Fatalf("%v %+v, want b, then b's fallback c (a's walk one deep)", sc2.got, next)
	}
	// the deployment cut is cooling down
	first := res.Deployment.ID
	for range 4 {
		sc3 := &script{}
		served, err := r.Run(context.Background(), call, sc3.attempt)
		if err != nil || served.Deployment.ID == first {
			t.Fatalf("%v %v: %s picked while cooling down", served.Deployment.ID, err, first)
		}
	}
	// a cut stream of the last target has nowhere to go
	if _, err := next.FallBack(context.Background(), fail(500), (&script{}).attempt); err == nil {
		t.Fatal("fell back from the last target")
	}
}

// Without a fallback, the failure that cut the response is returned.
func TestFallBackNowhere(t *testing.T) {
	t.Parallel()
	r, _ := newRouter(t, []llm.Deployment{dep("a", "a1")}, router.DefaultSettings())
	res, err := r.Run(context.Background(), router.Call{Group: "a"}, (&script{}).attempt)
	if err != nil {
		t.Fatal(err)
	}
	cut := fail(500)
	if _, err := res.FallBack(context.Background(), cut, (&script{}).attempt); !errors.Is(err, cut) {
		t.Fatalf("%v, want the cut", err)
	}
}
