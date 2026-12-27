package upstream_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/converse"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/upstream"
)

// converseEvent is a message of Bedrock's ConverseStream event stream: an event, an exception, or
// an error message (errorCode). broken, instead, breaks the stream there: "truncate" ends the body
// inside the event, "corrupt" sends it with a wrong checksum, "drop" closes the connection, "stall"
// sends nothing for stall.
type converseEvent struct {
	event, exception, errorCode, payload string
	broken                               string
	stall                                time.Duration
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
		if e.errorCode != "" {
			h = eventstream.Headers{
				{Name: ":message-type", Value: eventstream.StringValue("error")},
				{Name: ":error-code", Value: eventstream.StringValue(e.errorCode)},
				{Name: ":error-message", Value: eventstream.StringValue("header message")},
			}
		}
		var msg bytes.Buffer
		_ = enc.Encode(&msg, eventstream.Message{Headers: h, Payload: []byte(e.payload)})
		switch e.broken {
		case "truncate":
			_, _ = w.Write(msg.Bytes()[:msg.Len()/2])
			return
		case "corrupt":
			b := msg.Bytes()
			b[len(b)-1] ^= 0xff
		case "drop":
			w.(http.Flusher).Flush()
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		case "stall":
			w.(http.Flusher).Flush()
			time.Sleep(e.stall)
			continue
		}
		_, _ = w.Write(msg.Bytes())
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

// TestBedrockConverseEndpointSuffix: as LiteLLM, the endpoint drops an OpenAI route it ends with
// (bedrock-runtime's OpenAI-compatible base) and its trailing slashes before the model's route.
func TestBedrockConverseEndpointSuffix(t *testing.T) {
	t.Parallel()
	f := &fakeConverse{message: `{}`}
	srv := httptest.NewServer(f)
	defer srv.Close()
	for _, tt := range []struct{ suffix, path string }{
		{"", "/model/amazon.nova-lite-v1%3A0/converse"},
		{"//", "/model/amazon.nova-lite-v1%3A0/converse"},
		{"/openai/v1", "/model/amazon.nova-lite-v1%3A0/converse"},
		{"/openai/v1/", "/model/amazon.nova-lite-v1%3A0/converse"},
		{"/openai/v1/chat/completions", "/model/amazon.nova-lite-v1%3A0/converse"},
		{"/gw/v1/chat/completions", "/gw/model/amazon.nova-lite-v1%3A0/converse"},
		{"/gw/chat/completions", "/gw/model/amazon.nova-lite-v1%3A0/converse"},
		{"/gw/openai/v1/responses", "/gw/model/amazon.nova-lite-v1%3A0/converse"},
		{"/gw/v1/responses", "/gw/model/amazon.nova-lite-v1%3A0/converse"},
		{"/gw/responses", "/gw/model/amazon.nova-lite-v1%3A0/converse"},
		// one route only, and only at the end
		{"/openai/v1/openai/v1", "/openai/v1/model/amazon.nova-lite-v1%3A0/converse"},
		{"/openai/v1/gw", "/openai/v1/gw/model/amazon.nova-lite-v1%3A0/converse"},
		{"/v1", "/v1/model/amazon.nova-lite-v1%3A0/converse"},
	} {
		f.reqs = nil
		sendConverse(t, upstream.New(srv.Client()), bedrockDeployment(srv.URL+tt.suffix, "amazon.nova-lite-v1:0"), `{"messages":[]}`)
		if len(f.reqs) != 1 || f.reqs[0].URL.EscapedPath() != tt.path {
			var got string
			if len(f.reqs) > 0 {
				got = f.reqs[0].URL.EscapedPath()
			}
			t.Errorf("%q: path %s, want %s", tt.suffix, got, tt.path)
		}
	}
}

// TestBedrockConverseErrorMessage: an error message of the stream (not an exception) is passed on
// as an exception without a type, its payload the body, as LiteLLM reads it (botocore's status 400,
// the payload as the message).
func TestBedrockConverseErrorMessage(t *testing.T) {
	t.Parallel()
	f := &fakeConverse{events: []converseEvent{
		{event: "messageStart", payload: `{"role":"assistant"}`},
		{errorCode: "InternalFailure", payload: `{"message":"internal failure"}`},
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	_, out := sendConverse(t, upstream.New(srv.Client()), bedrockDeployment(srv.URL, "amazon.nova-lite-v1:0"), `{"stream":true,"messages":[]}`)
	want := "event: messageStart\ndata: {\"role\":\"assistant\"}\n\n" +
		"event: exception\ndata: {\"exceptionType\":\"\",\"message\":\"internal failure\",\"body\":\"{\\\"message\\\":\\\"internal failure\\\"}\"}\n\n"
	if string(out) != want {
		t.Errorf("stream\n%s\nwant\n%s", out, want)
	}
}

// TestBedrockConverseBrokenStream: a stream whose body breaks ends with a "broken" event saying how.
func TestBedrockConverseBrokenStream(t *testing.T) {
	t.Parallel()
	start := converseEvent{event: "messageStart", payload: `{"role":"assistant"}`}
	delta := converseEvent{event: "contentBlockDelta", payload: `{"contentBlockIndex":0,"delta":{"text":"Hel"}}`}
	for _, tt := range []struct {
		name    string
		events  []converseEvent
		timeout time.Duration
		want    converse.BrokenStream
	}{
		{"truncate", []converseEvent{start, delta, {event: "contentBlockDelta", payload: `{"contentBlockIndex":0,"delta":{"text":"lo"}}`, broken: "truncate"}},
			0, converse.BrokenStream{Reason: converse.BrokenUndecoded, Events: 2}},
		{"corrupt", []converseEvent{start, delta, {event: "contentBlockDelta", payload: `{"contentBlockIndex":0,"delta":{"text":"lo"}}`, broken: "corrupt"}},
			0, converse.BrokenStream{Reason: converse.BrokenUndecodable, ParserError: "ChecksumMismatch", Events: 2}},
		// an event without a payload is skipped, but there is to be one of a known type
		{"unknown", []converseEvent{{event: "ping"}, {}}, 0, converse.BrokenStream{Reason: converse.BrokenUnknown, Events: 2, Types: []string{"<missing>", "ping"}}},
		{"unknown, then a drop", []converseEvent{start, {event: "ping"}, {broken: "drop"}}, 0, converse.BrokenStream{Reason: converse.BrokenIncomplete, Events: 2, Chunked: true}},
		{"no events", nil, 0, converse.BrokenStream{Reason: converse.BrokenNoEvents}},
		{"drop", []converseEvent{start, delta, {broken: "drop"}}, 0, converse.BrokenStream{Reason: converse.BrokenIncomplete, Events: 2, Chunked: true}},
		// the timeout is between two reads, not on the whole stream
		{"stall", []converseEvent{start, {broken: "stall", stall: 150 * time.Millisecond}, delta, {broken: "stall", stall: 150 * time.Millisecond}, delta, {broken: "stall", stall: time.Second}, delta},
			500 * time.Millisecond, converse.BrokenStream{Reason: converse.BrokenTimeout, Events: 3}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel() // each case has its own server
			f := &fakeConverse{events: tt.events}
			srv := httptest.NewServer(f)
			defer srv.Close()
			d := bedrockDeployment(srv.URL, "amazon.nova-lite-v1:0")
			d.Timeout = tt.timeout
			resp, out := sendConverse(t, upstream.New(srv.Client()), d, `{"stream":true,"messages":[]}`)
			// a connection that broke or timed out is a failure reading the body; the rest are not
			switch tt.want.Reason {
			case converse.BrokenIncomplete:
				checkReadFailure(t, resp, true, llm.ReadIncomplete)
			case converse.BrokenTimeout:
				checkReadFailure(t, resp, true, llm.ReadTimeout)
			default:
				checkReadFailure(t, resp, false, 0)
			}
			events := strings.Split(strings.TrimSpace(string(out)), "\n\n")
			last, ok := strings.CutPrefix(events[len(events)-1], "event: broken\ndata: ")
			if !ok {
				t.Fatalf("stream does not end broken:\n%s", out)
			}
			var got converse.BrokenStream
			if err := json.Unmarshal([]byte(last), &got); err != nil {
				t.Fatal(err)
			}
			if got.Reason != tt.want.Reason || got.Events != tt.want.Events || got.ParserError != tt.want.ParserError || !slices.Equal(got.Types, tt.want.Types) ||
				(tt.want.Reason == converse.BrokenIncomplete && !got.Chunked) {
				t.Errorf("broken %+v, want %+v", got, tt.want)
			}
			if got.ContentType == nil || *got.ContentType != "application/vnd.amazon.eventstream" {
				t.Errorf("content type %v", got.ContentType)
			}
			if tt.want.Reason == converse.BrokenUndecoded && (got.Undecoded <= 0 || got.Received <= got.Undecoded) {
				t.Errorf("bytes %d received, %d undecoded", got.Received, got.Undecoded)
			}
			// each event that came whole, but one without a payload
			written := tt.want.Events
			for _, e := range tt.events {
				if e.broken == "" && e.payload == "" {
					written--
				}
			}
			if len(events)-1 != written {
				t.Errorf("%d events before the end, want %d", len(events)-1, written)
			}
		})
	}
}

// TestBedrockConverseExtraHeaders: a deployment's extra_headers go to Converse as LiteLLM sends them:
// AWS's own headers signed, the others after signing; with an API key, the key stays.
func TestBedrockConverseExtraHeaders(t *testing.T) {
	t.Parallel()
	f := &fakeConverse{message: `{}`}
	srv := httptest.NewServer(f)
	defer srv.Close()
	d := bedrockDeployment(srv.URL, "amazon.nova-lite-v1:0")
	d.ExtraHeaders = map[string]string{"X-Team": "a", "X-Amzn-Bedrock-Trace": "ENABLED"}
	sendConverse(t, upstream.New(srv.Client()), d, `{"messages":[]}`)
	r := f.reqs[0]
	if r.Header.Get("X-Team") != "a" || r.Header.Get("X-Amzn-Bedrock-Trace") != "ENABLED" {
		t.Errorf("headers %v", r.Header)
	}
	if auth := r.Header.Get("Authorization"); strings.Contains(auth, "x-team") || !strings.Contains(auth, "x-amzn-bedrock-trace") {
		t.Errorf("signed headers: %s", auth)
	}

	tls := httptest.NewTLSServer(f)
	defer tls.Close()
	d = bedrockDeployment(tls.URL, "amazon.nova-lite-v1:0")
	d.APIKey = "bedrock-api-key"
	d.ExtraHeaders = map[string]string{"Authorization": "Basic Zm9vOmJhcg==", "X-Team": "a"}
	sendConverse(t, upstream.New(tls.Client()), d, `{"messages":[]}`)
	if r := f.reqs[1]; r.Header.Get("Authorization") != "Bearer bedrock-api-key" || r.Header.Get("X-Team") != "a" {
		t.Errorf("with an API key: %v", r.Header)
	}
}
