package upstream_test

import (
	"context"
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

// converseEvent is a message of Bedrock's ConverseStream event stream: an event or an exception.
type converseEvent struct {
	event, exception, payload string
}

// fakeConverse is Bedrock's Converse API: it records the requests and answers Converse with
// message, ConverseStream with events, or fails with status.
type fakeConverse struct {
	mu      sync.Mutex
	reqs    []*http.Request
	bodies  []map[string]any
	message string
	events  []converseEvent
	status  int
}

func (f *fakeConverse) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
		_, _ = io.WriteString(w, `{"message":"The provided model identifier is invalid."}`)
		return
	}
	if !strings.HasSuffix(r.URL.Path, "/converse-stream") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, f.message)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
	enc := eventstream.NewEncoder()
	for _, e := range f.events {
		h := eventstream.Headers{
			{Name: ":message-type", Value: eventstream.StringValue("event")},
			{Name: ":event-type", Value: eventstream.StringValue(e.event)},
			{Name: ":content-type", Value: eventstream.StringValue("application/json")},
		}
		if e.exception != "" {
			h = eventstream.Headers{
				{Name: ":message-type", Value: eventstream.StringValue("exception")},
				{Name: ":exception-type", Value: eventstream.StringValue(e.exception)},
				{Name: ":content-type", Value: eventstream.StringValue("application/json")},
			}
		}
		_ = enc.Encode(w, eventstream.Message{Headers: h, Payload: []byte(e.payload)})
	}
}

func sendConverse(t *testing.T, g *upstream.Gateway, d llm.Deployment, body string) (*llm.UpstreamResponse, []byte) {
	t.Helper()
	resp, err := g.Send(context.Background(), llm.UpstreamRequest{Deployment: d, Method: http.MethodPost, Path: llm.BedrockConversePath, Body: []byte(body)})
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

// TestBedrockConverse: a Converse request goes to the model's converse, signed for bedrock, with the
// body as it is but model and stream; Bedrock's answer comes back as it is.
func TestBedrockConverseText(t *testing.T) {
	answer := `{"output":{"message":{"role":"assistant","content":[{"text":"hi"}]}},"stopReason":"end_turn","usage":{"inputTokens":3,"outputTokens":1,"totalTokens":4}}`
	f := &fakeConverse{message: answer}
	srv := httptest.NewServer(f)
	defer srv.Close()
	g := upstream.New(srv.Client())

	d := bedrockDeployment(srv.URL, "converse/eu-west-1/amazon.nova-lite-v1:0")
	resp, out := sendConverse(t, g, d, `{"model":"converse/eu-west-1/amazon.nova-lite-v1:0","messages":[{"role":"user","content":[{"text":"<hi>"}]}],"inferenceConfig":{"maxTokens":10}}`)
	if resp.StatusCode != http.StatusOK || string(out) != answer {
		t.Fatalf("response %d %s", resp.StatusCode, out)
	}
	r := f.reqs[0]
	if r.URL.EscapedPath() != "/model/amazon.nova-lite-v1%3A0/converse" {
		t.Errorf("path %s", r.URL.EscapedPath())
	}
	// the deployment's region comes before the model's
	if auth := r.Header.Get("Authorization"); !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/") || !strings.Contains(auth, "/us-east-1/bedrock/aws4_request") {
		t.Errorf("not signed for bedrock in us-east-1: %q", auth)
	}
	if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("X-Amz-Date") == "" {
		t.Errorf("headers %v", r.Header)
	}
	want := map[string]any{
		"messages":        []any{map[string]any{"role": "user", "content": []any{map[string]any{"text": "<hi>"}}}},
		"inferenceConfig": map[string]any{"maxTokens": float64(10)},
	}
	if !reflect.DeepEqual(f.bodies[0], want) {
		t.Errorf("body %v\nwant %v", f.bodies[0], want)
	}

	// with no region set, the model's signs the request
	d.ID, d.AWS.Region = "no-region", ""
	sendConverse(t, g, d, `{"messages":[]}`)
	if auth := f.reqs[1].Header.Get("Authorization"); !strings.Contains(auth, "/eu-west-1/bedrock/aws4_request") {
		t.Errorf("Authorization %q", auth)
	}
}

// TestBedrockConverseStream: ConverseStream's events are written as server-sent events named by
// their type, and an exception as an exception event.
func TestBedrockConverseStream(t *testing.T) {
	f := &fakeConverse{events: []converseEvent{
		{event: "messageStart", payload: `{"p":"abc","role":"assistant"}`},
		{event: "contentBlockDelta", payload: `{"contentBlockIndex":0,"delta":{"text":"hi"},"p":"abcd"}`},
		{event: "contentBlockStop", payload: `{"contentBlockIndex":0,"p":"ab"}`},
		{event: "messageStop", payload: `{"p":"a","stopReason":"end_turn"}`},
		{event: "metadata", payload: `{"metrics":{"latencyMs":10},"p":"a","usage":{"inputTokens":3,"outputTokens":1,"totalTokens":4}}`},
		{exception: "throttlingException", payload: `{"message":"Too many requests"}`},
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	resp, out := sendConverse(t, upstream.New(srv.Client()), bedrockDeployment(srv.URL, "amazon.nova-lite-v1:0"), `{"model":"x","stream":true,"messages":[]}`)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("response %d %v", resp.StatusCode, resp.Header)
	}
	if p := f.reqs[0].URL.EscapedPath(); p != "/model/amazon.nova-lite-v1%3A0/converse-stream" {
		t.Errorf("path %s", p)
	}
	if !reflect.DeepEqual(f.bodies[0], map[string]any{"messages": []any{}}) {
		t.Errorf("body %v", f.bodies[0])
	}
	var want strings.Builder
	for _, e := range f.events[:5] {
		want.WriteString("event: " + e.event + "\ndata: " + e.payload + "\n\n")
	}
	want.WriteString("event: exception\ndata: {\"exceptionType\":\"throttlingException\",\"message\":\"Too many requests\",\"body\":\"{\\\"message\\\":\\\"Too many requests\\\"}\"}\n\n")
	if string(out) != want.String() {
		t.Errorf("stream\n%s\nwant\n%s", out, want.String())
	}
}

// TestBedrockConverseError: Bedrock's error is the provider's response as Bedrock gave it.
func TestBedrockConverseError(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusTooManyRequests, http.StatusInternalServerError} {
		f := &fakeConverse{status: status}
		srv := httptest.NewServer(f)
		resp, out := sendConverse(t, upstream.New(srv.Client()), bedrockDeployment(srv.URL, "amazon.nova-lite-v1:0"), `{"messages":[],"stream":true}`)
		srv.Close()
		if resp.StatusCode != status || string(out) != `{"message":"The provided model identifier is invalid."}` {
			t.Errorf("%d: %d %s", status, resp.StatusCode, out)
		}
		if len(f.reqs) != 1 {
			t.Errorf("%d: %d requests", status, len(f.reqs))
		}
	}
}

// TestBedrockConverseAPIKey: a Bedrock API key is a bearer token instead of a signature, sent over
// HTTPS alone (as the SDK does for InvokeModel).
func TestBedrockConverseAPIKey(t *testing.T) {
	f := &fakeConverse{message: `{}`}
	srv := httptest.NewTLSServer(f)
	defer srv.Close()
	d := bedrockDeployment(srv.URL, "amazon.nova-lite-v1:0")
	d.APIKey = "bedrock-api-key"
	sendConverse(t, upstream.New(srv.Client()), d, `{"messages":[]}`)
	if auth := f.reqs[0].Header.Get("Authorization"); auth != "Bearer bedrock-api-key" {
		t.Errorf("Authorization %q", auth)
	}

	plain := httptest.NewServer(f)
	defer plain.Close()
	d = bedrockDeployment(plain.URL, "amazon.nova-lite-v1:0")
	d.APIKey = "bedrock-api-key"
	_, err := upstream.New(plain.Client()).Send(context.Background(), llm.UpstreamRequest{Deployment: d, Method: http.MethodPost, Path: llm.BedrockConversePath, Body: []byte(`{"messages":[]}`)})
	if err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Errorf("err = %v, want a refusal to send the key over plain HTTP", err)
	}
	if len(f.reqs) != 1 {
		t.Errorf("%d requests, want the key over plain HTTP never sent", len(f.reqs))
	}
}

// TestBedrockConverseHeaders: Bedrock's response headers come back, also on a stream.
func TestBedrockConverseHeaders(t *testing.T) {
	f := &fakeConverse{message: `{}`, events: []converseEvent{{event: "messageStop", payload: `{"stopReason":"end_turn"}`}}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Amzn-Requestid", "req-1")
		f.ServeHTTP(w, r)
	}))
	defer srv.Close()
	d := bedrockDeployment(srv.URL, "amazon.nova-lite-v1:0")
	resp, _ := sendConverse(t, upstream.New(srv.Client()), d, `{"messages":[]}`)
	if resp.Header.Get("X-Amzn-Requestid") != "req-1" || resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("headers %v", resp.Header)
	}
	resp, _ = sendConverse(t, upstream.New(srv.Client()), d, `{"messages":[],"stream":true}`)
	if resp.Header.Get("X-Amzn-Requestid") != "req-1" || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("stream headers %v", resp.Header)
	}
}

// TestBedrockConverseModel: as LiteLLM's converse handler, one routing prefix, a region path and a
// nova spec are not part of the model id; the region of a path or an ARN is the model's.
func TestBedrockConverseModel(t *testing.T) {
	for _, tt := range []struct{ model, id, region string }{
		{"amazon.nova-lite-v1:0", "amazon.nova-lite-v1:0", ""},
		{"bedrock/converse/amazon.nova-lite-v1:0", "amazon.nova-lite-v1:0", ""},
		{"converse/us.amazon.nova-lite-v1:0", "us.amazon.nova-lite-v1:0", ""},
		{"bedrock/ap-northeast-1/meta.llama3-8b-instruct-v1:0", "meta.llama3-8b-instruct-v1:0", "ap-northeast-1"},
		{"nova/my-custom-nova", "my-custom-nova", ""},
		{"eu-west-1/nova-2/my-custom-nova", "my-custom-nova", "eu-west-1"},
		{"arn:aws:bedrock:us-east-2:123456789012:application-inference-profile/abc",
			"arn:aws:bedrock:us-east-2:123456789012:application-inference-profile/abc", "us-east-2"},
	} {
		if id, region := upstream.BedrockConverseModel(tt.model); id != tt.id || region != tt.region {
			t.Errorf("%s: (%q, %q), want (%q, %q)", tt.model, id, region, tt.id, tt.region)
		}
	}
}
