package upstream_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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

func TestErrorStatusIsAResponse(t *testing.T) {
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
