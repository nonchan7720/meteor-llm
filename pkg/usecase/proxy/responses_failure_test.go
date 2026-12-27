package proxy

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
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
		// fields of other types than OpenAI's
		{`{"type":"response.failed","response":{"error":{"code":"odd","type":429,"message":"boom"}}}`, "InternalServerError", "odd", 500, false},
		{`{"type":"response.failed","response":{"error":{"code":"server_error","message":5}}}`, "InternalServerError", "server_error", 500, false},
		{`{"type":"response.failed","response":{"error":{"code":{"a":1},"message":"boom"}}}`, "InternalServerError", "", 500, false},
		{`{"type":"response.failed","response":{"error":"boom"}}`, "InternalServerError", "", 500, false},
		{`{"type":"error","error":{"code":"odd","type":429,"message":"boom"}}`, "InternalServerError", "odd", 500, true},
		{`{"type":"error","error":"boom"}`, "InternalServerError", "", 500, true},
		{`{"type":"error","code":"server_error","message":5}`, "InternalServerError", "server_error", 500, true},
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

// TestFailureCodeOfTheClient: the code and the provider's own code of the failure event the client
// gets, for the error the provider's reports.
func TestFailureCodeOfTheClient(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		data   string
		status int
		want   string
	}{
		{`{"type":"response.failed","response":{"error":{"code":"odd"}}}`, 500, `{"code":"odd","message":"m","provider_specific_fields":{"code":"odd"}}`},
		{`{"type":"response.failed","response":{"error":{"code":"odd","type":"rate_limit_error"}}}`, 429, `{"code":"rate_limit_exceeded","message":"m","provider_specific_fields":{"code":"odd"}}`},
		{`{"type":"error","error":{"code":"odd","type":"insufficient_quota"}}`, 429, `{"code":"insufficient_quota","message":"m","provider_specific_fields":{"code":"odd"}}`},
		{`{"type":"response.failed","response":{"error":{"type":"insufficient_quota"}}}`, 429, `{"code":"rate_limit_exceeded","message":"m"}`},
		{`{"type":"response.failed","response":{"error":{"code":500,"type":"insufficient_quota"}}}`, 429, `{"code":"insufficient_quota","message":"m"}`},
		{`{"type":"error","error":{"type":"rate_limit_error"}}`, 429, `{"code":"rate_limit_exceeded","message":"m","provider_specific_fields":{"code":"unknown_error"}}`},
		{`{"type":"response.failed","response":{"error":{"code":"insufficient_quota","type":"rate_limit_error"}}}`, 429, `{"code":"insufficient_quota","message":"m","provider_specific_fields":{"code":"insufficient_quota"}}`},
		{`{"type":"response.failed","response":{"error":{"code":"404"}}}`, 404, `{"code":"not_found_error","message":"m"}`},
		{`{"type":"error","code":"vector_store_timeout"}`, 504, `{"code":"server_error","message":"m","provider_specific_fields":{"code":"vector_store_timeout"}}`},
		{`{"type":"response.failed","response":{"error":null}}`, 500, `{"code":"server_error","message":"m"}`},
		{`{"type":"response.failed","response":{"error":{"code":"odd","type":429}}}`, 500, `{"code":"odd","message":"m","provider_specific_fields":{"code":"odd"}}`},
		{`{"type":"error","error":"boom"}`, 500, `{"code":"server_error","message":"m"}`},
	} {
		n := nativeStream{ct: hook.CallTypeResponses}
		var got struct {
			Response struct {
				Error json.RawMessage `json:"error"`
			} `json:"response"`
		}
		if err := json.Unmarshal([]byte(n.failure(tt.status, "m", inBandError(llm.ProviderOpenAI, []byte(tt.data))).Data), &got); err != nil {
			t.Fatal(err)
		}
		if string(got.Response.Error) != tt.want {
			t.Errorf("%s: %s, want %s", tt.data, got.Response.Error, tt.want)
		}
	}
}

// TestMessagesErrorEvent: an error event of a Messages stream is a failure when its error has a type,
// which stands in for a message that is no text.
func TestMessagesErrorEvent(t *testing.T) {
	t.Parallel()
	for data, want := range map[string]string{
		`{"type":"error","error":{"type":"api_error","message":"boom"}}`: "boom",
		`{"type":"error","error":{"type":"api_error","message":5}}`:      "api_error",
		`{"type":"error","error":{"type":"api_error"}}`:                  "api_error",
		`{"type":"error","error":{"type":429,"message":"boom"}}`:         "",
		`{"type":"error","error":{"message":"boom"}}`:                    "",
		`{"type":"error","error":"boom"}`:                                "",
		`{"type":"error","error":null}`:                                  "",
	} {
		err := inBandFailure(hook.CallTypeAnthropicMessages, "anthropic", []byte(data))
		var svc *hook.ServiceError
		if errors.As(err, &svc) != (want != "") || (svc != nil && svc.Message != want) {
			t.Errorf("%s: %v, want %q", data, err, want)
		}
	}
}

// TestAzureResponsesFailure: the failure an Azure OpenAI stream reports, as LiteLLM logs it and tells the
// client: an error of the server loses its code, a context window's keeps it, and a content policy's comes
// with the error it was.
func TestAzureResponsesFailure(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		data, class, code string
		status            int
		midStream         bool
		want              string
	}{
		{`{"type":"error","error":{"message":"boom"}}`, "APIError", "", 500, true, `{"code":"server_error","message":"m","provider_specific_fields":{"code":"unknown_error"}}`},
		{`{"type":"response.failed","response":{"error":{"code":"odd","message":"boom"}}}`, "APIError", "", 500, false, `{"code":"server_error","message":"m","provider_specific_fields":{"code":"odd"}}`},
		{`{"type":"error","error":{"code":"cyber_policy","message":"boom"}}`, "BadRequestError", "cyber_policy", 400, false, `{"code":"cyber_policy","message":"m","provider_specific_fields":{"code":"cyber_policy"}}`},
		{`{"type":"error","error":{"code":"context_length_exceeded","message":"boom"}}`, "ContextWindowExceededError", "context_length_exceeded", 400, false, `{"code":"context_length_exceeded","message":"m","provider_specific_fields":{"code":"context_length_exceeded"}}`},
		{`{"type":"error","error":{"code":"content_policy_violation","type":"t","message":"boom"}}`, "ContentPolicyViolationError", "content_policy_violation", 400, true, `{"code":"content_policy_violation","message":"m","provider_specific_fields":{"azure_error":{"code":"content_policy_violation","message":"boom","type":"t"},"code":"content_policy_violation","inner_error":null,"innererror":null}}`},
		{`{"type":"error","error":{"type":"insufficient_quota","message":"boom"}}`, "RateLimitError", "unknown_error", 429, true, `{"code":"insufficient_quota","message":"m","provider_specific_fields":{"code":"unknown_error"}}`},
	} {
		f := readResponsesFailure(llm.ProviderAzure, []byte(tt.data))
		if f == nil || f.class != tt.class || f.code != tt.code || f.err.StatusCode != tt.status || f.midStream != tt.midStream {
			t.Errorf("%s: %+v", tt.data, f)
		}
		n := nativeStream{ct: hook.CallTypeResponses}
		var got struct {
			Response struct {
				Error json.RawMessage `json:"error"`
			} `json:"response"`
		}
		if err := json.Unmarshal([]byte(n.failure(tt.status, "m", inBandError(llm.ProviderAzure, []byte(tt.data))).Data), &got); err != nil {
			t.Fatal(err)
		}
		if string(got.Response.Error) != tt.want {
			t.Errorf("%s:\n got %s\nwant %s", tt.data, got.Response.Error, tt.want)
		}
	}
}
