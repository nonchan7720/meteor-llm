package llm_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// A provider's error gets the class LiteLLM maps it to: by what its body says, then by its status.
func TestProviderErrorClass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		provider llm.Provider
		status   int
		body     string
		want     string
	}{
		{"openai context window", llm.ProviderOpenAI, 400, `{"error":{"message":"This model's maximum context length is 8192 tokens.","code":"context_length_exceeded"}}`, "ContextWindowExceededError"},
		{"openai rate limit phrase on a 400", llm.ProviderOpenAI, 400, `{"error":{"message":"Rate limit reached"}}`, "RateLimitError"},
		{"openai bare 429 in a 400 is no rate limit", llm.ProviderOpenAI, 400, `{"error":{"message":"token 429 is invalid"}}`, "BadRequestError"},
		{"openai content policy", llm.ProviderOpenAI, 400, `{"error":{"type":"invalid_request_error","code":"content_policy_violation","message":"no"}}`, "ContentPolicyViolationError"},
		{"openai model not found", llm.ProviderOpenAI, 404, `{"error":{"type":"invalid_request_error","code":"model_not_found"}}`, "NotFoundError"},
		{"openai 500", llm.ProviderOpenAI, 500, `{"error":{"message":"oops"}}`, "InternalServerError"},
		{"openai 503", llm.ProviderOpenAI, 503, `{}`, "ServiceUnavailableError"},
		{"anthropic prompt too long", llm.ProviderAnthropic, 400, `{"type":"error","error":{"message":"prompt is too long: 210000 tokens > 200000 maximum"}}`, "ContextWindowExceededError"},
		{"anthropic overloaded", llm.ProviderAnthropic, 529, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, "InternalServerError"},
		{"anthropic content filter", llm.ProviderAnthropic, 400, `{"error":{"message":"Output blocked by content filtering policy"}}`, "ContentPolicyViolationError"},
		{"anthropic 401", llm.ProviderAnthropic, 401, `{}`, "AuthenticationError"},
		{"anthropic 504", llm.ProviderAnthropic, 504, `{}`, "Timeout"},
		{"403", llm.ProviderOpenAI, 403, `{}`, "PermissionDeniedError"},
		{"openai 422", llm.ProviderOpenAI, 422, `{}`, "BadRequestError"},
		{"openai 520", llm.ProviderOpenAI, 520, `{}`, "APIError"},
		{"openai 529", llm.ProviderOpenAI, 529, `{}`, "APIError"},
		{"anthropic 402", llm.ProviderAnthropic, 402, `{}`, "PaymentRequiredError"},
		{"anthropic 409", llm.ProviderAnthropic, 409, `{}`, "BadRequestError"},
		{"anthropic 422", llm.ProviderAnthropic, 422, `{}`, "BadRequestError"},
		{"anthropic 501", llm.ProviderAnthropic, 501, `{}`, "APIError"},
		{"anthropic 503", llm.ProviderAnthropic, 503, `{}`, "ServiceUnavailableError"},
		{"anthropic 529 of another type", llm.ProviderAnthropic, 529, `{}`, "InternalServerError"},
		{"402", llm.ProviderOpenAI, 402, `{}`, "APIError"},
		// TypeSafe's, mapped by status: a 422 as a bad request, a 529 to no class of its own
		{"typesafe 422", llm.ProviderTypeSafe, 422, `{"detail":[{"type":"value_error","loc":["body"],"msg":"bad"}]}`, "BadRequestError"},
		{"typesafe 529", llm.ProviderTypeSafe, 529, `{"detail":{"error_type":"overloaded_error","message":"busy"}}`, "APIError"},
		{"typesafe 429", llm.ProviderTypeSafe, 429, `{"detail":{"error_type":"rate_limit_error","message":"slow"}}`, "RateLimitError"},
		{"typesafe 502", llm.ProviderTypeSafe, 502, `{}`, "BadGatewayError"},
	} {
		if got := llm.ProviderErrorClass(tc.provider, tc.status, tc.body); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// What the text of an OpenAI error says comes before its status, and may change it.
func TestMapProviderError(t *testing.T) {
	t.Parallel()
	invalid := `{"error":{"message":"m","type":"invalid_request_error"}}`
	for _, tc := range []struct {
		provider   llm.Provider
		status     int
		text       string
		want       string
		wantStatus int
	}{
		{llm.ProviderOpenAI, 401, invalid, "AuthenticationError", 401},
		{llm.ProviderOpenAI, 404, invalid, "NotFoundError", 404},
		{llm.ProviderOpenAI, 429, invalid, "BadRequestError", 429},
		{llm.ProviderOpenAI, 429, "Error code: 429 - " + invalid, "RateLimitError", 429},
		{llm.ProviderOpenAI, 503, invalid, "BadRequestError", 503},
		{llm.ProviderOpenAI, 503, `{"error":{"message":"Incorrect API key provided","type":"invalid_request_error"}}`, "ServiceUnavailableError", 503},
		{llm.ProviderOpenAI, 400, "Rate limit reached", "RateLimitError", 429},
		{llm.ProviderOpenAI, 400, "Request too large", "RateLimitError", 429},
		{llm.ProviderOpenAI, 500, "A timeout occurred", "Timeout", 408},
		{llm.ProviderOpenAI, 500, "the reasoning could not be verified", "BadRequestError", 500},
		{llm.ProviderOpenAI, 400, "Web server is returning an unknown error", "InternalServerError", 500},
		{llm.ProviderOpenAI, 400, "The server had an error processing your request.", "InternalServerError", 500},
		{llm.ProviderOpenAI, 429, "Mistral API raised a streaming error", "APIError", 500},
		{llm.ProviderOpenAI, 500, `{"error": {"code": "context_length_exceeded"}}`, "ContextWindowExceededError", 500},
		{llm.ProviderAzure, 400, "Rate limit reached", "BadRequestError", 400},
		{llm.ProviderAnthropic, 413, "{}", "BadRequestError", 400},
		{llm.ProviderAnthropic, 500, `{"error":{"type":"overloaded_error"}}`, "InternalServerError", 529},
		{llm.ProviderAnthropic, 400, `{"error":{"type":"overloaded_error"}}`, "InternalServerError", 500},
	} {
		if got, status := llm.MapProviderError(tc.provider, tc.status, tc.text); got != tc.want || status != tc.wantStatus {
			t.Errorf("%s %d %s: %s %d, want %s %d", tc.provider, tc.status, tc.text, got, status, tc.want, tc.wantStatus)
		}
	}
}

// TestAzureErrorClassMatchesLiteLLM checks the class of Azure's error responses against LiteLLM's
// exception mapping (testdata/azure_errors.json, written by testdata/gen/azure_errors.py).
func TestAzureErrorClassMatchesLiteLLM(t *testing.T) {
	b, err := os.ReadFile("testdata/azure_errors.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Status int    `json:"status"`
		Body   string `json:"body"`
		Class  string `json:"class"`
	}
	if err := json.Unmarshal(b, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("testdata/azure_errors.json: %d cases, %v", len(cases), err)
	}
	for _, c := range cases {
		if got := llm.ProviderErrorClass(llm.ProviderAzure, c.Status, c.Body); got != c.Class {
			t.Errorf("%d %s: %s, LiteLLM's %s", c.Status, c.Body, got, c.Class)
		}
	}
}
