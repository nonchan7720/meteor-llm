package auth_test

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http/httptest"
	"testing"

	"github.com/nonchan7720/meteor-llm/internal/auth"
)

func TestAuthenticate(t *testing.T) {
	a := auth.New([]string{"sk-1", "sk-2"})
	sum := sha256.Sum256([]byte("sk-2"))
	for _, h := range []struct{ name, value string }{
		{"Authorization", "Bearer sk-2"},
		{"Authorization", "bearer sk-2"},
		{"x-api-key", "sk-2"},
		{"api-key", "sk-2"},
		{"x-litellm-api-key", "Bearer sk-2"},
	} {
		r := httptest.NewRequest("POST", "/", nil)
		r.Header.Set(h.name, h.value)
		got, err := a.Authenticate(r)
		if err != nil {
			t.Errorf("%s: %v", h.name, err)
			continue
		}
		if got.APIKeyHash != hex.EncodeToString(sum[:]) {
			t.Errorf("%s: hash %q", h.name, got.APIKeyHash)
		}
	}
	for _, v := range []string{"", "Bearer sk-3", "Bearer ", "sk-1x"} {
		r := httptest.NewRequest("POST", "/", nil)
		if v != "" {
			r.Header.Set("Authorization", v)
		}
		if _, err := a.Authenticate(r); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

func TestNoMasterKeyAllowsAll(t *testing.T) {
	a := auth.New(nil)
	if a.Enabled() {
		t.Error("enabled without keys")
	}
	if _, err := a.Authenticate(httptest.NewRequest("POST", "/", nil)); err != nil {
		t.Error(err)
	}
}
