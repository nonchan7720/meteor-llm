package handler_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/presentation/handler"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/applyguardrail"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

type fakeGuard struct {
	base     guardrail.Base
	gotType  guardrail.InputType
	gotTexts []string
	native   any
	apply    func(guardrail.Inputs) (guardrail.Inputs, error)
}

func (f *fakeGuard) Base() *guardrail.Base { return &f.base }

func (f *fakeGuard) ApplyGuardrail(ctx context.Context, in guardrail.Inputs, _ *hook.Request, it guardrail.InputType) (guardrail.Inputs, error) {
	f.gotType, f.gotTexts = it, in.Texts
	if f.native != nil {
		guardrail.Record(ctx, guardrail.Finding{Response: f.native})
	}
	if f.apply != nil {
		return f.apply(in)
	}
	return in, nil
}

type events struct {
	mu        sync.Mutex
	successes []*callback.LogEvent
	failures  []*callback.LogEvent
}

func (e *events) LogSuccessEvent(_ context.Context, ev *callback.LogEvent) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.successes = append(e.successes, ev)
	return nil
}

func (e *events) LogFailureEvent(_ context.Context, ev *callback.LogEvent) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.failures = append(e.failures, ev)
	return nil
}

func newServer(t *testing.T, gs ...guardrail.Guardrail) (http.Handler, *events, *callback.Manager) {
	t.Helper()
	ev := &events{}
	m := callback.NewManager(slog.Default())
	m.Add(ev, callback.EventBoth)
	mux := http.NewServeMux()
	handler.NewApplyGuardrail(auth.New([]string{"sk-1"}, nil), applyguardrail.New(gs, m, nil)).Register(mux)
	handler.Health(mux)
	return mux, ev, m
}

func post(t *testing.T, h http.Handler, path, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestStandardResponse(t *testing.T) {
	t.Parallel()
	g := &fakeGuard{base: guardrail.Base{Name: "mask", Mode: guardrail.Mode{guardrail.PreCall}}, apply: func(in guardrail.Inputs) (guardrail.Inputs, error) {
		return guardrail.Inputs{Texts: []string{"my email is [EMAIL]"}}, nil
	}}
	h, ev, m := newServer(t, g)
	for _, path := range []string{"/guardrails/apply_guardrail", "/apply_guardrail"} {
		w := post(t, h, path, "sk-1", `{"guardrail_name":"mask","text":"my email is a@b.c"}`)
		if w.Code != 200 || w.Body.String() != `{"response_text":"my email is [EMAIL]"}`+"\n" {
			t.Errorf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	if g.gotType != guardrail.InputRequest || g.gotTexts[0] != "my email is a@b.c" {
		t.Errorf("guardrail saw %v %v", g.gotType, g.gotTexts)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/guardrails/apply_guardrail", strings.NewReader(`{"guardrail_name":"mask","text":"x","metadata":{"own":1}}`))
	r.Header.Set("X-Litellm-Api-Key", "sk-1")
	r.Header.Set("X-Tag", "v")
	r.Header.Set("Cookie", "session=1")
	h.ServeHTTP(w, r)
	_ = m.Close(context.Background())
	if len(ev.successes) != 3 {
		t.Fatalf("%d success events", len(ev.successes))
	}
	var metadata []string
	for _, e := range ev.successes {
		b, _ := json.Marshal(e.Payload.Metadata.RequesterMetadata)
		metadata = append(metadata, string(b))
	}
	if !slices.Contains(metadata, `{"headers":{"cookie":"***REDACTED***","host":"example.com","x-tag":"v"},"route":"/apply_guardrail","used_client_oauth_token":false}`) {
		t.Errorf("requester metadata %q", metadata)
	}
	if ev.successes[0].Payload.CallType != "pass_through_endpoint" || ev.successes[0].Payload.StatusFields.GuardrailStatus != hook.GuardrailSuccess {
		t.Errorf("success events: %+v", ev.successes)
	}
}

// A post_call guardrail checks text as a response, as LiteLLM resolves input_type.
func TestPostCallGuardrailChecksResponse(t *testing.T) {
	t.Parallel()
	g := &fakeGuard{base: guardrail.Base{Name: "out", Mode: guardrail.Mode{guardrail.PostCall}}}
	h, _, _ := newServer(t, g)
	if w := post(t, h, "/guardrails/apply_guardrail", "sk-1", `{"guardrail_name":"out","text":"x"}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if g.gotType != guardrail.InputResponse {
		t.Errorf("input type %v", g.gotType)
	}
	// native honours an explicit input_type
	g.native = map[string]any{"action": "NONE"}
	post(t, h, "/guardrails/apply_guardrail", "sk-1", `{"guardrail_name":"out","text":"x","input_type":"request","response_format":"native"}`)
	if g.gotType != guardrail.InputRequest {
		t.Errorf("native input type %v", g.gotType)
	}
}

func TestNativeResponse(t *testing.T) {
	t.Parallel()
	g := &fakeGuard{base: guardrail.Base{Name: "b"}, native: map[string]any{"action": "NONE", "outputs": []any{}}}
	h, _, _ := newServer(t, g)
	w := post(t, h, "/guardrails/apply_guardrail", "sk-1", `{"guardrail_name":"b","text":"x","response_format":"native"}`)
	if w.Code != 200 || w.Body.String() != `{"action":"NONE","outputs":[]}`+"\n" {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
	g.native = nil
	w = post(t, h, "/guardrails/apply_guardrail", "sk-1", `{"guardrail_name":"b","text":"x","response_format":"native"}`)
	if w.Code != 422 || !strings.Contains(w.Body.String(), "Guardrail 'b' did not report structured native findings.") {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

func TestBlock(t *testing.T) {
	t.Parallel()
	g := &fakeGuard{base: guardrail.Base{Name: "b"}, apply: func(guardrail.Inputs) (guardrail.Inputs, error) {
		return guardrail.Inputs{}, &hook.HTTPError{StatusCode: 400, Detail: map[string]any{"error": "Violated guardrail policy"}}
	}}
	h, ev, m := newServer(t, g)
	w := post(t, h, "/guardrails/apply_guardrail", "sk-1", `{"guardrail_name":"b","text":"bad"}`)
	var body struct {
		Error struct {
			Message, Code          string
			ProviderSpecificFields map[string]any `json:"provider_specific_fields"`
		}
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != 400 || body.Error.Message != "{'error': 'Violated guardrail policy'}" || body.Error.Code != "400" || body.Error.ProviderSpecificFields != nil {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
	_ = m.Close(context.Background())
	if len(ev.failures) != 1 || ev.failures[0].Payload.StatusFields.GuardrailStatus != hook.GuardrailIntervened {
		t.Errorf("failure events: %+v", ev.failures)
	}
	if p := ev.failures[0].Payload; strings.Contains(p.ErrorInformation.ErrorMessage, "guardrail_name") || len(p.Metadata.AppliedGuardrails) != 0 {
		t.Errorf("logged %q, applied %v", p.ErrorInformation.ErrorMessage, p.Metadata.AppliedGuardrails)
	}
}

func TestErrors(t *testing.T) {
	t.Parallel()
	h, _, _ := newServer(t, &fakeGuard{base: guardrail.Base{Name: "b"}})
	tests := []struct {
		name, key, body string
		status          int
		contains        string
	}{
		{"no key", "", `{"guardrail_name":"b","text":"x"}`, 401, "No api key passed in"},
		{"bad key", "sk-2", `{"guardrail_name":"b","text":"x"}`, 401, "Invalid proxy server token"},
		{"unknown guardrail", "sk-1", `{"guardrail_name":"zz","text":"x"}`, 404, "Guardrail 'zz' not found. Please ensure the guardrail is configured in your LiteLLM proxy."},
		{"bad json", "sk-1", `{`, 422, ""},
		{"no name", "sk-1", `{"text":"x"}`, 422, "guardrail_name"},
		{"no text", "sk-1", `{"guardrail_name":"b"}`, 422, "Provide 'text', 'images', or both."},
		{"bad format", "sk-1", `{"guardrail_name":"b","text":"x","response_format":"xml"}`, 422,
			`{"detail":[{"loc":["body","response_format"],"msg":"Input should be 'standard' or 'native'","type":"enum"}]}`},
		{"two images", "sk-1", `{"guardrail_name":"b","images":["a","b"]}`, 422,
			`{"detail":[{"loc":["body","images"],"msg":"Tuple should have at most 1 item after validation, not 2","type":"too_long"}]}`},
		{"known entity", "sk-1", `{"guardrail_name":"b","text":"x","entities":["EMAIL_ADDRESS"],"language":null}`, 200, ""},
		{"unknown entity", "sk-1", `{"guardrail_name":"b","text":"x","entities":["US_SSN","EMAIL"]}`, 422,
			`{"detail":[{"loc":["body","entities",1],"msg":"Input should be 'CREDIT_CARD', 'CRYPTO', `},
		{"entities no list", "sk-1", `{"guardrail_name":"b","text":"x","entities":"US_SSN","language":1}`, 422,
			`{"detail":[{"loc":["body","language"],"msg":"Input should be a valid string","type":"string_type"},{"loc":["body","entities"],"msg":"Input should be a valid list","type":"list_type"}]}`},
		{"null text", "sk-1", `{"guardrail_name":"b","text":null}`, 422, "string_type"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := post(t, h, "/guardrails/apply_guardrail", tt.key, tt.body)
			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.contains) {
				t.Errorf("%d %s", w.Code, w.Body.String())
			}
		})
	}
	r := httptest.NewRequest(http.MethodGet, "/guardrails/apply_guardrail", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", w.Code)
	}
}

func TestHealth(t *testing.T) {
	t.Parallel()
	h, _, _ := newServer(t)
	for _, path := range []string{"/health/liveliness", "/health/readiness"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != 200 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

// scanningGuard is a guardrail that checks images itself.
type scanningGuard struct {
	fakeGuard
	scanned []string
	scan    func([]string) error
}

func (s *scanningGuard) ScanImages(_ context.Context, images []string, _ *hook.Request, _ guardrail.InputType) error {
	s.scanned = images
	if s.scan != nil {
		return s.scan(images)
	}
	return nil
}

// An image a guardrail cannot check is refused, never let through unchecked.
func TestImagesNeedAGuardrailThatScansThem(t *testing.T) {
	t.Parallel()
	g := &fakeGuard{base: guardrail.Base{Name: "b"}}
	h, _, _ := newServer(t, g)
	w := post(t, h, "/guardrails/apply_guardrail", "sk-1", `{"guardrail_name":"b","text":"x","images":["data:image/png;base64,AAAA"]}`)
	if w.Code != 422 || !strings.Contains(w.Body.String(), "Guardrail 'b' does not support image scanning.") {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
	if g.gotTexts != nil {
		t.Error("the text was checked although the image could not be")
	}
}

func TestImagesAreScanned(t *testing.T) {
	t.Parallel()
	g := &scanningGuard{base: guardrail.Base{Name: "s"}}
	h, ev, m := newServer(t, g)

	w := post(t, h, "/guardrails/apply_guardrail", "sk-1", `{"guardrail_name":"s","images":["data:image/png;base64,AAAA"]}`)
	if w.Code != 200 || w.Body.String() != `{"response_text":""}`+"\n" {
		t.Errorf("image only: %d %s", w.Code, w.Body.String())
	}
	if len(g.scanned) != 1 || g.gotTexts != nil {
		t.Errorf("scanned %v, texts %v", g.scanned, g.gotTexts)
	}

	w = post(t, h, "/guardrails/apply_guardrail", "sk-1", `{"guardrail_name":"s","text":"hi","images":["data:image/png;base64,AAAA"]}`)
	if w.Code != 200 || w.Body.String() != `{"response_text":"hi"}`+"\n" || len(g.gotTexts) != 1 {
		t.Errorf("image and text: %d %s, texts %v", w.Code, w.Body.String(), g.gotTexts)
	}

	w = post(t, h, "/guardrails/apply_guardrail", "sk-1", `{"guardrail_name":"s","messages":[{"role":"user","content":"hi"}],"images":["data:image/png;base64,AAAA"]}`)
	if w.Code != 422 || !strings.Contains(w.Body.String(), "Guardrail 's' scans 'text' and ignores 'messages', so put the text to scan in 'text'.") {
		t.Errorf("messages: %d %s", w.Code, w.Body.String())
	}

	g.scan = func([]string) error {
		return &guardrail.ImageNotScannedError{Detail: "Guardrail 's' did not report evaluating the image."}
	}
	w = post(t, h, "/guardrails/apply_guardrail", "sk-1", `{"guardrail_name":"s","images":["data:image/png;base64,AAAA"]}`)
	if w.Code != 422 || !strings.Contains(w.Body.String(), "did not report evaluating the image") {
		t.Errorf("not scanned: %d %s", w.Code, w.Body.String())
	}
	_ = m.Close(context.Background())
	last := ev.failures[len(ev.failures)-1].Payload.StatusFields.GuardrailStatus
	if last != hook.GuardrailNotRun {
		t.Errorf("status of an image not scanned = %v", last)
	}
}
