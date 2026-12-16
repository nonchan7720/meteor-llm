package cli

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
)

func TestGuardrailServeNeedsConfig(t *testing.T) {
	t.Setenv(config.EnvConfigPath, "")
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"guardrail", "serve"})
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--config") {
		t.Errorf("err = %v", err)
	}
}

func TestGuardrailServer(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(`
general_settings: {master_key: sk-1}
guardrails:
  - guardrail_name: b
    litellm_params: {guardrail: bedrock, mode: pre_call, guardrailIdentifier: id, guardrailVersion: "1", aws_region_name: us-east-1, aws_access_key_id: a, aws_secret_access_key: s}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	cfg, err := (&options{configPath: p}).loadConfig(logger)
	if err != nil {
		t.Fatal(err)
	}
	h, cleanup, err := guardrailHandler(t.Context(), cfg, logger)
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

	req, _ := http.NewRequest(http.MethodPost, "http://"+ln.Addr().String()+"/guardrails/apply_guardrail",
		bytes.NewBufferString(`{"guardrail_name":"missing","text":"x"}`))
	req.Header.Set("Authorization", "Bearer sk-1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status %d", resp.StatusCode)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("shutdown: %v", err)
	}
}
