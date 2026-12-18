package responsesbridge

import "testing"

// TestFailureCode follows LiteLLM's _status_error_code (proxy/common_utils/responses_stream_errors.py).
func TestFailureCode(t *testing.T) {
	for status, want := range map[int]string{
		400: "invalid_request_error", 401: "authentication_error", 403: "permission_error", 404: "not_found_error",
		408: "request_timeout", 424: "invalid_request_error", 429: "rate_limit_exceeded", 500: "server_error",
		503: "server_error", 200: "server_error",
	} {
		if got := rbFailureCode(status); got != want {
			t.Errorf("rbFailureCode(%d) = %q, want %q", status, got, want)
		}
	}
}
