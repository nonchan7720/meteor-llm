package upstream_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/upstream"
)

// fakeBedrock is Bedrock's runtime API: it records the requests and answers InvokeModel with
// message, InvokeModelWithResponseStream with events (as chunks of the event stream), or fails.
type fakeBedrock struct {
	mu      sync.Mutex
	reqs    []*http.Request
	bodies  []map[string]any
	message string
	events  []string
	status  int
}

func (f *fakeBedrock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(b, &body)
	f.mu.Lock()
	f.reqs = append(f.reqs, r)
	f.bodies = append(f.bodies, body)
	f.mu.Unlock()
	if f.status != 0 {
		w.Header().Set("X-Amzn-ErrorType", "ValidationException:http://internal.amazon.com/coral/com.amazon.bedrock/")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(f.status)
		_, _ = io.WriteString(w, `{"message":"messages: field required"}`)
		return
	}
	w.Header().Set("X-Amzn-Requestid", "req-1")
	if strings.HasSuffix(r.URL.Path, "/invoke-with-response-stream") {
		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		enc := eventstream.NewEncoder()
		for _, e := range f.events {
			payload, _ := json.Marshal(map[string]string{"bytes": base64.StdEncoding.EncodeToString([]byte(e))})
			_ = enc.Encode(w, eventstream.Message{Headers: eventstream.Headers{
				{Name: ":message-type", Value: eventstream.StringValue("event")},
				{Name: ":event-type", Value: eventstream.StringValue("chunk")},
				{Name: ":content-type", Value: eventstream.StringValue("application/json")},
			}, Payload: payload})
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, f.message)
}

func bedrockDeployment(endpoint, model string) llm.Deployment {
	return llm.Deployment{ID: "bedrock-" + model, Provider: llm.ProviderBedrock, UpstreamModel: model, AWS: llm.AWS{
		Region: "us-east-1", AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "secret", RuntimeEndpoint: endpoint,
	}}
}

func sendBedrock(t *testing.T, g *upstream.Gateway, d llm.Deployment, header http.Header, body string) (*llm.UpstreamResponse, []byte) {
	t.Helper()
	resp, err := g.Send(context.Background(), llm.UpstreamRequest{Deployment: d, Method: http.MethodPost, Path: "/v1/messages", Header: header, Body: []byte(body)})
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp, out
}

func TestBedrockInvoke(t *testing.T) {
	f := &fakeBedrock{message: `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":1}}`}
	srv := httptest.NewServer(f)
	defer srv.Close()
	g := upstream.New(srv.Client())

	d := bedrockDeployment(srv.URL, "us.anthropic.claude-3-haiku-20240307-v1:0")
	resp, out := sendBedrock(t, g, d, http.Header{"Anthropic-Version": {"2023-06-01"}, "Anthropic-Beta": {"context-1m-2025-08-07, files-api-2025-04-14,no-such-beta"}},
		`{"model":"us.anthropic.claude-3-haiku-20240307-v1:0","max_tokens":10,"stream":false,"speed":"fast","metadata":{"user_id":"u"},
		  "system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral","ttl":"1h","scope":"global"}}],
		  "messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" || !bytes.Contains(out, []byte(`"msg_1"`)) {
		t.Fatalf("response %d %v %s", resp.StatusCode, resp.Header, out)
	}
	r := f.reqs[0]
	if r.URL.EscapedPath() != "/model/us.anthropic.claude-3-haiku-20240307-v1%3A0/invoke" {
		t.Errorf("path %s", r.URL.EscapedPath())
	}
	if auth := r.Header.Get("Authorization"); !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/") || !strings.Contains(auth, "/us-east-1/bedrock/aws4_request") {
		t.Errorf("not signed for bedrock in us-east-1: %q", auth)
	}
	if r.Header.Get("Anthropic-Version") != "" || r.Header.Get("Anthropic-Beta") != "" {
		t.Errorf("Anthropic headers sent to AWS: %v", r.Header)
	}
	// as LiteLLM's AmazonAnthropicClaudeMessagesConfig: the version and the betas Bedrock knows go in
	// the body; model and stream go; cache_control loses scope; fields Bedrock does not take go.
	// Unlike LiteLLM, ttl is kept on every model: the client asked for it
	want := map[string]any{
		"anthropic_version": "bedrock-2023-05-31", "max_tokens": float64(10), "metadata": map[string]any{"user_id": "u"},
		"anthropic_beta": []any{"context-1m-2025-08-07"},
		"system":         []any{map[string]any{"type": "text", "text": "s", "cache_control": map[string]any{"type": "ephemeral", "ttl": "1h"}}},
		"messages":       []any{map[string]any{"role": "user", "content": "hi"}},
	}
	if !reflect.DeepEqual(f.bodies[0], want) {
		t.Errorf("body %v\nwant %v", f.bodies[0], want)
	}

	// the invoke/ route and a region path are not part of the model id; a version the client gives is kept
	d = bedrockDeployment(srv.URL, "invoke/us-east-1/anthropic.claude-3-haiku-20240307-v1:0")
	sendBedrock(t, g, d, nil, `{"model":"x","max_tokens":10,"anthropic_version":"bedrock-2099-01-01","messages":[{"role":"user","content":"hi"}]}`)
	if r := f.reqs[1]; r.URL.EscapedPath() != "/model/anthropic.claude-3-haiku-20240307-v1%3A0/invoke" {
		t.Errorf("path %s", r.URL.EscapedPath())
	}
	if f.bodies[1]["anthropic_version"] != "bedrock-2099-01-01" {
		t.Errorf("body %v", f.bodies[1])
	}
}

func TestBedrockInvokeStream(t *testing.T) {
	events := []string{
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`,
		`{"type":"message_stop","amazon-bedrock-invocationMetrics":{"inputTokenCount":3,"outputTokenCount":1}}`,
	}
	f := &fakeBedrock{events: events}
	srv := httptest.NewServer(f)
	defer srv.Close()
	resp, out := sendBedrock(t, upstream.New(srv.Client()), bedrockDeployment(srv.URL, "anthropic.claude-3-haiku-20240307-v1:0"), nil,
		`{"model":"anthropic.claude-3-haiku-20240307-v1:0","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if p := f.reqs[0].URL.EscapedPath(); p != "/model/anthropic.claude-3-haiku-20240307-v1%3A0/invoke-with-response-stream" {
		t.Errorf("path %s", p)
	}
	if _, ok := f.bodies[0]["stream"]; ok {
		t.Errorf("stream sent: %v", f.bodies[0])
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type %q", ct)
	}
	var want strings.Builder
	for _, e := range events {
		var typ struct{ Type string }
		_ = json.Unmarshal([]byte(e), &typ)
		want.WriteString("event: " + typ.Type + "\ndata: " + e + "\n\n")
	}
	if string(out) != want.String() {
		t.Errorf("stream\n%s\nwant\n%s", out, want.String())
	}
}

// TestBedrockError: Bedrock's error is the provider's response, with its status, written as the
// Messages API's error.
func TestBedrockError(t *testing.T) {
	for _, tt := range []struct {
		status int
		typ    string
	}{
		{http.StatusBadRequest, "invalid_request_error"},
		{http.StatusForbidden, "permission_error"},
		{http.StatusNotFound, "not_found_error"},
		{http.StatusTooManyRequests, "rate_limit_error"},
		{http.StatusInternalServerError, "api_error"},
		{http.StatusServiceUnavailable, "overloaded_error"},
	} {
		f := &fakeBedrock{status: tt.status}
		srv := httptest.NewServer(f)
		resp, out := sendBedrock(t, upstream.New(srv.Client()), bedrockDeployment(srv.URL, "anthropic.claude-3-haiku-20240307-v1:0"), nil, `{"max_tokens":10}`)
		srv.Close()
		want := `{"type":"error","error":{"type":"` + tt.typ + `","message":"messages: field required"}}`
		if resp.StatusCode != tt.status || string(out) != want || resp.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%d: %d %v %s", tt.status, resp.StatusCode, resp.Header, out)
		}
		if len(f.reqs) != 1 {
			t.Errorf("%d: retried: %d requests", tt.status, len(f.reqs))
		}
	}
}

// TestBedrockAPIKey: a Bedrock API key is a bearer token instead of a signature (over HTTPS alone).
func TestBedrockAPIKey(t *testing.T) {
	f := &fakeBedrock{message: `{"id":"msg_1"}`}
	srv := httptest.NewTLSServer(f)
	defer srv.Close()
	d := llm.Deployment{ID: "k", Provider: llm.ProviderBedrock, UpstreamModel: "anthropic.claude-3-haiku-20240307-v1:0", APIKey: "bedrock-api-key",
		AWS: llm.AWS{Region: "us-east-1", RuntimeEndpoint: srv.URL}}
	sendBedrock(t, upstream.New(srv.Client()), d, nil, `{"max_tokens":10,"messages":[]}`)
	if auth := f.reqs[0].Header.Get("Authorization"); auth != "Bearer bedrock-api-key" {
		t.Errorf("Authorization %q", auth)
	}
}

// TestBedrockModel: LiteLLM's routing prefixes and region path are not part of the model id; the
// region of a path or an ARN is the model's.
func TestBedrockModel(t *testing.T) {
	for _, tt := range []struct{ model, id, region string }{
		{"anthropic.claude-3-haiku-20240307-v1:0", "anthropic.claude-3-haiku-20240307-v1:0", ""},
		{"invoke/us.anthropic.claude-3-haiku-20240307-v1:0", "us.anthropic.claude-3-haiku-20240307-v1:0", ""},
		{"bedrock/invoke/anthropic.claude-3-haiku-20240307-v1:0", "anthropic.claude-3-haiku-20240307-v1:0", ""},
		{"eu-west-1/anthropic.claude-3-haiku-20240307-v1:0", "anthropic.claude-3-haiku-20240307-v1:0", "eu-west-1"},
		{"us-gov-west-1/anthropic.claude-3-haiku-20240307-v1:0", "anthropic.claude-3-haiku-20240307-v1:0", "us-gov-west-1"},
		{"invoke/ap-northeast-1/apac.anthropic.claude-3-haiku-20240307-v1:0", "apac.anthropic.claude-3-haiku-20240307-v1:0", "ap-northeast-1"},
		{"arn:aws:bedrock:us-east-2:123456789012:inference-profile/us.anthropic.claude-3-haiku-20240307-v1:0",
			"arn:aws:bedrock:us-east-2:123456789012:inference-profile/us.anthropic.claude-3-haiku-20240307-v1:0", "us-east-2"},
	} {
		if id, region := upstream.BedrockModel(tt.model); id != tt.id || region != tt.region {
			t.Errorf("%s: (%q, %q), want (%q, %q)", tt.model, id, region, tt.id, tt.region)
		}
	}
}

func TestBedrockBetas(t *testing.T) {
	for _, tt := range []struct {
		header []string
		want   any
	}{
		{nil, nil},
		{[]string{"files-api-2025-04-14"}, nil},
		{[]string{`["advanced-tool-use-2025-11-20","effort-2025-11-24"]`}, []any{"effort-2025-11-24", "tool-search-tool-2025-10-19"}},
		{[]string{"tool-search-tool-2025-10-19", "advanced-tool-use-2025-11-20, context-1m-2025-08-07"}, []any{"context-1m-2025-08-07", "tool-search-tool-2025-10-19"}},
	} {
		out, _, err := upstream.BedrockInvokeBody([]byte(`{"max_tokens":1,"anthropic_beta":["x"],"messages":[]}`), http.Header{"Anthropic-Beta": tt.header})
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.Unmarshal(out, &body)
		if !reflect.DeepEqual(body["anthropic_beta"], tt.want) {
			t.Errorf("%q: anthropic_beta %v, want %v", tt.header, body["anthropic_beta"], tt.want)
		}
	}
}

// TestBedrockRegion: with no region set, the model's region signs the request.
func TestBedrockRegion(t *testing.T) {
	f := &fakeBedrock{message: `{"id":"msg_1"}`}
	srv := httptest.NewServer(f)
	defer srv.Close()
	d := bedrockDeployment(srv.URL, "eu-central-1/anthropic.claude-3-haiku-20240307-v1:0")
	d.AWS.Region = ""
	sendBedrock(t, upstream.New(srv.Client()), d, nil, `{"max_tokens":10,"messages":[]}`)
	if auth := f.reqs[0].Header.Get("Authorization"); !strings.Contains(auth, "/eu-central-1/bedrock/aws4_request") {
		t.Errorf("Authorization %q", auth)
	}
}

// TestBedrockEndpoint: as LiteLLM's invoke route, api_base comes before aws_bedrock_runtime_endpoint,
// which comes before AWS_BEDROCK_RUNTIME_ENDPOINT.
func TestBedrockEndpoint(t *testing.T) {
	hit := func() (*fakeBedrock, *httptest.Server) {
		f := &fakeBedrock{message: `{"id":"msg_1"}`}
		return f, httptest.NewServer(f)
	}
	apiBase, apiBaseSrv := hit()
	defer apiBaseSrv.Close()
	runtime, runtimeSrv := hit()
	defer runtimeSrv.Close()
	env, envSrv := hit()
	defer envSrv.Close()
	t.Setenv("AWS_BEDROCK_RUNTIME_ENDPOINT", envSrv.URL)
	g := upstream.New(http.DefaultClient)

	d := bedrockDeployment(runtimeSrv.URL, "anthropic.claude-3-haiku-20240307-v1:0")
	d.APIBase = apiBaseSrv.URL
	sendBedrock(t, g, d, nil, `{"max_tokens":10,"messages":[]}`)
	d = bedrockDeployment(runtimeSrv.URL, "anthropic.claude-3-haiku-20240307-v1:0")
	d.ID = "runtime"
	sendBedrock(t, g, d, nil, `{"max_tokens":10,"messages":[]}`)
	d = bedrockDeployment("", "anthropic.claude-3-haiku-20240307-v1:0")
	d.ID = "env"
	sendBedrock(t, g, d, nil, `{"max_tokens":10,"messages":[]}`)
	if len(apiBase.reqs) != 1 || len(runtime.reqs) != 1 || len(env.reqs) != 1 {
		t.Errorf("requests: api_base %d, runtime endpoint %d, env %d", len(apiBase.reqs), len(runtime.reqs), len(env.reqs))
	}
}

// TestBedrockHeaders: Bedrock's response headers (its request id, its error type) come back with
// the response, as the provider's.
func TestBedrockHeaders(t *testing.T) {
	f := &fakeBedrock{message: `{"id":"msg_1"}`}
	srv := httptest.NewServer(f)
	defer srv.Close()
	resp, _ := sendBedrock(t, upstream.New(srv.Client()), bedrockDeployment(srv.URL, "anthropic.claude-3-haiku-20240307-v1:0"), nil, `{"max_tokens":10,"messages":[]}`)
	if resp.Header.Get("X-Amzn-Requestid") != "req-1" || resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("headers %v", resp.Header)
	}
	f.events = []string{`{"type":"message_stop"}`}
	resp, _ = sendBedrock(t, upstream.New(srv.Client()), bedrockDeployment(srv.URL, "anthropic.claude-3-haiku-20240307-v1:0"), nil, `{"max_tokens":10,"stream":true,"messages":[]}`)
	if resp.Header.Get("X-Amzn-Requestid") != "req-1" || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("stream headers %v", resp.Header)
	}

	f = &fakeBedrock{status: http.StatusBadRequest}
	srv2 := httptest.NewServer(f)
	defer srv2.Close()
	resp, _ = sendBedrock(t, upstream.New(srv2.Client()), bedrockDeployment(srv2.URL, "anthropic.claude-3-haiku-20240307-v1:0"), nil, `{"max_tokens":10}`)
	if got := resp.Header.Get("X-Amzn-Errortype"); got != "ValidationException:http://internal.amazon.com/coral/com.amazon.bedrock/" {
		t.Errorf("X-Amzn-Errortype %q", got)
	}
}
