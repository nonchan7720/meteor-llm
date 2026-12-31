package cli

import (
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
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/blockedtext"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/slowkey"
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
	logs := make(chan []byte, 10)
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		logs <- b
	}))
	defer collector.Close()
	t.Setenv("TEST_ANTHROPIC_KEY", "sk-ant")
	t.Setenv("TEST_MASTER_KEYS", "sk-a,sk-b")
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(`
model_list:
  - model_name: claude
    litellm_params: {model: anthropic/claude-x, api_base: `+provider.URL+`, api_key: os.environ/TEST_ANTHROPIC_KEY}
general_settings:
  master_key: os.environ/TEST_MASTER_KEYS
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
	// the generic_api callback flushes on shutdown
	select {
	case b := <-logs:
		var payloads []map[string]any
		if err := json.Unmarshal(b, &payloads); err != nil || len(payloads) != 1 {
			t.Fatalf("logged %s: %v", b, err)
		}
		if p := payloads[0]; p["status"] != "success" || p["model_group"] != "claude" || p["call_type"] != "anthropic_messages" {
			t.Errorf("payload: status %v model_group %v call_type %v", p["status"], p["model_group"], p["call_type"])
		}
	default:
		t.Error("the callback logged nothing")
	}
}

// TestStartWithoutAMasterKey: the server does not start without a master key; permitted to, it says
// so in its log and lets every caller in, though not as the admin.
func TestStartWithoutAMasterKey(t *testing.T) {
	for _, name := range []string{config.EnvMasterKey, config.EnvPermitUnsafeMasterKey} {
		// Setenv puts back what was set before the test; one set to "" is not an unset one
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte("model_list: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	if _, err := (&options{configPath: p}).loadConfig(logger); err == nil || !strings.Contains(err.Error(), "refused to start: no master key is set") {
		t.Fatalf("err = %v", err)
	}
	t.Setenv(config.EnvPermitUnsafeMasterKey, "true")
	cfg, err := (&options{configPath: p}).loadConfig(logger)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "accepts every request without authentication") {
		t.Errorf("logs: %s", logs.String())
	}
	h, cleanup, err := proxyHandler(t.Context(), cfg, logger, http.DefaultTransport)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cleanup(t.Context()) }()
	for path, want := range map[string]int{"GET /v1/models": 200, "POST /key/generate": 401} {
		method, target, _ := strings.Cut(path, " ")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, target, strings.NewReader("{}")))
		if w.Code != want {
			t.Errorf("%s = %d %s, want %d", path, w.Code, w.Body, want)
		}
	}
}

func TestProxyRejectsUnsupportedProviders(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte("model_list:\n  - {model_name: a, litellm_params: {model: vertex_ai/gemini}}\ngeneral_settings: {master_key: sk-1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	cfg, err := (&options{configPath: p}).loadConfig(logger)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := proxyHandler(t.Context(), cfg, logger, http.DefaultTransport); err == nil || !strings.Contains(err.Error(), "vertex_ai/gemini") {
		t.Errorf("err = %v", err)
	}
}

// Proxies with the same LITELLM_SALT_KEY log a client's session under the same id; without one, each has its own secret.
func TestIDSecret(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	id := func(salt string) string {
		t.Helper()
		t.Setenv("LITELLM_SALT_KEY", salt)
		a, err := newApp(t.Context(), &config.Config{}, logger)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.close(t.Context()); err != nil {
			t.Fatal(err)
		}
		return callback.SafeSessionID(&hook.Request{}, "s1")
	}
	own := id("")
	first, second := id("salt a"), id("salt b")
	if again := id("salt a"); own == first || first == second || again != first {
		t.Errorf("%q without a key, %q, %q and %q again", own, first, second, again)
	}
}

// slowRows takes a second for every row.
type slowRows struct{ stored atomic.Int32 }

func (r *slowRows) AddBlockedText(ctx context.Context, _ blockedtext.Row) error {
	select {
	case <-time.After(time.Second):
		r.stored.Add(1)
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// The blocked texts that wait at the end are stored though the callbacks took all the time there was.
func TestCloseStoresBlockedTexts(t *testing.T) {
	sealer, err := blockedtext.NewSealer(func(salt []byte) (blockedtext.Keys, error) { return slowkey.New("sk-1", string(salt)) })
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		logger := slog.New(slog.DiscardHandler)
		rows := &slowRows{}
		a := &app{callbacks: callback.NewManager(logger), spend: spend.NewTracker(spend.NewMemory()), blocked: blockedtext.NewWriter(rows, sealer, blockedtext.Retention{}, logger)}
		a.callbacks.After(t.Context(), func(context.Context) {
			time.Sleep(shutdownGrace - time.Second/2)
			for range 5 {
				a.blocked.Add(blockedtext.Call{}, blockedtext.Texts{})
			}
		}, func(bool) { time.Sleep(time.Hour) })
		ctx, cancel := context.WithTimeout(t.Context(), shutdownGrace)
		defer cancel()
		start := time.Now()
		_ = a.close(ctx)
		if n := rows.stored.Load(); n != 5 {
			t.Errorf("%d rows stored", n)
		}
		if took := time.Since(start); took > shutdownGrace+blockedGrace {
			t.Errorf("the end took %v", took)
		}
		time.Sleep(2 * time.Hour)
		_ = a.spend.Close(t.Context())
	})
}
