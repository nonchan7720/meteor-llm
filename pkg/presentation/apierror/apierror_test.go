package apierror_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/apierror"
)

func TestOpenAIEnvelope(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		body   string
	}{
		{"guardrail block", &hook.HTTPError{StatusCode: 400, Detail: map[string]any{"error": "Violated guardrail policy", "x": 1}}, 400,
			`{"error":{"code":"400","message":"Violated guardrail policy","param":null,"provider_specific_fields":{"error":"Violated guardrail policy","x":1},"type":"invalid_request_error"}}`},
		{"string detail", &hook.HTTPError{StatusCode: 404, Detail: "Guardrail 'x' not found."}, 404,
			`{"error":{"code":"404","message":"Guardrail 'x' not found.","param":null,"type":"not_found_error"}}`},
		{"raised", &hook.GuardrailRaisedError{GuardrailName: "g", Message: "no"}, 400,
			`{"error":{"code":"400","message":"no","param":null,"type":"invalid_request_error"}}`},
		{"service", &hook.ServiceError{Service: "bedrock", StatusCode: 503, Message: "down"}, 503,
			`{"error":{"code":"503","message":"down","param":null,"type":"api_error"}}`},
		{"other", errors.New("boom"), 500,
			`{"error":{"code":"500","message":"boom","param":null,"type":"api_error"}}`},
		{"auth", apierror.Unauthorized("bad key"), 401,
			`{"error":{"code":"401","message":"bad key","param":null,"type":"auth_error"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			apierror.WriteOpenAI(w, tt.err)
			if w.Code != tt.status || w.Body.String() != tt.body+"\n" {
				t.Errorf("got %d %s", w.Code, w.Body.String())
			}
			if w.Header().Get("Content-Type") != "application/json" {
				t.Errorf("content type %q", w.Header().Get("Content-Type"))
			}
		})
	}
}

func TestAnthropicEnvelope(t *testing.T) {
	tests := []struct {
		err    error
		status int
		typ    string
	}{
		{&hook.HTTPError{StatusCode: 400, Detail: map[string]any{"error": map[string]any{"message": "nested"}}}, 400, "invalid_request_error"},
		{apierror.Unauthorized("bad key"), 401, "authentication_error"},
		{&hook.ServiceError{StatusCode: 429, Message: "slow"}, 429, "rate_limit_error"},
		{errors.New("boom"), 500, "api_error"},
	}
	for _, tt := range tests {
		w := httptest.NewRecorder()
		apierror.WriteAnthropic(w, tt.err)
		var body struct {
			Type  string `json:"type"`
			Error struct{ Type, Message string }
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if w.Code != tt.status || body.Type != "error" || body.Error.Type != tt.typ || body.Error.Message == "" {
			t.Errorf("%v: got %d %s", tt.err, w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	apierror.WriteAnthropic(w, &hook.HTTPError{StatusCode: 400, Detail: map[string]any{"error": map[string]any{"message": "nested"}}})
	if want := `{"error":{"message":"nested","type":"invalid_request_error"},"type":"error"}` + "\n"; w.Body.String() != want {
		t.Errorf("got %s", w.Body.String())
	}
}

func TestProviderErrorPassesThrough(t *testing.T) {
	err := &hook.ServiceError{Service: "openai", StatusCode: 429, Message: "slow", Body: []byte(`{"error":{"message":"slow"}}`),
		Header: map[string][]string{"Retry-After": {"3"}}}
	for _, write := range []func(http.ResponseWriter, error){apierror.WriteOpenAI, apierror.WriteAnthropic} {
		w := httptest.NewRecorder()
		write(w, err)
		if w.Code != 429 || w.Body.String() != `{"error":{"message":"slow"}}` || w.Header().Get("Retry-After") != "3" || w.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%d %s %v", w.Code, w.Body.String(), w.Header())
		}
	}
}
