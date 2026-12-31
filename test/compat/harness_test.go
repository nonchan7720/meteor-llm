//go:build compat

package compat_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"text/template"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
)

// defaultImage is LiteLLM v1.113.0 (released 2026-12-08), pinned by digest.
const defaultImage = "ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982"

// imageCostMap is where defaultImage's LiteLLM reads the model cost map bundled with it (with
// LITELLM_LOCAL_MODEL_COST_MAP), which the cost map meteor-llm's is cut from replaces. Another image
// (METEOR_COMPAT_LITELLM_IMAGE) must keep it there too.
const imageCostMap = "/app/.venv/lib/python3.13/site-packages/litellm/model_prices_and_context_window_backup.json"

// costMapPin is the file that pins the LiteLLM cost map meteor-llm's is cut from.
const costMapPin = "../../pkg/domain/cost/testdata/gen/litellm.env"

// costMap is the LiteLLM cost map meteor-llm's is cut from (pinned by commit and SHA-256), so that
// both price alike: downloaded once into the user's cache.
func costMap() (string, error) {
	data, err := os.ReadFile(costMapPin)
	if err != nil {
		return "", err
	}
	pin := map[string]string{}
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if k, v, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
			pin[k] = v
		}
	}
	ref, sum := pin["LITELLM_COST_MAP_REF"], pin["LITELLM_COST_MAP_SHA256"]
	if ref == "" || sum == "" {
		return "", fmt.Errorf("%s pins no cost map", costMapPin)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	path := filepath.Join(cache, "meteor-llm", "litellm", "maps", sum+".json")
	if b, err := os.ReadFile(path); err == nil && sha256Hex(b) == sum {
		return path, nil
	}
	b, err := download("https://raw.githubusercontent.com/BerriAI/litellm/"+ref+"/model_prices_and_context_window.json", time.Second)
	if err != nil {
		return "", fmt.Errorf("the cost map of LiteLLM %s: %w", ref, err)
	}
	if sha256Hex(b) != sum {
		return "", fmt.Errorf("the cost map of LiteLLM %s is not the one pinned (%s)", ref, sum)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// download gets url. What its server may do better the next time (no answer, a 429 or a 5xx) is tried again: five
// times in all, after wait at first and twice as long each time.
func download(url string, wait time.Duration) ([]byte, error) {
	client := http.Client{Timeout: 30 * time.Second}
	get := func() (b []byte, again bool, err error) {
		resp, err := client.Get(url)
		if err != nil {
			return nil, true, err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return nil, resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500, fmt.Errorf("status %d", resp.StatusCode)
		}
		b, err = io.ReadAll(resp.Body)
		return b, true, err
	}
	for left := 4; ; left-- {
		b, again, err := get()
		if err == nil || !again || left == 0 {
			return b, err
		}
		time.Sleep(wait)
		wait *= 2
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// postgresImage is the database of the LiteLLM that stores keys (the one the databases CI job uses).
const postgresImage = "postgres:17.11-alpine@sha256:e5d2edd28b1f8d40a0a6c0c9cdc545b19b56a0d5d88f94bc11a97d970d4700d0"

// redisImage is the Redis litellmRedis and meteorRedis share (8.12.1, released 2026-12-05).
// METEOR_COMPAT_REDIS_IMAGE names another copy of it (a registry mirror).
const redisImage = "redis:8.12.1-alpine@sha256:87c61606a75b9881ae72965b6c1e3a6d676294877cad108035812c34b06b7434"

// proxy is one of the proxies under comparison with the upstream and log receiver behind it.
type proxy struct {
	name     string
	url      string
	upstream *upstream
	logs     *logReceiver
	// databaseURL is where the proxy stores virtual keys; empty for none.
	databaseURL string
	// urlEnv names the variable that points at a LiteLLM already running instead of starting one.
	urlEnv string
	// redis is the host:port of the Redis the router shares its state through; empty for none.
	redis string
	// cache turns on the response cache (local, default_off: a request asks for it with
	// cache.use-cache).
	cache bool
	// settings are lines of the config's general_settings, besides those of every proxy.
	settings string
	// config is the config the proxy runs, configTemplate when nil.
	config *template.Template
	// env are more variables the proxy runs with, each a template of the config's data.
	env []string
}

var (
	masterKey string
	// litellm and meteor run without a database: only the master key authenticates.
	litellm *proxy
	meteor  *proxy
	// litellmDB and meteorDB store virtual keys.
	litellmDB *proxy
	meteorDB  *proxy
	// litellmRedis and meteorRedis share their routers' state through one Redis (redisAddr).
	litellmRedis *proxy
	meteorRedis  *proxy
	redisAddr    string
	// litellmModels and meteorModels list models whose info their servers (the upstream) give:
	// modelInfoTemplate's.
	litellmModels *proxy
	meteorModels  *proxy
	// litellmCalls and meteorCalls make calls on deployments of base models whose info their
	// servers (the upstream) give: callLookupsTemplate's.
	litellmCalls *proxy
	meteorCalls  *proxy
)

// A pair of proxies runs one test at a time, as its upstreams are scripted case by case; the pairs
// run their tests at once (go test -parallel must let every test start: mise run test:compat passes
// it). Within a case, a pair's two proxies run it at once (onBoth).
var (
	keysLane  sync.Mutex // litellmDB and meteorDB
	redisLane sync.Mutex // litellmRedis and meteorRedis
)

// inLane runs t alongside the other lanes' tests, once the lane's test before it has ended.
func inLane(t *testing.T, lane *sync.Mutex) {
	t.Parallel()
	lane.Lock()
	t.Cleanup(lane.Unlock)
}

// pair is a LiteLLM and a meteor-llm under comparison, on the same config.
type pair struct{ litellm, meteor *proxy }

// mainPairs are the pairs the tests with no database or Redis share: litellm and meteor, and
// litellm2 and meteor2 (unless a LiteLLM already running stands for litellm).
var mainPairs chan pair

// mainPair is the pair t runs on, alongside the tests on the other pairs: t has it to itself.
func mainPair(t *testing.T) pair {
	t.Parallel()
	p := <-mainPairs
	t.Cleanup(func() { mainPairs <- p })
	return p
}

func TestMain(m *testing.M) {
	code, err := run(m)
	if err != nil {
		fmt.Fprintln(os.Stderr, "compat:", err)
		os.Exit(1)
	}
	os.Exit(code)
}

func run(m *testing.M) (int, error) {
	dir, err := os.MkdirTemp("", "meteor-compat-")
	if err != nil {
		return 0, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := os.Chmod(dir, 0o755); err != nil {
		return 0, err
	}
	// a LiteLLM already running (METEOR_COMPAT_LITELLM_URL) has its own master key
	masterKey = os.Getenv("METEOR_COMPAT_MASTER_KEY")
	if masterKey == "" {
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		masterKey = "sk-" + hex.EncodeToString(b)
	}

	litellm = newProxy("litellm", "METEOR_COMPAT_LITELLM_URL")
	meteor = newProxy("meteor-llm", "")
	pairs := []pair{{litellm, meteor}}
	if os.Getenv(litellm.urlEnv) == "" {
		pairs = append(pairs, pair{newProxy("litellm-2", ""), newProxy("meteor-llm-2", "")})
	}
	mainPairs = make(chan pair, len(pairs))
	for _, p := range pairs {
		mainPairs <- p
	}
	litellms, meteors := []*proxy{litellm}, []*proxy{meteor}
	for _, p := range pairs[1:] {
		litellms, meteors = append(litellms, p.litellm), append(meteors, p.meteor)
	}
	litellmDB = newProxy("litellm-db", "METEOR_COMPAT_LITELLM_DB_URL")
	meteorDB = newProxy("meteor-llm-db", "")
	meteorDB.databaseURL = "sqlite://" + filepath.Join(dir, "keys.db")
	// the keys' pair caches responses, which are each key's own
	litellmDB.cache, meteorDB.cache = true, true
	litellmRedis = newProxy("litellm-redis", "METEOR_COMPAT_LITELLM_REDIS_URL")
	meteorRedis = newProxy("meteor-llm-redis", "")
	litellmModels = newProxy("litellm-models", "METEOR_COMPAT_LITELLM_MODELS_URL")
	meteorModels = newProxy("meteor-llm-models", "")
	for _, p := range []*proxy{litellmModels, meteorModels} {
		p.config, p.env = modelInfoTemplate, modelInfoEnv
	}
	litellmCalls = newProxy("litellm-calls", "METEOR_COMPAT_LITELLM_CALLS_URL")
	meteorCalls = newProxy("meteor-llm-calls", "")
	for _, p := range []*proxy{litellmCalls, meteorCalls} {
		p.config, p.env = callLookupsTemplate, modelInfoEnv
	}
	for _, p := range append(append([]*proxy{litellmDB, meteorDB, litellmRedis, meteorRedis, litellmModels, meteorModels, litellmCalls, meteorCalls}, litellms...), meteors...) {
		defer p.close()
	}
	redisAddr = os.Getenv("METEOR_COMPAT_REDIS_ADDR")
	if redisAddr == "" {
		addr, stopRedis, err := startRedis()
		if err != nil {
			return 0, err
		}
		defer stopRedis()
		redisAddr = addr
	}
	litellmRedis.redis, meteorRedis.redis = redisAddr, redisAddr

	bin, err := buildMeteor(dir)
	if err != nil {
		return 0, err
	}
	for _, p := range append(meteors, meteorDB, meteorRedis, meteorModels, meteorCalls) {
		stop, err := startMeteor(dir, bin, p)
		if err != nil {
			return 0, err
		}
		defer stop()
	}
	if os.Getenv(litellmDB.urlEnv) == "" {
		dbURL, stopPostgres, err := startPostgres()
		if err != nil {
			return 0, err
		}
		defer stopPostgres()
		litellmDB.databaseURL = dbURL
	}
	// LiteLLM takes a while to start: both start at once
	var wg sync.WaitGroup
	starting := append(litellms, litellmDB, litellmRedis, litellmModels, litellmCalls)
	errs := make([]error, len(starting))
	for i, p := range starting {
		wg.Go(func() {
			stop, err := startLiteLLM(dir, p)
			if err != nil {
				errs[i] = err
				return
			}
			stops.add(stop)
		})
	}
	wg.Wait()
	defer stops.run()
	if err := errors.Join(errs...); err != nil {
		return 0, err
	}
	code := m.Run()
	// the last cases' payloads may still come, as the others' did meanwhile
	time.Sleep(3 * time.Second)
	if wrong := miscounted(append(pairs, pair{litellmDB, meteorDB}, pair{litellmRedis, meteorRedis})); len(wrong) > 0 {
		fmt.Fprintf(os.Stderr, "compat: calls that logged once their case ended, on one proxy alone:\n  %s\n", strings.Join(wrong, "\n  "))
		code = 1
	}
	// with every case run, a known difference nothing differed on is stale
	if code == 0 && flag.Lookup("test.run").Value.String() == "" {
		if stale := staleKnown(); len(stale) > 0 {
			fmt.Fprintf(os.Stderr, "compat: known differences that no longer differ, remove them from known_test.go:\n  %s\n", strings.Join(stale, "\n  "))
			code = 1
		}
	}
	return code, nil
}

func newProxy(name, urlEnv string) *proxy {
	return &proxy{name: name, upstream: newUpstream(), logs: newLogReceiver(), urlEnv: urlEnv}
}

// stops are the LiteLLM containers to remove when the tests end.
var stops stopList

type stopList struct {
	mu    sync.Mutex
	funcs []func()
}

func (s *stopList) add(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.funcs = append(s.funcs, f)
}

func (s *stopList) run() {
	for _, f := range s.funcs {
		f()
	}
}

// kind is which proxy p is, litellm or meteor-llm, whichever pair it is of (its name tells them apart).
func (p *proxy) kind() string {
	if strings.HasPrefix(p.name, "litellm") {
		return "litellm"
	}
	return "meteor-llm"
}

func (p *proxy) close() {
	p.upstream.srv.Close()
	p.logs.srv.Close()
}

// configTemplate is the one config both proxies run, LiteLLM's format.
var configTemplate = template.Must(template.New("config").Parse(`model_list:
  - model_name: gpt-native
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  - model_name: claude-native
    litellm_params:
      model: anthropic/claude-upstream
      api_base: {{.Upstream}}
      api_key: sk-upstream-anthropic
  # a deployment the provider knows no model of (a 404 cools one down for the calls after it)
  - model_name: router-missing-claude
    litellm_params:
      model: anthropic/claude-upstream
      api_base: {{.Upstream}}
      api_key: sk-upstream-anthropic
  - model_name: claude-sonnet
    litellm_params:
      model: anthropic/claude-sonnet-4-5-20250929
      api_base: {{.Upstream}}
      api_key: sk-upstream-anthropic
  - model_name: gpt-pair
    litellm_params:
      model: openai/gpt-upstream-a
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: gpt-pair-a
  - model_name: gpt-pair
    litellm_params:
      model: openai/gpt-upstream-b
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: gpt-pair-b
  - model_name: gpt-native-timeout
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
      timeout: 1
  - model_name: claude-native-timeout
    litellm_params:
      model: anthropic/claude-upstream
      api_base: {{.Upstream}}
      api_key: sk-upstream-anthropic
      timeout: 1
  - model_name: claude-bedrock
    litellm_params:
      model: bedrock/anthropic.claude-3-haiku-20240307-v1:0
      aws_bedrock_runtime_endpoint: {{.Upstream}}
      aws_region_name: us-east-1
      aws_access_key_id: AKIDCOMPAT
      aws_secret_access_key: compat-secret
  - model_name: claude-bedrock-timeout
    litellm_params:
      model: bedrock/anthropic.claude-3-haiku-20240307-v1:0
      aws_bedrock_runtime_endpoint: {{.Upstream}}
      aws_region_name: us-east-1
      aws_access_key_id: AKIDCOMPAT
      aws_secret_access_key: compat-secret
      timeout: 1
  - model_name: claude-bedrock-invoke
    litellm_params:
      model: bedrock/invoke/anthropic.claude-3-haiku-20240307-v1:0
      aws_bedrock_runtime_endpoint: {{.Upstream}}
      aws_region_name: us-east-1
      aws_access_key_id: AKIDCOMPAT
      aws_secret_access_key: compat-secret
      extra_headers:
        x-team: compat
  - model_name: nova-bedrock
    litellm_params:
      model: bedrock/amazon.nova-lite-v1:0
      aws_bedrock_runtime_endpoint: {{.Upstream}}
      aws_region_name: us-east-1
      aws_access_key_id: AKIDCOMPAT
      aws_secret_access_key: compat-secret
  - model_name: nova-bedrock-timeout
    litellm_params:
      model: bedrock/amazon.nova-lite-v1:0
      api_base: {{.Upstream}}/openai/v1
      aws_region_name: us-east-1
      aws_access_key_id: AKIDCOMPAT
      aws_secret_access_key: compat-secret
      timeout: 1
      extra_headers:
        x-team: compat
  - model_name: gpt-mini-chat
    litellm_params:
      model: openai/gpt-4o-mini
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  - model_name: gpt-azure
    litellm_params:
      model: azure/gpt-azure-dep
      api_base: {{.Upstream}}
      api_key: sk-upstream-azure
      api_version: 2025-04-01-preview
  - model_name: gpt-azure-chat-v1
    litellm_params:
      model: azure/gpt-azure-dep
      api_base: {{.Upstream}}/openai/v1
      azure_ad_token: ey-upstream-azure
  - model_name: gpt-azure-v1
    litellm_params:
      model: azure/responses/gpt-azure-dep
      api_base: {{.Upstream}}/openai/v1
      azure_ad_token: ey-upstream-azure
      extra_headers:
        x-team: compat
  # TypeSafe's System One (Jev): each group that fails a call has its own, as a cooldown outlives the case
  - model_name: jev
    litellm_params:
      model: typesafe/jev-latest
      api_base: {{.Upstream}}
      api_key: ts-upstream
  - model_name: jev-v1
    litellm_params:
      model: typesafe/jev-latest
      api_base: {{.Upstream}}/v1
      api_key: ts-upstream
  - model_name: jev-images
    litellm_params:
      model: typesafe/jev-latest
      api_base: {{.Upstream}}
      api_key: ts-upstream
      extra_headers:
        typesafe-danger-zone-images: "true"
  - model_name: jev-old
    litellm_params:
      model: typesafe/jev-1.13.0
      api_base: {{.Upstream}}
      api_key: ts-upstream
      extra_headers:
        typesafe-danger-zone-images: "true"
  - model_name: jev-drop
    litellm_params:
      model: typesafe/jev-latest
      api_base: {{.Upstream}}
      api_key: ts-upstream
      drop_params: true
  - model_name: jev-error
    litellm_params:
      model: typesafe/jev-latest
      api_base: {{.Upstream}}
      api_key: ts-upstream
    model_info:
      cooldown_time: 0
  - model_name: jev-retry
    litellm_params:
      model: typesafe/jev-latest
      api_base: {{.Upstream}}
      api_key: ts-upstream
    model_info:
      cooldown_time: 0
  # LiteLLM's complexity router (auto_router/complexity_router): Jev picks the tier through a typesafe
  # deployment, or asks TypeSafe directly; without a classifier, the heuristic scorer
  - model_name: smart
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        classifier_type: jev
        opensource_classifier_config: {deployment_name: jev-classifier, circuit_breaker_enabled: false}
        context_compaction: false
        tiers: {SIMPLE: tier-simple, MEDIUM: tier-medium, COMPLEX: tier-complex, REASONING: tier-reasoning}
  - model_name: smart-direct
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        classifier_type: jev
        opensource_classifier_config: {api_key: ts-upstream, api_base: "{{.Upstream}}", circuit_breaker_enabled: false}
        context_compaction: false
        tiers: {SIMPLE: tier-simple, MEDIUM: tier-medium, COMPLEX: tier-complex, REASONING: tier-reasoning}
  - model_name: smart-raw
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        classifier_type: jev
        opensource_classifier_config: {deployment_name: jev-classifier, circuit_breaker_enabled: false}
        context_compaction: false
        return_raw_model_name: true
        tiers: {SIMPLE: tier-simple, MEDIUM: tier-medium, COMPLEX: tier-complex, REASONING: tier-reasoning}
  - model_name: smart-pair
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        classifier_type: jev
        opensource_classifier_config: {deployment_name: jev-classifier, circuit_breaker_enabled: false}
        context_compaction: false
        tiers: {SIMPLE: router-retry, MEDIUM: tier-medium, COMPLEX: tier-complex, REASONING: tier-reasoning}
  - model_name: smart-order
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        classifier_type: jev
        opensource_classifier_config: {deployment_name: jev-classifier, circuit_breaker_enabled: false}
        context_compaction: false
        tiers: {SIMPLE: tier-order, MEDIUM: tier-medium, COMPLEX: tier-complex, REASONING: tier-reasoning}
  - model_name: smart-heuristic
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        context_compaction: false
        tiers: {SIMPLE: tier-simple, MEDIUM: tier-medium, COMPLEX: tier-complex, REASONING: tier-reasoning}
  - model_name: jev-classifier
    litellm_params:
      model: typesafe/jev-latest
      api_base: {{.Upstream}}
      api_key: ts-upstream
    model_info:
      cooldown_time: 0
  - model_name: tier-simple
    litellm_params:
      model: openai/gpt-simple
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  - model_name: tier-medium
    litellm_params:
      model: openai/gpt-medium
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      max_output_tokens: 8192
  - model_name: tier-complex
    litellm_params:
      model: openai/gpt-complex
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      max_output_tokens: 4096
  - model_name: tier-reasoning
    litellm_params:
      model: anthropic/claude-reasoning
      api_base: {{.Upstream}}
      api_key: sk-upstream-anthropic
    model_info:
      max_output_tokens: 16000
  - model_name: router-retry
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: router-retry-a
  - model_name: router-retry
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: router-retry-b
  - model_name: router-solo
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # a request num_retries that is no count (cooldown_time 0: every case fails a deployment)
  - model_name: router-uncounted
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: router-uncounted-a
      cooldown_time: 0
  - model_name: router-uncounted
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: router-uncounted-b
      cooldown_time: 0
  - model_name: router-uncounted-solo
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      cooldown_time: 0
  - model_name: router-backup
    litellm_params:
      model: openai/gpt-backup
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  - model_name: router-ctx
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  - model_name: router-client-fallback
    litellm_params:
      model: anthropic/claude-upstream
      api_base: {{.Upstream}}
      api_key: sk-upstream-anthropic
  # streams that fail midway
  - model_name: router-cut
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  - model_name: router-cut-claude
    litellm_params:
      model: anthropic/claude-upstream
      api_base: {{.Upstream}}
      api_key: sk-upstream-anthropic
  # a model the cost map says takes an assistant prefill
  - model_name: router-cut-prefill
    litellm_params:
      model: anthropic/claude-sonnet-4-5
      api_base: {{.Upstream}}
      api_key: sk-upstream-anthropic
  - model_name: router-cool
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: router-cool-a
  - model_name: router-cool
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: router-cool-b
  - model_name: router-pin
    litellm_params:
      model: openai/gpt-pin-a
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: router-pin-a
  - model_name: router-pin
    litellm_params:
      model: openai/gpt-pin-b
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: router-pin-b
  - model_name: router-previous
    litellm_params:
      model: openai/gpt-previous
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  - model_name: router-weight
    litellm_params:
      model: openai/gpt-light
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
      weight: 0
  - model_name: router-weight
    litellm_params:
      model: openai/gpt-heavy
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
      weight: 3
  - model_name: router-order
    litellm_params:
      model: openai/gpt-primary
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
      order: 1
  - model_name: router-order
    litellm_params:
      model: openai/gpt-secondary
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
      order: 2
  # a tier with deployment orders (cooldown_time 0: every case fails both)
  - model_name: tier-order
    litellm_params:
      model: openai/gpt-primary
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
      order: 1
    model_info:
      id: tier-order-1
      cooldown_time: 0
  - model_name: tier-order
    litellm_params:
      model: openai/gpt-secondary
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
      order: 2
    model_info:
      id: tier-order-2
      cooldown_time: 0
  - model_name: router-nest-a
    litellm_params:
      model: openai/gpt-nest-a
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  - model_name: router-nest-b
    litellm_params:
      model: openai/gpt-nest-b
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  - model_name: router-nest-c
    litellm_params:
      model: openai/gpt-nest-c
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  - model_name: router-busy
    litellm_params:
      model: openai/gpt-busy-a
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: router-busy-a
  - model_name: router-busy
    litellm_params:
      model: openai/gpt-busy-b
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: router-busy-b
  - model_name: router-parallel
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
      max_parallel_requests: 1
    model_info:
      id: router-parallel
  - model_name: router-parallel-rpm
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
      rpm: 2
    model_info:
      id: router-parallel-rpm
  - model_name: router-parallel-tpm
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
      tpm: 100
    model_info:
      id: router-parallel-tpm
  - model_name: router-latency
    litellm_params:
      model: openai/gpt-latency-a
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: router-latency-a
  - model_name: router-latency
    litellm_params:
      model: openai/gpt-latency-b
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: router-latency-b
  - model_name: router-latency-rpm
    litellm_params:
      model: openai/gpt-latency-rpm
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
      rpm: 1
    model_info:
      id: router-latency-rpm
  - model_name: router-usage-tpm
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
      tpm: 0
    model_info:
      id: router-usage-tpm
  - model_name: router-usage-rpm
    litellm_params:
      model: openai/gpt-usage-rpm
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
      rpm: 2
    model_info:
      id: router-usage-rpm
  - model_name: router-usage-claude-tpm
    litellm_params:
      model: anthropic/claude-upstream
      api_base: {{.Upstream}}
      api_key: sk-upstream-anthropic
      tpm: 0
    model_info:
      id: router-usage-claude-tpm
  - model_name: router-shared-usage-a
    litellm_params:
      model: openai/gpt-shared-usage-a
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
      rpm: 1
    model_info:
      id: router-shared-usage-a
  - model_name: router-shared-usage-b
    litellm_params:
      model: openai/gpt-shared-usage-b
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
      rpm: 1
    model_info:
      id: router-shared-usage-b
  - model_name: router-shared-latency-a
    litellm_params:
      model: openai/gpt-shared-latency-a
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: router-shared-latency-a
  - model_name: router-shared-latency-b
    litellm_params:
      model: openai/gpt-shared-latency-b
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: router-shared-latency-b
  - model_name: router-shared-fails
    litellm_params:
      model: openai/gpt-shared
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      id: router-shared-fails
      allowed_fails: 1
      cooldown_time: 30
  # listed on /v1/models only: a group's context window is the widest of its deployments'
  - model_name: listing-wide
    litellm_params:
      model: openai/gpt-4o
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  - model_name: listing-wide
    litellm_params:
      model: openai/gpt-4.1
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # model_info's context window and mode replace the model's
  - model_name: listing-configured
    litellm_params:
      model: openai/gpt-listing-cfg
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      max_input_tokens: 4096
      max_output_tokens: "1_024"
      mode: embedding
  - model_name: listing-configured-known
    litellm_params:
      model: openai/gpt-4.1-mini
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      max_input_tokens: 1000
      mode: responses
  # a model only a fallback generalization rule knows
  - model_name: listing-family
    litellm_params:
      model: anthropic/claude-newfamily-5
      api_base: {{.Upstream}}
      api_key: sk-upstream-anthropic
  # a deployment of a base_model
  - model_name: listing-base
    litellm_params:
      model: azure/gpt-listing-dep
      api_base: {{.Upstream}}
      api_key: sk-upstream-azure
      api_version: 2025-04-01-preview
    model_info:
      base_model: azure/gpt-4o
  # groups named after a model: the name describes an unknown model, and the rule a generalized
  # one registers lists before the name
  - model_name: gpt-4.1-nano
    litellm_params:
      model: openai/gpt-listing-alias
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  - model_name: claude-opus-4-1
    litellm_params:
      model: anthropic/claude-newfamily-6
      api_base: {{.Upstream}}
      api_key: sk-upstream-anthropic
litellm_settings:
  callbacks: ["generic_api"]
{{- if .Cache}}
  cache: true
  cache_params:
    type: local
    mode: default_off
{{- end}}
# meteor-llm always keeps a previous_response_id on its deployment within the group asked for;
# LiteLLM does with this check (without it, its router picks a deployment at random)
router_settings:
  optional_pre_call_checks: ["responses_api_deployment_check"]
  fallbacks: [{"router-solo": ["router-backup"]}, {"router-nest-a": ["router-nest-b"]}, {"router-nest-b": ["router-nest-c"]}, {"router-shared-fails": ["router-backup"]}, {"router-uncounted-solo": ["router-backup"]}, {"tier-simple": ["router-backup"]}]
  context_window_fallbacks: [{"router-ctx": ["router-backup"]}]
{{- with .Redis}}
  redis_host: {{.Host}}
  redis_port: {{.Port}}
{{- end}}
general_settings:
  master_key: {{.MasterKey}}
{{.Settings}}`))

// configData is what the config of p, and its env, are written of.
func configData(p *proxy) map[string]any {
	return map[string]any{"Upstream": p.upstream.srv.URL, "MasterKey": masterKey, "Cache": p.cache, "Settings": p.settings}
}

func writeConfig(dir string, p *proxy) (string, error) {
	path := filepath.Join(dir, p.name+".yaml")
	var buf bytes.Buffer
	data := configData(p)
	if p.redis != "" {
		host, port, err := net.SplitHostPort(p.redis)
		if err != nil {
			return "", err
		}
		data["Redis"] = map[string]string{"Host": host, "Port": port}
	}
	config := configTemplate
	if p.config != nil {
		config = p.config
	}
	if err := config.Execute(&buf, data); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, buf.Bytes(), 0o644)
}

// env is what the proxies run with: logs are sent one by one, to the proxy's receiver, and keys are
// stored in the proxy's database.
func env(p *proxy) []string {
	e := []string{
		"GENERIC_LOGGER_ENDPOINT=" + p.logs.srv.URL,
		"DEFAULT_BATCH_SIZE=1",
		"DEFAULT_FLUSH_INTERVAL_SECONDS=1",
	}
	if p.databaseURL != "" {
		e = append(e, "DATABASE_URL="+p.databaseURL)
	}
	for _, v := range p.env {
		var buf bytes.Buffer
		if err := template.Must(template.New("env").Parse(v)).Execute(&buf, configData(p)); err != nil {
			panic(err)
		}
		e = append(e, buf.String())
	}
	return e
}

func buildMeteor(dir string) (string, error) {
	bin := filepath.Join(dir, "meteor-llm")
	build := exec.Command("go", "build", "-o", bin, "./cmd/meteor-llm")
	build.Dir = filepath.Join("..", "..")
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		return "", fmt.Errorf("build meteor-llm: %w", err)
	}
	return bin, nil
}

func startMeteor(dir, bin string, p *proxy) (func(), error) {
	cfg, err := writeConfig(dir, p)
	if err != nil {
		return nil, err
	}
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	logFile, err := os.Create(filepath.Join(dir, p.name+".log"))
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, "proxy", "-c", cfg, "--host", "127.0.0.1", "--port", fmt.Sprint(port))
	cmd.Env = append(os.Environ(), env(p)...)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p.url = fmt.Sprintf("http://127.0.0.1:%d", port)
	stop := func() {
		_ = cmd.Process.Signal(os.Interrupt)
		_ = cmd.Wait()
		_ = logFile.Close()
	}
	if err := waitReady(p.url, 30*time.Second); err != nil {
		stop()
		out, _ := os.ReadFile(logFile.Name())
		return nil, fmt.Errorf("%s did not start: %w\n%s", p.name, err, out)
	}
	return stop, nil
}

func startLiteLLM(dir string, p *proxy) (func(), error) {
	if u := os.Getenv(p.urlEnv); u != "" {
		p.url = strings.TrimRight(u, "/")
		fmt.Fprintf(os.Stderr, "compat: using %s as %s; its upstream must be %s and GENERIC_LOGGER_ENDPOINT %s\n", p.url, p.name, p.upstream.srv.URL, p.logs.srv.URL)
		return func() {}, waitReady(p.url, 10*time.Second)
	}
	image := os.Getenv("METEOR_COMPAT_LITELLM_IMAGE")
	if image == "" {
		image = defaultImage
	}
	cfg, err := writeConfig(dir, p)
	if err != nil {
		return nil, err
	}
	costs, err := costMap()
	if err != nil {
		return nil, err
	}
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	name := fmt.Sprintf("meteor-compat-%s-%d", p.name, os.Getpid())
	args := []string{"run", "-d", "--rm", "--name", name, "--network", "host",
		"-e", "LITELLM_LOCAL_MODEL_COST_MAP=True", "-v", cfg + ":/app/config.yaml:ro", "-v", costs + ":" + imageCostMap + ":ro"}
	for _, e := range env(p) {
		args = append(args, "-e", e)
	}
	args = append(args, image, "--config", "/app/config.yaml", "--host", "127.0.0.1", "--port", fmt.Sprint(port))
	if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("docker run %s: %w\n%s", p.name, err, out)
	}
	p.url = fmt.Sprintf("http://127.0.0.1:%d", port)
	stop := func() {
		if keep := os.Getenv("METEOR_COMPAT_KEEP_LOGS"); keep != "" {
			out, _ := exec.Command("docker", "logs", name).CombinedOutput()
			_ = os.WriteFile(keep+"."+p.name, out, 0o644)
		}
		_ = exec.Command("docker", "rm", "-fv", name).Run()
	}
	if err := waitReady(p.url, 4*time.Minute); err != nil {
		out, _ := exec.Command("docker", "logs", name).CombinedOutput()
		stop()
		return nil, fmt.Errorf("%s did not start: %w\n%s", p.name, err, out)
	}
	return stop, nil
}

// startPostgres runs the database of litellmDB and returns its URL.
func startPostgres() (string, func(), error) {
	port, err := freePort()
	if err != nil {
		return "", nil, err
	}
	name := fmt.Sprintf("meteor-compat-postgres-%d", os.Getpid())
	out, err := exec.Command("docker", "run", "-d", "--rm", "--name", name, "--network", "host",
		"-e", "POSTGRES_PASSWORD=compat", "-e", "POSTGRES_DB=litellm", "-e", fmt.Sprintf("PGPORT=%d", port),
		postgresImage).CombinedOutput()
	if err != nil {
		return "", nil, fmt.Errorf("docker run postgres: %w\n%s", err, out)
	}
	stop := func() { _ = exec.Command("docker", "rm", "-fv", name).Run() }
	deadline := time.Now().Add(time.Minute)
	for {
		// the image's entrypoint restarts the server once initialised: wait for the final one
		err := exec.Command("docker", "exec", name, "psql", "-U", "postgres", "-h", "127.0.0.1", "-p", fmt.Sprint(port), "-d", "litellm", "-c", "select 1").Run()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			stop()
			return "", nil, fmt.Errorf("postgres did not start: %w", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Sprintf("postgresql://postgres:compat@127.0.0.1:%d/litellm", port), stop, nil
}

// startRedis runs the Redis of litellmRedis and meteorRedis and returns its host:port.
func startRedis() (string, func(), error) {
	port, err := freePort()
	if err != nil {
		return "", nil, err
	}
	image := cmp.Or(os.Getenv("METEOR_COMPAT_REDIS_IMAGE"), redisImage)
	name := fmt.Sprintf("meteor-compat-redis-%d", os.Getpid())
	out, err := exec.Command("docker", "run", "-d", "--rm", "--name", name, "--network", "host",
		image, "redis-server", "--bind", "127.0.0.1", "--port", fmt.Sprint(port), "--save", "", "--appendonly", "no").CombinedOutput()
	if err != nil {
		return "", nil, fmt.Errorf("docker run redis: %w\n%s", err, out)
	}
	stop := func() { _ = exec.Command("docker", "rm", "-fv", name).Run() }
	deadline := time.Now().Add(30 * time.Second)
	for {
		out, err := exec.Command("docker", "exec", name, "redis-cli", "-p", fmt.Sprint(port), "ping").Output()
		if err == nil && strings.TrimSpace(string(out)) == "PONG" {
			break
		}
		if time.Now().After(deadline) {
			stop()
			return "", nil, fmt.Errorf("redis did not start: %v %s", err, out)
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Sprintf("127.0.0.1:%d", port), stop, nil
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func waitReady(base string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		resp, err := http.Get(base + "/health/liveliness")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s not ready after %s (last error: %v)", base, timeout, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// reply is a scripted upstream response.
type reply struct {
	Status      int
	ContentType string
	Header      map[string]string
	Body        string
	// Delay is how long the upstream waits before it answers.
	Delay time.Duration
	// Model, when set, answers only a request for this upstream model (or, in a request without
	// one, of this name: what an Ollama server is asked about).
	Model string
	// Path, when set, answers only a request for this path.
	Path string
}

// received is a request the upstream got.
type received struct {
	Method string
	Path   string
	Query  string
	Header http.Header
	Body   []byte
	// Host and Target are the request's Host and its target as sent (its path and query escaped as
	// the client escaped them).
	Host, Target string
}

// upstream is a provider that answers with scripted replies, in order, and records the requests.
type upstream struct {
	srv     *httptest.Server
	mu      sync.Mutex
	replies []reply
	got     []received
}

func newUpstream() *upstream {
	u := &upstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(u.serve))
	return u
}

func (u *upstream) script(replies ...reply) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.replies = replies
	u.got = nil
}

func (u *upstream) requests() []received {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]received(nil), u.got...)
}

// controlPath is where a test outside this process (the SDK tests) scripts the replies.
const controlPath = "/__compat/script"

func (u *upstream) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if r.URL.Path == controlPath {
		var replies []reply
		if err := json.Unmarshal(body, &replies); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		u.script(replies...)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	u.mu.Lock()
	u.got = append(u.got, received{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: body,
		Host: r.Host, Target: r.RequestURI})
	// the first reply scripted for the request's model, or for any
	var asked struct {
		Model string `json:"model"`
		Name  string `json:"name"`
	}
	_ = json.Unmarshal(body, &asked)
	if asked.Model == "" {
		asked.Model = asked.Name
	}
	var rep reply
	i := slices.IndexFunc(u.replies, func(rp reply) bool {
		return (rp.Model == "" || rp.Model == asked.Model) && (rp.Path == "" || rp.Path == r.URL.Path)
	})
	ok := i >= 0
	if ok {
		rep, u.replies = u.replies[i], slices.Delete(slices.Clone(u.replies), i, i+1)
	}
	u.mu.Unlock()
	if !ok {
		http.Error(w, `{"error":{"message":"compat: no scripted reply"}}`, http.StatusTeapot)
		return
	}
	time.Sleep(rep.Delay)
	for k, v := range rep.Header {
		w.Header().Set(k, v)
	}
	if rep.ContentType == converseStreamType {
		w.Header().Set("Content-Type", eventStreamType)
		w.WriteHeader(rep.Status)
		writeConverseStream(w, rep.Body)
		return
	}
	w.Header().Set("Content-Type", rep.ContentType)
	w.WriteHeader(rep.Status)
	if rep.ContentType == eventStreamType {
		writeEventStream(w, rep.Body)
		return
	}
	if rep.ContentType != "text/event-stream" {
		_, _ = io.WriteString(w, rep.Body)
		return
	}
	// a stream goes out event by event; the pseudo-events "compat:stall <duration>" (nothing is sent
	// for that long) and "compat:drop" (the connection is closed mid-body) break it
	flusher, _ := w.(http.Flusher)
	for ev := range strings.SplitSeq(strings.TrimSpace(rep.Body), "\n\n") {
		if d, ok := strings.CutPrefix(ev, "compat:stall "); ok {
			pause, _ := time.ParseDuration(d)
			time.Sleep(pause)
			continue
		}
		if ev == "compat:drop" {
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		_, _ = io.WriteString(w, ev+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}
}

// eventStreamType is Bedrock's stream: a reply of this type is written as Bedrock's event stream,
// a chunk for each data line of its body (server-sent events of the Messages API).
const eventStreamType = "application/vnd.amazon.eventstream"

// An event named "exception:<type>" is an exception of that type, its data the payload; the
// pseudo-events "stall", "pause" and "drop" break the stream as they do a ConverseStream.
func writeEventStream(w http.ResponseWriter, sse string) {
	enc := eventstream.NewEncoder()
	flusher, _ := w.(http.Flusher)
	name := ""
	for line := range strings.SplitSeq(sse, "\n") {
		if n, ok := strings.CutPrefix(line, "event: "); ok {
			name = n
			continue
		}
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		switch name {
		case "stall":
			// nothing more comes for longer than the deployment's timeout
			time.Sleep(2500 * time.Millisecond)
			continue
		case "pause":
			// nothing comes for a while, within the deployment's timeout
			time.Sleep(600 * time.Millisecond)
			continue
		case "drop":
			// the connection is closed without ending the body
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		if typ, ok := strings.CutPrefix(name, "exception:"); ok {
			_ = enc.Encode(w, eventstream.Message{Headers: eventstream.Headers{
				{Name: ":message-type", Value: eventstream.StringValue("exception")},
				{Name: ":exception-type", Value: eventstream.StringValue(typ)},
				{Name: ":content-type", Value: eventstream.StringValue("application/json")},
			}, Payload: []byte(data)})
			continue
		}
		payload, _ := json.Marshal(map[string]string{"bytes": base64.StdEncoding.EncodeToString([]byte(data))})
		_ = enc.Encode(w, eventstream.Message{Headers: eventstream.Headers{
			{Name: ":message-type", Value: eventstream.StringValue("event")},
			{Name: ":event-type", Value: eventstream.StringValue("chunk")},
			{Name: ":content-type", Value: eventstream.StringValue("application/json")},
		}, Payload: payload})
		if flusher != nil {
			flusher.Flush()
		}
	}
}

// converseStreamType is Bedrock's ConverseStream: a reply of this type is written as Bedrock's
// event stream, an event for each server-sent event of its body, of the event's type.
const converseStreamType = "application/vnd.amazon.eventstream+converse"

func writeConverseStream(w http.ResponseWriter, sse string) {
	enc := eventstream.NewEncoder()
	flusher, _ := w.(http.Flusher)
	for ev := range strings.SplitSeq(strings.TrimSpace(sse), "\n\n") {
		var name, data string
		for line := range strings.SplitSeq(ev, "\n") {
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				name = v
			} else if v, ok := strings.CutPrefix(line, "data: "); ok {
				if data != "" {
					data += "\n"
				}
				data += v
			}
		}
		headers := eventstream.Headers{
			{Name: ":message-type", Value: eventstream.StringValue("event")},
			{Name: ":event-type", Value: eventstream.StringValue(name)},
			{Name: ":content-type", Value: eventstream.StringValue("application/json")},
		}
		// "exception:<type>" is an exception of that type; "error:<code>" an error message with that
		// code, data its payload.
		if typ, ok := strings.CutPrefix(name, "exception:"); ok {
			headers = eventstream.Headers{
				{Name: ":message-type", Value: eventstream.StringValue("exception")},
				{Name: ":exception-type", Value: eventstream.StringValue(typ)},
				{Name: ":content-type", Value: eventstream.StringValue("application/json")},
			}
		} else if code, ok := strings.CutPrefix(name, "error:"); ok {
			headers = eventstream.Headers{
				{Name: ":message-type", Value: eventstream.StringValue("error")},
				{Name: ":error-code", Value: eventstream.StringValue(code)},
				{Name: ":error-message", Value: eventstream.StringValue("header: " + data)},
			}
		}
		var msg bytes.Buffer
		_ = enc.Encode(&msg, eventstream.Message{Headers: headers, Payload: []byte(data)})
		switch name {
		case "stall":
			// nothing more comes for longer than the deployment's timeout
			time.Sleep(2500 * time.Millisecond)
			continue
		case "pause":
			// nothing comes for a while, within the deployment's timeout
			time.Sleep(600 * time.Millisecond)
			continue
		case "drop":
			// the connection is closed without ending the body
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		case "truncate":
			// the body ends inside an event
			_, _ = w.Write(msg.Bytes()[:msg.Len()/2])
			return
		case "corrupt":
			// an event whose checksum does not match
			b := msg.Bytes()
			b[len(b)-1] ^= 0xff
		}
		_, _ = w.Write(msg.Bytes())
		if flusher != nil {
			flusher.Flush()
		}
	}
}

// logReceiver is the generic_api endpoint. A proxy logs a call after it answered it, so the payloads of
// a case's last calls may arrive during the case after it, also one of another test: each payload is
// told by its call, not by when it arrives.
type logReceiver struct {
	srv      *httptest.Server
	mu       sync.Mutex
	payloads []map[string]any
	// since is when the case began; calls are the ids of its calls (x-litellm-call-id), earlier those
	// of the cases before it
	since          time.Time
	calls, earlier map[string]bool
	// LiteLLM logs a deletion as null, which names no call: the nulls are of the deletions in their
	// order. deletions are the ids of those answered, nulls how many payloads were null.
	deletions []string
	nulls     int
	// rows is how many payloads each call (by its id) ever logged; compared are the calls of the cases
	// whose logs were compared, by case (see miscounted)
	rows     map[string]int
	compared map[string]comparedLogs
}

// comparedLogs are the calls of a case that waited for all they log, and how many of their payloads the
// case does not compare, as this proxy alone logs them.
type comparedLogs struct {
	calls []string
	drain int
}

func newLogReceiver() *logReceiver {
	l := &logReceiver{calls: map[string]bool{}, earlier: map[string]bool{}, rows: map[string]int{}, compared: map[string]comparedLogs{}}
	l.srv = httptest.NewServer(http.HandlerFunc(l.serve))
	return l
}

func (l *logReceiver) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var batch []map[string]any
	if err := json.Unmarshal(body, &batch); err != nil {
		var one map[string]any
		if json.Unmarshal(body, &one) == nil {
			batch = []map[string]any{one}
		}
	}
	l.mu.Lock()
	for _, p := range batch {
		if p == nil {
			l.nulls++
			continue
		}
		l.payloads = append(l.payloads, p)
		if id, _ := p["litellm_call_id"].(string); id != "" {
			l.rows[id]++
		}
	}
	l.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

// reset begins a case: only the payloads of the calls made from now on are its own.
func (l *logReceiver) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	maps.Copy(l.earlier, l.calls)
	clear(l.calls)
	l.payloads, l.since = nil, time.Now()
}

// called notes the id a proxy answered a call of the case with; an answer may name none.
func (l *logReceiver) called(id string) {
	if id == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls[id] = true
}

// deleted notes the id of an answered deletion of a response.
func (l *logReceiver) deleted(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.deletions = append(l.deletions, id)
}

// nullsOf is how many null payloads the call logged; l.mu is held.
func (l *logReceiver) nullsOf(id string) int {
	if i := slices.Index(l.deletions, id); i >= 0 && i < l.nulls {
		return 1
	}
	return 0
}

// done ends a case of the test, whose logs were compared but for drain of them.
func (l *logReceiver) done(test string, drain int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	name := test
	for n := 2; ; n++ {
		if _, taken := l.compared[name]; !taken {
			break
		}
		name = fmt.Sprintf("%s (case %d)", test, n)
	}
	l.compared[name] = comparedLogs{slices.Collect(maps.Keys(l.calls)), drain}
}

// logged is how many payloads the calls of each compared case logged by now, without those it drains.
func (l *logReceiver) logged() map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string]int{}
	for name, c := range l.compared {
		n := -c.drain
		for _, id := range c.calls {
			n += l.rows[id] + l.nullsOf(id)
		}
		out[name] = n
	}
	return out
}

// miscounted are the compared cases whose calls logged more on one proxy of a pair than on the other.
// A payload that comes once its case ended, late or a second time, is no later case's (see own): it
// shows here alone.
func miscounted(pairs []pair) []string {
	var out []string
	for _, p := range pairs {
		want, got := p.litellm.logs.logged(), p.meteor.logs.logged()
		for _, name := range slices.Sorted(maps.Keys(want)) {
			if n, ok := got[name]; ok && n != want[name] {
				out = append(out, fmt.Sprintf("%s: %s logged %d payloads, %s %d", name, p.litellm.name, want[name], p.meteor.name, n))
			}
		}
	}
	return out
}

// own returns the payloads of the case's calls so far. One of a call no answer named (an auto
// router's call to its classifier, one whose client left, one an SDK made) is the case's when that
// call started within it.
func (l *logReceiver) own() []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	var own []map[string]any
	for _, p := range l.payloads {
		id, _ := p["litellm_call_id"].(string)
		started, _ := p["startTime"].(float64)
		if l.calls[id] || !l.earlier[id] && started >= float64(l.since.UnixNano())/1e9 {
			own = append(own, p)
		}
	}
	for id := range l.calls {
		own = append(own, make([]map[string]any, l.nullsOf(id))...)
	}
	return own
}

// wait returns the case's payloads once n have arrived, or what arrived by the timeout.
func (l *logReceiver) wait(n int, timeout time.Duration) []map[string]any {
	deadline := time.Now().Add(timeout)
	for {
		got := l.own()
		if len(got) >= n || time.Now().After(deadline) {
			return got
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// settle returns the case's payloads once none came for quiet, or by the timeout.
func (l *logReceiver) settle(timeout, quiet time.Duration) []map[string]any {
	deadline := time.Now().Add(timeout)
	count, since := -1, time.Now()
	for {
		got := l.own()
		if len(got) != count {
			count, since = len(got), time.Now()
		}
		if (count > 0 && time.Since(since) >= quiet) || time.Now().After(deadline) {
			return got
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// clientRequest is what a test sends to both proxies.
type clientRequest struct {
	Method string
	Path   string
	// Header is added to the request; the master key goes in Authorization unless NoAuth is set.
	Header map[string]string
	NoAuth bool
	Body   string
}

// clientResponse is what a proxy answered.
type clientResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

func (p *proxy) do(ctx context.Context, req clientRequest) (clientResponse, error) {
	method := req.Method
	if method == "" {
		method = http.MethodPost
	}
	var body io.Reader
	if req.Body != "" {
		body = strings.NewReader(req.Body)
	}
	r, err := http.NewRequestWithContext(ctx, method, p.url+req.Path, body)
	if err != nil {
		return clientResponse{}, err
	}
	if req.Body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if !req.NoAuth {
		r.Header.Set("Authorization", "Bearer "+masterKey)
	}
	for k, v := range req.Header {
		r.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		return clientResponse{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	id := resp.Header.Get("x-litellm-call-id")
	p.logs.called(id)
	if method == http.MethodDelete && resp.StatusCode == http.StatusOK {
		p.logs.deleted(id)
	}
	b, err := io.ReadAll(resp.Body)
	return clientResponse{Status: resp.StatusCode, Header: resp.Header, Body: b}, err
}

// modelInfoEnv points litellmModels' and meteorModels' Ollama and Lemonade servers at their
// upstream (a base with an API path and a slash after it, which get_model_info cuts off), with keys.
var modelInfoEnv = []string{
	"OLLAMA_API_BASE={{.Upstream}}/ollama/api/chat/",
	"OLLAMA_API_KEY=sk-ollama-compat",
	"LEMONADE_API_BASE={{.Upstream}}/lemonade/api/v1/chat/completions",
	"LEMONADE_API_KEY=sk-lemonade-compat",
}

// modelInfoTemplate is the config of litellmModels and meteorModels: groups named after models of
// ollama and lemonade, whose info get_model_info asks their servers for, and deployments of them
// as base models. Few enough that every answer stays in get_model_info's cache, and their own: no
// call shares it.
var modelInfoTemplate = template.Must(template.New("models").Parse(`model_list:
  # the cost map has it: no server is asked
  - model_name: "ollama/llama3"
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # the first model_info entry named with context_length is the window
  - model_name: "ollama/mi-ctx"
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # an int wider than 64 bits is listed as it is
  - model_name: "ollama_chat/mi-big"
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # a str is read by Python's int: other scripts' digits, underscores, spaces
  - model_name: "ollama/mi-str"
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # a float is cut to an int
  - model_name: "ollama/mi-float"
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # model_info that is not an object: the cost map, which has not got it
  - model_name: "ollama/mi-null"
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # the server's error: chat with no window, kept for a minute
  - model_name: "ollama/mi-down"
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # a gzip body
  - model_name: "ollama/mi-gzip"
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # a redirect that keeps the method and body
  - model_name: "ollama/mi-307"
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # a redirect to a GET
  - model_name: "ollama/mi-303"
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # lemonade asks its server even of a model the cost map has
  - model_name: "lemonade/Gemma-3-4b-it-GGUF"
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # the model is quoted into the path
  - model_name: "lemonade/lm a/b"
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # provider_specific_entry's window, output limit as a str
  - model_name: "lemonade/lm-entry"
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # JSON that is not an object: the cost map, which has not got it
  - model_name: "lemonade/lm-list"
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # a body that is not JSON: chat with no window
  - model_name: "lemonade/lm-notjson"
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
  # base models: model_info's, then litellm_params'
  - model_name: mi-base
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
    model_info:
      base_model: ollama/mi-base
  - model_name: lm-base
    litellm_params:
      model: openai/gpt-upstream
      api_base: {{.Upstream}}/v1
      api_key: sk-upstream-openai
      base_model: lemonade/lm-base
general_settings:
  master_key: {{.MasterKey}}
`))

// callLookupsTemplate is the config of litellmCalls and meteorCalls: deployments of base models
// (model_info's, litellm_params', both) of ollama and lemonade, whose info get_model_info asks
// their servers for as the calls on them are judged, sent and priced.
var callLookupsTemplate = template.Must(template.New("calls").Parse(`model_list:
  - model_name: c-mi
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai}
    model_info: {base_model: ollama/c-mi}
  - model_name: c-lp
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai, base_model: ollama/c-lp}
  - model_name: c-both
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai, base_model: ollama/c-both-lp}
    model_info: {base_model: ollama/c-both-mi}
  - model_name: c-lm
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai, base_model: lemonade/c-lm}
  # a group's deployments are looked up in their order (two of the same group and litellm_params
  # would be one deployment id to LiteLLM, which this proxy does not hash)
  - model_name: c-two
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai-a}
    model_info: {base_model: ollama/c-two-a}
  - model_name: c-two
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai-b}
    model_info: {base_model: lemonade/c-two-b}
  # their servers fail: asked again a minute later
  - model_name: c-down
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai}
    model_info: {base_model: ollama/c-down}
  - model_name: c-down2
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai}
    model_info: {base_model: ollama/c-down2}
  # a fallback's group is judged before the call goes to it
  - model_name: c-src
    litellm_params: {model: openai/gpt-fail, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai}
    model_info: {base_model: ollama/c-src}
  - model_name: c-dst
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai, base_model: ollama/c-dst-lp}
    model_info: {base_model: ollama/c-dst}
  # custom prices: the base model is asked at startup, for the rates it would inherit, not for calls
  - model_name: c-custom
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai, base_model: ollama/c-custom,
      input_cost_per_token: 0.000001, output_cost_per_token: 0.000002}
  # judged by the auth before the route reads the body
  - model_name: c-refused
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai}
    model_info: {base_model: ollama/c-refused}
  - model_name: c-anthropic
    litellm_params: {model: anthropic/claude-upstream, api_base: "{{.Upstream}}", api_key: sk-upstream-anthropic}
    model_info: {base_model: ollama/c-anthropic}
  - model_name: c-count
    litellm_params: {model: anthropic/claude-upstream, api_base: "{{.Upstream}}", api_key: sk-upstream-anthropic}
    model_info: {base_model: lemonade/c-count}
  # a chat completion is priced under litellm_params.base_model, any other call under model_info's
  - model_name: p-both
    litellm_params: {model: openai/gpt-4o-mini, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai, base_model: gpt-4o}
    model_info: {base_model: gpt-3.5-turbo}
  - model_name: p-lp
    litellm_params: {model: openai/gpt-4o-mini, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai, base_model: gpt-4o}
  # complexity routers (the heuristic scorer routes "hi" to SIMPLE): the first routing decision of
  # each derives its savings baseline from its hardest tier's deployments
  - model_name: a-smart
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        context_compaction: false
        tiers: {SIMPLE: a-simple, MEDIUM: a-simple, COMPLEX: a-simple, REASONING: [a-hard, a-two]}
  - model_name: a-same
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        context_compaction: false
        tiers: {SIMPLE: a-plain, MEDIUM: a-plain, COMPLEX: a-plain, REASONING: a-hard}
  - model_name: a-fallback
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        context_compaction: false
        tiers: {SIMPLE: a-fail, MEDIUM: a-fail, COMPLEX: a-fail, REASONING: a-fail}
  - model_name: a-jev
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        classifier_type: jev
        opensource_classifier_config: {deployment_name: a-cls, circuit_breaker_enabled: false}
        context_compaction: false
        tiers: {SIMPLE: a-plain, MEDIUM: a-plain, COMPLEX: a-plain, REASONING: a-plain}
  - model_name: a-jev-lp
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        classifier_type: jev
        opensource_classifier_config: {deployment_name: a-cls-lp, circuit_breaker_enabled: false}
        context_compaction: false
        tiers: {SIMPLE: a-plain, MEDIUM: a-plain, COMPLEX: a-plain, REASONING: a-plain}
  - model_name: a-jev-cp
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        classifier_type: jev
        opensource_classifier_config: {deployment_name: a-cls-cp, circuit_breaker_enabled: false}
        context_compaction: false
        tiers: {SIMPLE: a-plain, MEDIUM: a-plain, COMPLEX: a-plain, REASONING: a-plain}
  - model_name: a-custom
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        classifier_type: jev
        opensource_classifier_config: {deployment_name: a-cls-plain, circuit_breaker_enabled: false}
        context_compaction: false
        tier_definitions: [{name: A, description: easy}, {name: B, description: hard}]
        fallback_tier: A
        tiers: {B: a-cb, A: a-ca}
  - model_name: a-limit
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        context_compaction: false
        tiers: {SIMPLE: a-4o, MEDIUM: a-4o, COMPLEX: a-4o, REASONING: a-4o}
  - model_name: a-limit-lp
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        context_compaction: false
        tiers: {SIMPLE: a-mapped-base, MEDIUM: a-mapped-base, COMPLEX: a-mapped-base, REASONING: a-mapped-base}
  - model_name: a-limit-off
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        context_compaction: false
        max_tokens_from_tier_model: false
        tiers: {SIMPLE: a-4o, MEDIUM: a-4o, COMPLEX: a-4o, REASONING: a-4o}
  # the tier's lemonade server answers a max_output_tokens: the router's model info of an OpenAI
  # deployment is its own model's, so it is no output limit
  - model_name: a-server-limit
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        context_compaction: false
        tiers: {SIMPLE: a-lm, MEDIUM: a-lm, COMPLEX: a-lm, REASONING: a-lm}
  - model_name: a-cls
    litellm_params: {model: typesafe/jev-latest, api_base: "{{.Upstream}}", api_key: ts-upstream}
    model_info: {base_model: lemonade/a-cls}
  - model_name: a-cls-lp
    litellm_params: {model: typesafe/jev-latest, api_base: "{{.Upstream}}", api_key: ts-upstream, base_model: ollama/a-cls-lp}
  - model_name: a-cls-cp
    litellm_params: {model: typesafe/jev-latest, api_base: "{{.Upstream}}", api_key: ts-upstream, input_cost_per_token: 0.000001, output_cost_per_token: 0.000002}
    model_info: {base_model: ollama/a-cls-cp}
  - model_name: a-cls-plain
    litellm_params: {model: typesafe/jev-latest, api_base: "{{.Upstream}}", api_key: ts-upstream}
  # System One calls of a client: judged by the auth, priced under model_info.base_model alone
  - model_name: s-mi
    litellm_params: {model: typesafe/jev-latest, api_base: "{{.Upstream}}", api_key: ts-upstream}
    model_info: {base_model: lemonade/s-mi}
  - model_name: s-lp
    litellm_params: {model: typesafe/jev-latest, api_base: "{{.Upstream}}", api_key: ts-upstream, base_model: ollama/s-lp}
  - model_name: a-simple
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai}
    model_info: {base_model: ollama/a-simple}
  - model_name: a-plain
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai}
  - model_name: a-hard
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai-hard}
    model_info: {base_model: lemonade/a-hard}
  - model_name: a-two
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai-a}
    model_info: {base_model: ollama/a-two-a}
  - model_name: a-two
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai-b, base_model: lemonade/a-two-b}
  - model_name: a-fail
    litellm_params: {model: openai/gpt-fail, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai}
    model_info: {base_model: ollama/a-fail}
  - model_name: a-fb
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai}
    model_info: {base_model: ollama/a-fb-target}
  - model_name: a-ca
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai}
    model_info: {base_model: lemonade/a-ca}
  - model_name: a-cb
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai}
    model_info: {base_model: ollama/a-cb}
  - model_name: a-4o
    litellm_params: {model: openai/gpt-4o, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai}
    model_info: {base_model: gpt-3.5-turbo}
  - model_name: a-mapped-base
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai, base_model: gpt-3.5-turbo}
  - model_name: a-lm
    litellm_params: {model: openai/gpt-upstream, api_base: "{{.Upstream}}/v1", api_key: sk-upstream-openai}
    model_info: {base_model: lemonade/a-lm}
litellm_settings:
  num_retries: 0
  cache: true
  cache_params:
    type: local
    mode: default_off
router_settings:
  fallbacks: [{"c-src": ["c-dst"]}, {"a-fail": ["a-fb"]}]
general_settings:
  master_key: {{.MasterKey}}
`))
