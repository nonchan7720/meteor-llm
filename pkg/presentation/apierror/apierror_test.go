package apierror_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/apierror"
)

// TestInternalErrorIsLoggedNotShown: an error that is none of the proxy's (a database failure, ...)
// reaches the client as a bare 500, whoever the client is, and its text goes to the log.
func TestInternalErrorIsLoggedNotShown(t *testing.T) {
	var log bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	err := fmt.Errorf("look up the api key: %w", errors.New("dial tcp 10.0.0.5:5432: connect: connection refused"))
	for _, write := range []func(http.ResponseWriter, error){apierror.WriteOpenAI, apierror.WriteAnthropic} {
		log.Reset()
		w := httptest.NewRecorder()
		write(w, err)
		if w.Code != 500 || strings.Contains(w.Body.String(), "10.0.0.5") || !strings.Contains(w.Body.String(), "Internal Server Error") {
			t.Errorf("got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(log.String(), "10.0.0.5") {
			t.Errorf("log %q", log.String())
		}
	}
}

func TestOpenAIEnvelope(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		body   string
	}{
		{"guardrail block", &hook.HTTPError{StatusCode: 400, Detail: map[string]any{"error": "Violated guardrail policy", "x": 1}}, 400,
			`{"error":{"code":"400","message":"Violated guardrail policy","param":null,"provider_specific_fields":{"error":"Violated guardrail policy","x":1},"type":"invalid_request_error"}}`},
		{"param", &hook.HTTPError{StatusCode: 400, Detail: "no verbosity", Param: "text.verbosity"}, 400,
			`{"error":{"code":"400","message":"no verbosity","param":"text.verbosity","type":"invalid_request_error"}}`},
		{"string detail", &hook.HTTPError{StatusCode: 404, Detail: "Guardrail 'x' not found."}, 404,
			`{"error":{"code":"404","message":"Guardrail 'x' not found.","param":null,"type":"invalid_request_error"}}`},
		{"forbidden", &hook.HTTPError{StatusCode: 403, Detail: "not yours"}, 403,
			`{"error":{"code":"403","message":"not yours","param":null,"type":"permission_error"}}`},
		{"raised", &hook.GuardrailRaisedError{GuardrailName: "g", Message: "no"}, 400,
			`{"error":{"code":"400","message":"no","param":null,"type":"invalid_request_error"}}`},
		// a provider's failure is typed as LiteLLM's proxy types it (openai_error_type): by the type its
		// exception carries, else by its status
		{"service", &hook.ServiceError{Service: "bedrock", StatusCode: 503, Message: "down"}, 503,
			`{"error":{"code":"503","message":"down","param":null,"type":"internal_server_error"}}`},
		{"service 401", &hook.ServiceError{Service: "bedrock", StatusCode: 401, Message: "no"}, 401,
			`{"error":{"code":"401","message":"no","param":null,"type":"authentication_error"}}`},
		{"service 404", &hook.ServiceError{Service: "bedrock", StatusCode: 404, Message: "no"}, 404,
			`{"error":{"code":"404","message":"no","param":null,"type":"invalid_request_error"}}`},
		{"service typed", &hook.ServiceError{Service: "azure", StatusCode: 400, Message: "no", Type: "invalid_request_error"}, 400,
			`{"error":{"code":"400","message":"no","param":null,"type":"invalid_request_error"}}`},
		{"rate limit", &hook.ServiceError{Service: "anthropic", StatusCode: 429, Message: "slow", Class: "RateLimitError", Type: "rate_limit_error"}, 429,
			`{"error":{"code":"429","message":"slow","param":null,"type":"throttling_error"}}`},
		{"internal", &hook.ServiceError{Service: "anthropic", StatusCode: 500, Message: "down", Class: "InternalServerError"}, 500,
			`{"error":{"code":"500","message":"down","param":null,"type":"internal_server_error"}}`},
		{"failed in the proxy", &hook.HTTPError{StatusCode: 500, Class: "APIConnectionError", Detail: "bad"}, 500,
			`{"error":{"code":"500","message":"bad","param":null,"type":"internal_server_error"}}`},
		{"failed on a field's shape", &hook.HTTPError{StatusCode: 500, ClientStatus: 400, Class: "APIConnectionError", Detail: "bad"}, 400,
			`{"error":{"code":"400","message":"bad","param":null,"type":"invalid_request_error"}}`},
		{"other", errors.New("boom"), 500,
			`{"error":{"code":"500","message":"Internal Server Error","param":null,"type":"api_error"}}`},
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
		{&hook.HTTPError{StatusCode: 402, Detail: "no budget"}, 402, "billing_error"},
		{&hook.HTTPError{StatusCode: 408, Detail: "slow"}, 408, "api_error"},
		{&hook.HTTPError{StatusCode: 409, Detail: "taken"}, 409, "conflict_error"},
		{&hook.HTTPError{StatusCode: 422, Detail: "bad"}, 422, "invalid_request_error"},
		{&hook.ServiceError{StatusCode: 504, Message: "no answer"}, 504, "timeout_error"},
		{&hook.ServiceError{StatusCode: 529, Message: "busy"}, 529, "overloaded_error"},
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

// TestAnthropicErrorText: a failure whose message is an Anthropic error body is answered with that
// body, and one that quotes such a body keeps its details.
func TestAnthropicErrorText(t *testing.T) {
	const quoted = `{"type": "error", "error": {"type": "not_found_error", "message": "gone", "details": {"error_code": "thread_not_found"}}}`
	for _, tt := range []struct{ detail, want string }{
		{quoted, `{"error":{"details":{"error_code":"thread_not_found"},"message":"gone","type":"not_found_error"},"type":"error"}`},
		{"upstream said " + quoted, `{"error":{"details":{"error_code":"thread_not_found"},"message":` +
			strconv.Quote("upstream said "+quoted) + `,"type":"invalid_request_error"},"type":"error"}`},
	} {
		w := httptest.NewRecorder()
		apierror.WriteAnthropic(w, &hook.HTTPError{StatusCode: 400, Detail: tt.detail})
		if w.Body.String() != tt.want+"\n" {
			t.Errorf("%s: got %s", tt.detail, w.Body.String())
		}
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

func TestProxyError(t *testing.T) {
	status, body := apierror.OpenAIBody(fmt.Errorf("wrapped: %w", &hook.ProxyError{StatusCode: 404, Message: "Key not found in database", Type: "not_found_error", Param: "key"}))
	e := body["error"].(map[string]any)
	if status != 404 || e["message"] != "Key not found in database" || e["type"] != "not_found_error" || e["param"] != "key" || e["code"] != "404" {
		t.Errorf("OpenAIBody = %d %v", status, body)
	}
	// without a type, the status's
	_, body = apierror.OpenAIBody(&hook.ProxyError{StatusCode: 401, Message: "no"})
	if e := body["error"].(map[string]any); e["type"] != "auth_error" || e["param"] != nil {
		t.Errorf("OpenAIBody = %v", body)
	}
}

// The provider's own error response is passed on, typed as the exception LiteLLM raises for it when
// that exception carries its own type.
func TestOpenAIProviderErrorType(t *testing.T) {
	tests := []struct {
		name, class, body, want string
	}{
		{"internal", "InternalServerError", `{"error":{"message":"down","type":"server_error","param":null,"code":null}}`,
			`{"error":{"code":null,"message":"down","param":null,"type":"internal_server_error"}}`},
		{"rate limit", "RateLimitError", `{"error":{"message":"slow","type":"requests","code":"rate_limit_exceeded"}}`,
			`{"error":{"code":"rate_limit_exceeded","message":"slow","type":"throttling_error"}}`},
		{"bad request", "BadRequestError", `{"error":{"message":"no","type":"invalid_request_error"}}`,
			`{"error":{"message":"no","type":"invalid_request_error"}}`},
		{"not json", "InternalServerError", `upstream down`, `upstream down`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			apierror.WriteOpenAI(w, &hook.ServiceError{Service: "openai", StatusCode: 500, Class: tt.class, Body: []byte(tt.body)})
			if w.Body.String() != tt.want {
				t.Errorf("got %s", w.Body.String())
			}
		})
	}
}
