package applyguardrail_test

import (
	"bytes"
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

// sessions keeps the sessions of the calls that are published.
type sessions struct{ got []string }

func (q *sessions) Publish(_ context.Context, b spend.Batch) error {
	q.got = append(q.got, b.Session)
	return nil
}

func (q *sessions) Consume(ctx context.Context, _ func(context.Context, spend.Batch) error) error {
	<-ctx.Done()
	return nil
}

func (q *sessions) Close() error { return nil }

// What is counted of a refused call, or of one that a logging_only guardrail may still refuse, is not in the session the
// client names, in which it may write a text, but in one of the proxy's.
func TestSpendSession(t *testing.T) {
	t.Parallel()
	loggingOnly := &logGuard{base: guardrail.Base{Name: "l", Mode: guardrail.Mode{guardrail.LoggingOnly}}}
	for _, c := range []struct {
		name, text string
		guards     []guardrail.Guardrail
		kept       bool
	}{
		{"allowed", "hi", nil, true},
		{"refused", "bad", nil, false},
		{"logging_only", "hi", []guardrail.Guardrail{loggingOnly}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			q := &sessions{}
			tracker := spend.NewTracker(spend.NewMemory(), spend.WithQueue(q), spend.WithFlushInterval(time.Hour), spend.WithLogger(slog.New(slog.DiscardHandler)))
			callbacks := callback.NewManager(slog.New(slog.DiscardHandler))
			s := applyguardrail.New(append([]guardrail.Guardrail{&billed{guardrail.Base{Name: "b"}}}, c.guards...), callbacks, cost.Default(),
				applyguardrail.WithSpend(tracker, spend.DefaultHeaders()))
			_, _ = s.Apply(t.Context(), applyguardrail.Input{GuardrailName: "b", Text: c.text, Headers: http.Header{"X-Litellm-Session-Id": {"YmFk"}},
				Auth: hook.UserAPIKeyAuth{KeyMetadata: map[string]any{spend.MetadataScopes: map[string]any{"project": "a"}}}})
			_ = callbacks.Close(t.Context())
			if err := tracker.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(q.got) != 1 || q.got[0] == "" || (q.got[0] == "YmFk") != c.kept {
				t.Errorf("counted in the sessions %q", q.got)
			}
		})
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

// imageRefuser refuses every image.
type imageRefuser struct{ masker }

func (*imageRefuser) ScanImages(context.Context, []string, *hook.Request, guardrail.InputType) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "no"}
}

// An image that is refused is stored as the call's request, also beside the messages of the request.
func TestBlockedImageIsStored(t *testing.T) {
	t.Parallel()
	const image = "data:image/png;base64,eA=="
	part := `{"content":[{"text":"hi","type":"text"},{"image_url":{"url":"` + image + `"},"type":"image_url"}],"role":"user"}`
	for want, messages := range map[string][]map[string]any{
		"[" + part + "]": nil,
		`[{"content":"before","role":"user"},` + part + `]`: {{"role": "user", "content": "before"}},
	} {
		stored := &blockedTexts{}
		s := applyguardrail.New([]guardrail.Guardrail{&imageRefuser{masker{guardrail.Base{Name: "i"}}}}, callback.NewManager(slog.New(slog.DiscardHandler)), nil,
			applyguardrail.WithBlockedTexts(stored))
		if _, err := s.Apply(t.Context(), applyguardrail.Input{GuardrailName: "i", Text: "hi", Images: []string{image}, Messages: messages}); err == nil {
			t.Fatal("not refused")
		}
		if len(stored.texts) != 1 {
			t.Fatalf("%d calls stored", len(stored.texts))
		}
		if got, _ := json.Marshal(stored.texts[0].Request); string(got) != want {
			t.Errorf("stored %s, want %s", got, want)
		}
	}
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

// The log shows what was checked, or the messages of the request, but never the original of a masked text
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
		"blocked":        {applyguardrail.Input{Text: "bad", Messages: history}, `[{"content":"[blocked by guardrail]","role":"user"}]`},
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

// logGuard is a logging_only guardrail that keeps what it is asked, masks "secret" and blocks "so bad" (a call id may hold "bad").
type logGuard struct {
	base  guardrail.Base
	asked []string
}

func (l *logGuard) Base() *guardrail.Base { return &l.base }

func (l *logGuard) ApplyGuardrail(_ context.Context, in guardrail.Inputs, _ *hook.Request, t guardrail.InputType) (guardrail.Inputs, error) {
	l.asked = append(l.asked, string(t)+" "+in.Texts[0])
	if strings.Contains(in.Texts[0], "so bad") {
		return in, &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: hook.ClassHTTPException, Detail: "no"}
	}
	return guardrail.Inputs{Texts: []string{strings.ReplaceAll(in.Texts[0], "secret", "***")}}, nil
}

// The logging_only guardrails check the JSON of what is logged of a call, and what they mask or block is not in
// the log; the client's answer stays as it is. They do not check a call that was refused.
func TestLoggingOnly(t *testing.T) {
	t.Parallel()
	said := func(text string) []map[string]any { return []map[string]any{{"role": "user", "content": text}} }
	for name, c := range map[string]struct {
		in       applyguardrail.Input
		base     guardrail.Base
		asked    []string // of the request its messages, of the answer all
		messages string
		response string
		entries  []string
	}{
		"clean": {applyguardrail.Input{Text: "山田"}, guardrail.Base{}, []string{`[{"role": "user", "content": "山田"}]`, `{"response": {"response_text": "山田"}}`},
			`[{"content":"山田","role":"user"}]`, `{"response":{"response_text":"山田"}}`, []string{"m pre_call success", "l logging_only success", "l logging_only success"}},
		"masked by both": {applyguardrail.Input{Text: "a secret"}, guardrail.Base{}, []string{`[{"role": "user", "content": "a ***"}]`, `{"response": {"response_text": "a ***"}}`},
			`[{"content":"a ***","role":"user"}]`, `{"response":{"response_text":"a ***"}}`, []string{"m pre_call success", "l logging_only success", "l logging_only success"}},
		"masked": {applyguardrail.Input{Text: "hi", Messages: said("my secret")}, guardrail.Base{}, []string{`[{"role": "user", "content": "my secret"}]`, `{"response": {"response_text": "hi"}}`},
			`[{"content":"my ***","role":"user"}]`, `{"response":{"response_text":"hi"}}`, []string{"m pre_call success", "l logging_only success", "l logging_only success"}},
		"blocked": {applyguardrail.Input{Text: "hi", Messages: said("so bad")}, guardrail.Base{}, []string{`[{"role": "user", "content": "so bad"}]`},
			`[{"content":"[blocked by guardrail]","role":"user"}]`, `{"response":"[blocked by guardrail]"}`, []string{"m pre_call success", "l logging_only guardrail_intervened"}},
		"blocked, continued": {applyguardrail.Input{Text: "hi", Messages: said("so bad")}, guardrail.Base{LoggingOnlyContinue: true},
			[]string{`[{"role": "user", "content": "so bad"}]`, `{"response": {"response_text": "hi"}}`},
			`[{"content":"[blocked by guardrail]","role":"user"}]`, `{"response":"[blocked by guardrail]"}`,
			[]string{"m pre_call success", "l logging_only guardrail_intervened", "l logging_only success"}},
		"input": {applyguardrail.Input{Text: "hi"}, guardrail.Base{LoggingOnlyScope: "input"}, []string{`[{"role": "user", "content": "hi"}]`},
			`[{"content":"hi","role":"user"}]`, `{"response":{"response_text":"hi"}}`, []string{"m pre_call success", "l logging_only success"}},
		"output": {applyguardrail.Input{Text: "hi"}, guardrail.Base{LoggingOnlyScope: "output"}, []string{`{"response": {"response_text": "hi"}}`},
			`[{"content":"hi","role":"user"}]`, `{"response":{"response_text":"hi"}}`, []string{"m pre_call success", "l logging_only success"}},
		"refused": {applyguardrail.Input{Text: "bad"}, guardrail.Base{}, nil,
			`[{"content":"[blocked by guardrail]","role":"user"}]`, `{}`, []string{"m pre_call guardrail_intervened"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var ev *callback.LogEvent
			callbacks := callback.NewManager(slog.New(slog.DiscardHandler))
			callbacks.Add(keep(func(e *callback.LogEvent) { ev = e }), callback.EventBoth)
			c.base.Name, c.base.Mode = "l", guardrail.Mode{guardrail.LoggingOnly}
			l := &logGuard{base: c.base}
			c.in.GuardrailName = "m"
			_, _ = applyguardrail.New([]guardrail.Guardrail{l, &masker{guardrail.Base{Name: "m"}}}, callbacks, nil).Apply(t.Context(), c.in)
			_ = callbacks.Close(t.Context())
			for i, want := range c.asked {
				if strings.HasPrefix(want, "[") {
					c.asked[i] = `request {"model": null, "messages": ` + want + `, "input": ` + want + `, "tools": null, "litellm_call_id": "` + ev.Request.CallID + `"}`
				} else {
					c.asked[i] = "response " + want
				}
			}
			if !slices.Equal(l.asked, c.asked) {
				t.Errorf("asked %q, want %q", l.asked, c.asked)
			}
			messages, _ := json.Marshal(ev.Payload.Messages)
			response, _ := json.Marshal(ev.Payload.Response)
			if string(messages) != c.messages || string(response) != c.response {
				t.Errorf("logged %s and %s, want %s and %s", messages, response, c.messages, c.response)
			}
			var entries []string
			for _, e := range ev.Payload.GuardrailInfo {
				entries = append(entries, e.GuardrailName+" "+e.GuardrailMode+" "+string(e.GuardrailStatus))
			}
			if !slices.Equal(entries, c.entries) {
				t.Errorf("entries %q, want %q", entries, c.entries)
			}
			if (ev.Payload.HiddenParams.ResponseCost == nil) != (ev.Err == nil) {
				t.Errorf("hidden cost %v of %v", ev.Payload.HiddenParams.ResponseCost, ev.Err)
			}
		})
	}
}

// Only a mode written as the one event post_call has a text checked as an answer, unless the request says so; the
// error of a guardrail names its mode as the config writes it.
func TestModeOfOne(t *testing.T) {
	t.Parallel()
	response := "response"
	for name, c := range map[string]struct {
		list      bool
		inputType *string
		want      string
	}{
		"event": {false, nil, "response"}, "list": {true, nil, "request"}, "list, asked": {true, &response, "response"},
	} {
		l := &logGuard{base: guardrail.Base{Name: "l", Mode: guardrail.Mode{guardrail.PostCall}, ModeList: c.list}}
		s := applyguardrail.New([]guardrail.Guardrail{l}, callback.NewManager(slog.New(slog.DiscardHandler)), nil)
		if _, err := s.Apply(t.Context(), applyguardrail.Input{GuardrailName: "l", Text: "hi", InputType: c.inputType}); err != nil {
			t.Fatal(err)
		}
		if want := []string{c.want + " hi"}; !slices.Equal(l.asked, want) {
			t.Errorf("%s: asked %q, want %q", name, l.asked, want)
		}
	}
	for list, want := range map[bool]string{false: `"post_call"`, true: `["post_call"]`} {
		g := &blocker{guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.PostCall}, ModeList: list}}
		_, err := guardrail.Apply(t.Context(), g, guardrail.Inputs{Texts: []string{"hi"}}, nil, guardrail.InputResponse, guardrail.PostCall)
		he, ok := errors.AsType[*hook.HTTPError](err)
		if !ok {
			t.Fatal(err)
		}
		detail, _ := he.Detail.(map[string]any)
		if got, _ := json.Marshal(detail["guardrail_mode"]); string(got) != want {
			t.Errorf("mode %s, want %s", got, want)
		}
	}
}

// blocker blocks everything.
type blocker struct{ base guardrail.Base }

func (b *blocker) Base() *guardrail.Base { return &b.base }

func (b *blocker) ApplyGuardrail(_ context.Context, in guardrail.Inputs, _ *hook.Request, _ guardrail.InputType) (guardrail.Inputs, error) {
	return in, &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: map[string]any{"error": "no"}}
}

// keep is a callback that gets every event.
type keep func(*callback.LogEvent)

func (k keep) LogSuccessEvent(_ context.Context, ev *callback.LogEvent) error { k(ev); return nil }
func (k keep) LogFailureEvent(_ context.Context, ev *callback.LogEvent) error { k(ev); return nil }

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

// What a logging_only guardrail refuses of a call is nowhere in its log, whatever repeats it; the client gets its
// answer all the same.
func TestLoggingOnlyRefusal(t *testing.T) {
	t.Parallel()
	const said = "so bad a thing to say"
	for _, scope := range []string{"", "input", "output"} {
		t.Run(scope, func(t *testing.T) {
			t.Parallel()
			var logged *callback.LogEvent
			callbacks := callback.NewManager(slog.New(slog.DiscardHandler))
			callbacks.Add(keep(func(e *callback.LogEvent) { logged = e }), callback.EventBoth)
			stored := &blockedTexts{}
			l := &logGuard{base: guardrail.Base{Name: "l", Mode: guardrail.Mode{guardrail.LoggingOnly}, LoggingOnlyScope: scope}}
			s := applyguardrail.New([]guardrail.Guardrail{l, &masker{guardrail.Base{Name: "m"}}}, callbacks, nil, applyguardrail.WithBlockedTexts(stored))
			body, err := s.Apply(t.Context(), applyguardrail.Input{
				GuardrailName: "m", Text: said, Metadata: map[string]any{"note": said, "tags": []any{said}},
				Headers: http.Header{"X-Note": {said}, "User-Agent": {said}, "X-Litellm-Tags": {said}, "X-Litellm-Trace-Id": {said}},
			})
			if answer, _ := body.(map[string]any); err != nil || answer["response_text"] != said {
				t.Fatalf("the client got %v, %v", body, err)
			}
			_ = callbacks.Close(t.Context())
			direction := blockedtext.Input
			if scope == "output" {
				direction = blockedtext.Output
			}
			if len(stored.calls) != 1 || stored.calls[0].ID != logged.Request.CallID || stored.calls[0].Mode != "logging_only" || stored.calls[0].Direction != direction ||
				!slices.Equal(stored.texts[0].Refused, []string{said}) {
				t.Errorf("stored %+v %+v", stored.calls, stored.texts)
			}
			all, err := json.Marshal([]any{logged.Payload, logged.Request, logged.Response})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(all), said) || strings.Contains(string(all), "so bad") {
				t.Errorf("logged %s", all)
			}
			if !strings.Contains(string(all), string(hook.GuardrailIntervened)) {
				t.Errorf("the log lacks the refusal: %s", all)
			}
		})
	}
}

// crasher is a logging_only guardrail that panics with the text it checks: in its own check, or, when late, once that
// is over.
type crasher struct {
	base guardrail.Base
	late bool
}

func (c *crasher) Base() *guardrail.Base { return &c.base }

func (c *crasher) ApplyGuardrail(_ context.Context, in guardrail.Inputs, _ *hook.Request, _ guardrail.InputType) (guardrail.Inputs, error) {
	if !c.late {
		panic(in.Texts[0])
	}
	return in, lateCrash{}
}

// lateCrash is an error that panics once it is looked into: where the run is recorded, after the check.
type lateCrash struct{}

func (lateCrash) Error() string { return "late" }
func (lateCrash) As(any) bool   { panic("so bad") }

// What a logging_only guardrail refused is not in the log when another one panics, before it or after it; and when
// the check of the log itself fails, the log is that of a refused call.
func TestLoggingOnlyRefusalOutlivesAPanic(t *testing.T) {
	t.Parallel()
	const said = "so bad a thing to say"
	for _, late := range []bool{false, true} {
		for _, first := range []bool{false, true} {
			t.Run(fmt.Sprintf("late=%v/first=%v", late, first), func(t *testing.T) {
				t.Parallel()
				var logged *callback.LogEvent
				var program bytes.Buffer
				callbacks := callback.NewManager(slog.New(slog.NewTextHandler(&program, nil)))
				callbacks.Add(keep(func(e *callback.LogEvent) { logged = e }), callback.EventBoth)
				gs := []guardrail.Guardrail{&logGuard{base: guardrail.Base{Name: "l", Mode: guardrail.Mode{guardrail.LoggingOnly}}},
					&crasher{base: guardrail.Base{Name: "crasher", Mode: guardrail.Mode{guardrail.LoggingOnly}}, late: late}}
				if first {
					slices.Reverse(gs)
				}
				stored := &blockedTexts{}
				s := applyguardrail.New(append(gs, &masker{guardrail.Base{Name: "m"}}), callbacks, nil, applyguardrail.WithBlockedTexts(stored))
				body, err := s.Apply(t.Context(), applyguardrail.Input{GuardrailName: "m", Text: said, Metadata: map[string]any{"note": said}, Headers: http.Header{"X-Litellm-Tags": {said}}})
				if answer, _ := body.(map[string]any); err != nil || answer["response_text"] != said {
					t.Fatalf("the client got %v, %v", body, err)
				}
				_ = callbacks.Close(t.Context())
				all, err := json.Marshal([]any{logged.Payload, logged.Request, logged.Response})
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(all)+program.String(), "so bad") {
					t.Errorf("logged %s\n%s", all, program.String())
				}
				refused := !late || !first
				if got := len(stored.texts); got != map[bool]int{true: 1}[refused] || refused && !slices.Equal(stored.texts[0].Refused, []string{said}) {
					t.Errorf("stored %+v %+v", stored.calls, stored.texts)
				}
				if got := strings.Contains(string(all), string(hook.GuardrailIntervened)); got != refused {
					t.Errorf("the refusal in the log: %v, %s", got, all)
				}
				if got := strings.Contains(string(all), string(hook.GuardrailFailedToRespond)); got == late {
					t.Errorf("the failure in the log: %v, %s", got, all)
				}
			})
		}
	}
}

// rewriter is a logging_only guardrail that quotes the text "plain words" where it finds it, and has other words put
// in its place.
type rewriter struct{ base guardrail.Base }

func (r *rewriter) Base() *guardrail.Base { return &r.base }

func (r *rewriter) ApplyGuardrail(ctx context.Context, in guardrail.Inputs, _ *hook.Request, _ guardrail.InputType) (guardrail.Inputs, error) {
	if strings.Contains(in.Texts[0], "plain words") {
		guardrail.Record(ctx, guardrail.Finding{Response: map[string]any{"reason": "it says plain words"}})
	}
	return guardrail.Inputs{Texts: []string{strings.ReplaceAll(in.Texts[0], "plain words", "so bad")}}, nil
}

// What a logging_only guardrail masked and quoted is not in the log once another refuses the call.
func TestLoggingOnlyQuoteOfWhatWasMasked(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"input", "output"} {
		t.Run(scope, func(t *testing.T) {
			t.Parallel()
			var logged *callback.LogEvent
			callbacks := callback.NewManager(slog.New(slog.DiscardHandler))
			callbacks.Add(keep(func(e *callback.LogEvent) { logged = e }), callback.EventBoth)
			mode := guardrail.Mode{guardrail.LoggingOnly}
			s := applyguardrail.New([]guardrail.Guardrail{&rewriter{guardrail.Base{Name: "r", Mode: mode}},
				&logGuard{base: guardrail.Base{Name: "l", Mode: mode, LoggingOnlyScope: scope}}, &masker{guardrail.Base{Name: "m"}}}, callbacks, nil)
			if _, err := s.Apply(t.Context(), applyguardrail.Input{GuardrailName: "m", Text: "plain words"}); err != nil {
				t.Fatal(err)
			}
			_ = callbacks.Close(t.Context())
			all, err := json.Marshal([]any{logged.Payload, logged.Request, logged.Response})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(all), "plain words") || !strings.Contains(string(all), "it says "+callback.Blocked) {
				t.Errorf("logged %s", all)
			}
		})
	}
}
