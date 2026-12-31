package otel_test

import (
	"cmp"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	otelapi "go.opentelemetry.io/otel"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/otel"
)

// export sends one span to endpoint through the exporter of the environment.
func export(t *testing.T, endpoint string) {
	t.Helper()
	for k, v := range map[string]string{
		"OTEL_EXPORTER": "otlp_http", "OTEL_ENDPOINT": endpoint, "OTEL_HEADERS": "x-api-key=k",
		"OTEL_EXPORTER_OTLP_ENDPOINT": "", "OTEL_EXPORTER_OTLP_PROTOCOL": "", "OTEL_EXPORTER_OTLP_HEADERS": "",
	} {
		t.Setenv(k, v)
	}
	l, err := otel.New(nil, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err := l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: payload()}); err != nil {
		t.Fatal(err)
	}
	_ = l.Close(t.Context())
}

// A redirect is not followed, as LiteLLM's exporter does not: the headers stay with the collector.
func TestRedirect(t *testing.T) {
	var elsewhere, collector atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	from := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") == "k" {
			collector.Add(1)
		}
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer from.Close()
	export(t, from.URL)
	if collector.Load() != 1 || elsewhere.Load() != 0 {
		t.Errorf("collector %d, elsewhere %d", collector.Load(), elsewhere.Load())
	}
}

// The certificates of the environment are used: the collector's authority, and the client's own.
func TestCertificates(t *testing.T) {
	var got atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if len(r.TLS.PeerCertificates) == 1 {
			got.Add(1)
		}
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	srv.StartTLS()
	defer srv.Close()
	key, err := x509.MarshalPKCS8PrivateKey(srv.TLS.Certificates[0].PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, block := range map[string]*pem.Block{
		"crt": {Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}, "key": {Type: "PRIVATE KEY", Bytes: key},
	} {
		if err := os.WriteFile(filepath.Join(dir, name), pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", filepath.Join(dir, "crt"))
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_CLIENT_CERTIFICATE", filepath.Join(dir, "crt"))
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_CLIENT_KEY", filepath.Join(dir, "key"))
	export(t, srv.URL)
	if got.Load() != 1 {
		t.Errorf("exports: %d", got.Load())
	}
}

// OpenTelemetry logs the errors of an export and of its start itself: they never quote a credential of the
// collector.
func TestCredentialsInTheLog(t *testing.T) {
	answers := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not for "+r.Header.Get("X-Api-Key"), http.StatusForbidden)
	}))
	defer answers.Close()
	closed := httptest.NewServer(nil)
	closed.Close()
	var (
		mu  sync.Mutex
		log strings.Builder
	)
	defer otelapi.SetErrorHandler(otelapi.GetErrorHandler())
	otelapi.SetErrorHandler(otelapi.ErrorHandlerFunc(func(err error) {
		mu.Lock()
		defer mu.Unlock()
		log.WriteString(err.Error() + "\n")
	}))
	host := strings.TrimPrefix(closed.URL, "http://")
	t.Setenv("OTEL_EXPORTER_OTLP_TIMEOUT", "300")
	for name, c := range map[string]struct{ exporter, endpoint, headers string }{
		"HTTP, an answer":     {"otlp_http", strings.Replace(answers.URL, "://", "://url-user:url-pass@", 1) + "/?token=url-token", ""},
		"HTTP, no connection": {"otlp_http", "http://url-user:url-pass@" + host + "/?token=url-token", ""},
		"gRPC":                {"otlp_grpc", "http://url-user:url-pass@" + host + "/?token=url-token", ""},
		"gRPC, no scheme":     {"otlp_grpc", "url-user:url-pass@" + host, ""},
		"gRPC, a resolver":    {"otlp_grpc", "passthrough:///url-user:url-pass@" + host + "?token=url-token", ""},
		"gRPC, no target":     {"otlp_grpc", "unix://url-user:url-pass@" + host + "/x?token=url-token", ""},
		"HTTP, no header":     {"otlp_http", "http://" + host, "Authorization: Bearer header-key=="},
		"gRPC, no header":     {"otlp_grpc", "http://" + host, "Authorization: Bearer header-key=="},
	} {
		t.Run(name, func(t *testing.T) {
			mu.Lock()
			log.Reset()
			mu.Unlock()
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
			t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "")
			t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "")
			t.Setenv("OTEL_EXPORTER", c.exporter)
			t.Setenv("OTEL_ENDPOINT", c.endpoint)
			// the space is not sent; a name that is none is quoted by the error of the request
			t.Setenv("OTEL_HEADERS", cmp.Or(c.headers, "x-api-key=header-key , x-b=c"))
			var got string
			l, err := otel.New(nil, slog.Default())
			if err != nil {
				got = err.Error()
			} else {
				_ = l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: payload()})
				if err := l.Close(t.Context()); err != nil {
					got = err.Error()
				}
				mu.Lock()
				got += log.String()
				mu.Unlock()
			}
			for _, secret := range []string{"url-user", "url-pass", "url-token", "header-key"} {
				if strings.Contains(got, secret) {
					t.Errorf("%s in %s", secret, got)
				}
			}
			if got == "" {
				t.Error("no error")
			}
		})
	}
}

// The timeout of the environment bounds an export and its retries.
func TestTimeout(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-stop }))
	defer srv.Close()
	defer close(stop)
	t.Setenv("OTEL_EXPORTER_OTLP_TIMEOUT", "60000")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_TIMEOUT", "100")
	start := time.Now()
	export(t, srv.URL)
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("gave up after %s", d)
	}
}
