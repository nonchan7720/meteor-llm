package applyguardrail_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/blockedtext"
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

// A text the guardrail refuses is not logged, nor is what the client sent beside it; the refusal is.
func TestBlockedTextIsNotLogged(t *testing.T) {
	t.Parallel()
	const marker = "MARKER-7f3a"
	stored := &blockedTexts{}
	logs := &kept{}
	callbacks := callback.NewManager(slog.New(slog.DiscardHandler))
	callbacks.Add(logs, callback.EventBoth)
	s := applyguardrail.New([]guardrail.Guardrail{&refuser{guardrail.Base{Name: "b"}}}, callbacks, nil,
		applyguardrail.WithBlockedTexts(stored))
	_, err := s.Apply(t.Context(), applyguardrail.Input{GuardrailName: "b", Text: marker, Messages: []map[string]any{{"role": "user", "content": marker}},
		Metadata: map[string]any{"note": marker}, Headers: http.Header{"X-Note": {marker}}})
	if err == nil || !strings.Contains(err.Error(), marker) {
		t.Fatalf("the caller got %v", err)
	}
	_ = callbacks.Close(t.Context())
	if len(logs.events) != 1 {
		t.Fatalf("%d events", len(logs.events))
	}
	ev := logs.events[0]
	if len(stored.calls) != 1 || stored.calls[0].ID != ev.Request.CallID || stored.calls[0].Direction != blockedtext.Input ||
		len(stored.texts[0].Refused) != 1 || stored.texts[0].Refused[0] != marker {
		t.Errorf("stored %+v %+v", stored.calls, stored.texts)
	}
	b, err := json.Marshal([]any{ev.Payload, ev.Request, ev.Response})
	if err != nil {
		t.Fatal(err)
	}
	if all := fmt.Sprintf("%s %#v", b, ev.Err); strings.Contains(all, marker) || !strings.Contains(all, "not allowed: "+callback.Blocked) {
		t.Errorf("logged %s", all)
	}
}

// refuser refuses every text, and quotes it.
type refuser struct{ base guardrail.Base }

func (r *refuser) Base() *guardrail.Base { return &r.base }

func (r *refuser) ApplyGuardrail(_ context.Context, in guardrail.Inputs, _ *hook.Request, _ guardrail.InputType) (guardrail.Inputs, error) {
	return in, &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: map[string]any{"error": "not allowed: " + in.Texts[0]}}
}

// blockedTexts keeps what it is given to store.
type blockedTexts struct {
	calls []blockedtext.Call
	texts []blockedtext.Texts
}

func (b *blockedTexts) Add(c blockedtext.Call, texts blockedtext.Texts) {
	b.calls, b.texts = append(b.calls, c), append(b.texts, texts)
}

// kept are the failures logged.
type kept struct{ events []*callback.LogEvent }

func (k *kept) LogSuccessEvent(context.Context, *callback.LogEvent) error { return nil }

func (k *kept) LogFailureEvent(_ context.Context, ev *callback.LogEvent) error {
	k.events = append(k.events, ev)
	return nil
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
