package cli

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
)

// The master key makes a virtual key, the key calls the model and the log names who called with it,
// and a deleted key no longer authenticates.
func TestProxyVirtualKey(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"hello"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer provider.Close()
	logs := make(chan []byte, 10)
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		logs <- b
	}))
	defer collector.Close()

	dir := t.TempDir()
	db := "sqlite://" + filepath.Join(dir, "keys.db")

	p := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(p, []byte(`
model_list:
  - model_name: claude
    litellm_params: {model: anthropic/claude-x, api_base: `+provider.URL+`, api_key: sk-ant}
general_settings:
  master_key: sk-master
  database_url: `+db+`
litellm_settings:
  callbacks: [audit]
callback_settings:
  audit: {callback_type: generic_api, endpoint: `+collector.URL+`, headers: {}}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	cfg, err := (&options{configPath: p}).loadConfig(logger)
	if err != nil {
		t.Fatal(err)
	}
	h, cleanup, err := proxyHandler(t.Context(), cfg, logger, provider.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	send := func(key, path, body string) (int, map[string]any) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		h.ServeHTTP(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	call := func(key string) int {
		code, _ := send(key, "/v1/messages", `{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`)
		return code
	}
	code, generated := send("sk-master", "/key/generate", `{"key_alias":"ci-bot","user_id":"alice","duration":"1h"}`)
	key, _ := generated["key"].(string)
	if code != http.StatusOK || key == "" {
		t.Fatalf("generate: %d %v", code, generated)
	}
	if code := call("sk-unknown"); code != http.StatusUnauthorized {
		t.Errorf("unknown key: %d", code)
	}
	if code := call(key); code != http.StatusOK {
		t.Errorf("virtual key: %d", code)
	}
	if code, out := send("sk-master", "/key/delete", `{"keys":["`+key+`"]}`); code != http.StatusOK {
		t.Errorf("delete: %d %v", code, out)
	}
	if code := call(key); code != http.StatusUnauthorized {
		t.Errorf("deleted key: %d", code)
	}
	if err := cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	var payloads []map[string]any
	if err := json.Unmarshal(<-logs, &payloads); err != nil || len(payloads) < 1 {
		t.Fatalf("logged %v: %v", payloads, err)
	}
	// the refused calls are logged as failures of their keys; the call of the virtual key succeeded
	var meta map[string]any
	statuses := map[any]int{}
	for _, p := range payloads {
		statuses[p["status"]]++
		if p["status"] == "success" {
			meta, _ = p["metadata"].(map[string]any)
		}
	}
	if statuses["success"] != 1 || statuses["failure"] != 2 {
		t.Errorf("statuses %v", statuses)
	}
	if meta["user_api_key_alias"] != "ci-bot" || meta["user_api_key_user_id"] != "alice" || meta["user_api_key_hash"] != apikey.Hash(key) {
		t.Errorf("metadata %v", meta)
	}
}
