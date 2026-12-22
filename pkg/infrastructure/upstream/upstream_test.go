package upstream_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/upstream"
)

type seen struct {
	method, path, query, body string
	header                    http.Header
}

func server(t *testing.T, status int, reply string) (*httptest.Server, *seen) {
	t.Helper()
	s := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*s = seen{r.Method, r.URL.Path, r.URL.RawQuery, string(b), r.Header.Clone()}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "req-1")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv, s
}

func TestSendOpenAI(t *testing.T) {
	t.Parallel()
	srv, s := server(t, 200, `{"id":"resp_1"}`)
	g := upstream.New(srv.Client())
	resp, err := g.Send(context.Background(), llm.UpstreamRequest{
		Deployment: llm.Deployment{Provider: llm.ProviderOpenAI, APIBase: srv.URL + "/v1/", APIKey: "sk-up", ExtraHeaders: map[string]string{"X-Team": "a"}},
		Method:     http.MethodPost, Path: "/responses", Query: "a=1", Body: []byte(`{"model":"gpt-4o"}`),
		Header: http.Header{"Openai-Beta": {"x"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != `{"id":"resp_1"}` || resp.Header.Get("X-Request-Id") != "req-1" {
		t.Errorf("response %d %s %v", resp.StatusCode, body, resp.Header)
	}
	if s.method != "POST" || s.path != "/v1/responses" || s.query != "a=1" || s.body != `{"model":"gpt-4o"}` {
		t.Errorf("request %+v", s)
	}
	if s.header.Get("Authorization") != "Bearer sk-up" || s.header.Get("Content-Type") != "application/json" ||
		s.header.Get("X-Team") != "a" || s.header.Get("Openai-Beta") != "x" {
		t.Errorf("headers %v", s.header)
	}
}

func TestSendAnthropic(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"", "/v1", "/v1/messages"} {
		srv, s := server(t, 200, `{}`)
		g := upstream.New(srv.Client())
		resp, err := g.Send(context.Background(), llm.UpstreamRequest{
			Deployment: llm.Deployment{Provider: llm.ProviderAnthropic, APIBase: srv.URL + base, APIKey: "sk-ant"},
			Method:     http.MethodPost, Path: "/v1/messages", Body: []byte(`{}`),
			Header: http.Header{"Anthropic-Beta": {"b1"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if s.path != "/v1/messages" || s.header.Get("X-Api-Key") != "sk-ant" || s.header.Get("Anthropic-Version") != "2023-06-01" ||
			s.header.Get("Anthropic-Beta") != "b1" || s.header.Get("Authorization") != "" {
			t.Errorf("base %q: %+v", base, s)
		}
	}
	srv, s := server(t, 200, `{}`)
	resp, err := upstream.New(srv.Client()).Send(context.Background(), llm.UpstreamRequest{
		Deployment: llm.Deployment{Provider: llm.ProviderAnthropic, APIBase: srv.URL},
		Method:     http.MethodPost, Path: "/v1/messages", Header: http.Header{"Anthropic-Version": {"2024-01-01"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if s.header.Get("Anthropic-Version") != "2024-01-01" || s.header.Get("X-Api-Key") != "" {
		t.Errorf("headers %v", s.header)
	}
}

// A TypeSafe api_base may end with /v1 or not: both reach /v1/systemone (get_complete_url), with
// the key as a bearer token. The deployment's extra_headers are the call's to send (the request
// carries them, or the body's in their place), not the gateway's.
func TestSendTypeSafe(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"", "/", "/v1", "/v1/"} {
		srv, s := server(t, 200, `{}`)
		resp, err := upstream.New(srv.Client()).Send(context.Background(), llm.UpstreamRequest{
			Deployment: llm.Deployment{Provider: llm.ProviderTypeSafe, APIBase: srv.URL + base, APIKey: "ts-key",
				ExtraHeaders: map[string]string{"typesafe-danger-zone-images": "true"}},
			Method: http.MethodPost, Path: "/v1/systemone", Body: []byte(`{}`),
			Header: http.Header{"X-Custom": {"1"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if s.path != "/v1/systemone" || s.header.Get("Authorization") != "Bearer ts-key" ||
			s.header.Get("Typesafe-Danger-Zone-Images") != "" || s.header.Get("X-Custom") != "1" ||
			s.header.Get("Content-Type") != "application/json" {
			t.Errorf("base %q: %+v", base, s)
		}
	}
	if got := upstream.URL(llm.Deployment{Provider: llm.ProviderTypeSafe}, "/v1/systemone", ""); got != "https://api.typesafe.ai/v1/systemone" {
		t.Errorf("default base: %s", got)
	}
}

func TestErrorStatusIsAResponse(t *testing.T) {
	t.Parallel()
	srv, _ := server(t, 429, `{"error":{"message":"slow down"}}`)
	resp, err := upstream.New(srv.Client()).Send(context.Background(), llm.UpstreamRequest{
		Deployment: llm.Deployment{Provider: llm.ProviderOpenAI, APIBase: srv.URL}, Method: "GET", Path: "/responses/x",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 429 {
		t.Errorf("status %d", resp.StatusCode)
	}
}

func TestTimeout(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()
	_, err := upstream.New(srv.Client()).Send(context.Background(), llm.UpstreamRequest{
		Deployment: llm.Deployment{Provider: llm.ProviderOpenAI, APIBase: srv.URL, Timeout: 50 * time.Millisecond},
		Method:     "POST", Path: "/responses",
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
}

func TestDefaultBases(t *testing.T) {
	t.Parallel()
	if got := upstream.URL(llm.Deployment{Provider: llm.ProviderOpenAI}, "/responses", ""); got != "https://api.openai.com/v1/responses" {
		t.Errorf("openai: %s", got)
	}
	if got := upstream.URL(llm.Deployment{Provider: llm.ProviderAnthropic}, "/v1/messages", "x=1"); got != "https://api.anthropic.com/v1/messages?x=1" {
		t.Errorf("anthropic: %s", got)
	}
	if !strings.HasPrefix(upstream.URL(llm.Deployment{Provider: llm.ProviderAnthropic, APIBase: "http://h/v1/messages/"}, "/v1/messages/count_tokens", ""), "http://h/v1/messages/count_tokens") {
		t.Error("anthropic base with the messages path")
	}
}

// trickle answers with chunks of a stream, each after pause; with drop set, it then closes the
// connection without the stream's last chunk. In a synctest bubble it takes the bubble's time, so
// that a timeout does not depend on the machine's speed.
func trickle(t *testing.T, chunks []string, pause time.Duration, drop bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		for _, c := range chunks {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(pause):
			}
			_, _ = io.WriteString(w, c)
			w.(http.Flusher).Flush()
		}
		if drop {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestTimeoutPerRead: as LiteLLM's transport (aiohttp's sock_read), the timeout bounds each read of
// the body, not the whole call.
func TestTimeoutPerRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv := trickle(t, []string{"data: 1\n\n", "data: 2\n\n", "data: 3\n\n", "data: 4\n\n"}, 40*time.Millisecond, false)
		resp, err := upstream.New(srv.Client()).Send(context.Background(), llm.UpstreamRequest{
			Deployment: llm.Deployment{Provider: llm.ProviderOpenAI, APIBase: srv.URL, Timeout: 100 * time.Millisecond},
			Method:     "POST", Path: "/responses", Stream: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		if err != nil || strings.Count(string(b), "data:") != 4 {
			t.Errorf("read %q, %v", b, err)
		}
	})
}

// TestStreamTimeout: a stream's reads are bounded by stream_timeout when it is set.
func TestStreamTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv := trickle(t, []string{"data: 1\n\n", "data: 2\n\n"}, 80*time.Millisecond, false)
		resp, err := upstream.New(srv.Client()).Send(context.Background(), llm.UpstreamRequest{
			Deployment: llm.Deployment{Provider: llm.ProviderAnthropic, APIBase: srv.URL, Timeout: time.Second, StreamTimeout: 30 * time.Millisecond},
			Method:     "POST", Path: "/v1/messages", Stream: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		_, err = io.ReadAll(resp.Body)
		var re *llm.ReadError
		if !errors.As(err, &re) || re.Kind != llm.ReadTimeout || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want a read timeout", err)
		}
	})
}

// TestReadFailure: a body cut short fails with an llm.ReadError saying so.
func TestReadFailure(t *testing.T) {
	t.Parallel()
	srv := trickle(t, []string{"data: 1\n\n"}, 0, true)
	resp, err := upstream.New(srv.Client()).Send(context.Background(), llm.UpstreamRequest{
		Deployment: llm.Deployment{Provider: llm.ProviderOpenAI, APIBase: srv.URL},
		Method:     "POST", Path: "/responses", Stream: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	var re *llm.ReadError
	if !errors.As(err, &re) || re.Kind != llm.ReadIncomplete {
		t.Errorf("read %q, err = %#v, want an incomplete body", b, err)
	}
	if string(b) != "data: 1\n\n" {
		t.Errorf("read %q", b)
	}
}

// The organization goes with OpenAI's Chat Completions alone, as LiteLLM's client sends it.
func TestSendOrganization(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]string{llm.OpenAIChatPath: "org", "/responses": ""} {
		srv, s := server(t, 200, `{}`)
		resp, err := upstream.New(srv.Client()).Send(context.Background(), llm.UpstreamRequest{
			Deployment: llm.Deployment{Provider: llm.ProviderOpenAI, APIBase: srv.URL, APIKey: "k", Organization: "org"},
			Method:     http.MethodPost, Path: path, Body: []byte(`{}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if got := s.header.Get("OpenAI-Organization"); got != want {
			t.Errorf("%s: organization %q, want %q", path, got, want)
		}
	}
}

// A provider's redirect to another host takes none of the call's credentials there.
func TestRedirectElsewhere(t *testing.T) {
	t.Parallel()
	other, s := server(t, 200, `{}`)
	from := httptest.NewServer(http.RedirectHandler(other.URL+"/v1/messages", http.StatusTemporaryRedirect))
	t.Cleanup(from.Close)
	resp, err := upstream.New(from.Client()).Send(t.Context(), llm.UpstreamRequest{
		Deployment: llm.Deployment{Provider: llm.ProviderAnthropic, APIBase: from.URL, APIKey: "sk-up", ExtraHeaders: map[string]string{"X-Team": "a"}},
		Method:     http.MethodPost, Path: "/v1/messages", Body: []byte(`{"model":"m"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if s.body != `{"model":"m"}` || s.header.Get("X-Api-Key") != "" || s.header.Get("X-Team") != "" || s.header.Get("Content-Type") != "application/json" {
		t.Errorf("redirected %s with %v", s.body, s.header)
	}
}
