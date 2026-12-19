package handler_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/presentation/handler"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"
)

func TestCredential(t *testing.T) {
	t.Parallel()
	// LiteLLM's get_api_key: the headers in its order, and its reading of Authorization
	for _, tt := range []struct {
		headers map[string]string
		want    auth.Credential
	}{
		{map[string]string{"Authorization": "Bearer sk-2"}, auth.Credential{Key: "sk-2", Presented: true}},
		{map[string]string{"Authorization": "bearer sk-2"}, auth.Credential{Key: "sk-2", Presented: true}},
		{map[string]string{"Authorization": "BEARER  sk-2 "}, auth.Credential{Key: "sk-2", Presented: true}},
		{map[string]string{"Authorization": "Basic sk-2"}, auth.Credential{Key: "sk-2", Presented: true}},
		// without a scheme the key is not read: a malformed key
		{map[string]string{"Authorization": "sk-2"}, auth.Credential{Presented: true}},
		{map[string]string{"Authorization": "Bearer "}, auth.Credential{Presented: true}},
		{map[string]string{"Authorization": "AWS4-HMAC-SHA256 Credential=Bearer sk-2/20261216/us-east-1/bedrock/aws4_request, SignedHeaders=host"}, auth.Credential{Key: "sk-2", Presented: true}},
		{map[string]string{"Authorization": "AWS4-HMAC-SHA256 Credential=AKIA1/20261216/us-east-1/bedrock/aws4_request"}, auth.Credential{Key: "AKIA1", Presented: true}},
		{map[string]string{"x-api-key": "sk-2"}, auth.Credential{Key: "sk-2", Presented: true}},
		{map[string]string{"api-key": "sk-2"}, auth.Credential{Key: "sk-2", Presented: true}},
		{map[string]string{"x-goog-api-key": "sk-2"}, auth.Credential{Key: "sk-2", Presented: true}},
		{map[string]string{"Ocp-Apim-Subscription-Key": "sk-2"}, auth.Credential{Key: "sk-2", Presented: true}},
		// x-litellm-api-key is read with or without a scheme
		{map[string]string{"x-litellm-api-key": "Bearer sk-2"}, auth.Credential{Key: "sk-2", Presented: true}},
		{map[string]string{"x-litellm-api-key": "sk-2"}, auth.Credential{Key: "sk-2", Presented: true}},
		// the order: x-litellm-api-key, Authorization, API-Key, x-api-key
		{map[string]string{"x-litellm-api-key": "sk-1", "Authorization": "Bearer sk-2"}, auth.Credential{Key: "sk-1", Presented: true}},
		{map[string]string{"Authorization": "Bearer sk-2", "api-key": "sk-3"}, auth.Credential{Key: "sk-2", Presented: true}},
		{map[string]string{"api-key": "sk-3", "x-api-key": "sk-4"}, auth.Credential{Key: "sk-3", Presented: true}},
		// an empty Authorization is not there
		{map[string]string{"Authorization": "", "x-api-key": "sk-4"}, auth.Credential{Key: "sk-4", Presented: true}},
		{map[string]string{}, auth.Credential{}},
	} {
		r := httptest.NewRequest("POST", "/", nil)
		for k, v := range tt.headers {
			r.Header.Set(k, v)
		}
		if got := handler.KeyCredential(r); got != tt.want {
			t.Errorf("%v: %+v, want %+v", tt.headers, got, tt.want)
		}
	}
}

func TestCredentialEmptyHeaders(t *testing.T) {
	t.Parallel()
	// FastAPI's APIKeyHeader reads an empty header as none
	for _, h := range []string{"x-litellm-api-key", "Authorization", "API-Key", "x-api-key"} {
		r := httptest.NewRequest("POST", "/", nil)
		r.Header[http.CanonicalHeaderKey(h)] = []string{""}
		r.Header.Set("x-goog-api-key", "sk-5")
		if got := handler.KeyCredential(r); got != (auth.Credential{Key: "sk-5", Presented: true}) {
			t.Errorf("%s: %+v", h, got)
		}
	}
}
