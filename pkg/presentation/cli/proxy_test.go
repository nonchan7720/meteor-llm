package cli

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The proxy command end to end: config, auth, forwarding to a provider.
func TestProxyServer(t *testing.T) {
	var upstreamPath, upstreamKey string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamPath, upstreamKey = r.URL.Path, r.Header.Get("X-Api-Key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"hello"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer provider.Close()
	t.Setenv("TEST_ANTHROPIC_KEY", "sk-ant")
	t.Setenv("TEST_MASTER_KEYS", "sk-a,sk-b")
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(`
model_list:
  - model_name: claude
    litellm_params: {model: anthropic/claude-x, api_base: `+provider.URL+`, api_key: os.environ/TEST_ANTHROPIC_KEY}
general_settings:
  master_key: os.environ/TEST_MASTER_KEYS
`), 0o600); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	cfg, err := (&options{configPath: p}).loadConfig(logger)
	if err != nil {
		t.Fatal(err)
	}
	h, cleanup, err := proxyHandler(cfg, logger, provider.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveListener(ctx, logger, ln, h, cleanup) }()

	req, _ := http.NewRequest(http.MethodPost, "http://"+ln.Addr().String()+"/v1/messages",
		strings.NewReader(`{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "sk-b")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "hello") || upstreamPath != "/v1/messages" || upstreamKey != "sk-ant" {
		t.Errorf("%d %s (upstream %s %s)", resp.StatusCode, body, upstreamPath, upstreamKey)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("shutdown: %v", err)
	}
}

func TestProxyRejectsUnsupportedProviders(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte("model_list:\n  - {model_name: a, litellm_params: {model: vertex_ai/gemini}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	cfg, err := (&options{configPath: p}).loadConfig(logger)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := proxyHandler(cfg, logger, http.DefaultTransport); err == nil || !strings.Contains(err.Error(), "vertex_ai/gemini") {
		t.Errorf("err = %v", err)
	}
}
