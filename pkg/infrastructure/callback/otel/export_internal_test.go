package otel

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func unsetEnv(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		t.Setenv(n, "")
		_ = os.Unsetenv(n)
	}
}

// The resource of each environment, as LiteLLM's _get_litellm_resource makes it: a variable set to an
// empty text is used as it is.
func TestResourceFromEnv(t *testing.T) {
	unknown := "unknown_service:" + filepath.Base(os.Args[0])
	for _, c := range []struct {
		env                       map[string]string
		service, environment, mID string
	}{
		{nil, "litellm", "production", "litellm"},
		{map[string]string{"OTEL_SERVICE_NAME": ""}, unknown, "production", ""},
		{map[string]string{"OTEL_SERVICE_NAME": "", "OTEL_MODEL_ID": "m"}, unknown, "production", "m"},
		{map[string]string{"OTEL_SERVICE_NAME": "s", "OTEL_MODEL_ID": ""}, "s", "production", "s"},
		{map[string]string{"OTEL_SERVICE_NAME": "s", "OTEL_ENVIRONMENT_NAME": ""}, "s", "", "s"},
		{map[string]string{"OTEL_SERVICE_NAME": "", "OTEL_RESOURCE_ATTRIBUTES": "service.name=ra,model_id=mm"}, "ra", "production", "mm"},
		{map[string]string{"OTEL_SERVICE_NAME": "s", "OTEL_RESOURCE_ATTRIBUTES": "service.name=ra,deployment.environment="}, "s", "", "s"},
		{map[string]string{"OTEL_RESOURCE_ATTRIBUTES": "service.name=ra"}, "ra", "production", "litellm"},
	} {
		t.Run(fmt.Sprint(c.env), func(t *testing.T) {
			unsetEnv(t, "OTEL_SERVICE_NAME", "OTEL_MODEL_ID", "OTEL_ENVIRONMENT_NAME", "OTEL_RESOURCE_ATTRIBUTES")
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			res, err := newResource()
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, a := range res.Attributes() {
				got[string(a.Key)] = a.Value.AsString()
			}
			if got["service.name"] != c.service || got["deployment.environment"] != c.environment || got["model_id"] != c.mID {
				t.Errorf("resource %v, want %q %q %q", got, c.service, c.environment, c.mID)
			}
		})
	}
}

// Where the spans go when a variable is empty: an empty protocol hides OTEL_EXPORTER and prints them,
// an empty OTEL_EXPORTER_OTLP_ENDPOINT hides OTEL_ENDPOINT, empty headers hide OTEL_HEADERS.
func TestExporterFromEnv(t *testing.T) {
	var calls []string
	ts := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path+" "+r.Header.Get("x-key"))
	}))
	defer ts.Close()
	for name, c := range map[string]struct {
		env  map[string]string
		want string
		fail bool
	}{
		"sent":           {map[string]string{"OTEL_EXPORTER": "otlp_http", "OTEL_ENDPOINT": ts.URL, "OTEL_HEADERS": "x-key=k"}, "[/v1/traces k]", false},
		"empty protocol": {map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "", "OTEL_EXPORTER": "otlp_http", "OTEL_ENDPOINT": ts.URL}, "[]", false},
		"empty exporter": {map[string]string{"OTEL_EXPORTER": "", "OTEL_ENDPOINT": ts.URL}, "[]", false},
		"empty headers": {map[string]string{"OTEL_EXPORTER": "otlp_http", "OTEL_ENDPOINT": ts.URL, "OTEL_EXPORTER_OTLP_HEADERS": "",
			"OTEL_HEADERS": "x-key=k"}, "[/v1/traces ]", false},
		"empty endpoint, gRPC": {map[string]string{"OTEL_EXPORTER": "otlp_grpc", "OTEL_ENDPOINT": ts.URL, "OTEL_EXPORTER_OTLP_ENDPOINT": ""}, "[]", true},
	} {
		t.Run(name, func(t *testing.T) {
			unsetEnv(t, "OTEL_EXPORTER_OTLP_PROTOCOL", "OTEL_EXPORTER", "OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_ENDPOINT",
				"OTEL_EXPORTER_OTLP_HEADERS", "OTEL_HEADERS", tracesEndpointEnv)
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			calls = nil
			exp, err := exporterFromEnv(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err = exp.ExportSpans(ctx, []sdktrace.ReadOnlySpan{tracetest.SpanStub{Name: "s"}.Snapshot()})
			if (err != nil) != c.fail || fmt.Sprint(calls) != c.want {
				t.Errorf("sent %v (%v), want %s", calls, err, c.want)
			}
			_ = exp.Shutdown(context.Background())
		})
	}
}

// An endpoint with the default exporter sends OTLP/HTTP, as LiteLLM's OpenTelemetryConfig infers.
func TestExporterFollowsTheEndpoint(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ exporter, endpoint, want string }{
		{"", "", ""},
		{"console", "", "console"},
		{"", "http://collector:4318", ""},
		{"console", "http://collector:4318", "otlp_http"},
		{"otlp_grpc", "http://collector:4317", "otlp_grpc"},
	} {
		if got := exporterName(c.exporter, c.endpoint); got != c.want {
			t.Errorf("exporter %q endpoint %q: %s, want %s", c.exporter, c.endpoint, got, c.want)
		}
	}
}
