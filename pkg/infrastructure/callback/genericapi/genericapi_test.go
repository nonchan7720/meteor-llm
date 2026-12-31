package genericapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

// A redirect is followed as LiteLLM follows it; the configured headers stay with the host they are for.
func TestRedirect(t *testing.T) {
	t.Parallel()
	for code, method := range map[int]string{
		http.StatusMovedPermanently: http.MethodGet, http.StatusFound: http.MethodGet, http.StatusSeeOther: http.MethodGet,
		http.StatusTemporaryRedirect: http.MethodPost, http.StatusPermanentRedirect: http.MethodPost,
	} {
		for _, elsewhere := range []bool{true, false} {
			t.Run(fmt.Sprintf("%d elsewhere=%t", code, elsewhere), func(t *testing.T) {
				t.Parallel()
				final := &server{}
				var methods []string
				record := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					methods = append(methods, r.Method)
					final.ServeHTTP(w, r)
				})
				other := httptest.NewServer(record)
				defer other.Close()
				to := ""
				if elsewhere {
					to = other.URL
				}
				mux := http.NewServeMux()
				mux.Handle("/old", http.RedirectHandler(to+"/new", code))
				mux.Handle("/new", record)
				from := httptest.NewServer(mux)
				defer from.Close()
				l := newLogger(t, callback.Settings{
					"endpoint": from.URL + "/old?token=in-url",
					"headers":  map[string]any{"Authorization": "Bearer t", "X-Api-Key": "k", "X-Team": "a"},
				})
				_ = l.LogSuccessEvent(t.Context(), event("1", callback.StatusSuccess))
				_ = l.Close(t.Context())
				got := final.got()
				if len(got) != 1 || methods[0] != method {
					t.Fatalf("requests %d by %v, want one %s", len(got), methods, method)
				}
				if method == http.MethodPost && (len(ids(t, got[0].body)) != 1 || got[0].header.Get("Content-Type") != "application/json") {
					t.Errorf("body %q as %q", got[0].body, got[0].header.Get("Content-Type"))
				}
				for _, k := range []string{"Authorization", "X-Api-Key", "X-Team"} {
					if sent := got[0].header.Get(k) != ""; sent == elsewhere {
						t.Errorf("%s sent: %t", k, sent)
					}
				}
				if elsewhere && got[0].header.Get("Referer") != "" {
					t.Errorf("the endpoint is quoted: %s", got[0].header.Get("Referer"))
				}
			})
		}
	}
}

// The log never quotes a credential of the endpoint: not where it names the endpoint on a retry, nor in an
// error, also of the host a redirect leads to, nor one that an answer repeats.
func TestCredentialsInTheLog(t *testing.T) {
	t.Parallel()
	closed := httptest.NewServer(nil)
	closed.Close()
	answers := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loop":
			w.Header().Set("Location", "/loop?sig=other-signature")
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		case "/cut":
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "no key "+r.Header.Get("X-Custom")[:8])
			return
		case "/redirect":
			http.Redirect(w, r, closed.URL+"/there?sig=other-signature", http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{"url": r.URL.String(), "headers": r.Header})
	}))
	t.Cleanup(answers.Close) // after the parallel subtests
	for name, c := range map[string]struct{ base, format, want string }{
		"an answer":     {answers.URL + "/logs", genericapi.FormatJSONArray, "status 500: {"},
		"one by one":    {answers.URL + "/logs", genericapi.FormatSingle, "status 500: {"},
		"a redirect":    {answers.URL + "/redirect", genericapi.FormatJSONArray, closed.URL + "/there?sig=REDACTED"},
		"a loop":        {answers.URL + "/loop", genericapi.FormatJSONArray, `\"/loop?sig=REDACTED\": stopped after 10 redirects`},
		"a cut answer":  {answers.URL + "/cut", genericapi.FormatJSONArray, `status 500: no key "`},
		"no connection": {closed.URL + "/logs", genericapi.FormatNDJSON, "REDACTED@" + strings.TrimPrefix(closed.URL, "http://") + "/logs?token=REDACTED"},
		"no URL":        {"http://a:b:c/logs", genericapi.FormatJSONArray, "not a valid URL"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var log bytes.Buffer
			l, err := genericapi.New(callback.Settings{
				"endpoint":   strings.Replace(c.base, "://", "://url-user:url-pass@", 1) + "?token=url-token%26&url-bare",
				"headers":    map[string]any{"Authorization": "Bearer header-token", "X-Custom": "header-value"},
				"log_format": c.format, "max_retries": 1,
			}, slog.New(slog.NewJSONHandler(&log, nil)))
			if err != nil {
				t.Fatal(err)
			}
			_ = l.LogSuccessEvent(t.Context(), event("1", callback.StatusSuccess))
			_ = l.Close(t.Context())
			got := log.String()
			for _, secret := range []string{"url-user", "url-pass", "url-token", "url-bare", "header-token", "header-value", "header-v", "other-signature"} {
				if strings.Contains(got, secret) {
					t.Errorf("%s in %s", secret, got)
				}
			}
			if !strings.Contains(got, "retrying") || !strings.Contains(got, "failed") || !strings.Contains(got, c.want) {
				t.Errorf("log %s, want %s", got, c.want)
			}
		})
	}
}
