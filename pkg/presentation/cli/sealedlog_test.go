package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/logseal"
	"github.com/nonchan7720/meteor-llm/pkg/shared/safego"
)

// asProgram makes the test binary run the command line of its arguments instead of the tests.
const asProgram = "METEOR_LLM_TEST_AS_PROGRAM"

// endings are what the test binary ends with instead, by the value of asProgram.
var endings = map[string]func(){
	"goroutine": func() {
		setProgramLog()
		safego.Go(func() { panic(fmt.Errorf("cannot end %s", written)) })
		select {}
	},
	"index": func() {
		setProgramLog()
		defer safego.Guard()
		fmt.Println(strings.Split(written, "-")[len(os.Args)+2])
	},
	// in the goroutine of the command itself
	"command": func() {
		Execute(panickingContext{context.Background()})
	},
}

func setProgramLog() {
	o := &options{logLevel: "info"}
	if _, err := o.logger(&cobra.Command{}); err != nil {
		panic(err)
	}
	o.sealer.SetSecret("the salt")
}

type panickingContext struct{ context.Context }

func (panickingContext) Done() <-chan struct{} { panic(written) }

func TestMain(m *testing.M) {
	if end := endings[os.Getenv(asProgram)]; end != nil {
		end()
		os.Exit(0)
	}
	if os.Getenv(asProgram) != "" {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
		code := Execute(ctx)
		stop()
		os.Exit(code)
	}
	os.Exit(m.Run())
}

// written is what the clients, the models, the provider and the log collector of the test write.
const written = "MARKER-7f3a"

// decrypted is log as `meteor-llm decrypt-log` prints it, with the keys of the environment.
func decrypted(t *testing.T, log string) string {
	t.Helper()
	var out, notes bytes.Buffer
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"decrypt-log"})
	cmd.SetIn(strings.NewReader(log))
	cmd.SetOut(&out)
	cmd.SetErr(&notes)
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if notes.Len() > 0 {
		t.Errorf("decrypt-log: %s", notes.String())
	}
	return out.String()
}

// Nothing a client or a model wrote is readable in what the program prints, however its call went; who has the
// key reads it with decrypt-log.
func TestOutputIsEncrypted(t *testing.T) {
	const answer = `{"id":"resp_1","object":"response","status":"completed","model":"gpt-4o","output":[{"type":"reasoning","id":"r","summary":[{"type":"summary_text","text":"thought MARKER-7f3a"}]},` +
		`{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"out MARKER-7f3a"}]},{"type":"function_call","id":"f","call_id":"c","name":"f","arguments":"{\"q\":\"MARKER-7f3a\"}"}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(body), "please fail"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"cannot read 'MARKER-7f3a'","type":"invalid_request_error","code":"MARKER-7f3a"}}`)
		case strings.Contains(string(body), "please break"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"type\":\"error\",\"message\":\"MARKER-7f3a\"}\n\n")
		case strings.Contains(string(body), `"stream":true`):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":%s}\n\n", answer)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, answer)
		}
	}))
	defer provider.Close()
	guard := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), "please block") {
			_, _ = io.WriteString(w, `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"not MARKER-7f3a"}],"assessments":[{"wordPolicy":{"customWords":[{"match":"MARKER-7f3a","action":"BLOCKED"}]}}]}`)
			return
		}
		var checked struct{ Content []any }
		_ = json.Unmarshal(body, &checked)
		outputs := strings.TrimSuffix(strings.Repeat(`{"text":"masked {NAME}, MARKER-7f3a"},`, len(checked.Content)), ",")
		_, _ = io.WriteString(w, `{"action":"GUARDRAIL_INTERVENED","outputs":[`+outputs+`],"assessments":[{"sensitiveInformationPolicy":{"piiEntities":[{"match":"MARKER-7f3a","type":"NAME","action":"ANONYMIZED"}]}}]}`)
	}))
	defer guard.Close()
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "cannot take MARKER-7f3a")
	}))
	defer collector.Close()

	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte(`
model_list:
  - model_name: gpt
    litellm_params: {model: openai/gpt-4o, api_base: `+provider.URL+`/v1, api_key: sk-up}
guardrails:
  - guardrail_name: g
    litellm_params: {guardrail: bedrock, mode: pre_call, guardrailIdentifier: x, guardrailVersion: "1", mask_request_content: true, aws_region_name: us-east-1,
      aws_access_key_id: a, aws_secret_access_key: b, aws_bedrock_runtime_endpoint: `+guard.URL+`}
general_settings: {master_key: sk-master}
litellm_settings: {callbacks: [otel, audit]}
callback_settings:
  audit: {callback_type: generic_api, endpoint: `+collector.URL+`, headers: {}, max_retries: 0}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LITELLM_SALT_KEY", "the salt")
	t.Setenv("CONFIG_FILE_PATH", "")
	for _, name := range []string{"OTEL_EXPORTER_OTLP_PROTOCOL", "OTEL_EXPORTER", "OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_ENDPOINT", "NO_PROXY", "HTTP_PROXY", "http_proxy"} {
		t.Setenv(name, "")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := exec.CommandContext(t.Context(), self, "proxy", "--config", config, "--host", "127.0.0.1", "--port", "0", "--log-level", "debug")
	program.Env = append(os.Environ(), asProgram+"=1")
	var stdout bytes.Buffer
	program.Stdout = &stdout
	pipe, err := program.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := program.Start(); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	addr, read := make(chan string, 1), make(chan struct{})
	go func() {
		defer close(read)
		in := bufio.NewReader(pipe)
		for {
			line, err := in.ReadString('\n')
			stderr.WriteString(line)
			var record struct{ Msg, Addr string }
			if json.Unmarshal([]byte(line), &record) == nil && record.Msg == "listening" {
				addr <- record.Addr
			}
			if err != nil {
				return
			}
		}
	}()
	var base string
	select {
	case a := <-addr:
		base = "http://" + a
	case <-read:
		_ = program.Wait()
		t.Fatalf("the program did not start: %s", stderr.String())
	case <-time.After(30 * time.Second):
		_ = program.Process.Kill()
		t.Fatal("the program does not listen")
	}

	send := func(method, path, key, body string) (int, string) {
		req, err := http.NewRequestWithContext(t.Context(), method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for name, v := range map[string]string{"Authorization": "Bearer " + key, "User-Agent": written, "X-Note": written, "X-Litellm-Tags": written,
			"X-Litellm-Trace-Id": written, "X-Litellm-Session-Id": written, "X-Litellm-Call-Id": written,
			"Traceparent": "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01", "Tracestate": "v=" + written} {
			req.Header.Set(name, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, string(b)
	}
	response := func(input, more string) string {
		return `{"model":"gpt","input":[{"role":"user","content":[{"type":"input_text","text":"` + input + ` MARKER-7f3a"}]}],"instructions":"MARKER-7f3a","user":"MARKER-7f3a",` +
			`"tools":[{"type":"function","name":"f","description":"MARKER-7f3a","parameters":{"MARKER-7f3a":1}}],"metadata":{"MARKER-7f3a":"MARKER-7f3a"},"litellm_metadata":{"tags":["MARKER-7f3a"]}` + more + `}`
	}
	for _, c := range []struct {
		name, method, path, key, body string
		status                        int
		says                          string
	}{
		{"whole", http.MethodPost, "/v1/responses", "sk-master", response("hi", ""), 200, "out " + written},
		{"stream", http.MethodPost, "/v1/responses", "sk-master", response("hi", `,"stream":true`), 200, "out " + written},
		{"provider error", http.MethodPost, "/v1/responses", "sk-master", response("please fail", ""), 400, "cannot read '" + written},
		{"broken stream", http.MethodPost, "/v1/responses", "sk-master", response("please break", `,"stream":true`), 200, ""},
		{"chat", http.MethodPost, "/v1/chat/completions", "sk-master", `{"model":"gpt","messages":[{"role":"user","content":"please fail MARKER-7f3a"}]}`, 400, written},
		{"masked", http.MethodPost, "/v1/responses", "sk-master", response("hi", `,"guardrails":["g","MARKER-7f3a"]`), 200, "out " + written},
		{"blocked", http.MethodPost, "/v1/responses", "sk-master", response("please block", `,"guardrails":["g","MARKER-7f3a"]`), 400, ""},
		{"unknown model", http.MethodPost, "/v1/responses", "sk-master", `{"model":"MARKER-7f3a","input":"MARKER-7f3a"}`, 0, ""},
		{"not JSON", http.MethodPost, "/v1/responses", "sk-master", `{"MARKER-7f3a`, 0, ""},
		{"unknown key", http.MethodPost, "/v1/responses", "sk-MARKER-7f3a", response("hi", ""), 401, ""},
		{"unknown answer", http.MethodGet, "/v1/responses/MARKER-7f3a", "sk-master", "", 0, ""},
		{"guardrail alone", http.MethodPost, "/guardrails/apply_guardrail", "sk-master", `{"guardrail_name":"g","text":"MARKER-7f3a"}`, 200, written},
	} {
		status, body := send(c.method, c.path, c.key, c.body)
		if c.status != 0 && status != c.status || !strings.Contains(body, c.says) || strings.Contains(body, "enc:v1:") {
			t.Errorf("%s: %d %s", c.name, status, body)
		}
	}
	if err := program.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-read
	if err := program.Wait(); err != nil {
		t.Logf("exit: %v", err)
	}

	for name, out := range map[string]string{"standard output": stdout.String(), "standard error": stderr.String()} {
		for line := range strings.Lines(out) {
			if i := strings.Index(strings.ToLower(line), "marker"); i >= 0 {
				t.Errorf("%s: …%s…", name, line[max(0, i-200):min(len(line), i+100)])
			}
		}
		readable := decrypted(t, out)
		if !strings.Contains(readable, written) || strings.Contains(readable, "enc:v1:") {
			t.Errorf("%s decrypted: %s", name, readable)
		}
		for line := range strings.Lines(readable) {
			if !json.Valid([]byte(line)) {
				t.Errorf("%s decrypted is not JSON: %s", name, line)
			}
		}
	}
	if spans := strings.Count(stdout.String(), `"Name":"litellm_request"`); spans < 10 {
		t.Errorf("%d spans printed: %s", spans, stdout.String())
	}
	if readable := decrypted(t, stdout.String()); strings.Contains(readable, "please block") || !strings.Contains(readable, callback.Blocked) {
		t.Error("the text of the blocked call is in the log")
	}
}

type panicking struct{}

func (panicking) LogSuccessEvent(_ context.Context, ev *callback.LogEvent) error {
	panic(fmt.Sprintf("cannot log %v", ev.Response))
}

// A panic quotes what it is about: that of a callback, and that of a handler, which net/http logs.
func TestPanicsAreEncrypted(t *testing.T) { //nolint:paralleltest // sets the program's logs
	before := slog.Default()
	t.Cleanup(func() {
		slog.SetDefault(before)
		log.SetOutput(os.Stderr)
	})
	out := &lockedBuffer{}
	cmd := &cobra.Command{}
	cmd.SetErr(out)
	o := &options{logLevel: "info"}
	logger, err := o.logger(cmd)
	if err != nil {
		t.Fatal(err)
	}
	logger.Error("before the key is known", "error", written)
	if !strings.Contains(out.String(), logseal.Unsealed) {
		t.Errorf("written without a key: %s", out.String())
	}
	t.Setenv("LITELLM_SALT_KEY", "the salt")
	o.sealer.SetSecret("the salt")

	m := callback.NewManager(logger)
	m.Add(panicking{}, callback.EventBoth)
	m.LogSuccess(t.Context(), &callback.LogEvent{Response: written})
	for _, of := range []string{"first of a call: ", "next of the call: "} {
		// a panic does not keep the next event of the call back
		m.LogSuccess(t.Context(), &callback.LogEvent{Request: &hook.Request{CallID: "a"}, Response: of + written})
	}
	if err := m.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- serveListener(ctx, logger, ln, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(written) }),
			func(context.Context) error { return nil })
	}()
	if resp, err := http.Get("http://" + ln.Addr().String()); err == nil {
		_ = resp.Body.Close()
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), written) {
		t.Errorf("written: %s", out.String())
	}
	readable := decrypted(t, out.String())
	for _, want := range []string{"cannot log " + written, "cannot log first of a call: " + written, "cannot log next of the call: " + written, "http: panic serving", `"library":"go"`} {
		if !strings.Contains(readable, want) {
			t.Errorf("%q is not in the log: %s", want, readable)
		}
	}
}

// A panic that ends the program is as unreadable as the rest, and is found: where it was, and, of one of the
// runtime's, what.
func TestLastPanicIsEncrypted(t *testing.T) {
	t.Setenv("LITELLM_SALT_KEY", "the salt")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte("general_settings: {master_key: sk-master}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for how, want := range map[string][]string{
		"goroutine": {`"panic_type":"*errors.errorString"`, "enc:v1:", "sealedlog_test.go:"},
		"index":     {`"panic_type":"runtime.boundsError (runtime error: index out of range [`, "enc:v1:", "sealedlog_test.go:"},
		"command":   {"enc:v1:", "cli.Execute"},
	} {
		var stdout, stderr bytes.Buffer
		program := exec.CommandContext(t.Context(), self, "proxy", "--config", config, "--host", "127.0.0.1", "--port", "0")
		program.Env = append(os.Environ(), asProgram+"="+how)
		program.Stdout, program.Stderr = &stdout, &stderr
		_ = program.Run()
		out := stdout.String() + stderr.String()
		if program.ProcessState.ExitCode() != 2 || strings.Contains(out, written) || strings.Count(out, "a goroutine panicked") != 1 {
			t.Errorf("%s: exit code %d: %s", how, program.ProcessState.ExitCode(), out)
		}
		for line := range strings.Lines(out) {
			if !json.Valid([]byte(line)) {
				t.Errorf("%s: written beside the log: %s", how, line)
			}
		}
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: no %q in %s", how, w, out)
			}
		}
		if how == "goroutine" && !strings.Contains(decrypted(t, out), "cannot end "+written) {
			t.Errorf("not in the log for who has the key: %s", out)
		}
	}
}

// A collector of OpenTelemetry that cannot be reached, or refuses the spans, is told by its address and the code.
func TestFailuresOfTheSpanExportSayWhereAndWhy(t *testing.T) { //nolint:paralleltest // sets the program's logs
	before := slog.Default()
	t.Cleanup(func() {
		slog.SetDefault(before)
		log.SetOutput(os.Stderr)
	})
	out := &lockedBuffer{}
	cmd := &cobra.Command{}
	cmd.SetErr(out)
	if _, err := (&options{logLevel: "info"}).logger(cmd); err != nil {
		t.Fatal(err)
	}
	spans := tracetest.SpanStubs{{Name: "s"}}.Snapshots()
	overHTTP, err := otlptracehttp.New(t.Context(), otlptracehttp.WithEndpointURL("http://127.0.0.1:1/"+url.PathEscape(written)), otlptracehttp.WithRetry(otlptracehttp.RetryConfig{}))
	if err != nil {
		t.Fatal(err)
	}
	overGRPC, err := otlptracegrpc.New(t.Context(), otlptracegrpc.WithEndpointURL("http://127.0.0.1:1"), otlptracegrpc.WithRetry(otlptracegrpc.RetryConfig{}))
	if err != nil {
		t.Fatal(err)
	}
	for exp, want := range map[sdktrace.SpanExporter][]string{
		overHTTP: {`"error_type":"syscall.Errno (connection refused)"`, `"error_at":"dial tcp 127.0.0.1:1"`},
		overGRPC: {`"error_code":"gRPC Unavailable"`},
	} {
		out.b.Reset()
		err := exp.ExportSpans(t.Context(), spans)
		if err == nil {
			t.Fatal("exported")
		}
		otel.Handle(err)
		for _, want := range append(want, `"library":"opentelemetry"`, `"level":"WARN"`) {
			if !strings.Contains(out.String(), want) || strings.Contains(out.String(), "7f3a") {
				t.Errorf("no %s in %s", want, out.String())
			}
		}
	}
}

// A failure at the end of a server that served calls is told without its text.
func TestStopErrorSaysNothingOfTheCalls(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out bytes.Buffer
	logger := slog.New(logseal.NewHandler(slog.NewJSONHandler(&out, nil), logseal.New("k")))
	failed := fmt.Errorf("not sent: %s", written)
	err := (&options{host: "127.0.0.1"}).serve(ctx, logger, http.NotFoundHandler(), func(context.Context) error { return failed })
	if err == nil || strings.Contains(err.Error(), written) || strings.Contains(out.String(), written) || !strings.Contains(out.String(), "enc:v1:") {
		t.Errorf("error %v, log %s", err, out.String())
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}
