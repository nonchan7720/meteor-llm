package upstream_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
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
	// exception, if set, is the type and message of an exception the stream ends with
	exception [2]string
	status    int
	// pause comes before each event; after breakAfter events (when set), the stream stalls or
	// drops as broken says
	pause      time.Duration
	breakAfter int
	broken     string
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
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		for i, e := range f.events {
			if f.broken != "" && i == f.breakAfter {
				if f.broken == "stall" {
					<-r.Context().Done()
				} else if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
					_ = conn.Close()
				}
				return
			}
			time.Sleep(f.pause)
			payload, _ := json.Marshal(map[string]string{"bytes": base64.StdEncoding.EncodeToString([]byte(e))})
			_ = enc.Encode(w, eventstream.Message{Headers: eventstream.Headers{
				{Name: ":message-type", Value: eventstream.StringValue("event")},
				{Name: ":event-type", Value: eventstream.StringValue("chunk")},
				{Name: ":content-type", Value: eventstream.StringValue("application/json")},
			}, Payload: payload})
			w.(http.Flusher).Flush()
		}
		if f.exception[0] != "" {
			payload, _ := json.Marshal(map[string]string{"message": f.exception[1]})
			_ = enc.Encode(w, eventstream.Message{Headers: eventstream.Headers{
				{Name: ":message-type", Value: eventstream.StringValue("exception")},
				{Name: ":exception-type", Value: eventstream.StringValue(f.exception[0])},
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
	t.Parallel()
	f := &fakeBedrock{message: `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":1}}`}
	srv := httptest.NewServer(f)
	defer srv.Close()
	g := upstream.New(srv.Client())

	d := bedrockDeployment(srv.URL, "us.anthropic.claude-3-haiku-20240307-v1:0")
	resp, out := sendBedrock(t, g, d, http.Header{"Anthropic-Version": {"2023-06-01"}, "Anthropic-Beta": {"context-1m-2025-08-07, files-api-2025-04-14,no-such-beta"}},
		`{"model":"us.anthropic.claude-3-haiku-20240307-v1:0","max_tokens":10,"stream":false,"metadata":{"user_id":"u","other":1},
		  "system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral","ttl":"1h","scope":"global"}}],
		  "messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" || !bytes.Contains(out, []byte(`"msg_1"`)) {
		t.Fatalf("response %d %v %s", resp.StatusCode, resp.Header, out)
	}
	if want := srv.URL + "/model/us.anthropic.claude-3-haiku-20240307-v1:0/invoke"; resp.URL != want {
		t.Errorf("URL %s, want %s", resp.URL, want)
	}
	r := f.reqs[0]
	if r.URL.EscapedPath() != "/model/us.anthropic.claude-3-haiku-20240307-v1%3A0/invoke" {
		t.Errorf("path %s", r.URL.EscapedPath())
	}
	if auth := r.Header.Get("Authorization"); !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/") || !strings.Contains(auth, "/us-east-1/bedrock/aws4_request") {
		t.Errorf("not signed for bedrock in us-east-1: %q", auth)
	}
	// the version is not sent; the betas Bedrock serves are, as LiteLLM sends them
	if r.Header.Get("Anthropic-Version") != "" || r.Header.Get("Anthropic-Beta") != "context-1m-2025-08-07" {
		t.Errorf("Anthropic headers sent to AWS: %v", r.Header)
	}
	// as LiteLLM's AmazonAnthropicClaudeMessagesConfig (pkg/domain/translate/bedrockinvoke): the version
	// and the betas Bedrock knows go in the body; model and stream go; metadata keeps user_id alone;
	// cache_control loses scope, and its ttl on a model that takes none
	want := map[string]any{
		"anthropic_version": "bedrock-2023-05-31", "max_tokens": float64(10), "metadata": map[string]any{"user_id": "u"},
		"anthropic_beta": []any{"context-1m-2025-08-07"},
		"system":         []any{map[string]any{"type": "text", "text": "s", "cache_control": map[string]any{"type": "ephemeral"}}},
		"messages":       []any{map[string]any{"role": "user", "content": "hi"}},
	}
	if !reflect.DeepEqual(f.bodies[0], want) {
		t.Errorf("body %v\nwant %v", f.bodies[0], want)
	}

	// the invoke/ route and a region path are not part of the model id; as LiteLLM, the version is
	// Bedrock's whatever the client gives
	d = bedrockDeployment(srv.URL, "invoke/us-east-1/anthropic.claude-3-haiku-20240307-v1:0")
	sendBedrock(t, g, d, nil, `{"model":"x","max_tokens":10,"anthropic_version":"bedrock-2099-01-01","messages":[{"role":"user","content":"hi"}]}`)
	if r := f.reqs[1]; r.URL.EscapedPath() != "/model/anthropic.claude-3-haiku-20240307-v1%3A0/invoke" {
		t.Errorf("path %s", r.URL.EscapedPath())
	}
	if f.bodies[1]["anthropic_version"] != "bedrock-2023-05-31" {
		t.Errorf("body %v", f.bodies[1])
	}
}

// TestBedrockSent: the gateway says what it sends though nothing answers: the URL LiteLLM logs, where an
// ARN alone is escaped on the invoke route and any model id on the converse route, and the request it logs.
func TestBedrockSent(t *testing.T) {
	t.Parallel()
	arn := "arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-sonnet-4-5-20250929-v1:0"
	escaped := "arn%3Aaws%3Abedrock%3Aus-east-1%3A123456789012%3Ainference-profile%2Fus.anthropic.claude-sonnet-4-5-20250929-v1%3A0"
	for _, c := range []struct {
		name, base, model, path, want string
		stream                        bool
	}{
		{"region", "", "us-west-2/anthropic.claude-3-haiku-20240307-v1:0", "/v1/messages",
			"https://bedrock-runtime.us-east-1.amazonaws.com/model/anthropic.claude-3-haiku-20240307-v1:0/invoke", false},
		{"stream", "https://bedrock.test/", "invoke/anthropic.claude-3-haiku-20240307-v1:0", "/v1/messages",
			"https://bedrock.test/model/anthropic.claude-3-haiku-20240307-v1:0/invoke-with-response-stream", true},
		{"arn", "https://bedrock.test", arn, "/v1/messages", "https://bedrock.test/model/" + escaped + "/invoke", false},
		{"converse", "https://bedrock.test/", "amazon.nova-lite-v1:0", llm.BedrockConversePath,
			"https://bedrock.test/model/amazon.nova-lite-v1%3A0/converse", false},
		{"converse stream", "https://bedrock.test", "amazon.nova-lite-v1:0", llm.BedrockConversePath,
			"https://bedrock.test/model/amazon.nova-lite-v1%3A0/converse-stream", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("unreachable") })}
			body, _ := json.Marshal(map[string]any{"max_tokens": 10, "stream": c.stream, "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
			sent := &llm.Sent{}
			if _, err := upstream.New(client).Send(context.Background(), llm.UpstreamRequest{
				Deployment: bedrockDeployment(c.base, c.model), Method: http.MethodPost, Path: c.path, Body: body, Stream: c.stream, Sent: sent,
			}); err == nil {
				t.Fatal("no error")
			}
			if sent.URL != c.want {
				t.Errorf("URL %s\nwant %s", sent.URL, c.want)
			}
			if logged := sent.Request != nil; logged != (c.path == "/v1/messages") {
				t.Errorf("logged request %v", sent.Request)
			}
		})
	}
}

// TestBedrockRefused: a request LiteLLM refuses is not sent, and its error is LiteLLM's.
func TestBedrockRefused(t *testing.T) {
	t.Parallel()
	f := &fakeBedrock{message: `{"id":"msg_1"}`}
	srv := httptest.NewServer(f)
	defer srv.Close()
	_, err := upstream.New(srv.Client()).Send(context.Background(), llm.UpstreamRequest{
		Deployment: bedrockDeployment(srv.URL, "anthropic.claude-3-haiku-20240307-v1:0"), Method: http.MethodPost, Path: "/v1/messages",
		Body: []byte(`{"max_tokens":10,"speed":"fast","messages":[{"role":"user","content":"hi"}]}`),
	})
	e, ok := errors.AsType[*hook.HTTPError](err)
	if !ok || e.StatusCode != http.StatusBadRequest || !strings.HasPrefix(e.Detail.(string), "anthropic.claude-3-haiku-20240307-v1:0 does not support speed=\"fast\".") {
		t.Fatalf("error %v", err)
	}
	if len(f.reqs) != 0 {
		t.Errorf("sent %d requests", len(f.reqs))
	}
}

// TestBedrockDropsParams: with DropParams, what the model cannot serve is left out instead.
func TestBedrockDropsParams(t *testing.T) {
	t.Parallel()
	f := &fakeBedrock{message: `{"id":"msg_1"}`}
	srv := httptest.NewServer(f)
	defer srv.Close()
	resp, err := upstream.New(srv.Client()).Send(context.Background(), llm.UpstreamRequest{
		Deployment: bedrockDeployment(srv.URL, "anthropic.claude-3-haiku-20240307-v1:0"), Method: http.MethodPost, Path: "/v1/messages",
		Body:       []byte(`{"max_tokens":10,"speed":"fast","messages":[{"role":"user","content":"hi"}]}`),
		DropParams: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(f.bodies) != 1 {
		t.Fatalf("sent %d requests", len(f.bodies))
	}
	if _, ok := f.bodies[0]["speed"]; ok {
		t.Errorf("speed sent: %v", f.bodies[0])
	}
}

func TestBedrockInvokeStream(t *testing.T) {
	t.Parallel()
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
	// as LiteLLM: the invocation metrics become the usage of message_stop, and message_delta, held
	// until message_stop, gets its input token count
	want := "event: message_start\ndata: " + events[0] + "\n\n" +
		"event: content_block_start\ndata: " + events[1] + "\n\n" +
		"event: content_block_delta\ndata: " + events[2] + "\n\n" +
		"event: content_block_stop\ndata: " + events[3] + "\n\n" +
		"event: message_delta\ndata: " + `{"delta":{"stop_reason":"end_turn"},"type":"message_delta","usage":{"input_tokens":3,"output_tokens":1}}` + "\n\n" +
		"event: message_stop\ndata: " + `{"type":"message_stop","usage":{"input_tokens":3,"output_tokens":1}}` + "\n\n"
	if !sameEvents(t, out, want) {
		t.Errorf("stream\n%s\nwant\n%s", out, want)
	}
}

// TestBedrockStreamException: an exception of Bedrock's event stream ends the stream with an error event
// of LiteLLM's status and message; a stream that ends without message_stop ends with LiteLLM's
// incomplete-stream error.
func TestBedrockStreamException(t *testing.T) {
	t.Parallel()
	start := `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}`
	f := &fakeBedrock{events: []string{start}, exception: [2]string{"throttlingException", "Too many requests"}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	d := bedrockDeployment(srv.URL, "anthropic.claude-3-haiku-20240307-v1:0")
	body := `{"max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	resp, out := sendBedrock(t, upstream.New(srv.Client()), d, nil, body)
	// the logs report it as the BedrockError LiteLLM raises, of the exception's status
	if rb, ok := resp.Body.(llm.RelayedBody); !ok {
		t.Errorf("the stream's body %T does not report the exception", resp.Body)
	} else if he, ok := errors.AsType[*hook.HTTPError](rb.Failure()); !ok || he.StatusCode != http.StatusTooManyRequests || he.Class != "BedrockError" {
		t.Errorf("failure %v, want the BedrockError of a 429", rb.Failure())
	}
	want := "event: message_start\ndata: " + start + "\n\n" +
		`event: error` + "\n" + `data: {"type":"error","error":{"type":"rate_limit_error","message":"Bedrock ended the stream with throttlingException: {\"message\":\"Too many requests\"}"}}` + "\n\n"
	if !sameEvents(t, out, want) {
		t.Errorf("stream\n%s\nwant\n%s", out, want)
	}

	f.exception = [2]string{}
	_, out = sendBedrock(t, upstream.New(srv.Client()), d, nil, body)
	if !bytes.Contains(out, []byte("event: error\ndata: ")) || !bytes.Contains(out, []byte(`"type":"api_error"`)) {
		t.Errorf("stream without message_stop\n%s", out)
	}

	// an exception before the first chunk is answered, as LiteLLM does, as a JSON error with its status
	f.events, f.exception = nil, [2]string{"throttlingException", "Too many requests"}
	resp, out = sendBedrock(t, upstream.New(srv.Client()), d, nil, body)
	wantErr := `{"type":"error","error":{"type":"rate_limit_error","message":"Bedrock ended the stream with throttlingException: {\"message\":\"Too many requests\"}"}}`
	if resp.StatusCode != http.StatusTooManyRequests || !resp.StreamFailed || resp.Class != "BedrockError" || resp.Header.Get("Content-Type") != "application/json" || string(out) != wantErr {
		t.Errorf("exception first: %d %v %s", resp.StatusCode, resp.Header, out)
	}
}

// sameEvents is whether two event streams have the same events, in order, with the same JSON data.
func sameEvents(t *testing.T, got []byte, want string) bool {
	t.Helper()
	parse := func(s string) []any {
		var out []any
		for e := range strings.SplitSeq(strings.TrimSpace(s), "\n\n") {
			name, data, _ := strings.Cut(e, "\ndata: ")
			var v any
			if err := json.Unmarshal([]byte(data), &v); err != nil {
				t.Fatalf("event %q: %v", e, err)
			}
			out = append(out, []any{name, v})
		}
		return out
	}
	return reflect.DeepEqual(parse(string(got)), parse(want))
}

// TestBedrockError: Bedrock's error is the provider's response, with its status, written as the
// Messages API's error.
func TestBedrockError(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		status int
		typ    string
	}{
		{http.StatusBadRequest, "invalid_request_error"},
		{http.StatusForbidden, "permission_error"},
		{http.StatusNotFound, "not_found_error"},
		{http.StatusTooManyRequests, "rate_limit_error"},
		{http.StatusInternalServerError, "api_error"},
		{http.StatusServiceUnavailable, "api_error"}, // LiteLLM's ANTHROPIC_ERROR_TYPE_MAP has no 503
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
	t.Parallel()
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
	t.Parallel()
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

// TestBedrockBetas: the client's anthropic-beta reaches Bedrock in the body, as Bedrock names the betas
// it takes; the others are dropped.
func TestBedrockBetas(t *testing.T) {
	t.Parallel()
	f := &fakeBedrock{message: `{"id":"msg_1"}`}
	srv := httptest.NewServer(f)
	defer srv.Close()
	g := upstream.New(srv.Client())
	for i, tt := range []struct {
		header     []string
		want       any
		wantHeader string
	}{
		{nil, nil, ""},
		{[]string{"files-api-2025-04-14"}, nil, ""},
		{[]string{"tool-search-tool-2025-10-19", "advanced-tool-use-2025-11-20, context-1m-2025-08-07"},
			[]any{"context-1m-2025-08-07", "tool-search-tool-2025-10-19"}, "context-1m-2025-08-07,tool-search-tool-2025-10-19"},
	} {
		sendBedrock(t, g, bedrockDeployment(srv.URL, "anthropic.claude-3-haiku-20240307-v1:0"), http.Header{"Anthropic-Beta": tt.header},
			`{"max_tokens":1,"anthropic_beta":["x"],"messages":[{"role":"user","content":"hi"}]}`)
		if !reflect.DeepEqual(f.bodies[i]["anthropic_beta"], tt.want) {
			t.Errorf("%q: anthropic_beta %v, want %v", tt.header, f.bodies[i]["anthropic_beta"], tt.want)
		}
		if got := f.reqs[i].Header.Values("Anthropic-Beta"); strings.Join(got, "|") != tt.wantHeader {
			t.Errorf("%q: anthropic-beta header %q, want %q", tt.header, got, tt.wantHeader)
		}
	}
}

// TestBedrockRegion: with no region set, the model's region signs the request.
func TestBedrockRegion(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

// TestBedrockRequestBody: the SDK's request body reaches net/http without its WriteTo, which fails
// once the SDK has closed the body; net/http, still checking the body then, would close the
// connection of the stream being read (see awsconfig.HTTPClient).
func TestBedrockRequestBody(t *testing.T) {
	t.Parallel()
	f := &fakeBedrock{events: []string{`{"type":"message_stop"}`}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	var writerTo atomic.Bool
	client := srv.Client()
	inner := client.Transport
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if _, ok := r.Body.(io.WriterTo); ok {
			writerTo.Store(true)
		}
		return inner.RoundTrip(r)
	})
	d := bedrockDeployment(srv.URL, "anthropic.claude-3-haiku-20240307-v1:0")
	sendBedrock(t, upstream.New(client), d, nil, `{"max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	sendBedrock(t, upstream.New(client), d, nil, `{"max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
	if writerTo.Load() {
		t.Error("net/http got a request body with WriteTo")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestBedrockUndecodableChunk: a chunk that is not a JSON object ends the stream with an api_error, or,
// as the first chunk, is answered as a 500 JSON error, as LiteLLM's relay does.
func TestBedrockUndecodableChunk(t *testing.T) {
	t.Parallel()
	start := `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}`
	f := &fakeBedrock{events: []string{start, `not json`, `{"type":"message_stop"}`}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	d := bedrockDeployment(srv.URL, "anthropic.claude-3-haiku-20240307-v1:0")
	body := `{"max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	_, out := sendBedrock(t, upstream.New(srv.Client()), d, nil, body)
	want := "event: message_start\ndata: " + start + "\n\n" +
		"event: error\ndata: " + `{"type":"error","error":{"type":"api_error","message":"the Bedrock chunk is not valid JSON: invalid character 'o' in literal null (expecting 'u')"}}` + "\n\n"
	if !sameEvents(t, out, want) {
		t.Errorf("stream\n%s\nwant\n%s", out, want)
	}

	f.events = []string{`[1]`, `{"type":"message_stop"}`}
	resp, out := sendBedrock(t, upstream.New(srv.Client()), d, nil, body)
	wantErr := `{"type":"error","error":{"type":"api_error","message":"the Bedrock chunk is a JSON array, not an object"}}`
	if resp.StatusCode != http.StatusInternalServerError || !resp.StreamFailed || resp.Header.Get("Content-Type") != "application/json" || string(out) != wantErr {
		t.Errorf("undecodable first: %d %v %s", resp.StatusCode, resp.Header, out)
	}
}

// TestBedrockExtraHeaders: a deployment's extra_headers go with the request to Bedrock, signed, as
// LiteLLM sends them.
func TestBedrockExtraHeaders(t *testing.T) {
	t.Parallel()
	f := &fakeBedrock{message: `{"id":"msg_1"}`}
	srv := httptest.NewServer(f)
	defer srv.Close()
	d := bedrockDeployment(srv.URL, "anthropic.claude-3-haiku-20240307-v1:0")
	d.ExtraHeaders = map[string]string{"X-Team": "a", "X-Amzn-Bedrock-Trace": "ENABLED"}
	sendBedrock(t, upstream.New(srv.Client()), d, nil, `{"max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
	r := f.reqs[0]
	if r.Header.Get("X-Team") != "a" {
		t.Errorf("headers %v", r.Header)
	}
	// signed as LiteLLM signs them: AWS's own headers are, others are added after signing
	if auth := r.Header.Get("Authorization"); strings.Contains(auth, "x-team") || !strings.Contains(auth, "x-amzn-bedrock-trace") {
		t.Errorf("signed headers: %s", auth)
	}

	// an Authorization that is not SigV4 replaces the signature
	d.ExtraHeaders = map[string]string{"Authorization": "Basic Zm9vOmJhcg=="}
	sendBedrock(t, upstream.New(srv.Client()), d, nil, `{"max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
	if got := f.reqs[1].Header.Get("Authorization"); got != "Basic Zm9vOmJhcg==" {
		t.Errorf("authorization %s", got)
	}
}

// TestBedrockBrokenStream: as LiteLLM's, the timeout bounds each read of an InvokeModel stream, and a
// stream that stalls or is cut short ends with the error event of its transport's exception.
func TestBedrockBrokenStream(t *testing.T) {
	t.Parallel()
	start := `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}`
	delta := `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`
	events := []string{start, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`, delta,
		`{"type":"content_block_stop","index":0}`, `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`, `{"type":"message_stop"}`}
	body := `{"max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	for _, tt := range []struct {
		name    string
		f       *fakeBedrock
		timeout time.Duration
		message string
		// read is how reading Bedrock's body failed, as the stream's body reports it
		read llm.ReadKind
	}{
		// the whole stream takes longer than the timeout, no read of it nearly as long
		{"slow", &fakeBedrock{events: events, pause: 250 * time.Millisecond}, time.Second, "", 0},
		{"stalled", &fakeBedrock{events: events, breakAfter: 3, broken: "stall"}, 150 * time.Millisecond, "reading the provider's response: nothing came for 150ms", llm.ReadTimeout},
		{"dropped", &fakeBedrock{events: events, breakAfter: 3, broken: "drop"}, time.Second,
			"reading the provider's response: the connection closed before the response was complete", llm.ReadIncomplete},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel() // each case has its own server
			srv := httptest.NewServer(tt.f)
			defer srv.Close()
			d := bedrockDeployment(srv.URL, "anthropic.claude-3-haiku-20240307-v1:0")
			d.Timeout = tt.timeout
			resp, out := sendBedrock(t, upstream.New(srv.Client()), d, nil, body)
			checkReadFailure(t, resp, tt.message != "", tt.read)
			if tt.message == "" {
				if !strings.Contains(string(out), "event: message_stop") || strings.Contains(string(out), "event: error") {
					t.Errorf("stream\n%s", out)
				}
				return
			}
			last := strings.TrimSpace(string(out))
			last = last[strings.LastIndex(last, "\n\n")+2:]
			data, isError := strings.CutPrefix(last, "event: error\ndata: ")
			var e struct {
				Type  string            `json:"type"`
				Error map[string]string `json:"error"`
			}
			if !isError || json.Unmarshal([]byte(data), &e) != nil || e.Type != "error" || e.Error["type"] != "api_error" ||
				e.Error["message"] != tt.message || !strings.Contains(string(out), `"text":"hi"`) {
				t.Errorf("stream\n%s\nwant it to end with the api_error %q", out, tt.message)
			}
		})
	}
}

// checkReadFailure checks the failure reading the provider's body that a relayed stream's body
// reports once read: one of kind if failed, else none.
func checkReadFailure(t *testing.T, resp *llm.UpstreamResponse, failed bool, kind llm.ReadKind) {
	t.Helper()
	body, ok := resp.Body.(llm.RelayedBody)
	if !ok {
		t.Fatalf("the stream's body %T does not report how reading the provider's failed", resp.Body)
	}
	re, _ := errors.AsType[*llm.ReadError](body.Failure())
	switch {
	case !failed && body.Failure() != nil:
		t.Errorf("failure %#v, want none", body.Failure())
	case failed && (re == nil || re.Kind != kind):
		t.Errorf("read failure %+v, want one of kind %v", re, kind)
	}
}
