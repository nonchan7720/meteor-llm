package handler

import (
	"net/http"
	"strings"
)

// keyHeaders are the headers a key may come in, in the order they are read (LiteLLM's).
var keyHeaders = []string{"x-litellm-api-key", "Authorization", "x-api-key", "api-key"}

// APIKey is the key r carries, without a "Bearer " prefix.
func APIKey(r *http.Request) string {
	for _, h := range keyHeaders {
		v := strings.TrimSpace(r.Header.Get(h))
		if v == "" {
			continue
		}
		if len(v) >= 7 && strings.EqualFold(v[:7], "bearer ") {
			v = strings.TrimSpace(v[7:])
		}
		return v
	}
	return ""
}
