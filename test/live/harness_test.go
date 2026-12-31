//go:build live && unix

package live

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	masterKey    = "sk-live-master-0000000001"
	poolKey      = "live-pool-key"
	modelName    = "gpt-free"
	defaultModel = "kilo/openrouter/free"
	keyAlias     = "live-e2e"
	keyUser      = "live-user"
	// bedrockModelName is a Bedrock deployment of Claude on MiniStack, an AWS emulator whose
	// bedrock-runtime answers InvokeModel with a canned reply
	bedrockModelName = "claude-bedrock"
	bedrockModel     = "anthropic.claude-3-haiku-20240307-v1:0"
	// novaModelName is a Bedrock deployment of a model LiteLLM sends through Converse alone
	novaModelName  = "nova-bedrock"
	novaModel      = "amazon.nova-lite-v1:0"
	ministackImage = "ministackorg/ministack:1.6.0@sha256:002b85c32d9a2ef07d3ee647c04268efdf38dd8967cba6c93d64d78a81de22d5"
)

var (
	// meteorURL and poolURL are the base URLs of meteor-llm and freellmpool
	meteorURL, poolURL string
	// poolModel is the model freellmpool is asked for
	poolModel string
	// poolStarted is false with METEOR_LIVE_POOL=off: MiniStack alone, no internet
	poolStarted bool
	// ministackURL is MiniStack's: METEOR_LIVE_MINISTACK_URL, or a container the tests start
	ministackURL string
	// virtualKey is a key made with /key/generate (alias keyAlias, user keyUser)
	virtualKey string
	logs       *logSink
)

func TestMain(m *testing.M) {
	// Ctrl-C or a TERM ends the servers the tests started, which run in process groups of their own
	// (a terminal's SIGINT does not reach them); Pdeathsig ends them if the test binary dies otherwise.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		stopAll()
		os.Exit(1)
	}()
	code, err := run(m)
	if err != nil {
		fmt.Fprintln(os.Stderr, "live:", err)
		os.Exit(1)
	}
	os.Exit(code)
}

func run(m *testing.M) (int, error) {
	poolModel = cmp.Or(os.Getenv("METEOR_LIVE_MODEL"), defaultModel)
	dir, err := os.MkdirTemp("", "meteor-live-")
	if err != nil {
		return 0, err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	defer stopAll()
	if os.Getenv("METEOR_LIVE_POOL") == "off" {
		// the tests that need free models skip; meteor-llm's deployment of them points nowhere
		poolURL = "http://127.0.0.1:9"
	} else {
		if err := startPool(dir); err != nil {
			return 0, startFailed(err)
		}
		poolStarted = true
	}
	if err := startMinistack(); err != nil {
		return 0, startFailed(err)
	}
	logs = newLogSink()
	defer logs.srv.Close()

	bin := filepath.Join(dir, "meteor-llm")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/meteor-llm").CombinedOutput(); err != nil {
		return 0, fmt.Errorf("go build: %w\n%s", err, out)
	}
	if err := startMeteor(dir, bin); err != nil {
		return 0, startFailed(err)
	}
	var key struct{ Key string }
	r, err := post(meteorURL, masterKey, "/key/generate", map[string]any{"key_alias": keyAlias, "user_id": keyUser})
	if err == nil {
		err = r.decode(&key)
	}
	if err != nil || key.Key == "" {
		return 0, fmt.Errorf("/key/generate: %v %s", err, r.body)
	}
	virtualKey = key.Key
	return m.Run(), nil
}

// startPool starts freellmpool from test/live/pool (`uv sync` has installed it), with a home of its own.
func startPool(dir string) error {
	port, err := freePort()
	if err != nil {
		return err
	}
	home := filepath.Join(dir, "pool-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	cmd := exec.Command("uv", "run", "--frozen", "--no-sync", "--project", "pool",
		"freellmpool", "proxy", "--host", "127.0.0.1", "--port", fmt.Sprint(port), "--api-key", poolKey)
	cmd.Env = append(os.Environ(), "HOME="+home)
	if err := start(cmd, filepath.Join(dir, "pool.log")); err != nil {
		return err
	}
	poolURL = fmt.Sprintf("http://127.0.0.1:%d", port)
	return waitFor(poolURL+"/v1/models", poolKey, time.Minute)
}

// startMinistack uses the MiniStack of METEOR_LIVE_MINISTACK_URL, or starts one with Docker.
func startMinistack() error {
	if u := os.Getenv("METEOR_LIVE_MINISTACK_URL"); u != "" {
		ministackURL = strings.TrimRight(u, "/")
		return waitFor(ministackURL+"/_ministack/health", "", 30*time.Second)
	}
	out, err := exec.Command("docker", "run", "-d", "--rm", "-p", "127.0.0.1::4566", ministackImage).Output()
	if err != nil {
		return fmt.Errorf("start MiniStack with Docker (or set METEOR_LIVE_MINISTACK_URL): %w", err)
	}
	id := strings.TrimSpace(string(out))
	addStop(func() { _ = exec.Command("docker", "rm", "-fv", id).Run() })
	port, err := exec.Command("docker", "port", id, "4566/tcp").Output()
	if err != nil {
		return fmt.Errorf("docker port: %w", err)
	}
	addr, _, _ := strings.Cut(strings.TrimSpace(string(port)), "\n")
	ministackURL = "http://" + addr
	return waitFor(ministackURL+"/_ministack/health", "", time.Minute)
}

func startMeteor(dir, bin string) error {
	port, err := freePort()
	if err != nil {
		return err
	}
	cfg := fmt.Sprintf(`model_list:
  - model_name: %s
    litellm_params:
      model: openai/%s
      api_base: %s/v1
      api_key: %s
  - model_name: %s
    litellm_params:
      model: bedrock/%s
      aws_bedrock_runtime_endpoint: %s
      aws_region_name: us-east-1
      aws_access_key_id: test
      aws_secret_access_key: test
  - model_name: %s
    litellm_params:
      model: bedrock/%s
      aws_bedrock_runtime_endpoint: %s
      aws_region_name: us-east-1
      aws_access_key_id: test
      aws_secret_access_key: test
general_settings:
  master_key: %s
  database_url: sqlite://%s
litellm_settings:
  callbacks: ["generic_api"]
`, modelName, poolModel, poolURL, poolKey, bedrockModelName, bedrockModel, ministackURL, novaModelName, novaModel, ministackURL, masterKey, filepath.Join(dir, "keys.db"))
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		return err
	}
	cmd := exec.Command(bin, "proxy", "-c", path, "--host", "127.0.0.1", "--port", fmt.Sprint(port))
	cmd.Env = append(os.Environ(), "GENERIC_LOGGER_ENDPOINT="+logs.srv.URL, "DEFAULT_BATCH_SIZE=1", "DEFAULT_FLUSH_INTERVAL_SECONDS=1")
	if err := start(cmd, filepath.Join(dir, "meteor.log")); err != nil {
		return err
	}
	meteorURL = fmt.Sprintf("http://127.0.0.1:%d", port)
	return waitFor(meteorURL+"/health/liveliness", "", 30*time.Second)
}

var (
	stopsMu sync.Mutex
	// stops end the servers started, last first
	stops []func()
	// showLogs prints the servers' logs when they stop: LIVE_SHOW_LOGS is set or one failed to start
	showLogs = os.Getenv("LIVE_SHOW_LOGS") != ""
)

// addStop records how to end something started, for stopAll.
func addStop(stop func()) {
	stopsMu.Lock()
	defer stopsMu.Unlock()
	stops = append(stops, stop)
}

// startFailed marks the run as failed to start, so the servers' logs are printed when they stop.
func startFailed(err error) error {
	stopsMu.Lock()
	defer stopsMu.Unlock()
	showLogs = true
	return err
}

// stopAll ends every server started; it is safe to call more than once.
func stopAll() {
	stopsMu.Lock()
	defer stopsMu.Unlock()
	for _, stop := range slices.Backward(stops) {
		stop()
	}
	stops = nil
}

// start runs cmd in a process group of its own, its output to logPath; stopAll ends the group
// (and prints the log when showLogs is set).
func start(cmd *exec.Cmd, logPath string) error {
	f, err := os.Create(logPath)
	if err != nil {
		return err
	}
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = childProcAttr()
	if err := cmd.Start(); err != nil {
		_ = f.Close()
		return fmt.Errorf("start %s: %w", cmd.Path, err)
	}
	addStop(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		_ = f.Close()
		if showLogs {
			out, _ := os.ReadFile(logPath)
			fmt.Fprintf(os.Stderr, "--- %s\n%s\n", filepath.Base(logPath), out)
		}
	})
	return nil
}

func waitFor(url, key string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		req, _ := http.NewRequest(http.MethodGet, url, nil)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			err = fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s not ready after %s: %v", url, timeout, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// reply is an HTTP response read whole.
type reply struct {
	status int
	header http.Header
	body   []byte
}

func (r reply) decode(v any) error {
	if r.status != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", r.status, truncate(r.body))
	}
	if err := json.Unmarshal(r.body, v); err != nil {
		return fmt.Errorf("%w: %s", err, truncate(r.body))
	}
	return nil
}

func truncate(b []byte) string {
	if len(b) > 600 {
		return string(b[:600]) + "..."
	}
	return string(b)
}

var client = &http.Client{Timeout: 3 * time.Minute}

func post(base, key, path string, body any) (reply, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return reply{}, err
	}
	req, err := http.NewRequest(http.MethodPost, base+path, bytes.NewReader(b))
	if err != nil {
		return reply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	if strings.HasPrefix(path, "/v1/messages") {
		req.Header.Set("Anthropic-Version", "2023-06-01")
	}
	resp, err := client.Do(req)
	if err != nil {
		return reply{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	return reply{status: resp.StatusCode, header: resp.Header, body: data}, err
}

// event is a server-sent event.
type event struct {
	name string
	data map[string]any
}

func events(r reply) ([]event, error) {
	if r.status != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d: %s", r.status, truncate(r.body))
	}
	if ct := r.header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		return nil, fmt.Errorf("Content-Type %q: %s", ct, truncate(r.body))
	}
	var out []event
	var name string
	sc := bufio.NewReader(bytes.NewReader(r.body))
	for {
		line, err := sc.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "event:"):
			name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			if data := strings.TrimSpace(strings.TrimPrefix(line, "data:")); data != "[DONE]" {
				var d map[string]any
				if err := json.Unmarshal([]byte(data), &d); err != nil {
					return nil, fmt.Errorf("event %q: %w: %s", name, err, data)
				}
				out = append(out, event{name: name, data: d})
			}
			name = ""
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// needPool skips a test that needs freellmpool when it was not started.
func needPool(t *testing.T) {
	t.Helper()
	if !poolStarted {
		t.Skip("METEOR_LIVE_POOL=off: freellmpool was not started")
	}
}

// attempt runs try until it succeeds, three times at most: a free model answers differently each
// time. When it never succeeds, the test is skipped if freellmpool fails a plain request sent to it
// directly, and fails otherwise. With METEOR_LIVE_STRICT=true (the scheduled CI run, which exists to
// notice a provider going away) it fails in both cases.
func attempt(t *testing.T, try func() error) {
	t.Helper()
	var errs []error
	for i := range 3 {
		err := try()
		if err == nil {
			return
		}
		t.Logf("attempt %d: %v", i+1, err)
		errs = append(errs, err)
		time.Sleep(time.Duration(5*(i+1)) * time.Second)
	}
	if err := probePool(); err != nil {
		msg := fmt.Sprintf("freellmpool fails a plain request too, so the upstream is down: %v", err)
		if os.Getenv("METEOR_LIVE_STRICT") == "true" {
			t.Fatalf("%s (METEOR_LIVE_STRICT): %v", msg, errors.Join(errs...))
		}
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			fmt.Printf("::warning title=%s skipped::%s\n", workflowEscape(t.Name()), workflowEscape(msg))
		}
		t.Skip(msg)
	}
	t.Fatalf("fails through meteor-llm while freellmpool answers directly: %v", errors.Join(errs...))
}

// workflowEscape escapes s for a GitHub Actions workflow command.
func workflowEscape(s string) string {
	return strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C").Replace(s)
}

// probePool sends a plain Responses request to freellmpool.
func probePool() error {
	var got struct {
		Status     string
		OutputText string `json:"output_text"`
	}
	r, err := post(poolURL, poolKey, "/v1/responses", map[string]any{"model": poolModel, "input": "Reply with exactly: ok"})
	if err == nil {
		err = r.decode(&got)
	}
	if err == nil && (got.Status != "completed" || got.OutputText == "") {
		err = fmt.Errorf("status %q, text %q", got.Status, got.OutputText)
	}
	return err
}

// logSink receives what the generic_api callback sends.
type logSink struct {
	srv     *httptest.Server
	mu      sync.Mutex
	records []map[string]any
}

func newLogSink() *logSink {
	s := &logSink{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var batch []map[string]any
		if err := json.Unmarshal(body, &batch); err != nil {
			var one map[string]any
			if json.Unmarshal(body, &one) == nil {
				batch = []map[string]any{one}
			}
		}
		s.mu.Lock()
		s.records = append(s.records, batch...)
		s.mu.Unlock()
	}))
	return s
}

// mark is where the records logged from now on start.
func (s *logSink) mark() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.records)
}

// wait returns the first record from mark on with the call type and status "success".
func (s *logSink) wait(mark int, callType string) (map[string]any, error) {
	deadline := time.Now().Add(15 * time.Second)
	for {
		s.mu.Lock()
		for _, r := range s.records[mark:] {
			if r["call_type"] == callType && r["status"] == "success" {
				s.mu.Unlock()
				return r, nil
			}
		}
		n := len(s.records) - mark
		s.mu.Unlock()
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("no successful %s record logged (%d records)", callType, n)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// checkLogged checks that the call made with the virtual key from mark on was logged as its owner's.
func checkLogged(mark int, callType string) error {
	r, err := logs.wait(mark, callType)
	if err != nil {
		return err
	}
	meta, _ := r["metadata"].(map[string]any)
	if meta["user_api_key_alias"] != keyAlias || meta["user_api_key_user_id"] != keyUser {
		return fmt.Errorf("logged as alias %v, user %v", meta["user_api_key_alias"], meta["user_api_key_user_id"])
	}
	if n, _ := r["completion_tokens"].(float64); n <= 0 {
		return fmt.Errorf("logged completion_tokens %v", r["completion_tokens"])
	}
	return nil
}
