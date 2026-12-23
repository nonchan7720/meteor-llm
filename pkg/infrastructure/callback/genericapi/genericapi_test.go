package genericapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/genericapi"
)

type request struct {
	header http.Header
	body   string
}

type server struct {
	mu       sync.Mutex
	requests []request
	status   []int // per request; 200 when exhausted
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.requests = append(s.requests, request{header: r.Header.Clone(), body: string(b)})
	code := http.StatusOK
	if len(s.status) > 0 {
		code, s.status = s.status[0], s.status[1:]
	}
	s.mu.Unlock()
	w.WriteHeader(code)
}

func (s *server) got() []request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]request(nil), s.requests...)
}

func newLogger(t *testing.T, s callback.Settings) *genericapi.GenericAPILogger {
	t.Helper()
	l, err := genericapi.New(s, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func event(id string, status callback.Status) *callback.LogEvent {
	return &callback.LogEvent{Payload: &callback.StandardLoggingPayload{ID: id, Status: status}}
}

func ids(t *testing.T, body string) []string {
	t.Helper()
	var ps []callback.StandardLoggingPayload
	if err := json.Unmarshal([]byte(body), &ps); err != nil {
		t.Fatalf("body %q: %v", body, err)
	}
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.ID
	}
	return out
}

func TestJSONArrayAndHeaders(t *testing.T) {
	srv := &server{}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	t.Setenv("GENERIC_LOGGER_HEADERS", "x-env=1, x-over=env")
	l := newLogger(t, callback.Settings{
		"endpoint":               ts.URL,
		"headers":                map[string]any{"x-over": "settings"},
		"generic_logger_headers": map[string]any{"x-global": "g", "x-over": "global"},
	})
	ctx := t.Context()
	if err := l.LogSuccessEvent(ctx, event("a", callback.StatusSuccess)); err != nil {
		t.Fatal(err)
	}
	if err := l.LogFailureEvent(ctx, event("b", callback.StatusFailure)); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(ctx); err != nil {
		t.Fatal(err)
	}
	got := srv.got()
	if len(got) != 1 {
		t.Fatalf("requests: %d", len(got))
	}
	h := got[0].header
	if h.Get("Content-Type") != "application/json" || h.Get("X-Env") != "1" || h.Get("X-Global") != "g" || h.Get("X-Over") != "settings" {
		t.Errorf("headers: %v", h)
	}
	if got := ids(t, got[0].body); strings.Join(got, ",") != "a,b" {
		t.Errorf("ids: %v", got)
	}
}

func TestNDJSONAndEventTypes(t *testing.T) {
	t.Parallel()
	srv := &server{}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	l := newLogger(t, callback.Settings{"endpoint": ts.URL, "log_format": "ndjson", "event_types": []any{"llm_api_success"}})
	ctx := t.Context()
	_ = l.LogSuccessEvent(ctx, event("a", callback.StatusSuccess))
	_ = l.LogFailureEvent(ctx, event("skipped", callback.StatusFailure))
	_ = l.LogSuccessEvent(ctx, event("c", callback.StatusSuccess))
	_ = l.Close(ctx)
	got := srv.got()
	if len(got) != 1 {
		t.Fatalf("requests: %d", len(got))
	}
	lines := strings.Split(got[0].body, "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"id":"a"`) || !strings.Contains(lines[1], `"id":"c"`) {
		t.Errorf("ndjson: %q", got[0].body)
	}
}

func TestSingle(t *testing.T) {
	t.Parallel()
	srv := &server{}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	l := newLogger(t, callback.Settings{"endpoint": ts.URL, "log_format": "single"})
	ctx := t.Context()
	_ = l.LogSuccessEvent(ctx, event("a", callback.StatusSuccess))
	_ = l.LogSuccessEvent(ctx, event("b", callback.StatusSuccess))
	_ = l.Close(ctx)
	got := srv.got()
	if len(got) != 2 {
		t.Fatalf("requests: %d", len(got))
	}
	for _, r := range got {
		if !strings.HasPrefix(r.body, "{") {
			t.Errorf("single body: %q", r.body)
		}
	}
}

func TestRetries(t *testing.T) {
	t.Parallel()
	srv := &server{status: []int{http.StatusBadGateway, http.StatusServiceUnavailable}}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	l := newLogger(t, callback.Settings{"endpoint": ts.URL, "max_retries": "2", "retry_delay": 0.001})
	_ = l.LogSuccessEvent(t.Context(), event("a", callback.StatusSuccess))
	_ = l.Close(t.Context())
	if n := len(srv.got()); n != 3 {
		t.Errorf("attempts: %d, want 3", n)
	}

	// a 4xx is not retried
	srv = &server{status: []int{http.StatusBadRequest}}
	ts2 := httptest.NewServer(srv)
	defer ts2.Close()
	l = newLogger(t, callback.Settings{"endpoint": ts2.URL, "max_retries": 2})
	_ = l.LogSuccessEvent(t.Context(), event("a", callback.StatusSuccess))
	_ = l.Close(t.Context())
	if n := len(srv.got()); n != 1 {
		t.Errorf("attempts on 400: %d, want 1", n)
	}
}

// The endpoint of a webhook holds credentials: only its host is logged.
func TestRetryLogsTheHostOnly(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(&server{status: []int{http.StatusBadGateway}})
	defer ts.Close()
	host := strings.TrimPrefix(ts.URL, "http://")
	var out bytes.Buffer
	l, err := genericapi.New(callback.Settings{"endpoint": "http://user:secret@" + host + "/hooks/secret?token=secret", "max_retries": 1, "retry_delay": 0.001},
		slog.New(slog.NewTextHandler(&out, nil)))
	if err != nil {
		t.Fatal(err)
	}
	_ = l.LogSuccessEvent(t.Context(), event("a", callback.StatusSuccess))
	_ = l.Close(t.Context())
	if !strings.Contains(out.String(), "endpoint=http://"+host+" ") || strings.Contains(out.String(), "secret") {
		t.Errorf("logged: %s", out.String())
	}
}

func TestBatchSizeFlush(t *testing.T) {
	srv := &server{}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	t.Setenv("DEFAULT_BATCH_SIZE", "2")
	l := newLogger(t, callback.Settings{"endpoint": ts.URL})
	defer func() { _ = l.Close(context.Background()) }()
	_ = l.LogSuccessEvent(t.Context(), event("a", callback.StatusSuccess))
	_ = l.LogSuccessEvent(t.Context(), event("b", callback.StatusSuccess))
	deadline := time.Now().Add(5 * time.Second)
	for len(srv.got()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(srv.got()) != 1 {
		t.Fatal("a full batch was not sent")
	}
}

func TestConfigErrors(t *testing.T) {
	t.Setenv("GENERIC_LOGGER_ENDPOINT", "")
	for name, s := range map[string]callback.Settings{
		"no endpoint": {},
		"bad format":  {"endpoint": "http://x", "log_format": "xml"},
		"bad event":   {"endpoint": "http://x", "event_types": []any{"llm_api_other"}},
	} {
		if _, err := genericapi.New(s, slog.Default()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	t.Setenv("GENERIC_LOGGER_ENDPOINT", "http://env")
	l, err := genericapi.New(callback.Settings{}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close(t.Context())
}

// Close gives up at its deadline when the endpoint does not answer.
func TestCloseGivesUpOnAnEndpointThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer ts.Close()
	defer close(release)
	l := newLogger(t, callback.Settings{"endpoint": ts.URL})
	_ = l.LogSuccessEvent(t.Context(), event("a", callback.StatusSuccess))

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	begin := time.Now()
	_ = l.Close(ctx)
	if d := time.Since(begin); d > time.Second {
		t.Errorf("Close took %v", d)
	}
}

// TestDepthCappedAsLiteLLM checks the payload is encoded as LiteLLM's safe_dumps does: a value more
// than 100 levels below what is sent (the batch, or the payload alone) is "MaxDepthExceeded".
func TestDepthCappedAsLiteLLM(t *testing.T) {
	t.Parallel()
	deep := func() *callback.LogEvent {
		var v any = 1
		for range 99 { // model_parameters and 99 levels below it: the leaf is at depth 100 in the payload
			v = map[string]any{"a": v}
		}
		return &callback.LogEvent{Payload: &callback.StandardLoggingPayload{ID: "a", ModelParameters: v.(map[string]any)}}
	}
	for _, tt := range []struct {
		format string
		capped bool
	}{
		{"json_array", true}, // the batch is depth 0, so the leaf is at 101
		{"ndjson", false},
		{"single", false},
	} {
		t.Run(tt.format, func(t *testing.T) {
			srv := &server{}
			ts := httptest.NewServer(srv)
			defer ts.Close()
			l := newLogger(t, callback.Settings{"endpoint": ts.URL, "log_format": tt.format})
			_ = l.LogSuccessEvent(t.Context(), deep())
			_ = l.Close(t.Context())
			got := srv.got()
			if len(got) != 1 {
				t.Fatalf("requests: %d", len(got))
			}
			if capped := strings.Contains(got[0].body, `"a":"MaxDepthExceeded"`); capped != tt.capped {
				t.Errorf("capped = %v, want %v", capped, tt.capped)
			}
		})
	}
}
