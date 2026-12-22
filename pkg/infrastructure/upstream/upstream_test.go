package upstream_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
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

// An endpoint the client chose gets none of the credentials the environment gives the proxy, whatever
// the client leaves out of its own.
func TestClientEndpointGetsNothingOfTheEnvironment(t *testing.T) {
	for name, value := range map[string]string{
		"AWS_BEARER_TOKEN_BEDROCK": "ENV-bearer", "AWS_ACCESS_KEY_ID": "ENVID", "AWS_SECRET_ACCESS_KEY": "ENV-secret", "AWS_SESSION_TOKEN": "ENV-session",
		"OPENAI_API_KEY": "ENV-openai", "ANTHROPIC_API_KEY": "ENV-anthropic", "TYPESAFE_API_KEY": "ENV-typesafe",
		"AZURE_OPENAI_API_KEY": "ENV-azure", "AZURE_API_KEY": "ENV-azure", "AZURE_AD_TOKEN": "ENV-ad", "AZURE_TENANT_ID": "ENV-tenant",
		"AZURE_CLIENT_ID": "ENV-client", "AZURE_CLIENT_SECRET": "ENV-client-secret",
	} {
		t.Setenv(name, value)
	}
	cfg, err := config.Parse([]byte(`
litellm_settings: {enable_azure_ad_token_refresh: true}
model_list:
  - {model_name: openai, litellm_params: {model: openai/m, organization: ENV-org, extra_headers: {X-Key: ENV-header}}}
  - {model_name: anthropic, litellm_params: {model: anthropic/m}}
  - {model_name: azure, litellm_params: {model: azure/m, api_base: "https://az"}}
  - {model_name: typesafe, litellm_params: {model: typesafe/m}}
  - {model_name: bedrock, litellm_params: {model: bedrock/anthropic.claude-3-haiku-20240307-v1:0, aws_role_name: ENV-role, aws_profile_name: ENV-profile}}
`))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string][]string{"openai": {llm.OpenAIChatPath, "/responses"}, "anthropic": {"/v1/messages"}, "azure": {llm.AzureChatPath, "/responses"},
		"typesafe": {"/v1/systemone"}, "bedrock": {"/v1/messages", llm.BedrockConversePath}}
	types := map[string]hook.CallType{llm.OpenAIChatPath: hook.CallTypeCompletion, "/responses": hook.CallTypeResponses, "/v1/messages": hook.CallTypeAnthropicMessages,
		llm.BedrockConversePath: hook.CallTypeCompletion}
	for name, own := range map[string]map[string]any{
		"none":         {},
		"key":          {"api_key": "own-key"},
		"header":       {"extra_headers": map[string]any{"Authorization": "Bearer own-key"}},
		"other header": {"headers": map[string]any{"api-key": "own-key"}},
		"AWS keys":     {"aws_access_key_id": "OWNID", "aws_secret_access_key": "own-secret"},
		"half of them": {"aws_access_key_id": "OWNID"},
		"profile":      {"api_key": "own-key", "aws_profile_name": "default"},
		"blank key":    {"api_key": " ", "headers": map[string]any{"Authorization": "Bearer own-key"}},
	} {
		for _, d := range ds {
			for _, path := range paths[d.ModelName] {
				for _, stream := range []string{`false`, `true`} {
					s := &seen{}
					srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						*s = seen{method: r.Method, header: r.Header.Clone()}
						_, _ = io.WriteString(w, `{}`)
					}))
					params := map[string]any{"api_base": srv.URL}
					maps.Copy(params, own)
					at, over, err := d.ForCall(types[path], llm.CallSource{Params: params, Group: []llm.Deployment{d}, Client: true})
					if err == nil {
						at, err = at.With(types[path], over)
					}
					if err == nil {
						var resp *llm.UpstreamResponse
						if resp, err = upstream.New(srv.Client()).Send(t.Context(), llm.UpstreamRequest{Deployment: at, Method: http.MethodPost, Path: path,
							Body: []byte(`{"max_tokens":1,"messages":[{"role":"user","content":"x"}],"stream":` + stream + `}`)}); err == nil {
							_ = resp.Body.Close()
						}
					}
					srv.Close()
					signed := d.ModelName == "bedrock" && (name == "AWS keys" || name == "key" || name == "profile")
					keyed := d.ModelName != "bedrock" && slices.Contains([]string{"key", "profile"}, name) ||
						// a header of the client's own is enough for these alone
						slices.Contains([]string{"header", "blank key", "other header"}, name) && (path == "/responses" || path == "/v1/systemone" ||
							d.ModelName == "anthropic" && name != "other header")
					if got := s.method != ""; got != (signed || keyed) {
						t.Errorf("%s%s with %s: sent %t (%v)", d.ModelName, path, name, got, err)
					}
					if all := fmt.Sprint(s.header, err); strings.Contains(all, "ENV") || name == "AWS keys" && signed && !strings.Contains(all, "Credential=OWNID/") {
						t.Errorf("%s%s with %s: %s", d.ModelName, path, name, all)
					}
				}
			}
		}
	}
}

// The error of an endpoint that is no URL quotes none of it: what of it is a password, nothing says.
func TestInvalidEndpointIsNotQuoted(t *testing.T) {
	t.Parallel()
	for provider, path := range map[llm.Provider]string{llm.ProviderOpenAI: llm.OpenAIChatPath, llm.ProviderAnthropic: "/v1/messages", llm.ProviderTypeSafe: "/v1/systemone",
		llm.ProviderAzure: "/responses", llm.ProviderBedrock: "/v1/messages"} {
		for _, base := range []string{"https://user:SEC/RET@host/v1", "https://user:SECRET%zz@host/v1", "https://host:SECRET/v1"} {
			d := llm.Deployment{ID: "dep", Provider: provider, APIBase: base, APIKey: "key", UpstreamModel: "anthropic.claude-3-haiku-20240307-v1:0"}
			d.Azure.ResponsesAPIVersion = "none"
			paths := []string{path}
			switch provider {
			case llm.ProviderAzure:
				paths = append(paths, llm.AzureChatPath)
			case llm.ProviderBedrock:
				paths = append(paths, llm.BedrockConversePath)
			}
			for _, path := range paths {
				_, err := upstream.New(http.DefaultClient).Send(t.Context(), llm.UpstreamRequest{Deployment: d, Method: http.MethodPost, Path: path,
					Body: []byte(`{"max_tokens":1,"messages":[{"role":"user","content":"x"}]}`)})
				if err == nil || strings.Contains(err.Error(), "SEC") || strings.Contains(err.Error(), "RET") || !strings.Contains(err.Error(), "not a valid URL") {
					t.Errorf("%s%s: %v", provider, path, err)
				}
			}
		}
	}
}
