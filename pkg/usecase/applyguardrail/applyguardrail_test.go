package applyguardrail_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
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

// masker is a guardrail that masks "secret", blocks "bad" and cannot check "down".
type masker struct{ base guardrail.Base }

func (m *masker) Base() *guardrail.Base { return &m.base }

func (m *masker) ApplyGuardrail(_ context.Context, in guardrail.Inputs, _ *hook.Request, _ guardrail.InputType) (guardrail.Inputs, error) {
	switch in.Texts[0] {
	case "bad":
		return in, &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: hook.ClassHTTPException, Detail: "no"}
	case "down":
		return in, &hook.ServiceError{Service: "m", StatusCode: http.StatusForbidden, Message: "denied"}
	}
	return guardrail.Inputs{Texts: []string{strings.ReplaceAll(in.Texts[0], "secret", "***")}}, nil
}

func (m *masker) ScanImages(_ context.Context, images []string, _ *hook.Request, _ guardrail.InputType) error {
	if images[0] == "https://example.com/a.png" {
		return &guardrail.ImageNotScannedError{Detail: "a URL"}
	}
	return nil
}

// The log shows what was checked, or the messages of the request, never the original of a masked text
// nor a blocked one.
func TestLoggedMessages(t *testing.T) {
	t.Parallel()
	const image = "data:image/png;base64,eA=="
	history := []map[string]any{{"role": "user", "content": "my secret"}}
	for name, c := range map[string]struct {
		in   applyguardrail.Input
		want string
	}{
		"clean":          {applyguardrail.Input{Text: "hi"}, `[{"content":"hi","role":"user"}]`},
		"empty":          {applyguardrail.Input{}, `[{"content":"","role":"user"}]`},
		"masked":         {applyguardrail.Input{Text: "a secret"}, `[{"content":"a ***","role":"user"}]`},
		"blocked":        {applyguardrail.Input{Text: "bad", Messages: history}, `null`},
		"unchecked":      {applyguardrail.Input{Text: "down"}, `[{"content":"down","role":"user"}]`},
		"messages":       {applyguardrail.Input{Text: "hi", Messages: history}, `[{"content":"my secret","role":"user"}]`},
		"masked of many": {applyguardrail.Input{Text: "my secret", Messages: history}, `[{"content":"my ***","role":"user"}]`},
		// the masked text of a call that then fails, for want of findings
		"masked, failed": {applyguardrail.Input{Text: "a secret", ResponseFormat: applyguardrail.FormatNative}, `[{"content":"a ***","role":"user"}]`},
		"image":          {applyguardrail.Input{Images: []string{image}}, `[{"content":[{"image_url":{"url":"` + image + `"},"type":"image_url"}],"role":"user"}]`},
		"image, masked": {applyguardrail.Input{Text: "a secret", Images: []string{image}},
			`[{"content":[{"text":"a ***","type":"text"},{"image_url":{"url":"` + image + `"},"type":"image_url"}],"role":"user"}]`},
		"image not checked": {applyguardrail.Input{Images: []string{"https://example.com/a.png"}},
			`[{"content":[{"image_url":{"url":"https://example.com/a.png"},"type":"image_url"}],"role":"user"}]`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logs := &events{}
			callbacks := callback.NewManager(slog.New(slog.DiscardHandler))
			callbacks.Add(logs, callback.EventBoth)
			c.in.GuardrailName = "m"
			s := applyguardrail.New([]guardrail.Guardrail{&masker{guardrail.Base{Name: "m"}}}, callbacks, nil)
			_, _ = s.Apply(t.Context(), c.in)
			_ = callbacks.Close(t.Context())
			if got, _ := json.Marshal(logs.messages); string(got) != "["+c.want+"]" {
				t.Errorf("logged %s, want %s", got, c.want)
			}
		})
	}
}

// events are the logged messages, and the costs of the failures.
type events struct {
	mu       sync.Mutex
	costs    []float64
	messages []any
}

func (e *events) LogSuccessEvent(_ context.Context, ev *callback.LogEvent) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.messages = append(e.messages, ev.Payload.Messages)
	return nil
}

func (e *events) LogFailureEvent(_ context.Context, ev *callback.LogEvent) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.costs = append(e.costs, ev.Payload.ResponseCost)
	e.messages = append(e.messages, ev.Payload.Messages)
	return nil
}
