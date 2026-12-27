package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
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

// The texts of a tool call that is refused, as its mask cannot be written back, are nowhere: not in what the client
// gets, the log row or the server's own log. The conversation of the row (messages, response) has the call, with the word
// masked.
func TestRefusedToolCallIsNowhere(t *testing.T) {
	const word, rest = "Zoe-7f3a", "the rest of the call"
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := `{"index":0,"id":"c1","type":"function","function":{"name":"f","arguments":"{\"to\":\"` + word + `\",\"text\":\"` + rest + `\"}"}}`
		if b, _ := io.ReadAll(r.Body); bytes.Contains(b, []byte(`"stream":true`)) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"id":"x","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[`+call+`]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","created":1,"model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[`+call+`]},"finish_reason":"tool_calls"}]}`)
	}))
	defer provider.Close()
	bedrock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Content []struct{ Text struct{ Text string } }
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		outputs := []map[string]string{}
		for _, c := range in.Content {
			outputs = append(outputs, map[string]string{"text": strings.ReplaceAll(c.Text.Text, word, "{NAME}")})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"action": "GUARDRAIL_INTERVENED", "outputs": outputs, "assessments": []any{map[string]any{
			"sensitiveInformationPolicy": map[string]any{"piiEntities": []any{map[string]string{"match": word, "type": "NAME", "action": "ANONYMIZED"}}}}}})
	}))
	defer bedrock.Close()
	rows := make(chan []byte, 20)
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rows <- b
	}))
	defer collector.Close()
	guard := func(name, mode string) string {
		return `
  - guardrail_name: ` + name + `
    litellm_params: {guardrail: bedrock, mode: ` + mode + `, guardrailIdentifier: id, guardrailVersion: "1", scan_tool_calls_as_text: true, aws_region_name: us-east-1,
      aws_access_key_id: a, aws_secret_access_key: s, aws_bedrock_runtime_endpoint: "` + bedrock.URL + `"}`
	}
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(`
model_list:
  - {model_name: gpt, litellm_params: {model: openai/gpt-4o, api_base: "`+provider.URL+`", api_key: k}}
general_settings: {master_key: sk-1}
litellm_settings: {callbacks: [audit]}
callback_settings:
  audit: {callback_type: generic_api, endpoint: "`+collector.URL+`", headers: {}}
guardrails:`+guard("pre", "pre_call")+guard("post", "post_call")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var own bytes.Buffer
	logger, before := slog.New(slog.NewJSONHandler(&own, &slog.HandlerOptions{Level: slog.LevelDebug})), slog.Default()
	slog.SetDefault(logger)
	defer slog.SetDefault(before)
	cfg, err := (&options{configPath: p}).loadConfig(logger)
	if err != nil {
		t.Fatal(err)
	}
	h, cleanup, err := proxyHandler(t.Context(), cfg, logger, provider.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(body string) string {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer sk-1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Body.String()
	}
	said := []string{
		ask(`{"model":"gpt","guardrails":["post"],"messages":[{"role":"user","content":"hi"}]}`),
		ask(`{"model":"gpt","guardrails":["post"],"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		ask(`{"model":"gpt","guardrails":["pre"],"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{\"` + word + `\":\"` + rest + `\"}"}}]},{"role":"tool","tool_call_id":"c1","content":"r"}]}`),
	}
	if err := cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	told := append(said, own.String())
	for _, body := range said {
		if !strings.Contains(body, "[blocked by guardrail]") {
			t.Errorf("the client got %s", body)
		}
	}
	close(rows)
	logged := 0
	for b := range rows {
		var payloads []map[string]any
		if err := json.Unmarshal(b, &payloads); err != nil {
			t.Fatal(err)
		}
		for _, row := range payloads {
			logged++
			for _, field := range []string{"messages", "response"} {
				if text, _ := json.Marshal(row[field]); strings.Contains(string(text), word) {
					t.Errorf("%s: %s", field, text)
				}
				delete(row, field)
			}
			b, _ := json.Marshal(row)
			if !bytes.Contains(b, []byte(`"[blocked by guardrail]"`)) {
				t.Errorf("logged %s", b)
			}
			told = append(told, string(b))
		}
	}
	if logged != len(said) {
		t.Errorf("%d rows", logged)
	}
	for _, text := range told {
		if strings.Contains(text, word) || strings.Contains(text, rest) || strings.Contains(text, "{NAME}") {
			t.Errorf("the call is told in %s", text)
		}
	}
}
