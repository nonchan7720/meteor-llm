package callback_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

func TestNewPayloadSuccess(t *testing.T) {
	t.Parallel()
	start := time.Unix(100, 0)
	req := &hook.Request{
		CallType: hook.CallTypeAnthropicMessages, Route: "/v1/messages", CallID: "call-1", Model: "claude", Stream: true,
		Body:                 map[string]any{"model": "claude", "messages": []any{"hi"}, "max_tokens": json.Number("10"), "stream": true},
		Metadata:             map[string]any{"tags": []any{"a", "b"}},
		Headers:              http.Header{"User-Agent": {"ua"}},
		Auth:                 hook.UserAPIKeyAuth{APIKeyHash: "h"},
		GuardrailInformation: []hook.GuardrailInformation{{GuardrailName: "g", GuardrailStatus: hook.GuardrailSuccess}},
		AppliedGuardrails:    []string{"g"},
	}
	resp := map[string]any{"id": "msg_1", "usage": map[string]any{"input_tokens": json.Number("3"), "output_tokens": float64(4)}}
	p := callback.NewPayload(callback.PayloadInput{
		Request: req, Response: resp, StartTime: start, EndTime: start.Add(2 * time.Second),
		CompletionStartTime: start.Add(time.Second), Provider: "anthropic", APIBase: "https://api.anthropic.com", UpstreamModel: "claude-x",
		RequesterIP: "10.0.0.1",
	})
	if p.ID != "call-1" || p.LiteLLMCallID != "call-1" || p.CallType != "anthropic_messages" || !bool(p.Stream) || p.Status != callback.StatusSuccess {
		t.Errorf("ids: %+v", p)
	}
	if p.PromptTokens != 3 || p.CompletionTokens != 4 || p.TotalTokens != 7 {
		t.Errorf("tokens: %d %d %d", p.PromptTokens, p.CompletionTokens, p.TotalTokens)
	}
	if p.StartTime != 100 || p.EndTime != 102 || p.CompletionStartTime != 101 || p.ResponseTime != 2 {
		t.Errorf("times: %v %v %v %v", p.StartTime, p.EndTime, p.CompletionStartTime, p.ResponseTime)
	}
	if p.Model != "anthropic/claude-x" || p.ModelGroup != "claude" || p.CustomLLMProvider != "anthropic" || p.APIBase != "https://api.anthropic.com" {
		t.Errorf("model: %+v", p)
	}
	if p.Metadata.KeyHash != "h" || string(p.Metadata.UserAgent) != "ua" || p.RequesterIPAddress != "10.0.0.1" || p.Metadata.KeyRequestRoute != "/v1/messages" {
		t.Errorf("metadata: %+v", p.Metadata)
	}
	if len(p.RequestTags) != 3 || p.RequestTags[2] != "User-Agent: ua" || p.StatusFields.GuardrailStatus != hook.GuardrailSuccess {
		t.Errorf("tags/status: %+v", p)
	}
	if _, ok := p.ModelParameters["max_tokens"]; !ok {
		t.Errorf("model parameters: %v", p.ModelParameters)
	}
	if _, ok := p.ModelParameters["messages"]; ok {
		t.Errorf("messages in model parameters")
	}
	if p.Messages == nil || p.ErrorStr != nil {
		t.Errorf("messages %v error %v", p.Messages, p.ErrorStr)
	}
}

func TestNewPayloadFailure(t *testing.T) {
	t.Parallel()
	req := &hook.Request{CallType: hook.CallTypeResponses, CallID: "c", Body: map[string]any{"input": "x"}}
	p := callback.NewPayload(callback.PayloadInput{
		Request: req, Err: &hook.ServiceError{Service: "openai", StatusCode: 502, Message: "bad gateway"}, Provider: "openai",
	})
	if p.Status != callback.StatusFailure || p.ErrorStr == nil || p.ErrorInformation == nil {
		t.Fatalf("payload: %+v", p)
	}
	if ei := p.ErrorInformation; ei.ErrorCode != "502" || ei.ErrorClass != "BadGatewayError" || ei.Provider() != "openai" || ei.ErrorMessage != "bad gateway" {
		t.Errorf("error information: %+v", ei)
	}
	p = callback.NewPayload(callback.PayloadInput{Request: req, Err: errors.New("x")})
	if p.ErrorInformation.ErrorCode != "500" {
		t.Errorf("error code %q", p.ErrorInformation.ErrorCode)
	}
}

func marshal(t *testing.T, p *callback.StandardLoggingPayload) map[string]any {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// The payload LiteLLM's image logs for the same calls (see test/compat).
func TestNewPayloadLikeLiteLLM(t *testing.T) {
	t.Parallel()
	req := &hook.Request{
		CallType: hook.CallTypeAnthropicMessages, Route: "/v1/messages", CallID: "c", Model: "claude-native",
		Body: map[string]any{"model": "claude-native", "max_tokens": json.Number("256"), "system": "Be brief",
			"messages": []any{map[string]any{"role": "user", "content": "Say hello"}}},
		Metadata: map[string]any{},
		Headers:  http.Header{"User-Agent": {"Go-http-client/1.1"}},
		Auth:     hook.UserAPIKeyAuth{APIKeyHash: "sha", UserRole: hook.RoleProxyAdmin},
	}
	resp := map[string]any{"id": "msg_1", "usage": map[string]any{"input_tokens": json.Number("12"), "output_tokens": json.Number("5"),
		"cache_creation_input_tokens": json.Number("0"), "cache_read_input_tokens": json.Number("0"), "service_tier": "standard"}}
	got := marshal(t, callback.NewPayload(callback.PayloadInput{Request: req, Response: resp, Provider: "anthropic", UpstreamModel: "claude-upstream", ModelID: "claude-native"}))
	want := map[string]string{
		"messages":                                `[{"content":"Be brief","role":"system"},{"content":"Say hello","role":"user"}]`,
		"model":                                   `"anthropic/claude-upstream"`,
		"request_tags":                            `["User-Agent: Go-http-client","User-Agent: Go-http-client/1.1"]`,
		"end_user":                                `null`,
		"cache_hit":                               `null`,
		"stream":                                  `null`,
		"session_id":                              `""`,
		"standard_built_in_tools_params":          `{"file_search":null,"web_search_options":null}`,
		"model_parameters":                        `{"max_tokens":256,"stream":false}`,
		"error_information":                       `{"error_class":"","error_code":"","error_message":"","llm_provider":"","normalized_error":null,"traceback":""}`,
		"metadata.user_api_key_hash":              `"litellm_proxy_master_key"`,
		"metadata.user_api_key_alias":             `null`,
		"metadata.user_api_key_team_id":           `null`,
		"metadata.user_api_key_end_user_id":       `null`,
		"metadata.applied_guardrails":             `[]`,
		"metadata.requester_custom_headers":       `{}`,
		"metadata.requester_metadata":             `null`,
		"hidden_params.litellm_model_name":        `"anthropic/claude-upstream"`,
		"hidden_params.usage_object":              `null`,
		"metadata.usage_object.prompt_tokens":     `12`,
		"metadata.usage_object.completion_tokens": `5`,
		"metadata.usage_object.total_tokens":      `17`,
		"metadata.usage_object.prompt_tokens_details.cached_tokens":   `0`,
		"metadata.usage_object.completion_tokens_details.text_tokens": `5`,
		"metadata.usage_object.service_tier":                          `"standard"`,
	}
	for path, w := range want {
		if g := lookup(got, path); g != w {
			t.Errorf("%s = %s, want %s", path, g, w)
		}
	}
	if hp := got["hidden_params"].(map[string]any); hp["provider_response_id"] != nil {
		t.Errorf("hidden_params.provider_response_id = %v", hp["provider_response_id"])
	}

	// the Responses API: a string input is a user message; instructions are a model parameter
	req = &hook.Request{CallType: hook.CallTypeResponses, CallID: "c", Model: "gpt",
		Body: map[string]any{"model": "gpt", "input": "Say hello", "instructions": "Be brief", "temperature": json.Number("0.2")}}
	resp = map[string]any{"usage": map[string]any{"input_tokens": json.Number("12"), "output_tokens": json.Number("5"), "total_tokens": json.Number("17"),
		"input_tokens_details": map[string]any{"cached_tokens": json.Number("3")}, "output_tokens_details": map[string]any{"reasoning_tokens": json.Number("1")}}}
	got = marshal(t, callback.NewPayload(callback.PayloadInput{Request: req, Response: resp, Provider: "openai", UpstreamModel: "gpt-upstream"}))
	for path, w := range map[string]string{
		"messages":         `[{"content":"Say hello","role":"user"}]`,
		"model_parameters": `{"instructions":"Be brief","temperature":0.2}`,
		"request_tags":     `[]`,
		"metadata.usage_object.prompt_tokens_details.cached_tokens":        `3`,
		"metadata.usage_object.completion_tokens_details.reasoning_tokens": `1`,
		"metadata.usage_object.total_tokens":                               `17`,
	} {
		if g := lookup(got, path); g != w {
			t.Errorf("responses %s = %s, want %s", path, g, w)
		}
	}
}

func TestNewPayloadFailureLikeLiteLLM(t *testing.T) {
	t.Parallel()
	req := &hook.Request{CallType: hook.CallTypeResponses, CallID: "c", Body: map[string]any{"input": "x"}}
	for _, tc := range []struct {
		err             error
		class, code, ne string
	}{
		{&hook.ServiceError{Service: "openai", StatusCode: 400, Message: "bad", Body: []byte(`{"error":{"message":"bad","code":"invalid_value"}}`)}, "BadRequestError", "invalid_value", "400_INVALID_REQUEST"},
		{&hook.ServiceError{Service: "anthropic", StatusCode: 400, Message: "bad"}, "BadRequestError", "400", "400_INVALID_REQUEST"},
		{&hook.ServiceError{StatusCode: 401, Message: "x"}, "AuthenticationError", "401", "401_AUTHENTICATION_FAILED"},
		{&hook.ServiceError{StatusCode: 429, Message: "x"}, "RateLimitError", "429", "429_RATE_LIMIT_EXCEEDED"},
		{&hook.ServiceError{StatusCode: 408, Message: "x"}, "Timeout", "408", "408_UPSTREAM_TIMEOUT"},
		{&hook.ServiceError{StatusCode: 500, Message: "x"}, "InternalServerError", "500", "500_PROVIDER_INTERNAL_ERROR"},
		{&hook.ServiceError{StatusCode: 500, Message: "Connection error: dial tcp: refused"}, "APIConnectionError", "500", "500_PROVIDER_CONNECTION_ERROR"},
		{&hook.ServiceError{StatusCode: 529, Message: "Overloaded"}, "InternalServerError", "529", "503_PROVIDER_OVERLOADED"},
		// an error that names its LiteLLM class is logged by it, whatever its message says
		{&hook.HTTPError{StatusCode: 500, Class: "APIConnectionError", Detail: "the event could not be decoded"}, "APIConnectionError", "500", "500_PROVIDER_CONNECTION_ERROR"},
		{&hook.HTTPError{StatusCode: 400, Class: "ContextWindowExceededError", Detail: "Bedrock: input too large"}, "ContextWindowExceededError", "400", "400_CONTEXT_WINDOW_EXCEEDED"},
		{&hook.HTTPError{StatusCode: 400, Class: "UnsupportedParamsError", Detail: "x"}, "UnsupportedParamsError", "400", "400_INVALID_PARAMETER_VALUE"},
		{&hook.HTTPError{StatusCode: 408, Class: "Timeout", Detail: "x"}, "Timeout", "408", "408_UPSTREAM_TIMEOUT"},
		{&hook.HTTPError{StatusCode: 400, Detail: "x"}, "BadRequestError", "400", "400_INVALID_REQUEST"},
		{&hook.ServiceError{StatusCode: 500, Class: "APIConnectionError", Message: "the event is not JSON"}, "APIConnectionError", "500", "500_PROVIDER_CONNECTION_ERROR"},
	} {
		got := marshal(t, callback.NewPayload(callback.PayloadInput{Request: req, Err: tc.err, Provider: "openai"}))
		if g := lookup(got, "error_information.error_class"); g != `"`+tc.class+`"` {
			t.Errorf("%v: class %s", tc.err, g)
		}
		if g := lookup(got, "error_information.error_code"); g != `"`+tc.code+`"` {
			t.Errorf("%v: code %s", tc.err, g)
		}
		if g := lookup(got, "error_information.normalized_error"); g != `"`+tc.ne+`"` {
			t.Errorf("%v: normalized %s", tc.err, g)
		}
		if g := lookup(got, "response"); g != `{}` {
			t.Errorf("%v: response %s", tc.err, g)
		}
	}
}

// lookup is the JSON of the value at a dotted path.
func lookup(m map[string]any, path string) string {
	var v any = m
	for k := range strings.SplitSeq(path, ".") {
		mm, ok := v.(map[string]any)
		if !ok {
			return "<missing>"
		}
		if v, ok = mm[k]; !ok {
			return "<missing>"
		}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// The end user, the tags and the requester's metadata come from the request as LiteLLM reads them.
func TestNewPayloadRequesterFields(t *testing.T) {
	t.Parallel()
	req := &hook.Request{CallType: hook.CallTypeAnthropicMessages, CallID: "c",
		Body:    map[string]any{"messages": []any{}, "tags": []any{"team-a"}, "metadata": map[string]any{"user_id": "u-1"}, "num_retries": json.Number("0")},
		Headers: http.Header{"User-Agent": {"Go-http-client/1.1"}}}
	got := marshal(t, callback.NewPayload(callback.PayloadInput{Request: req}))
	for path, w := range map[string]string{
		"request_tags":                      `["team-a","User-Agent: Go-http-client","User-Agent: Go-http-client/1.1"]`,
		"end_user":                          `"u-1"`,
		"metadata.user_api_key_end_user_id": `"u-1"`,
		"metadata.requester_metadata":       `{"user_id":"u-1"}`,
		"model_parameters":                  `{"stream":false}`,
	} {
		if g := lookup(got, path); g != w {
			t.Errorf("%s = %s, want %s", path, g, w)
		}
	}
	req = &hook.Request{CallType: hook.CallTypeResponses, CallID: "c", Body: map[string]any{"input": "x", "user": "u-2"}}
	if g := lookup(marshal(t, callback.NewPayload(callback.PayloadInput{Request: req})), "end_user"); g != `"u-2"` {
		t.Errorf("end_user of the Responses API's user = %s", g)
	}
	// safety_identifier is the end user of a body with no other, as LiteLLM's last check reads it
	for _, c := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"state": "x", "safety_identifier": "u-3"}, `"u-3"`},
		{map[string]any{"state": "x", "safety_identifier": "u-3", "user": "u-2"}, `"u-2"`},
		{map[string]any{"state": "x", "safety_identifier": "u-3", "metadata": map[string]any{"user_id": "u-1"}}, `"u-1"`},
	} {
		req = &hook.Request{CallType: hook.CallTypeSystemOne, CallID: "c", Body: c.body}
		got := marshal(t, callback.NewPayload(callback.PayloadInput{Request: req}))
		if g, k := lookup(got, "end_user"), lookup(got, "metadata.user_api_key_end_user_id"); g != c.want || k != c.want {
			t.Errorf("%v: end_user %s, key end user %s, want %s", c.body, g, k, c.want)
		}
	}
}

// An error the proxy raised itself (a key that does not authenticate, ...) is LiteLLM's
// ProxyException, with no provider.
func TestNewPayloadProxyError(t *testing.T) {
	t.Parallel()
	req := &hook.Request{CallType: hook.CallTypeResponses, CallID: "c", Body: map[string]any{"input": "x"}}
	err := &hook.ProxyError{StatusCode: 401, Message: "Authentication Error, No api key passed in."}
	got := marshal(t, callback.NewPayload(callback.PayloadInput{Request: req, Err: err, Provider: "openai"}))
	for path, want := range map[string]string{
		"error_information.error_class":      `"ProxyException"`,
		"error_information.error_code":       `"401"`,
		"error_information.llm_provider":     `""`,
		"error_information.error_message":    `"Authentication Error, No api key passed in."`,
		"error_information.normalized_error": `"401_AUTHENTICATION_FAILED"`,
		"custom_llm_provider":                `"openai"`,
	} {
		if g := lookup(got, path); g != want {
			t.Errorf("%s: %s, want %s", path, g, want)
		}
	}
}

// TestNewPayloadMidStreamCut: a stream cut after text, which a fallback continues, is logged as
// LiteLLM's router logs it: a failure with the usage of what was streamed, and no response.
func TestNewPayloadMidStreamCut(t *testing.T) {
	t.Parallel()
	req := &hook.Request{CallType: hook.CallTypeResponses, CallID: "c", Model: "group", Body: map[string]any{"input": "x"}}
	err := &hook.ServiceError{Service: "openai", StatusCode: 500, Class: "MidStreamFallbackError", Message: "cut"}
	got := marshal(t, callback.NewPayload(callback.PayloadInput{
		Request: req, Err: err, Provider: "openai",
		Counted: &callback.CountedUsage{Prompt: 9, Completion: 1},
	}))
	for path, want := range map[string]string{
		"error_information.error_class":               `"MidStreamFallbackError"`,
		"error_information.error_code":                `"500"`,
		"error_information.normalized_error":          `"500_ROUTER_FALLBACK_FAILURE"`,
		"prompt_tokens":                               `9`,
		"completion_tokens":                           `1`,
		"total_tokens":                                `10`,
		"metadata.usage_object.prompt_tokens":         `9`,
		"metadata.usage_object.completion_tokens":     `1`,
		"metadata.usage_object.total_tokens":          `10`,
		"metadata.usage_object.prompt_tokens_details": `null`,
		"response": `{}`,
	} {
		if g := lookup(got, path); g != want {
			t.Errorf("%s: %s, want %s", path, g, want)
		}
	}
}

// TestNewPayloadDroppedStream: a stream whose connection dropped is logged with httpx's ReadError,
// which LiteLLM does not attribute to the provider, and the usage read from the stream so far, with
// the details LiteLLM reads from a stream's chunks.
func TestNewPayloadDroppedStream(t *testing.T) {
	t.Parallel()
	req := &hook.Request{CallType: hook.CallTypeAnthropicMessages, CallID: "c", Model: "group", Body: map[string]any{"messages": []any{}}}
	err := &hook.ServiceError{Service: "anthropic", StatusCode: 500, Class: "ReadError", Message: "dropped"}
	got := marshal(t, callback.NewPayload(callback.PayloadInput{
		Request: req, Err: err, Provider: "anthropic",
		Counted: &callback.CountedUsage{Prompt: 14, CacheRead: 2, Completion: 1, Details: callback.ReadDetails},
	}))
	for path, want := range map[string]string{
		"error_information.error_class":                   `"ReadError"`,
		"error_information.error_code":                    `""`,
		"error_information.llm_provider":                  `""`,
		"error_information.normalized_error":              `"500_PROVIDER_CONNECTION_ERROR"`,
		"custom_llm_provider":                             `"anthropic"`,
		"prompt_tokens":                                   `14`,
		"completion_tokens":                               `1`,
		"total_tokens":                                    `15`,
		"metadata.usage_object.prompt_tokens_details":     `{"audio_tokens":null,"cache_creation_tokens":0,"cache_write_tokens":0,"cached_tokens":2,"image_tokens":null,"initial_prompt_tokens":null,"text_tokens":12,"video_tokens":null}`,
		"metadata.usage_object.completion_tokens_details": `{"accepted_prediction_tokens":null,"audio_tokens":null,"image_tokens":null,"reasoning_tokens":0,"rejected_prediction_tokens":null,"text_tokens":1,"video_tokens":null}`,
	} {
		if g := lookup(got, path); g != want {
			t.Errorf("%s: %s, want %s", path, g, want)
		}
	}
}

// TestNewPayloadRefusedBeforeTheProvider: a call LiteLLM refuses before it prepared the provider's
// parameters is logged with none, and no api_base; one refused before it named the provider names
// none (an UnsupportedParamsError is, and names none in its error either).
func TestNewPayloadRefusedBeforeTheProvider(t *testing.T) {
	t.Parallel()
	req := &hook.Request{CallType: hook.CallTypeAnthropicMessages, CallID: "c", Model: "group",
		Body: map[string]any{"messages": []any{}, "max_tokens": 10, "top_k": 5, "stream": nil}}
	for _, tt := range []struct {
		name string
		err  error
		want map[string]string
	}{
		{"unsupported param", &hook.HTTPError{StatusCode: 400, Class: "UnsupportedParamsError", Detail: "top_k"}, map[string]string{
			"custom_llm_provider": `null`, "api_base": `""`, "model_parameters": `{}`, "model": `"bedrock/group"`,
			"error_information.llm_provider": `null`, "error_information.error_class": `"UnsupportedParamsError"`,
		}},
		{"unsupported param of the provider", &hook.HTTPError{StatusCode: 400, Class: "UnsupportedParamsError", NamesProvider: true, Detail: "max_tool_calls"}, map[string]string{
			"custom_llm_provider": `null`, "model_parameters": `{}`, "error_information.llm_provider": `"bedrock"`,
		}},
		{"before the provider", &hook.HTTPError{StatusCode: 400, Refused: hook.RefusedBeforeProvider, Detail: "no thread"}, map[string]string{
			"custom_llm_provider": `null`, "api_base": `""`, "model_parameters": `{}`,
			"error_information.llm_provider": `"bedrock"`, "error_information.error_class": `"BadRequestError"`,
		}},
		{"before the provider, naming none", &hook.HTTPError{StatusCode: 400, NoProvider: true, Refused: hook.RefusedBeforeProvider, Detail: "no tool"}, map[string]string{
			"custom_llm_provider": `null`, "api_base": `""`, "model_parameters": `{}`,
			"error_information.llm_provider": `""`, "error_information.error_class": `"BadRequestError"`,
		}},
		{"unsent", hook.RefusedAt(hook.RefusedUnsent, &hook.HTTPError{StatusCode: 400, Detail: "no image"}), map[string]string{
			"custom_llm_provider": `"bedrock"`, "api_base": `""`, "model_parameters": `{"max_tokens":10,"stream":false,"top_k":5}`,
			"error_information.llm_provider": `"bedrock"`, "error_information.error_class": `"BadRequestError"`,
		}},
		{"unsupported param of an unsent request", hook.RefusedAt(hook.RefusedUnsent, &hook.HTTPError{StatusCode: 400, Class: "UnsupportedParamsError", Detail: "top_k"}), map[string]string{
			"custom_llm_provider": `null`, "api_base": `""`, "model_parameters": `{}`, "error_information.llm_provider": `null`,
		}},
		{"before the parameters", &hook.HTTPError{StatusCode: 404, Class: "HTTPException", Refused: hook.RefusedBeforeParams, Detail: "no thread"}, map[string]string{
			"custom_llm_provider": `"bedrock"`, "api_base": `""`, "model_parameters": `{}`,
			"error_information.llm_provider": `""`, "error_information.error_class": `"HTTPException"`,
		}},
		{"by a hook", &hook.HTTPError{StatusCode: 404, Class: "HTTPException", Refused: hook.RefusedByHook, Detail: "no thread"}, map[string]string{
			"custom_llm_provider": `"bedrock"`, "api_base": `""`, "model_parameters": `{"stream":null}`,
			"error_information.llm_provider": `""`, "error_information.error_class": `"HTTPException"`,
		}},
		{"by the proxy's checks", &hook.HTTPError{StatusCode: 400, Class: "ProxyMissingRequiredParamError", Refused: hook.RefusedBeforeDefaults, Detail: "max_tokens"}, map[string]string{
			"custom_llm_provider": `"bedrock"`, "api_base": `"https://bedrock"`, "model_parameters": `{"max_tokens":10,"top_k":5}`,
			"error_information.llm_provider": `""`, "error_information.error_class": `"ProxyMissingRequiredParamError"`,
		}},
		{"by the provider", &hook.HTTPError{StatusCode: 400, Detail: "bad"}, map[string]string{
			"custom_llm_provider": `"bedrock"`, "api_base": `"https://bedrock"`, "model_parameters": `{"max_tokens":10,"stream":false,"top_k":5}`,
			"error_information.llm_provider": `"bedrock"`,
		}},
	} {
		got := marshal(t, callback.NewPayload(callback.PayloadInput{Request: req, Err: tt.err, Provider: "bedrock", APIBase: "https://bedrock"}))
		for path, want := range tt.want {
			if g := lookup(got, path); g != want {
				t.Errorf("%s: %s: %s, want %s", tt.name, path, g, want)
			}
		}
	}
}

// TestNewPayloadBedrockStreamError: the BedrockError an exception of Bedrock's stream raises is
// logged unmapped: of its status, with no provider.
func TestNewPayloadBedrockStreamError(t *testing.T) {
	t.Parallel()
	req := &hook.Request{CallType: hook.CallTypeAnthropicMessages, CallID: "c", Model: "group", Body: map[string]any{"messages": []any{}}}
	err := &hook.ServiceError{Service: "bedrock", StatusCode: 424, Class: "BedrockError", Message: "Bedrock ended the stream with modelStreamErrorException: {}"}
	got := marshal(t, callback.NewPayload(callback.PayloadInput{Request: req, Err: err, Provider: "bedrock"}))
	for path, want := range map[string]string{
		"error_information.error_class":      `"BedrockError"`,
		"error_information.error_code":       `"424"`,
		"error_information.llm_provider":     `""`,
		"error_information.normalized_error": `"UNCLASSIFIED"`,
		"custom_llm_provider":                `"bedrock"`,
	} {
		if g := lookup(got, path); g != want {
			t.Errorf("%s: %s, want %s", path, g, want)
		}
	}
}

// A block outranks a guardrail that failed to respond, as in LiteLLM's severity order.
func TestAggregateGuardrailStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   []hook.GuardrailStatus
		want hook.GuardrailStatus
	}{
		{nil, hook.GuardrailNotRun},
		{[]hook.GuardrailStatus{hook.GuardrailSuccess, hook.GuardrailNotRun}, hook.GuardrailSuccess},
		{[]hook.GuardrailStatus{hook.GuardrailSuccess, hook.GuardrailFlagged}, hook.GuardrailFlagged},
		{[]hook.GuardrailStatus{hook.GuardrailIntervened, hook.GuardrailFailedToRespond}, hook.GuardrailIntervened},
		{[]hook.GuardrailStatus{hook.GuardrailFailedToRespond, hook.GuardrailIntervened}, hook.GuardrailIntervened},
		{[]hook.GuardrailStatus{hook.GuardrailFlagged, hook.GuardrailFailedToRespond}, hook.GuardrailFailedToRespond},
	} {
		var infos []hook.GuardrailInformation
		for _, s := range tc.in {
			infos = append(infos, hook.GuardrailInformation{GuardrailStatus: s})
		}
		if got := callback.AggregateGuardrailStatus(infos); got != tc.want {
			t.Errorf("%v: %s, want %s", tc.in, got, tc.want)
		}
	}
}

// TestNewPayloadEstimatedChatUsage: a chat stream LiteLLM estimated the usage of (its chunks and the
// prompt of its messages) is logged with the details of a chat usage, which has no text counts for
// the prompt.
func TestNewPayloadEstimatedChatUsage(t *testing.T) {
	t.Parallel()
	req := &hook.Request{CallType: hook.CallTypeResponses, CallID: "c", Model: "group", Body: map[string]any{"input": "hi"}}
	err := &hook.ServiceError{Service: "bedrock", StatusCode: 408, Class: "ReadTimeout", Message: "stalled"}
	got := marshal(t, callback.NewPayload(callback.PayloadInput{
		Request: req, Err: err, Provider: "bedrock",
		Counted: &callback.CountedUsage{Prompt: 9, Completion: 1, Details: callback.ChatDetails},
	}))
	for path, want := range map[string]string{
		"prompt_tokens": `9`,
		"total_tokens":  `10`,
		"metadata.usage_object.prompt_tokens_details":     `{"audio_tokens":null,"cached_tokens":0,"image_tokens":null,"initial_prompt_tokens":null,"text_tokens":null,"video_tokens":null}`,
		"metadata.usage_object.completion_tokens_details": `{"accepted_prediction_tokens":null,"audio_tokens":null,"image_tokens":null,"reasoning_tokens":0,"rejected_prediction_tokens":null,"text_tokens":1,"video_tokens":null}`,
		"error_information.normalized_error":              `"408_UPSTREAM_TIMEOUT"`,
	} {
		if g := lookup(got, path); g != want {
			t.Errorf("%s: %s, want %s", path, g, want)
		}
	}
}

// TestNewPayloadRefusedBeforeRouting: a call refused before the proxy found its model is logged as
// LiteLLM logs it: a model it does not know has no model group and no model parameters; a body it
// could not read has LiteLLM's default message and none of the requester's details.
func TestNewPayloadRefusedBeforeRouting(t *testing.T) {
	t.Parallel()
	req := &hook.Request{CallType: hook.CallTypeAnthropicMessages, CallID: "c", Model: "nope",
		Headers: http.Header{"User-Agent": {"ua/1"}}, Body: map[string]any{"model": "nope", "max_tokens": 5, "messages": []any{}}}
	unknown := marshal(t, callback.NewPayload(callback.PayloadInput{
		Request: req, Err: &hook.HTTPError{StatusCode: 400, Class: "ProxyModelNotFoundError", Detail: "no such model"},
		RequesterIP: "127.0.0.1", NoModel: true,
	}))
	unread := marshal(t, callback.NewPayload(callback.PayloadInput{
		Request: &hook.Request{CallType: hook.CallTypeResponses, CallID: "c", Headers: http.Header{"User-Agent": {"ua/1"}}},
		Err:     &hook.HTTPError{StatusCode: 400, Class: "ProxyException", Detail: "invalid JSON"}, RequesterIP: "127.0.0.1", Unreadable: true,
	}))
	for _, tt := range []struct {
		got        map[string]any
		path, want string
	}{
		{unknown, "model", `"nope"`},
		{unknown, "model_group", `""`},
		{unknown, "model_parameters", `{}`},
		{unknown, "error_information.error_class", `"ProxyModelNotFoundError"`},
		{unknown, "error_information.llm_provider", `""`},
		{unknown, "requester_ip_address", `"127.0.0.1"`},
		{unknown, "user_agent", `"ua/1"`},
		{unread, "error_information.error_class", `"ProxyException"`},
		{unread, "messages", `[{"content":"default-message-value","role":"user"}]`},
		{unread, "requester_ip_address", `null`},
		{unread, "user_agent", `null`},
		{unread, "request_tags", `[]`},
		{unread, "metadata.requester_ip_address", `null`},
		{unread, "metadata.user_agent", `null`},
		{unread, "metadata.requester_custom_headers", `null`},
	} {
		if g := lookup(tt.got, tt.path); g != tt.want {
			t.Errorf("%s: %s, want %s", tt.path, g, tt.want)
		}
	}
}

// TestNormalizedError: a failure's stable code is LiteLLM's: by the classes whose messages are the
// proxy's own wording, then by what the message says, then by LiteLLM's class table, then by status.
func TestNormalizedError(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		status         int
		class, message string
		want           string
	}{
		{400, "UnsupportedParamsError", "m does not support speed='fast'.", "400_INVALID_PARAMETER_VALUE"},
		// the message first, as LiteLLM's
		{400, "UnsupportedParamsError", "diagnostics is not supported for provider bedrock.", "500_UNSUPPORTED_OPERATION"},
		{400, "ContentPolicyViolationError", "blocked", "400_CONTENT_POLICY_VIOLATION"},
		{400, "RateLimitError", "slow down", "429_RATE_LIMIT_EXCEEDED"},
		{400, "AuthenticationError", "bad key", "401_AUTHENTICATION_FAILED"},
		{400, "BadRequestError", "the input is too long", "400_CONTEXT_WINDOW_EXCEEDED"},
		{529, "RateLimitError", "busy", "503_PROVIDER_OVERLOADED"},
		// the proxy's own wording does not count against its class
		{408, "Timeout", "connection error while waiting", "408_UPSTREAM_TIMEOUT"},
		{418, "", "teapot", "UNCLASSIFIED"},
	} {
		if got := callback.NormalizedError(tt.status, tt.class, tt.message); got != tt.want {
			t.Errorf("%d %s %q: %s, want %s", tt.status, tt.class, tt.message, got, tt.want)
		}
	}
}

// A Messages call LiteLLM serves through Chat Completions (Bedrock Converse) logs the chat usage, whose
// total is the one the provider reported, not the sum of the Messages usage.
func TestNewPayloadReportedTotal(t *testing.T) {
	t.Parallel()
	req := &hook.Request{CallType: hook.CallTypeAnthropicMessages, CallID: "c", Model: "nova",
		Body: map[string]any{"model": "nova", "max_tokens": json.Number("256"), "messages": []any{map[string]any{"role": "user", "content": "Hi"}}}}
	resp := map[string]any{"usage": map[string]any{"input_tokens": json.Number("40"), "output_tokens": json.Number("15"),
		"cache_read_input_tokens": json.Number("8"), "cache_creation_input_tokens": json.Number("4")}}
	for _, c := range []struct {
		name     string
		reported int
		want     string
	}{
		{"reported", 55, "55"},
		{"not reported", 0, "67"},
	} {
		got := marshal(t, callback.NewPayload(callback.PayloadInput{Request: req, Response: resp, Provider: "bedrock", ReportedTotal: c.reported}))
		for _, path := range []string{"total_tokens", "metadata.usage_object.total_tokens"} {
			if g := lookup(got, path); g != c.want {
				t.Errorf("%s: %s = %s, want %s", c.name, path, g, c.want)
			}
		}
		if g := lookup(got, "prompt_tokens"); g != "52" {
			t.Errorf("%s: prompt_tokens = %s, want 52", c.name, g)
		}
	}
}

// The request a gateway translated is logged as it was sent: its messages, system prompt and parameters.
func TestNewPayloadSent(t *testing.T) {
	t.Parallel()
	user := func(text string) []any { return []any{map[string]any{"role": "user", "content": text}} }
	p := callback.NewPayload(callback.PayloadInput{
		Request: &hook.Request{CallType: hook.CallTypeAnthropicMessages,
			Body: map[string]any{"messages": user("asked"), "system": "asked", "speed": "fast", "max_tokens": 10}},
		Sent: map[string]any{"messages": user("sent"), "system": "sent", "max_tokens": 10},
	})
	if want := append([]any{map[string]any{"role": "system", "content": "sent"}}, user("sent")...); !reflect.DeepEqual(p.Messages, want) {
		t.Errorf("messages %v, want %v", p.Messages, want)
	}
	if want := map[string]any{"max_tokens": 10, "stream": false}; !reflect.DeepEqual(p.ModelParameters, want) {
		t.Errorf("model_parameters %v, want %v", p.ModelParameters, want)
	}
}

// A translated call is logged with the parameters of the translation and the messages of the request as it is
// when it is logged, without its system prompt.
func TestNewPayloadTranslated(t *testing.T) {
	t.Parallel()
	hi := []any{map[string]any{"role": "user", "content": "hi"}}
	p := callback.NewPayload(callback.PayloadInput{
		Request: &hook.Request{CallType: hook.CallTypeAnthropicMessages, Body: map[string]any{"messages": hi, "system": "s", "max_tokens": 5, "top_k": 3}},
		Sent:    map[string]any{"max_output_tokens": 16}, Translated: true,
	})
	if want := map[string]any{"max_output_tokens": 16}; !reflect.DeepEqual(p.Messages, any(hi)) || !reflect.DeepEqual(p.ModelParameters, want) {
		t.Errorf("logged %v %v", p.Messages, p.ModelParameters)
	}
}

// The credentials of an MCP server never reach the log (LiteLLM's _without_entry_credentials).
func TestNewPayloadRedactsEntryCredentials(t *testing.T) {
	t.Parallel()
	server := map[string]any{"type": "url", "name": "m", "url": "https://mcp.example", "authorization_token": "secret-1"}
	tool := map[string]any{"type": "mcp", "server_label": "m", "authorization": "secret-2", "headers": map[string]any{"x-key": "secret-3"}}
	p := callback.NewPayload(callback.PayloadInput{Request: &hook.Request{Body: map[string]any{"mcp_servers": []any{server}, "tools": []any{tool, "x"}}}})
	want := map[string]any{
		"mcp_servers": []any{map[string]any{"type": "url", "name": "m", "url": "https://mcp.example", "authorization_token": "REDACTED"}},
		"tools":       []any{map[string]any{"type": "mcp", "server_label": "m", "authorization": "REDACTED", "headers": "REDACTED"}, "x"},
	}
	if !reflect.DeepEqual(p.ModelParameters, want) {
		t.Errorf("model_parameters %v, want %v", p.ModelParameters, want)
	}
	if server["authorization_token"] != "secret-1" {
		t.Error("the request was changed")
	}
}

// Nor do those LiteLLM logs: deeper in an entry, by another name, in a URL, or in the tools a prompt or an
// answer lists. A property a schema names so stays.
func TestNewPayloadRedactsNestedCredentials(t *testing.T) {
	t.Parallel()
	schema := func() map[string]any {
		return map[string]any{"type": "object", "properties": map[string]any{"token": map[string]any{"type": "string"}, "headers": map[string]any{"type": "object"}}}
	}
	tools := func(secret, url string) []any {
		parameters := schema()
		parameters["headers"] = secret
		return []any{
			map[string]any{"type": "mcp", "server_url": url, "x": map[string]any{"api_key": secret, "max_tokens": 3, "Cookie": secret, "none_token": nil}},
			map[string]any{"type": "function", "function": map[string]any{"name": "f", "description": "see https://a.example/?code=1 there", "parameters": parameters}},
			map[string]any{"type": "code_interpreter", "container": map[string]any{"domain_secrets": secret}},
		}
	}
	sent := tools("secret-1", "https://u:secret-1@mcp.example/?token=secret-1")
	p := callback.NewPayload(callback.PayloadInput{
		Request: &hook.Request{CallType: hook.CallTypeResponses, Body: map[string]any{
			"tools": sent, "text": map[string]any{"format": map[string]any{"schema": schema()}},
			"input": []any{map[string]any{"type": "tool_search_output", "tools": sent}, "x"},
		}},
		Response: map[string]any{"tools": sent},
	})
	want := tools("REDACTED", "https://REDACTED@mcp.example/?token=REDACTED")
	if params := map[string]any{"tools": want, "text": map[string]any{"format": map[string]any{"schema": schema()}}}; !reflect.DeepEqual(p.ModelParameters, params) {
		t.Errorf("model_parameters %v, want %v", p.ModelParameters, params)
	}
	if messages := []any{map[string]any{"type": "tool_search_output", "tools": want}, "x"}; !reflect.DeepEqual(p.Messages, any(messages)) {
		t.Errorf("messages %v, want %v", p.Messages, messages)
	}
	if response := map[string]any{"tools": want}; !reflect.DeepEqual(p.Response, any(response)) {
		t.Errorf("response %v, want %v", p.Response, response)
	}
	if !reflect.DeepEqual(sent, tools("secret-1", "https://u:secret-1@mcp.example/?token=secret-1")) {
		t.Error("the request was changed")
	}
}

// The credentials a deployment's URL carries never reach the log.
func TestNewPayloadRedactsAPIBase(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"https://host/model/anthropic.claude-3-haiku-20240307-v1:0/invoke": "https://host/model/anthropic.claude-3-haiku-20240307-v1:0/invoke",
		"https://user:pw@host/model/m/invoke":                              "https://REDACTED@host/model/m/invoke",
		"https://host/v1?api-version=preview&api_key=s3cr3t#f":             "https://host/v1?api-version=preview&api_key=REDACTED#f",
		"https://host/v1?X-Amz-Signature=abc&token=t":                      "https://host/v1?X-Amz-Signature=REDACTED&token=REDACTED",
		"https://host/a@b": "https://host/a@b",
	} {
		if got := callback.NewPayload(callback.PayloadInput{APIBase: in}).APIBase; got != want {
			t.Errorf("api_base %q, want %q", got, want)
		}
	}
}

// The usage of a Messages answer translated from a Chat Completions one is the provider's.
func TestNewPayloadChatUsage(t *testing.T) {
	t.Parallel()
	nulls := func(set map[string]any, keys ...string) map[string]any {
		for _, k := range keys {
			if _, ok := set[k]; !ok {
				set[k] = nil
			}
		}
		return set
	}
	for name, c := range map[string]struct{ usage, want map[string]any }{
		"no details": {
			map[string]any{"prompt_tokens": 12.0, "completion_tokens": 5.0, "total_tokens": 99.0},
			map[string]any{"prompt_tokens": 12.0, "completion_tokens": 5.0, "total_tokens": 99.0,
				"prompt_tokens_details": nil, "completion_tokens_details": nil},
		},
		"details": {
			map[string]any{"prompt_tokens": 12.0, "completion_tokens": 5.0, "total_tokens": 17.0,
				"prompt_tokens_details":     map[string]any{"cached_tokens": 4.0, "cache_write_tokens": 3.0},
				"completion_tokens_details": map[string]any{"reasoning_tokens": 2.0}},
			map[string]any{"prompt_tokens": 12.0, "completion_tokens": 5.0, "total_tokens": 17.0,
				"prompt_tokens_details": nulls(map[string]any{"cached_tokens": 4.0, "cache_write_tokens": 3.0, "cache_creation_tokens": 3.0},
					"audio_tokens", "image_tokens", "initial_prompt_tokens", "text_tokens", "video_tokens"),
				"completion_tokens_details": nulls(map[string]any{"reasoning_tokens": 2.0},
					"accepted_prediction_tokens", "audio_tokens", "image_tokens", "rejected_prediction_tokens", "text_tokens", "video_tokens")},
		},
	} {
		p := callback.NewPayload(callback.PayloadInput{
			Request:   &hook.Request{CallType: hook.CallTypeAnthropicMessages},
			Response:  map[string]any{"usage": map[string]any{"input_tokens": 5.0, "output_tokens": 5.0}},
			ChatUsage: c.usage,
		})
		if !reflect.DeepEqual(p.Metadata.UsageObject, c.want) {
			t.Errorf("%s: usage_object %v, want %v", name, p.Metadata.UsageObject, c.want)
		}
		if p.PromptTokens != 12 || float64(p.TotalTokens) != c.want["total_tokens"] {
			t.Errorf("%s: tokens %d, %d", name, p.PromptTokens, p.TotalTokens)
		}
	}
}

// TestNewPayloadMasksTheAuthToken: the client's x- headers are logged with their credentials masked,
// those LiteLLM logs as they came among them (a header named for a token, a secret, a password,
// an API key); a count of tokens is not one.
func TestNewPayloadMasksTheAuthToken(t *testing.T) {
	t.Parallel()
	req := &hook.Request{CallType: hook.CallTypeResponses, CallID: "c", Model: "m",
		Headers: http.Header{"X-Auth-Token": {"secret-token"}, "X-Pass-X-Auth-Token": {"secret-token"}, "X-Access-Token": {"t"},
			"X-Session_Secret": {"s"}, "X-Admin-Password": {"p"}, "X-Service-Api-Key": {"k"}, "X-Custom-Apikey": {"k"},
			"X-Max-Tokens": {"100"}, "X-Keyword": {"kept"}, "X-Custom": {"kept"}},
		Body: map[string]any{"model": "m", "input": "hi"}}
	got := marshal(t, callback.NewPayload(callback.PayloadInput{Request: req}))
	want := `{"x-access-token":"***REDACTED***","x-admin-password":"***REDACTED***","x-auth-token":"***REDACTED***",` +
		`"x-custom":"kept","x-custom-apikey":"***REDACTED***","x-keyword":"kept","x-max-tokens":"100",` +
		`"x-pass-x-auth-token":"***REDACTED***","x-service-api-key":"***REDACTED***","x-session_secret":"***REDACTED***"}`
	if g := lookup(got, "metadata.requester_custom_headers"); g != want {
		t.Errorf("custom headers %s, want %s", g, want)
	}
}
