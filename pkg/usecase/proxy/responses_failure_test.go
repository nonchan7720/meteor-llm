package proxy

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// TestReadResponsesFailure: the status, the exception and the code LiteLLM reads from the error of a
// provider's own Responses stream, and whether it logs that exception or its router's.
func TestReadResponsesFailure(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		data, class, code string
		status            int
		midStream         bool
	}{
		{`{"type":"response.failed","response":{"error":{"code":"server_error","message":"boom"}}}`, "InternalServerError", "server_error", 500, false},
		{`{"type":"error","code":"server_error","message":"boom"}`, "InternalServerError", "server_error", 500, true},
		{`{"type":"response.failed","response":{"error":{"code":429,"message":"boom"}}}`, "RateLimitError", "429", 429, false},
		{`{"type":"error","error":{"type":"rate_limit_error","message":"boom"}}`, "RateLimitError", "unknown_error", 429, true},
		{`{"type":"error","error":{"code":"invalid_prompt","message":"boom"}}`, "BadRequestError", "invalid_prompt", 400, false},
		{`{"type":"response.failed","response":{"error":{"code":"422","message":"boom"}}}`, "BadRequestError", "422", 422, false},
		{`{"type":"error","code":"context_length_exceeded","message":"boom"}`, "ContextWindowExceededError", "context_length_exceeded", 400, false},
		{`{"type":"error","code":"cyber_policy","message":"boom"}`, "ContentPolicyViolationError", "cyber_policy", 400, true},
		{`{"type":"response.failed","response":{"error":{"code":"vector_store_timeout","message":"boom"}}}`, "Timeout", "", 504, false},
		{`{"type":"response.failed","response":{"error":null}}`, "InternalServerError", "", 500, false},
	} {
		f := readResponsesFailure(llm.ProviderOpenAI, []byte(tt.data))
		if f == nil || f.class != tt.class || f.code != tt.code || f.err.StatusCode != tt.status || f.midStream != tt.midStream {
			t.Errorf("%s: %+v", tt.data, f)
		}
	}
	for _, data := range []string{`{"type":"response.completed","response":{"error":null}}`, `{`} {
		if f := readResponsesFailure(llm.ProviderOpenAI, []byte(data)); f != nil {
			t.Errorf("%s: %+v", data, f)
		}
	}
}
