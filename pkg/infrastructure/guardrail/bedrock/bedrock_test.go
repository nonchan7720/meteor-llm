package bedrock_test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/guardrail/bedrock"
)

type capturedRequest struct {
	Path          string
	Authorization string
	Body          map[string]any
}

// fakeBedrock answers ApplyGuardrail with the given JSON body and status, and records the requests.
func fakeBedrock(t *testing.T, status int, body string) (*httptest.Server, func() []capturedRequest) {
	t.Helper()
	return newFakeBedrock(t, false, status, body)
}

// fakeBedrockTLS is fakeBedrock over HTTPS, trusted by the SDK through AWS_CA_BUNDLE.
func fakeBedrockTLS(t *testing.T, status int, body string) (*httptest.Server, func() []capturedRequest) {
	t.Helper()
	srv, reqs := newFakeBedrock(t, true, status, body)
	path := filepath.Join(t.TempDir(), "ca.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CA_BUNDLE", path)
	return srv, reqs
}

func newFakeBedrock(t *testing.T, tls bool, status int, body string) (*httptest.Server, func() []capturedRequest) {
	t.Helper()
	var mu sync.Mutex
	var reqs []capturedRequest
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		reqs = append(reqs, capturedRequest{Path: r.URL.Path, Authorization: r.Header.Get("Authorization"), Body: m})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if status != http.StatusOK {
			w.Header().Set("X-Amzn-ErrorType", "ValidationException")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	var srv *httptest.Server
	if tls {
		srv = httptest.NewTLSServer(handler)
	} else {
		srv = httptest.NewServer(handler)
	}
	t.Cleanup(srv.Close)
	return srv, func() []capturedRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]capturedRequest(nil), reqs...)
	}
}

func newGuardrail(t *testing.T, endpoint string, extra map[string]any) guardrail.Guardrail {
	t.Helper()
	params := guardrail.Params{
		"guardrailIdentifier":          "gid",
		"guardrailVersion":             "1",
		"aws_region_name":              "us-east-1",
		"aws_access_key_id":            "AKIDEXAMPLE",
		"aws_secret_access_key":        "secret",
		"aws_bedrock_runtime_endpoint": endpoint,
	}
	maps.Copy(params, extra)
	g, err := bedrock.New(guardrail.Base{Name: "bedrock-guard", Mode: guardrail.Mode{guardrail.PreCall, guardrail.PostCall}, DefaultOn: true}, params)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func apply(t *testing.T, g guardrail.Guardrail, texts []string, inputType guardrail.InputType) (guardrail.Inputs, *hook.Request, error) {
	t.Helper()
	req := &hook.Request{Body: map[string]any{}, Model: "gpt-4o"}
	out, err := guardrail.Apply(context.Background(), g, guardrail.Inputs{Texts: texts}, req, inputType, guardrail.PreCall)
	return out, req, err
}

func TestAllowSendsInputContent(t *testing.T) {
	t.Parallel()
	srv, reqs := fakeBedrock(t, 200, `{"action":"NONE","outputs":[],"assessments":[{}]}`)
	g := newGuardrail(t, srv.URL, nil)

	out, req, err := apply(t, g, []string{"hello", "world"}, guardrail.InputRequest)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(out.Texts, ",") != "hello,world" {
		t.Fatalf("texts = %v", out.Texts)
	}
	got := reqs()
	if len(got) != 1 {
		t.Fatalf("requests = %d", len(got))
	}
	if got[0].Path != "/guardrail/gid/version/1/apply" {
		t.Fatalf("path = %s", got[0].Path)
	}
	if !strings.HasPrefix(got[0].Authorization, "AWS4-HMAC-SHA256 ") || !strings.Contains(got[0].Authorization, "/us-east-1/bedrock/aws4_request") {
		t.Fatalf("authorization = %q", got[0].Authorization)
	}
	if got[0].Body["source"] != "INPUT" {
		t.Fatalf("source = %v", got[0].Body["source"])
	}
	content, _ := json.Marshal(got[0].Body["content"])
	if string(content) != `[{"text":{"text":"hello"}},{"text":{"text":"world"}}]` {
		t.Fatalf("content = %s", content)
	}
	if req.GuardrailInformation[0].GuardrailStatus != hook.GuardrailSuccess {
		t.Fatalf("status = %v", req.GuardrailInformation[0].GuardrailStatus)
	}
	native, ok := req.GuardrailInformation[0].GuardrailResponse.(map[string]any)
	if !ok || native["action"] != "NONE" {
		t.Fatalf("native response = %#v", req.GuardrailInformation[0].GuardrailResponse)
	}
}

func TestResponseUsesOutputSource(t *testing.T) {
	t.Parallel()
	srv, reqs := fakeBedrock(t, 200, `{"action":"NONE","outputs":[]}`)
	g := newGuardrail(t, srv.URL, nil)
	if _, _, err := apply(t, g, []string{"answer"}, guardrail.InputResponse); err != nil {
		t.Fatal(err)
	}
	if reqs()[0].Body["source"] != "OUTPUT" {
		t.Fatalf("source = %v", reqs()[0].Body["source"])
	}
}

// The empty texts of a request are checked, those of an answer are not.
func TestEmptyTexts(t *testing.T) {
	t.Parallel()
	for inputType, want := range map[guardrail.InputType]int{guardrail.InputRequest: 1, guardrail.InputResponse: 0} {
		srv, reqs := fakeBedrock(t, 200, `{"action":"NONE"}`)
		g := newGuardrail(t, srv.URL, nil)
		if _, _, err := apply(t, g, []string{"", ""}, inputType); err != nil {
			t.Fatal(err)
		}
		if n := len(reqs()); n != want {
			t.Errorf("%s: requests = %d, want %d", inputType, n, want)
		}
		if _, _, err := apply(t, g, nil, inputType); err != nil || len(reqs()) != want {
			t.Errorf("%s: no texts: %d requests, %v", inputType, len(reqs()), err)
		}
	}
}

const blockedResponse = `{
  "action": "GUARDRAIL_INTERVENED",
  "outputs": [{"text": "Sorry, I cannot help with that."}],
  "assessments": [{
    "topicPolicy": {"topics": [{"name": "Finance", "type": "DENY", "action": "BLOCKED"}]},
    "sensitiveInformationPolicy": {"piiEntities": [{"type": "EMAIL", "match": "a@example.com", "action": "BLOCKED"}]}
  }]
}`

func TestBlockedReturnsHTTPError(t *testing.T) {
	t.Parallel()
	srv, _ := fakeBedrock(t, 200, blockedResponse)
	g := newGuardrail(t, srv.URL, nil)

	_, req, err := apply(t, g, []string{"invest my money"}, guardrail.InputRequest)
	var httpErr *hook.HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("err = %v, want *hook.HTTPError", err)
	}
	if httpErr.StatusCode != 400 {
		t.Fatalf("status = %d", httpErr.StatusCode)
	}
	got, _ := json.Marshal(httpErr.Detail)
	want := `{"assessments":[{"matches":[{"action":"BLOCKED","category":"topics","name":"Finance","type":"DENY"}],"policy":"topicPolicy"},` +
		`{"matches":[{"action":"BLOCKED","category":"piiEntities","match":"[REDACTED]","type":"EMAIL"}],"policy":"sensitiveInformationPolicy"}],` +
		`"bedrock_guardrail_response":"Sorry, I cannot help with that.","error":"Violated guardrail policy","guardrailIdentifier":"gid","guardrailVersion":"1","guardrail_mode":["pre_call","post_call"],"guardrail_name":"bedrock-guard"}`
	if string(got) != want {
		t.Fatalf("detail =\n%s\nwant\n%s", got, want)
	}
	if req.GuardrailInformation[0].GuardrailStatus != hook.GuardrailIntervened {
		t.Fatalf("status = %v", req.GuardrailInformation[0].GuardrailStatus)
	}
	native, _ := json.Marshal(req.GuardrailInformation[0].GuardrailResponse)
	if strings.Contains(string(native), "a@example.com") {
		t.Fatalf("the logged response leaks the match: %s", native)
	}
}

func TestDisableExceptionOnBlock(t *testing.T) {
	t.Parallel()
	srv, _ := fakeBedrock(t, 200, blockedResponse)
	g := newGuardrail(t, srv.URL, map[string]any{"disable_exception_on_block": true})

	_, _, err := apply(t, g, []string{"invest my money"}, guardrail.InputRequest)
	var modify *hook.ModifyResponseError
	if !errors.As(err, &modify) {
		t.Fatalf("err = %v, want *hook.ModifyResponseError", err)
	}
	if modify.Message != "Sorry, I cannot help with that." || modify.GuardrailName != "bedrock-guard" || modify.Model != "gpt-4o" {
		t.Fatalf("modify = %+v", modify)
	}
}

func TestAnonymizedMasksTexts(t *testing.T) {
	t.Parallel()
	srv, _ := fakeBedrock(t, 200, `{
	  "action": "GUARDRAIL_INTERVENED",
	  "outputs": [{"text": "my email is {EMAIL}"}, {"text": " "}, {"text": "call {PHONE}"}],
	  "assessments": [{"sensitiveInformationPolicy": {"piiEntities": [
	    {"type": "EMAIL", "match": "a@example.com", "action": "ANONYMIZED"},
	    {"type": "PHONE", "match": "555-0100", "action": "ANONYMIZED"}
	  ]}}]
	}`)
	g := newGuardrail(t, srv.URL, nil)

	out, req, err := apply(t, g, []string{"my email is a@example.com", " ", "call 555-0100"}, guardrail.InputRequest)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(out.Texts, "|") != "my email is {EMAIL}| |call {PHONE}" {
		t.Fatalf("texts = %q", out.Texts)
	}
	if req.GuardrailInformation[0].GuardrailStatus != hook.GuardrailSuccess {
		t.Fatalf("status = %v", req.GuardrailInformation[0].GuardrailStatus)
	}
}

func TestMaskedOutputThatDoesNotAlign(t *testing.T) {
	t.Parallel()
	srv, _ := fakeBedrock(t, 200, `{
	  "action": "GUARDRAIL_INTERVENED",
	  "outputs": [{"text": "{EMAIL} {PHONE}"}],
	  "assessments": [{"sensitiveInformationPolicy": {"piiEntities": [{"type": "EMAIL", "action": "ANONYMIZED"}]}}]
	}`)
	g := newGuardrail(t, srv.URL, nil)
	// for the caller to refuse: the masked texts cannot be written back, and the original ones would leak
	if out, _, err := apply(t, g, []string{"a@example.com", "555-0100"}, guardrail.InputRequest); err != nil || len(out.Texts) != 1 {
		t.Fatalf("texts = %q, err = %v", out.Texts, err)
	}
}

// A finding is logged as Bedrock gave it, with the units it bills and what blocked by name.
func TestLoggedFinding(t *testing.T) {
	t.Parallel()
	srv, _ := fakeBedrock(t, 200, `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"no"}],"newField":1,
	  "assessments":[{"topicPolicy":{"topics":[{"name":"Finance","type":"DENY","action":"BLOCKED","detected":true}]},
	    "wordPolicy":{"customWords":[{"match":"secret","action":"BLOCKED"}]}}],
	  "usage":{"topicPolicyUnits":1,"wordPolicyUnits":2}}`)
	_, req, err := apply(t, newGuardrail(t, srv.URL, nil), []string{"secret"}, guardrail.InputRequest)
	if want := "400: {'error': 'Violated guardrail policy', 'bedrock_guardrail_response': 'no', 'guardrailIdentifier': 'gid', 'guardrailVersion': '1', " +
		"'assessments': [{'policy': 'topicPolicy', 'matches': [{'category': 'topics', 'name': 'Finance', 'type': 'DENY', 'action': 'BLOCKED'}]}, " +
		"{'policy': 'wordPolicy', 'matches': [{'category': 'customWords', 'match': '[REDACTED]', 'action': 'BLOCKED'}]}], " +
		"'guardrail_name': 'bedrock-guard', 'guardrail_mode': ['pre_call', 'post_call']}"; err == nil || err.Error() != want {
		t.Errorf("err = %v\nwant  %s", err, want)
	}
	b, _ := json.Marshal(req.GuardrailInformation[0])
	for _, want := range []string{`"newField":1`, `"detected":true`, `"violation_categories":["Finance"]`,
		`"guardrail_action":"GUARDRAIL_INTERVENED"`, `"guardrail_usage":{"topicPolicyUnits":1,"wordPolicyUnits":2}`, `"masked_entity_count":null`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("no %s in %s", want, b)
		}
	}
}

// Only a throttled call is retried, unless the input is too large for any retry.
func TestRetries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status   int
		body     string
		requests int
		kind     string
	}{
		{500, `{"message":"boom"}`, 1, "internal_server_error"},
		{403, `{"error":{"message":"denied"}}`, 1, "permission_error"},
		{429, `{"message":"Input text size exceeds the maximum allowed"}`, 1, "rate_limit_error"},
		{429, `{"message":"slow down"}`, 4, "rate_limit_error"},
	} {
		srv, reqs := fakeBedrock(t, tc.status, tc.body)
		_, req, err := apply(t, newGuardrail(t, srv.URL, nil), []string{"hi"}, guardrail.InputRequest)
		svc, ok := errors.AsType[*hook.ServiceError](err)
		if !ok || svc.StatusCode != tc.status || svc.Type != tc.kind || !strings.Contains(tc.body, svc.Message) {
			t.Errorf("%s: err = %+v", tc.body, err)
		}
		if n := len(reqs()); n != tc.requests {
			t.Errorf("%s: %d requests, want %d", tc.body, n, tc.requests)
		}
		if resp, _ := req.GuardrailInformation[0].GuardrailResponse.(map[string]any); resp["error"] != svc.Message {
			t.Errorf("%s: logged %v", tc.body, resp)
		}
	}
}

func TestProviderErrorIsNotABlock(t *testing.T) {
	t.Parallel()
	srv, _ := fakeBedrock(t, 400, `{"message":"The guardrail identifier is invalid."}`)
	g := newGuardrail(t, srv.URL, nil)

	_, req, err := apply(t, g, []string{"hello"}, guardrail.InputRequest)
	var svcErr *hook.ServiceError
	if !errors.As(err, &svcErr) {
		t.Fatalf("err = %v, want *hook.ServiceError", err)
	}
	if svcErr.StatusCode != 400 || svcErr.Message != "The guardrail identifier is invalid." {
		t.Fatalf("err = %+v", svcErr)
	}
	if req.GuardrailInformation[0].GuardrailStatus != hook.GuardrailFailedToRespond {
		t.Fatalf("status = %v", req.GuardrailInformation[0].GuardrailStatus)
	}
}

func TestBearerToken(t *testing.T) {
	srv, reqs := fakeBedrockTLS(t, 200, `{"action":"NONE"}`)
	g := newGuardrail(t, srv.URL, map[string]any{"api_key": "bedrock-api-key", "aws_access_key_id": nil, "aws_secret_access_key": nil})
	if _, _, err := apply(t, g, []string{"hello"}, guardrail.InputRequest); err != nil {
		t.Fatal(err)
	}
	if got := reqs()[0].Authorization; got != "Bearer bedrock-api-key" {
		t.Fatalf("authorization = %q", got)
	}
}

func TestConfigValidation(t *testing.T) {
	t.Parallel()
	base := guardrail.Base{Name: "b", Mode: guardrail.Mode{guardrail.PreCall}}
	if _, err := bedrock.New(base, guardrail.Params{"guardrailVersion": "1", "aws_region_name": "us-east-1"}); err == nil {
		t.Fatal("expected an error without guardrailIdentifier")
	}
	for _, base := range []guardrail.Base{
		{Name: "b", Mode: guardrail.Mode{"pre_mcp_call"}},
		{Name: "b", Mode: guardrail.Mode{guardrail.LoggingOnly}, LoggingOnlyScope: "both"},
	} {
		if _, err := bedrock.New(base, guardrail.Params{"guardrailIdentifier": "g", "guardrailVersion": "1", "aws_region_name": "us-east-1"}); err == nil {
			t.Errorf("expected an error for %+v", base)
		}
	}
}

// TestUnsupportedChecks refuses the options that would have the guardrail check more than it does.
func TestUnsupportedChecks(t *testing.T) {
	t.Parallel()
	base := guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.PreCall}}
	for option, value := range map[string]any{
		"checks": map[string]any{}, "scan_tool_calls_as_text": true, "scan_tool_descriptions_as_text": true, "contextual_grounding_from_messages": true,
	} {
		params := guardrail.Params{"guardrailIdentifier": "g", "guardrailVersion": "1", "aws_region_name": "us-east-1", option: value}
		if _, err := bedrock.New(base, params); err == nil || !strings.Contains(err.Error(), option) {
			t.Errorf("%s: err = %v", option, err)
		}
		if value == true {
			params[option] = false
			if _, err := bedrock.New(base, params); err != nil {
				t.Errorf("%s off: %v", option, err)
			}
		}
	}
}

// A service that gives no answer is told by its cause alone, without the URL called.
func TestUnreached(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}))
	defer srv.Close()
	_, err := newGuardrail(t, srv.URL, nil).ApplyGuardrail(t.Context(), guardrail.Inputs{Texts: []string{"hi"}}, &hook.Request{}, guardrail.InputRequest)
	if se, ok := errors.AsType[*hook.ServiceError](err); !ok || !se.Unreached || se.Error() != "Server disconnected" {
		t.Errorf("err %v", err)
	}
}

// An answer that is no verdict fails the call, whatever its status: nothing was checked.
func TestAnswerWithoutVerdict(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"Output":{"__type":"com.amazon.coral.service#ThrottlingException"},"Version":"1.0"}`,
		`{"__type":"InternalServerException","message":"no"}`,
		`{"Output":{"__type":"x#AccessDeniedException"},"action":"NONE"}`,
		`{}`,
	} {
		for _, inputType := range []guardrail.InputType{guardrail.InputRequest, guardrail.InputResponse} {
			srv, _ := fakeBedrock(t, 200, body)
			_, req, err := apply(t, newGuardrail(t, srv.URL, nil), []string{"hi"}, inputType)
			if svc, ok := errors.AsType[*hook.ServiceError](err); !ok || svc.StatusCode != 500 {
				t.Errorf("%s of %s: err = %v", body, inputType, err)
			}
			if got := req.GuardrailInformation[0].GuardrailStatus; got != hook.GuardrailFailedToRespond {
				t.Errorf("%s of %s: logged %s", body, inputType, got)
			}
		}
	}
}
