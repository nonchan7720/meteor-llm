package applyguardrail_test

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/applyguardrail"
)

// billed is a guardrail whose provider bills two contentPolicyUnits a run ($0.0003), and refuses "bad".
type billed struct{ base guardrail.Base }

func (b *billed) Base() *guardrail.Base { return &b.base }

func (b *billed) ApplyGuardrail(ctx context.Context, in guardrail.Inputs, _ *hook.Request, _ guardrail.InputType) (guardrail.Inputs, error) {
	guardrail.Record(ctx, guardrail.Finding{Response: map[string]any{"action": "NONE"},
		Detail: hook.GuardrailDetail{Region: "us-east-1", GuardrailUsage: map[string]int64{"contentPolicyUnits": 2}}})
	if in.Texts[0] == "bad" {
		return in, &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: hook.ClassHTTPException, Detail: "no"}
	}
	return in, nil
}

// What a guardrail costs is charged to the scopes of the call, whatever it answers, and a call whose
// scope spent its budget is refused before the guardrail runs.
func TestSpend(t *testing.T) {
	t.Parallel()
	repo := spend.NewMemory()
	tracker := spend.NewTracker(repo, spend.WithFlushInterval(time.Hour), spend.WithLogger(slog.New(slog.DiscardHandler)))
	t.Cleanup(func() { _ = tracker.Close(context.Background()) })
	project := spend.Scope{Key: "project", Value: "a"}
	logs := &events{}
	callbacks := callback.NewManager(slog.New(slog.DiscardHandler))
	callbacks.Add(logs, callback.EventBoth)
	s := applyguardrail.New([]guardrail.Guardrail{&billed{guardrail.Base{Name: "b"}}}, callbacks, cost.Default(),
		applyguardrail.WithSpend(tracker, spend.DefaultHeaders()))
	in := applyguardrail.Input{GuardrailName: "b", Text: "hi",
		Auth: hook.UserAPIKeyAuth{KeyMetadata: map[string]any{spend.MetadataScopes: map[string]any{"project": "a"}}}}
	spent := func() float64 {
		t.Helper()
		if err := tracker.Flush(t.Context()); err != nil {
			t.Fatal(err)
		}
		got, err := repo.Spends(t.Context(), []spend.Scope{project})
		if err != nil || len(got) != 1 {
			t.Fatal(got, err)
		}
		return got[0].Amount
	}

	if _, err := s.Apply(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if got := spent(); math.Abs(got-0.0003) > 1e-12 {
		t.Errorf("spent %v", got)
	}
	in.Text = "bad"
	if _, err := s.Apply(t.Context(), in); err == nil {
		t.Fatal("not refused")
	}
	if got := spent(); math.Abs(got-0.0006) > 1e-12 {
		t.Errorf("spent %v with a refused text", got)
	}

	if _, err := repo.SetLimit(t.Context(), spend.Limit{Key: "project", Value: "a", MaxBudget: 0.0005}); err != nil {
		t.Fatal(err)
	}
	tracker.Forget(project)
	in.Text = "hi"
	_, err := s.Apply(t.Context(), in)
	if pe, ok := errors.AsType[*hook.ProxyError](err); !ok || pe.Type != "budget_exceeded" {
		t.Errorf("over its budget: %v", err)
	}
	if got := spent(); math.Abs(got-0.0006) > 1e-12 {
		t.Errorf("spent %v with a call over the budget", got)
	}
	_ = callbacks.Close(t.Context())
	slices.Sort(logs.costs)
	if len(logs.costs) != 2 || logs.costs[0] != 0 || logs.costs[1] == 0 {
		t.Errorf("failures logged with the costs %v", logs.costs)
	}
}

// events are the logged costs of the failures.
type events struct {
	mu    sync.Mutex
	costs []float64
}

func (e *events) LogSuccessEvent(context.Context, *callback.LogEvent) error { return nil }

func (e *events) LogFailureEvent(_ context.Context, ev *callback.LogEvent) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.costs = append(e.costs, ev.Payload.ResponseCost)
	return nil
}
