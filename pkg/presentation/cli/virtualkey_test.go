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
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore"
)

// A virtual key in the database authenticates, and the log names who called with it.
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
	store, err := keystore.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(t.Context(), apikey.Key{Token: apikey.Hash("sk-virtual"), KeyAlias: "ci-bot", UserID: "alice"}); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()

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
	call := func(key string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+key)
		h.ServeHTTP(w, r)
		return w.Code
	}
	if code := call("sk-unknown"); code != http.StatusUnauthorized {
		t.Errorf("unknown key: %d", code)
	}
	if code := call("sk-virtual"); code != http.StatusOK {
		t.Errorf("virtual key: %d", code)
	}
	if err := cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	var payloads []map[string]any
	if err := json.Unmarshal(<-logs, &payloads); err != nil || len(payloads) != 1 {
		t.Fatalf("logged %v: %v", payloads, err)
	}
	meta, _ := payloads[0]["metadata"].(map[string]any)
	if meta["user_api_key_alias"] != "ci-bot" || meta["user_api_key_user_id"] != "alice" || meta["user_api_key_hash"] != apikey.Hash("sk-virtual") {
		t.Errorf("metadata %v", meta)
	}
}
