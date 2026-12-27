package upstream_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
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

// TestSendGzip: a compressed answer is read decompressed, and Provider keeps the headers it came with.
func TestSendGzip(t *testing.T) {
	t.Parallel()
	var compressed bytes.Buffer
	z := gzip.NewWriter(&compressed)
	_, _ = io.WriteString(z, `{"id":"resp_1"}`)
	_ = z.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Accept-Encoding"); got != "gzip" {
			t.Errorf("Accept-Encoding %q", got)
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(compressed.Len()))
		_, _ = w.Write(compressed.Bytes())
	}))
	t.Cleanup(srv.Close)
	resp, err := upstream.New(srv.Client()).Send(t.Context(), llm.UpstreamRequest{
		Deployment: llm.Deployment{Provider: llm.ProviderOpenAI, APIBase: srv.URL}, Method: http.MethodGet, Path: "/responses/resp_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || string(body) != `{"id":"resp_1"}` {
		t.Errorf("body %q, %v", body, err)
	}
	if resp.Header.Get("Content-Encoding") != "" || resp.Header.Get("Content-Length") != "" {
		t.Errorf("the headers still describe the compressed body: %v", resp.Header)
	}
	if p := resp.ProviderHeader(); p.Get("Content-Encoding") != "gzip" || p.Get("Content-Length") != strconv.Itoa(compressed.Len()) {
		t.Errorf("provider headers %v", p)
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

// TestBedrockURL: the URL called is known of every answer, an error's and a stream's included, and of a
// call Bedrock did not answer: as LiteLLM writes it, with InvokeModel's model id as it is and Converse's
// escaped.
func TestBedrockURL(t *testing.T) {
	t.Parallel()
	const claude, nova = "anthropic.claude-3-haiku-20240307-v1:0", "amazon.nova-lite-v1:0"
	const arn = "arn:aws:bedrock:us-east-1:123456789012:inference-profile/" + claude
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"message":"no"}`)
	}))
	defer srv.Close()
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, `{"a":`)
	}))
	defer broken.Close()
	closed := httptest.NewServer(nil)
	closed.Close()
	for _, tt := range []struct {
		model, path string
		stream      bool
		want        string
	}{
		{claude, "/v1/messages", false, "/model/" + claude + "/invoke"},
		{claude, "/v1/messages", true, "/model/" + claude + "/invoke-with-response-stream"},
		{arn, "/v1/messages", false, "/model/arn%3Aaws%3Abedrock%3Aus-east-1%3A123456789012%3Ainference-profile%2Fanthropic.claude-3-haiku-20240307-v1%3A0/invoke"},
		{nova, llm.BedrockConversePath, false, "/model/amazon.nova-lite-v1%3A0/converse"},
		{nova, llm.BedrockConversePath, true, "/model/amazon.nova-lite-v1%3A0/converse-stream"},
	} {
		send := func(base string) (*llm.UpstreamResponse, error) {
			body := fmt.Sprintf(`{"max_tokens":10,"stream":%t,"messages":[]}`, tt.stream)
			return upstream.New(srv.Client()).Send(t.Context(), llm.UpstreamRequest{Deployment: bedrockDeployment(base, tt.model),
				Method: http.MethodPost, Path: tt.path, Body: []byte(body), Stream: tt.stream})
		}
		resp, err := send(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.URL != srv.URL+tt.want {
			t.Errorf("%s %t: refused at %s, want %s", tt.model, tt.stream, resp.URL, srv.URL+tt.want)
		}
		_, err = send(closed.URL)
		if se, ok := errors.AsType[*llm.SendError](err); !ok || se.URL != closed.URL+tt.want {
			t.Errorf("%s %t: %#v, want the URL %s", tt.model, tt.stream, err, closed.URL+tt.want)
		}
		if tt.path == llm.BedrockConversePath || tt.stream {
			continue // read by the caller
		}
		_, err = send(broken.URL)
		if se, ok := errors.AsType[*llm.SendError](err); !ok || se.URL != broken.URL+tt.want {
			t.Errorf("%s: broken off: %#v, want the URL %s", tt.model, err, broken.URL+tt.want)
		}
		if _, ok := errors.AsType[*llm.ReadError](err); !ok {
			t.Errorf("%s: %#v is no failure of reading", tt.model, err)
		}
	}
}

// An endpoint that cannot be called is named without its credentials.
func TestSendErrorHidesCredentials(t *testing.T) {
	t.Parallel()
	g := upstream.New(http.DefaultClient)
	for _, d := range []llm.Deployment{
		{Provider: llm.ProviderOpenAI},
		{Provider: llm.ProviderAzure, APIKey: "k"},
		{Provider: llm.ProviderAnthropic},
		{Provider: llm.ProviderBedrock, UpstreamModel: "converse/amazon.nova-lite-v1:0"},
		{Provider: llm.ProviderBedrock, UpstreamModel: "anthropic.claude-3-haiku-20240307-v1:0"},
	} {
		d.AWS = llm.AWS{Region: "us-east-1", AccessKeyID: "id", SecretAccessKey: "key"}
		path, body := "/responses", `{"model":"m","input":"hi"}`
		if d.Provider == llm.ProviderAnthropic || d.Provider == llm.ProviderBedrock {
			path, body = "/v1/messages", `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`
		}
		if strings.HasPrefix(d.UpstreamModel, "converse/") {
			path, body = llm.BedrockConversePath, `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`
		}
		for _, host := range []string{"a b", "127.0.0.1:1x", "127.0.0.1:1", "%ZZ"} {
			for _, password := range []string{"hunter2", "hunter2/x", "hunter2%ZZ"} {
				d.APIBase = "http://user:" + password + "@" + host
				_, err := g.Send(t.Context(), llm.UpstreamRequest{Deployment: d, Method: http.MethodPost, Path: path, Body: []byte(body)})
				if err == nil || strings.Contains(err.Error(), "hunter2") {
					t.Errorf("%s %s at %s: %v", d.Provider, d.UpstreamModel, d.APIBase, err)
				}
				if se, ok := errors.AsType[*llm.SendError](err); ok && strings.Contains(se.Err.Error(), "hunter2") {
					t.Errorf("%s %s at %s, sent: %v", d.Provider, d.UpstreamModel, d.APIBase, se.Err)
				}
			}
		}
	}
}
