package otel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// defaultExportTimeout is the exporter's own default.
const defaultExportTimeout = 10 * time.Second

// newHTTPClient is the client of the OTLP/HTTP exporter. It follows no redirect, as the exporter
// LiteLLM uses does not, so the headers (OTEL_HEADERS), which may hold credentials, stay with the
// collector. A redirected export fails.
//
// The exporter applies OTEL_EXPORTER_OTLP_TIMEOUT, _CERTIFICATE, _CLIENT_CERTIFICATE and _CLIENT_KEY,
// and their TRACES_ forms, only to a client it makes itself, so they are read here. It still warns of
// the values it cannot use, which are ignored.
func newHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig()
	return &http.Client{
		Transport:     transport,
		Timeout:       exportTimeout(),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// exportTimeout is in milliseconds in the environment; 0 is no timeout.
func exportTimeout() time.Duration {
	timeout := defaultExportTimeout
	for _, name := range []string{"TIMEOUT", "TRACES_TIMEOUT"} {
		ms, err := strconv.ParseInt(otlpEnv(name), 10, 64)
		if err == nil && ms >= 0 && ms <= math.MaxInt64/int64(time.Millisecond) {
			timeout = time.Duration(ms) * time.Millisecond
		}
	}
	return timeout
}

// tlsConfig is nil when the environment names no usable certificate.
func tlsConfig() *tls.Config {
	var cfg tls.Config
	for _, signal := range []string{"", "TRACES_"} {
		if pem, err := os.ReadFile(otlpEnv(signal + "CERTIFICATE")); err == nil {
			if pool := x509.NewCertPool(); pool.AppendCertsFromPEM(pem) {
				cfg.RootCAs = pool
			}
		}
		if crt, err := tls.LoadX509KeyPair(otlpEnv(signal+"CLIENT_CERTIFICATE"), otlpEnv(signal+"CLIENT_KEY")); err == nil {
			cfg.Certificates = []tls.Certificate{crt}
		}
	}
	if cfg.RootCAs == nil && cfg.Certificates == nil {
		return nil
	}
	return &cfg
}

func otlpEnv(name string) string {
	return strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_" + name))
}

// timedExporter bounds an export with its retries, as the exporter does with a client of its own.
type timedExporter struct {
	sdktrace.SpanExporter
	timeout time.Duration
}

func (e timedExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if e.timeout == 0 {
		return e.SpanExporter.ExportSpans(ctx, spans)
	}
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	return e.SpanExporter.ExportSpans(ctx, spans)
}
