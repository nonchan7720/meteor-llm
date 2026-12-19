package otel

import "testing"

// An endpoint without an exporter sends OTLP/HTTP, as LiteLLM's OpenTelemetryConfig infers.
func TestExporterFollowsTheEndpoint(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ exporter, endpoint, want string }{
		{"", "", "console"},
		{"console", "", "console"},
		{"", "http://collector:4318", "otlp_http"},
		{"console", "http://collector:4318", "otlp_http"},
		{"otlp_grpc", "http://collector:4317", "otlp_grpc"},
	} {
		if got := exporterName(c.exporter, c.endpoint); got != c.want {
			t.Errorf("exporter %q endpoint %q: %s, want %s", c.exporter, c.endpoint, got, c.want)
		}
	}
}
