// Package spendtest checks a spend.Repository.
package spendtest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

// Contract checks what every Repository does. key prefixes the keys it writes, so that a database
// other tests share does not see them.
func Contract(t *testing.T, repo spend.Repository, key string) {
	t.Helper()
	ctx := t.Context()
	project, session := key+"project", key+"session"
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	t.Run("limits", func(t *testing.T) {
		def, err := repo.SetLimit(ctx, spend.Limit{Key: project, MaxBudget: 10, UpdatedAt: at})
		must(t, err)
		if def.CreatedAt != at || def.UpdatedAt != at {
			t.Fatalf("created %v, updated %v; want %v", def.CreatedAt, def.UpdatedAt, at)
		}
		_, err = repo.SetLimit(ctx, spend.Limit{Key: project, Value: "a", MaxBudget: 1, BudgetDuration: "1d", UpdatedAt: at})
		must(t, err)
		later := at.Add(time.Hour)
		a, err := repo.SetLimit(ctx, spend.Limit{Key: project, Value: "a", MaxBudget: 2, BudgetDuration: "30d", UpdatedAt: later})
		must(t, err)
		if a.MaxBudget != 2 || a.BudgetDuration != "30d" || a.CreatedAt != at || a.UpdatedAt != later {
			t.Fatalf("replaced limit: %+v", a)
		}
		_, err = repo.SetLimit(ctx, spend.Limit{Key: session, Value: "s", MaxBudget: 3, UpdatedAt: at})
		must(t, err)

		got, err := repo.Limits(ctx, []spend.Scope{{Key: project, Value: "a"}, {Key: project, Value: "b"}})
		must(t, err)
		if len(got) != 2 {
			t.Fatalf("limits of project=a,b: %+v", got)
		}
		if l, ok := spend.Effective(got, spend.Scope{Key: project, Value: "a"}); !ok || l.MaxBudget != 2 {
			t.Errorf("project=a: %+v", l)
		}
		if l, ok := spend.Effective(got, spend.Scope{Key: project, Value: "b"}); !ok || l.MaxBudget != 10 {
			t.Errorf("project=b: %+v", l)
		}
		if _, ok := spend.Effective(got, spend.Scope{Key: session, Value: "s"}); ok {
			t.Error("asked only for project, got a session limit")
		}

		list, total, err := repo.ListLimits(ctx, spend.Filter{Key: project})
		must(t, err)
		if total != 2 || len(list) != 2 || list[0].Value != "" || list[1].Value != "a" {
			t.Fatalf("list of project: %d %+v", total, list)
		}
		list, total, err = repo.ListLimits(ctx, spend.Filter{Key: project, Page: 2, Size: 1})
		must(t, err)
		if total != 2 || len(list) != 1 || list[0].Value != "a" {
			t.Fatalf("page 2 of project: %d %+v", total, list)
		}

		must(t, repo.DeleteLimit(ctx, session, "s"))
		if err := repo.DeleteLimit(ctx, session, "s"); !errors.Is(err, spend.ErrNotFound) {
			t.Fatalf("deleted twice: %v", err)
		}
	})

	t.Run("spends", func(t *testing.T) {
		a := spend.Scope{Key: project, Value: "a"} // 30d budget
		b := spend.Scope{Key: project, Value: "b"} // the key's default: no duration
		must(t, repo.AddSpend(ctx, a, 0.25, at))
		must(t, repo.AddSpend(ctx, a, 0.5, at.Add(time.Minute)))
		must(t, repo.AddSpend(ctx, b, 1, at))

		got, err := repo.Spends(ctx, []spend.Scope{a, b, {Key: project, Value: "none"}})
		must(t, err)
		byScope := map[spend.Scope]spend.Spend{}
		for _, s := range got {
			byScope[s.Scope] = s
		}
		if len(got) != 2 || !near(byScope[a].Amount, 0.75) || !near(byScope[b].Amount, 1) {
			t.Fatalf("spends: %+v", got)
		}
		reset := at.AddDate(0, 0, 30)
		if r := byScope[a].ResetAt; r == nil || !r.Equal(reset) {
			t.Fatalf("project=a resets at %v, want %v", r, reset)
		}
		if byScope[b].ResetAt != nil {
			t.Fatalf("project=b resets at %v, want never", byScope[b].ResetAt)
		}
		if !byScope[a].UpdatedAt.Equal(at.Add(time.Minute)) {
			t.Fatalf("project=a updated at %v", byScope[a].UpdatedAt)
		}

		// past its reset, a spend starts over and its period with it
		after := reset.Add(time.Second)
		if c := byScope[a].Current(after); c != 0 {
			t.Fatalf("current spend past the reset: %v", c)
		}
		must(t, repo.AddSpend(ctx, a, 0.125, after))
		got, err = repo.Spends(ctx, []spend.Scope{a})
		must(t, err)
		if len(got) != 1 || !near(got[0].Amount, 0.125) || got[0].ResetAt == nil || !got[0].ResetAt.Equal(after.AddDate(0, 0, 30)) {
			t.Fatalf("spend started over: %+v", got)
		}

		list, total, err := repo.ListSpends(ctx, spend.Filter{Key: project})
		must(t, err)
		if total != 2 || len(list) != 2 || list[0].Value != "a" || list[1].Value != "b" {
			t.Fatalf("list of spends: %d %+v", total, list)
		}

		must(t, repo.ResetSpend(ctx, b, after))
		got, err = repo.Spends(ctx, []spend.Scope{b})
		must(t, err)
		if len(got) != 1 || got[0].Amount != 0 {
			t.Fatalf("reset spend: %+v", got)
		}
		if err := repo.ResetSpend(ctx, spend.Scope{Key: project, Value: "none"}, after); !errors.Is(err, spend.ErrNotFound) {
			t.Fatalf("reset of no spend: %v", err)
		}
	})

	t.Run("concurrent adds", func(t *testing.T) {
		s := spend.Scope{Key: session, Value: "many"}
		const n = 20
		errs := make(chan error, n)
		for i := range n {
			go func() {
				errs <- repo.AddSpend(context.WithoutCancel(ctx), s, 0.5, at.Add(time.Duration(i)*time.Millisecond))
			}()
		}
		for range n {
			must(t, <-errs)
		}
		got, err := repo.Spends(ctx, []spend.Scope{s})
		must(t, err)
		if len(got) != 1 || !near(got[0].Amount, n*0.5) {
			t.Fatalf("concurrent spends: %+v", got)
		}
	})
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(fmt.Errorf("%s: %w", t.Name(), err))
	}
}
