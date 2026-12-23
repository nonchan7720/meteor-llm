package datadog_test

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/datadog"
)

type entry struct {
	DDSource string `json:"ddsource"`
	DDTags   string `json:"ddtags"`
	Hostname string `json:"hostname"`
	Message  string `json:"message"`
	Service  string `json:"service"`
	Status   string `json:"status"`
}

type intake struct {
	mu      sync.Mutex
	batches [][]entry
	keys    []string
	status  []int
}

func (s *intake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/v2/logs" || r.Header.Get("Content-Encoding") != "gzip" || r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "bad request "+r.URL.Path, http.StatusBadRequest)
		return
	}
	zr, err := gzip.NewReader(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	b, _ := io.ReadAll(zr)
	var es []entry
	if err := json.Unmarshal(b, &es); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	code := http.StatusAccepted
	if len(s.status) > 0 {
		code, s.status = s.status[0], s.status[1:]
	}
	if code == http.StatusAccepted {
		s.batches = append(s.batches, es)
	}
	s.keys = append(s.keys, r.Header.Get("DD-API-KEY"))
	s.mu.Unlock()
	w.WriteHeader(code)
}

func (s *intake) got() ([][]entry, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]entry(nil), s.batches...), append([]string(nil), s.keys...)
}

func setEnv(t *testing.T, base string) {
	t.Helper()
	for k, v := range map[string]string{
		"DD_API_KEY": "dd-key", "DD_SITE": "datadoghq.com", "DD_BASE_URL": base, "LITELLM_DD_AGENT_HOST": "",
		"HOSTNAME": "host-1", "DD_ENV": "prod", "DD_TAGS": "region:jp,env:ignored", "DD_BATCH_SIZE": "",
	} {
		t.Setenv(k, v)
	}
	for _, name := range []string{"DD_SOURCE", "DD_SERVICE", "DD_VERSION", "POD_NAME", "LITELLM_DD_AGENT_PORT"} {
		t.Setenv(name, "") // restored after the test
		_ = os.Unsetenv(name)
	}
}

func payload(id string, status callback.Status) *callback.StandardLoggingPayload {
	return &callback.StandardLoggingPayload{
		ID:          id,
		Status:      status,
		RequestTags: []string{"My Tag!", "a/b"},
		Metadata:    callback.Metadata{KeyTeamID: "Team  One"},
	}
}

func TestSend(t *testing.T) {
	srv := &intake{}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	setEnv(t, ts.URL)
	l, err := datadog.New(nil, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	_ = l.LogSuccessEvent(ctx, &callback.LogEvent{Payload: payload("a", callback.StatusSuccess)})
	_ = l.LogFailureEvent(ctx, &callback.LogEvent{Payload: payload("b", callback.StatusFailure)})
	if err := l.Close(ctx); err != nil {
		t.Fatal(err)
	}
	batches, keys := srv.got()
	if len(batches) != 1 || len(batches[0]) != 2 || keys[0] != "dd-key" {
		t.Fatalf("batches: %+v keys %v", batches, keys)
	}
	e := batches[0][0]
	if e.DDSource != "litellm" || e.Service != "litellm-server" || e.Hostname != "host-1" || e.Status != "info" {
		t.Errorf("entry: %+v", e)
	}
	wantTags := "env:prod,service:litellm-server,version:unknown,HOSTNAME:host-1,POD_NAME:unknown," +
		"request_tag:my_tag,request_tag:a/b,team:team_one,region:jp"
	if e.DDTags != wantTags {
		t.Errorf("tags:\n got %s\nwant %s", e.DDTags, wantTags)
	}
	var msg callback.StandardLoggingPayload
	if err := json.Unmarshal([]byte(e.Message), &msg); err != nil || msg.ID != "a" {
		t.Errorf("message %q: %v", e.Message, err)
	}
	if batches[0][1].Status != "error" {
		t.Errorf("failure status: %s", batches[0][1].Status)
	}
}

func TestTruncate(t *testing.T) {
	srv := &intake{}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	setEnv(t, ts.URL)
	l, err := datadog.New(nil, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	p := payload("a", callback.StatusSuccess)
	p.Messages = []any{map[string]any{"role": "user", "content": strings.Repeat("x", 20_000)}}
	p.Response = "short"
	_ = l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: p})
	_ = l.Close(t.Context())
	batches, _ := srv.got()
	var msg map[string]any
	if err := json.Unmarshal([]byte(batches[0][0].Message), &msg); err != nil {
		t.Fatal(err)
	}
	m, ok := msg["messages"].(string)
	if !ok || !strings.HasSuffix(m, "...truncated by litellm, this logger does not support large content") || len([]rune(m)) != 10_000+len("...truncated by litellm, this logger does not support large content") {
		t.Errorf("messages not truncated: %T %d", msg["messages"], len(m))
	}
	if msg["response"] != "short" {
		t.Errorf("response changed: %v", msg["response"])
	}
	if _, ok := p.Messages.([]any); !ok {
		t.Error("the shared payload was modified")
	}
}

func TestRequeueAndSplit(t *testing.T) {
	// a 500 keeps the batch for the next flush; a 413 halves it
	srv := &intake{status: []int{http.StatusInternalServerError, http.StatusRequestEntityTooLarge}}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	setEnv(t, ts.URL)
	l, err := datadog.New(nil, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	_ = l.LogSuccessEvent(ctx, &callback.LogEvent{Payload: payload("a", callback.StatusSuccess)})
	_ = l.LogSuccessEvent(ctx, &callback.LogEvent{Payload: payload("b", callback.StatusSuccess)})
	l.Flush(ctx) // 500: requeued
	l.Flush(ctx) // 413: split into [a] and [b]
	batches, _ := srv.got()
	if len(batches) != 2 || len(batches[0]) != 1 || len(batches[1]) != 1 {
		t.Fatalf("batches: %+v", batches)
	}
	_ = l.Close(ctx)
}

func TestEndpoints(t *testing.T) {
	setEnv(t, "")
	t.Setenv("DD_SITE", "us5.datadoghq.com")
	if got := datadog.IntakeURL(); got != "https://http-intake.logs.us5.datadoghq.com/api/v2/logs" {
		t.Errorf("site: %s", got)
	}
	t.Setenv("LITELLM_DD_AGENT_HOST", "agent")
	if got := datadog.IntakeURL(); got != "http://agent:10518/api/v2/logs" {
		t.Errorf("agent: %s", got)
	}
	t.Setenv("LITELLM_DD_AGENT_PORT", "") // an empty port is the port
	if got := datadog.IntakeURL(); got != "http://agent:/api/v2/logs" {
		t.Errorf("agent without a port: %s", got)
	}
	t.Setenv("LITELLM_DD_AGENT_HOST", "")
	for _, name := range []string{"DD_SITE", "DD_API_KEY"} {
		set := os.Getenv(name)
		t.Setenv(name, "") // set to an empty text: LiteLLM starts
		l, err := datadog.New(nil, slog.Default())
		if err != nil {
			t.Fatalf("empty %s: %v", name, err)
		}
		_ = l.Close(t.Context())
		_ = os.Unsetenv(name)
		if _, err := datadog.New(nil, slog.Default()); err == nil {
			t.Errorf("no %s accepted", name)
		}
		t.Setenv(name, set)
	}
}

// Variables set to an empty text are the entry's fields, as LiteLLM's os.getenv(name, default)
// answers them.
func TestEmptyFields(t *testing.T) {
	srv := &intake{}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	setEnv(t, ts.URL)
	for _, name := range []string{"DD_API_KEY", "DD_SOURCE", "DD_SERVICE", "DD_ENV", "DD_VERSION", "HOSTNAME", "POD_NAME", "DD_TAGS"} {
		t.Setenv(name, "")
	}
	l, err := datadog.New(nil, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err := l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: payload("a", callback.StatusSuccess)}); err != nil {
		t.Fatal(err)
	}
	_ = l.Close(t.Context())
	batches, keys := srv.got()
	if len(batches) != 1 || len(batches[0]) != 1 || keys[0] != "" {
		t.Fatalf("batches %+v, keys %q", batches, keys)
	}
	if e := batches[0][0]; e.DDSource != "" || e.Service != "" || !strings.HasPrefix(e.DDTags, "env:,service:,version:,HOSTNAME:,POD_NAME:") {
		t.Errorf("entry %+v", e)
	}
}

// TestMessageDepthCapped checks the message is encoded as LiteLLM's safe_dumps(payload): a value
// more than 100 levels below the payload is "MaxDepthExceeded".
func TestMessageDepthCapped(t *testing.T) {
	srv := &intake{}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	setEnv(t, ts.URL)
	l, err := datadog.New(nil, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	p := payload("a", callback.StatusSuccess)
	var v any = 1
	for range 100 { // model_parameters is at depth 1, so the leaf is at 101
		v = map[string]any{"a": v}
	}
	p.ModelParameters = v.(map[string]any)
	_ = l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: p})
	_ = l.Close(t.Context())
	batches, _ := srv.got()
	if !strings.Contains(batches[0][0].Message, `"a":"MaxDepthExceeded"`) {
		t.Errorf("message not capped: %s", batches[0][0].Message[len(batches[0][0].Message)-80:])
	}
}
