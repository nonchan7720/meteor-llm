package cli

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/handler"
)

// The proxy publishes its calls to the queue, and what they cost reaches the database: priced and
// written by the proxy itself, or, with consume: false, by meteor-llm cost-worker, at the discounts
// of the config.
func TestProxyCostQueue(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"hello"}],"usage":{"input_tokens":1000,"output_tokens":100}}`)
	}))
	defer provider.Close()
	logger := slog.New(slog.DiscardHandler)
	project := spend.Scope{Key: "project", Value: "proj-a"}
	// 1000 input tokens at 1e-6 and 100 output tokens at 1e-5, halved
	const perCall = 0.001

	for _, consume := range []bool{true, false} {
		t.Run(map[bool]string{true: "proxy", false: "worker"}[consume], func(t *testing.T) {
			dir := t.TempDir()
			db := "sqlite://" + filepath.Join(dir, "keys.db")
			p := filepath.Join(dir, "config.yaml")
			if err := os.WriteFile(p, []byte(`
model_list:
  - model_name: claude
    litellm_params: {model: anthropic/claude-x, api_base: `+provider.URL+`, api_key: sk-ant, input_cost_per_token: 0.000001, output_cost_per_token: 0.00001}
litellm_settings:
  cost_discount_config: {anthropic: 0.5}
general_settings:
  master_key: sk-master
  database_url: `+db+`
  cost_queue:
    type: redis
    redis_url: redis://`+miniredis.RunT(t).Addr()+`
    consume: `+map[bool]string{true: "true", false: "false"}[consume]+`
`), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := (&options{configPath: p}).loadConfig(logger)
			if err != nil {
				t.Fatal(err)
			}
			h, cleanup, err := proxyHandler(t.Context(), cfg, logger, provider.Client().Transport)
			if err != nil {
				t.Fatal(err)
			}
			for range 3 {
				w := httptest.NewRecorder()
				r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`))
				r.Header.Set("Authorization", "Bearer sk-master")
				r.Header.Set("x-meteor-cost-keys", "project")
				r.Header.Set("x-meteor-cost-project", "proj-a")
				r.Header.Set("x-claude-code-session-id", "e96634a3-fa28-4083-b354-55542e2dca01")
				h.ServeHTTP(w, r)
				if w.Code != http.StatusOK || w.Header().Get("x-litellm-response-cost") != "0.001" {
					t.Fatalf("call: %d %v %s", w.Code, w.Header(), w.Body)
				}
			}
			store, err := keystore.Open(t.Context(), db)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			spent := func() float64 {
				s, err := store.Spends(t.Context(), []spend.Scope{project})
				if err != nil || len(s) == 0 {
					return 0
				}
				return s[0].Amount
			}
			wait := func(want float64) {
				t.Helper()
				deadline := time.Now().Add(20 * time.Second)
				for math.Abs(spent()-want) > 1e-12 {
					if time.Now().After(deadline) {
						t.Fatalf("spent %v, want %v", spent(), want)
					}
					time.Sleep(20 * time.Millisecond)
				}
			}
			if consume {
				// flushed about every second, then written by the proxy's consumer
				wait(3 * perCall)
				if err := cleanup(t.Context()); err != nil {
					t.Fatal(err)
				}
				return
			}
			// shutting down publishes what is not yet: nothing writes it but the worker
			if err := cleanup(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := spent(); got != 0 {
				t.Fatalf("written without a worker: %v", got)
			}
			health, stop, err := costWorker(t.Context(), cfg, logger)
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			health.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/health/readiness", nil))
			if w.Code != http.StatusOK {
				t.Errorf("readiness: %d", w.Code)
			}
			wait(3 * perCall)
			if err := stop(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCostWorkerNeedsAQueue(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte("general_settings:\n  master_key: sk-master\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	cfg, err := (&options{configPath: p}).loadConfig(logger)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := costWorker(t.Context(), cfg, logger); err == nil || !strings.Contains(err.Error(), "cost_queue") {
		t.Errorf("no queue: %v", err)
	}

	// a topic its proxies only publish to is read from its SQS queue, which the worker needs
	if err := os.WriteFile(p, []byte(`general_settings:
  master_key: sk-master
  database_url: postgresql://localhost/none
  cost_queue:
    type: sns
    topic_arn: arn:aws:sns:us-east-1:000000000000:spends
    consume: false
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, err = (&options{configPath: p}).loadConfig(logger); err != nil {
		t.Fatal(err)
	}
	if _, _, err := costWorker(t.Context(), cfg, logger); err == nil || !strings.Contains(err.Error(), "queue_url") {
		t.Errorf("sns without queue_url: %v", err)
	}
}

// brokenQueue is a queue whose consumption fails at once.
type brokenQueue struct{ spend.Queue }

func (brokenQueue) Consume(context.Context, func(context.Context, spend.Batch) error) error {
	return errors.New("the stream is gone")
}

// A consumption that stops on its own is reported, which fails the worker's probes; one stopped is
// not.
func TestConsumeReportsItsFailure(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	stop, failed := consume(brokenQueue{}, spend.NewMemory(), pricer(&config.Config{}), logger)
	defer func() { _ = stop(context.Background()) }()
	deadline := time.Now().Add(5 * time.Second)
	for failed() == nil {
		if time.Now().After(deadline) {
			t.Fatal("the failure is not reported")
		}
		time.Sleep(5 * time.Millisecond)
	}
	mux := http.NewServeMux()
	handler.HealthOf(mux, failed)
	for _, path := range []string{"/health/liveliness", "/health/readiness"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "the stream is gone") {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}

	stop, failed = consume(spend.NewLocalQueue(10), spend.NewMemory(), pricer(&config.Config{}), logger)
	if err := stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := failed(); err != nil {
		t.Errorf("a consumption stopped is reported: %v", err)
	}
}
