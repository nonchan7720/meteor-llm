package cli

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestSecured: every response has the headers of LiteLLM's SecurityHeadersMiddleware, and
// Strict-Transport-Security only when LITELLM_ENABLE_HSTS asks for it.
func TestSecured(t *testing.T) {
	for enabled, hsts := range map[string]string{"": "", "false": "", "True": "max-age=31536000; includeSubDomains"} {
		t.Setenv(envEnableHSTS, enabled)
		w := httptest.NewRecorder()
		secured(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/nothing", nil))
		for k, want := range map[string]string{
			"X-Frame-Options": "DENY", "Content-Security-Policy": "frame-ancestors 'none'",
			"X-Content-Type-Options": "nosniff", "Strict-Transport-Security": hsts,
		} {
			if got := w.Header().Get(k); got != want {
				t.Errorf("%s=%q: %s is %q, want %q", envEnableHSTS, enabled, k, got, want)
			}
		}
	}
}
