package handler_test

import (
	"net/http/httptest"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/presentation/handler"
)

func TestAPIKey(t *testing.T) {
	for _, h := range []struct{ name, value, want string }{
		{"Authorization", "Bearer sk-2", "sk-2"},
		{"Authorization", "bearer  sk-2 ", "sk-2"},
		{"x-api-key", "sk-2", "sk-2"},
		{"api-key", "sk-2", "sk-2"},
		{"x-litellm-api-key", "Bearer sk-2", "sk-2"},
		{"Authorization", "Bearer ", "Bearer"},
	} {
		r := httptest.NewRequest("POST", "/", nil)
		r.Header.Set(h.name, h.value)
		if got := handler.APIKey(r); got != h.want {
			t.Errorf("%s %q: %q", h.name, h.value, got)
		}
	}
	if got := handler.APIKey(httptest.NewRequest("POST", "/", nil)); got != "" {
		t.Errorf("no header: %q", got)
	}
}
